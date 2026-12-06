// Package notify defines domain notification types for agent events.
// These types are decoupled from UI concerns so the agent can publish
// events without importing UI packages.
package notify

import "time"

// Type identifies the kind of agent notification.
type Type string

const (
	// TypeAgentFinished indicates the agent has completed its turn.
	TypeAgentFinished Type = "agent_finished"
	// TypeRunFailed indicates a run nobody was waiting on failed, such as
	// a queued prompt started by resuming the queue.
	TypeRunFailed Type = "run_failed"
	// TypeNetworkWait indicates a run lost the network and is waiting for
	// it to come back before resuming on its own.
	TypeNetworkWait Type = "network_wait"
	// TypeNetworkBack indicates the network a run waited for is back and
	// the run is resuming.
	TypeNetworkBack Type = "network_back"
	// TypeNetworkWaitStopped indicates a run stopped waiting for the
	// network before it came back, as when cancelled.
	TypeNetworkWaitStopped Type = "network_wait_stopped"
	// TypeRetryWait indicates a run that failed transiently is waiting
	// Wait before it's resumed.
	TypeRetryWait Type = "retry_wait"
	// TypeNetworkStuck indicates a run has waited a long time for the
	// provider, Detail, to answer. The network may be fine and the
	// provider down, or its URL wrong.
	TypeNetworkStuck Type = "network_stuck"
	// TypeAgentFailed indicates a turn ended in a failure Anvil couldn't
	// recover from on its own, so it waits for the user.
	TypeAgentFailed Type = "agent_failed"
)

// Notification represents a domain event published by the agent.
type Notification struct {
	SessionID    string
	SessionTitle string
	Type         Type
	ProviderID   string
	// Error is the failure, for TypeRunFailed.
	Error string
	// Detail says what went wrong, for TypeAgentFailed, or which host
	// doesn't answer, for TypeNetworkStuck.
	Detail string
	// Wait is how long until the retry, for TypeRetryWait.
	Wait time.Duration
}
