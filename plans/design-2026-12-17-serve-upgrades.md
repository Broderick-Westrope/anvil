# Upgrading a Serving Anvil Design Doc

**TL;DR:** Once one process serves every session, installing a new Anvil restarts all of them at once, so a restart has to stop work cleanly and pick it back up on its own. The restart is a better `/reload-instance`: stop admitting work, let each running turn end after its current step with a distinct `restarting` outcome, carry the queue and the process's identity across the exec, then resume every stopped turn in the new process. That part is worth building now, because the chief window already holds its leads in one process. Detecting a new binary and choosing when to restart belong to the daemon and wait for its ADR; until then Brodie restarts when he chooses, and clients tell him an update is waiting.

**Problem:** Today each Anvil window is its own process and upgrades on its own: `/reload-instance` asks first, refuses unless the window settles within 2 seconds ("Agent started a turn; try again when it's idle", `internal/ui/model/reload.go`), interrupts background task calls, carries the draft and parked prompts in a 64 KB handoff file, and re-execs. A chief window already holds every lead, and `anvil serve` (`plans/completed/design-2026-12-16-serve-contract.md`) will hold every session, so "settled" may never happen and an interrupt costs a lot: each background task call is marked interrupted and the chief must resume it by hand (`interruptedText`, `internal/agent/subagent_background.go`), queued prompts with attachments are dropped by the handoff's size cap, and the chief lease is released for the length of the exec.

**Goal:** Restarting a busy instance loses no queued prompt, leaves no stopped turn without an automatic resume, and keeps the chief lease. Brodie can restart whenever he chooses without checking what is running first, and the daemon can later restart on its own using the same mechanism.

**Scope:**
- In (now, as `/reload-instance`): the drain, the `restarting` stop, carrying identity, lease and queue across the exec, resuming, shell jobs at restart, and what clients see.
- In (daemon, recorded here so the daemon ADR starts from it): detecting a new binary, when to restart, crash loops, and client upgrades.
- Out:
  - Surviving a crash. Planned restarts only; crash recovery stays `anvil session recover` and background call adoption.
  - Shell jobs that survive a restart. A job is an interpreter goroutine inside Anvil (`internal/shell/background.go`), so surviving means moving the interpreter out of process, its own project.
  - One worker process per session (see Decisions).

**Constraints:** One maintainer; Anvil is installed from `main` several times a day. Old binaries may run against the same DB, so DB changes stay additive (ADR 0013) and task call rows keep their existing states. The chief lease must stay exclusive (ADR 0012).

**Design:**

```mermaid
sequenceDiagram
    participant B as Brodie or the daemon
    participant O as Old process
    participant N as New process (same pid)
    B->>O: restart
    O->>O: preflight new binary (refuse if it fails)
    O->>O: stop admitting, kill shell jobs, ask turns to stop after their step
    O->>O: turns end as restarting, write markers and carried prompts
    O->>N: exec, passing instance ID and the lease fd
    N->>N: take over the old instance's task call rows
    N->>N: restore carried prompts, resume each marker
    N-->>B: clients reconnect to a new epoch
```

1. **Check first, tear down after.** The restart runs the new binary's preflight (`reload.Preflight`) and hashes it before touching anything. If preflight fails, nothing stops and the failure is shown. The exec uses the binary that was checked: if the file's hash changes during the drain, the restart re-checks it before exec, and if that check fails the old process resumes its own markers and carried prompts in place, through the same code as a resume after exec, and stays up. Every step that can fail happens before teardown, so there is no "exec failed, keep serving" path: a failed exec ends the process, as today.
2. **Set one drain flag on admission.** While it is set, `admitLocked` and `startable` queue new top-level submissions instead of starting them, so a prompt sent during the drain by any client lands in the queue that gets carried (point 7), including on a session created during the drain. `Pause` would block those callers before they enqueue, and the exec would drop them. Wakes aren't claimed while the flag is set; their notices stay in the job events store under the instance ID and wake the session after the restart.
   - Child sessions aren't held: a task call's child run is an awaited submission in its child session, and holding it would block the step its parent is waiting on until the deadline. Instead, a `task` call made while the flag is set is deferred (point 4), and children already running stop after their step like any turn.
