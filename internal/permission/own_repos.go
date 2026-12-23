package permission

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/gitsafe"
	"github.com/Broderick-Westrope/anvil/internal/permission/ghtarget"
)

const remotesTimeout = 2 * time.Second

// ownRepoInputs returns the inputs that are gh commands acting only on
// repositories whose owner is in owners. Confirm rules don't hold those:
// the user's own repositories are theirs to change under yolo. remotes
// reads the git remotes of dir, the directory the command runs in.
func ownRepoInputs(inputs []string, owners []string, dir string, remotes func(dir string) ([]ghtarget.Remote, error)) map[string]bool {
	if len(owners) == 0 {
		return nil
	}
	dirKnown := !slices.ContainsFunc(inputs, movesDefaultRepo) && os.Getenv("GH_REPO") == ""
	readRemotes := func() ([]ghtarget.Remote, error) {
		if !dirKnown || dir == "" {
			return nil, errUnknownDir
		}
		return remotes(dir)
	}
	own := map[string]bool{}
	for _, input := range inputs {
		repos, ok := ghtarget.Repos(input, readRemotes)
		if !ok {
			continue
		}
		if !slices.ContainsFunc(repos, func(repo ghtarget.Repo) bool { return !ownedBy(repo, owners) }) {
			own[input] = true
		}
	}
	return own
}

var errUnknownDir = errors.New("the command may act on another repository than its directory's")

// movesDefaultRepo reports whether a segment can change which repository a
// gh command that names none acts on: by moving the shell to another
// directory, or by setting GH_REPO or GH_HOST, which segment.Split also
// strips from the gh command it prefixes.
func movesDefaultRepo(input string) bool {
	word, _, _ := strings.Cut(strings.TrimSpace(input), " ")
	return word == "cd" || word == "pushd" || word == "popd" ||
		strings.Contains(input, "GH_REPO") || strings.Contains(input, "GH_HOST")
}

func ownedBy(repo ghtarget.Repo, owners []string) bool {
	return slices.ContainsFunc(owners, func(owner string) bool { return strings.EqualFold(owner, repo.Owner) })
}

func ownGitHubOwners(store *config.ConfigStore) []string {
	if store == nil || store.Config() == nil || store.Config().Options == nil {
		return nil
	}
	return store.Config().Options.OwnGitHubOwners
}

// gitRemotes reads dir's remotes and the gh-resolved choice of each.
func gitRemotes(dir string) ([]ghtarget.Remote, error) {
	ctx, cancel := context.WithTimeout(context.Background(), remotesTimeout)
	defer cancel()
	args := append(slices.Clone(gitsafe.Config), "config", "--get-regexp", `^remote\.`)
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), gitsafe.ReadEnv)
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return parseRemotes(out), nil
}

func parseRemotes(out []byte) []ghtarget.Remote {
	byName := map[string]*ghtarget.Remote{}
	var names []string
	for line := range bytes.Lines(out) {
		key, value, _ := strings.Cut(strings.TrimSpace(string(line)), " ")
		rest, ok := strings.CutPrefix(key, "remote.")
		if !ok {
			continue
		}
		dot := strings.LastIndex(rest, ".")
		if dot < 0 {
			continue
		}
		name, field := rest[:dot], rest[dot+1:]
		remote, seen := byName[name]
		if !seen {
			remote = &ghtarget.Remote{Name: name}
			byName[name] = remote
			names = append(names, name)
		}
		switch field {
		case "url":
			remote.URL = value
		case "gh-resolved":
			remote.Resolved = value
		}
	}
	remotes := make([]ghtarget.Remote, 0, len(names))
	for _, name := range names {
		remotes = append(remotes, *byName[name])
	}
	return remotes
}
