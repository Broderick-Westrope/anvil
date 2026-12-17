package remote

import "sync"

type plainState struct {
	mu          sync.Mutex
	editHolds   map[string]string
	dialogHolds map[string]string
	rule        *pendingRule
}

type pendingRule struct {
	decision    string
	sessionID   string
	toolPattern string
	scope       string
	patterns    []string
}

func (w *Workspace) plain() *plainState { return &w.plainSt }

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
