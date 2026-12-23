package permission

import (
	"os/exec"
	"path/filepath"
	"testing"
	"testing/synctest"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/permission/ghtarget"
	"github.com/stretchr/testify/require"
)

// ownRepoHarness is a yolo-standard service whose confirm rules cover gh pr
// edit and comment, with octocat as the user's own GitHub owner and h.dir a
// git repo whose only remote is octocat/tally.
func ownRepoHarness(t *testing.T, owners []string, rules []config.PermissionRule) *bouncerHarness {
	t.Helper()
	store := config.NewTestStoreWithDataPath(&config.Config{Options: &config.Options{OwnGitHubOwners: owners}}, filepath.Join(t.TempDir(), "anvil.json"))
	h := newBouncerHarness(t, nil, "", rules, store)
	h.svc.SetYoloLevel(config.YoloStandard)
	for _, args := range [][]string{
		{"init", "-q"},
		{"remote", "add", "origin", "git@github.com:octocat/tally.git"},
	} {
		out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", h.dir}, args...)...).CombinedOutput()
		require.NoError(t, err, string(out))
	}
	return h
}

func ownRepoRules() []config.PermissionRule {
	return []config.PermissionRule{{ToolPattern: "bash", SubRules: []config.PermissionSubRule{
		{InputPattern: "*", Action: config.PermissionAsk},
		{InputPattern: "gh *pr {edit,comment} *", Action: config.PermissionConfirm},
		{InputPattern: "gh pr comment 13*", Action: config.PermissionDeny},
	}}}
}

func TestConfirmSkipsTheUsersOwnRepositories(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		owners   []string
		input    string
		segments []string
		prompt   bool
		granted  bool
	}{
		"own repo by --repo":             {owners: []string{"octocat"}, input: "gh pr edit 3 --repo octocat/tally --title x", granted: true},
		"owner matched without case":     {owners: []string{"OctoCat"}, input: "gh pr edit 3 --repo octocat/tally --title x", granted: true},
		"own repo by the directory":      {owners: []string{"octocat"}, input: "gh pr edit 3 --title x", granted: true},
		"someone else's repo":            {owners: []string{"octocat"}, input: "gh pr edit 3 --repo ferryco/ferry --title x", prompt: true},
		"no owners configured":           {input: "gh pr edit 3 --repo octocat/tally --title x", prompt: true},
		"a deny rule still holds":        {owners: []string{"octocat"}, input: "gh pr comment 13 --repo octocat/tally --body hi"},
		"other segments still confirm":   {owners: []string{"octocat"}, input: "x", segments: []string{"gh pr edit 3 --title x", "gh pr comment 4 -R ferryco/ferry --body hi"}, prompt: true},
		"own segments all pass":          {owners: []string{"octocat"}, input: "x", segments: []string{"gh pr edit 3 --title x", "gh pr comment 4 --body hi"}, granted: true},
		"cd leaves the directory behind": {owners: []string{"octocat"}, input: "x", segments: []string{"cd ../ferry", "gh pr edit 3 --title x"}, prompt: true},
		"GH_REPO stripped from a segment": {
			owners: []string{"octocat"}, input: "x",
			segments: []string{"GH_REPO=ferryco/ferry gh pr edit 3 --title x", "gh pr edit 3 --title x"},
			prompt:   true,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				h := ownRepoHarness(t, tc.owners, ownRepoRules())
				req := h.req("call", tc.input)
				req.InputSegments = tc.segments
				done := requestAsync(testCtx(t), h.svc, req)
				if tc.prompt {
					h.svc.Grant(waitPrompt(t, h.events))
				}
				r := waitResult(t, done)
				require.NoError(t, r.err)
				require.Equal(t, tc.granted || tc.prompt, r.result.Granted)
				if !tc.prompt {
					require.Empty(t, h.events, "no prompt for the user's own repository")
				}
			})
		})
	}
}

func TestOwnRepoInConfirmedSessionWithNobodyToAsk(t *testing.T) {
	t.Parallel()
	h := ownRepoHarness(t, []string{"octocat"}, ownRepoRules())
	h.svc.AutoApproveSession("session")
	r, err := h.svc.Request(testCtx(t), h.req("call", "gh pr edit 3 --title x"))
	require.NoError(t, err)
	require.True(t, r.Granted, "an auto-approved lead may edit the user's own PR")

	r, err = h.svc.Request(testCtx(t), h.req("call", "gh pr edit 3 -R ferryco/ferry --title x"))
	require.NoError(t, err)
	require.False(t, r.Granted)
}

func TestParseRemotes(t *testing.T) {
	t.Parallel()
	out := []byte("remote.origin.url git@github.com:octocat/tally.git\n" +
		"remote.origin.fetch +refs/heads/*:refs/remotes/origin/*\n" +
		"remote.origin.gh-resolved base\n" +
		"remote.my.fork.url https://github.com/ferryco/ferry\n" +
		"not.a.remote x\n" +
		"remote.nodot\n")
	require.Equal(t, []ghtarget.Remote{
		{Name: "origin", URL: "git@github.com:octocat/tally.git", Resolved: "base"},
		{Name: "my.fork", URL: "https://github.com/ferryco/ferry"},
	}, parseRemotes(out))
}

func TestGitRemotesOutsideARepo(t *testing.T) {
	t.Parallel()
	_, err := gitRemotes(t.TempDir())
	require.Error(t, err)
}
