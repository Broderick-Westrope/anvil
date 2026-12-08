package shell

import (
	"context"
	"slices"
	"strings"
)

// isolatedEnvKey carries the root session of an isolated environment.
type isolatedEnvKey struct{}

// WithIsolatedEnv marks ctx's tools as working in an environment of their
// own, rooted at rootSessionID: the variables shells and hooks see leave
// out HERDR_* and name rootSessionID as ANVIL_ROOT_SESSION_ID, so scripts
// that act on the current tab or root session can't reach the session
// above it. The chief's leads and their specialists run so.
func WithIsolatedEnv(ctx context.Context, rootSessionID string) context.Context {
	return context.WithValue(ctx, isolatedEnvKey{}, rootSessionID)
}

// IsolatedEnvRoot is the root session of ctx's isolated environment, or ""
// when it isn't isolated.
func IsolatedEnvRoot(ctx context.Context) string {
	root, _ := ctx.Value(isolatedEnvKey{}).(string)
	return root
}

// ScopeEnv returns env as ctx's tools should see it: without HERDR_* in an
// isolated environment, and unchanged otherwise.
func ScopeEnv(ctx context.Context, env []string) []string {
	if IsolatedEnvRoot(ctx) == "" {
		return env
	}
	return slices.DeleteFunc(slices.Clone(env), func(kv string) bool { return strings.HasPrefix(kv, "HERDR_") })
}
