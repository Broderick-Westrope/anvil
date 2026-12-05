# Background Task Design Doc

**TL;DR:** Give `task` a `run_in_background` option. A background call returns the subagent's ID at once, the child runs on its own, and its result reaches the parent as a notice that is batched and delivered the way finished shell jobs are, waking the parent if it's idle. This is phase 1 of the main session and orchestrators work, and it's useful on its own in today's single session.

**Problem:** `task` blocks the orchestrator's turn until the subagent returns. While a reviewer or fixer runs for ten minutes, the user can't get an answer to a follow-up: their messages queue behind the turn (`admission.go`), and Esc cancels the subagent along with the turn because the child's context derives from the tool call's (`runSubAgent`, `subagent_call.go`). Shell commands escaped this long ago with `bash run_in_background` and job notices (`internal/jobevents`, `internal/app/job_waker.go`); subagents have no equivalent. Later phases need it too: an orchestrator that blocks on its children can't answer the main session.

**Goal:** The orchestrator can start a subagent in the background and keep talking to the user. The child's result arrives in the parent's context without the parent polling for it, at its next step when the parent is busy or by waking it when idle. Follow-ups from the parent or the user reach a running background child at its next step. A restart or reload never silently loses a child: each one ends with exactly one notice in its parent, a result or an "interrupted" notice saying how to resume it.

**Scope:**
- In:
  - `run_in_background` on `task`, for new subagents and resumes.
  - Child results as a new kind of pending notice, delivered through the same queue, step hook and waker as shell job events.
  - `task` with `resume` on a running subagent delivers the prompt at the child's next step instead of refusing.
  - Wake budget changes so child results get through.
  - Durable state on `subagent_calls`, restart recovery and `/reload-instance` handling.
  - The task row in the parent's transcript showing a background child as running until it finishes.
  - The task tool's instructions.
