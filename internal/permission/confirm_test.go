package permission

import (
	"path/filepath"
	"testing"
	"testing/synctest"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/stretchr/testify/require"
)

func confirmRules() []config.PermissionRule {
	return []config.PermissionRule{{ToolPattern: "bash", SubRules: []config.PermissionSubRule{
		{InputPattern: "*", Action: config.PermissionAsk},
		{InputPattern: "gh pr comment *", Action: config.PermissionConfirm},
	}}}
}

func TestConfirmPromptsUnderYoloStandard(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		grant   bool
		granted bool
	}{
		{name: "granted", grant: true, granted: true},
		{name: "denied", grant: false, granted: false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				h := newYoloBouncerHarness(t, nil, "", config.YoloStandard, confirmRules())
				done := requestAsync(testCtx(t), h.svc, h.req("call", "gh pr comment 7 --body hi"))
				perm := waitPrompt(t, h.events)
				require.Equal(t, "gh pr comment 7 --body hi", perm.Input)
				if tt.grant {
					h.svc.Grant(perm)
				} else {
					h.svc.Deny(perm, "")
				}
				r := waitResult(t, done)
				require.NoError(t, r.err)
				require.Equal(t, tt.granted, r.result.Granted)
				decisions := h.rec.snapshot()
				require.Len(t, decisions, 1)
				require.Equal(t, DecisionSourceHuman, decisions[0].DecidedBy)
			})
		})
	}
}

func TestConfirmLeavesPlainAskToYolo(t *testing.T) {
	t.Parallel()
	h := newYoloBouncerHarness(t, nil, "", config.YoloStandard, confirmRules())
	r, err := h.svc.Request(testCtx(t), h.req("call", "gh pr view 7"))
	require.NoError(t, err)
	require.True(t, r.Granted)
	require.Empty(t, h.events)
}

func TestConfirmInAnySegmentPrompts(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newYoloBouncerHarness(t, nil, "", config.YoloStandard, confirmRules())
		req := h.req("call", "gh pr view 7 && gh pr comment 7 --body hi")
		req.InputSegments = []string{"gh pr view 7", "gh pr comment 7 --body hi"}
		done := requestAsync(testCtx(t), h.svc, req)
		perm := waitPrompt(t, h.events)
		h.svc.Grant(perm)
		r := waitResult(t, done)
		require.NoError(t, r.err)
		require.True(t, r.result.Granted)
	})
}

func TestConfirmYoloFullStillBypasses(t *testing.T) {
	t.Parallel()
	h := newYoloBouncerHarness(t, nil, "", config.YoloFull, confirmRules())
	r, err := h.svc.Request(testCtx(t), h.req("call", "gh pr comment 7 --body hi"))
	require.NoError(t, err)
	require.True(t, r.Granted)
	require.Empty(t, h.events)
}

func TestConfirmNeverReachesTheBouncer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fake := &fakeBouncer{outcome: AssessAllow}
		h := newYoloBouncerHarness(t, fake, BouncerEnforce, config.YoloStandard, confirmRules())
		done := requestAsync(testCtx(t), h.svc, h.req("call", "gh pr comment 7 --body hi"))
		perm := waitPrompt(t, h.events)
		h.svc.Deny(perm, "")
		r := waitResult(t, done)
		require.NoError(t, r.err)
		require.False(t, r.result.Granted)
		require.Zero(t, fake.calls.Load())
	})
}

func TestConfirmIgnoresSessionGrants(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newYoloBouncerHarness(t, nil, "", config.YoloStandard, confirmRules())
		require.NoError(t, h.svc.GrantSession("session", "bash", "gh pr comment *", config.PermissionAllow))
		done := requestAsync(testCtx(t), h.svc, h.req("call", "gh pr comment 7 --body hi"))
		perm := waitPrompt(t, h.events)
		h.svc.Deny(perm, "")
		r := waitResult(t, done)
		require.NoError(t, r.err)
		require.False(t, r.result.Granted)
	})
}

