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
// owner is in owners. ghHost reads gh's config (see ghHost), and trusted
// checks the gh the command would run.
func ownRepo(opts CreatePermissionRequest, owners []string, ghHost func() (string, bool), trusted func(dir string) bool) bool {
	if len(owners) == 0 || opts.ToolName != "bash" || !trusted(opts.Path) {
		return false
	}
	repos, ok := ghtarget.Repos(opts.Input)
	if !ok {
		return false
	}
	defaultHost, known := ghHost()
	if !known {
		return false
	}
	for _, repo := range repos {
		host := repo.Host
		if host == "" {
			host = defaultHost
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
// env can arrange, could do anything once confirm rules are dropped. A
// relative PATH entry is read against the command's directory, which this
// lookup can't follow, so any makes it untrusted.
func trustedGH(dir string) bool {
	for _, entry := range filepath.SplitList(os.Getenv("PATH")) {
		if !filepath.IsAbs(entry) {
			return false
		}
	}
	path, err := exec.LookPath("gh")
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(dir, path)
	return err == nil && (rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func ownGitHubOwners(store *config.ConfigStore) []string {
	if store == nil || store.Config() == nil || store.Config().Options == nil {
		return nil
	}
	return store.Config().Options.OwnGitHubOwners
}

// ghHost reads gh's config. known is false when it can't be trusted to
// send github.com requests to github.com: its directory can't be told for
// certain, or a config file sets api_host (or uses escapes that could spell
// it). defaultHost is the host gh uses for OWNER/REPO: GH_HOST when set,
// else github.com when it is the one host gh is logged in to, else "",
// since gh may then pick an Enterprise host where the same owner name is
// someone else's.
func ghHost() (defaultHost string, known bool) {
	dir := ghConfigDir()
	if dir == "" {
		return "", false
	}
	hosts, _ := os.ReadFile(filepath.Join(dir, "hosts.yml"))
	config, _ := os.ReadFile(filepath.Join(dir, "config.yml"))
	if text := string(hosts) + string(config); strings.Contains(text, "api_host") || strings.Contains(text, "\\") {
		return "", false
	}
	if host, set := os.LookupEnv("GH_HOST"); set {
		return host, true
	}
	var names []string
	for line := range strings.Lines(string(hosts)) {
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") || strings.HasPrefix(line, "#") {
			continue
		}
		names = append(names, strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(line), ":")))
	}
	if len(names) != 1 || names[0] != "github.com" {
		return "", true
	}
	return names[0], true
}

// ghConfigDir is where gh keeps its config, as gh finds it, or "" when this
// can't tell for certain: a relative GH_CONFIG_DIR or XDG_CONFIG_HOME, which
// gh reads against the command's directory, or Windows, where gh uses
// %AppData%.
func ghConfigDir() string {
	if dir := os.Getenv("GH_CONFIG_DIR"); dir != "" {
		return absOrEmpty(dir)
	}
	if dir := os.Getenv("XDG_CONFIG_HOME"); dir != "" {
		return absOrEmpty(filepath.Join(dir, "gh"))
	}
	if runtime.GOOS == "windows" {
		return ""
	}
	home, _ := os.UserHomeDir()
	return absOrEmpty(filepath.Join(home, ".config", "gh"))
}

func absOrEmpty(dir string) string {
	if !filepath.IsAbs(dir) {
		return ""
	}
	return dir
}