3. **Stop turns after their current step.** Every running turn, top-level or task call, reads the drain flag in a `StopWhen` condition (the pattern `persistFailure` and `contextNearlyFull` use in `internal/agent/turn.go`), so the turn finishes the model call and tool calls in flight and then ends instead of starting another step. Not `PrepareStep`, which claims notices, delivers steers and creates the assistant message before a step, and fails the turn if it returns an error.
   - The condition fires only when the turn would otherwise have continued: its last step ended on tool calls, each of which either returned a result that isn't a stop-turn result or was deferred (point 4). A step that has any deferred call writes a marker even when a sibling's stop-turn result ends the turn, so the deferred call is still answered (point 4). A turn whose model just finished is left to finish normally, so a resume never tells a finished turn to "continue".
   - Fantasy returns a normal result when a `StopWhen` condition fires, so the turn remembers that the restart stopped it (as `shouldSummarize` does) and ends with a sentinel, `ErrRestarting`. It is neither success nor failure, and every end-of-run path excludes it: `reportFailure` and `reportUnwatched`, the queue pause after a failed user turn, `backgroundState` and the task call's response, `finishInBackground` (which must not end the call row or complete the child result), the "agent finished" notification and the retitle.
   - A foreground task call whose child is stopped this way is deferred too: the parent's `task` call gets no result, and the parent's turn stops after that step. Its resume first resumes the child (through the existing `resumeSubagent`), writes the child's result as the parent's `task` result, then continues the parent. This works at every depth: only top-level sessions can run task calls in the background (`task_tool.go`), so a lead's coder or reviewer can't be moved to the background mid-flight.
   - A stopped background call's row stays `running`, so old binaries see no new state and nothing delivers a partial result.
   - Compaction is one long model call with no step boundary, and its follow-on run would be lost if cancelled. A running compaction gets its own cap of 5 minutes, which extends the drain past its 2-minute deadline for that turn only. A turn that would start compacting as it stops records that in its marker instead, and its resume compacts first.
   - A tool call waiting on a permission prompt is deferred: the prompt is withdrawn from clients and asked again after the restart.
   - The drain deadline is 2 minutes. Turns still mid-step then are cancelled with a restart-specific reason (not "user cancelled", which tells the model the user stopped it), and their marker records that the last step didn't finish. A foreground child cancelled this way writes a marker but isn't resumed on its own; its parent's `task` call is deferred (point 4), as for a child that stopped after its step.
4. **Deferred tool calls.** A tool call the drain catches before it runs, or whose run the drain stops partway in a way that can resume, gets no stored result and is recorded in its turn's resume marker instead: a `task` call made during the drain, a `task` call whose foreground child was stopped (or cancelled at the deadline), and a tool call waiting on a permission prompt. The model never sees an error or a "call it again": to it, the call was slow.
   - **Mechanism.** Fantasy produces a result for every tool call and calls `OnToolResult` with it, so a deferred call returns a marker response that `onToolResult` (`turn.go`) doesn't persist. The `StopWhen` condition fires after that step, before any further provider call, so no provider ever sees the marker response. Tool results are separate tool-role messages that the history builder pairs with their calls wherever they sit, so writing them later is safe.
   - **Where it is caught.** A new call (`task` during the drain) is deferred by a wrapper above `hookedTool`, before PreToolUse hooks run, so its hooks run once, at resume. A call waiting on a prompt is deferred from inside the tool: `permissions.Request` gains a third outcome, `ErrDeferred`, which the prompt returns when the drain withdraws it; each of the nine tool call sites that ask for permission passes it up unwrapped (an audit of those sites is part of the work), and the wrapper turns it into the deferred response. Such a call has passed its hooks, so its record keeps the input the hooks produced and the context text and metadata `finishResponse` adds to the result.
   - **Running them on resume.** The resume runs as the session's admitted owner, ahead of its queue, so nothing (a restored prompt, a killed job's notice) lands in the session before the deferred results. Deferred calls run under fantasy's own rule: parallel tools (such as `task`) concurrently, up to 5, others in order; results are written in call order. Each kind:
     - A new `task` call starts its child as usual.
     - A stopped `task` call continues its existing call row with a `harness` continue message, through the same "continue the existing call row" entry point background calls use (point 8), not `resumeSubagent`, whose call ID would collide with the existing row and which would send the original prompt again. Its result is rebuilt from the child session's replies since the call started, since the replies held in memory are lost across the exec.
     - A call that was waiting on a prompt reruns below the hooks (`hookedTool`'s inner tool) with the input the hooks produced. The tool raises its prompt again, recomputing what it shows (an edit's diff is rebuilt from the file as it is then).
   - **Writing results.** Results are written with `CreateAtLeaf` under their original tool call IDs, chained: the first against the leaf recorded in the marker, each later one against the result before it. If the leaf moved (Brodie navigated away during a long call), the marker is dropped, the resume ends without a `harness` continue, and the call keeps the synthetic "interrupted" result the history builder supplies for unanswered calls. Otherwise the turn continues with its `harness` injection, unless a sibling call in the same step returned a stop-turn result (a real denial or hook halt) or the re-asked prompt was denied: then the turn ends there, as it does today after a denial.
   - **Meanwhile.** Until the resume writes them, a deferred call shows in the TUI and `anvil session show` as "waiting for restart", not as a running tool. A crash in that window leaves the calls unanswered, as a crash mid-tool does today, and the marker resumes them when its rightful process restarts (point 9).
