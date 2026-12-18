package cmd

import (
	"time"

	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/Broderick-Westrope/anvil/internal/version"
)

// hostUpdateWatch restarts a host running build running by itself, through
// restart as instance.reload does, once a new build installed at exe finds
// it quiet: not restarting already, not busy, and with no client input for
// a while. Until then ready publishes the waiting build. Set its Polls and
// Checks before running it.
func hostUpdateWatch(exe, running string, restart *hostRestart, busy func() bool, ready func(string), failed func(buildID, reason string), lastInput func() time.Time) hosts.UpdateWatch {
	return hosts.UpdateWatch{
		Running:   running,
		Hash:      version.NewFileWatch(exe).BuildID,
		Busy:      func() bool { return !restart.idle() || busy() },
		LastInput: lastInput,
		Restart:   restart.start,
		Ready:     ready,
		Failed:    failed,
	}
}
