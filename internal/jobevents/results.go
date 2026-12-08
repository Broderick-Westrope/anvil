package jobevents

import "slices"

// Wake says whether a child result wakes its idle parent. The values are
// ordered from least to most freely waking, which the store's checks rely
// on.
type Wake int

const (
	// WakeNever waits for the parent's next turn: a call a human cancelled
	// or Anvil interrupted.
	WakeNever Wake = iota
	// WakeCapped wakes the parent a limited number of times, even past the
	// shell wake cap and a cancel: a failed call, which a parent could keep
	// restarting.
	WakeCapped
	// WakeFree wakes the parent without using up a wake until a cancel: a
	// completed call.
	WakeFree
)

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

// CompleteChildResult fills in a reserved result from the child session
// source and makes it pending.
func (s *Store) CompleteChildResult(callID, source, text string, wake Wake) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.findResultLocked(callID)
	if r == nil {
		return
	}
	r.Source, r.Text, r.Wake, r.ready = source, text, wake, true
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

// HasWakingResult reports whether the session has a pending result that
// wakes it, and nothing holding its notices back, so a wake would deliver
// it.
func (s *Store) HasWakingResult(sessionID string) bool {
	return s.hasPendingResult(sessionID, WakeCapped)
}

// HasFreeWakingResult reports whether a wake would deliver a pending
// result that wakes the session without using up a wake.
func (s *Store) HasFreeWakingResult(sessionID string) bool {
	return s.hasPendingResult(sessionID, WakeFree)
}

// hasPendingResult reports whether the session has a pending result that
// wakes at least as freely as least, and nothing holding its notices back.
func (s *Store) hasPendingResult(sessionID string, least Wake) bool {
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
		found = found || (!r.claimed && r.Wake >= least)
	}
	return found
}

// WakingResults returns the session's pending results that wake it, oldest
// first, or none while something holds its notices back.
func (s *Store) WakingResults(sessionID string) []ChildResult {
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
		if !r.claimed && r.Wake >= WakeCapped {
			waking = append(waking, *r)
		}
	}
	return waking
}

// ClaimNotices takes up to limit of the session's pending notices for one
// delivery: child results first, oldest first, then job events as Claim
// takes them. While any of the session's results is reserved, it takes
// nothing. remaining counts what it left pending.
func (s *Store) ClaimNotices(sessionID string, limit int) (results []ChildResult, events []Event, remaining int) {
	s.mu.Lock()
	for _, r := range s.results {
		if r.SessionID == sessionID && !r.ready {
			s.mu.Unlock()
			return nil, nil, 0
		}
	}
	for _, r := range s.results {
		if r.SessionID != sessionID || r.claimed {
			continue
		}
		if len(results) >= limit {
			remaining++
			continue
		}
		r.claimed = true
		results = append(results, *r)
	}
	s.mu.Unlock()

	events, more := s.Claim(sessionID, limit-len(results))
	return results, events, remaining + more
}

func (s *Store) findResultLocked(callID string) *ChildResult {
	for _, r := range s.results {
		if r.CallID == callID {
			return r
		}
	}
	return nil
}
