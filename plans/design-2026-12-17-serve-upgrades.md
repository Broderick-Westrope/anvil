# Upgrading a Serving Anvil Design Doc

**TL;DR:** Once one process serves every session, installing a new Anvil restarts all of them at once, so a restart has to be cheap and safe rather than rare. The server notices its binary changed, checks the new one, and restarts by checkpointing: it stops admitting work, lets each running turn finish the step it is on, records what to resume, re-execs, and resumes. It does this on its own at the first quiet moment, or after a bounded delay, or when asked. Clients just reconnect.

**Problem:** Today each Anvil window is its own process and upgrades on its own: `/reload-instance` re-execs one window when it is idle and refuses otherwise ("Agent started a turn; try again when it's idle", `internal/ui/model/reload.go`). With `anvil serve` (`plans/design-2026-12-16-serve-contract.md`), one process holds the chief, its leads, background task calls, shell jobs and every session's queue. Waiting for all of them to be idle at once may never happen, and an abrupt restart drops in-flight work: background task calls are marked interrupted and the parent has to resume them by hand (`interruptedText`, `internal/agent/subagent_background.go`), queued prompts survive only through the reload handoff file, and shell jobs die.

**Goal:** Brodie can install a new Anvil at any time. Within a bounded delay every session runs it, with no lost prompts, no turn left half done without being resumed, and no need for him to pick the moment. Client restarts stay free.

