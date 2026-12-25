package model

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/reload"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/Broderick-Westrope/anvil/internal/ui/attachments"
	"github.com/Broderick-Westrope/anvil/internal/ui/autocomplete"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
	"github.com/Broderick-Westrope/anvil/internal/version"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
)

// reloadWorkspace is a workspace stub for /reload-instance.
type reloadWorkspace struct {
	workspace.Workspace

	mu            sync.Mutex
	ready         bool
	busy          bool
	jobs          []shell.JobInfo
	runs          []string
	runGate       chan struct{} // When set, AgentRun blocks until it's closed.
	prompt        string
	pinned        bool
	getSessionErr error

	background  []agent.BackgroundTask
	sessionBusy map[string]struct{}
	events      []string // AgentDrain and resume calls, in order.

	yolo    config.YoloLevel
	bouncer permission.BouncerMode
	// queuedTotal is the queued prompts across every session.
	queuedTotal int
	// queuedBySession is what AgentQueuedItemsBySession returns.
	queuedBySession map[string][]agent.QueuedItem
	// chief is what ChiefSessionID returns.
	chief         string
	// hosted is what BackgroundTasksOutliveWindow returns.
	hosted        bool
	reloadsHost   bool
	hostReloads   int
	hostReloadErr error
	drains        int
	drained       int
	drainErr      error
	// config, when set, is what Config returns.
	config func() *config.Config
}

func (w *reloadWorkspace) AgentDrain(context.Context) (func(), error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.events = append(w.events, "drain")
	w.drains++
	w.drained++
	var once sync.Once
	return func() {
		once.Do(func() {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.events = append(w.events, "resume")
			w.drained--
		})
	}, w.drainErr
}

func (w *reloadWorkspace) drainState() (drains, drained int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.drains, w.drained
}

func (w *reloadWorkspace) ReloadsHost() bool { return w.reloadsHost }

func (w *reloadWorkspace) HostReload(context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.hostReloads++
	return w.hostReloadErr
}

func (w *reloadWorkspace) ChiefSessionID() string { return w.chief }

func (w *reloadWorkspace) AgentQueuedItemsBySession() map[string][]agent.QueuedItem {
	return w.queuedBySession
}

func (w *reloadWorkspace) AgentQueuedPromptsTotal() int { return w.queuedTotal }
func (*reloadWorkspace) AgentQueuePaused(string) bool   { return false }

func (w *reloadWorkspace) AgentIsReady() bool { return w.ready }
func (w *reloadWorkspace) AgentIsBusy() bool  { return w.busy }
func (w *reloadWorkspace) AgentIsSessionBusy(id string) bool {
	_, busy := w.sessionBusy[id]
	return busy
}
func (*reloadWorkspace) AgentQueuedPrompts(string) int { return 0 }
func (*reloadWorkspace) WorkingDir() string            { return "/work" }
func (w *reloadWorkspace) Config() *config.Config {
	if w.config != nil {
		return w.config()
	}
	return &config.Config{Options: &config.Options{}}
}
func (*reloadWorkspace) SetComposerState(string, bool, bool, bool) {}
func (*reloadWorkspace) ListSessionJobs(string) []shell.JobInfo    { return nil }
func (w *reloadWorkspace) RunningJobs() []shell.JobInfo            { return w.jobs }
func (w *reloadWorkspace) PermissionYoloLevel() config.YoloLevel   { return w.yolo }
func (w *reloadWorkspace) PermissionBouncerConfigured() bool       { return w.bouncer != "" }

func (w *reloadWorkspace) PermissionBouncerMode() permission.BouncerMode {
	return w.bouncer
}

func (w *reloadWorkspace) GetMCPPrompt(string, string, map[string]string) (string, error) {
	return w.prompt, nil
}

func (w *reloadWorkspace) AgentRun(_ context.Context, _ string, prompt string, _ agent.QueuedInput) error {
	w.mu.Lock()
	w.runs = append(w.runs, prompt)
	gate := w.runGate
	w.mu.Unlock()
	if gate != nil {
		<-gate
	}
	return nil
}

