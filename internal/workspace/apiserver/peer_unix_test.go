//go:build unix

package apiserver_test

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
)

const (
	// orphanEnv holds the path of a copy of this binary named like an
	// editor, which the process started with it starts and orphans.
	orphanEnv = "ANVIL_APISERVER_TEST_ORPHAN"
	// editorEnv holds the PID of the process that started the editor,
	// which waits to be orphaned before starting the child.
	editorEnv = "ANVIL_APISERVER_TEST_EDITOR"
)

// runPeerStage runs this process's stage of a peer chain built from
// re-runs of this binary, and reports whether it did.
func runPeerStage() bool {
	if editor := os.Getenv(orphanEnv); editor != "" {
		cmd := exec.CommandContext(context.Background(), editor)
		cmd.Env = append(withoutEnv(orphanEnv), editorEnv+"="+strconv.Itoa(os.Getpid()))
		cmd.Stdout = os.Stdout
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			_, _ = os.Stdout.WriteString("error: " + err.Error())
		}
		return true
	}
	if parent := os.Getenv(editorEnv); parent != "" {
		deadline := time.Now().Add(10 * time.Second)
		for strconv.Itoa(os.Getppid()) == parent {
			if time.Now().After(deadline) {
				_, _ = os.Stdout.WriteString("error: never orphaned")
				return true
			}
			time.Sleep(10 * time.Millisecond)
		}
		cmd := exec.CommandContext(context.Background(), os.Args[0])
		cmd.Env = withoutEnv(editorEnv)
		cmd.Stdout = os.Stdout
		if err := cmd.Run(); err != nil {
			_, _ = os.Stdout.WriteString("error: " + err.Error())
		}
		return true
	}
	return false
}

func withoutEnv(name string) []string {
	return slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, name+"=") })
}

func TestAnOrphanedPeerUnderAnEditorMaySubmitAReview(t *testing.T) {
	h := startPeers(t, apiserver.InspectPeers)
	editor := filepath.Join(t.TempDir(), "code")
	copyExecutable(t, os.Args[0], editor)

	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), orphanEnv+"="+editor, childSocketEnv+"="+h.socket, childMethodEnv+"=review.submit")
	out, err := cmd.Output()

	require.NoError(t, err)
	require.Equal(t, api.ReasonBadRequest, string(out), "an editor's peer reaches review.submit, which refuses an empty review")
}

func copyExecutable(t *testing.T, from, to string) {
	t.Helper()
	src, err := os.Open(from)
	require.NoError(t, err)
	defer func() { _ = src.Close() }()
	dst, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o755)
	require.NoError(t, err)
	_, err = io.Copy(dst, src)
	require.NoError(t, err)
	require.NoError(t, dst.Close())
}
