package app

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"
)

// LocalClientID is the client ID the in-process TUI reports presence as.
const LocalClientID = "local"

// focusWindow is how long after a client was last focused its draft or
// branch navigation still holds back wakes.
const focusWindow = 10 * time.Minute

// Presence is what one client reports about one session.
type Presence struct {
	Open, HasDraft, Navigating bool
	// Focused is nil when the client can't tell, which counts as focused.
	Focused *bool
	// HerdrTab and HerdrPane are the client's Herdr tab and pane, "" when
	// it doesn't run in Herdr.
	HerdrTab, HerdrPane string
}

func (p Presence) composing() bool {
	return p.HasDraft || p.Navigating
}

type clientFocus struct {
	known, focused bool
	// last is when the client was last known to be focused.
	last time.Time
	// active is when the client last reported itself focused or couldn't
	// tell.
	active time.Time
}

func (f clientFocus) update(focused *bool, now time.Time) clientFocus {
	if focused == nil {
		return clientFocus{last: f.last, active: now}
	}
	if *focused {
		f.active = now
	}
	if *focused || (f.known && f.focused) {
		// A client unfocusing was focused until now.
		f.last = now
	}
	f.known, f.focused = true, *focused
	return f
}

// lapse reports when the client's focus window ends, if it is unfocused
// and still within it.
func (f clientFocus) lapse(now time.Time) (time.Time, bool) {
	if !f.known || f.focused || f.last.IsZero() {
		return time.Time{}, false
	}
	end := f.last.Add(focusWindow)
	return end, now.Before(end)
}

func (f clientFocus) attentive(now time.Time) bool {
	if !f.known || f.focused {
		return true
	}
	_, within := f.lapse(now)
	return within
}

// presenceSet aggregates what every client reports about each session.
type presenceSet struct {
	views map[string]map[string]Presence // Session ID, then client ID; only open entries.
	focus map[string]clientFocus         // By client ID.
	// left holds, by client ID, the sessions the client navigated away
	// from; it only counts while the session is unviewed.
	left map[string]map[string]bool
}

func newPresenceSet() presenceSet {
	return presenceSet{
		views: make(map[string]map[string]Presence),
		focus: make(map[string]clientFocus),
		left:  make(map[string]map[string]bool),
	}
}

type sessionPresence struct {
	open, blocked bool
	// left is set when a connected client navigated away from the session.
	left bool
	// lapse is when the earliest unfocused blocking client stops
	// blocking; zero when none will.
	lapse time.Time
}

func (s sessionPresence) becameIdle(before sessionPresence) bool {
	return s.open && !s.blocked && (!before.open || before.blocked)
}

func (ps presenceSet) state(sessionID string, now time.Time) sessionPresence {
	clients := ps.views[sessionID]
	st := sessionPresence{open: len(clients) > 0}
	for _, sessions := range ps.left {
		st.left = st.left || sessions[sessionID]
	}
	for clientID, p := range clients {
		focus := ps.focus[clientID]
		if !p.composing() || !focus.attentive(now) {
			continue
		}
		st.blocked = true
		if end, ok := focus.lapse(now); ok && (st.lapse.IsZero() || end.Before(st.lapse)) {
			st.lapse = end
		}
	}
	return st
}

// sessionsOf lists the sessions clientID has open or left.
func (ps presenceSet) sessionsOf(clientID string) []string {
	var ids []string
	for sessionID, clients := range ps.views {
		if _, ok := clients[clientID]; ok {
			ids = append(ids, sessionID)
		}
	}
	for sessionID := range ps.left[clientID] {
		ids = append(ids, sessionID)
	}
	return ids
}

func (ps presenceSet) set(clientID, sessionID string, p Presence, now time.Time) {
	ps.focus[clientID] = ps.focus[clientID].update(p.Focused, now)
	if p.Open {
		if ps.views[sessionID] == nil {
			ps.views[sessionID] = make(map[string]Presence)
		}
		ps.views[sessionID][clientID] = p
		return
	}
	ps.drop(clientID, sessionID)
	if ps.left[clientID] == nil {
		ps.left[clientID] = make(map[string]bool)
	}
	ps.left[clientID][sessionID] = true
}

func (ps presenceSet) drop(clientID, sessionID string) {
	delete(ps.views[sessionID], clientID)
	if len(ps.views[sessionID]) == 0 {
		delete(ps.views, sessionID)
	}
}

func (ps presenceSet) forget(clientID string) {
	for _, sessionID := range ps.sessionsOf(clientID) {
		ps.drop(clientID, sessionID)
	}
	delete(ps.focus, clientID)
	delete(ps.left, clientID)
}

