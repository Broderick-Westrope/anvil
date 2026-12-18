package apiconv

import (
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/session"
)

func StoredSubagentCall(c session.SubagentCall) api.StoredSubagentCall {
	return api.StoredSubagentCall{
		ID: c.ID, SessionID: c.SessionID, Kind: string(c.Kind), Cost: c.Cost,
		CreatedAt: c.CreatedAt * 1000, FinishedAt: c.FinishedAt * 1000,
		Background: c.Background, State: string(c.State), InstanceID: c.InstanceID, PID: c.Pid,
		InstanceStartToken: c.InstanceStartToken, Result: c.Result, NotifiedAt: c.NotifiedAt * 1000,
	}
}

func FromStoredSubagentCall(c api.StoredSubagentCall) session.SubagentCall {
	return session.SubagentCall{
		ID: c.ID, SessionID: c.SessionID, Kind: session.SubagentCallKind(c.Kind), Cost: c.Cost,
		CreatedAt: c.CreatedAt / 1000, FinishedAt: c.FinishedAt / 1000,
		Background: c.Background, State: session.SubagentCallState(c.State), InstanceID: c.InstanceID, Pid: c.PID,
		InstanceStartToken: c.InstanceStartToken, Result: c.Result, NotifiedAt: c.NotifiedAt / 1000,
	}
}
