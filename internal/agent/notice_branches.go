package agent

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
)

// noticeRouter decides which branch a background notice belongs to, and
// stores notices. A notice belongs to the branches whose path holds its
// start: the tool result of the call that started its job.
type noticeRouter struct {
	sessions  session.Service
	messages  message.Service
	jobEvents *jobevents.Store
}

func (a *sessionAgent) noticeRouter() noticeRouter {
	return noticeRouter{sessions: a.sessions, messages: a.messages, jobEvents: a.jobEvents}
}

func (c *coordinator) noticeRouter() noticeRouter {
	return noticeRouter{sessions: c.sessions, messages: c.messages, jobEvents: c.jobEvents}
}

// branchStarts says where the session's pending notices started, relative
// to one branch.
type branchStarts struct {
	// starts maps each pending source with a recorded start to it.
	starts map[string]string
	onPath map[string]bool
}

// deliverable allows a source whose job started on the path, or whose
// start wasn't recorded.
func (b branchStarts) deliverable(sourceID string) bool {
	start, ok := b.starts[sourceID]
	return !ok || b.onPath[start]
}

// startedHere allows only a source whose job started on the path.
func (b branchStarts) startedHere(sourceID string) bool {
	start, ok := b.starts[sourceID]
	return ok && b.onPath[start]
}

// start returns the source's recorded start, or "".
func (b branchStarts) start(sourceID string) string {
	return b.starts[sourceID]
}

// branchStarts reads where the session's pending notices started and,
// when any start is recorded, the path ending at leaf.
func (n noticeRouter) branchStarts(ctx context.Context, sessionID, leaf string) (branchStarts, error) {
	starts, err := n.sessions.PendingStarts(ctx, sessionID)
	if err != nil {
		return branchStarts{}, err
	}
	b := branchStarts{starts: starts, onPath: make(map[string]bool)}
	if len(starts) == 0 || leaf == "" {
		return b, nil
	}
	ids, err := n.messages.GetBranchPathIDs(ctx, leaf)
	if err != nil {
		return branchStarts{}, err
	}
	for _, id := range ids {
		b.onPath[id] = true
	}
	return b, nil
}

// deliverableAt returns which of the session's pending notices may be
// delivered at its stored leaf.
func (n noticeRouter) deliverableAt(ctx context.Context, sessionID string) (jobevents.Deliverable, error) {
	sess, err := n.sessions.Get(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("get session %s: %w", sessionID, err)
	}
	b, err := n.branchStarts(ctx, sessionID, sess.LeafMessageID)
	if err != nil {
		return nil, err
	}
	return b.deliverable, nil
}

// storedNotice is what noticeRouter.store stored: the message, the child
// results whose claim won, and the lead questions among them.
type storedNotice struct {
	msg       *message.Message
	delivered []jobevents.ChildResult
	questions []int64
}

