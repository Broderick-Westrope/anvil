# Background Task Design Doc

**TL;DR:** Give `task` a `run_in_background` option. A background call returns the subagent's ID at once, the child runs on its own, and its result reaches the parent as a notice that is batched and delivered the way finished shell jobs are, waking the parent if it's idle. This is phase 1 of the main session and orchestrators work, and it's useful on its own in today's single session.

**Problem:** `task` blocks the orchestrator's turn until the subagent returns. While a reviewer or fixer runs for ten minutes, the user can't get an answer to a follow-up: their messages queue behind the turn (`admission.go`), and Esc cancels the subagent along with the turn because the child's context derives from the tool call's (`runSubAgent`, `subagent_call.go`). Shell commands escaped this with `bash run_in_background` and job notices (`internal/jobevents`, `internal/app/job_waker.go`); subagents have no equivalent. Later phases need it too: an orchestrator that blocks on its children can't answer the main session.

**Goal:** The orchestrator can start a subagent in the background and keep talking to the user. The child's result arrives in the parent's context without the parent polling for it, at its next step when the parent is busy or by waking it when idle. Follow-ups from the parent reach a running child at its next step. A crash, quit or reload never silently loses a child: each one ends with exactly one notice in its parent, a result or an "interrupted" notice saying how to resume it.

**Scope:**
- In:
  - `run_in_background` on `task`, for new subagents and resumes.
  - Child results as a new kind of pending notice, delivered through the same queue, step hook and waker as shell job events.
  - `task` with `resume` on a running subagent delivers the prompt at the child's next step instead of refusing.
  - Wake rules for child results.
  - A registry of running background calls, durable state on `subagent_calls`, restart recovery, and quit, reload and session-delete handling.
  - Running children listed in the parent's compaction summary.
  - The task row in the parent's transcript showing a background child's real state.
  - The task tool's instructions.
- Out:
  - Background children in subagents, `anvil run`, or any session that can't be woken (Decisions).
  - A tool for the parent to cancel or list its background children. The human can cancel one from its drill-in view today; add a tool when a parent is seen needing one.
  - Per-session busy checks. Phase 2 adds them; until then a running background child blocks model switching and suspend for the whole process (Design).
  - A visible notice when a shell job wake is refused. Useful, but not needed for this feature, and today's single refusal error can't tell the reasons apart.
  - Hosting several top-level sessions, the inbox and the orchestrator panel (phases 2 to 4 in the tooling topic's T43 notes).

**Constraints:**
- No behaviour change for a `task` call without `run_in_background`, apart from resuming a running subagent (Design).
- Several Anvil processes can share the global DB. A process never marks interrupted, or delivers the result of, a child that another live process is running. The `anvil_instances` heartbeat, `InstanceLiveWindow` and both branches of `jobLifecycle.recover` (stale heartbeat, and instance row gone) in `internal/app/jobs.go` are the precedent.
- Each child result reaches its parent's context exactly once, across restarts and across processes.
- The migration only adds columns. Existing `subagent_calls` rows read as finished foreground calls.
- `task lint` and `task test` stay green.

**Design:**

A background call splits today's `runSubAgent` in two. Before the tool returns, it does everything that must exist for the child to be found again: it acquires the lease (its cancel bound to an app-lifetime context, not the tool call's), creates the child session, stores the subagent identity (`CreateSubagent`, which assigns the handle), writes the `subagent_calls` row as `background=1, state=running` with this process's `instance_id`, and registers the call. A failure in this half is an ordinary tool error. The rest (`runTaskAttempts`, cost rollup, job hand-off, `finalise`, recording the end, releasing the lease) runs in a goroutine that owns the lease from then on. The tool returns the handle and a line saying the result will arrive as a notice.

```mermaid
sequenceDiagram
    participant U as User
    participant P as Parent session
    participant T as task tool
    participant C as Background child
    participant Q as Pending notices
    participant W as Job waker
    P->>T: task(run_in_background=true)
    T->>T: lease, child session, identity, subagent_calls row
    T->>C: start in app-owned goroutine
    T-->>P: subagent_id, "result arrives as a notice"
    U->>P: follow-up question
    P-->>U: answers while C runs
    C->>Q: result notice (state, output, subagent_id)
    alt parent mid-turn with another step to run
        Q-->>P: delivered at next step
    else parent idle and on screen
        Q->>W: pending signal
        W->>P: wake turn starting with the notice
    end
```

