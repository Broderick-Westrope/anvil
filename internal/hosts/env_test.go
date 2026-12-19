package hosts_test

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/stretchr/testify/require"
)

var baseEnv = []string{"PATH=/bin", "HOME=/home/b", "SSH_AUTH_SOCK=/tmp/agent.1"}

func TestTheEnvDigestChangesWithEachVariableAHostTakes(t *testing.T) {
	t.Parallel()
	base := hosts.EnvDigest(baseEnv)
	changes := map[string]string{
		"PATH":              "PATH=/usr/bin",
		"SSH_AUTH_SOCK":     "SSH_AUTH_SOCK=/tmp/agent.2",
		"DIRENV_DIFF":       "DIRENV_DIFF=abc",
		"VIRTUAL_ENV":       "VIRTUAL_ENV=/venv",
		"IN_NIX_SHELL":      "IN_NIX_SHELL=impure",
		"AWS_PROFILE":       "AWS_PROFILE=prod",
		"AWS_REGION":        "AWS_REGION=eu-west-1",
		"AWS_SESSION_TOKEN": "AWS_SESSION_TOKEN=t",
		"GITHUB_TOKEN":      "GITHUB_TOKEN=gh",
	}
	for name, kv := range changes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := append([]string{kv}, baseEnv...)
			require.NotEqual(t, base, hosts.EnvDigest(env))
		})
	}
}

func TestTheEnvDigestIgnoresOtherVariablesAndOrder(t *testing.T) {
	t.Parallel()
	base := hosts.EnvDigest(baseEnv)
	others := map[string][]string{
		"unlisted variable": append([]string{"TERM=xterm", "HOME=/other"}, baseEnv...),
		"AWS in the middle": append([]string{"XAWS_KEY=1"}, baseEnv...),
		"reordered":         {"SSH_AUTH_SOCK=/tmp/agent.1", "HOME=/home/b", "PATH=/bin"},
	}
	for name, env := range others {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, base, hosts.EnvDigest(env))
		})
	}
}

func TestTheEnvDigestIgnoresRotatedAWSCredentials(t *testing.T) {
	t.Parallel()
	creds := func(n string) []string {
		return append([]string{
			"AWS_ACCESS_KEY_ID=ASIA" + n, "AWS_SECRET_ACCESS_KEY=secret" + n, "AWS_SESSION_TOKEN=token" + n,
			"AWS_SECURITY_TOKEN=token" + n, "AWS_CREDENTIAL_EXPIRATION=2026-12-19T0" + n,
		}, baseEnv...)
	}

	require.Equal(t, hosts.EnvDigest(creds("1")), hosts.EnvDigest(creds("2")))
}

func TestEnvWarningSaysWhenTheHostStartedFromAnotherEnvironment(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		hostDigest string
		want       string
	}{
		"same environment":      {hostDigest: hosts.EnvDigest(baseEnv), want: ""},
		"older host, no digest": {hostDigest: "", want: ""},
		"another environment": {
			hostDigest: hosts.EnvDigest([]string{"PATH=/elsewhere"}),
			want:       "this host started from a different shell environment; restart it to pick up yours",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, hosts.EnvWarning(api.Endpoint{EnvDigest: tc.hostDigest}, baseEnv))
		})
	}
}
