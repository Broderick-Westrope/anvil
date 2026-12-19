package workspace

func (w *AppWorkspace) AgentDeferredToolCalls(sessionID string) []string {
	if w.app.AgentCoordinator == nil {
		return nil
	}
	return w.app.AgentCoordinator.DeferredToolCalls(sessionID)
}
