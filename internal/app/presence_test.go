package app

import (
	"cmp"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// fakeClock drives the waker's clock and focus-lapse timers by hand.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*fakeTimer
}

type fakeTimer struct {
	clock   *fakeClock
	at      time.Time
	f       func()
	stopped bool
}

func (t *fakeTimer) Stop() bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	was := !t.stopped
	t.stopped = true
	return was
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) AfterFunc(d time.Duration, f func()) timerStopper {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &fakeTimer{clock: c, at: c.now.Add(d), f: f}
	c.timers = append(c.timers, t)
	return t
}

// advance moves the clock on and runs the timers now due.
func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	var due []*fakeTimer
	for _, t := range c.timers {
		if !t.stopped && !t.at.After(c.now) {
			t.stopped = true
			due = append(due, t)
		}
	}
	c.mu.Unlock()
	for _, t := range due {
		t.f()
	}
}

func useFakeClock(f *wakerFixture) *fakeClock {
	clock := &fakeClock{now: time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)}
	f.waker.now = clock.Now
	f.waker.afterFunc = clock.AfterFunc
	return clock
}

func focused(b bool) *bool { return &b }

func (f *wakerFixture) triggered(sessionID string) bool {
	f.waker.mu.Lock()
	defer f.waker.mu.Unlock()
	return f.waker.triggered[sessionID]
}

type presenceStep struct {
	client  string
	session string
	p       Presence
	forget  bool
	advance time.Duration
}

func TestJobWaker_AggregatesClientPresence(t *testing.T) {
	t.Parallel()
	draft := Presence{Open: true, HasDraft: true}
	tests := map[string]struct {
		steps    []presenceStep
		eligible bool
	}{
		"no client has it open": {},
		"a local draft blocks": {
			steps: []presenceStep{{client: LocalClientID, p: draft}},
		},
		"local branch navigation blocks": {
			steps: []presenceStep{{client: LocalClientID, p: Presence{Open: true, Navigating: true}}},
		},
		"an idle second client does not unblock a local draft": {
			steps: []presenceStep{
				{client: LocalClientID, p: draft},
				{client: "web", p: Presence{Open: true, Focused: focused(true)}},
			},
		},
		"an idle client alone is eligible": {
			steps:    []presenceStep{{client: "web", p: Presence{Open: true, Focused: focused(true)}}},
			eligible: true,
		},
		"a client that closed the session no longer blocks it": {
			steps: []presenceStep{
				{client: "web", p: draft},
				{client: "web", p: Presence{HasDraft: true}},
				{client: LocalClientID, p: Presence{Open: true}},
			},
			eligible: true,
		},
		"a forgotten client no longer blocks": {
			steps: []presenceStep{
				{client: LocalClientID, p: Presence{Open: true}},
				{client: "web", p: draft},
				{client: "web", forget: true},
			},
			eligible: true,
		},
		"forgetting the only client closes the session": {
			steps: []presenceStep{
				{client: "web", p: Presence{Open: true}},
				{client: "web", forget: true},
			},
		},
		"a draft with unknown focus blocks indefinitely": {
			steps: []presenceStep{
				{client: "web", p: draft},
				{advance: time.Hour},
			},
		},
		"a focused draft blocks however long it stays focused": {
			steps: []presenceStep{
				{client: "web", p: Presence{Open: true, HasDraft: true, Focused: focused(true)}},
				{advance: time.Hour},
			},
		},
		"an unfocused draft blocks within the window": {
			steps: []presenceStep{
				{client: "web", p: Presence{Open: true, HasDraft: true, Focused: focused(true)}},
				{client: "web", p: Presence{Open: true, HasDraft: true, Focused: focused(false)}},
				{advance: focusWindow - time.Second},
			},
		},
		"an unfocused draft stops blocking after ten minutes": {
			steps: []presenceStep{
				{client: "web", p: Presence{Open: true, HasDraft: true, Focused: focused(true)}},
				{client: "web", p: Presence{Open: true, HasDraft: true, Focused: focused(false)}},
				{advance: 10 * time.Minute},
			},
			eligible: true,
		},
		"a repeated unfocused report keeps the original window": {
			steps: []presenceStep{
				{client: "web", p: Presence{Open: true, HasDraft: true, Focused: focused(true)}},
				{client: "web", p: Presence{Open: true, HasDraft: true, Focused: focused(false)}},
				{advance: 6 * time.Minute},
				{client: "web", p: Presence{Open: true, HasDraft: true, Focused: focused(false)}},
				{advance: 5 * time.Minute},
			},
			eligible: true,
		},
		"a client never seen focused does not block": {
			steps: []presenceStep{
				{client: "web", p: Presence{Open: true, HasDraft: true, Focused: focused(false)}},
			},
			eligible: true,
		},
		"refocusing restarts the window": {
			steps: []presenceStep{
				{client: "web", p: Presence{Open: true, HasDraft: true, Focused: focused(true)}},
				{client: "web", p: Presence{Open: true, HasDraft: true, Focused: focused(false)}},
				{advance: 20 * time.Minute},
				{client: "web", p: Presence{Open: true, HasDraft: true, Focused: focused(true)}},
				{client: "web", p: Presence{Open: true, HasDraft: true, Focused: focused(false)}},
				{advance: 5 * time.Minute},
			},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newWakerFixture(t)
			clock := useFakeClock(f)
			for _, s := range tc.steps {
				switch {
				case s.advance > 0:
					clock.advance(s.advance)
				case s.forget:
					f.waker.ForgetClient(s.client)
				default:
					f.waker.SetClientPresence(s.client, topSession, s.p)
				}
			}

			require.Equal(t, tc.eligible, f.waker.eligible(topSession))
		})
	}
}

