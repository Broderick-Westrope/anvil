package model

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
	"github.com/stretchr/testify/require"
)

const copyTestSessionID = "3f2b9c1e-7a4d-4e1b-9c2f-0123456789ab"

func TestSessionIDCopyOffersNothingWithoutASession(t *testing.T) {
	t.Parallel()

	f := newSessionIDCopy(&fakeHost{overlay: dialog.NewOverlay()}, common.DefaultCommon(nil))

	require.Empty(t, f.PaletteEntries())
}

func TestSessionIDCopyCopiesTheIDAndTheResumeCommand(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		id     string
		text   string
		notice string
	}{
		"session ID":     {id: "copy_session_id", text: copyTestSessionID, notice: "Copied session ID"},
		"resume command": {id: "copy_resume_command", text: "anvil --session " + copyTestSessionID + " --there", notice: "Copied resume command"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			host := &fakeHost{session: &session.Session{ID: copyTestSessionID}, overlay: dialog.NewOverlay()}
			f := newSessionIDCopy(host, common.DefaultCommon(nil))
			host.overlay.OpenDialog(&stubDialog{id: dialog.CommandsID})

			var entry *dialog.CommandItem
			for _, e := range f.PaletteEntries() {
				if e.ID() == tc.id {
					entry = e
				}
			}
			require.NotNil(t, entry, "palette entry %s", tc.id)

			cmd, ok := f.HandleAction(entry.Action())
			require.True(t, ok)
			requireCopied(t, cmd, tc.text, tc.notice)
			require.False(t, host.overlay.ContainsDialog(dialog.CommandsID), "copying closes the palette")
		})
	}
}

func TestSessionIDCopyLeavesOtherActions(t *testing.T) {
	t.Parallel()

	host := &fakeHost{session: &session.Session{ID: copyTestSessionID}, overlay: dialog.NewOverlay()}
	host.overlay.OpenDialog(&stubDialog{id: dialog.CommandsID})
	f := newSessionIDCopy(host, common.DefaultCommon(nil))

	cmd, ok := f.HandleAction(dialog.ActionNewSession{})
	require.False(t, ok)
	require.Nil(t, cmd)
	require.True(t, host.overlay.ContainsDialog(dialog.CommandsID))
}

func TestPaletteCopySessionIDThroughUI(t *testing.T) {
	t.Parallel()

	f := newUIFixture(t)
	f.u.features.register(newSessionIDCopy(uiHost{f.u}, f.u.com))
	f.press(tea.KeyPressMsg{Code: 'p', Mod: tea.ModCtrl})
	require.True(t, f.u.dialog.ContainsDialog(dialog.CommandsID))
	for _, k := range typeKeys("copy session id") {
		f.u.Update(k)
	}
	_, cmd := f.u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})

	requireCopied(t, cmd, "sess-1", "Copied session ID")
	require.False(t, f.u.dialog.ContainsDialog(dialog.CommandsID))
}

func TestPaletteHasNoCopyCommandsWithoutASession(t *testing.T) {
	t.Parallel()

	f := newUIFixture(t)
	f.u.session = nil
	f.u.features.register(newSessionIDCopy(uiHost{f.u}, f.u.com))

	require.Empty(t, f.u.features.paletteEntries())
}

func TestSessionIDCopyResumesTheChiefWithChief(t *testing.T) {
	t.Parallel()

	host := &fakeHost{session: &session.Session{ID: copyTestSessionID}, overlay: dialog.NewOverlay()}
	f := newSessionIDCopy(host, common.DefaultCommon(&uiTestWorkspace{chief: copyTestSessionID}))

	var entry *dialog.CommandItem
	for _, e := range f.PaletteEntries() {
		if e.ID() == "copy_resume_command" {
			entry = e
		}
	}
	require.NotNil(t, entry)
	cmd, ok := f.HandleAction(entry.Action())
	require.True(t, ok)
	requireCopied(t, cmd, "anvil --chief", "Copied resume command")
}