5. **Shell jobs are killed at the start of the drain.** Waiting doesn't help: the jobs worth worrying about are dev servers and watchers, which never end on their own. Each job is killed as `/reload-instance` kills them today (SIGINT to its process group, SIGKILL after 2 seconds) and its session's agent gets the job-ended notice with reason `restart`. The restart prompt lists the jobs it will kill before Brodie confirms.
6. **Resume markers.** Each stopped turn writes a row. A foreground task call's child writes one too, holding its own deferred calls, but isn't resumed on its own: its parent's deferred `task` call resumes it, which runs the child's deferred calls first and then continues it, recursively, so a foreground chain several levels deep loses nothing. A row holds: the instance ID with its pid and start token, the session, the turn ID, the assistant message ID and the leaf at the stop, the call ID for a task call, whether its last step finished, whether it was due to compact, its deferred tool calls (tool call ID, tool name, input, and for a prompt whether its hooks have run), and the run's settings a resume must rebuild (agent type, model, and the run flags `wake`, `harnessPrompt`, `userTurn`, `unwatched`, `continuesUserTurn`). Each marker also counts resume attempts.
7. **Carried prompts.** At drain, with the flag set, the server writes each session's queued user prompts, with attachments, to a table keyed by the instance ID (with pid and start token), outside admission's lock. Undelivered steers that a stopping subagent would hand back to the human (`handBackSteers`, today held only in memory) are carried the same way and returned after the restart. This replaces the handoff file's `Parked` list and its size cap. Other queued work (awaited calls, follow-on runs, wakes) is code and channels, not data; it is either re-created by the resumes or recovered the way it is after any restart today.
8. **Keep identity and the lease across exec.** The old process passes its instance ID and the chief lease's file descriptor to the new process in the environment. Reload execs with `syscall.Exec`, and an flock belongs to the open file, which survives exec, so the lease never drops. Guards:
   - The old process skips `releaseChief` (its `LOCK_UN` would drop the inherited lock too) and clears close-on-exec on the lease fd last, after shutdown, so no child forked during teardown inherits it.
   - The new process first checks the fd (its inode matches the lock file, and `LOCK_EX|LOCK_NB` succeeds on it), then sets close-on-exec again and unsets the environment variables before anything spawns, so no shell job or child `anvil` inherits the lease.
   - On Windows, which doesn't exec, reload keeps today's release and re-take.
   The new process registers under the old instance ID, so job events stored under it carry over. Adoption alone won't spare the stopped calls: a row of this instance that the in-memory registry doesn't hold counts as an orphan (`AdoptBackgroundCalls`), and adoption runs as soon as job wakes are enabled. So adoption skips any row with a resume marker, and the resume continues the existing call row instead of creating a `kind=resume` row (a small new entry point beside `runSubAgentInBackground`).
