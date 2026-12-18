package remote

import "time"

// ShortenDeadlines makes w's read and write deadlines d and leaves the long
// ones, so a test can tell which calls outlast a write without waiting 30s.
func ShortenDeadlines(w *Workspace, d time.Duration) {
	w.deadlines.read = d
	w.deadlines.write = d
}

// DefaultDeadlines returns the deadlines a Workspace starts with, by name.
func DefaultDeadlines() map[string]time.Duration {
	return map[string]time.Duration{
		"read": defaultDeadlines.read, "write": defaultDeadlines.write,
		"agent": defaultDeadlines.agent, "mcp connect": defaultDeadlines.mcpConnect,
		"prompt margin": promptMargin,
	}
}

// CommandsShare is how long one command.list answers a load.
const CommandsShare = commandsShare

// Waiting reports whether an AgentRun waits on turnID.
func Waiting(w *Workspace, turnID string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ok := w.turns[turnID]
	return ok
}

// SawTurnFinished reports whether the stream delivered turnID's
// turn.finished with no run waiting on it yet.
func SawTurnFinished(w *Workspace, turnID string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ok := w.finished[turnID]
	return ok
}