func (w *reloadWorkspace) GetSession(ctx context.Context, id string) (session.Session, error) {
	if err := ctx.Err(); err != nil {
		return session.Session{}, err
	}
	if w.getSessionErr != nil {
		return session.Session{}, w.getSessionErr
	}
	return session.Session{ID: id, Pinned: w.pinned}, nil
}

func (w *reloadWorkspace) BackgroundTasksOutliveWindow() bool { return w.hosted }

func (w *reloadWorkspace) AgentRunningBackgroundTasks(parent string) []agent.BackgroundTask {
	var tasks []agent.BackgroundTask
	for _, task := range w.background {
		if parent == "" || task.ParentSessionID == parent {
			tasks = append(tasks, task)
		}
	}
	return tasks
}

func (w *reloadWorkspace) eventLog() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.events...)
}

func (w *reloadWorkspace) runsSoFar() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.runs...)
}

// stubDialog returns action for any message.
type stubDialog struct {
	id     string
	action dialog.Action
}

func (d *stubDialog) ID() string                             { return d.id }
func (d *stubDialog) HandleMsg(tea.Msg) dialog.Action        { return d.action }
func (*stubDialog) Draw(uv.Screen, uv.Rectangle) *tea.Cursor { return nil }

type reloadFixture struct {
	u   *UI
	ws  *reloadWorkspace
	dir string
}

func newReloadFixture(t *testing.T) *reloadFixture {
	t.Helper()
	f := &reloadFixture{ws: &reloadWorkspace{ready: true}, dir: reload.Dir(t.TempDir())}
	u := newTestUI()
	u.com.Workspace = f.ws
	u.queue = newQueueControls(uiHost{u}, u.com, f.ws)
	u.keyMap = DefaultKeyMap()
	u.dialog = dialog.NewOverlay()
	sty := u.com.Styles.Attachments
	renderer := attachments.NewRenderer(sty)
	u.attachments = attachments.New(renderer, attachments.Keymap{})
	u.slashAC = autocomplete.New(nil, 10)
	u.slashAC.SetItems(u.buildSlashACItems())
	u.session = &session.Session{ID: "sess-1"}
	u.reloadOps = &reloadOps{
		executable: func() (string, error) { return "/bin/anvil-new", nil },
		preflight: func(context.Context, string, string, string) (string, error) {
			return "v9.9.9", nil
		},
		handoffDir:    func() string { return f.dir },
		write:         reload.Write,
		clientChanged: func(string) bool { return false },
		buildID:       func(string) (string, error) { return "b1", nil },
		canHost:       func(context.Context, string) error { return nil },
	}
	u.features.register(newBackgroundTasksFeature(uiHost{u}, f.ws))
	f.u = u
	return f
}

// cmdMsgs runs cmd and every child of a batch or sequence, returning the
// leaf messages in order.
func cmdMsgs(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	if msg == nil {
		return nil
	}
	v := reflect.ValueOf(msg)
	if v.Kind() == reflect.Slice && v.Type().Elem() == reflect.TypeFor[tea.Cmd]() {
		var out []tea.Msg
		for i := range v.Len() {
			out = append(out, cmdMsgs(v.Index(i).Interface().(tea.Cmd))...)
		}
		return out
	}
	return []tea.Msg{msg}
}

func isPumped(msg tea.Msg) bool {
	switch msg.(type) {
	case sendDoneMsg, sendMessageMsg, reloadPreflightMsg, reloadPausedMsg, reloadHandoffWrittenMsg, hostReloadedMsg, HostRebuiltMsg, clientRebuiltMsg:
		return true
	}
	return false
}

// pump feeds the reload and send messages cmd produces back through
// Update until none are left, and returns everything else (status
// messages, quit).
func (f *reloadFixture) pump(cmd tea.Cmd) []tea.Msg {
	var out []tea.Msg
	queue := cmdMsgs(cmd)
	for len(queue) > 0 {
		msg := queue[0]
		queue = queue[1:]
		if !isPumped(msg) {
			out = append(out, msg)
			continue
		}
		_, next := f.u.Update(msg)
		queue = append(queue, cmdMsgs(next)...)
	}
	return out
}

