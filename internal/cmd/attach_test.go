package cmd

import (
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/reload"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/skills"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
	ui "github.com/Broderick-Westrope/anvil/internal/ui/model"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiclient"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
	"github.com/Broderick-Westrope/anvil/internal/workspace/remote"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

func attachedHost(t *testing.T, f *branchfixture.Fixture) (*remote.Workspace, *apiclient.Client) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("hosts serve on Unix sockets")
	}
	socketDir, err := os.MkdirTemp("", "ah")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	socket := filepath.Join(socketDir, "s.sock")
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	require.NoError(t, err)
	srv := &http.Server{Handler: apiserver.New(f.Context, f.Workspace, "test-build").Handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	client := apiclient.New(socket, apiclient.NewID("tui"))
	ws, err := remote.Attach(f.Context, client, f.Config)
	require.NoError(t, err)
	return ws, client
}

func userTexts(t *testing.T, f *branchfixture.Fixture, sessionID string) []string {
	t.Helper()
	msgs, err := f.Messages.List(f.Context, sessionID)
	require.NoError(t, err)
	var out []string
	for _, m := range msgs {
		if m.Role == message.User {
			out = append(out, m.Content().Text)
		}
	}
	return out
}

func newSession(t *testing.T, f *branchfixture.Fixture) session.Session {
	t.Helper()
	sess, err := f.Sessions.Create(f.Context, "parked", f.Config.WorkingDir())
	require.NoError(t, err)
	return sess
}

func TestAnAttachedHandoffSubmitsTheParkedPromptsToTheHostInOrder(t *testing.T) {
	f := branchfixture.New(t)
	ws, client := attachedHost(t, f)
	sess := newSession(t, f)
	f.Provider.Enqueue(branchfixture.Response{Text: "a", InputTokens: 10}, branchfixture.Response{Text: "b", InputTokens: 10})
	dir, path := writeTestHandoff(t, reload.Handoff{
		SessionID: sess.ID, Draft: "unsent",
		Parked: map[string][]reload.ParkedItem{sess.ID: {{Text: "one"}, {Text: "two"}}},
	})
	model := &handoffReceiverStub{}

	applyStartupHandoff(dir, path, sess.ID, newHostModes(f.Context, client, ws), model, submitParkedToHost(f.Context, client, ws.ActiveSkillByName))

	require.Equal(t, "unsent", model.draft)
	require.Empty(t, model.parked, "every parked prompt went to the host")
	require.Eventually(t, func() bool {
		return len(userTexts(t, f, sess.ID)) == 2
	}, 10*time.Second, 20*time.Millisecond)
	require.Equal(t, []string{"one", "two"}, userTexts(t, f, sess.ID))
}

func TestAnAttachedHandoffKeepsParkedFromTheFirstPromptItCantSend(t *testing.T) {
	f := branchfixture.New(t)
	ws, client := attachedHost(t, f)
	sess := newSession(t, f)
	f.Provider.Enqueue(branchfixture.Response{Text: "a", InputTokens: 10})
	dir, path := writeTestHandoff(t, reload.Handoff{
		SessionID: sess.ID,
		Parked: map[string][]reload.ParkedItem{sess.ID: {
			{Text: "one"}, {Text: "/review now"}, {Text: "three"},
		}},
	})
	model := &handoffReceiverStub{}

	applyStartupHandoff(dir, path, sess.ID, newHostModes(f.Context, client, ws), model, submitParkedToHost(f.Context, client, ws.ActiveSkillByName))

	require.Equal(t, map[string][]reload.ParkedItem{sess.ID: {{Text: "/review now"}, {Text: "three"}}}, model.parked,
		"a slash command needs the TUI to expand it, and what follows it waits behind it")
	require.Eventually(t, func() bool {
		return len(userTexts(t, f, sess.ID)) == 1
	}, 10*time.Second, 20*time.Millisecond)
	require.Equal(t, []string{"one"}, userTexts(t, f, sess.ID))
}

func TestAParkedPromptGoesToTheHostWithItsSkillsInFront(t *testing.T) {
	var got []string
	submit := submitParked(func(sessionID, prompt string, item reload.ParkedItem) error {
		got = append(got, sessionID+": "+prompt)
		return nil
	}, func(name string) *skills.Skill {
		if name == "go" {
			return &skills.Skill{Name: "go", Instructions: "write Go"}
		}
		return nil
	})

	left := submit(map[string][]reload.ParkedItem{
		"s1": {{Text: "fix it", Skills: []string{"go"}}, {Text: "and this", Skills: []string{"gone"}}, {Text: "after"}},
	})

	require.Equal(t, []string{"s1: " + skills.FormatContentXML("go", "write Go") + "\n\nfix it"}, got)
	require.Equal(t, map[string][]reload.ParkedItem{"s1": {{Text: "and this", Skills: []string{"gone"}}, {Text: "after"}}}, left,
		"a skill that's no longer active stays parked, so the TUI can say it dropped it")
}