func TestConfirmDeniedInAutoApprovedSession(t *testing.T) {
	t.Parallel()
	h := newYoloBouncerHarness(t, nil, "", config.YoloOff, confirmRules())
	h.svc.AutoApproveSession("session")

	r, err := h.svc.Request(testCtx(t), h.req("call", "gh pr comment 7 --body hi"))
	require.NoError(t, err)
	require.False(t, r.Granted)
	require.Contains(t, r.Reason, "needs the user's confirmation")
	require.Empty(t, h.events)
	decisions := h.rec.snapshot()
	require.Len(t, decisions, 1)
	require.Equal(t, DecisionSourceRule, decisions[0].DecidedBy)
	require.Equal(t, VerdictDeny, decisions[0].Verdict)

	r, err = h.svc.Request(testCtx(t), h.req("call2", "gh pr view 7"))
	require.NoError(t, err)
	require.True(t, r.Granted, "other requests stay auto-approved")
}

func TestConfirmLandingDuringTheBouncerStillPrompts(t *testing.T) {
	t.Parallel()
	t.Run("before a cached allow", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			fake := &fakeBouncer{outcome: AssessAllow}
			h := newBouncerHarness(t, fake, BouncerEnforce, nil, nil)
			r, err := h.svc.Request(testCtx(t), h.req("a", "make deploy"))
			require.NoError(t, err)
			require.True(t, r.Granted)

			h.svc.beforeAllowCache = func(CreatePermissionRequest) {
				h.svc.SetConfigRules([]config.PermissionRule{{ToolPattern: "bash", Action: config.PermissionConfirm}})
			}
			done := requestAsync(testCtx(t), h.svc, h.req("b", "make deploy"))
			perm := waitPrompt(t, h.events)
			require.NotEmpty(t, perm.ConfirmRule)
			h.svc.Deny(perm, "")
			require.False(t, waitResult(t, done).result.Granted)
		})
	})
	t.Run("while the bouncer assesses", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			fake := &fakeBouncer{outcome: AssessAllow, entered: make(chan AssessInput, 1), release: make(chan struct{})}
			h := newBouncerHarness(t, fake, BouncerEnforce, nil, nil)
			done := requestAsync(testCtx(t), h.svc, h.req("a", "make deploy"))
			waitEntered(t, fake)
			h.svc.SetConfigRules([]config.PermissionRule{{ToolPattern: "bash", Action: config.PermissionConfirm}})
			close(fake.release)
			perm := waitPrompt(t, h.events)
			require.NotEmpty(t, perm.ConfirmRule)
			h.svc.Deny(perm, "")
			require.False(t, waitResult(t, done).result.Granted)
		})
	})
}

func TestConfirmMarksThePrompt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newYoloBouncerHarness(t, nil, "", config.YoloOff, confirmRules())
		done := requestAsync(testCtx(t), h.svc, h.req("a", "gh pr view 7"))
		perm := waitPrompt(t, h.events)
		require.Empty(t, perm.ConfirmRule)
		h.svc.Grant(perm)
		waitResult(t, done)

		done = requestAsync(testCtx(t), h.svc, h.req("b", "gh pr comment 7 --body hi"))
		perm = waitPrompt(t, h.events)
		require.NotEmpty(t, perm.ConfirmRule)
		pending, ok := h.svc.PendingRequest()
		require.True(t, ok)
		require.NotEmpty(t, pending.ConfirmRule)
		require.NotEmpty(t, h.svc.PendingRequests()[0].ConfirmRule)
		h.svc.Deny(perm, "")
		waitResult(t, done)
	})
}

func TestConfirmHiddenBehindDenyStillDeniesInAutoApprovedSession(t *testing.T) {
	t.Parallel()
	rules := confirmRules()
	rules[0].SubRules = append(rules[0].SubRules, config.PermissionSubRule{InputPattern: "rm *", Action: config.PermissionDeny})
	h := newYoloBouncerHarness(t, nil, "", config.YoloOff, rules)
	h.svc.AutoApproveSession("session")
	req := h.req("call", "gh pr comment 7 --body hi; rm -rf /nowhere")
	req.InputSegments = []string{"gh pr comment 7 --body hi", "rm -rf /nowhere"}
	r, err := h.svc.Request(testCtx(t), req)
	require.NoError(t, err)
	require.False(t, r.Granted)

	req = h.req("call2", "rm -rf /nowhere")
	req.InputSegments = []string{"rm -rf /nowhere"}
	r, err = h.svc.Request(testCtx(t), req)
	require.NoError(t, err)
	require.False(t, r.Granted, "auto-approved sessions keep deny rules")
}

