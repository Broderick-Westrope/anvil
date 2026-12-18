package model

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/reload"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
	"github.com/Broderick-Westrope/anvil/internal/version"
)

const (
	// reloadInstanceCommand is the builtin slash command name.
	reloadInstanceCommand = "reload-instance"
	// reloadPauseBudget is how long a reload waits for in-flight runs.
	reloadPauseBudget = 2 * time.Second
	// reloadInterruptBudget is how long a reload waits for interrupted
	// background task calls to record their end.
	reloadInterruptBudget = 3 * time.Second

	reloadInProgressMsg = "Reload in progress"
	reloadPendingMsg    = "Wait for the message to send"
	hostRestartingMsg   = "Anvil is restarting"
)

// ReloadRequest asks the caller of the TUI to replace the process with Exe
// once the program has exited.
type ReloadRequest struct {
	Exe         string
	SessionID   string
	HandoffPath string
	Yolo        config.YoloLevel
}

// reloadHandoff is state restored from the process that reloaded into this
// one.
type reloadHandoff struct {
	draft  string
	parked map[string][]reload.ParkedItem
	notice string
	ack    func()
}

// reloadOps are the side effects of /reload-instance, replaceable in tests.
type reloadOps struct {
	executable func() (string, error)
	preflight  func(ctx context.Context, exe, workDir, dataDir string) (string, error)
	handoffDir func() string
	write      func(dir string, h reload.Handoff) (string, error)
	// clientChanged reports whether the binary at exe isn't the one this
	// attached window runs.
	clientChanged func(exe string) bool
}

func defaultReloadOps() *reloadOps {
	return &reloadOps{
		executable: reload.Executable,
		preflight:  reload.Preflight,
		// Must match the directory the replacement's root command loads
		// handoffs from.
		handoffDir:    func() string { return reload.Dir(config.GlobalDataDir()) },
		write:         reload.Write,
		clientChanged: clientBinaryChanged,
	}
}

// clientBinaryChanged reports whether the binary at exe is another build
// than this process's, so an attached window follows an install but not
// a host's worktree build. A binary it can't read hasn't changed.
func clientBinaryChanged(exe string) bool {
	id, err := version.FileBuildID(exe)
	return err == nil && id != version.BuildID()
}

type (
	// sendDoneMsg reports that a tracked send command finished; inner is
	// whatever the command produced.
	sendDoneMsg struct{ inner tea.Msg }

	// reloadPreflightMsg reports the new binary's check.
	reloadPreflightMsg struct {
		exe     string
		version string
		exeErr  error
		err     error
	}
	// reloadPausedMsg reports the coordinator pause, and the reopen of the
	// background task registry the reload closed before pausing.
	reloadPausedMsg struct {
		resume func()
		reopen func()
		err    error
	}
	// hostReloadedMsg reports the host's answer to instance.reload.
	hostReloadedMsg struct{ err error }
	// reloadHandoffWrittenMsg reports the handoff write.
	reloadHandoffWrittenMsg struct {
		path   string
		draft  string
		resume func()
		err    error
	}
)

// ReloadRequest returns the reload the user confirmed, or nil.
func (m *UI) ReloadRequest() *ReloadRequest {
	return m.reloadRequest
}

// SetReloadHandoff restores draft into the editor and the parked items
// when the UI starts, reports notice, then calls ack once.
func (m *UI) SetReloadHandoff(draft string, parked map[string][]reload.ParkedItem, notice string, ack func()) {
	m.reloadHandoff = &reloadHandoff{draft: draft, parked: parked, notice: notice, ack: ack}
}

