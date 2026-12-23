package permission

import (
	"path/filepath"
	"testing"
	"testing/synctest"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/stretchr/testify/require"
)

// ownRepoHarness is a yolo-standard service whose confirm rules cover gh pr
// edit and comment, with owners as the user's own GitHub owners.
func ownRepoHarness(t *testing.T, owners []string) *bouncerHarness {
	t.Helper()
	store := config.NewTestStoreWithDataPath(&config.Config{Options: &config.Options{OwnGitHubOwners: owners}}, filepath.Join(t.TempDir(), "anvil.json"))
	rules := []config.PermissionRule{{ToolPattern: "bash", SubRules: []config.PermissionSubRule{
		{InputPattern: "*", Action: config.PermissionAsk},
		{InputPattern: "gh *pr {edit,comment} *", Action: config.PermissionConfirm},
		{InputPattern: "gh pr comment 13*", Action: config.PermissionDeny},
	}}}
	h := newBouncerHarness(t, nil, "", rules, store)
	h.svc.SetYoloLevel(config.YoloStandard)
	return h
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
		"own repo":                   {owners: []string{"octocat"}, input: "gh pr edit 3 --repo octocat/tally --title x", granted: true},
		"owner matched without case": {owners: []string{"OctoCat"}, input: "gh pr edit 3 --repo octocat/tally --title x", granted: true},
		"own repo, given segments": {
			owners: []string{"octocat"}, input: "gh pr edit 3 --repo octocat/tally --title x",
			segments: []string{"gh pr edit 3 --repo octocat/tally --title x"}, granted: true,
		},
		"someone else's repo":     {owners: []string{"octocat"}, input: "gh pr edit 3 --repo ferryco/ferry --title x", prompt: true},
		"no repo named":           {owners: []string{"octocat"}, input: "gh pr edit 3 --title x", prompt: true},
		"no owners configured":    {input: "gh pr edit 3 --repo octocat/tally --title x", prompt: true},
		"a deny rule still holds": {owners: []string{"octocat"}, input: "gh pr comment 13 --repo octocat/tally --body hi"},
		"a chain still confirms":  {owners: []string{"octocat"}, input: "gh pr edit 3 -R octocat/tally --title x && gh pr comment 4 --body hi", segments: []string{"gh pr edit 3 -R octocat/tally --title x", "gh pr comment 4 --body hi"}, prompt: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				h := ownRepoHarness(t, tc.owners)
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

func TestOwnRepoInSessionWithNobodyToAsk(t *testing.T) {
	t.Parallel()
	h := ownRepoHarness(t, []string{"octocat"})
	h.svc.AutoApproveSession("session")
	r, err := h.svc.Request(testCtx(t), h.req("call", "gh pr edit 3 --repo octocat/tally --title x"))
	require.NoError(t, err)
	require.True(t, r.Granted, "an auto-approved lead may edit the user's own PR")

	r, err = h.svc.Request(testCtx(t), h.req("call", "gh pr edit 3 -R ferryco/ferry --title x"))
	require.NoError(t, err)
	require.False(t, r.Granted)
}

func TestOwnRepoOnlyForBash(t *testing.T) {
	t.Parallel()
	input := "gh pr edit 3 --repo octocat/tally --title x"
	owners := []string{"octocat"}
	require.True(t, ownRepo(CreatePermissionRequest{ToolName: "bash", Input: input}, owners))
	require.False(t, ownRepo(CreatePermissionRequest{ToolName: "mcp_tally_run", Input: input}, owners))
}

func TestDropConfirm(t *testing.T) {
	t.Parallel()
	rules := []config.PermissionRule{
		{ToolPattern: "mcp_*_send_message", Action: config.PermissionConfirm},
		{ToolPattern: "view", Action: config.PermissionAllow},
		{ToolPattern: "bash", SubRules: []config.PermissionSubRule{
			{InputPattern: "*", Action: config.PermissionAsk},
			{InputPattern: "gh *pr edit *", Action: config.PermissionConfirm},
		}},
		{ToolPattern: "fetch", SubRules: []config.PermissionSubRule{
			{InputPattern: "*", Action: config.PermissionConfirm},
		}},
	}
	require.Equal(t, []config.PermissionRule{
		{ToolPattern: "view", Action: config.PermissionAllow},
		{ToolPattern: "bash", SubRules: []config.PermissionSubRule{{InputPattern: "*", Action: config.PermissionAsk}}},
	}, dropConfirm(rules))
	require.Len(t, rules[2].SubRules, 2, "the caller's rules are left alone")
}
