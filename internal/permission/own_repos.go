package permission

import (
	"slices"
	"strings"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/permission/ghtarget"
)

// ownRepoInputs returns the inputs confirm rules don't hold: all of them
// when the request is a bash command that is one plain gh write to
// repositories whose owner is in owners, and none otherwise. The user's
// own repositories are theirs to change under yolo.
func ownRepoInputs(opts CreatePermissionRequest, inputs []string, owners []string) map[string]bool {
	if len(owners) == 0 || opts.ToolName != "bash" {
		return nil
	}
	repos, ok := ghtarget.Repos(opts.Input)
	if !ok || slices.ContainsFunc(repos, func(repo ghtarget.Repo) bool { return !ownedBy(repo, owners) }) {
		return nil
	}
	own := make(map[string]bool, len(inputs))
	for _, input := range inputs {
		own[input] = true
	}
	return own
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
