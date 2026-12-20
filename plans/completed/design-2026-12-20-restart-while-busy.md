# Restart While Busy Design Doc

**TL;DR:** A host restarts onto a newly installed build once the same build has been pending for 5 minutes, even while turns run, as long as no shell is running and no client sent input in the last 30 seconds. The drain already stops turns between steps and resumes them; this change makes it safe to rely on unattended by reporting failed drains, holding for foreground shells and deferring every tool call the drain would otherwise race.

**Problem:** A host restarts itself onto an installed build only when it's quiet: no turn, no pending prompt, no shell job (`internal/hosts/update.go`, `app.busyForRestart`). The chief host always has a lead running, so it's never quiet. On 20 Dec Brodie's chief host ran from 08:51 all day and fell about five merges behind; a GUI newer than its host gets `unknown_method` until it restarts. The 17 Dec upgrade design and ADR 0014 chose "no automatic deadline until staleness is felt". It now is.

**Goal:** An install reaches every host within a few minutes of the last `task install`, without Brodie choosing a moment, and without losing work. When shell jobs hold it off, he sees an "update ready" notice saying what's holding it and can restart now.

**Scope:**
- In: the update watcher's restart rule; what counts as blocking; reporting a failed drain to the watcher; deferring unstarted tool calls during a drain; `update_ready.restart_at` in serve state; the TUI notice text; ADR 0014 and the upgrade design.
- Out: the GUI's chip (`gui/` is another lead's; T82 records the state for it). Fixing marker writes on a mismatched schema (lead `drain-marker-schema-bug`; this change merges after it). Surviving shell jobs across a restart (needs an out-of-process interpreter, out of scope since 17 Dec). Rollback to the previous binary (`go install` overwrites it; preflight and `CheckHost` catch most bad builds).

**Constraints:** Serve contract changes stay additive (the GUI reads it). Drains run several times a day on the chief host, so a drain must never kill a turn it can't resume. Old hosts keep the old rule until they restart once by it.

**Design:**

```mermaid
stateDiagram-v2
    [*] --> Pending: two polls agree on a new build
    Pending --> Pending: build changes again (timer resets)
    Pending --> Restart: idle and no input for 30s
    Pending --> Restart: pending 5 min, no shell running, no input for 30s
    Pending --> Held: a shell is running (publish update_ready with jobs)
    Held --> Restart: shells finish
    Held --> Restart: /reload-instance (kills jobs after confirm)
    Restart --> [*]: drain ok, exec
    Restart --> Failed: preflight or drain fails (update_failed, one retry after 10 min)
```

- **Rule.** Each 5-second check, with a build pending: if a restart is under way or any shell is running (published background jobs and foreground bash calls alike), hold. Otherwise, if no client sent input in the last 30 seconds, restart when the host is idle, or when the build has been pending for 5 minutes (`UpdateDelay`) whatever turns, background calls or permission prompts are running. While held, publish `update_ready` (only when it changes) with `restart_at`: the host restarts by itself no earlier than this, once no shell holds it. It is omitted when the host is idle, and clients show "once jobs finish" instead of a time already past. The delay starts when two polls first agree on the build (about a minute after the install) and resets whenever the executable's build changes, so a lead installing several times restarts the host once, about 6-7 minutes after its last install.
- **Failed drains count.** The watcher's restart call waits for the drain's outcome, which every exit of the restart reports (ok, failed, or the host stopping), and gives up when the host's context ends. A drain that fails (and resumes in place) is reported like a failed preflight: `update_failed` with a reason naming the drain, and one retry of that build after 10 minutes. Without this the watcher would drain every minute while the cause lasts. A `/reload-instance` during an automatic drain gets today's "already restarting"; a SIGTERM joins the drain with a tighter deadline.
- **Shells.** The busy check counts every running shell, not only published jobs, so a drain doesn't land on a long foreground `go test`. The drain kills only published jobs at its start; a foreground shell already running is left to finish inside its step, and while the host drains no shell is handed over as a job (neither by the auto-background threshold nor `run_in_background`), so it either finishes or is cancelled with its turn at the deadline as "Interrupted by an Anvil restart". A job handed over in the instant the drain starts is killed as a restart's job. A drain that fails lifts the hold.
- **Deferral.** While a host drains, every tool call that hasn't started is deferred, as `task` calls are today: no stored result, a record in the resume marker, run first after the restart under its original call ID. A bash call later in the step the drain stopped would otherwise start after the shells were killed, and be cancelled at the deadline or orphaned by the exec.
- **Known gaps, accepted.** A foreground subagent's turn writes no marker, so its deferred calls are dropped and its parent sees the usual "interrupted, you may retry" result on resume; more common now, harmless. Deferred calls of a turn due to compact run after MCP has started, so a deferred MCP call doesn't come back "tool not found".
- **Notice.** The TUI notice says the host restarts by itself (at `restart_at`, or once the listed jobs finish) and that `/reload-instance` restarts now.