func (f *reloadFixture) press(keys ...tea.KeyPressMsg) []tea.Msg {
	var out []tea.Msg
	for _, k := range keys {
		_, cmd := f.u.Update(k)
		out = append(out, f.pump(cmd)...)
	}
	return out
}

func typeKeys(s string) []tea.KeyPressMsg {
	var keys []tea.KeyPressMsg
	for _, r := range s {
		keys = append(keys, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	return keys
}

var enterKey = tea.KeyPressMsg{Code: tea.KeyEnter}

func hasInfo(msgs []tea.Msg, text string) bool {
	for _, m := range msgs {
		if info, ok := m.(util.InfoMsg); ok && info.Msg == text {
			return true
		}
	}
	return false
}

func hasQuit(msgs []tea.Msg) bool {
	for _, m := range msgs {
		if _, ok := m.(tea.QuitMsg); ok {
			return true
		}
	}
	return false
}

func (f *reloadFixture) requireIdle(t *testing.T) {
	t.Helper()
	require.Nil(t, f.u.ReloadRequest())
	require.False(t, f.u.reloading)
	_, drained := f.ws.drainState()
	require.Zero(t, drained, "an abandoned reload resumes what it drained")
}

func TestSetReloadHandoffRestoresDraftAndAcksOnce(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	acks := 0
	u.SetReloadHandoff("unsent draft", nil, "Reloaded v1 → v2", func() {
		require.Equal(t, "unsent draft", u.textarea.Value())
		acks++
	})

	msgs := cmdMsgs(u.applyReloadHandoff())

	require.Equal(t, "unsent draft", u.textarea.Value())
	require.Equal(t, 1, acks)
	require.True(t, hasInfo(msgs, "Reloaded v1 → v2"))
	require.Nil(t, u.applyReloadHandoff())
	require.Equal(t, 1, acks)
}

func TestTrackSendCountsEachOutcomeOnce(t *testing.T) {
	t.Parallel()
	f := newReloadFixture(t)

	require.Nil(t, f.u.trackSend(nil))
	require.Zero(t, f.u.pendingSends)

	for _, inner := range []tea.Msg{nil, util.NewErrorMsg(errors.New("boom")), util.NewInfoMsg("done")} {
		cmd := f.u.trackSend(func() tea.Msg { return inner })
		require.Equal(t, 1, f.u.pendingSends)
		done := cmd()
		require.Equal(t, sendDoneMsg{inner: inner}, done)
		_, next := f.u.Update(done)
		require.Zero(t, f.u.pendingSends)
		if inner == nil {
			require.Nil(t, next)
		} else {
			require.Equal(t, []tea.Msg{inner}, cmdMsgs(next))
		}
	}
}

func TestSendMessagePendingUntilAgentRunReturns(t *testing.T) {
	t.Parallel()
	f := newReloadFixture(t)
	gate := make(chan struct{})
	f.ws.runGate = gate

	batch := f.u.sendMessage("hello")
	require.Equal(t, 1, f.u.pendingSends)

	children, ok := batch().(tea.BatchMsg)
	require.True(t, ok)
	results := make(chan tea.Msg, len(children))
	for _, c := range children {
		go func() { results <- c() }()
	}

	// Every child except the blocked AgentRun finishes; the count holds.
	for range len(children) - 1 {
		_, isDone := (<-results).(sendDoneMsg)
		require.False(t, isDone)
	}
	require.Equal(t, 1, f.u.pendingSends)

	close(gate)
	msg := <-results
	require.IsType(t, sendDoneMsg{}, msg)
	f.pump(func() tea.Msg { return msg })
	require.Zero(t, f.u.pendingSends)
}

func TestMCPPromptChainNeverDropsToZero(t *testing.T) {
	t.Parallel()
	f := newReloadFixture(t)
	f.ws.prompt = "expanded prompt"

	seq := f.u.runMCPPrompt("client", "review", nil)
	require.Equal(t, 1, f.u.pendingSends)

	var loadDone *sendDoneMsg
	for _, msg := range cmdMsgs(seq) {
		if d, ok := msg.(sendDoneMsg); ok {
			loadDone = &d
		}
	}
	require.NotNil(t, loadDone)
	require.IsType(t, sendMessageMsg{}, loadDone.inner)
	require.Equal(t, 1, f.u.pendingSends)

	// The producer's completion starts the send in the same Update.
	_, next := f.u.Update(*loadDone)
	require.Equal(t, 1, f.u.pendingSends)

	f.pump(next)
	require.Zero(t, f.u.pendingSends)
	runs := f.ws.runsSoFar()
	require.Len(t, runs, 1)
	require.Contains(t, runs[0], "expanded prompt")
}

func TestSendMessageWhileReloadingRestoresDraft(t *testing.T) {
	t.Parallel()
	f := newReloadFixture(t)
	f.u.reloading = true
	f.u.textarea.SetValue("typed")

	msgs := cmdMsgs(f.u.sendMessage("late prompt", message.Attachment{FileName: "a.txt"}))

	require.True(t, hasInfo(msgs, reloadInProgressMsg))
	require.Equal(t, "typed\n\nlate prompt", f.u.textarea.Value())
	require.Len(t, f.u.attachments.List(), 1)
	require.Zero(t, f.u.pendingSends)
	runs := f.ws.runsSoFar()
	require.Empty(t, runs)
}

func TestSessionChangesWhileReloadingAreNoOps(t *testing.T) {
	t.Parallel()
	f := newReloadFixture(t)
	f.u.reloading = true

	f.u.dialog.OpenDialog(&stubDialog{id: dialog.SessionsID, action: dialog.ActionSelectSession{Session: session.Session{ID: "other"}}})
	msgs := cmdMsgs(f.u.handleDialogMsg(tea.KeyPressMsg{}))
	require.True(t, hasInfo(msgs, reloadInProgressMsg))
	require.Equal(t, "sess-1", f.u.session.ID)

	msgs = cmdMsgs(f.u.newSession())
	require.True(t, hasInfo(msgs, reloadInProgressMsg))
	require.Equal(t, "sess-1", f.u.session.ID)
}

func TestReloadRefusals(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		setup func(f *reloadFixture)
		want  string
	}{
		{
			name: "permission prompt open",
			setup: func(f *reloadFixture) {
				f.u.dialog.OpenDialog(&stubDialog{id: dialog.PermissionsID})
			},
			want: "Answer the permission prompt before reloading",
		},
		{
			name: "go run binary",
			setup: func(f *reloadFixture) {
				f.u.reloadOps.executable = func() (string, error) { return "", reload.ErrGoRun }
			},
			want: "Can't reload: " + reload.ErrGoRun.Error(),
		},
		{
			name: "preflight fails",
			setup: func(f *reloadFixture) {
				f.u.reloadOps.preflight = func(context.Context, string, string, string) (string, error) {
					return "", errors.New("exit status 1: bad config")
				}
			},
			want: "New binary failed its check: exit status 1: bad config",
		},
		{
			name: "new binary can't take the turns over",
			setup: func(f *reloadFixture) {
				f.u.reloadOps.canHost = func(context.Context, string) error { return reload.ErrCantHost }
			},
			want: cantTakeOverMsg,
		},
		{
			name: "binary replaced during the drain can't take the turns over",
			setup: func(f *reloadFixture) {
				ids := []string{"b1", "b2"}
				f.u.reloadOps.buildID = func(string) (string, error) {
					id := ids[0]
					ids = ids[1:]
					return id, nil
				}
				checks := 0
				f.u.reloadOps.canHost = func(context.Context, string) error {
					checks++
					if checks > 1 {
						return reload.ErrCantHost
					}
					return nil
				}
			},
			want: "New binary can't take over this window's turns: " + reload.ErrCantHost.Error(),
		},
		{
			name:  "drain fails",
			setup: func(f *reloadFixture) { f.ws.drainErr = errors.New("carry prompts: disk full") },
			want:  "Couldn't stop for the reload: carry prompts: disk full",
		},
		{
			name: "binary replaced during the drain fails its check",
			setup: func(f *reloadFixture) {
				ids := []string{"b1", "b2"}
				f.u.reloadOps.buildID = func(string) (string, error) {
					id := ids[0]
					ids = ids[1:]
					return id, nil
				}
				checks := 0
				f.u.reloadOps.preflight = func(context.Context, string, string, string) (string, error) {
					checks++
					if checks > 1 {
						return "", errors.New("exit status 1: broken")
					}
					return "v9.9.9", nil
				}
			},
			want: "New binary failed its check: exit status 1: broken",
		},
		{
			name: "handoff write fails",
			setup: func(f *reloadFixture) {
				f.u.reloadOps.write = func(string, reload.Handoff) (string, error) {
					return "", errors.New("disk full")
				}
			},
			want: "Couldn't save state for reload: disk full",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newReloadFixture(t)
			tt.setup(f)

			msgs := f.pump(f.u.startReloadInstance())

			require.True(t, hasInfo(msgs, tt.want), "messages: %v", msgs)
			require.False(t, hasQuit(msgs))
			f.requireIdle(t)
			if tt.name == "new binary can't take the turns over" {
				drains, _ := f.ws.drainState()
				require.Zero(t, drains, "nothing drains for a binary that can't resume it")
			}
		})
	}
}

