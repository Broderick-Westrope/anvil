package jobevents

import (
	"math"
	"slices"
)

// Wake says whether a child result wakes its idle parent. The values are
// ordered from least to most freely waking, which the store's checks rely
// on.
type Wake int

const (
	// WakeNever waits for the parent's next turn: a call a human cancelled
	// or Anvil interrupted, or a lead's that waits on its own jobs.
	WakeNever Wake = iota
	// WakeCapped wakes the parent a limited number of times, even past the
	// shell wake cap and a cancel: a failed call, which a parent could keep
	// restarting.
	WakeCapped
	// WakeFree wakes the parent without using up a wake until a cancel: a
	// completed call.
	WakeFree
)

// Deliverable reports whether the notice of a source, a child result's
// call ID or a job ID, may be delivered where it's asked. The store calls
// it with its lock held, so it must not call back into the store. Nil
// allows every source.
type Deliverable func(sourceID string) bool

func (d Deliverable) allows(sourceID string) bool {
	return d == nil || d(sourceID)
}

// ResultKind is what a ChildResult reports, which also decides what
// claims it for delivery.
type ResultKind string

const (
	// ResultChild is a background subagent call that ended, claimed by its
	// subagent_calls row.
	ResultChild ResultKind = ""
	// ResultQuestion is a lead's question to the chief, claimed by its
	// lead_questions row.
	ResultQuestion ResultKind = "question"
	// ResultUpdate is an update for this process's session alone, with no
	// row to claim.
	ResultUpdate ResultKind = "update"
)

// ChildResult is the notice of a background subagent call that ended, or
// of another kind of child notice, waiting to reach its parent. The row
// behind it decides which process delivers it; the store only queues it.
type ChildResult struct {
	// CallID identifies the notice: for a call, the task call's ID, which
	// is also its row's ID.
	CallID string
	Kind   ResultKind
	// QuestionID is a ResultQuestion's lead_questions row.
	QuestionID int64
	// Source is the child session the notice comes from, which wake
	// budgets count per.
	Source string
	// SessionID is the parent session the notice is for.
	SessionID string
	// Text is the rendered notice.
	Text string
	// Wake says whether the result wakes an idle parent.
	Wake Wake
	// Aside marks a call's result the parent won't act on: a closed
	// lead's, whose work is finished. A waiting lead's, or a cancelled or
	// interrupted call's, isn't: the parent may act on it or redo its work.
	Aside bool
	// Unsteered marks a call's result whose call took nothing from the
	// user: no message he sent it and no answer of his to its question.
	// False when that isn't known, as for a call continued after a
	// restart.
	Unsteered bool

	// ready is false while the result is reserved but not yet rendered.
	ready   bool
	claimed bool
}

// ReserveChildResult holds the session's notices until the call's result
// is completed or dropped, so a job the call hands to the parent can't be
// announced before the result that introduces it.
func (s *Store) ReserveChildResult(callID, sessionID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.findResultLocked(callID) != nil {
		return
	}
	s.results = append(s.results, &ChildResult{CallID: callID, SessionID: sessionID})
}

// CompleteChildResult fills in the result reserved for done.CallID with
// done's source, text, wake, aside and unsteered, and makes it pending.
func (s *Store) CompleteChildResult(done ChildResult) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.findResultLocked(done.CallID)
	if r == nil {
		return
	}
	r.Source = done.Source
	r.Text = done.Text
	r.Wake = done.Wake
	r.Aside = done.Aside
	r.Unsteered = done.Unsteered
	r.ready = true
	s.signalLocked()
}

// AddChildResult queues a ready result. It reports false, adding nothing,
// when the call already has one queued.
func (s *Store) AddChildResult(r ChildResult) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.findResultLocked(r.CallID) != nil {
		return false
	}
	r.ready, r.claimed = true, false
	s.results = append(s.results, &r)
	s.signalLocked()
	return true
}

// HasChildResult reports whether the call has a result queued.
func (s *Store) HasChildResult(callID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.findResultLocked(callID) != nil
}

// DropChildResult forgets the call's result, reserved or not.
func (s *Store) DropChildResult(callID string) {
	s.SettleChildResults([]string{callID})
}

// SettleChildResults forgets results that were delivered, or that
// another process delivered.
func (s *Store) SettleChildResults(callIDs []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.results = slices.DeleteFunc(s.results, func(r *ChildResult) bool { return slices.Contains(callIDs, r.CallID) })
}

