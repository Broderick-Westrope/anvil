package message_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestListNewestReturnsTheNewestMessagesOldestFirst(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		limit       int64
		want        []string
		wantSkipped int
	}{
		"fewer than the limit": {limit: 5, want: []string{"one", "two", "three"}},
		"more than the limit":  {limit: 2, want: []string{"two", "three"}, wantSkipped: 1},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			svc, _, sessionID := newTestService(t)
			var ids []string
			for _, text := range []string{"one", "two", "three"} {
				ids = append(ids, createMsg(t, svc, sessionID, text, "").ID)
			}

			msgs, skipped, err := svc.ListNewest(context.Background(), sessionID, tc.limit)

			require.NoError(t, err)
			require.Equal(t, tc.wantSkipped, skipped)
			require.Equal(t, ids[tc.wantSkipped:], extractIDs(msgs))
		})
	}
}
