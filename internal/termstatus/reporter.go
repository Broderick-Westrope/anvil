package termstatus

import (
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

// Config is what a window reports with.
type Config struct {
	// Chief is set in the chief window, which resumes with --chief.
	Chief bool
	// Token is the Program Resume token the window inherited; without one
	// the window sends no resume reports.
	Token string
}

// Enabled reports whether a window whose startup environment is env should
// report. Inside Herdr, Anvil reports through Herdr's CLI instead, and a
// Herdr pane that has seen OSC 7501 ignores those reports (herdr#6424).
func Enabled(env []string) bool {
	for i := len(env) - 1; i >= 0; i-- {
		if value, ok := strings.CutPrefix(env[i], "HERDR_ENV="); ok {
			return value != "1"
		}
	}
	return true
}

const debounceDelay = 150 * time.Millisecond

// Reporter sends debounced reports from one goroutine through send, which
// must write them to the terminal in order and in step with the TUI's own
// output, so the caller never blocks and a report never splits a frame.
type Reporter struct {
	cfg      Config
	send     func(string)
	now      func() time.Time
	pid      int
	debounce time.Duration

	mu      sync.Mutex
	latest  State
	has     bool
	sawBusy bool // A working/blocked snapshot arrived since the last flush.

	wake chan struct{} // Capacity 1.
	stop chan struct{}
	done chan struct{}
	once sync.Once

	// Owned by the loop goroutine; Close reads them only after <-done.
	shown       State // As last reported, with Status as sent.
	shownAny    bool
	resumed     []string // Command last registered; nil when none is.
	resumedSent bool     // A resume report was ever sent.
}

// Start begins reporting for cfg through send.
func Start(cfg Config, send func(string)) *Reporter {
	return start(cfg, send, time.Now, os.Getpid(), debounceDelay)
}

func start(cfg Config, send func(string), now func() time.Time, pid int, debounce time.Duration) *Reporter {
	r := &Reporter{
		cfg:      cfg,
		send:     send,
		now:      now,
		pid:      pid,
		debounce: debounce,
		wake:     make(chan struct{}, 1),
		stop:     make(chan struct{}),
		done:     make(chan struct{}),
	}
	go r.loop()
	return r
}

// Update records the latest snapshot. It never blocks, and wakes the sender
// only when the snapshot changed. It is a no-op on a nil Reporter.
func (r *Reporter) Update(s State) {
	if r == nil {
		return
	}
	r.mu.Lock()
	if s.Status != StatusIdle {
		r.sawBusy = true
	}
	if r.has && s == r.latest {
		r.mu.Unlock()
		return
	}
	r.latest = s
	r.has = true
	r.mu.Unlock()

	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Close stops the sender. ended means the user closed the window, so out
// (the terminal, once the TUI has let go of it) gets reports clearing the
// window's status and resume command; a window killed with its terminal
// keeps them, so the terminal can reopen it. Safe on a nil Reporter and to
// call more than once.
func (r *Reporter) Close(out io.Writer, ended bool) {
	if r == nil {
		return
	}
	r.once.Do(func() {
		close(r.stop)
		<-r.done
		if !ended {
			return
		}
		var b strings.Builder
		if r.shownAny {
			b.WriteString(statusClear)
		}
		if r.resumedSent {
			b.WriteString(resumeReport(r.cfg.Token, r.pid, r.now(), nil))
		}
		if b.Len() > 0 {
			_, _ = io.WriteString(out, b.String())
		}
	})
}

func (r *Reporter) loop() {
	defer close(r.done)
	timer := time.NewTimer(r.debounce)
	timer.Stop()
	defer timer.Stop()
	first := true
	for {
		select {
		case <-r.stop:
			return
		case <-r.wake:
			if first {
				first = false
				r.flush()
				continue
			}
			timer.Reset(r.debounce)
		case <-timer.C:
			r.flush()
		}
	}
}

// flush sends the latest snapshot's reports, those that differ from what
// was last sent, as one write.
func (r *Reporter) flush() {
	r.mu.Lock()
	s := r.latest
	sawBusy := r.sawBusy
	r.sawBusy = false
	r.mu.Unlock()

	s.Status = r.statusAfter(s, sawBusy)
	var b strings.Builder
	if !r.shownAny || s != r.shown {
		b.WriteString(statusReport(s))
		r.shown = s
		r.shownAny = true
	}
	if r.cfg.Token != "" {
		argv := resumeArgs(s.SessionID, r.cfg.Chief)
		if !slices.Equal(argv, r.resumed) || (argv != nil && !r.resumedSent) {
			b.WriteString(resumeReport(r.cfg.Token, r.pid, r.now(), argv))
			r.resumed = argv
			r.resumedSent = true
		}
	}
	if b.Len() > 0 {
		r.send(b.String())
	}
}

// statusAfter is the status to show for s. An idle snapshot after a run
// shows done, even when the run started and ended inside one debounce
// window, and stays done until the next run or a change of session.
func (r *Reporter) statusAfter(s State, sawBusy bool) Status {
	if s.Status != StatusIdle || !r.shownAny {
		return s.Status
	}
	if r.shown.Status == statusDone && r.shown.SessionID == s.SessionID {
		return statusDone
	}
	if sawBusy || r.shown.Status == StatusWorking || r.shown.Status == StatusBlocked {
		return statusDone
	}
	return StatusIdle
}