func TestParkedPromptsTheHostRefusesStayParked(t *testing.T) {
	model := &handoffReceiverStub{}
	sessionDir := t.TempDir()
	dir, path := writeTestHandoff(t, reload.Handoff{
		SessionID: "s1",
		Parked:    map[string][]reload.ParkedItem{"s1": {{Text: "one"}}, "s2": {{Text: "two"}}},
	})
	gone := apiclient.New(filepath.Join(sessionDir, "gone.sock"), apiclient.NewID("tui"))

	applyStartupHandoff(dir, path, "s1", &handoffPermsStub{}, model, submitParkedToHost(t.Context(), gone, func(string) *skills.Skill { return nil }))

	require.Equal(t, map[string][]reload.ParkedItem{"s1": {{Text: "one"}}, "s2": {{Text: "two"}}}, model.parked)
}

func TestYoloFlagSetsTheHostLevelOnlyWhenPassed(t *testing.T) {
	tests := map[string]struct {
		args []string
		want config.YoloLevel
	}{
		"not passed": {want: config.YoloStandard},
		"full":       {args: []string{"--yolo=full"}, want: config.YoloFull},
		"off":        {args: []string{"--yolo=false"}, want: config.YoloOff},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			f := branchfixture.New(t)
			ws, client := attachedHost(t, f)
			f.Workspace.PermissionSetYoloLevel(config.YoloStandard)
			cmd := &cobra.Command{Use: "test"}
			cmd.Flags().StringP("yolo", "y", "", "")
			cmd.Flags().Lookup("yolo").NoOptDefVal = "true"
			require.NoError(t, cmd.ParseFlags(tc.args))

			start := time.Now()
			require.NoError(t, applyYoloFlag(cmd, newHostModes(f.Context, client, ws)))
			require.Less(t, time.Since(start), time.Second, "the TUI isn't reading the stream yet, so the write mustn't wait to see itself there")

			require.Equal(t, tc.want, f.Workspace.PermissionYoloLevel())
		})
	}
}

func TestABadYoloFlagIsAnError(t *testing.T) {
	cmd := &cobra.Command{Use: "test"}
	cmd.Flags().String("yolo", "", "")
	require.NoError(t, cmd.ParseFlags([]string{"--yolo=sideways"}))

	require.Error(t, applyYoloFlag(cmd, nil))
}

func TestAnAttachedSessionResolvesByHashPrefixThroughTheHost(t *testing.T) {
	f := branchfixture.New(t)
	ws, _ := attachedHost(t, f)
	sess := newSession(t, f)

	got, err := resolveWorkspaceSessionID(f.Context, ws, session.HashID(sess.ID)[:6])

	require.NoError(t, err)
	require.Equal(t, sess.ID, got.ID)
}

// TestAnAttachedReloadExecsWithTheWindowsOwnHandoff mutates the
// package-level execAnvil, so it can't run in parallel.
func TestAnAttachedReloadExecsWithTheWindowsOwnHandoff(t *testing.T) {
	t.Setenv("ANVIL_GLOBAL_DATA", t.TempDir())
	dir := reload.Dir(config.GlobalDataDir())
	parked := map[string][]reload.ParkedItem{"s1": {{Text: "parked in this window"}}}
	path, err := reload.Write(dir, reload.Handoff{SessionID: "s1", Draft: "unsent", Attached: true, Parked: parked})
	require.NoError(t, err)
	orig := execAnvil
	t.Cleanup(func() { execAnvil = orig })
	var handoff string
	execAnvil = func(_ string, _, env []string) error {
		for _, kv := range env {
			if v, ok := strings.CutPrefix(kv, reload.EnvHandoff+"="); ok {
				handoff = v
			}
		}
		return nil
	}
	cmd := &cobra.Command{}
	cmd.SetOut(io.Discard)

	require.NoError(t, reloadAttached(cmd, &ui.ReloadRequest{Exe: "/bin/anvil", SessionID: "s1", HandoffPath: path}, &window{}, "/work", attachedRun{}))

	require.Equal(t, path, handoff)
	h, err := reload.Load(dir, path)
	require.NoError(t, err)
	require.Equal(t, parked, h.Parked)
}
