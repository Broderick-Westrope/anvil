package cmd

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/reload"
	"github.com/Broderick-Westrope/anvil/internal/skills"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiclient"
	"github.com/Broderick-Westrope/anvil/internal/workspace/remote"
	"github.com/spf13/cobra"
)

// submitParkedToHost sends parked prompts to the host through client
// without waiting for their turns, so the host runs the first and queues
// the rest behind it.
func submitParkedToHost(ctx context.Context, client *apiclient.Client, skill func(string) *skills.Skill) parkedSubmitter {
	return submitParked(func(sessionID, prompt string, item reload.ParkedItem) error {
		params := map[string]any{
			"session_id": sessionID,
			"prompt":     prompt,
			"input":      api.QueuedInput{Text: item.Text, Skills: item.Skills},
		}
		_, err := client.Call(ctx, "turn.submit", params, nil)
		return err
	}, skill)
}

// submitParked sends each session's parked prompts in order, with their
// skills rendered in front as the composer does. A session stops at the
// first prompt it can't send as the composer would: a slash command, which
// only the TUI expands, a skill that's no longer active, or a refused send.
// That prompt and the ones behind it stay parked.
func submitParked(send func(sessionID, prompt string, item reload.ParkedItem) error, skill func(string) *skills.Skill) parkedSubmitter {
	return func(parked map[string][]reload.ParkedItem) map[string][]reload.ParkedItem {
		left := make(map[string][]reload.ParkedItem)
		for _, id := range slices.Sorted(maps.Keys(parked)) {
			items := parked[id]
			for i, item := range items {
				prompt, ok := renderParked(item, skill)
				if ok {
					if err := send(id, prompt, item); err != nil {
						slog.Warn("Failed to send a carried prompt to the host", "session", id, "error", err)
						ok = false
					}
				}
				if !ok {
					left[id] = items[i:]
					break
				}
			}
		}
		return left
	}
}

// renderParked is the prompt the composer would send for item, or false
// when only the TUI can send it.
func renderParked(item reload.ParkedItem, skill func(string) *skills.Skill) (string, bool) {
	if strings.HasPrefix(item.Text, "/") {
		return "", false
	}
	parts := make([]string, 0, len(item.Skills)+1)
	for _, name := range item.Skills {
		s := skill(name)
		if s == nil {
			return "", false
		}
		parts = append(parts, skills.FormatContentXML(s.Name, s.Instructions))
	}
	return strings.Join(append(parts, item.Text), "\n\n"), true
}

// hostModes sets the host's modes at startup. The workspace's own setters
// wait to see their change on the event stream, which isn't read until the
// TUI runs, so these don't wait.
type hostModes struct {
	ctx        context.Context
	client     *apiclient.Client
	configured bool
}

func newHostModes(ctx context.Context, client *apiclient.Client, ws *remote.Workspace) hostModes {
	return hostModes{ctx: ctx, client: client, configured: ws.PermissionBouncerConfigured()}
}

func (m hostModes) PermissionBouncerConfigured() bool { return m.configured }

func (m hostModes) PermissionSetBouncerMode(mode permission.BouncerMode) {
	m.set(map[string]any{"bouncer": string(mode)})
}

func (m hostModes) PermissionSetYoloLevel(level config.YoloLevel) {
	m.set(map[string]any{"yolo_level": int(level)})
}

func (m hostModes) set(params map[string]any) {
	if _, err := m.client.Call(m.ctx, "modes.set", params, nil); err != nil {
		slog.Warn("Failed to set the host's modes", "error", err)
	}
}

// applyYoloFlag sets the host's yolo level when --yolo was passed. Modes
// belong to the host, so without the flag the client leaves them alone.
func applyYoloFlag(cmd *cobra.Command, perms interface {
	PermissionSetYoloLevel(config.YoloLevel)
},
) error {
	flag := cmd.Flags().Lookup("yolo")
	if flag == nil || !flag.Changed {
		return nil
	}
	level, err := config.ParseYoloLevel(flag.Value.String())
	if err != nil {
		return err
	}
	perms.PermissionSetYoloLevel(level)
	return nil
}

// draftOnlyHandoff replaces the handoff an attached client's reload wrote
// with one carrying only its draft, and returns the new path. The UI
// carries the queues and modes too, but the host holds those and keeps
// running, so the replacement client must not send or set them again.
func draftOnlyHandoff(dir, path string) (string, error) {
	h, err := reload.Load(dir, path)
	if err != nil {
		return "", fmt.Errorf("load reload handoff: %w", err)
	}
	draft, err := reload.Write(dir, reload.Handoff{SessionID: h.SessionID, Draft: h.Draft, FromVersion: h.FromVersion})
	if err != nil {
		return "", fmt.Errorf("write reload handoff: %w", err)
	}
	if err := reload.Remove(dir, path); err != nil {
		slog.Warn("Failed to remove the full reload handoff", "path", path, "error", err)
	}
	return draft, nil
}
