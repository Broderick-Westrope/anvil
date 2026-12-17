package apiserver

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

const (
	// derivedSweep is how often derived state is re-read even when nothing
	// changed here, so a lead whose host process died shows interrupted.
	derivedSweep = 30 * time.Second
	// derivedSettle gathers a burst of changes into one re-read, and
	// derivedMinInterval spaces re-reads while changes keep coming.
	derivedSettle      = 20 * time.Millisecond
	derivedMinInterval = 250 * time.Millisecond
	// derivedActive is how often derived state is re-read while
	// subagents or jobs run.
	derivedActive = time.Second
)

// derived publishes state that has no event of its own and is read from
// the coordinator or the database: the instance, the chief's leads and
// their questions. Sources only poke it; it reads on its own goroutine,
// never on a publisher's, which may hold the locks those reads take.
type derived struct {
	s    *Server
	wake chan struct{}

	mu        sync.Mutex
	questions map[int64]struct{}

	// last is the encoding last published for each key, and leads the
	// unclosed leads published; only run's goroutine touches them.
	last  map[string][]byte
	leads map[string]bool
}

func newDerived(s *Server) *derived {
	return &derived{
		s: s, wake: make(chan struct{}, 1), questions: map[int64]struct{}{},
		last: map[string][]byte{}, leads: map[string]bool{},
	}
}

// poke asks for derived state to be read again, and question questionID
// too when it isn't 0.
func (d *derived) poke(questionID int64) {
	if questionID != 0 {
		d.mu.Lock()
		d.questions[questionID] = struct{}{}
		d.mu.Unlock()
	}
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// run publishes on each poke, and otherwise every sweep, or every
// derivedActive while subagents or jobs run, whose queued steers and
// output times change with no event.
func (d *derived) run(sweep time.Duration) {
	timer := time.NewTimer(sweep)
	defer timer.Stop()
	var last time.Time
	for {
		select {
		case <-d.s.ctx.Done():
			return
		case <-d.wake:
			time.Sleep(max(derivedSettle, derivedMinInterval-time.Since(last)))
		case <-timer.C:
		}
		last = time.Now()
		active := d.publish(d.s.ctx)
		next := sweep
		if active {
			next = min(sweep, derivedActive)
		}
		timer.Reset(next)
	}
}

// publish publishes what changed, and reports whether subagents or jobs
// are running.
func (d *derived) publish(ctx context.Context) bool {
	d.publishQuestions(ctx)
	d.emit(api.EventInstanceChanged, api.ScopeGlobal, "instance", d.s.instance())
	d.publishLeads(ctx)
	subagents := d.s.subagents()
	d.emit(api.EventSubagentsChanged, api.ScopeGlobal, "subagents", subagents)
	d.emit(api.EventBackgroundTasksChanged, api.ScopeGlobal, "background_tasks", d.s.backgroundTasks())
	d.s.releaseOrphanedSteers()
	d.emit(api.EventReturnedSteersChanged, api.ScopeGlobal, "returned_steers", d.s.returnedSteers())
	jobs := d.s.jobs()
	d.emit(api.EventJobsChanged, api.ScopeProject, "jobs", jobs)
	for _, l := range lspStates() {
		d.emit(api.EventLSPChanged, api.ScopeProject, "lsp:"+l.Name, l)
	}
	running := len(subagents.Running) > 0
	for _, j := range jobs.Jobs {
		running = running || !j.Done
	}
	return running
}

// emit records v under key unless it encodes as what was last published.
func (d *derived) emit(typ, scope, key string, v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		slog.Error("Failed to encode derived state for the api journal", "key", key, "error", err)
		return
	}
	if bytes.Equal(d.last[key], raw) {
		return
	}
	d.last[key] = raw
	d.s.rec.record(typ, api.ClassState, scope, key, v)
}

func (d *derived) publishQuestions(ctx context.Context) {
	d.mu.Lock()
	ids := make([]int64, 0, len(d.questions))
	for id := range d.questions {
		ids = append(ids, id)
	}
	clear(d.questions)
	d.mu.Unlock()
	slices.Sort(ids)
	for _, id := range ids {
		q, err := d.s.app.Sessions.GetQuestion(ctx, id)
		if err != nil {
			slog.Warn("Failed to read a lead question for the api journal", "question", id, "error", err)
			continue
		}
		d.s.rec.record(api.EventLeadQuestionChanged, api.ClassState, api.ScopeGlobal, "question:"+formatInt(id), apiconv.Question(q))
	}
}

// publishLeads publishes each unclosed lead that changed, and each lead it
// published that has since closed, once. It reads closed leads only when
// one went missing, so the cost doesn't grow with the chief's history.
func (d *derived) publishLeads(ctx context.Context) {
	chief := d.s.ws.ChiefSessionID()
	if chief == "" {
		return
	}
	leads, err := d.s.listLeads(ctx, chief, false)
	if err != nil {
		slog.Warn("Failed to read the chief's leads for the api journal", "error", err)
		return
	}
	open := map[string]bool{}
	for _, l := range leads {
		open[l.SessionID] = true
		d.leads[l.SessionID] = true
		d.emit(api.EventLeadChanged, api.ScopeGlobal, "lead:"+l.SessionID, l)
	}
	var gone []string
	for id := range d.leads {
		if !open[id] {
			gone = append(gone, id)
		}
	}
	if len(gone) == 0 {
		return
	}
	all, err := d.s.listLeads(ctx, chief, true)
	if err != nil {
		slog.Warn("Failed to read the chief's closed leads for the api journal", "error", err)
		return
	}
	for _, l := range all {
		if slices.Contains(gone, l.SessionID) {
			d.emit(api.EventLeadChanged, api.ScopeGlobal, "lead:"+l.SessionID, l)
		}
	}
	// A lead missing even from the closed ones was deleted with its
	// session; it was published, so it's published closed.
	for _, id := range gone {
		if !slices.ContainsFunc(all, func(l api.Lead) bool { return l.SessionID == id }) {
			d.emit(api.EventLeadChanged, api.ScopeGlobal, "lead:"+id, api.Lead{SessionID: id, ChiefSessionID: chief, DisplayState: "closed", ClosedAt: time.Now().UnixMilli()})
		}
		delete(d.leads, id)
		delete(d.last, "lead:"+id)
	}
}

// instance returns the serving process's own state.
func (s *Server) instance() api.InstanceState {
	inst := api.InstanceState{
		ChiefSessionIDs: s.chiefSessionIDs(),
		Ready:           s.ws.AgentIsReady(),
		Busy:            s.ws.AgentIsBusy(),
		ForegroundBusy:  s.ws.AgentIsForegroundBusy(),
		QueuedTotal:     s.ws.AgentQueuedPromptsTotal(),
		DiagramsEnabled: s.ws.DiagramsEnabled(),
		BuildID:         s.buildID,
	}
	if inst.Ready {
		if raw, err := json.Marshal(s.ws.AgentModel()); err == nil {
			inst.Model = raw
		}
	}
	return inst
}

// chiefSessionIDs lists the chief sessions this process holds.
func (s *Server) chiefSessionIDs() []string {
	if id := s.ws.ChiefSessionID(); id != "" {
		return []string{id}
	}
	return nil
}
