package model

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
)

// roundedBorderRunes are chars that only appear when a pill has a visible
// rounded border.
const roundedBorderRunes = "╭╮╰╯"

func hasRoundedBorder(s string) bool {
	return strings.ContainsAny(s, roundedBorderRunes)
}

// queuePillHasBorder reports whether the "N Queued" pill is wrapped in a
// rounded border by checking the line directly above the queue label for a
// top border corner.
func queuePillHasBorder(view string) bool {
	lines := strings.Split(view, "\n")
	for i, line := range lines {
		if !strings.Contains(line, "Queued") {
			continue
		}
		if i == 0 {
			return false
		}
		return strings.ContainsAny(lines[i-1], "╭╮")
	}
	return false
}

// TestQueuePillAlwaysHasBorder guards upstream 1ef42ef8: the queued-prompts
// pill must render with its rounded border regardless of panel expansion or
// which pill section is nominally focused.
func TestQueuePillAlwaysHasBorder(t *testing.T) {
	t.Parallel()

	incompleteTodos := []session.Todo{{Content: "a", Status: session.TodoStatusPending}}

	cases := []struct {
		name           string
		expanded       bool
		focusedSection pillSection
		todos          []session.Todo
		queue          int
	}{
		{"collapsed only queue", false, pillSectionTodos, nil, 2},
		{"collapsed queue+todos", false, pillSectionTodos, incompleteTodos, 2},
		{"expanded queue focused", true, pillSectionQueue, nil, 2},
		{"expanded stale todos focus only queue", true, pillSectionTodos, nil, 2},
		{"expanded todos focused queue+todos", true, pillSectionTodos, incompleteTodos, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			u := newTestUI()
			u.session = &session.Session{ID: "s1", Todos: tc.todos}
			u.promptQueue = tc.queue
			u.pillsExpanded = tc.expanded
			u.focusedPillSection = tc.focusedSection
			u.updateLayoutAndSize()
			u.renderPills()

			require.True(t, hasRoundedBorder(u.pillsView),
				"expected a rounded border somewhere in pills view:\n%s", u.pillsView)
			require.True(t, queuePillHasBorder(u.pillsView),
				"expected the queue pill to have a border:\n%s", u.pillsView)
		})
	}
}

// TestEffectiveFocusedSectionFallsThrough verifies that a stale focused section
// (pointing at a section with no content) resolves to the section that still
// has content, so the expanded list stays populated.
func TestEffectiveFocusedSectionFallsThrough(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		stored   pillSection
		todos    []session.Todo
		queue    int
		expected pillSection
	}{
		{"todos focus but only queue", pillSectionTodos, nil, 2, pillSectionQueue},
		{"queue focus but only todos", pillSectionQueue, []session.Todo{{Content: "a", Status: session.TodoStatusPending}}, 0, pillSectionTodos},
		{"todos focus with todos", pillSectionTodos, []session.Todo{{Content: "a", Status: session.TodoStatusPending}}, 2, pillSectionTodos},
		{"queue focus with queue", pillSectionQueue, nil, 2, pillSectionQueue},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			u := newTestUI()
			u.session = &session.Session{ID: "s1", Todos: tc.todos}
			u.promptQueue = tc.queue
			u.focusedPillSection = tc.stored
			require.Equal(t, tc.expected, u.effectiveFocusedSection())
		})
	}
}

func TestQueuePillShowsPausedAndParked(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		queue  int
		paused bool
		parked int
		want   string
		absent string
	}{
		"paused queue":      {queue: 2, paused: true, want: "2 Queued · paused"},
		"parked only":       {parked: 1, want: "1 Parked", absent: "Queued"},
		"queued and parked": {queue: 1, parked: 2, want: "1 Queued · 2 Parked", absent: "paused"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			u := newTestUI()
			u.session = &session.Session{ID: "s1"}
			u.promptQueue = tc.queue
			u.queuePaused = tc.paused
			for range tc.parked {
				u.queue.parked["s1"] = append(u.queue.parked["s1"], agent.QueuedInput{Text: "later"})
			}
			u.updateLayoutAndSize()
			u.renderPills()
			view := ansi.Strip(u.pillsView)
			require.Contains(t, view, tc.want)
			if tc.absent != "" {
				require.NotContains(t, view, tc.absent)
			}
		})
	}
}

func TestQueuePillRendersNothingWithNothingQueuedOrParked(t *testing.T) {
	t.Parallel()

	require.Empty(t, queuePill(0, false, 0, common.DefaultCommon(nil).Styles))
}

func TestQueuePillShowsATriangleForEachQueuedPrompt(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		queue, parked int
		want          int
	}{
		"parked only":    {parked: 1, want: 1},
		"two queued":     {queue: 2, want: 2},
		"more than nine": {queue: 12, want: 9},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			pill := ansi.Strip(queuePill(tc.queue, false, tc.parked, common.DefaultCommon(nil).Styles))
			require.Equal(t, tc.want, strings.Count(pill, "▶"), pill)
		})
	}
}

func TestQueuePillLeavesOutParkedWhenNoneAre(t *testing.T) {
	t.Parallel()

	pill := ansi.Strip(queuePill(1, false, 0, common.DefaultCommon(nil).Styles))
	require.Contains(t, pill, "1 Queued")
	require.NotContains(t, pill, "Parked")
}

func TestQueueListMarksParkedItems(t *testing.T) {
	t.Parallel()

	list := ansi.Strip(queueList(nil, []agent.QueuedInput{{Text: "later"}}, common.DefaultCommon(nil).Styles))
	require.Contains(t, list, "parked: later")
}

func TestOpenQueuePillsMakeRoomForQueuedAndParkedItems(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	u.session = &session.Session{ID: "s1"}
	u.promptQueue = 2
	u.queue.parked["s1"] = []agent.QueuedInput{{Text: "later"}}
	u.pillsExpanded = true
	u.focusedPillSection = pillSectionQueue
	require.Equal(t, pillHeightWithBorder+3, u.pillsAreaHeight())
}

func TestOpenQueuePillsListTheQueuedPrompts(t *testing.T) {
	t.Parallel()

	f := newUIFixture(t)
	f.ws.queuedList = map[string][]agent.QueuedItem{"sess-1": {{ID: "a", Input: agent.QueuedInput{Text: "first prompt"}}}}
	f.u.promptQueue = 1
	f.u.pillsExpanded = true
	f.u.focusedPillSection = pillSectionQueue
	f.u.updateLayoutAndSize()
	f.u.renderPills()
	require.Contains(t, ansi.Strip(f.u.pillsView), "first prompt")
}

func TestThePillsOfferEditQueueWhenOpenOrPaused(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		expanded, paused bool
		want             bool
	}{
		"closed":        {},
		"open":          {expanded: true, want: true},
		"closed paused": {paused: true, want: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			u := newTestUI()
			u.session = &session.Session{ID: "s1"}
			u.promptQueue = 2
			u.pillsExpanded = tc.expanded
			u.queuePaused = tc.paused
			u.focusedPillSection = pillSectionQueue
			u.updateLayoutAndSize()
			u.renderPills()
			require.Equal(t, tc.want, strings.Contains(ansi.Strip(u.pillsView), "edit queue"), u.pillsView)
		})
	}
}
