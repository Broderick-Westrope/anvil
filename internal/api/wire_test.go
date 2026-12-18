package api_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/api"
)

func TestHostWireAdditionsUseTheCataloguesNames(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		value any
		want  string
	}{
		"endpoint": {
			value: api.Endpoint{DirID: "1:2", SessionIDs: []string{"s1"}, EnvDigest: "abc"},
			want:  `{"pid":0,"socket":"","working_dir":"","build_id":"","protocol":0,"dir_id":"1:2","session_ids":["s1"],"env_digest":"abc"}`,
		},
		"permission": {
			value: api.PermissionRequest{RootSessionID: "root", Audience: api.Audience{ClientIDs: []string{"tui"}}},
			want:  `{"id":"","session_id":"","tool_call_id":"","tool_name":"","description":"","action":"","path":"","input":"","root_session_id":"root","audience":["tui"]}`,
		},
		"notification": {
			value: api.Notification{Type: "run_failed", Audience: api.Audience{All: true}},
			want:  `{"session_id":"","session_title":"","type":"run_failed","audience":"all"}`,
		},
		"instance": {
			value: api.InstanceState{
				BuildID:         "b1",
				UpdateAvailable: &api.UpdateAvailable{Version: "v2"},
				UpdateReady:     &api.UpdateReady{BuildID: "b2", Jobs: []api.Job{}},
			},
			want: `{"ready":false,"busy":false,"foreground_busy":false,"queued_total":0,"diagrams_enabled":false,"draining":false,"build_id":"b1","update_available":{"version":"v2"},"update_ready":{"build_id":"b2","jobs":[]}}`,
		},
		"wrong host error": {
			value: api.Error{Reason: api.ReasonWrongHost, Message: "m", Endpoint: &api.Endpoint{Key: "k"}},
			want:  `{"reason":"wrong_host","message":"m","endpoint":{"pid":0,"socket":"","working_dir":"","build_id":"","protocol":0,"key":"k"}}`,
		},
		"restarting reason": {
			value: api.Error{Reason: api.ReasonRestarting},
			want:  `{"reason":"restarting","message":""}`,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := json.Marshal(tc.value)
			require.NoError(t, err)
			require.JSONEq(t, tc.want, string(got))
		})
	}
}

func TestAudienceRoundTrips(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		wire string
		want api.Audience
	}{
		"everyone":    {wire: `"all"`, want: api.Audience{All: true}},
		"two clients": {wire: `["a","b"]`, want: api.Audience{ClientIDs: []string{"a", "b"}}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var got api.Audience
			require.NoError(t, json.Unmarshal([]byte(tc.wire), &got))
			require.Equal(t, tc.want, got)
			back, err := json.Marshal(got)
			require.NoError(t, err)
			require.JSONEq(t, tc.wire, string(back))
		})
	}
}

func TestAudienceRefusesAnotherString(t *testing.T) {
	t.Parallel()
	var got api.Audience
	require.Error(t, json.Unmarshal([]byte(`"some"`), &got))
}

func TestAnAbsentAudienceIsOmitted(t *testing.T) {
	t.Parallel()
	got, err := json.Marshal(api.Notification{Type: "x"})
	require.NoError(t, err)
	require.NotContains(t, string(got), "audience")
}
