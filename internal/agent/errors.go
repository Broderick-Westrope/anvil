package agent

import (
	"errors"
	"fmt"
)

var (
	ErrRequestCancelled = errors.New("request canceled by user")
	ErrSessionBusy      = errors.New("session is currently processing another request")
	ErrEmptyPrompt      = errors.New("prompt is empty")
	ErrSessionMissing   = errors.New("session id is missing")
	ErrWakeNotAllowed   = errors.New("session may not be woken now")
	// ErrOnlyChiefSessionRuns refuses a top-level session other than the
	// chief's in the chief's process.
	ErrOnlyChiefSessionRuns = errors.New("the anvil --chief window runs only the chief of staff's session; use another window for other sessions")
	// ErrLeadRunsUnderChief refuses a top-level run of a lead's session,
	// which only the chief's resume path runs.
	ErrLeadRunsUnderChief = errors.New("this is a lead's session; only the chief of staff resumes it, so message it from the anvil --chief window")
	// ErrLeadFinishing and ErrLeadClosed refuse an answer to, or a resume
	// of, a lead that is building its call's result, or is closed.
	ErrLeadFinishing = errors.New("the lead is finishing its call; answer again once its result arrives")
	ErrLeadClosed    = errors.New("the lead is closed, so it can't take an answer")
	// ErrRunningElsewhere refuses resuming a subagent another live Anvil
	// process runs in the background.
	ErrRunningElsewhere = errors.New("another Anvil process is running it in the background; try again once its result arrives")
	// ErrLeadNotFound, ErrLeadRunning and ErrLeadOpenQuestions refuse a
	// lead call: no such lead of this chief, a lead that is running, or
	// one with questions waiting for an answer.
	ErrLeadNotFound      = errors.New("no such lead of this chief")
	ErrLeadRunning       = errors.New("the lead is running; close it once its result arrives")
	ErrLeadOpenQuestions = errors.New("the lead has questions waiting; answer or dismiss them first")
	// ErrWrongHost refuses work in a session another live Anvil process
	// runs; the refusal is a *WrongHostError naming that process.
	ErrWrongHost = errors.New("another Anvil process is running this session")
	// ErrRestarting ends a turn a restart's drain stopped. It's neither
	// success nor failure: the turn resumes after the restart, so nothing
	// reports it, pauses behind it or ends a task call's row over it.
	ErrRestarting = errors.New("stopped for an Anvil restart")
)

// WrongHostError refuses work in a session the live Anvil process PID
// runs. It matches ErrWrongHost.
type WrongHostError struct {
	PID int
}

func (e *WrongHostError) Error() string {
	return fmt.Sprintf("another Anvil process (pid %d) is running this session; try again once it goes idle", e.PID)
}

// Is reports whether target is ErrWrongHost.
func (e *WrongHostError) Is(target error) bool { return target == ErrWrongHost }
