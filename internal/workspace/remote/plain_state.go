package remote

import "sync"

// plainState is what the attached workspace remembers between calls for
// the methods in plain.go: the holds it took and the rule a grant waits to
// send. It lives beside Workspace, keyed by it, rather than in it, while
// the struct is being changed by other work.
type plainState struct {
	mu sync.Mutex
	// editHolds and dialogHolds are the hold IDs this client took per
	// session, by queue.edit and queue.hold.
	editHolds   map[string]string
	dialogHolds map[string]string
	// rule is the rule the next PermissionGrant sends with its answer.
	rule *pendingRule
}

// pendingRule is a rule the permission dialog asked for, one input pattern
// at a time, before granting the prompt.
type pendingRule struct {
	decision    string
	sessionID   string
	toolPattern string
	scope       string
	patterns    []string
}

var plainStates sync.Map

func (w *Workspace) plain() *plainState {
	st, _ := plainStates.LoadOrStore(w, &plainState{editHolds: map[string]string{}, dialogHolds: map[string]string{}})
	return st.(*plainState)
}

// takeHold removes and returns the hold holds keeps for sessionID.
func (p *plainState) takeHold(holds map[string]string, sessionID string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	id := holds[sessionID]
	delete(holds, sessionID)
	return id
}

func (p *plainState) putHold(holds map[string]string, sessionID, id string) (previous string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	previous = holds[sessionID]
	holds[sessionID] = id
	return previous
}