9. **Resume.** The new process resumes each marker except a foreground child's (its parent resumes it) as a new run from the DB, running its deferred calls first (point 4), and restores each session's carried prompts behind it, so they run after the resumed turn. Each resume runs with the context its tools expect: session, assistant message ID and admission owner. Markers and carried prompts are judged alive or dead by their pid and start token with `InstanceDead`, as task call rows are; exec keeps both, so they look alive across the restart, and the restart path skips deleting the instance's `anvil_instances` row. When their instance is dead (a failed exec, a new binary that crashes on start), they are restored by the right process, never just the first one:
   - chief and lead markers only by the next `anvil --chief`, the same rule adoption applies to the chief's calls;
   - other markers and carried prompts only by a process that opens their session, since a resumed turn's tools run in its process's working directory; until then they wait for `anvil --session <id>`.
   Before resuming a task call marker, the process checks its call row is still `running` and drops the marker if not, since an old binary that doesn't know about markers may already have marked the call interrupted and sent the usual "resume it" notice. a top-level turn continues with a `harness` injection ("Anvil restarted for an update; continue where you left off"), and a task call resumes in its child session the same way, as its own background call. A resume is a new turn with a new turn ID, and its `turn.started` names the turn it resumes (`resumes: <turn id>`), so a client waiting on the old ID knows to follow it. The drained turn already emitted `turn.finished {outcome: restarting}` (field named in `plans/completed/design-2026-12-17-serve-contract-v1.md` §11). A marker is deleted when its resume is admitted. A marker whose resume has been attempted 3 times is dropped and its session gets a notice, so a crash on resume can't loop.
10. **Clients.** When the connection drops, a client shows "Anvil is restarting" and reconnects with backoff; on reconnect it sees a new epoch, resyncs from a snapshot and re-sends presence. Drafts live in the client. An attached client that finds a new `build_id` re-execs itself, with its draft carried in its own handoff, when its own binary on disk has changed too, so clients follow installs without looping on a worktree build attached with `--attach-any`. There is no serving of older protocol versions.
11. **Now versus the daemon.** Points 1 to 10 make `/reload-instance` work in a busy chief window, and they are the daemon's restart. What the daemon adds, for its ADR:
    - **Detect** a new binary by its `build_id` hash, polled, acting only when two polls agree (an install that copies in place can be read half written). The hash is checked again before exec (point 1).
    - **When:** at once if the instance is quiet, meaning no running turn and no pending prompt; running shell jobs don't block it, but they are listed. Otherwise clients show "update ready, N jobs will die" and Brodie restarts when it suits him. No automatic deadline until staleness is felt.
    - **Supervision:** a daemon needs something to restart it if the new binary crashes after exec (launchd or the first client to find no server), which point 9's attempt count makes safe.
12. **Dev builds** run their own instance with their own `ANVIL_GLOBAL_DATA` (the sandbox `scripts/tui-test.sh` sets up), so iterating on Anvil never restarts Brodie's sessions. Installing to the real path is the only thing that updates them.

**Decisions:**

| Option | For | Against | Verdict |
|---|---|---|---|
| Stop after the current step, carry state across exec, resume | Bounded; reuses `StopWhen`, harness resumes, adoption and reload's exec | Each resume costs a model call; foreground task calls need the switch to background | **Chosen** |
| Wait until the whole instance is idle | No resume logic | Watchers, dev servers and leads mean it is never idle | Declined; quiet restarts stay first choice for the daemon |
| One worker process per session behind a front process | Sessions upgrade on their own, as today | Gives up the memory saving; the front process owns the sequencer and routes every call | Declined for now; the opaque cursor keeps it possible |
| Two servers sharing the DB, moving sessions across | No pause | Session migration, two journals, two leases | Declined |
| Hot code reload | No restart | Go plugins are fragile and Unix-only | Declined |

- **Persist the queue once, at drain, not on every change:** writing under admission's lock on a shared single-connection SQLite with a 30-second busy timeout could stall every session, and continuous persistence only pays for crash survival, which is out of scope.
- **Keep task call rows `running` across the restart, and have adoption skip rows with a marker:** a new row state would be delivered as a finished result by old binaries; a marker is a separate table they never read.
- **One drain flag rather than per-session holds or `Pause`:** the flag covers sessions created during the drain and lets running children finish their step; per-session holds would deadlock task calls, and `Pause` blocks callers outside the queue.
- **Stranded markers restored only by their rightful process:** a resumed turn runs tools in its process's working directory, so the chief's work resumes only in a chief and a session's only where that session is opened.
- **Resume foreground children through their parent rather than converting them to background calls:** only top-level sessions can run background calls, and the parent's resume reuses `resumeSubagent`.
- **Defer tool calls rather than refuse them with "call it again":** a refusal leaves an error in the transcript, costs a model call and relies on the model retrying; a deferred call costs only a field in the marker and a step at resume that runs tools before the turn continues.
- **Pass the lease fd rather than release and re-take it:** with the server holding everything, losing the re-take race stops every session, not one window.
- **Kill jobs at once rather than wait:** the jobs that matter never finish; waiting only delays the restart.
- **No automatic deadline for now:** with watchers, dev servers and long-pending prompts, a deadline would turn most installs into forced restarts at times Brodie didn't choose. Add one only when a stale instance is actually felt.
- **Clients re-exec on a new build rather than the server serving older protocols:** installs come from `main` several times a day, so "one release of compatibility" would mean nothing, while a client restart is free.

