package cmd

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/reload"
	"github.com/Broderick-Westrope/anvil/internal/skills"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiclient"
	"github.com/spf13/cobra"
)

func submitParkedToHost(ctx context.Context, client *apiclient.Client, skill func(string) *skills.Skill) parkedSubmitter {
	return submitParked(func(sessionID, prompt string, item reload.ParkedItem) error {
		params := map[string]any{
			"session_id": sessionID,
			"prompt":     prompt,
			"input":      api.QueuedInput{Text: item.Text, Skills: item.Skills, Untyped: item.Untyped, Forwarded: item.Forwarded},
		}
		_, err := client.Call(ctx, "turn.submit", params, nil)
		return err
	}, skill)
}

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
