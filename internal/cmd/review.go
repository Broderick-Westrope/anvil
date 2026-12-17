package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiclient"
	"github.com/spf13/cobra"
)

var reviewCmd = &cobra.Command{
	Use:   "review",
	Short: "Send code review comments to the Anvil lead that made the change",
}

var reviewSubmitCmd = &cobra.Command{
	Use:   "submit",
	Short: "Send review comments, read as JSON from stdin, to the lead that owns the branch",
	Long: `Send review comments to the lead whose change is on the branch: a running lead
gets them as a message, a stopped one's chief gets them about it. With no
owning lead and exactly one listening chief, the chief gets them. Comments
are a JSON array on stdin: [{"path":"a.go","line":3,"end_line":5,"body":"..."}],
with paths relative to the worktree. Editor extensions such as Revu run this.`,
	Example: `echo '[{"path":"main.go","line":12,"body":"name it after the domain"}]' | anvil review submit`,
	Args:    cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		worktree, _ := cmd.Flags().GetString("worktree")
		branch, _ := cmd.Flags().GetString("branch")
		ctx := cmd.Context()
		if worktree == "" {
			cwd, err := ResolveCwd(cmd)
			if err != nil {
				return err
			}
			if worktree, err = gitOutput(ctx, cwd, "rev-parse", "--show-toplevel"); err != nil {
				return fmt.Errorf("find the worktree: %w", err)
			}
		}
		if branch == "" {
			var err error
			if branch, err = gitOutput(ctx, worktree, "symbolic-ref", "--short", "HEAD"); err != nil {
				return fmt.Errorf("find the branch: %w", err)
			}
		}
		raw, err := io.ReadAll(cmd.InOrStdin())
		if err != nil {
			return err
		}
		var comments []map[string]any
		if err := json.Unmarshal(raw, &comments); err != nil || len(comments) == 0 {
			return errors.New("stdin must be a non-empty JSON array of comments")
		}
		dataDir, _ := cmd.Flags().GetString("data-dir")
		if dataDir == "" {
			dataDir = config.GlobalDataDir()
		}
		endpoints, err := apiclient.ChiefEndpoints(dataDir)
		if err != nil {
			return err
		}
		client := apiclient.NewID("review")
		submit := func(ctx context.Context, ep api.Endpoint, ownerOnly bool) (api.ReviewResult, error) {
			var got api.ReviewResult
			_, err := apiclient.New(ep.Socket, client).Call(ctx, "review.submit", map[string]any{
				"worktree": worktree, "branch": branch, "comments": comments, "owner_only": ownerOnly,
			}, &got)
			return got, err
		}
		got, _, err := apiclient.RouteReview(ctx, endpoints, submit)
		if err != nil {
			return err
		}
		return printJSON(cmd.OutOrStdout(), got)
	},
}

func init() {
	reviewSubmitCmd.Flags().String("worktree", "", "Worktree the comments are on (default: the current directory's)")
	reviewSubmitCmd.Flags().String("branch", "", "Branch the comments are on (default: the worktree's)")
	reviewCmd.AddCommand(reviewSubmitCmd)
}

func gitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}
