package permission

import (
	"slices"
	"strings"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/permission/ghtarget"
)

// ownRepo reports whether confirm rules don't hold the request: a bash
// command that is one plain gh write to repositories whose owner is in
// owners. The user's own repositories are theirs to change under yolo.
func ownRepo(opts CreatePermissionRequest, owners []string) bool {
	if len(owners) == 0 || opts.ToolName != "bash" {
		return false
	}
	repos, ok := ghtarget.Repos(opts.Input)
	return ok && !slices.ContainsFunc(repos, func(repo ghtarget.Repo) bool { return !ownedBy(repo, owners) })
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
