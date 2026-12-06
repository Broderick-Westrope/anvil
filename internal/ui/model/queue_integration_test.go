package model

import (
	"context"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
)

// queueIntegrationUI is a UI over the real coordinator (tests using it
// aren't parallel: branchfixture sets environment variables), with its session
// kept busy by silent work until the returned release is called, so
// prompts sent through the UI queue in admission.
func queueIntegrationUI(t *testing.T) (*UI, *branchfixture.Fixture, func()) {
	t.Helper()
	m, f, _ := branchUI(t)
	m.queue = newQueueControls(uiHost{m}, m.com, f.Workspace)
	m.features.register(m.queue)
	busy, done := make(chan struct{}), make(chan struct{})
	entered := make(chan struct{})
	go func() {
		defer close(done)
		_ = f.Coordinator.RunInSession(f.Context, m.session.ID, func(context.Context) error {
			close(entered)
			<-busy
			return nil
		})
	}()
	<-entered
	t.Cleanup(func() { f.Coordinator.ClearQueue(m.session.ID) })
	return m, f, func() { close(busy); <-done }
}

func (m *UI) pressAll(keys ...tea.KeyPressMsg) {
	for _, k := range keys {
		_, cmd := m.Update(k)
		collectMsgs(cmd)
	}
}

func TestEditingThroughTheUIPausesAdmissionUntilTheEditEnds(t *testing.T) {
	m, f, release := queueIntegrationUI(t)
	defer release()
	_, err := f.Coordinator.Run(f.Context, m.session.ID, "one")
	require.NoError(t, err)

	m.pressAll(tea.KeyPressMsg{Code: 'q', Mod: tea.ModAlt}, tea.KeyPressMsg{Code: tea.KeyEnter})
	require.Equal(t, "one", m.textarea.Value())
	require.True(t, f.Coordinator.QueuePaused(m.session.ID))

	m.setEditorText("")
	m.Update(tea.FocusMsg{})
	require.False(t, f.Coordinator.QueuePaused(m.session.ID), "discarding the edit lifts its pause")
	require.False(t, m.queuePaused)
}

func TestSendingAnEditThroughTheUIQueuesItPaused(t *testing.T) {
	m, f, release := queueIntegrationUI(t)
	_, err := f.Coordinator.Run(f.Context, m.session.ID, "one")
	require.NoError(t, err)

	m.pressAll(tea.KeyPressMsg{Code: 'q', Mod: tea.ModAlt}, tea.KeyPressMsg{Code: tea.KeyEnter})
	m.pressAll(typeKeys(" fixed")...)
	m.pressAll(tea.KeyPressMsg{Code: tea.KeyEnter})
	release()

	require.Equal(t, []string{"one fixed"}, promptTextsOf(f.Coordinator.QueuedItems(m.session.ID)))
	require.True(t, f.Coordinator.QueuePaused(m.session.ID))
	m.Update(tea.FocusMsg{})
	require.True(t, m.queuePaused)
	require.Equal(t, 1, m.promptQueue)
}

func promptTextsOf(items []agent.QueuedItem) []string {
	var texts []string
	for _, item := range items {
		texts = append(texts, item.Input.Text)
	}
	return texts
}