// applyReloadHandoff restores a pending handoff. ack runs in a command,
// after the draft is back in the editor, because it removes a file.
func (m *UI) applyReloadHandoff() tea.Cmd {
	h := m.reloadHandoff
	if h == nil {
		return nil
	}
	m.reloadHandoff = nil
	if h.draft != "" {
		m.textarea.SetValue(h.draft)
		m.textarea.MoveToEnd()
	}
	if len(h.parked) > 0 {
		parked := make(map[string][]agent.QueuedInput, len(h.parked))
		for id, items := range h.parked {
			for _, item := range items {
				parked[id] = append(parked[id], agent.QueuedInput{Text: item.Text, Skills: item.Skills})
			}
		}
		m.queue.RestoreParked(parked)
	}
	cmds := []tea.Cmd{util.ReportInfo(h.notice)}
	if h.ack != nil {
		cmds = append(cmds, func() tea.Msg {
			h.ack()
			return nil
		})
	}
	return tea.Batch(cmds...)
}

// trackSend counts fn as a pending send until it returns. Wrap only leaf
// closures, never a tea.Batch or tea.Sequence, which would report done
// before their children run.
func (m *UI) trackSend(fn func() tea.Msg) tea.Cmd {
	if fn == nil {
		return nil
	}
	m.pendingSends++
	return func() tea.Msg {
		return sendDoneMsg{inner: fn()}
	}
}

// handleSendDone settles a tracked send. A producer's prompt starts its own
// tracked send before the producer is counted done, so the count never
// drops to zero in between.
func (m *UI) handleSendDone(msg sendDoneMsg) tea.Cmd {
	var cmd tea.Cmd
	if send, ok := msg.inner.(sendMessageMsg); ok {
		cmd = m.sendMessage(send.Content, send.Attachments...)
	} else if inner := msg.inner; inner != nil {
		cmd = func() tea.Msg { return inner }
	}
	if m.pendingSends > 0 {
		m.pendingSends--
	}
	return cmd
}

// freezeSend puts a prompt that arrived during a reload back in the editor
// so it is carried over in the draft.
func (m *UI) freezeSend(content string, attachments []message.Attachment) tea.Cmd {
	if content != "" {
		if cur := m.textarea.Value(); cur != "" {
			content = cur + "\n\n" + content
		}
		m.textarea.SetValue(content)
		m.textarea.MoveToEnd()
	}
	for _, a := range attachments {
		m.attachments.Update(a)
	}
	return util.ReportWarn(reloadInProgressMsg)
}

func (m *UI) reloadOperations() *reloadOps {
	if m.reloadOps == nil {
		return defaultReloadOps()
	}
	return m.reloadOps
}

func reportReloadError(prefix string, err error) tea.Cmd {
	return util.CmdHandler(util.InfoMsg{Type: util.InfoTypeError, Msg: prefix + ": " + err.Error()})
}

// refuseReload abandons a reload that hasn't paused the agent, admitting
// background task calls again if it had stopped them.
func (m *UI) refuseReload(cmd tea.Cmd) tea.Cmd {
	m.reloading = false
	m.reloadExe = ""
	if m.reloadReopen != nil {
		m.reloadReopen()
		m.reloadReopen = nil
	}
	return cmd
}

// foregroundTurnRunning reports whether a turn is running. Running
// background task calls alone make the agent busy too, but a reload
// interrupts those instead of waiting for them.
func (m *UI) foregroundTurnRunning() bool {
	if !m.isAgentBusy() {
		return false
	}
	tasks := m.runningBackgroundTasks()
	if len(tasks) == 0 {
		return true
	}
	ws := m.com.Workspace
	if m.hasSession() && ws.AgentIsSessionBusy(m.session.ID) {
		return true
	}
	for _, task := range tasks {
		if ws.AgentIsSessionBusy(task.ParentSessionID) {
			return true
		}
	}
	return false
}

