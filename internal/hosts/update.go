package hosts

import (
	"context"
	"errors"
	"log/slog"
	"time"
)

type UpdateWatch struct {
	Polls     <-chan time.Time
	Checks    <-chan time.Time
	Running   string
	Hash      func() (string, error)
	Busy      func() bool
	Blocked   func() bool
	LastInput func() time.Time
	Restart   func(ctx context.Context) error
	Ready     func(buildID string, restartAt time.Time)
	Failed    func(buildID, reason string)
}

const (
	UpdatePoll  = time.Minute
	UpdateCheck = 5 * time.Second
	InputQuiet  = 30 * time.Second
	UpdateRetry = 10 * time.Minute
	UpdateDelay = 5 * time.Minute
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
	w            UpdateWatch
	last         string
	pending      string
	pendingSince time.Time
	failed       string
	failedAt     time.Time
	retried      bool
	shown        heldUpdate
}

type heldUpdate struct {
	buildID   string
	restartAt time.Time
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
		if u.pending != hash {
			u.pending, u.pendingSince = hash, now
		}
		u.try(ctx, now)
	case u.pending != "":
		u.pending = ""
		u.show(heldUpdate{})
	}
	u.last = hash
}

func (u *updater) try(ctx context.Context, now time.Time) {
	if hold, ok := u.hold(now); ok {
		u.show(hold)
		return
	}
	if err := u.w.Restart(ctx); err != nil {
		if errors.Is(err, context.Canceled) {
			return
		}
		slog.Warn("The new build can't restart the host; keeping this one", "build", u.pending, "error", err)
		u.retried = u.failed == u.pending
		u.failed, u.failedAt = u.pending, now
		u.show(heldUpdate{})
		u.w.Failed(u.pending, err.Error())
	}
	u.pending = ""
}

func (u *updater) hold(now time.Time) (heldUpdate, bool) {
	restartAt := u.pendingSince.Add(UpdateDelay)
	blocked := u.w.Blocked()
	busy := u.w.Busy()
	waiting := heldUpdate{buildID: u.pending}
	if busy {
		waiting.restartAt = restartAt
	}
	switch {
	case blocked, now.Sub(u.w.LastInput()) < InputQuiet:
		return waiting, true
	case busy && now.Before(restartAt):
		return waiting, true
	}
	return heldUpdate{}, false
}

func (u *updater) show(h heldUpdate) {
	if h == u.shown {
		return
	}
	u.shown = h
	u.w.Ready(h.buildID, h.restartAt)
}

func (u *updater) mayTry(hash string, now time.Time) bool {
	return hash != u.failed || !u.retried && now.Sub(u.failedAt) >= UpdateRetry
}
