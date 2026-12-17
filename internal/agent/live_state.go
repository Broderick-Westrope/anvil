package agent

// LiveState is what the coordinator holds only in memory, read by the
// anvil serve contract to publish it to other processes.
type LiveState interface {
	// RunningSubagents lists the child sessions a task call runs in here.
	RunningSubagents() []string
	// PendingReturnedSteers returns the steers TakeReturnedSteers would
	// hand back, for every root session, without taking them.
	PendingReturnedSteers() []SubagentSteersReturned
	// AckReturnedSteers takes rootSessionID's returned steers named by
	// ids, for the client that showed them, leaving the rest.
	AckReturnedSteers(rootSessionID string, ids []string) []SubagentSteersReturned
}

// RunningSubagents implements LiveState.
func (c *coordinator) RunningSubagents() []string { return c.leases.children() }

// PendingReturnedSteers implements LiveState.
func (c *coordinator) PendingReturnedSteers() []SubagentSteersReturned {
	c.returnedMu.Lock()
	defer c.returnedMu.Unlock()
	out := make([]SubagentSteersReturned, len(c.returned))
	copy(out, c.returned)
	return out
}
