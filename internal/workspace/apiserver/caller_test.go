package apiserver

import (
	"errors"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/lineage"
	"github.com/stretchr/testify/require"
)

func TestEditorProcessNames(t *testing.T) {
	t.Parallel()
	tests := map[string]bool{
		"Code Helper (Plu": true, "Code": true, "code": true, "Cursor Helper (P": true, "cursor": true,
		"zsh": false, "anvil": false, "Slack Helper": false, "codex": false, "codesearch": false, "Code Helper": true,
	}
	for name, want := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, want, isEditor(name))
		})
	}
}

func TestClassifyPeer(t *testing.T) {
	t.Parallel()
	const home = "/Users/someone"
	userGUI := home + "/Applications/Anvil.app/Contents/MacOS/anvil-gui"
	systemGUI := "/Applications/Anvil.app/Contents/MacOS/anvil-gui"
	shell := []lineage.Process{{PID: 40, Name: "zsh"}}
	editor := []lineage.Process{{PID: 41, Name: "Code Helper (Plugin)"}, {PID: 40, Name: "Code"}}
	runs := func(path string) func() (string, error) {
		return func() (string, error) { return path, nil }
	}
	tests := map[string]struct {
		hasTTY     bool
		ancestors  []lineage.Process
		underAnvil bool
		executable func() (string, error)
		want       caller
	}{
		"a terminal":                         {hasTTY: true, ancestors: shell, want: caller{}},
		"a terminal under Anvil":             {hasTTY: true, ancestors: shell, underAnvil: true, want: caller{agent: true}},
		"no terminal":                        {ancestors: shell, want: caller{agent: true}},
		"no terminal, launchd's":             {want: caller{agent: true}},
		"no terminal, under an editor":       {ancestors: editor, want: caller{agent: true, editor: true}},
		"an editor under Anvil":              {ancestors: editor, underAnvil: true, want: caller{agent: true}},
		"the GUI in the user's Applications": {executable: runs(userGUI), want: caller{}},
		"the GUI in Applications":            {executable: runs(systemGUI), want: caller{}},
		"the GUI with a parent":              {ancestors: shell, executable: runs(systemGUI), want: caller{agent: true}},
		"the GUI under an editor":            {ancestors: editor, executable: runs(userGUI), want: caller{agent: true, editor: true}},
		"the GUI under Anvil":                {underAnvil: true, executable: runs(systemGUI), want: caller{agent: true}},
		"a copy of the GUI elsewhere":        {executable: runs("/tmp/X.app/Contents/MacOS/anvil-gui"), want: caller{agent: true}},
		"another program in the app":         {executable: runs("/Applications/Anvil.app/Contents/MacOS/other"), want: caller{agent: true}},
		"another user's GUI":                 {executable: runs("/Users/other/Applications/Anvil.app/Contents/MacOS/anvil-gui"), want: caller{agent: true}},
		"a path ending in the GUI's":         {executable: runs("/x" + systemGUI), want: caller{agent: true}},
		"an unreadable executable": {
			executable: func() (string, error) { return systemGUI, errors.New("no such process") },
			want:       caller{agent: true},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			executable := tc.executable
			if executable == nil {
				executable = func() (string, error) { return "", errors.New("not read") }
			}
			require.Equal(t, tc.want, classifyPeer(tc.hasTTY, tc.ancestors, tc.underAnvil, executable, home))
		})
	}
}

func TestClassifyPeerWithNoHomeTrustsOnlyTheSystemGUI(t *testing.T) {
	t.Parallel()
	relative := func() (string, error) { return guiBundlePath, nil }
	system := func() (string, error) { return "/" + guiBundlePath, nil }
	require.Equal(t, caller{agent: true}, classifyPeer(false, nil, false, relative, ""))
	require.Equal(t, caller{}, classifyPeer(false, nil, false, system, ""))
}

func TestClassifyPeerReadsTheExecutableOnlyForALaunchdPeerWithNoTerminal(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		hasTTY     bool
		ancestors  []lineage.Process
		underAnvil bool
		reads      bool
	}{
		"a terminal":             {hasTTY: true},
		"under Anvil":            {underAnvil: true},
		"a parent":               {ancestors: []lineage.Process{{PID: 40, Name: "zsh"}}},
		"no terminal, launchd's": {reads: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			read := false
			executable := func() (string, error) {
				read = true
				return "", errors.New("unread")
			}
			classifyPeer(tc.hasTTY, tc.ancestors, tc.underAnvil, executable, "/Users/someone")
			require.Equal(t, tc.reads, read)
		})
	}
}
