package chat

import (
	"strings"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

func hooksMetadata(t *testing.T, hooks ...map[string]any) string {
	t.Helper()
	list := make([]any, len(hooks))
	for i, h := range hooks {
		list[i] = h
	}
	return mustJSON(t, map[string]any{"hook": map[string]any{"hook_count": len(hooks), "hooks": list}})
}

func TestHookOutcomesOf(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		hooks []map[string]any
		want  HookOutcomes
	}{
		"none": {},
		"one executed": {
			hooks: []map[string]any{{"name": "a", "decision": "none"}},
			want:  HookOutcomes{Executed: 1},
		},
		"one skipped": {
			hooks: []map[string]any{{"name": "a", "decision": "none", "skipped": true}},
			want:  HookOutcomes{Skipped: 1},
		},
		"deny blocks": {
			hooks: []map[string]any{{"name": "a", "decision": "deny"}},
			want:  HookOutcomes{Executed: 1, Blocked: true},
		},
		"halt blocks": {
			hooks: []map[string]any{{"name": "a", "decision": "none", "halt": true}},
			want:  HookOutcomes{Executed: 1, Blocked: true},
		},
		"rewrite warns": {
			hooks: []map[string]any{{"name": "a", "decision": "allow", "input_rewrite": true}},
			want:  HookOutcomes{Executed: 1, Warn: true},
		},
		"failure warns": {
			hooks: []map[string]any{{"name": "a", "decision": "none", "error": "exit 1"}},
			want:  HookOutcomes{Executed: 1, Warn: true},
		},
		"mixed": {
			hooks: []map[string]any{
				{"name": "a", "decision": "allow"},
				{"name": "b", "decision": "none", "skipped": true},
				{"name": "c", "decision": "none"},
			},
			want: HookOutcomes{Executed: 2, Skipped: 1},
		},
		"two hooks sharing a name and matcher count twice": {
			hooks: []map[string]any{
				{"name": "a", "matcher": "^bash$", "decision": "none", "skipped": true},
				{"name": "a", "matcher": "^bash$", "decision": "allow"},
			},
			want: HookOutcomes{Executed: 1, Skipped: 1},
		},
		"same name, different matcher are two hooks": {
			hooks: []map[string]any{
				{"name": "a", "matcher": "^bash$", "decision": "none"},
				{"name": "a", "matcher": "^view$", "decision": "none"},
			},
			want: HookOutcomes{Executed: 2},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			metadata := ""
			if tc.hooks != nil {
				metadata = hooksMetadata(t, tc.hooks...)
			}
			got := HookOutcomesOf(metadata)
			require.Equal(t, tc.want, got)
		})
	}
	require.Equal(t, HookOutcomes{}, HookOutcomesOf(`not json`))
	require.Equal(t, HookOutcomes{}, HookOutcomesOf(`{"other":1}`))
}

func TestRenderHookMarker(t *testing.T) {
	t.Parallel()
	sty := styles.TokyoNight()
	tests := map[string]struct {
		outcomes HookOutcomes
		want     string
	}{
		"nothing":           {want: ""},
		"one executed":      {outcomes: HookOutcomes{Executed: 1}, want: "▣"},
		"two executed":      {outcomes: HookOutcomes{Executed: 2}, want: "▣2"},
		"one skipped":       {outcomes: HookOutcomes{Skipped: 1}, want: "□"},
		"three skipped":     {outcomes: HookOutcomes{Skipped: 3}, want: "□3"},
		"executed, skipped": {outcomes: HookOutcomes{Executed: 1, Skipped: 2}, want: "▣ □2"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, ansi.Strip(renderHookMarker(&sty, tc.outcomes)))
		})
	}

	plain := renderHookMarker(&sty, HookOutcomes{Executed: 1})
	require.Equal(t, sty.Tool.HookExecuted.Render(HookExecutedIcon), plain)
	require.Equal(t, sty.Tool.HookDenied.Render(HookExecutedIcon), renderHookMarker(&sty, HookOutcomes{Executed: 1, Blocked: true}))
	require.Equal(t, sty.Tool.HookDenied.Render(HookExecutedIcon), renderHookMarker(&sty, HookOutcomes{Executed: 1, Blocked: true, Warn: true}), "a block outranks a warning")
	require.Equal(t, sty.Tool.HookWarn.Render(HookExecutedIcon), renderHookMarker(&sty, HookOutcomes{Executed: 1, Warn: true}))
	require.Equal(t, sty.Tool.HookSkipped.Render(HookSkippedIcon), renderHookMarker(&sty, HookOutcomes{Skipped: 1}))
}

