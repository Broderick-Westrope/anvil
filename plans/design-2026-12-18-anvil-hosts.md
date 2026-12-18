# Anvil Hosts Design Doc

**TL;DR:** A bare `anvil` stops running its own agent. It finds the headless host process for its working directory, starts one if there is none, and attaches to it as a client over the serve contract. Hosts outlive their windows, restart themselves for upgrades using the drain in `plans/design-2026-12-17-serve-upgrades.md` (built in the same PR), and exit when idle. The key decision is one host per working directory rather than one daemon for everything, because every subsystem that pins a process to a directory stays as it is, and a crash or upgrade only touches one directory.

**Problem:** Client/server landed in https://github.com/Broderick-Westrope/anvil/pull/231 but is opt-in: only a window started with `--listen` serves, and `anvil attach` must be run by hand. Brodie expected it to replace the standalone mode, so that the first window starts a server and later windows, the GUI (step 3) and Revu reach the same sessions. Today closing a terminal kills its sessions' running turns, a second window can't reach a session another window is running, and work in windows that don't serve never reaches the event stream (`plans/completed/design-2026-12-16-serve-contract.md`, "Risks").

**Goal:** Every interactive `anvil` on macOS and Linux is a client of a host. Closing a window leaves its turns, background calls and shell jobs running. Opening a second window in the same directory, or the GUI, shows the same live sessions. Installing a new binary updates every host without losing a prompt or a stopped turn, and without killing a shell job behind Brodie's back.

**Scope:**
- In:
  - `anvil serve`: a headless host for one working directory.
  - Finding or starting a host from a bare `anvil`, and attaching to it, with every flag and feature the standalone TUI has today.
  - Client behaviour when a host restarts or dies, including restarting a dead host.
  - Host idle exit, `anvil hosts` to list and stop hosts.
  - One permission prompt slot per session tree instead of per process, and prompts shown only in the window that owns them.
  - The restart drain of `plans/design-2026-12-17-serve-upgrades.md` points 1-10, plus its point 11 daemon behaviour (detect a new binary, restart when quiet), with the amendments listed under Design §8.
