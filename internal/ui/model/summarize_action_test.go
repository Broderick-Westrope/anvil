package model

import (
	"context"
	"errors"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
	"github.com/stretchr/testify/require"
)

func TestSummarizeReportsAFailureButNotACancel(t *testing.T) {
	t.Parallel()
	failed := errors.New("Summary failed, so nothing was compacted: overloaded")
	tests := map[string]struct {
		err  error
		want []util.InfoMsg
	}{
		"landed":    {},
		"cancelled": {err: context.Canceled},
		"failed":    {err: failed, want: []util.InfoMsg{{Type: util.InfoTypeError, Msg: failed.Error()}}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newUIFixture(t)
			f.ws.summarizeErr = tt.err

			require.Equal(t, tt.want, f.dialogAction(dialog.ActionSummarize{SessionID: "sess-1"}))
		})
	}
}