**Risks and Tradeoffs:**
- A resumed turn pays for one extra model call and may redo reasoning. If resumes visibly derail turns, lengthen the drain deadline first.
- A tool call longer than the drain deadline is cancelled; its turn resumes knowing the last step didn't finish.
- Killing shell jobs is the most disruptive part, and only an out-of-process interpreter removes it.
- An unserved window with the same session open keeps its own queue; carried prompts belong to the process that queued them, so the restart only restores its own.
- Takeover by instance ID means a process from before the restart and its replacement share an identity in `anvil_instances`; anything else that keys on instance ID must treat the exec as continuity.

**Success Criteria:**
- [ ] `/reload-instance` in a window with a streaming turn no longer refuses: the turn stops after its current step, the window restarts, and the turn continues after a `harness` injection with no lost or duplicated tool call.
- [ ] A background task call running at restart resumes on its own; its parent gets no "interrupted, resume it" notice, and an old binary sharing the DB never sees its row leave `running` early.
- [ ] A foreground task call running at restart, including one under a lead, has no result until the resume, which resumes its child and writes the child's real result before the parent continues; the parent's transcript shows no restart error.
- [ ] A turn whose model finished just as the drain began finishes normally and gets no marker.
- [ ] A prompt sent from an attached client during the drain runs after the restart.
- [ ] When the new binary crashes on start, the next `anvil --chief` resumes the chief's and leads' markers, and opening any other stranded session resumes its marker and carried prompts; no other window touches them.
- [ ] During the restart's exec, no other Anvil window takes its markers or carried prompts.
- [ ] A `task` call made during the drain starts its child after the restart, and the parent's transcript shows only its real result.
- [ ] In a chain chief → lead → coder (foreground) → explorer (foreground) caught by the drain, the explorer runs once after the restart and its real result reaches the coder.
- [ ] Three parallel `task` calls deferred in one step run concurrently after the restart.
- [ ] If Brodie moves to another branch of the session before a deferred call finishes, its result doesn't fork the branch or move his leaf.
- [ ] The chief lease is held without a gap: a second `anvil --chief` started during the restart is refused throughout.
- [ ] Queued prompts with attachments run in order after the restart.
- [ ] A pending permission prompt at restart is asked again after it, without its PreToolUse hooks running a second time, and the tool's result lands against the original tool call.
- [ ] A running shell job is listed in the restart prompt, killed at drain, and reported to its agent as ended by restart.
- [ ] A new binary that fails preflight leaves the window running and unchanged.
- [ ] A resume that crashes the process three times is dropped with a notice, not retried forever.

**Context Files:**
- `plans/completed/design-2026-12-16-serve-contract.md`: the contract, `build_id`, the daemon this feeds.
- `internal/ui/model/reload.go`, `internal/cmd/reload.go`, `internal/reload/`: today's restart.
- `internal/agent/turn.go` (`StopWhen` conditions, cancellation wording, stop-turn results), `internal/agent/run_retry.go` (resumes), `internal/agent/injected_messages.go` (harness injections).
- `internal/agent/task_tool.go`, `internal/agent/subagent_background.go` (`InterruptBackgroundTasks`, `AdoptBackgroundCalls`): task calls across a restart.
- `internal/jobstore/liveness.go` (`InstanceDead`), `internal/app/background_tasks.go`: adoption.
- `internal/cmd/chief.go`, `internal/lock/`: the chief lease.
- `internal/agent/admission*.go`: the queue to carry.
- `internal/shell/background.go`, `internal/shell/exec_unix.go`, `internal/app/app.go` (`KillAll`): jobs.
- `docs/adr/0012-chief-lease-and-question-claims.md`, `docs/adr/0013-apply-missing-migrations.md`.
