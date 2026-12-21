package apiserver

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

const (
	derivedSweep       = 30 * time.Second
	derivedSettle      = 20 * time.Millisecond
	derivedMinInterval = 250 * time.Millisecond
	derivedActive      = time.Second
	// derivedJobs is how often it's re-read while only jobs run.
	derivedJobs = 5 * time.Second
)

type derived struct {
	s    *Server
	wake chan struct{}
	// flushes asks for a publish now, closing the channel sent once it's
	// recorded.
	flushes chan chan struct{}

	mu        sync.Mutex
	questions map[int64]struct{}
	// configDue and commandsDue ask the next publish to re-read config,
	// or the commands a plugin reload may have changed.
	configDue, commandsDue bool
	// shown are keyed entities a snapshot handed out, which the next
	// publish must tombstone if they've gone, even if it never published
	// them itself.
	shown map[string]struct{}

	last  map[string][]byte
	leads map[string]bool

	// readCommands reads the commands a commands publish sends.
	readCommands func() ([]api.Command, error)
}

func newDerived(s *Server) *derived {
	return &derived{
		s: s, wake: make(chan struct{}, 1), flushes: make(chan chan struct{}), questions: map[int64]struct{}{}, shown: map[string]struct{}{},
		last: map[string][]byte{}, leads: map[string]bool{}, readCommands: s.commands,
	}
}

// noteShown records the keyed entities a snapshot carried.
func (d *derived) noteShown(scopes map[string]api.ScopeSnapshot) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, snap := range scopes {
		for _, t := range snap.BackgroundTasks {
			d.shown["bg:"+t.CallID] = struct{}{}
		}
		for _, j := range snap.Jobs {
			d.shown["job:"+j.ID] = struct{}{}
		}
		for _, r := range snap.ReturnedSteers {
			d.shown["returned:"+r.RootSessionID] = struct{}{}
		}
		for _, l := range snap.Leads {
			d.shown["lead:"+l.SessionID] = struct{}{}
		}
	}
}

// noteLead asks the next publish to republish the lead leadID even when
// it's closed, as if a snapshot had shown it.
func (d *derived) noteLead(leadID string) {
	d.mu.Lock()
	d.shown["lead:"+leadID] = struct{}{}
	d.mu.Unlock()
}

// pokeConfig asks for a publish that re-reads config.
func (d *derived) pokeConfig() {
	d.mu.Lock()
	d.configDue = true
	d.mu.Unlock()
	d.poke(0)
}

// pokeCommands asks for a publish that re-reads commands.
func (d *derived) pokeCommands() {
	d.mu.Lock()
	d.commandsDue = true
	d.mu.Unlock()
	d.poke(0)
}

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

func (d *derived) run(sweep time.Duration) {
	timer := time.NewTimer(sweep)
	defer timer.Stop()
	// One publish at start seeds what later ones compare against, so a
	// lead a client saw in a snapshot is published when it closes.
	last := time.Now()
	timer.Reset(d.publish(d.s.ctx).next(sweep))
	for {
		var done chan struct{}
		select {
		case <-d.s.ctx.Done():
			d.s.ws.Store().OnChange(nil)
			return
		case <-d.wake:
			time.Sleep(max(derivedSettle, derivedMinInterval-time.Since(last)))
		case done = <-d.flushes:
		case <-timer.C:
		}
		last = time.Now()
		timer.Reset(d.publish(d.s.ctx).next(sweep))
		if done != nil {
			close(done)
		}
	}
}

