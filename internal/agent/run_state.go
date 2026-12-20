package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/message"
)

type runState struct {
	summaryFailed bool
	// carryMissed is set for the turn after a carry at navigation failed,
	// whose first step then carries what it missed.
	carryMissed bool
	// backstopFailed is set when that first step's carry failed, so the
	// failure stays recorded for the next turn.
	backstopFailed bool
	acceptedUserID string
	assistantIDs   []string
	firstMessage   bool
	// sentAuthToken is the OAuth access token the run's latest request
	// sent, which a 401 after the run names as the rejected one.
	sentAuthToken string
}

// missedResultsPath returns the path a turn's first step scans for
// background results its branch started but doesn't hold, or nil to skip
// the scan. Only a retry, whose first attempt's notices fell off the path
// when the leaf moved back, and the turn after a failed carry can miss
// any.
func (s *runState) missedResultsPath(path []message.Message) []message.Message {
	if s.acceptedUserID == "" && !s.carryMissed {
		return nil
	}
	return slices.Clip(path)
}

// beginAttempt prepares the session for a run. A fresh user prompt resets
// the wake budget, but the harness's own messages, such as a retry or a
// diagram fix, don't; a retry of an accepted prompt first removes what the
// failed attempt wrote.
func (a *sessionAgent) beginAttempt(ctx context.Context, call SessionAgentCall) error {
	if call.state.acceptedUserID != "" {
		return a.restoreAttempt(ctx, call.SessionID, call.state)
	}
	if userTurn(call) {
		unlock := a.lockDispatch(call.SessionID)
		a.wakeCounts.Del(call.SessionID)
		a.exemptWakes.Del(call.SessionID)
		a.wakeSuppressed.Del(call.SessionID)
		a.leadWakes.Del(call.SessionID)
		unlock()
	}
	return nil
}

// userTurn reports whether call starts from the user's input: not a wake,
// a prompt the harness wrote, or only the harness's own messages.
func userTurn(call SessionAgentCall) bool {
	return !call.wake && !call.harnessPrompt && !fromHarness(call)
}

// fromHarness reports whether a run starts only from the harness's own
// messages.
func fromHarness(call SessionAgentCall) bool {
	return len(call.Injections) > 0 && !slices.ContainsFunc(call.Injections, func(inj message.InjectionContent) bool {
		return inj.Source != message.InjectionSourceHarness
	})
}

func (a *sessionAgent) restoreAttempt(ctx context.Context, sessionID string, state *runState) error {
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	for _, id := range state.assistantIDs {
		m, err := a.messages.Get(persistCtx, id)
		if err != nil {
			return fmt.Errorf("reading retry placeholder: %w", err)
		}
		if m.Role != message.Assistant || m.MessageType != message.MessageTypeMessage {
			return errors.New("retry would replay meaningful output")
		}
		for _, part := range m.Parts {
			switch p := part.(type) {
			case message.Finish:
			case message.TextContent:
				if p.Text != "" {
					return errors.New("retry would replay meaningful output")
				}
			default:
				return errors.New("retry would replay meaningful output")
			}
		}
	}
	if err := a.sessions.MoveLeaf(persistCtx, sessionID, state.acceptedUserID); err != nil {
		return fmt.Errorf("restoring retry parent: %w", err)
	}
	for _, id := range state.assistantIDs {
		if err := a.messages.Delete(persistCtx, id); err != nil {
			return fmt.Errorf("deleting retry placeholder: %w", err)
		}
	}
	state.assistantIDs = nil
	return nil
}
