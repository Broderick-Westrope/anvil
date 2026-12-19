package chat

import (
	"encoding/json"
	"strconv"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/Broderick-Westrope/anvil/internal/hooks"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
)

// Hook marker glyphs: shape, not colour alone, tells an executed hook from
// one that reported it didn't apply.
const (
	HookExecutedIcon = "▣"
	HookSkippedIcon  = "□"
)

// HookOutcomes counts what the hooks on one tool call did.
type HookOutcomes struct {
	Executed int
	Skipped  int
	// Blocked is set when a hook denied or halted the call.
	Blocked bool
	// Warn is set when a hook rewrote the input or failed.
	Warn bool
}

// Any reports whether any hook ran.
func (o HookOutcomes) Any() bool { return o.Executed+o.Skipped > 0 }

// hookInfos returns the hooks recorded in a tool result's metadata, each
// once: a retargeted call runs its hooks twice and keeps both lists, so a
// hook seen again (same name and matcher) replaces its first run.
func hookInfos(metadata string) []hooks.HookInfo {
	if metadata == "" {
		return nil
	}
	var meta struct {
		Hook *hooks.HookMetadata `json:"hook"`
	}
	if err := json.Unmarshal([]byte(metadata), &meta); err != nil || meta.Hook == nil {
		return nil
	}
	var out []hooks.HookInfo
	seen := map[string]int{}
	for _, hi := range meta.Hook.Hooks {
		key := hi.Name + "\x00" + hi.Matcher
		if idx, ok := seen[key]; ok {
			out[idx] = hi
			continue
		}
		seen[key] = len(out)
		out = append(out, hi)
	}
	return out
}

// HookOutcomesOf counts the hooks recorded in a tool result's metadata.
func HookOutcomesOf(metadata string) HookOutcomes {
	var o HookOutcomes
	for _, hi := range hookInfos(metadata) {
		if hi.Skipped {
			o.Skipped++
			continue
		}
		o.Executed++
		if hi.Decision == hooks.DecisionDeny.String() || hi.Halt {
			o.Blocked = true
		}
		if hi.InputRewrite || hi.Error != "" {
			o.Warn = true
		}
	}
	return o
}

// renderHookMarker renders the marker a tool row ends with: one glyph per
// outcome, each with a count when more than one hook had it.
func renderHookMarker(sty *styles.Styles, o HookOutcomes) string {
	var parts []string
	if o.Executed > 0 {
		style := sty.Tool.HookExecuted
		switch {
		case o.Blocked:
			style = sty.Tool.HookDenied
		case o.Warn:
			style = sty.Tool.HookWarn
		}
		parts = append(parts, style.Render(hookCount(HookExecutedIcon, o.Executed)))
	}
	if o.Skipped > 0 {
		parts = append(parts, sty.Tool.HookSkipped.Render(hookCount(HookSkippedIcon, o.Skipped)))
	}
	return strings.Join(parts, " ")
}

func hookCount(icon string, n int) string {
	if n == 1 {
		return icon
	}
	return icon + strconv.Itoa(n)
}

// withHookMarker ends content's first line with the marker, cutting the
// line to make room when it would overflow width.
func withHookMarker(content, marker string, width int) string {
	if marker == "" {
		return content
	}
	first, rest, hasRest := strings.Cut(content, "\n")
	room := width - lipgloss.Width(marker) - 1
	if width > 0 && lipgloss.Width(first) > room {
		first = ansi.Truncate(first, max(0, room), "…")
	}
	first += " " + marker
	if !hasRest {
		return first
	}
	return first + "\n" + rest
}
