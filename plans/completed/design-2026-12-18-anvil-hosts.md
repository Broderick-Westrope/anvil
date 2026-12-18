# Anvil Hosts Design Doc

**TL;DR:** A bare `anvil` stops running its own agent. It finds the headless host process that holds its session or directory, starts one if there is none, and attaches to it as a client over the serve contract. Hosts outlive their windows, restart themselves for upgrades with the drain in `plans/completed/design-2026-12-17-serve-upgrades.md` (built in the same PR), and stop once they have no clients and no work. The key decision is one host per working directory (plus one chief host) rather than one daemon for everything: every subsystem that pins a process to a directory stays as it is, and a crash or upgrade touches one directory.

**Problem:** Client/server landed in https://github.com/Broderick-Westrope/anvil/pull/231 but is opt-in: only a window started with `--listen` serves, and `anvil attach` must be run by hand. Brodie asked for it to replace the standalone mode, with the first window starting the server (18 Dec). Step 3's GUI is meant to become his daily driver, which needs sessions that run with no terminal window. Today a session lives and dies with its window, a second `anvil --chief` is refused rather than reaching the chief, and work in windows that don't serve never reaches the event stream.

**Goal:** Every interactive `anvil` on macOS and Linux is a client of a host. Closing a window leaves its turns, background calls and leads running, and their results wake their sessions. A second window, the GUI or Revu reaches the same live sessions, including the chief. Installing a new binary updates every host without losing a prompt or a stopped turn, and never kills a shell job without asking.

**Scope:**
- In:
  - `anvil serve`, a headless host; finding or starting one (`anvil hosts ensure`); the attached TUI as the default, with every feature today's TUI has; `anvil hosts`.
  - Host locks, session runner claims, client behaviour when a host restarts or dies, stopping idle hosts.
  - Per-session-tree permission slots, and prompts and notifications sent only to the window that owns them.
  - Wakes for sessions whose window closed.
  - `plans/completed/design-2026-12-17-serve-upgrades.md` points 1-12, amended in this PR.
  - The catalogue additions in §11, before v1 freezes.
- Out:
  - Several working directories in one process. MCP, LSP, skills, shell jobs, `os.Setenv` and the default logger are package globals (`internal/agent/tools/mcp/init.go:57-100`, `internal/app/lsp_events.go:39-48`, `internal/skills/skills.go:93`, `internal/shell/background.go:574`, `internal/config/load.go:206-211`, `internal/log/log.go:56`).
  - A front process with one sequencer across hosts: v1 merges endpoints by key (`plans/completed/design-2026-12-17-serve-contract-v1.md` §12), and opaque cursors keep it possible.
  - Windows, which has no socket endpoint (`internal/workspace/apiserver/listen.go:36`) and keeps the standalone TUI; `anvil run`, which stays in-process apart from the runner claim (§2); crash survival of turns and shell jobs (upgrade design, Out).

**Constraints:** One maintainer; installs from `main` several times a day. Old standalone binaries keep running against the same DB, so DB changes stay additive (ADR 0013) and the chief lease stays a flock (ADR 0012). Until phase 6 (§12), `anvil` with `ANVIL_HOSTS` unset behaves as today except where a phase says otherwise. ADR 0005 requires the first Anvil-managed shared process to settle fallback, transport, identity, sharing contract and failure domains; the PR writes that as ADR 0014, taking its reasoning from Decisions.

**Design:**

```mermaid
sequenceDiagram
    participant C as anvil (client)
    participant R as run dir
    participant H as anvil serve (host)
    C->>R: host holding session X? chief? else host for (exe, dir)
    alt host lock free
        C->>R: flock start-key.lock, check again
        C->>H: cmd.Start (Setsid), reap with cmd.Wait
        H->>R: flock host-key.lock (held for life)
        H->>R: key.json state=starting, then ready
        C->>R: release start lock
    end
    C->>H: GET /v1/info, events (snapshot)
    H-->>C: stream ends
    C->>R: host lock still held: reconnect, resync on new epoch
    C->>R: host lock free: ensure again, reattach
```