Background registry. The coordinator keeps a registry of running background calls (call ID, child and parent session, handle, description, agent type, start time), with each entry added before the tool returns and removed by its goroutine at the end. Admission-based busy checks only see a child while one of its attempts runs, not during retry backoff or between attempts, so everything that must not miss a running child reads the registry:

| Consumer | With a background child running |
|---|---|
| Model switch, reasoning effort, suspend | Refused, as during a foreground `task` today, since switching models rebuilds the subagents. |
| `/reload-instance`, quit | Ask first, then interrupt (below). |
| Deleting the parent session | Refused, naming the running children. |
| herdr status and the progress bar | Working. They read admission today, which counts a child only while an attempt runs, so they'd flicker during backoff; the registry keeps them steady, and the work isn't done until the children are. |

Result notices. When a background call ends, its result becomes a pending notice for the parent. The notice carries what the foreground tool response carries today, in the same form (output or error, recovered failures, handed-off jobs, injected messages, the `subagent_id` line), plus the child's description and agent type so it reads correctly on whichever branch is current. It joins the same per-session queue as shell job events, so the step hook in `prepareStep`, `turn.start` for a wake, the five-per-notice batching and the waker all apply. `jobevents.Event` is shaped around shell jobs (`Info shell.JobInfo`, `Tail`, watch generations), so child results get their own entry kind and format rather than posing as a job. Two ordering rules: child results are claimed ahead of shell job events, and a child's result is enqueued before its shell jobs are handed to the parent (today the hand-off runs in the `inChildSession` defer), so a handed job's notice never arrives before the result that introduces it.

Durable state and exactly-once delivery. `subagent_calls` already has `finished_at`, and its `session_id` is the child session (the parent comes from `subagents.parent_session_id`). It gains:

| Column | Meaning |
|---|---|
| `background` | The call ran in the background. Foreground rows leave the other new columns empty. |
| `state` | `running`, `completed`, `failed`, `cancelled` or `interrupted`. |
| `instance_id` | The Anvil process running it. |
| `result` | The rendered notice text, written when the call ends. |
| `notified_at` | When the notice reached the parent; null until then. |

The process running a child holds its notice in memory and delivers it. Delivery inserts the notice message and runs `UPDATE subagent_calls SET notified_at = ? WHERE id IN (...) AND notified_at IS NULL` in one transaction, and only the rows that update go into the message, so two processes racing for the same row can't both deliver it. On startup and on every heartbeat tick, a process adopts background rows whose instance is dead (stale heartbeat or no instance row, the two `recover` branches): a `running` row becomes `interrupted`, its unrolled cost is rolled up to the parent (`RollUpChildCost`), and its notice ("Subagent `fixer-3a2f` was interrupted when Anvil exited. Resume it with `task` and `resume=fixer-3a2f`.") is queued; a finished row with null `notified_at` has its stored notice queued. Rows of live instances are never adopted. Running recovery on each tick covers a restart within `InstanceLiveWindow` (90s) of a crash, when the dead process still looks live at startup; its children's notices then arrive once its heartbeat goes stale.

Quit and reload. Both ask first when the registry isn't empty, listing the children as reload lists running shell jobs (`reload.go`). On confirm, each registered call's context is cancelled with a dedicated cause (`errAnvilExiting`), and Anvil waits up to a few seconds for each to record `state=interrupted` and its notice before pausing admission or exiting; `tc.failure` maps that cause to the interrupted text. Without this, shutdown's `CancelAll` reaches only admission owners, and an attempt it kills reads as `failed` with "context canceled". A child that doesn't record its end in time is left `running` for restart recovery. `App.Shutdown` runs the same sequence before `CancelAll`.

Follow-ups to a running child. Today `resume` on a running subagent is refused ("Resume it after its current task call returns"). Instead, the prompt is queued on the child's lease as a new injection kind (`InjectionKindFollowUp`, source orchestrator) and delivered at the child's next step through `deliverSteers`. The call returns at once, saying the message will be read at the child's next step and its effect will show in the child's result. Every place steers are handled treats the new kind explicitly: a failed attempt restores follow-ups along with human steers (today only `humanSteers` are restored), the result's injection summary lists them (today it skips orchestrator injections), `handBackSteers` and the drill-in's pending list leave them out, and a follow-up still undelivered when the call ends is listed in the child's result as not delivered. A `resume` that reaches a lease already finalising waits for the release and then runs as an ordinary resume. This applies to any running child, background or not; a foreground child can only be reached this way by a sibling call from the same step.