func TestAReloadDoesntWaitForARunningTurn(t *testing.T) {
	t.Parallel()
	f := newReloadFixture(t)
	f.ws.busy = true
	f.u.pendingSends = 1

	msgs := f.pump(f.u.startReloadInstance())

	require.True(t, hasQuit(msgs), "messages: %v", msgs)
	require.Equal(t, []string{"drain"}, f.ws.eventLog(), "the drain stops the turn after its step")
}

func TestAReloadExecsABinaryReplacedDuringTheDrainOnceItPassesItsCheck(t *testing.T) {
	t.Parallel()
	f := newReloadFixture(t)
	ids := []string{"b1", "b2"}
	f.u.reloadOps.buildID = func(string) (string, error) {
		id := ids[0]
		ids = ids[1:]
		return id, nil
	}

	msgs := f.pump(f.u.startReloadInstance())

	require.True(t, hasQuit(msgs))
}

func TestAReloadChecksTheBinaryAgainWhenItCantReadItsBuildAfterTheDrain(t *testing.T) {
	t.Parallel()
	f := newReloadFixture(t)
	reads := 0
	f.u.reloadOps.buildID = func(string) (string, error) {
		reads++
		if reads > 1 {
			return "b1", errors.New("read build ID: busy")
		}
		return "b1", nil
	}
	checks := 0
	f.u.reloadOps.preflight = func(context.Context, string, string, string) (string, error) {
		checks++
		return "v9.9.9", nil
	}

	msgs := f.pump(f.u.startReloadInstance())

	require.True(t, hasQuit(msgs), "messages: %v", msgs)
	require.Equal(t, 2, checks)
}

