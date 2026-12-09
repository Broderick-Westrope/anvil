package model

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

// footerLines renders the footer at width without styles, each line's
// padding trimmed.
func (s *steerFixture) footerLines(width int) []string {
	lines := strings.Split(s.footer(width), "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(line, " ")
	}
	return lines
}

func TestFooterRendersAtEachWidth(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		width int
		want  []string
	}{
		"title cut to fit the rule": {width: 60, want: []string{
			" Message  fixer  Add rollback to the … ─ ● running · on Bash",
			" →  Message this subagent",
			"  ↳ arrives at its next step, after the current Bash call",
			" tab message • esc cancel fixer",
		}},
		"title down to its ellipsis": {width: 40, want: []string{
			" Message  fixer  … ─ ● running · on Bash",
			" →  Message this subagent",
			"  ↳ arrives at its next step, after the…",
			" tab message • esc cancel fixer",
		}},
		"no room for a title": {width: 30, want: []string{
			" Message  fixer    ● running …",
			" →  Message this subagent",
			"  ↳ arrives at its next step,…",
			" tab message …",
		}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSteerFixture(t)
			now := time.Unix(10_000, 0)
			s.f.now = func() time.Time { return now }
			// Started this instant, so there's no elapsed time to show.
			s.host.viewed.startedAt = now
			s.host.viewed.tool = "Bash"
			s.host.viewed.label = "Fixer: Add rollback to the deploy"
			s.f.Observe(nil)

			require.Equal(t, tc.want, s.footerLines(tc.width))
		})
	}
}

func TestQueueRowsScrollToTheSelectedOne(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)
	for _, id := range []string{"a", "b", "c", "d", "e"} {
		s.ws.queued["msg$$child"] = append(s.ws.queued["msg$$child"], userSteer(id, "msg "+id))
	}
	queueRows := func() []string { return s.footerLines(60)[1:5] }

	require.Equal(t, []string{"    ◌ 1  msg a", "    ◌ 2  msg b", "    ◌ 3  msg c", "    +2 more"}, queueRows())

	s.press(tabKey, upKey)
	require.Equal(t, []string{"    ◌ 3  msg c", "    ◌ 4  msg d", "  › ◌ 5  msg e", "    +2 more"}, queueRows())

	s.press(upKey)
	require.Equal(t, []string{"    ◌ 2  msg b", "    ◌ 3  msg c", "  › ◌ 4  msg d", "    +2 more"}, queueRows())

	s.press(upKey)
	require.Equal(t, []string{"    ◌ 1  msg a", "    ◌ 2  msg b", "  › ◌ 3  msg c", "    +2 more"}, queueRows())
}

func TestThreeQueuedRowsNeedNoSum(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)
	s.ws.queued["msg$$child"] = []agent.PendingSteer{userSteer("a", "msg a"), userSteer("b", "msg b"), userSteer("c", "msg c")}

	require.Equal(t, []string{"    ◌ 1  msg a", "    ◌ 2  msg b", "    ◌ 3  msg c", " →  Message this subagent"}, s.footerLines(60)[1:5])
}

func TestHintsWithoutARunningTool(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)
	s.press(tabKey)
	require.Equal(t, "  ↳ arrives at its next step", s.footerLines(120)[2])

	s.press(interruptKey)
	require.Equal(t, "  ↳ cuts off its current step and continues with your message", s.footerLines(120)[2])
}

func TestStoppedSubagentShowsItsDraftsFirstLine(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)
	require.Equal(t, " →  Message this subagent", s.footerLines(60)[1])

	s.ws.running["msg$$child"] = false
	require.Equal(t, " ○  Message this subagent", s.footerLines(60)[1], "no draft shows the placeholder")

	s.ws.running["msg$$child"] = true
	s.press(tabKey)
	s.f.PreemptInput(tea.PasteMsg{Content: "first\nsecond"})
	s.ws.running["msg$$child"] = false
	require.Equal(t, " ○  first", s.footerLines(60)[1])
}

func TestModeBadgeShowsTheModeFocusedOrNot(t *testing.T) {
	t.Parallel()
	s := newLeadFixture(t, openQuestion(7, "Which path?"))
	badge := func() string { return ansi.Cut(s.footerLines(60)[1], 0, 3) }

	require.Equal(t, " ↩ ", badge(), "answer, blurred")
	s.pressSettled(tabKey)
	require.Equal(t, " ↩ ", badge(), "answer, focused")
	s.pressSettled(interruptKey)
	require.Equal(t, " → ", badge(), "next step, focused")
	s.pressSettled(escKey)
	require.Equal(t, " → ", badge(), "next step, blurred")
	s.pressSettled(tabKey, interruptKey)
	require.Equal(t, " ! ", badge(), "interrupt, focused")
	s.pressSettled(escKey)
	require.Equal(t, " ! ", badge(), "interrupt, blurred")
}

func TestStoppedLeadOffersNoModeToCycle(t *testing.T) {
	t.Parallel()
	s := newLeadFixture(t)
	s.ws.running["msg$$child"] = false
	s.settle(s.f.Observe(nil))
	s.pressSettled(tabKey, interruptKey)

	lines := s.footerLines(200)
	require.Equal(t, `  ↳ Stopped. Enter sends it to the chief as "About fix-env: …"`, lines[len(lines)-2])
	require.Equal(t, " enter send to chief • ctrl+j newline • tab chat • esc leave", lines[len(lines)-1])
}

func TestStoppedLeadsAnswerHintSaysItResumesTheLead(t *testing.T) {
	t.Parallel()
	s := newLeadFixture(t, openQuestion(7, "Which path?"))
	s.ws.running["msg$$child"] = false
	s.settle(s.f.Observe(nil))

	lines := s.footerLines(120)
	require.Equal(t, "  ↳ answers q7: Which path? (resumes the lead)", lines[len(lines)-2])
}
