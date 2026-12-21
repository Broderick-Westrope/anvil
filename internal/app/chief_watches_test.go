package app

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/stretchr/testify/require"
)

type watchNotes struct {
	mu      sync.Mutex
	sources []string
	texts   []string
}

func (n *watchNotes) notify(source, text string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.sources = append(n.sources, source)
	n.texts = append(n.texts, text)
}

func (n *watchNotes) count() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.texts)
}

func TestChiefWatch_OutputReachesTheChiefTrimmedAndNamed(t *testing.T) {
	t.Parallel()
	notes := &watchNotes{}
	var ran string
	watch := chiefWatch{
		watch: config.ChiefWatch{Name: "github", Command: "inbound --new"},
		run: func(_ context.Context, command string) (string, error) {
			ran = command
			return "\n- Review requested on tally#4\n\n", nil
		},
		notify: notes.notify,
	}
	watch.once(t.Context())
	require.Equal(t, "inbound --new", ran)
	require.Equal(t, []string{"watch:github"}, notes.sources)
	require.Equal(t, []string{"- Watch \"github\" found these, new since its last run:\n- Review requested on tally#4"}, notes.texts)
}

func TestChiefWatch_NothingPrintedOrAFailureTellsTheChiefNothing(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		out string
		err error
	}{
		"blank output":  {out: " \n\t\n"},
		"failed run":    {out: "- half a list", err: errors.New("exit status 1")},
		"empty, failed": {err: errors.New("gh: not logged in")},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			notes := &watchNotes{}
			chiefWatch{
				watch:  config.ChiefWatch{Name: "github", Command: "inbound"},
				run:    func(context.Context, string) (string, error) { return tt.out, tt.err },
				notify: notes.notify,
			}.once(t.Context())
			require.Zero(t, notes.count())
		})
	}
}

func TestChiefWatch_ARunIsStoppedAfterTwoMinutes(t *testing.T) {
	t.Parallel()
	var deadline time.Time
	start := time.Now()
	chiefWatch{
		watch: config.ChiefWatch{Name: "github", Command: "inbound"},
		run: func(ctx context.Context, _ string) (string, error) {
			deadline, _ = ctx.Deadline()
			return "", nil
		},
		notify: (&watchNotes{}).notify,
	}.once(t.Context())
	require.WithinDuration(t, start.Add(2*time.Minute), deadline, 5*time.Second)
}

func TestChiefWatchNotice_CutsLongOutput(t *testing.T) {
	t.Parallel()
	head := "- Watch \"github\" found these, new since its last run:\n"
	exact := strings.Repeat("a", maxChiefWatchOutput)
	require.Equal(t, head+exact, chiefWatchNotice("github", exact))
	require.Equal(t, head+exact+"\n[output cut]", chiefWatchNotice("github", exact+"b"))
	require.Equal(t, 8000, maxChiefWatchOutput)

	multibyte := strings.Repeat("a", maxChiefWatchOutput-1) + "é"
	require.Equal(t, head+strings.Repeat("a", maxChiefWatchOutput-1)+"\n[output cut]", chiefWatchNotice("github", multibyte))
}

func TestChiefWatch_RunsAtStartThenOnEachTickUntilStopped(t *testing.T) {
	t.Parallel()
	runs := make(chan struct{}, 4)
	ticks := make(chan time.Time)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		chiefWatch{
			watch: config.ChiefWatch{Name: "github", Command: "inbound"},
			run: func(context.Context, string) (string, error) {
				runs <- struct{}{}
				return "", nil
			},
			notify: (&watchNotes{}).notify,
		}.loop(ctx, ticks)
	}()
	<-runs
	ticks <- time.Now()
	<-runs
	cancel()
	<-done
	require.Empty(t, runs)
}

func TestRunWatchCommand_ReturnsStdoutOrTheErrorWithStderr(t *testing.T) {
	t.Parallel()
	out, err := runWatchCommand(t.Context(), "echo found; echo noise >&2")
	require.NoError(t, err)
	require.Equal(t, "found\n", out)

	_, err = runWatchCommand(t.Context(), "echo gh: not logged in >&2; exit 3")
	require.ErrorContains(t, err, "gh: not logged in")
}

func TestNotifyChief_WakesTheChiefWithTheUpdate(t *testing.T) {
	t.Parallel()
	store, err := config.Init(t.TempDir(), "", false)
	require.NoError(t, err)
	f := newWakerFixture(t)
	app := &App{config: store, jobWaker: f.waker}
	app.EnableHostWakes(hostDir)

	app.notifyChief("watch:github", "- Review requested on tally#4")
	require.False(t, f.store.HasNotices(topSession), "no chief, so nothing is queued")

	store.Overrides().ChiefSessionID = topSession
	app.notifyChief("watch:github", "- Review requested on tally#4")
	results := f.store.WakingResults(topSession, nil)
	require.Len(t, results, 1)
	require.Equal(t, jobevents.ResultUpdate, results[0].Kind)
	require.Equal(t, jobevents.WakeFree, results[0].Wake)
	require.Equal(t, "watch:github", results[0].Source)
	require.Equal(t, "- Review requested on tally#4", results[0].Text)
	require.True(t, strings.HasPrefix(results[0].CallID, "watch-"))

	_, wakes := f.checkAllNow(t)
	require.Equal(t, 1, wakes)
}

func TestChiefWatches_RunOnlyInTheChiefsProcess(t *testing.T) {
	t.Parallel()
	store, err := config.Init(t.TempDir(), "", false)
	require.NoError(t, err)
	store.Config().Options.Chief = &config.ChiefOptions{Watches: []config.ChiefWatch{{Name: "github", Command: "inbound"}}}
	app := &App{config: store}
	require.Empty(t, app.chiefWatches())

	store.Overrides().ChiefSessionID = topSession
	watches := app.chiefWatches()
	require.Len(t, watches, 1)
	require.Equal(t, config.ChiefWatch{Name: "github", Command: "inbound"}, watches[0].watch)
	require.NotNil(t, watches[0].run)
	require.NotNil(t, watches[0].notify)
}
