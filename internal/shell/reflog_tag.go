package shell

import (
	"context"
	"path/filepath"
	"strings"

	"mvdan.cc/sh/v3/interp"
)

// ReflogTag is how the reflog entries of git commands that make commits in
// a shell rooted at rootSessionID name it: their action is
// "<command> <tag>".
func ReflogTag(rootSessionID string) string {
	return "anvil[" + rootSessionID + "]"
}

// A checkout's entry must keep git's own message, which @{-N} and
// git checkout - read.
var commitCommands = map[string]bool{
	"commit": true, "merge": true, "rebase": true, "cherry-pick": true, "revert": true, "am": true, "pull": true,
}

var gitGlobalsWithValue = map[string]bool{
	"-C": true, "-c": true, "--git-dir": true, "--work-tree": true, "--namespace": true, "--config-env": true,
}

// GitInvocation splits git's arguments (without "git") into the
// directories its -C options name, in order, and its subcommand, "" when
// there is none.
func GitInvocation(args []string) (dirs []string, subcommand string) {
	for i := 0; i < len(args); i++ {
		switch {
		case gitGlobalsWithValue[args[i]]:
			if args[i] == "-C" && i+1 < len(args) {
				dirs = append(dirs, args[i+1])
			}
			i++
		case strings.HasPrefix(args[i], "-"):
		default:
			return dirs, args[i]
		}
	}
	return dirs, ""
}

type extraEnvKey struct{}

func reflogTagHandler() func(next interp.ExecHandlerFunc) interp.ExecHandlerFunc {
	return func(next interp.ExecHandlerFunc) interp.ExecHandlerFunc {
		return func(ctx context.Context, args []string) error {
			if len(args) == 0 || filepath.Base(args[0]) != "git" {
				return next(ctx, args)
			}
			_, command := GitInvocation(args[1:])
			if !commitCommands[command] {
				return next(ctx, args)
			}
			env := interp.HandlerCtx(ctx).Env
			root := env.Get("ANVIL_ROOT_SESSION_ID").String()
			if root == "" || env.Get("GIT_REFLOG_ACTION").IsSet() {
				return next(ctx, args)
			}
			return next(context.WithValue(ctx, extraEnvKey{}, []string{"GIT_REFLOG_ACTION=" + command + " " + ReflogTag(root)}), args)
		}
	}
}