func TestAReloadChecksTheBinaryAgainstTheProjectsDataDir(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		config *config.Config
		want   string
	}{
		"a project data dir": {config: &config.Config{Options: &config.Options{ProjectDirectory: "/work/.anvil"}}, want: "/work/.anvil"},
		"no options":         {config: &config.Config{}},
		"no config":          {},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newReloadFixture(t)
			f.ws.config = func() *config.Config { return tc.config }
			ids := []string{"b1", "b2"}
			f.u.reloadOps.buildID = func(string) (string, error) {
				id := ids[0]
				ids = ids[1:]
				return id, nil
			}
			var dataDirs []string
			f.u.reloadOps.preflight = func(_ context.Context, _, _, dataDir string) (string, error) {
				dataDirs = append(dataDirs, dataDir)
				return "v9.9.9", nil
			}

			msgs := f.pump(f.u.startReloadInstance())

			require.True(t, hasQuit(msgs), "messages: %v", msgs)
			require.Equal(t, []string{tc.want, tc.want}, dataDirs, "checked before and after the drain")
		})
	}
}

func TestReloadHandoffWriteFailureResumes(t *testing.T) {
	t.Parallel()
	f := newReloadFixture(t)
	f.u.reloadOps.write = func(string, reload.Handoff) (string, error) {
		return "", errors.New("disk full")
	}

	f.pump(f.u.startReloadInstance())

	drains, _ := f.ws.drainState()
	require.Equal(t, 1, drains)
	f.requireIdle(t)
}

