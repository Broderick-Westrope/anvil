package permission

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"testing/synctest"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/stretchr/testify/require"
)

// ownRepoHarness is a yolo-standard service whose confirm rules cover gh pr
// edit and comment, with owners as the user's own GitHub owners.
func ownRepoHarness(t *testing.T, owners []string, bouncer ...*fakeBouncer) *bouncerHarness {
	t.Helper()
	store := config.NewTestStoreWithDataPath(&config.Config{Options: &config.Options{OwnGitHubOwners: owners}}, filepath.Join(t.TempDir(), "anvil.json"))
	rules := []config.PermissionRule{{ToolPattern: "bash", SubRules: []config.PermissionSubRule{
		{InputPattern: "*", Action: config.PermissionAsk},
		{InputPattern: "gh *pr {edit,comment} *", Action: config.PermissionConfirm},
		{InputPattern: "gh pr comment 13*", Action: config.PermissionDeny},
	}}}
	var fake *fakeBouncer
	mode := BouncerMode("")
	if len(bouncer) > 0 {
		fake, mode = bouncer[0], BouncerEnforce
	}
	h := newBouncerHarness(t, fake, mode, rules, store)
	h.svc.SetYoloLevel(config.YoloStandard)
	h.svc.ghHost = onGitHub
	h.svc.trustedGH = anyGH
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
	github := onGitHub
	require.True(t, ownRepo(CreatePermissionRequest{ToolName: "bash", Input: input}, owners, github, anyGH))
	require.False(t, ownRepo(CreatePermissionRequest{ToolName: "mcp_tally_run", Input: input}, owners, github, anyGH))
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

func TestOwnRepoOnlyOnGitHub(t *testing.T) {
	t.Parallel()
	owners := []string{"octocat"}
	req := func(input string) CreatePermissionRequest {
		return CreatePermissionRequest{ToolName: "bash", Input: input}
	}
	enterprise := func() (string, bool) { return "ghe.example.com", true }
	require.False(t, ownRepo(req("gh pr edit 3 -R octocat/tally -t x"), owners, enterprise, anyGH), "OWNER/REPO is on the default host")
	require.True(t, ownRepo(req("gh pr edit 3 -R github.com/octocat/tally -t x"), owners, enterprise, anyGH))
	require.False(t, ownRepo(req("gh pr edit 3 -R github.com/ferryco/ferry -t x"), owners, enterprise, anyGH))
}

func TestOwnRepoStillMeetsTheBouncer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := ownRepoHarness(t, []string{"octocat"}, &fakeBouncer{outcome: AssessDeny})
		done := requestAsync(testCtx(t), h.svc, h.req("call", "gh pr edit 3 --repo octocat/tally --title x"))
		h.svc.Deny(waitPrompt(t, h.events), "")
		r := waitResult(t, done)
		require.NoError(t, r.err)
		require.False(t, r.result.Granted, "dropping confirm hands the command to the bouncer, whose block the user sees")
		require.Equal(t, int32(1), h.fake.calls.Load())
	})
}

func TestGHHost(t *testing.T) {
	tests := map[string]struct {
		ghHost   *string
		hosts    string
		config   string
		hostsDir bool
		want     string
		known    bool
	}{
		"only github.com":        {hosts: "github.com:\n    user: octocat\n    git_protocol: ssh\n", want: "github.com", known: true},
		"comment and blank line": {hosts: "# gh\n\ngithub.com:\n  user: octocat\n", want: "github.com", known: true},
		"an Enterprise host too": {hosts: "github.com:\n  user: a\nghe.example.com:\n  user: b\n", known: true},
		"only Enterprise":        {hosts: "ghe.example.com:\n  user: b\n", known: true},
		"no hosts.yml":           {known: true},
		"hosts.yml unreadable":   {hostsDir: true},
		"api_host, no hosts.yml": {config: "api_host: x\n"},
		"hosts in config.yml":    {hosts: "github.com:\n", config: "hosts:\n  ghe.example.com:\n    user: b\n"},
		"api_host as a list":     {hosts: "github.com:\n  api_host: [x]\n"},
		"api_host in hosts.yml":  {hosts: "github.com:\n  api_host: proxy.example.com\n"},
		"api_host in config.yml": {hosts: "github.com:\n", config: "hosts:\n  github.com:\n    api_host: x\n"},
		"escaped key":            {hosts: "github.com:\n  \"api_\\u0068ost\": x\n"},
		"tagged key":             {hosts: "github.com:\n  !!binary YXBpX2hvc3Q=: x\n"},
		"unix socket":            {hosts: "github.com:\n", config: "http_unix_socket: /tmp/s\n"},
		"gh's empty defaults":    {hosts: "github.com:\n", config: "http_unix_socket:\napi_host: \"\"\n", want: "github.com", known: true},
		"api_host in a list":     {hosts: "github.com:\n", config: "aliases:\n  - api_host: x\n"},
		"backslash elsewhere":    {hosts: "github.com:\n", config: "editor: \"C:\\\\vim\"\n", want: "github.com", known: true},
		"unparseable":            {hosts: "github.com: [\n"},
		"not a map":              {hosts: "- github.com\n", known: true},
		"GH_HOST set":            {ghHost: ptr("ghe.example.com"), hosts: "github.com:\n", want: "ghe.example.com", known: true},
		"GH_HOST and api_host":   {ghHost: ptr("github.com"), hosts: "github.com:\n  api_host: x\n"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			if tc.ghHost != nil {
				t.Setenv("GH_HOST", *tc.ghHost)
			} else {
				t.Setenv("GH_HOST", "")
				require.NoError(t, os.Unsetenv("GH_HOST"))
			}
			dir := t.TempDir()
			t.Setenv("GH_CONFIG_DIR", dir)
			if tc.hosts != "" {
				require.NoError(t, os.WriteFile(filepath.Join(dir, "hosts.yml"), []byte(tc.hosts), 0o600))
			}
			if tc.hostsDir {
				require.NoError(t, os.Mkdir(filepath.Join(dir, "hosts.yml"), 0o755))
			}
			if tc.config != "" {
				require.NoError(t, os.WriteFile(filepath.Join(dir, "config.yml"), []byte(tc.config), 0o600))
			}
			host, known := ghHost()
			require.Equal(t, tc.known, known)
			require.Equal(t, tc.want, host)
		})
	}
	t.Run("unknown config dir", func(t *testing.T) {
		t.Setenv("GH_CONFIG_DIR", "relative")
		_, known := ghHost()
		require.False(t, known)
	})
}