// store saves results and events, claimed from the job event store, as
// one job_event message under parent; with atLeaf, only while the
// session's leaf is still parent. A child result or question is stored
// only if its row (subagent_calls or lead_questions) wins the claim in the
// same transaction, so no two processes, and no restart, deliver it twice.
// render gets the results that won and returns the message's parts, or
// none to store nothing. On failure everything claimed is released for
// later. Its msg is nil when nothing was stored.
func (n noticeRouter) store(ctx context.Context, sessionID, parent string, atLeaf bool, results []jobevents.ChildResult, events []jobevents.Event, render func(delivered []jobevents.ChildResult) []message.ContentPart) (storedNotice, error) {
	eventIDs := make([]string, 0, len(events))
	for _, e := range events {
		eventIDs = append(eventIDs, e.ID)
	}
	var noticeIDs, callIDs []string
	var questionIDs []int64
	for _, r := range results {
		noticeIDs = append(noticeIDs, r.CallID)
		switch r.Kind {
		case jobevents.ResultChild:
			callIDs = append(callIDs, r.CallID)
		case jobevents.ResultQuestion:
			questionIDs = append(questionIDs, r.QuestionID)
		}
	}
	var stored storedNotice
	params := message.CreateMessageParams{Role: message.User, MessageType: message.MessageTypeJobEvent, ParentMessageID: parent}
	claim := func(ctx context.Context, tx *sql.Tx) ([]message.ContentPart, error) {
		wonCalls, err := n.sessions.ClaimSubagentNotices(ctx, tx, callIDs, time.Now())
		if err != nil {
			return nil, err
		}
		stored.questions, err = n.sessions.ClaimQuestionNotices(ctx, tx, questionIDs, time.Now())
		if err != nil {
			return nil, err
		}
		stored.delivered = slices.DeleteFunc(slices.Clone(results), func(r jobevents.ChildResult) bool {
			switch r.Kind {
			case jobevents.ResultChild:
				return !slices.Contains(wonCalls, r.CallID)
			case jobevents.ResultQuestion:
				return !slices.Contains(stored.questions, r.QuestionID)
			}
			return false
		})
		return render(stored.delivered), nil
	}
	var msg message.Message
	var err error
	if atLeaf {
		msg, err = n.messages.CreateClaimedAtLeaf(ctx, sessionID, parent, params, claim)
	} else {
		msg, err = n.messages.CreateClaimed(ctx, sessionID, params, claim)
	}
	if errors.Is(err, message.ErrNothingClaimed) {
		// Another process delivered everything claimed.
		n.jobEvents.SettleChildResults(noticeIDs)
		return storedNotice{}, nil
	}
	if err != nil {
		n.jobEvents.ReleaseChildResults(noticeIDs)
		n.jobEvents.Release(eventIDs)
		return storedNotice{}, fmt.Errorf("create job event message: %w", err)
	}
	n.jobEvents.SettleChildResults(noticeIDs)
	n.jobEvents.MarkDelivered(eventIDs)
	stored.msg = &msg
	return stored, nil
}

// noticeParts renders copied entries, then child results and events, as a
// notice's parts: the text the model sees, then the sources it reports. A
// watch match isn't a source: it's live progress for the branch it reached,
// never copied to another, and a source is keyed by job, so it would hide
// the job's completion.
func noticeParts(n jobevents.Notice, carried bool, copied []message.NoticeSource, results []jobevents.ChildResult, events []jobevents.Event, start func(string) string, now time.Time) []message.ContentPart {
	sources := message.NoticeSourcesContent{Carried: carried}
	for _, src := range copied {
		if src.Kind == message.NoticeSourceResult {
			n.Results = append(n.Results, jobevents.ChildResult{CallID: src.ID, Text: src.Text})
		} else {
			n.Jobs = append(n.Jobs, src.Text)
		}
		sources.Sources = append(sources.Sources, src)
	}
	for _, r := range results {
		n.Results = append(n.Results, r)
		if r.Kind != jobevents.ResultChild {
			// Questions and updates belong to the chief, not to a branch.
			continue
		}
		sources.Sources = append(sources.Sources, message.NoticeSource{ID: r.CallID, Start: start(r.CallID), Kind: message.NoticeSourceResult, Text: r.Text})
	}
	for _, e := range events {
		entry := jobevents.EventEntry(e, now)
		n.Jobs = append(n.Jobs, entry)
		if e.Kind == jobevents.KindMatched {
			continue
		}
		sources.Sources = append(sources.Sources, message.NoticeSource{ID: e.JobID, Start: start(e.JobID), Kind: message.NoticeSourceJob, Text: entry})
	}
	return []message.ContentPart{message.TextContent{Text: n.Format()}, sources}
}

