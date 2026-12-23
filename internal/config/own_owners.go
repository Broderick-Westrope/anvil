package config

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"slices"

	"github.com/tidwall/gjson"
)

// loadTrustedOwnGitHubOwners reads options.own_github_owners from paths, the
// last path that sets it winning. It is user-only: a repository's config
// naming owners would lift confirm rules on their repositories.
func loadTrustedOwnGitHubOwners(paths []string) ([]string, error) {
	var owners []string
	for _, path := range paths {
		if path == "" {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("failed to open config file %s: %w", path, err)
		}
		if len(data) == 0 {
			continue
		}
		value := gjson.GetBytes(data, "options.own_github_owners")
		if !value.Exists() || value.Type == gjson.Null {
			continue
		}
		var list []string
		if err := json.Unmarshal([]byte(value.Raw), &list); err != nil {
			return nil, fmt.Errorf("options.own_github_owners in %s must be a list of names: %w", path, err)
		}
		owners = list
	}
	return owners, nil
}

// applyTrustedOwnGitHubOwners replaces whatever the full merge produced for
// options.own_github_owners with the trusted value.
func (c *Config) applyTrustedOwnGitHubOwners(trusted []string) {
	if c.Options == nil {
		if len(trusted) == 0 {
			return
		}
		c.Options = &Options{}
	}
	if !slices.Equal(c.Options.OwnGitHubOwners, trusted) {
		slog.Warn("Ignoring own_github_owners from project config; it is only read from user-level config")
	}
	c.Options.OwnGitHubOwners = trusted
}