// startReloadInstance begins /reload-instance. It freezes submissions
// first, then checks everything that could lose work before pausing.
func (m *UI) startReloadInstance() tea.Cmd {
	if m.reloading {
		return util.ReportWarn(reloadInProgressMsg)
	}
	m.reloading = true
	switch {
	case m.dialog.ContainsDialog(dialog.PermissionsID):
		return m.refuseReload(util.ReportWarn("Answer the permission prompt before reloading"))
	case m.com.Workspace.ReloadsHost():
		// The host drains its own turns and carries its queue, so neither
		// a running turn nor a send in flight holds the restart up.
		return m.checkClientBinary()
	// A tracked send stays pending for its whole turn, so check for a
	// busy agent first to report the more useful reason.
	case m.foregroundTurnRunning():
		return m.refuseReload(util.ReportWarn("Agent is busy; wait for it or cancel it"))
	case m.pendingSends > 0:
		return m.refuseReload(util.ReportWarn(reloadPendingMsg))
	}
	return tea.Sequence(util.ReportInfo("Checking new anvil binary…"), m.preflightReload())
}

func (m *UI) preflightReload() tea.Cmd {
	ops := m.reloadOperations()
	workDir := m.com.Workspace.WorkingDir()
	var dataDir string
	if cfg := m.com.Config(); cfg != nil && cfg.Options != nil {
		dataDir = cfg.Options.ProjectDirectory
	}
	return func() tea.Msg {
		exe, err := ops.executable()
		if err != nil {
			return reloadPreflightMsg{exeErr: err}
		}
		v, err := ops.preflight(context.Background(), exe, workDir, dataDir)
		return reloadPreflightMsg{exe: exe, version: v, err: err}
	}
}

// checkClientBinary starts a host's restart from an attached window: the
// host checks its new binary, so this only finds out whether the
// window's own binary changed too, which it then re-execs onto.
func (m *UI) checkClientBinary() tea.Cmd {
	ops := m.reloadOperations()
	return func() tea.Msg {
		exe, err := ops.executable()
		if err != nil || !ops.clientChanged(exe) {
			return reloadPreflightMsg{}
		}
		return reloadPreflightMsg{exe: exe}
	}
}

// handleHostReloadChecked confirms a host's restart when it would kill
// shell jobs, or loses attachments the window's own re-exec drops.
func (m *UI) handleHostReloadChecked(msg reloadPreflightMsg) tea.Cmd {
	m.reloadExe = msg.exe
	losses := dialog.ReloadLosses{
		Jobs:        jobLabels(m.com.Workspace.RunningJobs()),
		Attachments: msg.exe != "" && m.attachments.HasContent(),
	}
	if len(losses.Jobs) > 0 || losses.Attachments {
		m.dialog.OpenDialog(dialog.NewReloadConfirm(m.com, "", losses))
		return nil
	}
	return m.confirmReloadInstance()
}

// restartHost asks the host to restart once nothing is left to confirm.
func (m *UI) restartHost() tea.Cmd {
	ws := m.com.Workspace
	return tea.Sequence(util.ReportInfo("Restarting the host…"), func() tea.Msg {
		return hostReloadedMsg{err: ws.HostReload(context.Background())}
	})
}

// handleHostReloaded follows the host's answer: a refusal ends the reload,
// and once the host is restarting the window re-execs only if its own
// binary changed, carrying its draft. A window attached to a window that
// reloads itself can still re-exec onto its own new binary.
func (m *UI) handleHostReloaded(msg hostReloadedMsg) tea.Cmd {
	if !m.reloading {
		return nil
	}
	var wire *api.Error
	selfReloading := errors.As(msg.err, &wire) && wire.Reason == api.ReasonNotImplemented
	if msg.err != nil && !selfReloading {
		reason := msg.err.Error()
		if wire != nil {
			reason = wire.Message
		}
		return m.refuseReload(reportReloadError("Can't restart", errors.New(reason)))
	}
	if m.reloadExe == "" {
		if selfReloading {
			return m.refuseReload(util.ReportInfo("The window this one is attached to reloads itself, and this window's binary hasn't changed"))
		}
		return m.refuseReload(util.ReportInfo(hostRestartingMsg))
	}
	h := reload.Handoff{Draft: m.textarea.Value(), FromVersion: version.Version}
	if m.hasSession() {
		h.SessionID = m.session.ID
	}
	ops := m.reloadOperations()
	return func() tea.Msg {
		path, err := ops.write(ops.handoffDir(), h)
		return reloadHandoffWrittenMsg{path: path, draft: h.Draft, resume: func() {}, err: err}
	}
}