// ReleaseChildResults returns claimed results to pending after a failed
// delivery. Like Release, it does not signal.
func (s *Store) ReleaseChildResults(callIDs []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.results {
		if slices.Contains(callIDs, r.CallID) {
			r.claimed = false
		}
	}
}

// Holding reports whether one of the session's results is reserved, which
// holds back all its notices.
func (s *Store) Holding(sessionID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.results {
		if r.SessionID == sessionID && !r.ready {
			return true
		}
	}
	return false
}

// HasNotices reports whether the session has a ready result or a pending
// event, deliverable or not.
func (s *Store) HasNotices(sessionID string) bool {
	s.mu.Lock()
	for _, r := range s.results {
		if r.SessionID == sessionID && r.ready && !r.claimed {
			s.mu.Unlock()
			return true
		}
	}
	s.mu.Unlock()
	return s.HasPending(sessionID, nil)
}

// HasWakingResult reports whether the session has a pending result that
// wakes it and is deliverable, and nothing holding its notices back, so a
// wake would deliver it.
func (s *Store) HasWakingResult(sessionID string, deliverable Deliverable) bool {
	return s.hasPendingResult(sessionID, WakeCapped, deliverable)
}

// HasFreeWakingResult reports whether a wake would deliver a pending
// result that wakes the session without using up a wake.
func (s *Store) HasFreeWakingResult(sessionID string, deliverable Deliverable) bool {
	return s.hasPendingResult(sessionID, WakeFree, deliverable)
}

// hasPendingResult reports whether the session has a deliverable pending
// result that wakes at least as freely as least, and nothing holding its
// notices back.
func (s *Store) hasPendingResult(sessionID string, least Wake, deliverable Deliverable) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	found := false
	for _, r := range s.results {
		if r.SessionID != sessionID {
			continue
		}
		if !r.ready {
			return false
		}
		found = found || (!r.claimed && r.Wake >= least && deliverable.allows(r.CallID))
	}
	return found
}

// WakingResults returns the session's deliverable pending results that
// wake it, oldest first, or none while something holds its notices back.
func (s *Store) WakingResults(sessionID string, deliverable Deliverable) []ChildResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	var waking []ChildResult
	for _, r := range s.results {
		if r.SessionID != sessionID {
			continue
		}
		if !r.ready {
			return nil
		}
		if !r.claimed && r.Wake >= WakeCapped && deliverable.allows(r.CallID) {
			waking = append(waking, *r)
		}
	}
	return waking
}

// ClaimNotices takes up to limit of the session's deliverable pending
// notices for one delivery: child results first, oldest first, then job
// events as Claim takes them. While any of the session's results is
// reserved, it takes nothing. remaining counts the deliverable notices it
// left pending.
func (s *Store) ClaimNotices(sessionID string, limit int, deliverable Deliverable) (results []ChildResult, events []Event, remaining int) {
	s.mu.Lock()
	for _, r := range s.results {
		if r.SessionID == sessionID && !r.ready {
			s.mu.Unlock()
			return nil, nil, 0
		}
	}
	results, remaining = s.claimResultsLocked(sessionID, limit, deliverable)
	s.mu.Unlock()

	events, more := s.Claim(sessionID, limit-len(results), deliverable)
	return results, events, remaining + more
}

// ClaimCarried takes every ready, pending notice of the session that
// carried allows, whatever is reserved: a reservation only orders a
// child's result before the jobs it hands over, and carried never allows
// those.
func (s *Store) ClaimCarried(sessionID string, carried Deliverable) (results []ChildResult, events []Event) {
	s.mu.Lock()
	results, _ = s.claimResultsLocked(sessionID, math.MaxInt, carried)
	s.mu.Unlock()

	// Only completions carried allows; the rest, matches included, stay
	// for ordinary delivery.
	events, _ = s.claim(sessionID, math.MaxInt, carried, true)
	return results, events
}

// claimResultsLocked claims up to limit of the session's ready, pending,
// deliverable results, and counts the ones past the limit.
func (s *Store) claimResultsLocked(sessionID string, limit int, deliverable Deliverable) (results []ChildResult, remaining int) {
	for _, r := range s.results {
		if r.SessionID != sessionID || r.claimed || !r.ready || !deliverable.allows(r.CallID) {
			continue
		}
		if len(results) >= limit {
			remaining++
			continue
		}
		r.claimed = true
		results = append(results, *r)
	}
	return results, remaining
}

func (s *Store) findResultLocked(callID string) *ChildResult {
	for _, r := range s.results {
		if r.CallID == callID {
			return r
		}
	}
	return nil
}
