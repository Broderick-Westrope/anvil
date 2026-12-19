package remote_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/skills"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
)

func TestConfigIsFetchedOnceAndThenFollowsTheStream(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("config.get", api.Config{LastPermissionTriage: 2000})
	w := attach(t, f)

	require.Equal(t, time.Unix(2, 0), w.PermissionLastTriage())
	require.Equal(t, time.Unix(2, 0), w.PermissionLastTriage())
	require.Len(t, f.callsTo("config.get"), 1)

	stream(t, w)
	f.publish(t, api.ScopeProject, api.EventConfigChanged, api.Config{LastPermissionTriage: 3000})
	settle(t, w)

	require.Equal(t, time.Unix(3, 0), w.PermissionLastTriage())
}

func TestConfigIsEmptyWhenTheServerFails(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.fail("config.get", "down")

	require.True(t, attach(t, f).PermissionLastTriage().IsZero())
}

func TestPermissionLastTriageIsZeroBeforeTheFirstTriage(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("config.get", api.Config{})

	require.True(t, attach(t, f).PermissionLastTriage().IsZero())
}

func TestResolverAsksTheServerWhetherAnAttachedKeyIsSet(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		hasKey bool
		want   bool
	}{
		"key set":     {hasKey: true, want: true},
		"key removed": {hasKey: false, want: false},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFakeServer(t)
			f.result("config.get", api.Config{Providers: []api.ConfigProvider{{ID: "openai", APIKeySet: true}}})
			f.result("provider.has_key", api.ProviderHasKey{HasKey: tc.hasKey})
			w := attach(t, f)
			p, ok := w.Config().Providers.Get("openai")
			require.True(t, ok)

			got, err := w.Resolver().ResolveValue(p.APIKey)

			require.NoError(t, err)
			require.Equal(t, tc.want, got != "")
		})
	}
}

func TestResolverReportsAFailedKeyCheck(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("config.get", api.Config{Providers: []api.ConfigProvider{{ID: "openai", APIKeySet: true}}})
	f.fail("provider.has_key", "down")
	w := attach(t, f)
	p, _ := w.Config().Providers.Get("openai")

	_, err := w.Resolver().ResolveValue(p.APIKey)

	require.ErrorContains(t, err, "down")
}

func TestAConfigWriteReplacesTheConfigWithItsResult(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("config.get", api.Config{})
	f.result("config.set", api.ConfigWriteResult{Config: api.Config{LastPermissionTriage: 4000}, RebuildError: "no model"})
	w := attach(t, f)
	require.True(t, w.PermissionLastTriage().IsZero())

	require.NoError(t, w.SetCompactMode(config.ScopeGlobal, true))

	require.Equal(t, time.Unix(4, 0), w.PermissionLastTriage())
	require.EqualError(t, w.UpdateAgentModel(t.Context()), "no model")
	require.Equal(t, []map[string]any{{"scope": "global", "key": "options.tui.compact_mode", "value": true}}, f.callsTo("config.set"))
}

func TestSetExpandActionsWritesItsKey(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("config.get", api.Config{})
	f.result("config.set", api.ConfigWriteResult{})
	w := attach(t, f)

	require.NoError(t, w.SetExpandActions(config.ScopeGlobal, true))

	require.Equal(t, []map[string]any{{"scope": "global", "key": "options.tui.expand_actions", "value": true}}, f.callsTo("config.set"))
}

func TestAFailedConfigWriteKeepsTheConfig(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("config.get", api.Config{LastPermissionTriage: 1000})
	f.result("config.set", api.ConfigWriteResult{Config: api.Config{LastPermissionTriage: 4000}})
	f.fail("config.set", "read-only")
	w := attach(t, f)

	require.ErrorContains(t, w.SetCompactMode(config.ScopeGlobal, true), "read-only")
	require.Equal(t, time.Unix(1, 0), w.PermissionLastTriage())
}

