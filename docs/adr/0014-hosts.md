# 0014: Run each directory's sessions in a host, with windows as its clients

**Status:** Accepted
**Date:** 2026-12-19

## Context

Until now an Anvil session lived and died with its window. Closing the pane ended its turns, background calls and leads, a second `anvil --chief` was refused rather than reaching the chief, and work in a window that wasn't started with `--listen` never reached the serve contract, so `anvil attach`, `anvil review submit` and the planned GUI could reach only the windows someone had remembered to start that way. The GUI is meant to become the daily driver, which needs sessions that run with no terminal at all (`plans/completed/design-2026-12-18-anvil-hosts.md`).

That makes a shared process Anvil manages unavoidable, which is step 4 of ADR 0005, reached here for sessions that outlive their windows rather than for memory. ADR 0005 asks the first step 4 consumer to settle fallback, transport, identity, the sharing contract and failure domains, and this record does.

Two constraints shaped it. Old standalone binaries keep running against the same database for hours after an install, so nothing here may depend on every process being new (ADR 0012, ADR 0013). And much of a process is pinned to one directory by package globals: MCP, LSP, skills, shell jobs, `os.Setenv` and the default logger.

## Decision

On macOS and Linux a bare `anvil` is a client of a host: a headless `anvil serve` process that runs every session of one working directory. The client finds the host, starts one when none runs, and attaches over the serve contract. `--standalone` and `ANVIL_STANDALONE=1` keep the old in-process TUI, Windows always runs standalone, and `anvil run` stays in-process. `--listen` is gone, since every interactive session is now served.

- **Topology.** One plain host per (executable, data directory, directory), keyed by a hash of the three, plus one chief host, keyed `chief`, for the chief session and its leads. A subdirectory gets its own host, since config, memory files and tools resolve from the directory. Clients choose by session first (the host whose `session_ids` holds it, and the chief host for the chief's or a lead's session), then role, then directory.
- **Proof of life.** A host's first act is to flock `run/host-<key>.lock` and hold it for life; the chief host's lock is the chief lease, so it excludes an old standalone `--chief`. A held lock is the only proof a host exists. Endpoint files only say how to reach it, are written by temp file and rename, by `anvil serve` (its starting or restarting record) until `Server.ListenHost` writes the first ready record, and then only by `ListenHost`'s rewrite loop.
- **Starting.** A client starts a host under `run/start-<key>.lock`, rechecking the host lock inside it, with `Setsid`, stdin from `/dev/null`, output to `run/<key>.start.log`, and its own environment minus `HERDR_*`, `ANVIL_RELOAD_*`, `ANVIL_ROOT_SESSION_ID`, `ANVIL_STANDALONE` and terminal pane variables. Only a caller with a terminal starts a host, so a host never inherits an editor's or an agent's environment; `anvil api`, `anvil attach` and `anvil review submit` reach running hosts and never start one.
- **Lifecycle.** A host stops after 15 minutes with no client stream and no work (a runner claim, a background call it owns, a shell job kept at quit, a pending prompt, a waking event, and for the chief host an open lead or question). A host restarts onto a build installed over its executable once it is idle, or, while turns run, once the build has waited 5 minutes; a running shell or client input in the last 30 seconds holds either (`plans/completed/design-2026-12-20-restart-while-busy.md`, revisiting the 17 Dec "no automatic deadline" after the chief host fell behind). Stopping, restarting for an upgrade and SIGTERM all go through the restart drain, which writes resume markers and carried prompts for the next host of the directory. A restart passes the host lock across its exec by descriptor, so no second host can start in the gap.

The five topics ADR 0005 requires:

