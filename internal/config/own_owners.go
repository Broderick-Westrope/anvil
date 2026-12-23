package config

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"

	"github.com/tidwall/gjson"
)

// loadTrustedOwnGitHubOwners reads options.own_github_owners from the
// trusted paths. It is user-only: a repository's config naming owners would
// lift confirm rules on their repositories.
func loadTrustedOwnGitHubOwners(paths []string) ([]string, error) {
	options, err := loadTrustedBlock(paths, "options")
	if err != nil || options == nil {
		return nil, err
	}
	value := gjson.GetBytes(options, "own_github_owners")
	if !value.Exists() {
		return nil, nil
	}
	var owners []string
	if err := json.Unmarshal([]byte(value.Raw), &owners); err != nil {
		return nil, fmt.Errorf("options.own_github_owners must be a list of names: %w", err)
	}
	return owners, nil
}

// applyTrustedOwnGitHubOwners replaces whatever the full merge produced for
// options.own_github_owners with the trusted value.
func (c *Config) applyTrustedOwnGitHubOwners(trusted []string) {
	if !slices.Equal(c.Options.OwnGitHubOwners, trusted) {
		slog.Warn("Ignoring own_github_owners from project config; it is only read from user-level config")
	}
	c.Options.OwnGitHubOwners = trusted
}
