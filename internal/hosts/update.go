package hosts

import (
	"context"
	"log/slog"
	"time"
)

type UpdateWatch struct {
	Polls     <-chan time.Time
	Checks    <-chan time.Time
	Running   string
	Hash      func() (string, error)
	Busy      func() bool
	LastInput func() time.Time
	Restart   func(ctx context.Context) error
	Ready     func(buildID string)
	Failed    func(buildID, reason string)
}

const (
	UpdatePoll  = time.Minute
	UpdateCheck = 5 * time.Second
	InputQuiet  = 30 * time.Second
	UpdateRetry = 10 * time.Minute
)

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

type updater struct {
	w        UpdateWatch
	last     string
	pending  string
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

func (u *updater) mayTry(hash string, now time.Time) bool {
	return hash != u.failed || !u.retried && now.Sub(u.failedAt) >= UpdateRetry
}