| Topic | Decision |
| --- | --- |
| Fallback | Only a failed start falls back: a start that times out (its child is killed first, so it can't come up late beside the fallback), or three failed starts inside ten minutes, a failed start being any exit before the host is ready or a crash within 60 seconds of starting; a client retries a failed start a second later. The client shows the start log's tail and offers standalone, and runs it only on a yes. A host that dies mid-session is restarted by the first client to notice, never replaced by a standalone window. |
| Transport | The existing user-only Unix socket: the run directory is 0700 and the socket 0600, the `$TMPDIR` fallback for long paths checks it owns its directory and that it isn't a symlink, and the server treats a peer that runs as another user, descends from an Anvil process or has no terminal as an agent, which may only touch the sessions it created. Windows has no socket endpoint, so it keeps the standalone TUI. |
| Identity | The client checks the wire `protocol` and the host's executable path, not its build ID, so a newly installed client attaches to an older installed host and a worktree build never drives the installed one. The host records an `env_digest` of the environment that matters to tools (`PATH`, `SSH_AUTH_SOCK`, direnv, virtualenv, nix, `AWS_*`, `GITHUB_TOKEN`), and a client whose digest differs is told to restart the host. A replaced binary is picked up through the drained restart. |
| Sharing contract | A session runs in one process: admission claims a `session_runners` row by conditional insert, and work in a session another live process holds fails with `wrong_host`. Permission prompts have one slot per root session, so one window's unanswered prompt never blocks another session tree, and each prompt and notification is addressed to the clients viewing its session tree. Wakes for sessions no window views are limited to the host's own directory and instance. Modes (yolo, the bouncer) are per host; a mode a window sets lasts while windows are attached, and the host returns to its own once none has been for a tick (10 seconds), so unattended wakes and leads never inherit it. The environment is the spawning client's, taken once. |
| Failure domains | One directory per process. A crash, an upgrade or a removed worktree touches one directory's sessions, and the chief host is its own domain. |

## Alternatives

The topology was the decision that mattered; the others follow from it.

| Option | For | Against | Verdict |
| --- | --- | --- | --- |
| One host per directory plus a chief host | Every per-directory global stays as it is; reuses the serve contract's socket server, the remote workspace and the upgrade drain; a crash or restart touches one directory; most hosts are quiet, so most upgrades go unnoticed | Two processes per window; several endpoints with no shared event order | **Chosen** |
| Every standalone window serves, and `--chief` attaches to a live chief window | Smallest change, with no spawning, locks or idle stop | A session still dies with its window, so the GUI can't run a session without a terminal | Declined |
| One process hosting every directory | One Go runtime, and one endpoint with a routing server | Estimated at 26-34 engineer-days before any host work (MCP 6-8, environment, providers and logging 8-11, apps and server 12-15), because provider SDKs read process env and `InstanceDead` treats same-pid siblings as dead; affordable only as one socket per app, so still several endpoints; one crash or install hits every session, and it is rarely quiet, so most installs become manual restarts | Declined. Reversible later: opaque cursors let merged hosts replace these without client changes |
| Hosts behind a front process | One endpoint and one sequencer | A second process to supervise and upgrade, when `hosts ensure` already gives every client one way in | Declined until endpoint merging is seen flickering |

Within the chosen topology:

- **Endpoint files or pids as proof of a host.** A zombie or reused pid passes `kill(pid, 0)`, and an endpoint file vanishes during a restart; a held flock is dropped by the kernel when its process dies.
- **Endpoint files to keep a session in one process.** Different processes read and write them at different times, so two hosts could both admit a session; a conditional insert can't be won twice.
- **Per-call environments instead of the spawning client's.** Every env consumer (the bash tool, hooks, MCP stdio, the config resolver) would need threading, for a case the digest warning already surfaces.

## Consequences

- Memory: phase 2's gate measured the total footprint of Anvil processes and their MCP and language-server children, hosts against standalone on the same build, at 1.32x with sessions loaded and 1.63x idle, against a stop line of 1.5x set before measuring. The idle ratio is higher because a host's runtime and servers sit beside a client that costs about what a standalone window did (53 MB against 54 MB in a sandbox).
- Several endpoints with no shared order (v1 §12) are now the default, so a client that merges them can't order events across hosts.
- A newer client against an older busy host gets `unknown_method` for anything added since. Installing from `main` makes that common for hours, until the host restarts.
- The chief host never stops while a lead is open, so it holds its MCP and language servers for days.
- Binaries from before runner claims don't take them, so an old window can still run a session a host runs until every window runs a current build.
- A prompt raised with no window attached notifies nobody until one attaches; `anvil hosts` shows it waiting.
- A pane closed without quitting keeps its turn, background calls and shell jobs running, the jobs for 15 idle minutes. A plain directory's resume markers wait until a terminal next opens there.
- Clients learn whether a host runs by taking its lock for a moment. For the chief host that lock is the chief lease, so an older `anvil --chief` starting at the same instant as a probe can be refused once, and a probe can briefly see a dead host as running; both clear on retry, and this binary's lease takes wait out a probe.
- Going back needs the hosts stopped first (`docs/cli.md`, "Going back to standalone or an older build"): the chief host holds the lease and plain hosts hold their sessions' runner claims. A host never restarts onto a binary that can't host and carry its turns.
- Testing must never reach the user's real hosts: manual and automated tests run with a sandbox `ANVIL_GLOBAL_DATA`, and `scripts/tui-test.sh` runs standalone unless given `--hosts`.
- Revisit the topology if lingering hosts pile up (shorten the idle window first), if per-window yolo is missed (move modes to the session), or if one process across directories becomes affordable.
