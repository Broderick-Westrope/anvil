package agent

import (
	"sync/atomic"

	"github.com/Broderick-Westrope/anvil/internal/csync"
)

// StepObservable reports each step as it starts and ends: the session it
// runs in and its assistant message.
type StepObservable interface {
	SetStepObserver(fn func(sessionID, messageID string, running bool))
}

// stepSet holds the assistant message IDs of steps in flight. A
// coordinator shares one between all its agents.
type stepSet struct {
	*csync.Map[string, struct{}]
	observer atomic.Pointer[func(sessionID, messageID string, running bool)]
}

func newStepSet() *stepSet {
	return &stepSet{Map: csync.NewMap[string, struct{}]()}
}

func (s *stepSet) start(sessionID, messageID string) {
	s.Set(messageID, struct{}{})
	s.notify(sessionID, messageID, true)
}

func (s *stepSet) end(sessionID, messageID string) {
	s.Del(messageID)
	s.notify(sessionID, messageID, false)
}

func (s *stepSet) notify(sessionID, messageID string, running bool) {
	if fn := s.observer.Load(); fn != nil {
		(*fn)(sessionID, messageID, running)
	}
}

// SetStepObserver implements StepObservable.
func (c *coordinator) SetStepObserver(fn func(sessionID, messageID string, running bool)) {
	c.runningSteps.observer.Store(&fn)
}