// flush publishes what changed before returning, so a call that made the
// change returns a cursor that covers it.
func (d *derived) flush(ctx context.Context) error {
	done := make(chan struct{})
	select {
	case d.flushes <- done:
	case <-ctx.Done():
		return ctx.Err()
	case <-d.s.ctx.Done():
		return d.s.ctx.Err()
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (d *derived) publish(ctx context.Context) activity {
	d.mu.Lock()
	configDue, commandsDue := d.configDue, d.commandsDue
	d.configDue, d.commandsDue = false, false
	readCommands := d.readCommands
	shown := d.shown
	d.shown = map[string]struct{}{}
	d.mu.Unlock()
	for key := range shown {
		if id, ok := strings.CutPrefix(key, "lead:"); ok {
			d.leads[id] = true
		} else if _, ok := d.last[key]; !ok {
			// A placeholder no entity encodes to, so the entity is
			// republished if it's still there and tombstoned if it's gone.
			d.last[key] = []byte{}
		}
	}
	if configDue {
		d.emit(api.EventConfigChanged, api.ScopeProject, "config", d.s.configProjection())
	}
	if commandsDue {
		if cmds, err := readCommands(); err != nil {
			slog.Warn("Failed to read commands for the api journal", "error", err)
			d.mu.Lock()
			d.commandsDue = true
			d.mu.Unlock()
		} else {
			d.emit(api.EventCommandsChanged, api.ScopeProject, "commands", cmds)
		}
	}
	d.publishQuestions(ctx)
	d.emit(api.EventInstanceChanged, api.ScopeGlobal, "instance", d.s.instance())
	d.publishLeads(ctx)
	calls := d.s.runningCalls()
	running := map[string]struct{}{}
	for _, c := range calls {
		running["call:"+c.CallID] = struct{}{}
		d.publishCall(c)
	}
	for key := range d.last {
		if _, ok := running[key]; strings.HasPrefix(key, "call:") && !ok {
			delete(d.last, key)
		}
	}
	d.s.releaseOrphanedSteers()
	d.publishKeyed("bg:", api.EventBackgroundTaskChanged, publishedSet(d.s.backgroundTasks(), func(t api.BackgroundTask) (string, string, any) {
		return t.CallID, api.ScopeGlobal, t
	}), func(id string) (string, any) { return api.ScopeGlobal, api.BackgroundTask{CallID: id, Removed: true} })
	d.publishKeyed("returned:", api.EventReturnedSteersChanged, publishedSet(d.s.returnedSteers(), func(r api.ReturnedSteers) (string, string, any) {
		return r.RootSessionID, api.SessionScope(r.RootSessionID), r
	}), func(root string) (string, any) {
		return api.SessionScope(root), api.ReturnedSteers{RootSessionID: root, Items: []api.SteersReturned{}}
	})
	jobs := d.s.jobs()
	d.publishKeyed("job:", api.EventJobChanged, publishedSet(jobs, func(j api.Job) (string, string, any) {
		return j.ID, api.ScopeProject, j
	}), func(id string) (string, any) { return api.ScopeProject, api.Job{ID: id, Removed: true} })
	for _, l := range lspStates() {
		d.emit(api.EventLSPChanged, api.ScopeProject, "lsp:"+l.Name, l)
	}
	return activity{calls: len(calls) > 0, jobs: slices.ContainsFunc(jobs, func(j api.Job) bool { return !j.Done })}
}

// activity is what runs that changes with no event: task calls (queued
// steers) and jobs (a short job's start and end).
type activity struct{ calls, jobs bool }

// next is how long to wait before the next re-read.
func (a activity) next(sweep time.Duration) time.Duration {
	switch {
	case a.calls:
		return min(sweep, derivedActive)
	case a.jobs:
		return min(sweep, derivedJobs)
	}
	return sweep
}

type keyedEntity struct {
	scope string
	value any
}

func publishedSet[T any](items []T, key func(T) (id, scope string, value any)) map[string]keyedEntity {
	out := make(map[string]keyedEntity)
	for _, item := range items {
		id, scope, value := key(item)
		out[id] = keyedEntity{scope: scope, value: value}
	}
	return out
}

func (d *derived) publishKeyed(prefix, typ string, current map[string]keyedEntity, removed func(id string) (string, any)) {
	var ids []string
	for id := range current {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		d.emit(typ, current[id].scope, prefix+id, current[id].value)
	}
	var gone []string
	for key := range d.last {
		if id, ok := strings.CutPrefix(key, prefix); ok {
			if _, still := current[id]; !still {
				gone = append(gone, id)
			}
		}
	}
	slices.Sort(gone)
	for _, id := range gone {
		scope, value := removed(id)
		d.s.rec.record(typ, api.ClassState, scope, prefix+id, value)
		delete(d.last, prefix+id)
	}
}

func (d *derived) publishCall(c api.SubagentCallChanged) {
	key := "call:" + c.CallID
	raw, err := json.Marshal(c)
	if err != nil || bytes.Equal(d.last[key], raw) {
		return
	}
	if d.s.rec.recordCall(c) {
		d.last[key] = raw
	}
}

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
	var ids []int64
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
		wire := apiconv.Question(q)
		d.s.rec.record(api.EventLeadQuestionChanged, api.ClassState, api.ScopeGlobal, "question:"+formatInt(id), wire)
	}
}

func (d *derived) publishLeads(ctx context.Context) {
	chief := d.s.ws.ChiefSessionID()
	if chief == "" {
		return
	}
	leads, err := d.s.listLeads(ctx, chief, false, 0)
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
	slices.Sort(gone)
	all, err := d.s.listLeadsIn(ctx, chief, gone)
	if err != nil {
		slog.Warn("Failed to read the chief's closed leads for the api journal", "error", err)
		return
	}
	for _, l := range all {
		if slices.Contains(gone, l.SessionID) {
			d.emit(api.EventLeadChanged, api.ScopeGlobal, "lead:"+l.SessionID, l)
		}
	}
	for _, id := range gone {
		if !slices.ContainsFunc(all, func(l api.Lead) bool { return l.SessionID == id }) {
			d.emit(api.EventLeadChanged, api.ScopeGlobal, "lead:"+id, api.Lead{SessionID: id, ChiefSessionID: chief, DisplayState: "closed", ClosedAt: time.Now().UnixMilli()})
		}
		delete(d.leads, id)
		delete(d.last, "lead:"+id)
	}
}

func (s *Server) instance() api.InstanceState {
	inst := api.InstanceState{
		ChiefSessionIDs: s.chiefSessionIDs(),
		Ready:           s.ws.AgentIsReady(),
		Busy:            s.ws.AgentIsBusy(),
		ForegroundBusy:  s.ws.AgentIsForegroundBusy(),
		QueuedTotal:     s.ws.AgentQueuedPromptsTotal(),
		DiagramsEnabled: s.ws.DiagramsEnabled(),
		BuildID:         s.buildID,
		UpdateReady:     s.updateReadyState(),
		UpdateFailed:    s.updateFailed.Load(),
		Draining:        s.draining.Load(),
	}
	if inst.Ready {
		inst.Model = apiconv.AgentModel(s.ws.AgentModel())
	}
	if cfg := s.ws.Config(); cfg != nil && cfg.Options != nil {
		inst.Links = apiconv.Links(cfg.Options.Links)
	}
	if release, ok := (*s.updateAvailable.Load())(); ok {
		inst.UpdateAvailable = &api.UpdateAvailable{Version: release.LatestVersion}
	}
	return inst
}

func (s *Server) chiefSessionIDs() []string {
	if id := s.ws.ChiefSessionID(); id != "" {
		return []string{id}
	}
	return nil
}
