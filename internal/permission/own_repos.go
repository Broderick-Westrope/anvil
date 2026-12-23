package permission

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/permission/ghtarget"
	"gopkg.in/yaml.v3"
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
// certain, a config file doesn't parse, or one sets api_host or
// http_unix_socket. defaultHost is the host gh uses for OWNER/REPO:
// GH_HOST when set, else github.com when it is the one host gh is logged in
// to, else "", since gh may then pick an Enterprise host where the same
// owner name is someone else's.
func ghHost() (defaultHost string, known bool) {
	dir := ghConfigDir()
	if dir == "" {
		return "", false
	}
	var hostNames []string
	for _, file := range []string{"hosts.yml", "config.yml"} {
		data, err := os.ReadFile(filepath.Join(dir, file))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		var doc yaml.Node
		if err != nil || yaml.Unmarshal(data, &doc) != nil || redirects(&doc) {
			return "", false
		}
		if file == "config.yml" && slices.Contains(topKeys(&doc), "hosts") {
			// gh reads hosts here before hosts.yml.
			return "", false
		}
		if file == "hosts.yml" {
			hostNames = topKeys(&doc)
		}
	}
	if host, set := os.LookupEnv("GH_HOST"); set {
		return host, true
	}
	if len(hostNames) != 1 || hostNames[0] != "github.com" {
		return "", true
	}
	return "github.com", true
}

// redirects reports whether a gh config sets, at any depth, a key that
// sends requests somewhere other than the host they name (gh writes them
// empty by default), or has a key it can't read as plain text (a tag such
// as !!binary can spell any name).
func redirects(node *yaml.Node) bool {
	if node.Kind == yaml.MappingNode {
		// A mapping's content alternates key and value.
		for i := 0; i < len(node.Content); i += 2 {
			key, value := node.Content[i], node.Content[i+1]
			if key.Kind != yaml.ScalarNode || key.Tag != "!!str" {
				return true
			}
			unset := value.Kind == yaml.ScalarNode && (value.Tag == "!!null" || value.Value == "")
			if (key.Value == "api_host" || key.Value == "http_unix_socket") && !unset {
				return true
			}
		}
	}
	return slices.ContainsFunc(node.Content, redirects)
}

// topKeys returns the keys of a document's top-level mapping.
func topKeys(doc *yaml.Node) []string {
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil
	}
	var keys []string
	content := doc.Content[0].Content
	for i := 0; i < len(content); i += 2 {
		keys = append(keys, content[i].Value)
	}
	return keys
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
