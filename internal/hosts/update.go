package hosts

import (
	"context"
	"log/slog"
	"time"
)

// UpdateWatch restarts a host by itself for a new binary installed over
// its executable.
type UpdateWatch struct {
	// Polls drives each hash of the executable.
	Polls <-chan time.Time
	// Checks drives each check of whether a host with an update waiting
	// has gone quiet.
	Checks <-chan time.Time
	// Running is the build ID of this process's binary.
	Running string
	// Hash reads the build ID of the executable on disk now.
	Hash func() (string, error)
	// Busy reports whether the host has work a restart would interrupt.
	Busy func() bool
	// LastInput is when a client last did anything.
	LastInput func() time.Time
	// Restart starts the restart, failing when the new binary fails its
	// preflight.
	Restart func(ctx context.Context) error
	// Ready publishes the build waiting for a restart, or "" for none.
	Ready func(buildID string)
	// Failed publishes a build whose restart failed and why, or "" for
	// none.
	Failed func(buildID, reason string)
}

const (
	// UpdatePoll is how often a host hashes its executable for a new
	// build.
	UpdatePoll = time.Minute
	// UpdateCheck is how often a host with an update waiting checks
	// whether it has gone quiet.
	UpdateCheck = 5 * time.Second
	// InputQuiet is how long a host waits after a client's last input
	// before restarting by itself, so a restart doesn't land while
	// someone reads.
	InputQuiet = 30 * time.Second
	// UpdateRetry is how long a host waits before trying a build whose
	// restart failed once more, since a failure may pass, such as a config
	// error fixed since; a second failure is final.
	UpdateRetry = 10 * time.Minute
)

// Run watches until ctx ends.
func (w UpdateWatch) Run(ctx context.Context) {
	u := updater{w: w}
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-w.Polls:
			u.poll(ctx, now)
		case now := <-w.Checks:
			if u.pending != "" {
				u.try(ctx, now)
			}
		}
	}
}

// updater is what an UpdateWatch has seen of the executable.
type updater struct {
	w UpdateWatch
	// last is the previous poll's build, "" when it couldn't read one.
	last string
	// pending is the build waiting for the host to go quiet.
	pending string
	// failed is the last build that failed its restart, at failedAt;
	// retried marks it tried once more, after which it isn't again.
	failed   string
	failedAt time.Time
	retried  bool
}

func (u *updater) poll(ctx context.Context, now time.Time) {
	hash, err := u.w.Hash()
	if err != nil {
		slog.Warn("Failed to read the executable's build ID for updates", "error", err)
		u.last = ""
		return
	}
	switch {
	case hash == u.last && hash != u.w.Running && u.mayTry(hash, now):
		if u.failed != "" && hash != u.failed {
			u.failed, u.retried = "", false
			u.w.Failed("", "")
		}
		u.pending = hash
		u.try(ctx, now)
	case u.pending != "":
		u.pending = ""
		u.w.Ready("")
	}
	u.last = hash
}

// try restarts the host onto the pending build when it is quiet, and
// otherwise says the update is ready.
func (u *updater) try(ctx context.Context, now time.Time) {
	if u.w.Busy() || now.Sub(u.w.LastInput()) < InputQuiet {
		u.w.Ready(u.pending)
		return
	}
	if err := u.w.Restart(ctx); err != nil {
		slog.Warn("The new build can't restart the host; keeping this one", "build", u.pending, "error", err)
		u.retried = u.failed == u.pending
		u.failed, u.failedAt = u.pending, now
		u.w.Ready("")
		u.w.Failed(u.pending, err.Error())
	}
	u.pending = ""
}

// mayTry reports whether hash may be tried: any build but one that failed,
// which is tried once more after UpdateRetry.
func (u *updater) mayTry(hash string, now time.Time) bool {
	return hash != u.failed || !u.retried && now.Sub(u.failedAt) >= UpdateRetry
}