- Out:
  - Background children in subagents, `anvil run`, or any session that can't be woken (Decisions).
  - A tool for the parent to cancel or list its background children. The human can cancel one from its drill-in view today; add a tool when a parent is seen needing one.
  - Per-session busy checks. While any child runs, the process counts as busy, so model switching and suspend are refused as they are during a foreground `task` today. Phase 2 adds the per-session check.
  - Hosting several top-level sessions, the inbox and the orchestrator panel (phases 2 to 4 in the tooling topic's T43 notes).

**Constraints:**
- No behaviour change for a `task` call without `run_in_background`, apart from resuming a running subagent (Design).
- Several Anvil processes can share the global DB. A child running in another live process must never be marked interrupted; the `anvil_instances` heartbeat and `InstanceLiveWindow` (`internal/jobstore`, `jobLifecycle.recover` in `internal/app/jobs.go`) are the precedent.
- Each child result is delivered to its parent exactly once, across restarts and across processes.
- The migration only adds columns. Existing `subagent_calls` rows read as foreground calls.
- `task lint` and `task test` stay green.

**Design:**

A background call does everything a foreground call does today (identity, `subagent_calls` row, lease, child session, attempts, retries, cost rollup, job hand-off), only in a goroutine that the app owns rather than inside the tool call. The tool returns straight away with the handle and a line saying the result will arrive as a notice.

```mermaid
sequenceDiagram
    participant U as User
    participant P as Parent session
    participant T as task tool
    participant C as Background child
    participant Q as Pending notices
    participant W as Job waker
    P->>T: task(run_in_background=true)
    T->>C: start in app-owned goroutine
    T-->>P: subagent_id, "result arrives as a notice"
    U->>P: follow-up question
    P-->>U: answers while C runs
    C->>Q: result notice (state, output, subagent_id)
    alt parent mid-turn
        Q-->>P: delivered at next step
    else parent idle and on screen
        Q->>W: pending signal
        W->>P: wake turn starting with the notice
    end
```

Lifetime and cancellation. The child's context is detached from the parent's turn and bounded by the app's lifetime, so Esc on the parent cancels only the parent's turn. A background child stops when it finishes, when the human cancels it from its drill-in view (`CancelSubagent`, unchanged), or when Anvil exits or reloads. Shutdown cancels running children, waits briefly for them to record their end, and leaves the rest to restart recovery.

Result notices. When a background call ends, its result becomes a pending notice for the parent session. The notice carries what the foreground tool response carries today, in the same form (output or error, recovered failures, handed-off jobs, injected messages, the `subagent_id` line), so the parent reads a background result exactly as it would a foreground one. It joins the same per-session queue as shell job events, so `deliverJobEvents` at a step boundary, `turn.start` for a wake, the five-per-notice batching and the waker all apply unchanged. The queue grows a second kind of entry; `jobevents.Event` is shaped around shell jobs (`Info shell.JobInfo`, `Tail`, watch generations), so child results need their own fields and format rather than being squeezed into a fake job.

Durable state. `subagent_calls` already has `finished_at`. It gains:

| Column | Meaning |
|---|---|
| `background` | The call ran in the background. |
| `state` | `running`, `completed`, `failed`, `cancelled` or `interrupted`. |
| `instance_id` | The Anvil process running it, for liveness checks. |
| `result` | The rendered notice text, written when the call ends. |
| `notified_at` | When the notice reached the parent's context; null until then. |

The notice is rebuilt from the row on startup when `notified_at` is null, so a crash between a child finishing and its notice landing loses nothing. On startup, a running background row whose instance isn't live becomes `interrupted` with a notice like "Subagent `fixer-3a2f` was interrupted when Anvil exited. Resume it with `task` and `resume=fixer-3a2f`." Foreground rows don't get notices, since their parent's turn died with them.

Follow-ups to a running child. Today `resume` on a running subagent is refused ("Resume it after its current task call returns"). Instead, the prompt is queued on the child's lease and delivered at its next step as an orchestrator message, beside human steers (`deliverSteers` in `turn.go`). The call returns at once, saying the message will be read at the child's next step and its effect shows in the child's result. This applies to any running child, background or not, since a foreground child can only be running while a sibling call from the same step reaches it.

Undelivered messages. A message that reaches a background child after it finished, whether the parent's follow-up or a human steer from the drill-in view, goes to the parent as a notice ("arrived after `fixer-3a2f` finished: ..."), so the parent can resume the child if it still matters. Foreground calls keep handing human steers back to the root input box (`handBackSteers`, `TakeReturnedSteers`), because there the parent is still waiting and the human is the one to re-send.

Wake budget. Two rules in `RunWake` change for wakes that bring a child result: they ignore `maxConsecutiveWakes` (3) and they ignore the suppression a cancel sets. A wake that brings only shell job events keeps both rules. When a shell job wake is refused because of the cap or a cancel, the session shows a visible notice that updates are waiting and will arrive with the user's next message, instead of today's silent refusal. A draft in the composer, or the session not being on screen, still holds every wake back until the user sends or returns, as for shell jobs.

Reload and quit. A running background child makes the process busy, so `/reload-instance` today would refuse with "Agent is busy". When only background children are running (no turn in any session), reload instead asks for confirmation, listing them as it lists running shell jobs (`reload.go`), and interrupted children leave their notices in the new process. The quit dialog warns that running background subagents will be interrupted.

Transcript. The task row of a background call shows the child as running, with its live stats and drill-in, until the child ends, then shows its final state. Running state comes from the child (`SubagentRunning`, which `isViewedSubagentRunning` already checks first), not from the tool call's status, since the tool call finishes immediately.

Tool instructions. `templates/task_tool.md` explains `run_in_background`: use it when the work is long and there's something else to do meanwhile, including talking to the user; results arrive as notices on their own, so don't poll, sleep, or redo the child's work while waiting; send a follow-up to a running child with `resume`. The line "You can't resume a subagent that is still running" goes. OpenCode's subagent tool takes the same line on polling.

**Decisions:**

### Is background a per-call option or the default?

**A per-call option, `run_in_background`, off by default.** A notice only reaches an idle parent by waking it, and wakes are held back whenever the composer has a draft or the session isn't on screen. If every call went to the background, an orchestrator that needs an explorer's map before planning would stop each time the user started typing. The model already makes this call well for `bash`, which uses the same name.

Declined: always in the background, because of the held-back wakes above, and because a turn that needs its results immediately becomes several wake turns, each a new request.

### Where is background available?

**Only in sessions that can be woken: top-level conversational sessions in the interactive app.** Elsewhere, `run_in_background` is ignored and the call runs in the foreground, with the result's first line saying so. A subagent's own turn is awaited by its parent's task call, so if it ended while its background children ran, they'd outlive the call that should report their work; `anvil run` exits after one turn, so nothing would deliver the notice. Phase 2's hosted sessions become wakeable and gain background through this same rule.

Declined: refusing the call with an error, because it costs the model a step to retry the same call without the flag.

### How do notices survive a restart?

**From `subagent_calls`, with the rendered result stored on the row.** The row already exists for every task call and already records `finished_at`, so adding state, result and `notified_at` makes it the record of what the parent has and hasn't been told. Recovery mirrors `jobLifecycle.recover`.

| Option | Pros | Cons | Verdict |
|---|---|---|---|
| State and result on `subagent_calls` | One record per call. Recovery reads one table. | Adds 5 columns. | **Yes** |
| Child results as rows in the job event persistence | Reuses its claim and delete logic. | Its rows are deleted once delivered, and its IDs and fields are shell job shaped. | No |
| Rebuild the result from the child session's messages | No stored text. | Loses recovered failures, handed-off jobs and injected messages, which only exist in the call. | No |

### Why do child results get past the wake cap and a cancel?

**Because each child result is new information the parent asked for, while the cap and the suppression exist to stop chatter.** The cap stops a chatty shell job keeping an unattended agent busy, and the suppression stops jobs restarting work the user just cancelled. Neither applies to a result the parent asked for: without the exemption, an orchestrator that started two reviewers and then got three shell job wakes would never see their reviews until the user typed. A loop of spawn, result, spawn is possible, and it's what an autonomous `/build` is meant to do; Risks covers stopping one.

### Why is a late message given to the parent rather than the human?

**Because with a background child the parent is free and owns the work.** The human may have moved on from the child's view, and the parent can decide whether to resume the child with the message. Foreground calls keep today's hand-back, since there the parent is blocked inside the call.

**Risks and Tradeoffs:**
- Stopping a runaway orchestrator that keeps spawning background children takes Esc on the parent plus a cancel per running child. I'd add a "stop everything" action only after one is seen getting away.
- While any background child runs, model switching and suspend are refused for the whole process. If this gets in the way before phase 2 lands, that's the cue to pull the per-session busy check forward.
- A crash interrupts every child, which has to be resumed by hand from its notice. Children are resumable with full history, so the loss is the work in flight since their last step.
- Background results arrive in the parent's context in full, like foreground results. If parents start drowning in long results across a batch of five, the notice can shorten them with a pointer to the child's session; not before.
- Wrong call if orchestrators rarely choose `run_in_background`, or choose it and then sit waiting for the notice anyway. Either shows up in sessions within a week of use and would argue for changing the instructions before the mechanism.

**Success Criteria:**
- [ ] `task` with `run_in_background=true` in a top-level session returns the `subagent_id` within a second, while the child keeps running, and the task row shows it as running.
- [ ] While a background child runs, a user message to the parent starts a turn straight away and gets an answer.
- [ ] When a background child finishes while the parent is idle and on screen with an empty composer, the parent wakes and its first message holds the child's result, including the `subagent_id` line.
- [ ] When a background child finishes during a parent turn, the result appears at the parent's next step and no extra wake follows.
- [ ] Esc on the parent cancels its turn; the background child keeps running, and its result still wakes the parent.
- [ ] A child result wakes the parent even after three shell job wakes without user input, and after a cancel. A shell job wake refused by either rule shows a visible notice in the session.
- [ ] `task` with `resume` on a running child returns at once, the child's transcript shows the message after its next step, and the child's result reflects it.
- [ ] A follow-up or human steer that arrives after a background child finished appears as a notice in the parent.
- [ ] `run_in_background=true` in a subagent or under `anvil run` runs in the foreground, and the result's first line says so.
- [ ] Killing Anvil mid-child and restarting leaves exactly one "interrupted, resume with `resume=<id>`" notice in the parent, and resuming continues the child with its history.
- [ ] Killing Anvil after a child finished but before its notice was delivered: the notice is delivered after restart, once.
- [ ] With a second Anvil process running a background child on the same DB, starting a third process does not mark that child interrupted.
- [ ] `/reload-instance` with only background children running asks first, then leaves one interrupted notice per child.
- [ ] The quit dialog warns when background subagents are running.
- [ ] A `task` call without `run_in_background` behaves as today, apart from resuming a running child.

**Context Files:**
- `internal/agent/subagent_call.go`: `runSubAgent`, `runTaskAttempts`, the lease, steer hand-back. The background path runs these in a goroutine.
- `internal/agent/subagent_lease.go`: steer queue and cancellation per child; follow-ups join the steers here.
- `internal/agent/task_tool.go` and `templates/task_tool.md`: the tool's parameters, resume refusal and instructions.
- `internal/agent/job_events.go`, `internal/agent/turn.go` (`start`, `prepareStep`, `deliverSteers`): where notices and steers enter a turn.
- `internal/agent/agent.go` (`RunWake`, `refundWake`, `Cancel`): wake cap and suppression.
- `internal/jobevents/`: the pending-notice queue, its persistence and cross-process claim rules.
- `internal/app/job_waker.go`: which sessions can be woken and when.
- `internal/app/jobs.go` (`jobLifecycle.recover`): the restart recovery precedent.
- `internal/db/migrations/20261018000000_add_subagents.sql`: today's `subagent_calls`.
- `internal/ui/model/reload.go`, `internal/ui/model/sidebar.go` (`isViewedSubagentRunning`), `internal/ui/model/subagent_steer.go`, `internal/ui/chat/agent.go`: reload confirm, running state and the task row.