func TestGHConfigDir(t *testing.T) {
	t.Setenv("GH_CONFIG_DIR", "cfg/gh")
	require.Empty(t, ghConfigDir(), "gh reads a relative dir against the command's directory")
	abs := filepath.Join(t.TempDir(), "gh")
	t.Setenv("GH_CONFIG_DIR", abs)
	require.Equal(t, abs, ghConfigDir())
	t.Setenv("GH_CONFIG_DIR", "")
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	require.Equal(t, filepath.Join(xdg, "gh"), ghConfigDir())
	t.Setenv("XDG_CONFIG_HOME", "xdg")
	require.Empty(t, ghConfigDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("HOME", "/home/octocat")
	t.Setenv("USERPROFILE", "/home/octocat")
	if runtime.GOOS == "windows" {
		require.Empty(t, ghConfigDir(), "gh's %AppData% isn't read")
		return
	}
	require.Equal(t, filepath.Join("/home/octocat", ".config", "gh"), ghConfigDir())
}

func ptr(s string) *string { return &s }

func anyGH(string) bool { return true }

func TestOwnRepoNeedsGHConfigItCanRead(t *testing.T) {
	t.Parallel()
	req := CreatePermissionRequest{ToolName: "bash", Input: "gh pr edit 3 -R github.com/octocat/tally -t x"}
	unknown := func() (string, bool) { return "", false }
	require.False(t, ownRepo(req, []string{"octocat"}, unknown, anyGH))
}

func TestOwnRepoNeedsTheGHOnPATHOutsideTheProject(t *testing.T) {
	t.Parallel()
	req := CreatePermissionRequest{ToolName: "bash", Input: "gh pr edit 3 -R octocat/tally -t x", Path: "/work"}
	require.False(t, ownRepo(req, []string{"octocat"}, onGitHub, func(dir string) bool { return dir != "/work" }))
}

func TestTrustedGH(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("PATH lookup needs an .exe on Windows")
	}
	project := t.TempDir()
	outside := t.TempDir()
	for _, dir := range []string{filepath.Join(project, "tools"), outside} {
		require.NoError(t, os.MkdirAll(dir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "gh"), []byte("#!/bin/sh\n"), 0o755))
	}
	t.Setenv("PATH", outside)
	require.True(t, trustedGH(project))
	require.False(t, trustedGH(""), "a request with no directory")
	t.Setenv("PATH", "tools")
	t.Chdir(project)
	require.False(t, trustedGH(outside), "a gh through a relative PATH entry")
	t.Setenv("PATH", filepath.Join(project, "tools")+string(os.PathListSeparator)+outside)
	require.False(t, trustedGH(project), "a gh inside the project runs first")
	t.Setenv("PATH", "tools"+string(os.PathListSeparator)+outside)
	require.False(t, trustedGH(project), "the shell reads tools against the command's directory")
	t.Setenv("PATH", outside+string(os.PathListSeparator))
	require.False(t, trustedGH(project), "an empty entry is the current directory")
	t.Setenv("PATH", t.TempDir())
	require.False(t, trustedGH(project), "no gh at all")
	dotted := filepath.Join(project, "..tools")
	require.NoError(t, os.MkdirAll(dotted, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dotted, "gh"), []byte("#!/bin/sh\n"), 0o755))
	t.Setenv("PATH", dotted)
	require.False(t, trustedGH(project), "a directory named ..tools is still inside")
}

func onGitHub() (string, bool) { return "github.com", true }