func TestConfirmToolLevelRule(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rules := []config.PermissionRule{{ToolPattern: "mcp_*_send_message", Action: config.PermissionConfirm}}
		h := newYoloBouncerHarness(t, nil, "", config.YoloStandard, rules)
		req := h.req("call", "")
		req.ToolName = "mcp_Slack_slack_send_message"
		done := requestAsync(testCtx(t), h.svc, req)
		perm := waitPrompt(t, h.events)
		h.svc.Deny(perm, "")
		require.False(t, waitResult(t, done).result.Granted)
	})
}

func TestConfirmDeniedForInheritedAutoApproval(t *testing.T) {
	t.Parallel()
	h := newYoloBouncerHarness(t, nil, "", config.YoloOff, confirmRules())
	h.svc.AutoApproveSession("parent")
	h.svc.InheritAutoApproveSession("parent", "session")
	r, err := h.svc.Request(testCtx(t), h.req("call", "gh pr comment 7 --body hi"))
	require.NoError(t, err)
	require.False(t, r.Granted)
}

func TestConfirmLandingWhileWaitingForThePromptSlotMarksThePrompt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newYoloBouncerHarness(t, nil, "", config.YoloOff, nil)
		h.svc.beforePromptLock = func(CreatePermissionRequest) {
			h.svc.SetConfigRules([]config.PermissionRule{{ToolPattern: "bash", Action: config.PermissionConfirm}})
		}
		done := requestAsync(testCtx(t), h.svc, h.req("a", "make deploy"))
		perm := waitPrompt(t, h.events)
		require.NotEmpty(t, perm.ConfirmRule)
		h.svc.Deny(perm, "")
		waitResult(t, done)
	})
}

func TestConfirmDenialNamesTheConfirmRule(t *testing.T) {
	t.Parallel()
	rules := confirmRules()
	rules[0].SubRules = append(rules[0].SubRules, config.PermissionSubRule{InputPattern: "rm *", Action: config.PermissionDeny})
	h := newYoloBouncerHarness(t, nil, "", config.YoloOff, rules)
	h.svc.AutoApproveSession("session")
	req := h.req("call", "gh pr comment 7 --body hi; rm -rf /nowhere")
	req.InputSegments = []string{"gh pr comment 7 --body hi", "rm -rf /nowhere"}
	r, err := h.svc.Request(testCtx(t), req)
	require.NoError(t, err)
	require.Equal(t, `rule "bash:gh pr comment *" needs the user's confirmation, and this session has nobody to ask`, r.Reason)
}

func TestConfirmForeverGrantRefusedAcrossScopes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	store := config.NewTestStoreWithDataPath(&config.Config{}, filepath.Join(dir, "anvil.json"))
	svc := NewPermissionService(dir, config.YoloOff, confirmRules(), store)
	err := svc.GrantForever("bash", "gh pr comment *", config.PermissionAllow, config.ScopeGlobal)
	require.ErrorContains(t, err, "would replace a confirm rule")
	require.NoError(t, svc.GrantForever("bash", "gh pr view *", config.PermissionAllow, config.ScopeGlobal))
}

func TestConfirmSurvivesALaterDenyInAutoApprovedSession(t *testing.T) {
	t.Parallel()
	rules := confirmRules()
	rules[0].SubRules = append(rules[0].SubRules, config.PermissionSubRule{InputPattern: "gh pr comment 7*", Action: config.PermissionDeny})
	h := newYoloBouncerHarness(t, nil, "", config.YoloOff, rules)
	h.svc.AutoApproveSession("session")
	r, err := h.svc.Request(testCtx(t), h.req("call", "gh pr comment 7 --body hi"))
	require.NoError(t, err)
	require.False(t, r.Granted)
	require.Contains(t, r.Reason, `"bash:gh pr comment *"`)
}
