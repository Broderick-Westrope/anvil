package agent

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

var _ QueueObservable = (*coordinator)(nil)

// queueSeen is what a queue observer read from inside its callback.
type queueSeen struct {
	sessionID string
	texts     []string
	paused    bool
}

type queueRecorder struct {
	mu   sync.Mutex
	seen []queueSeen
}

// observe makes the recorder f.a's queue observer, reading the queue back
// from inside the callback as the journal does.
func (r *queueRecorder) observe(a *admission) {
	a.setQueueObserver(func(id string) {
		seen := queueSeen{sessionID: id, texts: itemTexts(a.queuedItems(id)), paused: a.paused(id)}
		r.mu.Lock()
		defer r.mu.Unlock()
		r.seen = append(r.seen, seen)
	})
}

// take returns what the observer saw since the last take.
func (r *queueRecorder) take() []queueSeen {
	r.mu.Lock()
	defer r.mu.Unlock()
	seen := r.seen
	r.seen = nil
	return seen
}

func TestQueueObserverSeesEachChange(t *testing.T) {
	t.Parallel()
	f := newQueueFixture(t)
	var r queueRecorder
	r.observe(f.a)

	f.queue(t, "a")
	require.Equal(t, []queueSeen{{sessionID: "s", texts: []string{"a"}}}, r.take())

	f.queue(t, "b")
	require.Equal(t, []queueSeen{{sessionID: "s", texts: []string{"a", "b"}}}, r.take())

	items := f.a.queuedItems("s")
	require.NoError(t, f.a.moveQueued("s", items[1].ID, -1))
	require.Equal(t, []queueSeen{{sessionID: "s", texts: []string{"b", "a"}}}, r.take())

	_, err := f.a.removeQueued("s", items[1].ID)
	require.NoError(t, err)
	require.Equal(t, []queueSeen{{sessionID: "s", texts: []string{"a"}}}, r.take())

	f.a.setPaused("s", true)
	require.Equal(t, []queueSeen{{sessionID: "s", texts: []string{"a"}, paused: true}}, r.take())

	f.a.clear("s")
	require.Equal(t, []queueSeen{{sessionID: "s"}}, r.take())

	f.finish(t)
	require.Empty(t, r.take())
}

func TestQueueObserverHearsEditsDialogAndStart(t *testing.T) {
	t.Parallel()
	f := newQueueFixture(t)
	var r queueRecorder
	r.observe(f.a)
	f.queue(t, "a", "b")
	r.take()

	items := f.a.queuedItems("s")
	_, err := f.a.editQueued("s", items[0].ID)
	require.NoError(t, err)
	require.Equal(t, []queueSeen{{sessionID: "s", texts: []string{"b"}, paused: true}}, r.take())

	f.a.endEdit("s")
	require.Equal(t, []queueSeen{{sessionID: "s", texts: []string{"b"}, paused: true}}, r.take())

	f.a.setDialogOpen("s", true)
	require.Equal(t, []queueSeen{{sessionID: "s", texts: []string{"b"}, paused: true}}, r.take())
	f.a.setDialogOpen("s", false)
	require.Equal(t, []queueSeen{{sessionID: "s", texts: []string{"b"}, paused: true}}, r.take())

	f.a.setPaused("s", false)
	require.Equal(t, []queueSeen{{sessionID: "s", texts: []string{"b"}}}, r.take())

	// The running turn ending starts "b", which leaves the queue.
	f.finish(t)
	require.Equal(t, []string{"b"}, f.ran())
	require.Equal(t, []queueSeen{{sessionID: "s"}}, r.take())
}

func TestQueueObserverHearsCancelAndForget(t *testing.T) {
	t.Parallel()
	f := newQueueFixture(t)
	var r queueRecorder
	r.observe(f.a)
	f.queue(t, "a")
	r.take()

	f.a.cancel("s")
	require.Equal(t, []queueSeen{{sessionID: "s", texts: []string{"a"}, paused: true}}, r.take())
	<-f.done

	f.a.forget("s")
	require.Equal(t, []queueSeen{{sessionID: "s"}}, r.take())
}

func TestQueueObserverNilStopsIt(t *testing.T) {
	t.Parallel()
	f := newQueueFixture(t)
	var r queueRecorder
	r.observe(f.a)
	f.a.setQueueObserver(nil)
	f.queue(t, "a")
	require.Empty(t, r.take())
	f.finish(t)
}