// carry writes, as one carried notice under leaf, every finished
// background result whose job started on path but that path doesn't hold:
// a copy of each one a notice on another branch delivered and, at
// navigation, each one held until now. path is the full path ending at
// leaf. At navigation, a notice under leaf that already lists them all
// becomes the leaf instead. It returns the new leaf, which is leaf
// when nothing was missing, and the notice it wrote, if any. Outside
// navigation, held results are left to deliverNotices, since one that
// arrived while the user stayed on the branch wasn't carried from
// anywhere.
func (n noticeRouter) carry(ctx context.Context, sessionID, leaf string, path []message.Message, navigation bool) (string, *message.Message, error) {
	if leaf == "" || n.jobEvents == nil {
		return leaf, nil, nil
	}
	held := branchStarts{onPath: make(map[string]bool, len(path))}
	listed := make(map[string]bool)
	for _, m := range path {
		held.onPath[m.ID] = true
		sources, _ := m.NoticeSources()
		for _, src := range sources.Sources {
			listed[src.ID] = true
		}
	}
	copies, err := n.deliveredElsewhere(ctx, sessionID, held.onPath, listed)
	if err != nil {
		return leaf, nil, err
	}
	var results []jobevents.ChildResult
	var events []jobevents.Event
	if navigation {
		held.starts, err = n.sessions.PendingStarts(ctx, sessionID)
		if err != nil {
			return leaf, nil, err
		}
		results, events = n.jobEvents.ClaimCarried(sessionID, held.startedHere)
	}
	if len(results) == 0 && len(events) == 0 {
		if len(copies) == 0 {
			return leaf, nil, nil
		}
		if navigation {
			if existing, err := n.noticeChildListing(ctx, leaf, copies); err != nil || existing != "" {
				leaf, err := n.moveOnto(ctx, sessionID, leaf, existing, err)
				return leaf, nil, err
			}
		}
	}
	stored, err := n.store(ctx, sessionID, leaf, true, results, events, func(delivered []jobevents.ChildResult) []message.ContentPart {
		if len(copies) == 0 && len(delivered) == 0 && len(events) == 0 {
			return nil
		}
		return noticeParts(jobevents.Notice{Preamble: jobevents.CarriedPreamble}, true, copies, delivered, events, held.start, time.Now())
	})
	if err != nil || stored.msg == nil {
		return leaf, nil, err
	}
	return stored.msg.ID, stored.msg, nil
}

// moveOnto moves the session's leaf from leaf onto existing, unless
// finding it failed with err.
func (n noticeRouter) moveOnto(ctx context.Context, sessionID, leaf, existing string, err error) (string, error) {
	if err == nil {
		err = n.sessions.MoveLeaf(ctx, sessionID, existing)
	}
	if err != nil {
		return leaf, err
	}
	return existing, nil
}

// deliveredElsewhere returns the sources of the session's notices off the
// path whose start is on it and that the path doesn't list, each once,
// oldest first.
func (n noticeRouter) deliveredElsewhere(ctx context.Context, sessionID string, onPath, listed map[string]bool) ([]message.NoticeSource, error) {
	msgs, err := n.messages.ListByType(ctx, sessionID, message.MessageTypeJobEvent)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	var copies []message.NoticeSource
	for _, m := range msgs {
		if onPath[m.ID] {
			continue
		}
		sources, _ := m.NoticeSources()
		for _, src := range sources.Sources {
			if src.Start == "" || !onPath[src.Start] || listed[src.ID] || seen[src.ID] {
				continue
			}
			seen[src.ID] = true
			copies = append(copies, src)
		}
	}
	return copies, nil
}

// noticeChildListing returns a notice under leaf that lists every source
// in want, or "". Each was deliverable on the path through it, carried or
// not.
func (n noticeRouter) noticeChildListing(ctx context.Context, leaf string, want []message.NoticeSource) (string, error) {
	children, err := n.messages.GetChildren(ctx, leaf)
	if err != nil {
		return "", err
	}
	for _, child := range children {
		sources, ok := child.NoticeSources()
		if ok && listsAll(sources, want) {
			return child.ID, nil
		}
	}
	return "", nil
}

func listsAll(sources message.NoticeSourcesContent, want []message.NoticeSource) bool {
	for _, w := range want {
		if !slices.ContainsFunc(sources.Sources, func(src message.NoticeSource) bool { return src.ID == w.ID }) {
			return false
		}
	}
	return true
}