func TestReloadWithoutConfirmation(t *testing.T) {
	t.Parallel()
	f := newReloadFixture(t)
	f.ws.yolo = config.YoloStandard
	f.ws.bouncer = permission.BouncerShadow
	f.u.textarea.SetValue("unsent draft")

	msgs := f.pump(f.u.startReloadInstance())

	require.True(t, hasInfo(msgs, "Checking new anvil binary…"))
	require.True(t, hasInfo(msgs, reloadDrainingMsg))
	require.True(t, hasQuit(msgs))
	_, drained := f.ws.drainState()
	require.Equal(t, 1, drained, "the drain stays in place until exit")

	req := f.u.ReloadRequest()
	require.NotNil(t, req)
	require.Equal(t, "/bin/anvil-new", req.Exe)
	require.Equal(t, "sess-1", req.SessionID)
	require.Equal(t, config.YoloStandard, req.Yolo)

	h, err := reload.Load(f.dir, req.HandoffPath)
	require.NoError(t, err)
	require.Equal(t, "sess-1", h.SessionID)
	require.Equal(t, "unsent draft", h.Draft)
	require.Equal(t, "standard", h.YoloLevel)
	require.Equal(t, "shadow", h.BouncerMode)
	require.Equal(t, version.Version, h.FromVersion)
}

func TestReloadConfirmWithJobs(t *testing.T) {
	t.Parallel()
	f := newReloadFixture(t)
	f.ws.jobs = []shell.JobInfo{{ID: "j1", Description: "sleep 300"}}
	f.u.textarea.SetValue("draft")

	msgs := f.pump(f.u.startReloadInstance())
	require.False(t, hasQuit(msgs))
	require.True(t, f.u.dialog.ContainsDialog(dialog.ReloadConfirmID))
	drains, _ := f.ws.drainState()
	require.Zero(t, drains, "nothing drains before the user confirms")

	msgs = f.press(tea.KeyPressMsg{Code: 'y', Text: "y"})
	require.True(t, hasQuit(msgs))
	require.False(t, f.u.dialog.ContainsDialog(dialog.ReloadConfirmID))
	req := f.u.ReloadRequest()
	require.NotNil(t, req)
	h, err := reload.Load(f.dir, req.HandoffPath)
	require.NoError(t, err)
	require.Equal(t, "draft", h.Draft)
}

func TestReloadAttachmentSurvivesRefusalAndCancel(t *testing.T) {
	t.Parallel()

	paths := []struct {
		name   string
		submit func(t *testing.T, f *reloadFixture) []tea.Msg
	}{
		{
			name: "slash autocomplete",
			submit: func(t *testing.T, f *reloadFixture) []tea.Msg {
				msgs := f.press(typeKeys("/reload-instance")...)
				require.True(t, f.u.slashACOpen)
				return append(msgs, f.press(enterKey)...)
			},
		},
		{
			name: "plain submit",
			submit: func(t *testing.T, f *reloadFixture) []tea.Msg {
				f.u.textarea.SetValue("/reload-instance")
				require.False(t, f.u.slashACOpen)
				return f.press(enterKey)
			},
		},
	}

	for _, p := range paths {
		t.Run(p.name+"/refused", func(t *testing.T) {
			t.Parallel()
			f := newReloadFixture(t)
			f.u.reloadOps.preflight = func(context.Context, string, string, string) (string, error) {
				return "", errors.New("exit status 1")
			}
			f.u.attachments.Update(message.Attachment{FileName: "notes.txt"})

			msgs := p.submit(t, f)

			require.True(t, hasInfo(msgs, "New binary failed its check: exit status 1"), "messages: %v", msgs)
			require.Len(t, f.u.attachments.List(), 1)
			f.requireIdle(t)
		})
		t.Run(p.name+"/cancelled", func(t *testing.T) {
			t.Parallel()
			f := newReloadFixture(t)
			f.u.attachments.Update(message.Attachment{FileName: "notes.txt"})

			msgs := p.submit(t, f)
			require.False(t, hasQuit(msgs))
			require.True(t, f.u.dialog.ContainsDialog(dialog.ReloadConfirmID))
			require.Len(t, f.u.attachments.List(), 1)

			msgs = f.press(tea.KeyPressMsg{Code: tea.KeyEscape})
			require.True(t, hasInfo(msgs, "Reload cancelled"), "messages: %v", msgs)
			require.False(t, f.u.dialog.ContainsDialog(dialog.ReloadConfirmID))
			require.Len(t, f.u.attachments.List(), 1)
			drains, _ := f.ws.drainState()
			require.Zero(t, drains)
			f.requireIdle(t)
		})
	}
}