1. **Hosts and their keys.** A plain host serves one directory and its key is `sha256(executable, data dir, dir)`; the chief host's key is `chief`, because the chief lease is global. A host's first act is to take `run/host-<key>.lock` and hold it for life; for the chief host, the chief lease is that lock. **A held host lock is the only proof that a host exists**: endpoint files and pids only say how to reach it, since a zombie or reused pid passes `kill(pid,0)` (`internal/workspace/apiclient/alive_unix.go:11`) and the endpoint file vanishes during a restart today (`listen.go:101-108`). The lock passes across a restart's exec by the same descriptor handoff as the chief lease (upgrade design point 8).
2. **`anvil serve [--cwd D] [--chief [--fresh]] [--data-dir] [--debug]`.** It takes its host lock, writes `run/<key>.json` with `state: starting`, then builds the workspace exactly as the TUI path does (`config.Init`, `app.New`, `NewAppWorkspace`), enables job wakes and adoption (`EnableJobWake`, today called only by the TUI at `internal/cmd/root.go:248`), serves with `apiserver.New` and `Listen`, and sets `state: ready`. With `--chief` it takes the lease first and then resolves the chief session itself, creating it for `--fresh` and moving it for `--cwd`, then changes to its directory: today's order (`root.go:134-159`), moved into the host so resolution always runs under the lease. A host refuses to start from a `go-build` temporary directory, so `go run .` stays standalone.
   - **Endpoint files.** Hosts write them by temp file and rename, named by host key (`--listen` windows keep pid-named files until phase 6, and `--pid` matches the file's `pid` field). They gain `executable`, `start_token`, `state` (`starting`, `ready`, `restarting`, `stopping`), `dir_id` (the directory's device and inode), `session_ids` and `env_digest` (§3). `session_ids` lists the sessions with live state in this host right now (a runner claim, a resume marker, a pending prompt or a current viewer) and is pruned as that state ends; it is what `ensure --session` routes by.
   - **Runner claims.** A session runs in at most one process: hosts and `anvil run` claim it at admission in a new `session_runners` row (session, instance ID, pid, start token), released when the session's queue empties, and judged stale with `InstanceDead`. The claim is a conditional insert, so two hosts submitting to one session can't both win. A submission to a session another live process has claimed fails with `wrong_host` and, when that process is a host, its endpoint. Old binaries don't claim (Risks).
   - **A removed directory.** Worktrees are deleted with hosts still up (`wtp remove`). Edit, write and multiedit check `dir_id` before `MkdirAll` (`internal/agent/tools/edit.go:113`, `write.go:97`, `multiedit.go:161`) and refuse on a mismatch, so a running turn can't recreate the path. A host also checks `dir_id` every minute and before each admission; when the directory is gone or replaced it cancels its turns, kills its jobs, drops its markers with a notice to each session, and exits. `ensure` checks the directory exists and matches before attaching, and says plainly when it doesn't.