**Decisions:**
- Restart while turns run, holding only for shells: the drain stops each turn after its current step and resumes it, and leads are never all idle at once. Declined: waiting for every session to be between turns, because on the chief host that never happens.
- 5-minute delay: debounces a lead's repeated installs and a `go install` still writing; more than a minute or two of staleness isn't felt. Declined: restart as soon as two polls agree, because each restart costs every active session a prompt-cache miss.
- Pending permission prompts don't hold the timed restart: they're deferred and asked again after it, and one left pending while Brodie is away would block updates for hours, which is today's problem.
- Keep the 30-second input hold: it sees submissions and presence, not keystrokes, but a draft is client-local and survives (refused sends are resent on `HostRestartedMsg`); it stops a restart landing right after Brodie sends something.
- Restart with no window attached, as quiet restarts already do. A new build that crashes after starting is restarted by the next client to attach, and each turn has 3 resume attempts. Declined: a supervisor, until a crash after a passed preflight is seen.
- No cap on restarts per hour: one restart per build plus the delay bound it, and failed drains get the existing single retry.
- Defer every unstarted call, not only bash: a pre-start deferral leaves `HooksRan` false, so the resume runs the full hooked tool (hooks, permission, tool), the path `task` takes today; nothing has run, so the replay is the first run, and tools with state keep it in the database. It also ends the stopped step sooner. Declined: deferring only bash, a second rule for no gain.
- A failed marker write must not kill its turn: `stopForRestart` returns the error to the turn, which has ended before the drain hears, so the marker-schema lead keeps the turn alive in place (in-memory marker or carrying on). This change merges only after that.
- A schema guard before draining is the marker-schema lead's (it must run inside the restart's check, before any turn stops). Declined: a separate marker-write canary here.

**Risks and Tradeoffs:**
- Every restart misses the prompt cache for every active session (the system prompt carries the date and git status): roughly $3 per restart with five leads, about $15 a day at today's merge rate. Resumed turns also all start at once against a cold cache.
- A turn mid-step waits up to 2 minutes (5 for compaction) and is then cancelled; a long foreground tool other than bash (an MCP call) is cut off and rerun by the model.
- A manual `/reload-instance`, a stop or a SIGTERM share the drain, so they too let a running foreground command finish its step (up to the deadline: 2 minutes, 10 seconds for SIGTERM) instead of killing it at once. An explicit `run_in_background` call that straddles the drain's start is handed over and killed as a restart's job rather than held.
- A retry after a failed drain comes 10 minutes after the check that started it, and a busy host then waits its 5-minute delay again, so about 10-15 minutes after the failure.
- The rule rests on the drain's safety. If resumes go missing or a lead misreads "Anvil restarted for an update; continue where you left off.", the delay should go back to "quiet only" until fixed.

**Success Criteria:**
- [ ] A host with a running lead and no shells restarts about 5 minutes after an install, and the lead's turn resumes on the new build.
- [ ] Installing twice 2 minutes apart restarts the host once, about 6-7 minutes after the second install.
- [ ] A running shell job, or a running foreground bash call, holds the restart; `update_ready` lists the jobs and `restart_at`; the host restarts once the shells end.
- [ ] A drain that fails resumes in place, publishes `update_failed`, and doesn't drain again for 10 minutes.
- [ ] A bash call in the step a drain stops is deferred and runs after the restart, not killed; a foreground bash already running when the drain starts finishes and returns its output.
- [ ] An idle host still restarts as soon as two polls agree.

**Context Files:**
- `internal/hosts/update.go`: the watcher and its rule.
- `internal/cmd/host_restart.go`, `internal/cmd/serve.go`: the restart, its drain goroutine and the watcher's wiring.
- `internal/app/host_work.go`: `busyForRestart`.
- `internal/shell/background.go`: published vs foreground shells, `KillForRestart`.
- `internal/agent/deferred_calls.go`, `internal/agent/restart.go`: deferral and the drain.
- `internal/api/events.go`, `internal/workspace/apiserver/entities.go`, `internal/cmd/host_supervise.go`: `update_ready` and its notice.
- `docs/adr/0014-hosts.md`, `plans/completed/design-2026-12-17-serve-upgrades.md`: the decision this revisits.