func TestWithHookMarker(t *testing.T) {
	t.Parallel()
	require.Equal(t, "head", withHookMarker("head", "", 20))
	require.Equal(t, "head ▣", withHookMarker("head", "▣", 20))
	require.Equal(t, "head ▣\nbody", withHookMarker("head\nbody", "▣", 20))
	require.Equal(t, "headli… ▣", withHookMarker("headline", "▣", 9), "a full header is cut to make room")
	require.Equal(t, "headlin ▣", withHookMarker("headlin", "▣", 9), "a header that just fits isn't cut")
	require.Equal(t, "headline ▣", withHookMarker("headline", "▣", 0), "no width means no cut")
}

// A tool row ends its header with the marker and shows no hook lines; a
// tool whose hooks didn't match has no marker.
func TestToolRowHookMarker(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		metadata string
		want     string
	}{
		"executed": {metadata: hooksMetadata(t, map[string]any{"name": "g", "decision": "allow"}), want: HookExecutedIcon},
		"skipped":  {metadata: hooksMetadata(t, map[string]any{"name": "g", "decision": "none", "skipped": true}), want: HookSkippedIcon},
		"none":     {},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := &message.ToolResult{ToolCallID: "tc-test", Name: "grep", Content: "body", Metadata: tc.metadata}
			item := helperToolItem(t, "grep", `{"pattern":"x"}`, result, ToolStatusSuccess)
			out := ansi.Strip(item.Render(80))
			first := strings.TrimRight(strings.Split(out, "\n")[0], " ")
			require.NotContains(t, out, "Hook ")
			if tc.want == "" {
				require.NotContains(t, out, HookExecutedIcon)
				require.NotContains(t, out, HookSkippedIcon)
				return
			}
			require.True(t, strings.HasSuffix(first, " "+tc.want), "%q", first)
		})
	}
}

// The drill-in names each hook's outcome and shows its context.
func TestHookDrillInOutcomes(t *testing.T) {
	t.Parallel()
	sty := styles.TokyoNight()
	tests := map[string]struct {
		hook map[string]any
		want []string
	}{
		"skipped":                 {hook: map[string]any{"name": "g", "decision": "none", "skipped": true}, want: []string{"Hook g", "Skipped"}},
		"failed":                  {hook: map[string]any{"name": "g", "decision": "none", "error": "exit 1"}, want: []string{"Failed exit 1"}},
		"halted":                  {hook: map[string]any{"name": "g", "decision": "deny", "halt": true, "reason": "stop"}, want: []string{"Halted stop"}},
		"denied":                  {hook: map[string]any{"name": "g", "decision": "deny", "reason": "no"}, want: []string{"Denied no"}},
		"halt without a decision": {hook: map[string]any{"name": "g", "halt": true, "reason": "wrap first"}, want: []string{"Halted wrap first"}},
		"rewrote input":           {hook: map[string]any{"name": "g", "decision": "allow", "input_rewrite": true}, want: []string{"OK Rewrote input"}},
		"ok with a reason":        {hook: map[string]any{"name": "g", "decision": "allow", "reason": "looks fine"}, want: []string{"OK looks fine"}},
		"skipped with a reason":   {hook: map[string]any{"name": "g", "skipped": true, "reason": "not wrapping"}, want: []string{"Skipped not wrapping"}},
		"timed out":               {hook: map[string]any{"name": "g", "error": "timed out after 5s"}, want: []string{"Failed timed out after 5s"}},
		"ok with context":         {hook: map[string]any{"name": "g", "matcher": "^grep$", "decision": "none", "context": "remember gofmt"}, want: []string{"^grep$", "OK", "remember gofmt"}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out := ansi.Strip(toolOutputHookIndicator(&sty, hooksMetadata(t, tc.hook), 80, true))
			for _, want := range tc.want {
				require.Contains(t, out, want)
			}
		})
	}
	long := strings.Repeat("remember to run gofmt before committing ", 4)
	wrapped := ansi.Strip(toolOutputHookIndicator(&sty, hooksMetadata(t, map[string]any{"name": "g", "context": long}), 40, true))
	for line := range strings.SplitSeq(wrapped, "\n") {
		require.LessOrEqual(t, ansi.StringWidth(line), 40, "context wraps inside the drill-in: %q", line)
	}
	halted := ansi.Strip(toolOutputHookIndicator(&sty, hooksMetadata(t, map[string]any{"name": "g", "halt": true}), 80, true))
	require.NotContains(t, halted, "OK", "a halt never reads as OK")
	chatLine := ansi.Strip(toolOutputHookIndicator(&sty, hooksMetadata(t, map[string]any{"name": "g", "decision": "none", "context": "remember gofmt"}), 80, false))
	require.NotContains(t, chatLine, "remember gofmt", "context shows only in the drill-in")
}