func (m *UI) handleReloadPreflight(msg reloadPreflightMsg) tea.Cmd {
	if !m.reloading {
		return nil
	}
	if m.com.Workspace.ReloadsHost() {
		return m.handleHostReloadChecked(msg)
	}
	switch {
	case msg.exeErr != nil:
		return m.refuseReload(reportReloadError("Can't reload", msg.exeErr))
	case msg.err != nil:
		return m.refuseReload(reportReloadError("New binary failed its check", msg.err))
	}
	m.reloadExe = msg.exe
	jobs := m.com.Workspace.RunningJobs()
	tasks := m.runningBackgroundTasks()
	hasAttachments := m.attachments.HasContent()
	// The agent is idle, so prompts still queued are paused ones; the
	// reload carries them across as parked, which keep their text but not
	// their files.
	queued := m.com.Workspace.AgentQueuedPromptsTotal()
	parkedFiles := parkedAttachmentNames(m.reloadCarried())
	if len(jobs) > 0 || len(tasks) > 0 || hasAttachments || queued > 0 || len(parkedFiles) > 0 {
		m.dialog.OpenDialog(dialog.NewReloadConfirm(m.com, msg.version, dialog.ReloadLosses{
			Jobs: jobLabels(jobs), Tasks: backgroundTaskLabels(tasks, time.Now()), Attachments: hasAttachments,
			Queued: queued, ParkedAttachments: parkedFiles,
		}))
		return nil
	}
	return m.confirmReloadInstance()
}

// parkedAttachmentNames lists the files attached to parked items, which a
// reload drops, in session order.
func parkedAttachmentNames(parked map[string][]agent.QueuedInput) []string {
	var names []string
	for _, id := range slices.Sorted(maps.Keys(parked)) {
		for _, input := range parked[id] {
			for _, a := range input.Attachments {
				names = append(names, a.FileName)
			}
		}
	}
	return names
}

// reloadCarried is what a reload carries across as parked prompts: each
// session's parked items, then its paused queued prompts in run order, so
// a prompt kept by a cancel isn't lost to a reload.
func (m *UI) reloadCarried() map[string][]agent.QueuedInput {
	carried := make(map[string][]agent.QueuedInput)
	for id, items := range m.queue.AllParked() {
		carried[id] = slices.Clone(items)
	}
	for id, items := range m.com.Workspace.AgentQueuedItemsBySession() {
		for _, item := range items {
			carried[id] = append(carried[id], item.Input)
		}
	}
	return carried
}

// handoffParked is the parked items as the reload handoff carries them.
func handoffParked(parked map[string][]agent.QueuedInput) map[string][]reload.ParkedItem {
	if len(parked) == 0 {
		return nil
	}
	out := make(map[string][]reload.ParkedItem, len(parked))
	for id, items := range parked {
		for _, input := range items {
			// An item that was only a file has nothing left to carry.
			if input.Text == "" {
				continue
			}
			out[id] = append(out[id], reload.ParkedItem{Text: input.Text, Skills: input.Skills})
		}
	}
	return out
}

func jobLabels(jobs []shell.JobInfo) []string {
	labels := make([]string, len(jobs))
	for i, j := range jobs {
		labels[i] = j.Description
		if labels[i] == "" {
			labels[i] = j.Command
		}
	}
	return labels
}

// cancelReloadInstance answers No in the confirmation. Nothing has paused
// yet.
func (m *UI) cancelReloadInstance() tea.Cmd {
	m.dialog.CloseDialog(dialog.ReloadConfirmID)
	if !m.reloading {
		return nil
	}
	return m.refuseReload(util.ReportInfo("Reload cancelled"))
}

