package apiconv

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
)

// sentinels maps each error reason to the sentinel the in-process
// workspace returns, so a Go client's errors.Is checks keep working.
var sentinels = []struct {
	reason string
	err    error
}{
	{api.ReasonNotFound, sql.ErrNoRows},
	{api.ReasonNotQueued, agent.ErrNotQueued},
	{api.ReasonSteerDelivered, agent.ErrSteerDelivered},
	{api.ReasonBusy, agent.ErrBusy},
	{api.ReasonBusy, agent.ErrSessionBusy},
	{api.ReasonBranchSummaryInUse, agent.ErrBranchSummaryInUse},
	{api.ReasonAnswerInFlight, session.ErrAnswerInFlight},
	{api.ReasonQuestionResolved, session.ErrQuestionResolved},
	{api.ReasonChiefReadOnly, session.ErrChiefReadOnly},
	{api.ReasonLeadFinishing, agent.ErrLeadFinishing},
	{api.ReasonLeadClosed, agent.ErrLeadClosed},
	{api.ReasonLeafMoved, message.ErrLeafMoved},
	{api.ReasonCancelled, context.Canceled},
	{api.ReasonNotFound, agent.ErrLeadNotFound},
	{api.ReasonRunningElsewhere, agent.ErrRunningElsewhere},
	{api.ReasonLeadRunning, agent.ErrLeadRunning},
	{api.ReasonLeadOpenQuestions, agent.ErrLeadOpenQuestions},
	{api.ReasonSteerReadOnly, agent.ErrSteerReadOnly},
	{api.ReasonChiefWindow, workspace.ErrChiefWindowSessions},
	{api.ReasonRestarting, workspace.ErrRestarting},
	{api.ReasonRestarting, agent.ErrRestarting},
	{api.ReasonWrongHost, agent.ErrWrongHost},
	{api.ReasonNotFound, session.ErrQuestionNotFound},
	{api.ReasonBadRequest, session.ErrQuestionListLimit},
	{api.ReasonBadRequest, session.ErrUsageRange},
}

// Error converts an error from the workspace into a wire error.
func Error(err error) *api.Error {
	var wire *api.Error
	if errors.As(err, &wire) {
		return wire
	}
	var wrongHost *agent.WrongHostError
	if errors.As(err, &wrongHost) {
		return &api.Error{Reason: api.ReasonWrongHost, Message: err.Error(), PID: wrongHost.PID}
	}
	for _, s := range sentinels {
		if errors.Is(err, s.err) {
			return &api.Error{Reason: s.reason, Message: err.Error()}
		}
	}
	return &api.Error{Reason: api.ReasonInternal, Message: err.Error()}
}

// FromError converts a wire error back into an error that matches the
// in-process workspace's sentinel for its reason, if it has one.
func FromError(wire *api.Error) error {
	if wire.Reason == api.ReasonWrongHost {
		return &remoteError{wire: wire, sentinel: &agent.WrongHostError{PID: wire.PID}}
	}
	for _, s := range sentinels {
		if s.reason == wire.Reason {
			return &remoteError{wire: wire, sentinel: s.err}
		}
	}
	return wire
}

type remoteError struct {
	wire     *api.Error
	sentinel error
}

func (e *remoteError) Error() string { return e.wire.Message }

func (e *remoteError) Unwrap() []error { return []error{e.sentinel, e.wire} }
