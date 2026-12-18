package cmd

import (
	"time"

	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/Broderick-Westrope/anvil/internal/version"
)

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
