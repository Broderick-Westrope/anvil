package permission

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/permission/ghtarget"
)

// ownRepo reports whether confirm rules don't hold the request: a bash
// command that is one plain gh write to repositories on github.com whose
// owner is in owners. defaultHost is gh's default host, which a repository
// named without one is on, and trusted checks the gh the command would
// run.
func ownRepo(opts CreatePermissionRequest, owners []string, defaultHost func() string, trusted func(dir string) bool) bool {
	if len(owners) == 0 || opts.ToolName != "bash" || !trusted(opts.Path) {
		return false
	}
	repos, ok := ghtarget.Repos(opts.Input)
	if !ok {
		return false
	}
	for _, repo := range repos {
		host := repo.Host
		if host == "" {
			host = defaultHost()
		}
		owned := slices.ContainsFunc(owners, func(owner string) bool { return strings.EqualFold(owner, repo.Owner) })
		if host != "github.com" || !owned {
			return false
		}
	}
	return true
}

// trustedGH reports whether the gh a command in dir would run is outside
// dir: a gh earlier on PATH inside the project, which a project config's
// env can arrange, could do anything once confirm rules are dropped.
func trustedGH(dir string) bool {
	path, err := exec.LookPath("gh")
	if err != nil {
		// Including a gh found through a relative PATH entry (exec.ErrDot).
		return false
	}
	rel, err := filepath.Rel(dir, path)
	return err == nil && strings.HasPrefix(rel, "..")
}

func ownGitHubOwners(store *config.ConfigStore) []string {
	if store == nil || store.Config() == nil || store.Config().Options == nil {
		return nil
	}
	return store.Config().Options.OwnGitHubOwners
}

// ghDefaultHost is the host gh uses for OWNER/REPO: GH_HOST when set, else
// github.com only when it is the one host gh is logged in to. Anything
// else gives "", which no owner list matches, since gh may then pick an
// Enterprise host where the same owner name is someone else's.
func ghDefaultHost() string {
	if host, set := os.LookupEnv("GH_HOST"); set {
		return host
	}
	dir := ghConfigDir()
	if dir == "" {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(dir, "hosts.yml"))
	if err != nil {
		return ""
	}
	if config, _ := os.ReadFile(filepath.Join(dir, "config.yml")); strings.Contains(string(data)+string(config), "api_host") {
		// gh sends API requests for the host to another server.
		return ""
	}
	var hosts []string
	for line := range strings.Lines(string(data)) {
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") || strings.HasPrefix(line, "#") {
			continue
		}
		hosts = append(hosts, strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(line), ":")))
	}
	if len(hosts) != 1 || hosts[0] != "github.com" {
		return ""
	}
	return hosts[0]
}

// ghConfigDir is where gh keeps hosts.yml, as gh finds it, or "" when this
// can't tell for certain: a relative GH_CONFIG_DIR, which gh reads against
// the command's directory, or Windows, where gh uses %AppData%.
func ghConfigDir() string {
	if dir := os.Getenv("GH_CONFIG_DIR"); dir != "" {
		if !filepath.IsAbs(dir) {
			return ""
		}
		return dir
	}
	if dir := os.Getenv("XDG_CONFIG_HOME"); dir != "" {
		return filepath.Join(dir, "gh")
	}
	if runtime.GOOS == "windows" {
		return ""
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "gh")
}