- Out:
  - Several working directories in one process. MCP, LSP, skills, shell jobs, `os.Setenv` and the default logger are package globals (`internal/tools/mcp/init.go:57-100`, `internal/app/lsp_events.go:39-48`, `internal/skills/skills.go:93`, `internal/shell/background.go:574`, `internal/config/load.go:206-211`, `internal/log/log.go:56`); see Decisions.
  - A front process owning one sequencer across hosts. The v1 contract already merges several endpoints (`plans/completed/design-2026-12-17-serve-contract-v1.md` §12), and it stays possible because cursors are opaque.
  - Windows. It has no socket endpoint (`internal/workspace/apiserver/listen.go:36`), so it keeps the standalone TUI.
  - `anvil run`, which stays in-process (its per-run model override rebuilds the process's models).
  - Shell jobs surviving a restart (upgrade design, Out).

**Constraints:** One maintainer; installs from `main` several times a day. Old standalone binaries keep running against the same DB, so DB changes stay additive (ADR 0013) and the chief lease stays a flock (ADR 0012). ADR 0005 requires the first Anvil-managed shared process to settle fallback, transport, identity, sharing contract and failure domains; Decisions does that and the PR records it as ADR 0014.

**Design:**

```mermaid
sequenceDiagram
    participant C as anvil (client)
    participant R as run dir
    participant H as anvil serve (host)
    C->>R: live host for (cwd, executable)?
    alt none
        C->>R: flock start-<key>.lock, check again
        C->>H: spawn detached: anvil serve --cwd D
        H->>R: write <pid>.sock, <pid>.json
        C->>R: release lock
    end
    C->>H: GET /v1/info, events (snapshot)
    Note over C,H: TUI runs on remote.Workspace
    H-->>C: stream ends (restart or exit)
    C->>C: same pid alive: reconnect, resync on new epoch
    C->>R: pid dead: find or start a host again
```

1. **`anvil serve --cwd <dir> [--chief] [--data-dir] [--debug]`.** It builds the workspace exactly as the TUI path does (`ResolveCwd`, `config.Init`, `app.New`, `NewAppWorkspace`), enables job wakes and adoption (`EnableJobWake`, today called only by the TUI at `internal/cmd/root.go:149`), and serves with `apiserver.New` and `Listen`. It has no TUI and no terminal. With `--chief` it takes the chief lease before the workspace starts, as `anvil --chief` does today. The endpoint file gains `executable` (the resolved path of the host's binary), `host: true` and `started_at`, and is rewritten whenever a listed field changes (today it is written once).
2. **Finding a host.** A bare `anvil` resolves its target directory as today: `--cwd`, `--session X --there` and `--chief` pick it before any workspace starts (`resolveThereSession`, `resolveChiefSession`). It then looks in the run dir for a live host whose `working_dir` equals the target (symlinks resolved, no containment) and whose `executable` equals its own; for `--chief`, the live host with a non-empty `chief_session_ids`. Exact match matters because a host's config, memory files, tools and permissions all belong to its directory; containment is right for `anvil api` and stays there.
3. **Starting a host.** When none is found, the client takes `run/start-<sha256(executable, dir)>.lock` (flock), looks again, and otherwise spawns `anvil serve` with `Setsid`, stdin from `/dev/null`, stdout and stderr to `run/<key>.start.log`, and its own environment minus `HERDR_*` and `ANVIL_RELOAD_*`. It waits up to 10 seconds for the endpoint file, then releases the lock. The host takes the client's environment once, at spawn: `PATH`, direnv and nix variables are right for the directory that started it, which is the directory it serves.
4. **The client.** The interactive root command becomes the attached TUI: `remote.Attach`, `ui.New`, `Subscribe`. Everything `root.go:210-262` wires today moves to the client unchanged: the Herdr reporter, the recovery tracker, the input filter, signal handling, the resume hint and the reload handoff. `--session`, `--continue` and `--there` select which session the client views (`--continue` asks the host for its most recent top-level session). `--yolo` sets the host's level through `modes.set`, since modes are per host. `--standalone` (and `ANVIL_STANDALONE=1`) runs today's in-process TUI. `--listen` is removed: hosts always serve and standalone windows never do. `anvil attach --pid` stays for attaching to a specific host.
5. **When the stream ends.** The client shows "Anvil is restarting" and checks the host's pid. If it is alive (a restart execs in place, keeping pid and socket path) it reconnects with backoff from 250ms to 5s and resyncs on the new epoch (the stream already resumes by cursor; `remote.go:215-236` gains the epoch check). If the pid is dead it runs §2 and §3 again and reattaches, so the first client to notice a dead host restarts it. A host the client started that dies within 60 seconds of starting counts as a failed start; after 3 failed starts in 10 minutes, or a start that times out, the client tells Brodie why (the tail of the start log) and offers to continue standalone.
6. **Idle exit.** A host exits through the drain (§8) after 15 minutes with no client stream and no work: no admitted or queued turn, no running background call it owns, no shell job and no pending permission prompt. Fifteen minutes keeps MCP servers and language servers warm for a window closed by mistake. A host with running work stays up with no clients, so closing a terminal never stops a turn. A prompt raised with no client waits, and the next client to attach sees it in its snapshot.
7. **Prompts in a shared host.** Two windows in one directory share a host, so the single prompt slot (`requestMu` and `activeRequest`, `internal/permission/permission.go:240-243`) would make one session's tool wait for another window's unanswered prompt. The slot becomes one per root session: prompts within a session tree still come one at a time, as today, and different trees prompt concurrently. A client opens the dialog only for prompts whose root session it views, judged by host presence; a prompt whose root session no client views goes to every client, so nothing waits unseen. Today's UI opens every prompt it receives (`internal/ui/model/ui.go:1180`). Leads are children of the chief session, so the chief's window still gets every lead's prompts.
8. **Restarts.** The upgrade design is built as written, with these changes, which are applied to that doc in this PR:
   - **Quiet** (point 11) also requires no shell job. A host restarts by itself within one poll of a new binary only when quiet; otherwise every attached client shows "update ready" with the jobs that would die, and `/reload-instance` (or `anvil hosts restart`) restarts it. A silent restart that kills a dev server Brodie is using is the worst outcome this design can produce.
   - **Detection** uses a new uncached executable hash; `version.BuildID` is memoized (`internal/version/build_id.go:14`). Polled every 60 seconds.
   - **Turn IDs** become epoch-qualified. They come from a per-process counter (`internal/agent/admission.go:568-571`), so `resumes` and markers would collide across an exec.
   - **Instance identity:** `jobstore.New` takes an instance ID to reuse, and shutdown on the restart path keeps the `anvil_instances` row (`internal/app/jobs.go:271`). The lock package exports and adopts a descriptor (`internal/lock/lock.go:57-75` returns only a release func).
   - **Carried state** adds session-scoped permission grants (`autoApproveSessions`, `sessionRules`, `internal/permission/permission.go:214-215`), so a restart doesn't re-ask what Brodie allowed for the session.
   - **Permission sites:** there are 13 direct `permissions.Request` calls, not nine.
   - **Clients** read `outcome` (today `remote.go:336-341` reads only `error`, so `restarting` would look like success), and the UI's foreground-turn refusal (`internal/ui/model/reload.go:245`) goes.
   - A client whose own binary on disk changed re-execs itself with its draft through the existing handoff; a client whose binary didn't change (a worktree build) never loops.
9. **`anvil hosts`.** Lists hosts (pid, directory, build, clients, busy, update ready). `anvil hosts stop <pid|dir>` drains and exits; `anvil hosts restart <pid|dir>` drains and execs. A stopped host's resume markers and carried prompts resume when its directory's next host opens their session (upgrade design point 9). `anvil --chief --fresh` is refused while a chief host runs, with a hint to stop it first.

**Decisions:**

The topology, compared on what decides it:

| Option | For | Against | Verdict |
|---|---|---|---|
| One host per working directory, no front process | Every per-directory global stays as it is; reuses `--listen`, `Discover` and the upgrade drain; a crash or restart touches one directory; most hosts are quiet often, so most upgrades are silent | A window's memory doesn't shrink (below); several endpoints with no shared order | **Chosen** |
| One process hosting every directory | One endpoint, one order, shared Go runtime | Making MCP, LSP, skills, shell jobs, `Setenv`, environment and logging per directory is several weeks (25 call sites for MCP alone) and invites silent cross-project env leaks; one crash or install restart hits every session; it is almost never quiet, so every install becomes a manual restart | Declined |
| Hosts behind a front process | One endpoint and sequencer for the GUI | A second process to supervise and upgrade; nothing yet needs one order, since v1 merges endpoints by key | Declined until endpoint merging is seen flickering |

- **Memory isn't the reason, and that's fine:** measured idle in a sandbox, an attached client's footprint is 53 MB against 54 MB for a standalone window, and the host side is about 66 MB with the TUI. The bulk of a window's memory is the TUI, which every option keeps per window. Expect roughly 1.3-1.5x today's total with one window per directory, falling as windows share a directory. Declined: shrinking the client first, because no memory pressure has been felt since ADR 0005's muninn fix.
- **The host takes the spawning client's environment, once:** a host serves one directory, and the client that starts it is almost always a shell in that directory. Declined: passing each client's environment per call, which needs every env consumer threaded (`internal/tools/bash.go:288`, hooks, MCP stdio, the config resolver) for a case not yet seen.
- **Exact directory match and same executable:** a host's config and permissions belong to its directory, and a worktree build must never drive the installed host (the reason `--attach-any` exists). A newer installed client may attach to an older installed host of the same path and protocol; an `unknown_method` it hits shows "restart Anvil to use this".
- **Fallback to standalone only when no call was sent (ADR 0005):** a failed start has run nothing, so a standalone window is safe. A host that dies mid-session is restarted, never replaced by a standalone window, which would leave two processes believing they own the session's queue. The fallback is per client and needs Brodie's yes, so many windows can't fall back at once.
- **Transport and failure domain (ADR 0005):** the existing user-only Unix socket with peer UID and agent checks; one directory per process, so unrelated projects never share a crash.
- **Shell jobs block an automatic restart:** see §8.
- **Modes stay per host:** two windows in one directory share yolo and the bouncer, as two clients of one `--listen` window do today. Wrong if per-window yolo is missed; then modes move to the session.
- **Remove `--listen`:** with hosts it means "standalone, but serving", a mode nobody needs and one more to test.

**Risks and Tradeoffs:**
- A host keeps the environment of the shell that started it. If a later window's `PATH` or direnv state differs (an edited `.envrc`), its tools run with the old one until the host restarts. Wrong if a tool is seen running with stale env; then the client compares an env digest in the endpoint file and offers a restart.
- Notifications are posted by clients, so a prompt raised with no window attached notifies nobody until one attaches.
- Several endpoints with no shared order (v1 §12's risk) is now the default rather than an option.
- The same session opened in two directories runs in two hosts, as two standalone windows can today; admission is per process.
- A newer client against an older busy host can't use methods added since; installs from `main` make this common for minutes to hours.
- `anvil run` still runs in its own process and can run a session a host is running, as today.

**Success Criteria:**
- [ ] With no host running, `anvil` in a directory starts one, attaches, and runs a turn; `anvil hosts` lists it; a second `anvil` in the same directory attaches to the same host and sees the turn stream live.
- [ ] Two `anvil` started at the same moment in a fresh directory end up on one host.
- [ ] Closing the only window mid-turn leaves the turn running; reopening shows its result. With no clients and no work, the host exits 15 minutes later.
- [ ] A host's shell job runs with the spawning shell's `PATH`, and with no `HERDR_*` variables.
- [ ] `anvil --chief` starts or reaches the chief host; a second `anvil --chief` window attaches to it rather than being refused; `anvil --chief --fresh` is refused while it runs.
- [ ] A window in session A never shows a permission prompt from session B in the same host, and B's tool doesn't wait for A's unanswered prompt. A prompt raised with no window viewing its session appears in the next window that attaches.
- [ ] `kill -9` of a host: every attached client restarts it and reattaches within 10 seconds, and the turn that was running resumes when its session is opened.
- [ ] A host binary that crashes on start: after three tries the client shows the start log tail and offers standalone; `--standalone` works throughout.
- [ ] Installing a new binary: a quiet host restarts by itself within two polls and its clients resync without losing a draft; a host with a running shell job shows "update ready" listing the job and doesn't restart until asked.
- [ ] Every success criterion in `plans/design-2026-12-17-serve-upgrades.md` passes against a host.
- [ ] A worktree build never attaches to the installed host, and starts its own.
- [ ] `anvil` on Windows runs standalone.
- [ ] Footprint of host plus client for Brodie's usual windows is measured and recorded in the PR.

**Context Files:**
- `plans/design-2026-12-17-serve-upgrades.md`: the restart this builds, amended by §8.
- `plans/completed/design-2026-12-16-serve-contract.md`, `plans/completed/design-2026-12-17-serve-contract-v1.md`: the contract, endpoint merging (§12), agent callers.
- `internal/cmd/root.go`, `internal/cmd/attach.go`, `internal/cmd/api.go` (`startListening`), `internal/cmd/chief.go`: today's entry points.
- `internal/workspace/apiserver/listen.go`, `internal/workspace/apiclient/client.go` (`Discover`), `internal/api/api.go` (`Endpoint`): run dir and discovery.
- `internal/workspace/remote/remote.go`: the client, its stream loop and deadlines.
- `internal/permission/permission.go`, `internal/ui/model/ui.go:1180`: the prompt slot and the dialog.
- `internal/app/app.go` (`EnableJobWake`, `Shutdown`), `internal/app/jobs.go`, `internal/jobstore/`: wakes, adoption, instance identity.
- `docs/adr/0005-cross-instance-sharing.md`, `docs/adr/0012-chief-lease-and-question-claims.md`, `docs/adr/0013-apply-missing-migrations.md`.
