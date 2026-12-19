package agent

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/hooks"
	"github.com/stretchr/testify/require"
)

func TestMergeRetargetResultsKeepsEachHooksLaterRun(t *testing.T) {
	t.Parallel()

	pass1 := hooks.AggregateResult{HookCount: 3, Reason: "r1", Context: "c1", UpdatedInput: `{"a":1}`, Hooks: []hooks.HookInfo{
		{Name: "guard", Matcher: "^view$", Skipped: true},
		{Name: "only-first", Matcher: "^view$"},
		{Name: "twin", Matcher: ".*", Reason: "first twin"},
	}}
	pass2 := hooks.AggregateResult{HookCount: 2, Context: "c2", Hooks: []hooks.HookInfo{
		{Name: "guard", Matcher: "^view$", Decision: "allow"},
		{Name: "guard", Matcher: "^bash$"},
	}}

	merged := mergeRetargetResults(pass1, pass2)

	require.Equal(t, []hooks.HookInfo{
		{Name: "only-first", Matcher: "^view$"},
		{Name: "twin", Matcher: ".*", Reason: "first twin"},
		{Name: "guard", Matcher: "^view$", Decision: "allow"},
		{Name: "guard", Matcher: "^bash$"},
	}, merged.Hooks, "the rerun guard keeps its second run; other hooks stay")
	require.Equal(t, 5, merged.HookCount)
	require.Equal(t, "r1", merged.Reason)
	require.Equal(t, "c1\nc2", merged.Context)
	require.Equal(t, `{"a":1}`, merged.UpdatedInput)
	require.True(t, merged.Retarget)
}

func TestMergeRetargetResultsKeepsTwinsWithinAPass(t *testing.T) {
	t.Parallel()

	twins := []hooks.HookInfo{{Name: "same", Matcher: "^x$", Reason: "one"}, {Name: "same", Matcher: "^x$", Reason: "two"}}

	merged := mergeRetargetResults(hooks.AggregateResult{}, hooks.AggregateResult{Hooks: twins})

	require.Equal(t, twins, merged.Hooks)
}
