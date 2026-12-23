package model

import (
	"os"
	"path/filepath"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/reload"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
	"github.com/stretchr/testify/require"
)

func newHostReloadFixture(t *testing.T) *reloadFixture {
	t.Helper()
	f := newReloadFixture(t)
	f.ws.reloadsHost = true
	return f
}

func TestAHostReloadRestartsTheHostWithoutWaitingForItsTurns(t *testing.T) {
	t.Parallel()
	f := newHostReloadFixture(t)
	f.ws.busy = true
	f.u.pendingSends = 1
	f.u.textarea.SetValue("unsent draft")

	msgs := f.pump(f.u.startReloadInstance())

	require.Equal(t, 1, f.ws.hostReloads)
	require.True(t, hasInfo(msgs, hostRestartingMsg), "messages: %v", msgs)
	require.False(t, hasQuit(msgs), "the client's own binary didn't change, so it stays")
	require.Equal(t, "unsent draft", f.u.textarea.Value())
	require.Empty(t, f.ws.eventLog(), "background calls aren't interrupted: the host resumes them")
	f.requireIdle(t)
}

func TestAHostReloadShowsWhyTheHostRefused(t *testing.T) {
	t.Parallel()
	f := newHostReloadFixture(t)
	f.ws.hostReloadErr = &api.Error{Reason: api.ReasonPreflightFailed, Message: "new binary failed its check: exit status 1"}

	msgs := f.pump(f.u.startReloadInstance())

	require.True(t, hasInfo(msgs, "Can't restart: new binary failed its check: exit status 1"), "messages: %v", msgs)
	require.False(t, hasQuit(msgs))
	f.requireIdle(t)
}

func TestAHostReloadConfirmsTheJobsItKills(t *testing.T) {
	t.Parallel()
	f := newHostReloadFixture(t)
	f.ws.jobs = []shell.JobInfo{{ID: "j1", Description: "dev server"}}

	f.pump(f.u.startReloadInstance())
	require.True(t, f.u.dialog.ContainsDialog(dialog.ReloadConfirmID))
	require.Zero(t, f.ws.hostReloads, "nothing restarts before the user confirms")

	f.press(tea.KeyPressMsg{Code: 'y', Text: "y"})
	require.Equal(t, 1, f.ws.hostReloads)
	f.requireIdle(t)
}

func TestAnAttachedWindowReexecsWithItsDraftWhenItsOwnBinaryChanged(t *testing.T) {
	t.Parallel()
	f := newHostReloadFixture(t)
	f.u.reloadOps.clientChanged = func(string) bool { return true }
	f.u.textarea.SetValue("unsent draft")

	msgs := f.pump(f.u.startReloadInstance())

	require.Equal(t, 1, f.ws.hostReloads)
	require.True(t, hasQuit(msgs))
	req := f.u.ReloadRequest()
	require.NotNil(t, req)
	require.Equal(t, "/bin/anvil-new", req.Exe)
	h, err := reload.Load(f.dir, req.HandoffPath)
	require.NoError(t, err)
	require.Equal(t, "unsent draft", h.Draft)
}

func TestAHostReloadThatCantFindItsOwnBinaryStillRestartsTheHost(t *testing.T) {
	t.Parallel()
	f := newHostReloadFixture(t)
	f.u.reloadOps.executable = func() (string, error) { return "", reload.ErrGoRun }
	f.u.reloadOps.clientChanged = func(string) bool {
		t.Error("checked a binary it couldn't find")
		return true
	}

	msgs := f.pump(f.u.startReloadInstance())

	require.Equal(t, 1, f.ws.hostReloads)
	require.False(t, hasQuit(msgs))
	f.requireIdle(t)
}

func TestAClientBinaryChangedOnlyWhenTheFileOnDiskIsAnotherBuild(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	require.NoError(t, err)
	other := filepath.Join(t.TempDir(), "anvil")
	require.NoError(t, os.WriteFile(other, []byte("another build"), 0o700))

	require.False(t, clientBinaryChanged(self), "the running binary is this build")
	require.True(t, clientBinaryChanged(other))
	require.False(t, clientBinaryChanged(filepath.Join(t.TempDir(), "gone")), "a binary it can't read hasn't changed")
}

func TestAWindowFollowsItsHostOntoANewBuildWhenItsOwnBinaryChanged(t *testing.T) {
	t.Parallel()
	f := newHostReloadFixture(t)
	f.u.reloadOps.clientChanged = func(string) bool { return true }
	f.u.textarea.SetValue("unsent draft")

	msgs := f.pump(func() tea.Msg { return HostRebuiltMsg{} })

	require.True(t, hasQuit(msgs))
	req := f.u.ReloadRequest()
	require.NotNil(t, req)
	require.Equal(t, "/bin/anvil-new", req.Exe)
	h, err := reload.Load(f.dir, req.HandoffPath)
	require.NoError(t, err)
	require.Equal(t, "unsent draft", h.Draft)
	require.Zero(t, f.ws.hostReloads, "the host has restarted already")
}