**Scope:**
- In: detecting a new binary; checking it before switching; the checkpoint-and-re-exec restart; what is persisted and resumed; when restarts happen; what clients see; version skew between clients and server; dev builds.
- Out:
  - Several server processes or one worker per session. Kept as the fallback if checkpoint restarts prove disruptive (see Decisions).
  - Surviving a crash beyond what exists today (`anvil session recover`, background call adoption). This design handles planned restarts.
  - Windows (the server isn't served there yet).

**Constraints:** One maintainer; Anvil is developed with Anvil, so it is installed often (`task install` from `main`). Old binaries may still run against the same DB, so DB changes stay additive (ADR 0013). The ADR 0012 chief lease must stay exclusive across the restart.

**Design:**

```mermaid
stateDiagram-v2
    [*] --> Serving
    Serving --> Pending: binary changed and preflight passes
    Pending --> Draining: quiet, or max delay reached, or restart asked
    Pending --> Serving: binary reverted
    Draining --> Exec: every turn at a step boundary and jobs settled, or drain deadline
    Exec --> Resuming: new process starts, same pid
    Resuming --> Serving: queued prompts restored, turns resumed
    Exec --> Serving: exec failed (old binary keeps serving)
```

1. **Detect.** The server stats its own executable path every 30 seconds; a changed size, mtime or inode means a new binary. A worktree build is a different path, so it never triggers the installed server's restart.
2. **Check before switching.** The server runs the new binary's existing preflight (`reload.Preflight`: start it, check it loads config and reports a version). A failing binary is never exec'd: the server stays `Serving`, records the failure, and shows it to clients. It retries when the file changes again.
3. **Announce.** While `Pending` the server publishes an instance state event (`instance.update {state, from_version, to_version, reason}`), so clients can say "update ready" and show why it is waiting.
4. **When to restart.**
   - At once, when the instance is quiet: no turn running, no background task call running, no pending permission prompt, no shell job running. A quiet restart disrupts nothing.
   - Otherwise at the first quiet moment, or when `options.serve.max_update_delay` (default 2 hours) runs out, whichever is first.
   - Immediately on `instance.restart` (human-only; a TUI command and an `anvil api` call), and on `instance.restart {defer: true}` to postpone until the next quiet moment without a deadline.
5. **Drain.** The server stops admitting new top-level runs and wakes. A prompt submitted while draining is queued (and persisted, point 7) and gets `disposition: queued`. Each running turn, top-level or background, is asked to stop at its next step boundary: the turn finishes the model call and tool calls it is in, then ends instead of starting another step. The boundary check goes in the per-step hook the turn already has (`PrepareStep`, where steers are injected between steps). A turn stopped this way records a resume marker (point 7) and ends with a new reason, `restarting`, which is neither an error nor a user cancel.
   - A pending permission prompt counts as a step boundary: the prompt is withdrawn (the tool call is recorded as not run), and the resumed turn asks again.
   - The drain has a deadline, `options.serve.drain_timeout` (default 2 minutes). At the deadline, turns still mid-step are cancelled the way `/reload-instance` cancels them today, and their resume marker says the last step didn't finish.
6. **Shell jobs.** A job's process survives Anvil's exec, but its output pipes don't, so it dies on its next write. While draining, the server waits for running jobs up to the drain deadline; jobs still running then are killed and recorded as ended by restart, and the session's agent gets the usual job-ended notice saying so. Clients see which jobs a pending update will kill, so Brodie can restart when it suits him. Jobs that write to files instead of pipes, so they survive a restart and get re-adopted, are a later improvement.
7. **What is persisted.** The admission queue moves from memory into the DB (a `queued_prompts` table: session, position, input including attachments, paused flag), written in the same lock as today's in-memory changes. This replaces the reload handoff's `Parked` list and also survives crashes. Resume markers are rows in a `resume_on_start` table: session, kind (top-level turn or task call), call ID, and whether the last step finished. Holds, presence and the event journal are not persisted: clients reconnect, see the new epoch, take a fresh snapshot and report presence again.
8. **Exec.** After draining, the server flushes messages, stops MCP and LSP servers, closes its listener and run file, releases the chief lease, and re-execs itself (same pid, as `/reload-instance` does). The new process takes the chief lease back before it starts serving, as reload does today; the gap is the same one reload already accepts (ADR 0012: losing the race costs a restart).
9. **Resume.** On start, the server restores the queues, reconnects MCP and starts LSP lazily as usual, then resumes every marker: a top-level turn continues with a `harness` injection ("Anvil restarted for an update; continue where you left off", the same mechanism that continues a turn after a transient failure), and a task call resumes in its child session the same way, so the chief doesn't have to resume leads by hand. Markers are deleted when their resume is admitted. Queued prompts then run in order.
10. **Clients.** When the connection drops, a client shows "Anvil is restarting" and reconnects with backoff. On reconnect it sees a new epoch, resyncs from a snapshot and re-sends presence; drafts live in the client, so nothing is lost. An attached client from an older build keeps working while the protocol is compatible; the server serves protocol N and N-1 for one release, and a client too old gets a clear refusal telling it to restart.
11. **Before the daemon exists.** The listening host is an ordinary window, and `/reload-instance` is its restart. Points 5, 7 and 9 (step-boundary stop, persisted queue, automatic resume) replace reload's "refuse unless idle" and its handoff file, so they pay off before any daemon lands. Points 1 to 4 (automatic detection and timing) come with the daemon.
12. **Dev builds.** A dev or worktree build runs its own instance with its own `ANVIL_GLOBAL_DATA` (the sandbox the TUI test script already uses), so iterating on Anvil never restarts Brodie's real sessions. Installing to the real path is the only thing that updates them.

**Decisions:**

| Option | For | Against | Verdict |
|---|---|---|---|
| Checkpoint at step boundaries, then re-exec | Bounded delay; reuses `PrepareStep`, harness resumes and reload's exec; nothing new to operate | Resumed turns cost an extra model call; long tool calls hold the drain | **Chosen** |
| Wait until the whole instance is idle | Simplest; no resume logic | With a chief and leads it may never be idle; unbounded staleness | Declined; kept as the first preference ("quiet" restarts) |
| One worker process per session behind a front process | Each session upgrades on its own, as today | Gives up the memory saving; the front process must own the sequencer and route every call; more processes to supervise | Declined for now; the opaque cursor keeps it possible |
| Two servers sharing the DB, moving sessions across | No pause at all | Session migration, two journals, two chief leases: the hardest option for the least observed need | Declined |
| Reload code in place (Go plugins, hot swap) | No restart | Go plugins are fragile and Unix-only; most changes touch core types | Declined |

- **Restart at a quiet moment first, deadline second:** most installs happen while Brodie is at the keyboard between turns, so most restarts should disrupt nothing; the deadline only bounds how stale a busy instance can get.
- **Withdraw a pending prompt rather than wait for it:** a prompt can wait for hours; re-asking after the restart costs one more prompt.
- **Persist the queue rather than extend the handoff file:** the handoff can't carry attachments (its size limit) and doesn't survive a crash; a table does both and gives a GUI the queue for free.

**Risks and Tradeoffs:**
- A resumed turn pays for one extra model call and may redo reasoning; if resumes visibly derail turns, lengthen the drain deadline before reconsidering the design.
- A tool call that runs longer than the drain deadline (a long `bash`) is cancelled; its turn resumes knowing the last step didn't finish.
- Killing shell jobs at restart is the most disruptive part. If restarts keep killing dev servers Brodie wanted, build file-backed jobs that survive exec.
- A bad binary that passes preflight but crashes after exec takes every session down until Brodie restarts it; preflight catches start-up failures only.
- The default delays (2 hours, 2 minutes) are guesses to tune in use.

**Success Criteria:**
- [ ] Replacing the installed binary while the server is quiet restarts it within a minute; attached clients reconnect and keep their drafts.
- [ ] Replacing it with a binary that fails preflight leaves the server serving the old version and shows the failure to clients.
- [ ] Replacing it while a turn streams: the turn finishes its current step, the server restarts, and the turn continues after a `harness` injection, with no duplicated or lost tool calls.
- [ ] A background task call running at restart resumes on its own after it; its parent gets no "interrupted, resume it" notice.
- [ ] Prompts queued before and during the drain, including ones with attachments, run in order after the restart.
- [ ] A pending permission prompt at restart is withdrawn and asked again after it.
- [ ] A shell job still running at the drain deadline is killed and reported to its session's agent as ended by restart.
- [ ] `instance.restart` from an agent's shell is refused; from a person's client it drains at once.
- [ ] A worktree build running against a sandbox data dir never triggers a restart of the installed server.

**Context Files:**
- `plans/design-2026-12-16-serve-contract.md`: the contract, `stale_binary`, identity and the daemon this applies to.
- `internal/ui/model/reload.go`, `internal/cmd/reload.go`, `internal/reload/`: today's restart (preflight, pause, interrupt, handoff, exec).
- `internal/agent/coordinator.go` (`Pause`), `internal/agent/admission*.go`: admission and the queue to persist.
- `internal/agent/subagent_background.go` (`InterruptBackgroundTasks`, `interruptedText`, `AdoptBackgroundCalls`): how interrupted task calls are handled today.
- `internal/agent/injected_messages.go`, `internal/agent/run_retry.go`: harness injections and resumes after transient failures.
- `internal/shell/exec_unix.go`, `internal/app/jobs.go`: job processes and orphan handling.
- `docs/adr/0012-chief-lease-and-question-claims.md`, `docs/adr/0013-apply-missing-migrations.md`.