func TestJobWaker_SecondIdleClientDoesNotWakeOverALocalDraft(t *testing.T) {
	t.Parallel()
	f := newWakerFixture(t)
	f.waker.SetComposerState(topSession, true, true, false)
	f.waker.SetClientPresence("web", topSession, Presence{Open: true, Focused: focused(true)})
	f.complete("J-top", topSession)

	tries, _ := f.checkNow(t, topSession)

	require.Zero(t, tries)
	require.False(t, f.triggered(topSession))
	require.Equal(t, []string{topSession}, f.agent.held())
}

func TestJobWaker_AnUnfocusedDraftsLapseRechecksTheSession(t *testing.T) {
	t.Parallel()
	f := newWakerFixture(t)
	clock := useFakeClock(f)
	f.waker.SetClientPresence("web", topSession, Presence{Open: true, HasDraft: true, Focused: focused(true)})
	clock.advance(time.Minute)
	f.waker.SetClientPresence("web", topSession, Presence{Open: true, HasDraft: true, Focused: focused(false)})
	f.complete("J-top", topSession)

	tries, _ := f.checkNow(t, topSession)
	require.Zero(t, tries)

	clock.advance(focusWindow - time.Second)
	require.False(t, f.triggered(topSession))

	clock.advance(time.Second)
	require.True(t, f.triggered(topSession))
	_, wakes := f.checkNow(t, topSession)
	require.Equal(t, 1, wakes)
}

func TestJobWaker_LapseWaitsForTheLastUnfocusedDraft(t *testing.T) {
	t.Parallel()
	f := newWakerFixture(t)
	clock := useFakeClock(f)
	unfocus := func(client string) {
		f.waker.SetClientPresence(client, topSession, Presence{Open: true, HasDraft: true, Focused: focused(true)})
		f.waker.SetClientPresence(client, topSession, Presence{Open: true, HasDraft: true, Focused: focused(false)})
	}
	unfocus("web")
	clock.advance(3 * time.Minute)
	unfocus("phone")

	clock.advance(focusWindow - 3*time.Minute)
	require.True(t, f.triggered(topSession))
	require.False(t, f.waker.eligible(topSession))

	f.waker.mu.Lock()
	f.waker.triggered = make(map[string]bool)
	f.waker.mu.Unlock()
	clock.advance(3 * time.Minute)
	require.True(t, f.triggered(topSession))
	require.True(t, f.waker.eligible(topSession))
}

func TestJobWaker_PresenceChangesStopStaleLapses(t *testing.T) {
	t.Parallel()
	tests := map[string]func(f *wakerFixture){
		"forgetting the client": func(f *wakerFixture) { f.waker.ForgetClient("web") },
		"clearing the draft": func(f *wakerFixture) {
			f.waker.SetClientPresence("web", topSession, Presence{Open: true, Focused: focused(false)})
		},
		"closing the waker": func(f *wakerFixture) { f.waker.close() },
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newWakerFixture(t)
			clock := useFakeClock(f)
			f.waker.SetClientPresence(LocalClientID, topSession, Presence{Open: true, HasDraft: true})
			f.waker.SetClientPresence("web", topSession, Presence{Open: true, HasDraft: true, Focused: focused(true)})
			f.waker.SetClientPresence("web", topSession, Presence{Open: true, HasDraft: true, Focused: focused(false)})

			change(f)
			clock.advance(focusWindow)

			require.False(t, f.triggered(topSession))
		})
	}
}

func TestJobWaker_ForgettingTheBlockingClientWakes(t *testing.T) {
	t.Parallel()
	f := newWakerFixture(t)
	f.startLoop(t)
	f.waker.SetComposerState(topSession, true, false, false)
	f.waker.SetClientPresence("web", topSession, Presence{Open: true, HasDraft: true})
	f.complete("J-top", topSession)

	f.waker.ForgetClient("web")

	f.requireWakes(t, 1)
}

