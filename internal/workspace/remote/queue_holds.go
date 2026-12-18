package remote

import (
	"context"
	"log/slog"
	"sync"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

type heldState struct {
	mu          sync.Mutex
	editHolds   map[string]string
	dialogHolds map[string]string
	rule        *pendingRule
}

// AgentEditQueued takes the prompt back to edit; the server holds the
// queue until AgentEndQueueEdit releases the edit's hold.
func (w *Workspace) AgentEditQueued(sessionID, itemID string) (agent.QueuedInput, error) {
	var got struct {
		Input  api.QueuedInput `json:"input"`
		HoldID string          `json:"hold_id"`
	}
	if err := w.call(context.Background(), "queue.edit", map[string]any{"session_id": sessionID, "item_id": itemID}, &got); err != nil {
		return agent.QueuedInput{}, err
	}
	st := &w.held
	w.release(st.putHold(st.editHolds, sessionID, got.HoldID))
	return apiconv.FromQueuedInput(got.Input), nil
}

func (w *Workspace) AgentEndQueueEdit(sessionID string) {
	st := &w.held
	w.release(st.takeHold(st.editHolds, sessionID))
}

func (w *Workspace) AgentSetQueueDialogOpen(sessionID string, open bool) {
	st := &w.held
	if !open {
		w.release(st.takeHold(st.dialogHolds, sessionID))
		return
	}
	var got struct {
		HoldID string `json:"hold_id"`
	}
	if err := w.call(context.Background(), "queue.hold", map[string]any{"session_id": sessionID}, &got); err != nil {
		slog.Warn("Failed to hold the attached queue", "session", sessionID, "error", err)
		return
	}
	w.release(st.putHold(st.dialogHolds, sessionID, got.HoldID))
}

func (w *Workspace) release(holdID string) {
	if holdID == "" {
		return
	}
	if err := w.call(context.Background(), "queue.release", map[string]any{"hold_id": holdID}, nil); err != nil {
		slog.Warn("Failed to release an attached queue hold", "hold", holdID, "error", err)
	}
}

func (p *heldState) takeHold(holds map[string]string, sessionID string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	id := holds[sessionID]
	delete(holds, sessionID)
	return id
}

func (p *heldState) putHold(holds map[string]string, sessionID, id string) (previous string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	previous = holds[sessionID]
	holds[sessionID] = id
	return previous
}

// replaceHold swaps the hold for sessionID from old to id, reporting false
// when the hold was released or replaced meanwhile.
func (p *heldState) replaceHold(holds map[string]string, sessionID, old, id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if holds[sessionID] != old {
		return false
	}
	holds[sessionID] = id
	return true
}
