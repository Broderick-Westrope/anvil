package hosts

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"

	"github.com/Broderick-Westrope/anvil/internal/api"
)

// digestVars are the variables whose values a host's tools depend on and
// a shell commonly changes: a stale SSH_AUTH_SOCK breaks git push with no
// clue why.
var digestVars = []string{"PATH", "SSH_AUTH_SOCK", "DIRENV_DIFF", "VIRTUAL_ENV", "IN_NIX_SHELL", "GITHUB_TOKEN"}

// digestPrefixes are the families of variables digested whole.
var digestPrefixes = []string{"AWS_"}

// EnvDigest hashes the values in environ that a host takes from the client
// that starts it, so two environments that would run tools alike match.
func EnvDigest(environ []string) string {
	var picked []string
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		if slices.Contains(digestVars, name) || slices.ContainsFunc(digestPrefixes, func(p string) bool {
			return strings.HasPrefix(name, p)
		}) {
			picked = append(picked, kv)
		}
	}
	slices.Sort(picked)
	sum := sha256.Sum256([]byte(strings.Join(picked, "\x00")))
	return hex.EncodeToString(sum[:16])
}

// EnvWarning returns what to tell a client whose environment differs from
// the one ep's host started with, or "" when they match or the host
// predates digests.
func EnvWarning(ep api.Endpoint, environ []string) string {
	if ep.EnvDigest == "" || ep.EnvDigest == EnvDigest(environ) {
		return ""
	}
	return "this host started from a different shell environment; restart it to pick up yours"
}