3. **`anvil hosts`** lists hosts (key, pid, directory, build, state, clients, busy, jobs, waiting prompts, update ready) from endpoint files and `instance.get`. `anvil hosts stop <key|dir>` stops one as §7 does and `anvil hosts restart <key|dir>` restarts it as `/reload-instance` does, each listing the shell jobs it will kill and asking first. **`anvil hosts ensure [--cwd D | --chief | --session X]`** prints the endpoint JSON, starting a host when needed. The TUI client and the GUI call it, so supervision lives in one Go place. Only a caller with a terminal starts a host, so a host never inherits VS Code's or an agent's environment. `anvil review submit`, `anvil api` and `anvil attach` use the same chooser without starting, preferring the host they run under (an agent's shell), then the plain host of their own executable, then the chief host, which ends `Discover`'s "several listening instances" failure when a chief host and a plain host share a directory (`internal/workspace/apiclient/client.go:215-231`). Choosing:
   - `--session X`: the live host whose `session_ids` holds X; a lead's or the chief's session goes to the chief host (they refuse elsewhere: `ErrLeadRunsUnderChief`, `ErrOnlyChiefSessionRuns`, `internal/agent/errors.go:13-16`). Only a session no host holds falls through to its directory.
   - `--chief`: the chief host, decided under `run/start-chief.lock` so a host that has taken the lease but not yet written its endpoint isn't misread. If the lease is held by a process that isn't a host (an old standalone `anvil --chief`) or by another executable, fail at once with today's holder message, which names the panes of the chief host's attached clients from presence. `--fresh`, and `--cwd` that would move the chief session, are refused while a chief host runs, with a hint to stop it.
   - Otherwise: the plain host for `(executable, data dir, dir)`. A plain client never attaches to the chief host, even in the chief's directory; both can run there.
   - Starting: take `run/start-<key>.lock`, check the host lock again, then spawn `anvil serve` with `cmd.Start`, `Setsid`, stdin from `/dev/null`, output to `run/<key>.start.log`, and the client's environment minus `HERDR_*` (which also fixes T22 for every session), `ANVIL_RELOAD_*`, `ANVIL_ROOT_SESSION_ID` and `ANVIL_STANDALONE`. A goroutine waits on the child so a crash is reaped and seen. The client waits up to 15 seconds for `state: ready`; on timeout it kills the child before giving up, so a slow host can't come up beside a standalone fallback.
   - The host takes the spawning client's environment once. `env_digest` hashes a fixed set (`PATH`, `SSH_AUTH_SOCK`, `DIRENV_DIFF`, `VIRTUAL_ENV`, `IN_NIX_SHELL`, and `AWS_*` and `GITHUB_TOKEN` by value), and a client whose own digest differs shows "this host started from a different shell environment; restart it to pick up yours" (a stale `SSH_AUTH_SOCK` otherwise breaks `git push` with no clue why).
4. **The client.** The interactive root command becomes the attached TUI (`remote.Attach`, `ui.New`, `Subscribe`) on the endpoint `ensure` returns, and changes to the host's directory, since the file picker and completions read `os.Getwd` (`internal/ui/dialog/filepicker.go:131`).
   - **Kept client-side:** the Herdr reporter, the recovery tracker (recording the sessions a window views, as today), the input filter, signal handling and the resume hint.
   - **Flags:** `--session`, `--continue` (the newest top-level session from `session.list`, as `ui.New` already does) and `--there` pick what to view; the session picker's exec lands here too. `--yolo` sets the host's level through `modes.set`, since modes are per host. The client checks `protocol` and executable, not `build_id`, so a newer installed client can attach to an older installed host. `--standalone` (and `ANVIL_STANDALONE=1`) runs today's in-process TUI. `--listen` is removed in phase 6. `anvil attach --pid` stays.
   - **Herdr.** Presence carries the client's `HERDR_TAB_ID`. The bash tool gives a session's shell the tab ID of the most recently focused client viewing its root session, beside `ANVIL_ROOT_SESSION_ID` (`internal/agent/tools/bash.go:287-288`), so `/wrap` still finds and closes its tab. It adds nothing when `IsolatedEnvRoot` is set (leads and specialists keep the T22 guard, `internal/shell/env_scope.go:30-35`) or when no client views the session; the pane ID and herdr socket never go in. Herdr status reports working, not idle, while the client reconnects or its session has a pending resume, so a restart doesn't flash a false "done"; a prompt marks the pane blocked only when it is addressed to that client.
   - **Old handoffs.** A client started from an old binary's `/reload-instance` handoff restores the draft, sets the bouncer mode through `modes.set` and submits the parked prompts to the host in order.
5. **When the stream ends.** The client shows "Anvil is restarting" and checks the host lock. Held: reconnect with backoff from 250ms to 5s; on a new epoch, resync, and fail any `AgentRun` waiter whose turn isn't in the snapshot's `busy` state with `ErrRestarting`, or rebind it through `resumes` (`remote.go:322-328` waits forever today). Free: run `ensure` again and reattach, so the first client to notice a dead host restarts it. A host the client started that dies within 60 seconds counts as a failed start; after three in ten minutes, or a start timeout, the client shows the start log's tail and offers to continue standalone.
6. **Wakes for closed windows** (hosts only; standalone keeps today's rule). `jobWaker.eligible` wakes only sessions some client views (`internal/app/job_waker.go:180`, `internal/app/presence.go:87`), so with every window closed a finished lead would never wake the chief. In a host, an unviewed top-level session also wakes when all of these hold:
   - its working directory is the host's (the chief host: the chief session only), so no host runs another directory's session;
   - its waking events or results belong to this host's instance ID, which survives a restart's exec, so stale rows from other processes still wait for the session to be opened, as today (`ListUndeliveredBackgroundJobEvents` loads every undelivered event in the DB, `internal/db/sql/background_job_events.sql:37-59`);
   - no connected client has left it by navigating away, recorded in a new per-client `left` set that is cleared when the client disconnects and not carried across a restart (an open window's left sessions may wake once after a restart; accepted);
   - it isn't claimed by another process (§2).

   `checkAll` walks this host's sessions holding waking events (a new store query by instance) as well as viewed ones (`job_waker.go:157-167`). A client is forgotten when its last stream closes, not 30 seconds after it goes quiet (`internal/workspace/apiserver/queue.go:111-113`), and an attached client no longer sends closed presence on exit (`root.go:252` calls `CloseComposerState`, which reads to the host like navigating away), so closing a window counts as closing, at once.
7. **Stopping a host.** Work is: a runner claim, a running background call it owns, a shell job kept at quit (§8), a pending prompt, a waking event §6 would wake, or (for the chief host) an unclosed lead or open question. A plain host with no client stream and no work for 15 minutes stops. Stopping sets `state: stopping`, closes the listener, drains (upgrade design) and exits; a client that sees `stopping` waits for the host lock to free and starts a new host.
   - **SIGTERM** (logout, reboot) can't wait for the drain, since launchd and systemd kill what's left after seconds. The host closes the listener and sets the drain flag, writes carried prompts and grants, gives turns 10 seconds to stop after their step with no compaction extension, then cancels the rest through the deadline path that records "last step didn't finish". A cancelled compaction sets its marker's compact flag, so the resume compacts first.
   - **Resuming.** A stopped host's markers and carried prompts resume in the next host for their directory (or the chief host) when it starts, or when a host opens their session: a client's first presence report viewing it, or a submission to it (upgrade design point 9). For a plain directory that next host starts only when a terminal opens there (§3). `anvil session recover` also lists sessions with unresumed markers.
8. **Closing a window with shell jobs.** Today closing a window kills its dev server; under hosts it would keep running unseen. Quitting the last window on a host that has shell jobs asks "keep N jobs running in the background, or stop them", defaulting to stop. Closing the pane instead (herdr's tab close sends SIGHUP, which the client doesn't watch, `internal/cmd/exit_signal.go:20`) asks nothing, so the host stops jobs nobody chose to keep when its 15 idle minutes end.
9. **Prompts and notifications.** Two windows in one directory share a host, so the single prompt slot (`requestMu` and `activeRequest`, `internal/permission/permission.go:240-243`) would make one window's tool wait on another window's unanswered prompt. Slots become one per root session, held in a map; the root is resolved before the slot lock, under the existing lock order (`permission.go:196`). Within a session tree prompts still come one at a time.
   - **Audience.** The permission service stays audience-blind. The apiserver works out each prompt's audience when it serialises the entity: the clients viewing a session whose root is the prompt's root session, or every client when none does. A presence change republishes open prompts from a channel after the presence lock is released, never under `requestMu` or `jobWaker.mu`, so the lock orders can't cross. A prompt waiting 30 seconds with no viewer also goes out as a notification to every client. Notifications carry the same audience, so two windows don't both notify. Leads are children of the chief session, so the chief's window still gets every lead's prompts.
   - **UI.** Today's UI opens every prompt it receives (`internal/ui/model/ui.go:1180`). It opens only prompts addressed to it, treats a prompt with no audience (standalone, where prompts arrive in-process) as addressed to it, and queues several.
10. **Restarts** follow the amended upgrade design. `/reload-instance` in a client calls `instance.reload_preview` and then `instance.reload {confirmed}`; preflight runs on the host and fails with `preflight_failed`. The host keeps its endpoint file at `state: restarting` and its host lock across the exec, so no new host can start in the gap. A standalone window's `/reload-instance` uses the same drain in its own process, and its handoff carries only the draft.
11. **Wire additions,** all additive under v1 §14, added to `plans/completed/spec-2026-12-17-serve-v1-catalogue.md` before v1 freezes, which this PR reaches:
    - Endpoint file fields in §2.
    - `permission` entity: `root_session_id`, `audience` (client IDs, or `all`). Several pending at once; `PermissionPending` and the Go client's single `pending` (`internal/workspace/remote/remote.go:283-302`) become lists.
    - `notification` event: `audience`.
    - `client.presence`: `herdr_tab_id`, `herdr_pane_id`.
    - `instance` entity: `update_ready {build_id, jobs[]}`, `update_available` (today `app.UpdateAvailableMsg`, `internal/app/app.go:1005`, has no wire form), `docker_mcp_available` (read locally today, `internal/ui/dialog/commands.go:149`).
    - `instance.reload {confirmed}` beside the existing `instance.reload_preview`; reason `wrong_host`.
    - `turn_id` is opaque, so its epoch-qualified form changes nothing a client may rely on.
12. **Build order,** each phase leaving `main` usable. Hosts stay opt-in behind `ANVIL_HOSTS=1` until phase 6, and standalone behaviour changes only where a phase says so:
    1. Catalogue additions; client handling of outcomes, the prompt list and epoch waiters.
    2. `anvil serve`, host locks, endpoint files, `ensure` and its chooser, the `--chief` host, runner claims and `wrong_host` (standalone and `anvil run` claim too), environment stripping and `env_digest`, the attached client with every §4 item, §5's reconnect and fallback, `anvil hosts` (list only), and the two transport fixes in Decisions. **Gate, before phase 3:** with Brodie's real config, measure the total physical footprint of Anvil processes and their MCP and language-server children for his usual set (the chief and four worktree windows), hosts against standalone. If hosts exceed 1.5x, stop and report.
    3. Per-root prompt slots (standalone too) and the UI's prompt queue, audiences, and §6's wakes.
    4. Upgrade design points 1-10 through `instance.reload`, for hosts and standalone; `anvil hosts stop` and `restart`.
    5. Point 11's automatic restart, idle stop, the SIGTERM stop, removed directories and the quit prompt.
    6. Default on; remove `--listen`; update `docs/cli.md`, help text and Revu routing; `scripts/tui-test.sh` runs standalone unless given `--hosts`, and stops sandbox hosts before `--reset` or `--clean`.

**Decisions:**

The topology:

| Option | For | Against | Verdict |
|---|---|---|---|
| One host per directory plus a chief host | Every per-directory global stays; reuses `Listen`, `remote`, the upgrade drain; a crash or restart touches one directory; most hosts are often quiet, so most upgrades are silent | Two processes per window; several endpoints with no shared order | **Chosen** |
| Every standalone window serves; `--chief` attaches to a live chief window | Smallest change; no spawning, locks or idle stop | A session still dies with its window; the GUI can't run a session without a terminal, which rules out the daily-driver GUI | Declined |
| One process hosting every directory | One Go runtime; one endpoint only with a routing server | Estimated 26-34 engineer-days before any hosts work (MCP 6-8, env, providers and logging 8-11, Apps and server 12-15), with provider SDKs reading process env and `InstanceDead` treating same-pid siblings as dead; affordable only as one socket per App, so still several endpoints; one crash or install hits every session; rarely quiet, so most installs are manual restarts | Declined; reversible later, since opaque cursors let merged hosts replace these without client changes |
| Hosts behind a front process | One endpoint and sequencer | A second process to supervise and upgrade; `ensure` already gives every client one way in | Declined until endpoint merging is seen flickering |

- **Find hosts by session first, then role, then directory:** directory alone sent a plain window in the chief's directory to the chief host, which refuses its sessions, and let `--session X` run X in a second host while the first still held it.
- **A DB runner claim, not endpoint files, keeps a session in one process:** endpoint files are read and written by different processes at different times, so two hosts could both admit a session; a conditional insert can't be won twice.
- **Wakes scoped to the host's directory and instance:** the waker loads every undelivered event in the DB, so an unscoped rule would wake a 19-day-old session from another directory in whichever host claimed it first.
- **Memory is gated rather than assumed:** a sandboxed attach client measured 53 MB against 54 MB for a standalone window, so the TUI dominates and splitting saves nothing per window. Phase 2's gate measures the real cost before any host-only work.
- **The host takes the spawning client's environment once, and warns on a different digest.** Declined: per-call environments, which need every env consumer threaded (`internal/agent/tools/bash.go:288`, hooks, MCP stdio, the config resolver) for a case the digest already surfaces.
- **Fallback to standalone only for a failed start, with Brodie's yes (ADR 0005):** a failed start ran nothing, and the killed child can't come up late. A host that dies mid-session is restarted, never replaced by a standalone window.
- **Transport and failure domain (ADR 0005):** the existing user-only Unix socket with peer UID and agent checks, one directory per process. Two fixes come with it: the `$TMPDIR` socket fallback checks it owns its directory with mode 0700 (`listen.go:50-51` creates it blindly), and `anvilPIDs` drops dead instance rows (`internal/workspace/apiserver/caller.go:120-135`), so a reused pid can't classify Brodie's shell as an agent.
- **Quitting asks about shell jobs; closing the pane stops them after 15 minutes:** silently keeping a dev server forever and silently killing it at once are both surprises.
- **Modes stay per host:** two windows in a directory share yolo and the bouncer, as two clients of one `--listen` window do today. Wrong if per-window yolo is missed; then modes move to the session.
- **A subdirectory gets its own host,** since config, memory files and tools resolve from the directory. **`--debug` isn't in the key;** a debug client attaches to an existing host as is.

**Risks and Tradeoffs:**
- Several endpoints with no shared order (v1 §12) becomes the default.
- A newer client against an older busy host gets `unknown_method` for anything added since; it shows "update ready, restart to use this". Installs from `main` make this common for hours.
- The chief host never stops while leads are open, so it holds its MCP and language servers for days.
- An old binary doesn't take runner claims, so it can still run a session a host runs until every window runs this build.
- A prompt raised with no window attached notifies nobody until a window attaches; `anvil hosts` and the GUI show it as waiting.
- A pane closed without quitting keeps its turn and background calls running, by design. Wrong if lingering hosts pile up; then the idle window shortens.
- A plain directory's resume markers wait until a terminal next opens there.

**Success Criteria** (phase in brackets):
- [ ] [2] With `ANVIL_HOSTS=1` and no host, `anvil` in a directory starts a host, attaches and runs a turn; a second `anvil` there attaches to the same host and streams the turn live; `anvil hosts` lists one host.
- [ ] [2] Ten `anvil` started at once in a fresh directory end on one host.
- [ ] [2] A plain `anvil` in the chief's directory gets a plain host; `anvil --chief` in two windows reaches one chief host; `anvil --session <lead id>` from any directory attaches to the chief host; `--chief --fresh` and a moving `--chief --cwd` are refused while it runs; an old standalone chief makes `anvil --chief` fail at once with the holder message.
- [ ] [2] `anvil --session X` in another directory, while X's host holds it, attaches to that host; `anvil run --session X` and `anvil api` submissions to X while a host runs it get `wrong_host`.
- [ ] [2] With a chief host and a plain host in `~/dev/topics`, `anvil api info` from a plain shell there reaches the plain host, and from a chief lead's shell reaches the chief host.
- [ ] [2] A host's shell job runs with the spawning shell's `PATH` and no `HERDR_*`; a client from a shell with another `PATH` shows the environment warning.
- [ ] [2] `/wrap` in an attached window finds its herdr tab and closes it, and its background `anvil run --session X` runs X once.
- [ ] [2] `kill -9` of a host: attached clients start a new one and reattach within 15 seconds, and the interrupted turn shows interrupted.
- [ ] [2] A host binary that crashes on start: after three tries the client shows the start log tail and offers standalone; `--standalone` works throughout.
- [ ] [2] A worktree build starts its own host, never attaches to the installed one, and `anvil api` from that directory prefers the host with its own executable; `go run .` runs standalone.
- [ ] [2] First run with no provider configured completes onboarding through a host.
- [ ] [2] The footprint measurement is recorded in the PR with the go or stop call.
- [ ] [3] In one host, sessions A and B each have a pending prompt at once; A's window shows only A's, B's only B's; closing B's window sends B's prompt to A's window at once.
- [ ] [3] Closing the only window mid-turn, by quitting or by closing its herdr pane, leaves the turn running; a background call finishing then wakes its session; reopening shows the result. A 19-day-old session from another directory with an undelivered event doesn't wake.
- [ ] [3] With `ANVIL_HOSTS` unset, standalone wakes and prompts behave as today.
- [ ] [4] A new `anvil` started during a host's restart attaches to it after the exec, without a second host; a prompt pending across the restart reaches the window viewing its session; `/reload-instance` from a second attached window restarts the host.
- [ ] [4] Every success criterion in `plans/completed/design-2026-12-17-serve-upgrades.md` passes against a host and in a standalone window.
- [ ] [5] A chief host with an open lead that isn't running restarts itself for a new build with no window attached; the lead is then messaged, finishes, and wakes the chief.
- [ ] [5] Installing a new binary: a quiet host restarts by itself within two polls and its clients resync with drafts intact; a host busy at install restarts once it goes quiet; a host with a shell job shows "update ready" listing it and waits.
- [ ] [5] With no clients and no work a plain host stops after 15 minutes; the chief host with an open lead doesn't.
- [ ] [5] SIGTERM to a busy host followed by SIGKILL 15 seconds later: queued prompts and resume markers survive, and the turn resumes when the next host for that directory starts.
- [ ] [5] Quitting the last window with a dev server running asks keep or stop; "keep" leaves it listed in `anvil hosts`; closing the pane instead leaves it running for 15 minutes, then stops it.
- [ ] [5] `wtp remove` of a worktree with a live host mid-turn: no stray directory reappears, and the host exits within a minute; `anvil --session X --there` for a session in it says the directory is gone.
- [ ] [6] `anvil review submit` reaches a chief host with an open lead after its window closed; an old standalone window's `/reload-instance` lands in a client with its draft and parked prompts; `anvil` on Windows runs standalone.

**Context Files:**
- `plans/completed/design-2026-12-17-serve-upgrades.md`: the restart this builds, amended in this PR.
- `plans/completed/design-2026-12-17-serve-contract-v1.md` (§12 merging, §13 agent callers, §14 freezing), `plans/completed/spec-2026-12-17-serve-v1-catalogue.md`.
- `internal/cmd/root.go`, `attach.go`, `api.go`, `chief.go`, `review.go`: today's entry points and chief order.
- `internal/workspace/apiserver/listen.go`, `caller.go`, `queue.go`; `internal/workspace/apiclient/client.go` (`Discover`), `review.go`; `internal/api/api.go` (`Endpoint`).
- `internal/workspace/remote/remote.go`, `live.go`: the client, its stream loop, waiters and single pending prompt.
- `internal/permission/permission.go`, `internal/ui/model/ui.go:1180`: the prompt slot and dialog.
- `internal/app/app.go`, `jobs.go`, `job_waker.go`, `presence.go`; `internal/jobevents/`, `internal/jobstore/`; `internal/lock/`; `internal/recovery/`.
- `docs/adr/0005-cross-instance-sharing.md`, `0012-chief-lease-and-question-claims.md`, `0013-apply-missing-migrations.md`.
