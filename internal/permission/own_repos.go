package permission

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/permission/ghtarget"
)

// ownRepo reports whether confirm rules don't hold the request: a bash
// command that is one plain gh write to repositories on github.com whose
// owner is in owners. defaultHost is gh's default host, which a repository
// named without one is on.
func ownRepo(opts CreatePermissionRequest, owners []string, defaultHost func() string) bool {
	if len(owners) == 0 || opts.ToolName != "bash" {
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
	data, err := os.ReadFile(filepath.Join(ghConfigDir(), "hosts.yml"))
	if err != nil {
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

// ghConfigDir is where gh keeps hosts.yml, as gh finds it outside Windows.
// On Windows gh uses %AppData%, which this doesn't look in, so the default
// host is never taken to be github.com there.
func ghConfigDir() string {
	if dir := os.Getenv("GH_CONFIG_DIR"); dir != "" {
		return dir
	}
	if dir := os.Getenv("XDG_CONFIG_HOME"); dir != "" {
		return filepath.Join(dir, "gh")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "gh")
}
