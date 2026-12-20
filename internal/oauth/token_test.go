package oauth

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLoginRequired(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		err  error
		want bool
	}{
		"invalid grant":           {err: &TokenExchangeError{StatusCode: 400, Body: `{"error":"invalid_grant"}`}, want: true},
		"revoked, wrapped":        {err: fmt.Errorf("refresh: %w", &TokenExchangeError{StatusCode: 401, Body: "token revoked"}), want: true},
		"a server error":          {err: &TokenExchangeError{StatusCode: 503, Body: "unavailable"}},
		"not an exchange failure": {err: errors.New("dial tcp: connection refused")},
		"nil":                     {},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, LoginRequired(tc.err))
		})
	}
}