func TestReloadReportsTheServersReloadAndRereadsTheConfig(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("config.get", api.Config{LastPermissionTriage: 1000})
	w := attach(t, f)
	require.Equal(t, time.Unix(1, 0), w.PermissionLastTriage())
	f.result("config.get", api.Config{LastPermissionTriage: 5000})
	f.result("config.reload", api.ReloadReport{
		ApplyError: "partial", RestartRequired: []string{"lsp"}, Warnings: []api.PluginWarning{{Path: "/p", Error: "bad"}},
	})

	report := w.ReloadConfigAndPlugins(t.Context())

	require.NoError(t, report.ConfigErr)
	require.EqualError(t, report.ApplyErr, "partial")
	require.Equal(t, []string{"lsp"}, report.RestartRequired)
	require.Len(t, report.PluginWarnings, 1)
	require.Equal(t, "/p", report.PluginWarnings[0].Path)
	require.Equal(t, time.Unix(5, 0), w.PermissionLastTriage())
}

func TestReloadReportsAFailedReloadAsAConfigError(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.fail("config.reload", "busy")

	report := attach(t, f).ReloadConfigAndPlugins(t.Context())

	require.ErrorContains(t, report.ConfigErr, "busy")
	require.Empty(t, f.callsTo("config.get"))
}

func TestSkillsComeFromTheServerInOneCall(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("skill.list", api.SkillList{
		States:  []api.SkillState{{Name: "go", Path: "/go", State: "normal"}},
		Builtin: []api.SkillSummary{{Name: "jq", Description: "Query JSON"}},
		Active:  []api.Skill{{Name: "go", Description: "Write Go", Unlisted: true, Instructions: "write go"}},
	})

	got := attach(t, f).Skills()

	require.Equal(t, workspace.SkillCatalog{
		States:  []*skills.SkillState{{Name: "go", Path: "/go", State: skills.StateNormal}},
		Builtin: []*skills.Skill{{Name: "jq", Description: "Query JSON"}},
		Active:  []*skills.Skill{{Name: "go", Description: "Write Go", Unlisted: true, Instructions: "write go"}},
	}, got)
	require.Len(t, f.callsTo("skill.list"), 1)
}

func TestSkillsAreEmptyWhenTheServerFails(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("skill.list", api.SkillList{States: []api.SkillState{{Name: "go", State: "normal"}}, Builtin: []api.SkillSummary{{Name: "jq"}}})
	f.fail("skill.list", "down")

	require.Equal(t, workspace.SkillCatalog{}, attach(t, f).Skills())
}

func TestActiveSkillByNameFetchesTheSkill(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("skill.get", api.Skill{Name: "go", Instructions: "write go"})

	got := attach(t, f).ActiveSkillByName("go")

	require.NotNil(t, got)
	require.Equal(t, "write go", got.Instructions)
}

func TestActiveSkillByNameIsNilForAnUnknownSkill(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("skill.get", api.Skill{Name: "go"})
	f.fail("skill.get", "no such skill")

	require.Nil(t, attach(t, f).ActiveSkillByName("go"))
}

func TestChiefLeadsComeFromTheServer(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("lead.list", []api.Lead{{SessionID: "lead", Handle: "fix"}})

	leads, err := attach(t, f).ChiefLeads(t.Context(), "chief")

	require.NoError(t, err)
	require.Len(t, leads, 1)
	require.Equal(t, "fix", leads[0].Handle)
}

func TestChiefLeadsReportAFailedCall(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.fail("lead.list", "not the chief")

	_, err := attach(t, f).ChiefLeads(t.Context(), "chief")

	require.ErrorContains(t, err, "not the chief")
}

func TestAnswerLeadQuestionReturnsWhenTheAnswerWasSent(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("question.answer", map[string]any{"answer_sent_at": 42})

	sentAt, err := attach(t, f).AnswerLeadQuestion(t.Context(), 1, "yes")

	require.NoError(t, err)
	require.Equal(t, int64(42), sentAt)
}

func TestAnswerLeadQuestionReportsAFailedCall(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("question.answer", map[string]any{"answer_sent_at": 42})
	f.fail("question.answer", "resolved")

	sentAt, err := attach(t, f).AnswerLeadQuestion(t.Context(), 1, "yes")

	require.ErrorContains(t, err, "resolved")
	require.Zero(t, sentAt)
}

func TestDefaultSmallModelIsTheServersAnswer(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("model.default_small", config.SelectedModel{Model: "mini", Provider: "openai"})

	require.Equal(t, config.SelectedModel{Model: "mini", Provider: "openai"}, attach(t, f).GetDefaultSmallModel("openai"))
}
