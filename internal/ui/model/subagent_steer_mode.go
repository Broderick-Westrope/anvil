package model

import (
	"slices"

	"github.com/Broderick-Westrope/anvil/internal/session"
)

// steerModeKind is how the composer delivers what the user sends.
type steerModeKind int

const (
	// steerNext queues the message for the subagent's next step, or, for
	// a stopped lead, sends it to the chief.
	steerNext steerModeKind = iota
	// steerInterrupt cuts off the running tool and continues with the
	// message.
	steerInterrupt
	// steerAnswer answers one of a lead's questions, as if the chief had.
	steerAnswer
)

// steerMode is a delivery mode; question is the question an answer mode
// answers.
type steerMode struct {
	kind     steerModeKind
	question int64
}

// steerModes lists the modes in the order the interrupt key cycles them:
// an answer per question, newest first, then next step and, while the
// subagent runs, interrupt. The first is the default.
func steerModes(questions []session.LeadQuestion, running bool) []steerMode {
	var modes []steerMode
	for _, q := range slices.Backward(questions) {
		modes = append(modes, steerMode{kind: steerAnswer, question: q.ID})
	}
	modes = append(modes, steerMode{kind: steerNext})
	if running {
		modes = append(modes, steerMode{kind: steerInterrupt})
	}
	return modes
}

// steerModeState is the composer's chosen mode for the subagent on screen.
// It keeps the user's choice when the modes change under it, and never
// moves an answer to a different question.
type steerModeState struct {
	mode steerMode
	// chosen is whether the user picked mode, rather than it being the
	// default.
	chosen bool
	// lost is the question the chosen answer mode targeted until it was
	// answered or dismissed elsewhere, or 0.
	lost int64
}

// cycle moves to the mode after the current one.
func (s *steerModeState) cycle(modes []steerMode) {
	i := slices.Index(modes, s.mode)
	s.mode = modes[(i+1)%len(modes)]
	s.chosen, s.lost = true, 0
}

// reset returns to the default mode, as after a send.
func (s *steerModeState) reset(modes []steerMode) {
	*s = steerModeState{mode: modes[0]}
}

// refresh re-derives the mode after the modes changed. An answer mode
// whose question has gone falls back to next step and remembers the
// question, so the hint can say why. A mode the user didn't pick follows
// the default while there's no draft.
func (s *steerModeState) refresh(modes []steerMode, hasDraft bool) {
	switch {
	case slices.Contains(modes, s.mode) && (s.chosen || hasDraft):
	case s.mode.kind == steerAnswer && (s.chosen || hasDraft):
		s.lost = s.mode.question
		s.mode, s.chosen = steerMode{kind: steerNext}, true
	case s.chosen || hasDraft:
		// Interrupt, once the subagent has stopped.
		s.mode = steerMode{kind: steerNext}
	default:
		s.mode = modes[0]
	}
}