func TestJobWaker_CheckAllCoversSessionsOpenOnlyInAnotherClient(t *testing.T) {
	t.Parallel()
	f := newWakerFixture(t)
	f.waker.SetClientPresence("web", topSession, Presence{Open: true})
	f.complete("J-top", topSession)

	f.waker.checkAll(t.Context())

	require.True(t, f.waker.wait(t.Context()))
	_, wakes := f.agent.counts()
	require.Equal(t, 1, wakes)
}

func TestJobWaker_HerdrTabIsTheMostRecentlyFocusedViewers(t *testing.T) {
	t.Parallel()
	tab := func(id string) Presence { return Presence{Open: true, HerdrTab: id, HerdrPane: id + "-pane"} }
	tests := map[string]struct {
		steps []presenceStep
		want  string
	}{
		"no client views the session": {},
		"one viewer gives its tab": {
			steps: []presenceStep{{client: "a", p: tab("tab-a")}},
			want:  "tab-a",
		},
		"a viewer with no tab gives none": {
			steps: []presenceStep{{client: LocalClientID, p: Presence{Open: true}}},
		},
		"a viewer with no tab doesn't hide one with a tab": {
			steps: []presenceStep{
				{client: "a", p: Presence{Open: true}},
				{client: "b", p: tab("tab-b")},
			},
			want: "tab-b",
		},
		"a viewer of another session gives none": {
			steps: []presenceStep{{client: "a", session: siblingSession, p: tab("tab-a")}},
		},
		"a client that closed the session gives none": {
			steps: []presenceStep{
				{client: "a", p: tab("tab-a")},
				{client: "a", p: Presence{HerdrTab: "tab-a"}},
			},
		},
		"a forgotten client gives none": {
			steps: []presenceStep{
				{client: "a", p: tab("tab-a")},
				{client: "a", forget: true},
			},
		},
		"the later of two viewers wins": {
			steps: []presenceStep{
				{client: "a", p: tab("tab-a")},
				{advance: time.Second},
				{client: "b", p: tab("tab-b")},
			},
			want: "tab-b",
		},
		"refocusing the earlier viewer wins it back": {
			steps: []presenceStep{
				{client: "a", p: tab("tab-a")},
				{advance: time.Second},
				{client: "b", p: tab("tab-b")},
				{advance: time.Second},
				{client: "a", p: Presence{Open: true, HerdrTab: "tab-a", Focused: focused(true)}},
			},
			want: "tab-a",
		},
		"an unfocused report doesn't win": {
			steps: []presenceStep{
				{client: "a", p: tab("tab-a")},
				{advance: time.Second},
				{client: "b", p: Presence{Open: true, HerdrTab: "tab-b", Focused: focused(false)}},
			},
			want: "tab-a",
		},
		"focus on another session counts": {
			steps: []presenceStep{
				{client: "a", p: tab("tab-a")},
				{client: "b", p: tab("tab-b")},
				{advance: time.Second},
				{client: "a", session: siblingSession, p: Presence{Open: true, HerdrTab: "tab-a", Focused: focused(true)}},
			},
			want: "tab-a",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newWakerFixture(t)
			clock := useFakeClock(f)
			for _, s := range tc.steps {
				switch {
				case s.advance > 0:
					clock.advance(s.advance)
				case s.forget:
					f.waker.ForgetClient(s.client)
				default:
					f.waker.SetClientPresence(s.client, cmp.Or(s.session, topSession), s.p)
				}
			}

			require.Equal(t, tc.want, f.waker.HerdrTab(topSession))
		})
	}
}

func TestJobWaker_HerdrPanesAreTheViewersMostRecentlyFocusedFirst(t *testing.T) {
	t.Parallel()
	f := newWakerFixture(t)
	clock := useFakeClock(f)
	require.Empty(t, f.waker.herdrPanes())

	f.waker.SetClientPresence("a", topSession, Presence{Open: true, HerdrPane: "pane-a"})
	clock.advance(time.Second)
	f.waker.SetClientPresence("b", siblingSession, Presence{Open: true, HerdrPane: "pane-b"})
	f.waker.SetClientPresence("b", topSession, Presence{Open: true, HerdrPane: "pane-b"})
	f.waker.SetClientPresence(LocalClientID, topSession, Presence{Open: true})
	f.waker.SetClientPresence("c", topSession, Presence{HerdrPane: "pane-c"})
	require.Equal(t, []string{"pane-b", "pane-a"}, f.waker.herdrPanes())

	f.waker.ForgetClient("b")
	require.Equal(t, []string{"pane-a"}, f.waker.herdrPanes())
}