Human steers to a background child are unchanged: one sent after the call ended is refused at once ("Message not sent"), and one still pending when it ends goes back to the parent's composer through `handBackSteers`, which for a background child is the free input box the human was going to use anyway. A handed-back draft holds wakes, so the child's result arrives with the human's next message.

Wake rules. A wake check asks the store whether a completed or failed child result is pending. If so, the wake ignores `maxConsecutiveWakes` (3) and the suppression a cancel sets, and doesn't count toward the cap. Results of children the human cancelled, and interrupted notices, follow the shell job rules: they count toward the cap, respect suppression and never wake a parent after a restart, so they arrive with the user's next message. That keeps Esc plus cancelling the children a reliable way to stop a run, and stops a reload from resuming every child at full cost on its own. A draft in the composer, or the session not being on screen, holds every wake back, as for shell jobs.

Compaction. Running background children are appended to the parent's compaction summary deterministically, as running shell jobs are (`job_handoff.go`): handle, description and running time, so a compacted parent knows what it launched and expects their notices.

Transcript. The task row of a background call shows the child's real state, not the tool call's: running with live stats and drill-in while `SubagentRunning` is true, otherwise the `state` and `finished_at` from its `subagent_calls` row (loaded by call ID), which also covers a session reopened after a restart. The elapsed timer stops at `finished_at`, not when the tool result arrives. A follow-up call's row shows the message as queued for the child. A permission prompt raised by a background child names the child's handle, since the human may be talking to the parent when it opens.

Tool instructions. `templates/task_tool.md` explains `run_in_background`: use it when the work is long and there's something else to do meanwhile, including talking to the user; results arrive as notices on their own, so don't poll, sleep or redo the child's work while waiting; send a follow-up to a running child with `resume`. The line "You can't resume a subagent that is still running" goes. OpenCode's subagent tool takes the same line on polling.

**Decisions:**

### Is background a per-call option or the default?

**A per-call option, `run_in_background`, off by default.** A notice only reaches an idle parent by waking it, and wakes are held back whenever the composer has a draft or the session isn't on screen. If every call went to the background, an orchestrator that needs an explorer's map before planning would stall each time the user started typing. The model already makes this call for `bash`, which uses the same name.

Declined: always in the background, because of the held-back wakes, and because a turn that needs its results immediately becomes several wake turns, each a new request.

### Where is background available?

**Only in sessions that can be woken: top-level sessions (`Session.Conversational()`) in a process whose job waker is enabled and whose job persistence exists.** The waker is enabled only by the interactive TUI (`EnableJobWake`, and only when `WakeOnJobEvent` is on), and without job persistence there's no `instance_id` for recovery. Elsewhere, `run_in_background` is ignored and the call runs in the foreground, with the result's first line saying so. A subagent's own turn is awaited by its parent's task call, so background children would outlive the call that should report their work; `anvil run` exits after one turn, so nothing would deliver the notice. Phase 2's hosted sessions become wakeable and gain background through this same rule.

Declined: refusing the call with an error, because it costs the model a step to retry the same call without the flag.

### How are notices made durable and delivered once?

**State and the rendered result on `subagent_calls`, delivered with a conditional update in the same transaction as the notice message.** The row already exists for every task call, so it becomes the record of what the parent has been told; the conditional update arbitrates between processes without a separate claim protocol.

| Option | Pros | Cons | Verdict |
|---|---|---|---|
| State and result on `subagent_calls`, conditional `notified_at` update | One record per call. Exactly-once comes from one statement. | Adds 5 columns. | **Yes** |
| Child results as rows in the job event persistence | Reuses its claim and release logic. | Its rows are deleted once delivered, and its IDs and fields are shell job shaped (`addLocked` only persists IDs `jobstore.ParseID` accepts). | No |
| Rebuild the result from the child session's messages | No stored text. | Loses recovered failures, handed-off jobs and injected messages, which only exist in the call. | No |

### Which child results get past the wake cap and a cancel?

**Completed and failed results only.** The cap stops a chatty shell job keeping an unattended agent busy, and the suppression stops background work restarting what the user just cancelled. A finished result the parent asked for is neither: without the exemption, an orchestrator that started two reviewers and then got three shell job wakes would never see their reviews until the user typed. A child the human cancelled, or one interrupted by an exit, is exactly the case the suppression exists for, so those results wait for the user.

### Where does an undelivered message go?

