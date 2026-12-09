package model

import (
	"strings"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/csync"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/stretchr/testify/require"
)

func TestModelInfo_BouncerIndicator(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{Providers: csync.NewMap[string, config.ProviderConfig]()}

	t.Run("shown when shadow", func(t *testing.T) {
		t.Parallel()
		u := newTestUI()
		u.com.Workspace = &testWorkspace{cfg: cfg, bouncerConfigured: true, bouncerMode: permission.BouncerShadow}
		require.Contains(t, u.modelInfo(40), "bouncer:shadow")
	})

	t.Run("hidden when off", func(t *testing.T) {
		t.Parallel()
		u := newTestUI()
		u.com.Workspace = &testWorkspace{cfg: cfg, bouncerConfigured: false, bouncerMode: permission.BouncerOff}
		require.NotContains(t, u.modelInfo(40), "bouncer:")
	})
}

// resumedWorkspace parses agent tool session IDs as the session service
// does.
type resumedWorkspace struct{ *testWorkspace }

func (resumedWorkspace) ParseAgentToolSessionID(id string) (string, string, bool) {
	messageID, toolCallID, ok := strings.Cut(id, "$$")
	return messageID, toolCallID, ok
}

func (resumedWorkspace) AgentSubagentRunning(string) bool { return false }

func TestSidebarCountsAResumedSubagentsWholeSession(t *testing.T) {
	t.Parallel()
	m := newSplitTestUI()
	m.com.Workspace = resumedWorkspace{&testWorkspace{cfg: &config.Config{}}}
	calls := newSubagentCalls()
	m.features.register(calls)
	// A resume by question_answer, which draws no task item.
	calls.LoadedResume("msg$$lead", "answer$$q1", time.Now(), 0)
	drill := NewChat(m.com)
	m.drillStack = append(m.drillStack, drillInEntry{sessionID: "msg$$lead", chat: drill})
	items := m.messagesToChatItems([]message.Message{assistantWithTool("done", message.FinishReasonToolUse)})
	drill.SetMessages(items...)

	turns, toolCalls := m.viewedSessionStats()
	require.Equal(t, 1, turns)
	require.Equal(t, 1, toolCalls)
}

func TestSidebarChipsRow(t *testing.T) {
	t.Parallel()

	// oneOfEachChip joins to "? 1  × 1  ✓ 1  ● 1  ! 1", 23 columns.
	tests := map[string]struct {
		chips []headerChip
		width int
		want  string
	}{
		"all fit exactly":             {chips: oneOfEachChip(), width: 23, want: "? 1  × 1  ✓ 1  ● 1  ! 1"},
		"unpinned drop from the last": {chips: oneOfEachChip(), width: 22, want: "? 1  × 1  ✓ 1  ● 1"},
		"pinned are cut last":         {chips: oneOfEachChip(), width: 6, want: "? 1  …"},
		"every unpinned chip drops":   {chips: []headerChip{{text: "✓ 1"}, {text: "● 1"}}, width: 2, want: ""},
		"none":                        {width: 20, want: ""},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, sidebarChipsRow(tc.chips, tc.width))
		})
	}
}
