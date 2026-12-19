package permission_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/permission"
)

type grantCarrier interface {
	ExportSessionGrants() []permission.SessionGrants
	ImportSessionGrants(grants []permission.SessionGrants)
}

func TestSessionGrantsSurviveExportAndImport(t *testing.T) {
	t.Parallel()
	before := permission.NewPermissionService(t.TempDir(), config.YoloOff, nil, nil)
	before.AutoApproveSession("s1")
	require.NoError(t, before.GrantSession("s2", "bash", "git status *", config.PermissionAllow))
	require.NoError(t, before.GrantSession("s1", "view", "", config.PermissionAllow))

	exported := before.(grantCarrier).ExportSessionGrants()
	require.Equal(t, []permission.SessionGrants{
		{SessionID: "s1", AutoApprove: true, Rules: []config.PermissionRule{{ToolPattern: "view", Action: config.PermissionAllow}}},
		{SessionID: "s2", Rules: []config.PermissionRule{{ToolPattern: "bash", SubRules: []config.PermissionSubRule{{InputPattern: "git status *", Action: config.PermissionAllow}}}}},
	}, exported)

	after := permission.NewPermissionService(t.TempDir(), config.YoloOff, nil, nil)
	after.(grantCarrier).ImportSessionGrants(exported)
	require.Equal(t, exported, after.(grantCarrier).ExportSessionGrants())
}

func TestASessionImportedWithoutGrantsIsNotExported(t *testing.T) {
	t.Parallel()
	service := permission.NewPermissionService(t.TempDir(), config.YoloOff, nil, nil)

	service.(grantCarrier).ImportSessionGrants([]permission.SessionGrants{
		{SessionID: "s1", Rules: []config.PermissionRule{}},
		{SessionID: "s2"},
	})

	require.Empty(t, service.(grantCarrier).ExportSessionGrants())
}