**Human steers keep today's hand-back to the composer; undelivered follow-ups are listed in the child's result.** The T43 notes proposed sending late messages to the parent as notices, but the case barely exists: a steer sent after a call ends is refused at once by `SteerSubagent`, and only steers still pending at `finalise` are handed back, into a composer the human is free to use while the parent waits. A separate notice kind would add plumbing for that sliver.

**Risks and Tradeoffs:**
- While any background child runs, model switching and suspend are refused for the whole process. If this gets in the way before phase 2 lands, that's the cue to pull the per-session busy check forward.
- Stopping a runaway orchestrator takes Esc on the parent plus a cancel per running child. I'd add a "stop everything" action only after one is seen getting away.
- After a crash, children are resumed by hand from their notices, and a restart within 90s delays those notices until the dead process's heartbeat goes stale. Children keep their full history, so the loss is the work since their last step.
- Background results arrive in full, like foreground results. If parents start drowning in long results across a batch of five, the notice can shorten them with a pointer to the child's session; not before.
- Wrong call if orchestrators rarely choose `run_in_background`, or choose it and then sit waiting for the notice anyway. Either shows up in sessions within a week of use and argues for changing the instructions before the mechanism.

**Success Criteria:**
- [ ] `task` with `run_in_background=true` in a top-level session returns the `subagent_id` within a second, while the child keeps running and its task row shows it running.
- [ ] While a background child runs, a user message to the parent starts a turn straight away and gets an answer.
- [ ] When a background child finishes while the parent is idle and on screen with an empty composer, the parent wakes and its first message holds the child's result, including the `subagent_id` line.
- [ ] When a background child finishes during a parent turn, the result is delivered in that turn if another step runs, otherwise by one wake.
- [ ] Esc on the parent cancels its turn; the background child keeps running, and its result still wakes the parent.
- [ ] A completed child result wakes the parent after three shell job wakes without user input, and after a cancel. A result of a child the human cancelled does not wake it and arrives with the next user message.
- [ ] `task` with `resume` on a running child returns at once, the child's transcript shows the message after its next step, and the child's result lists it.
- [ ] `run_in_background=true` in a subagent or under `anvil run` runs in the foreground, and the result's first line says so.
- [ ] Killing Anvil mid-child and restarting leaves exactly one "interrupted, resume with `resume=<id>`" notice in the parent, including when the restart comes within 90s, and resuming continues the child with its history.
- [ ] Killing Anvil after a child finished but before its notice was delivered: the notice is delivered after restart, once.
- [ ] With process A running a background child on a shared DB, starting process B neither marks it interrupted nor delivers its result; A delivers it once.
- [ ] Quit and `/reload-instance` with a background child running, including one in retry backoff, ask first, then leave one interrupted notice per child (not a failure).
- [ ] Deleting a parent session with a running background child is refused.
- [ ] After the parent auto-compacts, its summary lists its running background children.
- [ ] Reopening a session after a restart shows each background task row's final state from `subagent_calls`.
- [ ] A `task` call without `run_in_background` behaves as today, apart from resuming a running child.

**Context Files:**
- `internal/agent/subagent_call.go`: `runSubAgent`, `inChildSession`, `recordTaskCall`, `runTaskAttempts`, `tc.failure`, `injectionSummary`, `handBackSteers`. The split into sync and background halves happens here.
- `internal/agent/subagent_lease.go`: per-child steer queue, finalising and cancellation; follow-ups join the steers here.
- `internal/agent/task_tool.go` and `templates/task_tool.md`: the tool's parameters, resume refusal and instructions.
- `internal/agent/job_events.go`, `internal/agent/turn.go` (`start`, `prepareStep`, `deliverSteers`): where notices and steers enter a turn.
- `internal/agent/agent.go` (`RunWake`, `refundWake`, `Cancel`) and `internal/agent/job_handoff.go`: wake cap, suppression, and the compaction summary of running jobs.
- `internal/jobevents/`: the pending-notice queue, its claim order and persistence.
- `internal/app/job_waker.go`, `internal/app/app.go` (`EnableJobWake`, `Shutdown`): which sessions can be woken, and the shutdown order.
- `internal/app/jobs.go` (`jobLifecycle.recover`, heartbeat): the recovery precedent.
- `internal/db/migrations/20261018000000_add_subagents.sql`: today's `subagent_calls` and `subagents`.
- `internal/ui/model/reload.go`, `internal/ui/model/sidebar.go` (`isViewedSubagentRunning`), `internal/ui/model/subagent_steer.go`, `internal/ui/chat/agent.go`, `internal/ui/dialog/sessions.go`: reload and quit confirmation, running state, the task row and session deletion.
