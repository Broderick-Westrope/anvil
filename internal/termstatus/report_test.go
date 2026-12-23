package termstatus

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// The example token and reports in the Program Resume spec
// (https://www.superlogical.com/rex/docs/build/program-resume#examples).
const specToken = "dummy-token-replace-me"

var specTime = time.Unix(1795543200, 0)

func TestResumeReportMatchesTheSpecExamples(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		argv []string
		want string
	}{
		"register": {
			argv: []string{"nvim", "-S", "/home/user/.local/state/nvim/sessions/8f2c1d.vim"},
			want: "\x1b]7577;pid=74877:time=1795543200:argv=bnZpbQ==,LVM=,L2hvbWUvdXNlci8ubG9jYWwvc3RhdGUvbnZpbS9zZXNzaW9ucy84ZjJjMWQudmlt:mac=9dbb99bfb856749a87563839d7ce9062818d78cf25909db93f309e0cd3b1909b\x1b\\",
		},
		"clear": {
			want: "\x1b]7577;pid=74877:time=1795543200:clear=1:mac=c30603369f98fef581a4098be889175b0c74f0641e49f8b25f4326cb38f97c93\x1b\\",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, resumeReport(specToken, 74877, specTime, tc.argv))
		})
	}
}

type report struct {
	osc   string
	pairs map[string]string
}

func decode(t *testing.T, write string) []report {
	t.Helper()
	var reports []report
	for _, seq := range strings.Split(write, "\x1b\\") {
		if seq == "" {
			continue
		}
		body, ok := strings.CutPrefix(seq, "\x1b]")
		require.True(t, ok, "report %q starts with OSC", seq)
		osc, rest, _ := strings.Cut(body, ";")
		r := report{osc: osc, pairs: map[string]string{}}
		for _, pair := range strings.Split(rest, ":") {
			key, value, _ := strings.Cut(pair, "=")
			if key == "msg" || key == "title" {
				decoded, err := base64.StdEncoding.DecodeString(value)
				require.NoError(t, err)
				value = string(decoded)
			}
			if key == "argv" {
				var args []string
				for _, elem := range strings.Split(value, ",") {
					decoded, err := base64.StdEncoding.DecodeString(elem)
					require.NoError(t, err)
					args = append(args, string(decoded))
				}
				value = strings.Join(args, " ")
			}
			r.pairs[key] = value
		}
		reports = append(reports, r)
	}
	return reports
}

func TestStatusReport(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("é", 100)
	tests := map[string]struct {
		state State
		want  map[string]string
	}{
		"working with a title": {
			state: State{Status: StatusWorking, SessionTitle: "Fix the \x1b[1mferry\x1b[0m\nrouting", Message: "ignored"},
			want:  map[string]string{"state": "working", "app": "anvil", "title": "Fix the ferry routing"},
		},
		"blocked on a permission": {
			state: State{Status: StatusBlocked, Message: "Permission required: bash"},
			want:  map[string]string{"state": "blocked", "app": "anvil", "kind": "permission", "msg": "Permission required: bash"},
		},
		"long title cut between runes": {
			state: State{Status: StatusIdle, SessionTitle: long},
			want:  map[string]string{"state": "idle", "app": "anvil", "title": strings.Repeat("é", 96)},
		},
		"long title cut inside a rune drops it": {
			state: State{Status: StatusIdle, SessionTitle: "a" + long},
			want:  map[string]string{"state": "idle", "app": "anvil", "title": "a" + strings.Repeat("é", 95)},
		},
		"long message cut to the cap": {
			state: State{Status: StatusBlocked, Message: strings.Repeat("x", 2100)},
			want:  map[string]string{"state": "blocked", "app": "anvil", "kind": "permission", "msg": strings.Repeat("x", 2048)},
		},
		"title exactly at the cap": {
			state: State{Status: StatusIdle, SessionTitle: strings.Repeat("ab", 96)},
			want:  map[string]string{"state": "idle", "app": "anvil", "title": strings.Repeat("ab", 96)},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reports := decode(t, statusReport(tc.state))
			require.Len(t, reports, 1)
			require.Equal(t, "7501", reports[0].osc)
			require.Equal(t, tc.want, reports[0].pairs)
		})
	}
}