func TestReloadCarriesParkedItemsWithoutTheirAttachments(t *testing.T) {
	t.Parallel()
	f := newReloadFixture(t)
	f.u.queue.parked["sess-1"] = []agent.QueuedInput{{Text: "later", Skills: []string{"go-style"}}}
	f.u.queue.parked["other"] = []agent.QueuedInput{{
		Text:        "with a picture",
		Attachments: []message.Attachment{{FileName: "shot.png", MimeType: "image/png", Content: []byte("png")}},
	}}

	f.pump(f.u.startReloadInstance())
	require.True(t, f.u.dialog.ContainsDialog(dialog.ReloadConfirmID), "a parked attachment will be dropped")
	require.Equal(t, []string{"shot.png"}, parkedAttachmentNames(f.u.queue.AllParked()))

	msgs := f.press(tea.KeyPressMsg{Code: 'y', Text: "y"})
	require.True(t, hasQuit(msgs))
	h, err := reload.Load(f.dir, f.u.ReloadRequest().HandoffPath)
	require.NoError(t, err)
	require.Equal(t, map[string][]reload.ParkedItem{
		"sess-1": {{Text: "later", Skills: []string{"go-style"}}},
		"other":  {{Text: "with a picture"}},
	}, h.Parked)
}

func TestAReloadAsksNothingAboutQueuedPromptsTheDrainCarries(t *testing.T) {
	t.Parallel()
	f := newReloadFixture(t)
	f.ws.queuedTotal = 2

	msgs := f.pump(f.u.startReloadInstance())

	require.True(t, hasQuit(msgs))
}

func TestSetReloadHandoffRestoresParkedItems(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.SetReloadHandoff("", map[string][]reload.ParkedItem{"sess-1": {{Text: "later", Skills: []string{"go-style"}}}}, "Reloaded", nil)
	cmdMsgs(u.applyReloadHandoff())
	require.Equal(t, []agent.QueuedInput{{Text: "later", Skills: []string{"go-style"}}}, u.queue.Parked("sess-1"))
}

func TestSetReloadHandoffRestoresParkedFiles(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	file := reload.Attachment{FilePath: "/tmp/notes.txt", FileName: "notes.txt", MimeType: "text/plain", Content: []byte("hi")}
	u.SetReloadHandoff("", map[string][]reload.ParkedItem{"sess-1": {{Attachments: []reload.Attachment{file}}}}, "Reloaded", nil)
	cmdMsgs(u.applyReloadHandoff())
	require.Equal(t, []agent.QueuedInput{{Attachments: []message.Attachment{{FilePath: "/tmp/notes.txt", FileName: "notes.txt", MimeType: "text/plain", Content: []byte("hi")}}}}, u.queue.Parked("sess-1"))
}