func TestAWindowFollowingItsHostCarriesItsParkedItemsWithTheirFiles(t *testing.T) {
	t.Parallel()
	f := newHostReloadFixture(t)
	f.u.reloadOps.clientChanged = func(string) bool { return true }
	shot := message.Attachment{FilePath: "/tmp/shot.png", FileName: "shot.png", MimeType: "image/png", Content: []byte("png")}
	f.u.queue.parked["sess-1"] = []agent.QueuedInput{{Text: "later", Skills: []string{"go-style"}}, {Attachments: []message.Attachment{shot}}}

	msgs := f.pump(func() tea.Msg { return HostRebuiltMsg{} })

	require.True(t, hasQuit(msgs))
	h, err := reload.Load(f.dir, f.u.ReloadRequest().HandoffPath)
	require.NoError(t, err)
	require.True(t, h.Attached)
	require.Equal(t, map[string][]reload.ParkedItem{"sess-1": {
		{Text: "later", Skills: []string{"go-style"}},
		{Attachments: []reload.Attachment{{FilePath: "/tmp/shot.png", FileName: "shot.png", MimeType: "image/png", Content: []byte("png")}}},
	}}, h.Parked)
}

func TestAWindowFollowingItsHostCarriesItsParkedPromptsMarks(t *testing.T) {
	t.Parallel()
	f := newHostReloadFixture(t)
	f.u.reloadOps.clientChanged = func(string) bool { return true }
	f.u.queue.parked["sess-1"] = []agent.QueuedInput{{Text: "About tally-lint: go on", Forwarded: true}, {Text: "Initialize tally", Untyped: true}}

	msgs := f.pump(func() tea.Msg { return HostRebuiltMsg{} })

	require.True(t, hasQuit(msgs))
	h, err := reload.Load(f.dir, f.u.ReloadRequest().HandoffPath)
	require.NoError(t, err)
	require.Equal(t, map[string][]reload.ParkedItem{"sess-1": {
		{Text: "About tally-lint: go on", Forwarded: true}, {Text: "Initialize tally", Untyped: true},
	}}, h.Parked)
}

func TestAWindowFollowingItsHostCarriesThePromptsARestartRefused(t *testing.T) {
	t.Parallel()
	f := newHostReloadFixture(t)
	f.u.reloadOps.clientChanged = func(string) bool { return true }
	f.u.queue.parked["sess-1"] = []agent.QueuedInput{{Text: "parked"}}
	f.u.queue.holdForRestart(heldSend{sessionID: "sess-1", content: "rendered later", input: agent.QueuedInput{Text: "later"}})

	msgs := f.pump(func() tea.Msg { return HostRebuiltMsg{} })

	require.True(t, hasQuit(msgs))
	h, err := reload.Load(f.dir, f.u.ReloadRequest().HandoffPath)
	require.NoError(t, err)
	require.Equal(t, map[string][]reload.ParkedItem{"sess-1": {{Text: "parked"}, {Text: "later", Held: true, Sent: "rendered later"}}}, h.Parked)
}

func TestNoQueueControlsCarryNothingParked(t *testing.T) {
	t.Parallel()
	var q *queueControls

	require.Nil(t, q.attachedParked())
}

func TestAWindowStaysWhenItsHostRebuiltButItsOwnBinaryDidnt(t *testing.T) {
	t.Parallel()
	f := newHostReloadFixture(t)

	msgs := f.pump(func() tea.Msg { return HostRebuiltMsg{} })

	require.False(t, hasQuit(msgs))
	f.requireIdle(t)
}

func TestAWindowMidReloadLetsItsReloadFollowTheHost(t *testing.T) {
	t.Parallel()
	f := newHostReloadFixture(t)
	f.u.reloadOps.clientChanged = func(string) bool { return true }
	f.u.reloading = true

	msgs := f.pump(func() tea.Msg { return HostRebuiltMsg{} })

	require.False(t, hasQuit(msgs))
	require.Nil(t, f.u.ReloadRequest())
}

func TestAHostReloadConfirmsTheAttachmentsOnlyAWindowReexecingLoses(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		clientChanged bool
		wantConfirm   bool
	}{
		"the window re-execs":  {clientChanged: true, wantConfirm: true},
		"the window stays put": {clientChanged: false, wantConfirm: false},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newHostReloadFixture(t)
			f.u.reloadOps.clientChanged = func(string) bool { return tc.clientChanged }
			f.u.attachments.Update(message.Attachment{FileName: "notes.txt"})

			f.pump(f.u.startReloadInstance())

			require.Equal(t, tc.wantConfirm, f.u.dialog.ContainsDialog(dialog.ReloadConfirmID))
		})
	}
}