// timerStopper is the part of *time.Timer the waker uses.
type timerStopper interface {
	Stop() bool
}

type lapseTimer struct {
	timer timerStopper
}

// SetClientPresence records what clientID reports about sessionID. A
// report with Open false removes the client's entry for the session and
// records that the client left it.
func (w *jobWaker) SetClientPresence(clientID, sessionID string, p Presence) {
	if sessionID == "" {
		return
	}
	w.changePresence(clientID, sessionID, func(now time.Time) {
		w.presence.set(clientID, sessionID, p, now)
	})
}

// HerdrTab returns the Herdr tab of the most recently focused client
// viewing sessionID, or "" when no client with a tab views it.
func (w *jobWaker) HerdrTab(sessionID string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var tab string
	var at time.Time
	for _, clientID := range slices.Sorted(maps.Keys(w.presence.views[sessionID])) {
		p := w.presence.views[sessionID][clientID]
		active := w.presence.focus[clientID].active
		if p.HerdrTab == "" || (tab != "" && !active.After(at)) {
			continue
		}
		tab = p.HerdrTab
		at = active
	}
	return tab
}

// herdrPanes returns the Herdr panes of the clients viewing a session,
// most recently focused first.
func (w *jobWaker) herdrPanes() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	pane := make(map[string]string)
	for _, clients := range w.presence.views {
		for clientID, p := range clients {
			if p.HerdrPane != "" {
				pane[clientID] = p.HerdrPane
			}
		}
	}
	clientIDs := slices.SortedFunc(maps.Keys(pane), func(a, b string) int {
		return cmp.Or(w.presence.focus[b].active.Compare(w.presence.focus[a].active), strings.Compare(a, b))
	})
	var panes []string
	for _, clientID := range clientIDs {
		if !slices.Contains(panes, pane[clientID]) {
			panes = append(panes, pane[clientID])
		}
	}
	return panes
}

// viewedSessions returns, sorted, the sessions some client has open.
func (w *jobWaker) viewedSessions() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Sorted(maps.Keys(w.presence.views))
}

// sessionViewers returns the clients viewing each viewed session, sorted.
func (w *jobWaker) sessionViewers() map[string][]string {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make(map[string][]string, len(w.presence.views))
	for sessionID, clients := range w.presence.views {
		out[sessionID] = slices.Sorted(maps.Keys(clients))
	}
	return out
}

// ForgetClient removes everything clientID reported.
func (w *jobWaker) ForgetClient(clientID string) {
	w.changePresence(clientID, "", func(time.Time) {
		w.presence.forget(clientID)
	})
}

// changePresence applies change and triggers the sessions it made
// wakeable. A client's focus spans its sessions, so every session it has
// open or left is affected, plus sessionID.
func (w *jobWaker) changePresence(clientID, sessionID string, change func(now time.Time)) {
	w.mu.Lock()
	now := w.now()
	affected := w.presence.sessionsOf(clientID)
	if sessionID != "" {
		affected = append(affected, sessionID)
	}
	before := make(map[string]sessionPresence, len(affected))
	for _, id := range affected {
		before[id] = w.presence.state(id, now)
	}
	change(now)
	var idle []string
	for _, id := range affected {
		after := w.presence.state(id, now)
		w.scheduleLapse(id, after, now)
		if after.becameIdle(before[id]) || (!w.wakeableLocked(before[id]) && w.wakeableLocked(after)) {
			idle = append(idle, id)
		}
	}
	w.mu.Unlock()

	for _, id := range idle {
		w.trigger(id)
	}
}

// scheduleLapse arranges a re-check of sessionID when its earliest
// unfocused blocking client stops blocking. w.mu must be held.
func (w *jobWaker) scheduleLapse(sessionID string, st sessionPresence, now time.Time) {
	if prev, ok := w.lapses[sessionID]; ok {
		prev.timer.Stop()
		delete(w.lapses, sessionID)
	}
	if st.lapse.IsZero() || w.closed.Load() {
		return
	}
	lt := &lapseTimer{}
	lt.timer = w.afterFunc(st.lapse.Sub(now), func() { w.lapsed(sessionID, lt) })
	w.lapses[sessionID] = lt
}

func (w *jobWaker) lapsed(sessionID string, lt *lapseTimer) {
	w.mu.Lock()
	if w.lapses[sessionID] != lt {
		w.mu.Unlock()
		return
	}
	delete(w.lapses, sessionID)
	now := w.now()
	w.scheduleLapse(sessionID, w.presence.state(sessionID, now), now)
	w.mu.Unlock()
	w.trigger(sessionID)
}

func (w *jobWaker) stopLapses() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for id, lt := range w.lapses {
		lt.timer.Stop()
		delete(w.lapses, id)
	}
}