// confirmReloadInstance interrupts background task calls, then pauses the
// agent, once nothing is left to confirm. The interrupt comes first so the
// pause isn't waiting on their attempts.
func (m *UI) confirmReloadInstance() tea.Cmd {
	m.dialog.CloseDialog(dialog.ReloadConfirmID)
	if !m.reloading {
		return nil
	}
	if m.com.Workspace.ReloadsHost() {
		return m.restartHost()
	}
	// A producer started before the freeze may still be running; its
	// prompt would land in the editor after the draft is saved.
	if m.pendingSends > 0 {
		return m.refuseReload(util.ReportWarn(reloadPendingMsg))
	}
	ws := m.com.Workspace
	pause := func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), reloadInterruptBudget)
		reopen := ws.AgentInterruptBackgroundTasks(ctx)
		cancel()
		resume, err := ws.AgentPause(context.Background(), reloadPauseBudget)
		return reloadPausedMsg{resume: resume, reopen: reopen, err: err}
	}
	return tea.Sequence(util.ReportInfo("Waiting for agent to settle…"), pause)
}

func (m *UI) handleReloadPaused(msg reloadPausedMsg) tea.Cmd {
	m.reloadReopen = msg.reopen
	if msg.err != nil {
		if errors.Is(msg.err, agent.ErrBusy) {
			return m.refuseReload(util.ReportWarn("Agent started a turn; try again when it's idle"))
		}
		return m.refuseReload(util.ReportError(msg.err))
	}
	if !m.reloading || m.pendingSends > 0 {
		msg.resume()
		return m.refuseReload(util.ReportWarn(reloadPendingMsg))
	}

	ws := m.com.Workspace
	h := reload.Handoff{
		Draft:       m.textarea.Value(),
		YoloLevel:   ws.PermissionYoloLevel().String(),
		FromVersion: version.Version,
		Parked:      handoffParked(m.reloadCarried()),
	}
	if m.hasSession() {
		h.SessionID = m.session.ID
	}
	if ws.PermissionBouncerConfigured() {
		h.BouncerMode = string(ws.PermissionBouncerMode())
	}
	ops := m.reloadOperations()
	resume := msg.resume
	return func() tea.Msg {
		path, err := ops.write(ops.handoffDir(), h)
		return reloadHandoffWrittenMsg{path: path, draft: h.Draft, resume: resume, err: err}
	}
}

func (m *UI) handleReloadHandoffWritten(msg reloadHandoffWrittenMsg) tea.Cmd {
	if msg.err != nil {
		msg.resume()
		prefix := "Couldn't save state for reload"
		if m.queue.ParkedCount() > 0 {
			prefix += " (long parked items count towards its size)"
		}
		return m.refuseReload(reportReloadError(prefix, msg.err))
	}
	// A late producer may have put its prompt in the editor while the
	// handoff was being written. A host's turn outlives this window, so a
	// send it waits on doesn't hold the window's re-exec up.
	if (m.pendingSends > 0 && !m.com.Workspace.ReloadsHost()) || m.textarea.Value() != msg.draft {
		msg.resume()
		ops := m.reloadOperations()
		path := msg.path
		return tea.Batch(
			m.refuseReload(util.ReportWarn(reloadPendingMsg)),
			func() tea.Msg {
				if err := reload.Remove(ops.handoffDir(), path); err != nil {
					slog.Warn("Failed to remove abandoned reload handoff", "path", path, "error", err)
				}
				return nil
			},
		)
	}

	req := &ReloadRequest{
		Exe:         m.reloadExe,
		HandoffPath: msg.path,
		Yolo:        m.com.Workspace.PermissionYoloLevel(),
	}
	if m.hasSession() {
		req.SessionID = m.session.ID
	}
	m.reloadRequest = req
	// The session resumes, so the pinned-session settle prompt that guards
	// quitting doesn't apply. The pause stays in place until exit.
	return tea.Quit
}
