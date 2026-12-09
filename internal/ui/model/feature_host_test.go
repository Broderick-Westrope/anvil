package model

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
	"github.com/stretchr/testify/require"
)

func TestSendFailuresTurnsOnlyErrorToastsIntoFailures(t *testing.T) {
	t.Parallel()
	type failed struct{ reason string }
	errToast := util.InfoMsg{Type: util.InfoTypeError, Msg: "refused"}
	warnToast := util.InfoMsg{Type: util.InfoTypeWarn, Msg: "slow"}
	type other struct{}

	tests := map[string]struct {
		msg  tea.Msg
		want []tea.Msg
	}{
		"an error toast":         {msg: errToast, want: []tea.Msg{failed{"refused"}}},
		"a warning toast":        {msg: warnToast, want: []tea.Msg{warnToast}},
		"a send's error toast":   {msg: sendDoneMsg{inner: errToast}, want: []tea.Msg{sendDoneMsg{inner: failed{"refused"}}}},
		"a send's warning toast": {msg: sendDoneMsg{inner: warnToast}, want: []tea.Msg{sendDoneMsg{inner: warnToast}}},
		"a send's other result":  {msg: sendDoneMsg{inner: other{}}, want: []tea.Msg{sendDoneMsg{inner: other{}}}},
		"anything else":          {msg: other{}, want: []tea.Msg{other{}}},
		"a batch":                {msg: tea.BatchMsg{func() tea.Msg { return warnToast }, func() tea.Msg { return errToast }}, want: []tea.Msg{warnToast, failed{"refused"}}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cmd := sendFailures(func() tea.Msg { return tc.msg }, func(reason string) tea.Msg { return failed{reason} })
			require.Equal(t, tc.want, cmdMsgs(cmd))
		})
	}
	require.Nil(t, sendFailures(nil, nil))
}