func TestHandoffSkipsParkedItemsThatWereOnlyFiles(t *testing.T) {
	t.Parallel()
	parked := map[string][]agent.QueuedInput{"s": {
		{Attachments: []message.Attachment{{FileName: "notes.txt", MimeType: "text/plain"}}},
		{Text: "kept"},
	}}
	require.Equal(t, map[string][]reload.ParkedItem{"s": {{Text: "kept"}}}, handoffParked(parked))
}

func TestAReloadHandoffKeepsAParkedPromptsMarks(t *testing.T) {
	t.Parallel()
	parked := map[string][]agent.QueuedInput{"s": {
		{Text: "About tally-lint: also the docs", Forwarded: true},
		{Text: "Initialize tally", Untyped: true},
	}}
	want := map[string][]reload.ParkedItem{"s": {
		{Text: "About tally-lint: also the docs", Forwarded: true},
		{Text: "Initialize tally", Untyped: true},
	}}
	require.Equal(t, want, handoffParked(parked))

	u := newTestUI()
	u.SetReloadHandoff("", want, "Reloaded", nil)
	cmdMsgs(u.applyReloadHandoff())
	require.Equal(t, parked["s"], u.queue.Parked("s"))
}

func TestAReloadHandoffLeavesQueuedPromptsToTheDrain(t *testing.T) {
	t.Parallel()
	f := newReloadFixture(t)
	f.u.queue.parked["sess-1"] = []agent.QueuedInput{{Text: "later"}}
	f.ws.queuedTotal = 2
	f.ws.queuedBySession = map[string][]agent.QueuedItem{
		"sess-1": {{ID: "q1", Input: agent.QueuedInput{Text: "one", Skills: []string{"go-style"}}}},
		"other":  {{ID: "q2", Input: agent.QueuedInput{Text: "two"}}},
	}

	msgs := f.pump(f.u.startReloadInstance())

	require.True(t, hasQuit(msgs))
	h, err := reload.Load(f.dir, f.u.ReloadRequest().HandoffPath)
	require.NoError(t, err)
	require.Equal(t, map[string][]reload.ParkedItem{"sess-1": {{Text: "later"}}}, h.Parked, "only this window's parked items, which no drain carries")
}

func TestAReloadHandoffWithoutParkedItemsKeepsTheParkedItems(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.queue.parked["sess-1"] = []agent.QueuedInput{{Text: "later"}}
	u.SetReloadHandoff("", map[string][]reload.ParkedItem{}, "Reloaded", nil)
	cmdMsgs(u.applyReloadHandoff())
	require.Equal(t, []agent.QueuedInput{{Text: "later"}}, u.queue.Parked("sess-1"))
}

func TestAFailedHandoffWriteBlamesLongParkedItems(t *testing.T) {
	t.Parallel()
	f := newReloadFixture(t)
	f.u.queue.parked["sess-1"] = []agent.QueuedInput{{Text: "later"}}
	f.u.reloadOps.write = func(string, reload.Handoff) (string, error) {
		return "", errors.New("disk full")
	}

	msgs := f.pump(f.u.startReloadInstance())
	require.True(t, hasInfo(msgs, "Couldn't save state for reload (long parked items count towards its size): disk full"), "messages: %v", msgs)
}

func TestQuitWarnsOfASavedPreBranchDraftAndTheQueue(t *testing.T) {
	t.Parallel()

	tests := map[string]func(*UI){
		"returning from a branch": func(u *UI) {
			u.branchReturn = &branchReturnSnapshot{originalDraft: composerSnapshot{text: "draft"}}
		},
		"branch pending": func(u *UI) {
			u.pendingBranch = &branchReturnSnapshot{originalDraft: composerSnapshot{text: "draft"}}
		},
	}
	for name, setup := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newReloadFixture(t)
			setup(f.u)
			f.u.queue.parked["sess-1"] = []agent.QueuedInput{{Text: "later"}}

			f.pump(f.u.openQuitDialog())
			view := drawDialog(f.u.dialog.Dialog(dialog.QuitID))
			require.Contains(t, view, "A saved pre-branch draft will be lost.")
			require.Contains(t, view, "1 parked item will be lost.")
		})
	}
}
