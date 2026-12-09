package model

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

func TestSteerModeAfterTheSubagentStops(t *testing.T) {
	t.Parallel()

	stopped := steerModes([]session.LeadQuestion{{ID: 7}}, false)
	interrupt := steerMode{kind: steerInterrupt}
	tests := map[string]struct {
		state    steerModeState
		hasDraft bool
		want     steerModeState
	}{
		"a chosen interrupt falls back to next step": {
			state: steerModeState{mode: interrupt, chosen: true},
			want:  steerModeState{mode: steerMode{kind: steerNext}, chosen: true},
		},
		"an interrupt with a draft falls back to next step": {
			state:    steerModeState{mode: interrupt},
			hasDraft: true,
			want:     steerModeState{mode: steerMode{kind: steerNext}},
		},
		"an unchosen interrupt follows the default": {
			state: steerModeState{mode: interrupt},
			want:  steerModeState{mode: steerMode{kind: steerAnswer, question: 7}},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := tc.state
			s.refresh(stopped, tc.hasDraft)
			require.Equal(t, tc.want, s)
		})
	}
}
