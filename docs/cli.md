# CLI reference

## `anvil`

Starts the TUI in the current directory. On macOS and Linux the TUI is a
client of a host: a headless `anvil serve` process that runs every session of
the directory. `anvil` attaches to the directory's host, starting one when
none runs, so closing the window leaves its turns, background calls and leads
running. A second window in the same directory shares the host and sees the
same sessions live. On Windows, and with `--standalone`, the agent runs in the
TUI's own process instead.

| Flag | Meaning |
| --- | --- |
| `-s, --session <id>` | Resume a session by ID or ID prefix |
| `-C, --continue` | Resume the most recent session, from any project |
| `--there` | With `--session` or `--continue`, change into the session's original directory first |
| `--chief` | Run the chief of staff, in the chief session and its working directory. The chief runs in one process across every Anvil instance, the chief host, and every `--chief` window attaches to it; when an older standalone `--chief` window holds the chief instead, `--chief` exits naming it (pid, start time, directory, Herdr pane). With `--cwd`, it moves the chief session to that directory, such as when its own was deleted. It refuses `--continue` and any `--session` but the chief's |
| `--fresh` | With `--chief`, start a new chief session; refused while the old one has unclosed leads, or while the chief host runs (stop it with `anvil hosts stop chief`) |
| `--standalone` | Run the agent in this process instead of in the directory's host, as every window did before hosts. `ANVIL_STANDALONE=1` does the same |
| `-y, --yolo[=level]` | Start in yolo mode: `--yolo` is standard, `--yolo=auto` blocks instead of prompting, `--yolo=full` skips every check, `--yolo=false` overrides a config default. Modes belong to the host, so this sets the level for every window on it, and it lasts while windows are attached: once none is, the host returns to its own level. See [Yolo mode](./permissions.md#yolo-mode). |

These work on every command:

| Flag | Meaning |
| --- | --- |
| `-c, --cwd <dir>` | Run as if started in `dir` |
| `-D, --data-dir <dir>` | Use `dir` for project state (logs, workspace config) instead of `.anvil` |
| `-d, --debug` | Debug logging |

When you quit, Anvil prints the `anvil --session <id> --there` command that
brings you back (`anvil --chief` in the chief window).

The chief window holds only the chief session: starting a new session or
switching to another is refused there. Other windows can open the chief
session to read it, but can't write to it, and no window can delete the chief
session or an unclosed lead.

## `anvil run [prompt]`

Runs one prompt without the TUI and prints the answer to stdout. Piped
input is put in front of the prompt:

```bash
anvil run "Explain the use of context in Go"
cat main.go | anvil run "Find the bug in this file"
anvil run --continue "Now add tests for it"
```

| Flag | Meaning |
| --- | --- |
| `-m, --model <model>` | Large model for this run, as `model` or `provider/model` |
| `--small-model <model>` | Small model for this run |
| `--reasoning-effort <level>` | Reasoning effort for this run |
| `-s, --session <id>`, `-C, --continue` | Continue an existing session |
| `-q, --quiet` | Hide the spinner |
| `-v, --verbose` | Print logs to stderr |

`run` always starts with yolo off. Set a provider up in the TUI first.
It can't wake a session to deliver a background result, so a subagent the
orchestrator asks to run in the background runs in the foreground, and its
result says so.

## `anvil session`

| Command | Does |
| --- | --- |
| `list` | Sessions for the current directory. `--all` for every project, `--pinned` for pinned sessions, `--json` |
| `pinned` | Pick a pinned session and resume it in its original directory. See [Pinned sessions](./sessions.md#pinned-sessions). |
| `recover` | List sessions left open by a crash or reboot. See [Sessions](./sessions.md#finding-sessions-after-a-restart-or-force-quit). |
| `show <id>` | Details of one session |
| `last` | The most recent session |
| `rename <id> <title>` | Rename a session; the title stops being regenerated |
| `delete <id>` | Delete a session. Unlike the session picker, it doesn't check for background subagents still running in it |

Most take `--json`.

## Hosts

A plain host runs one directory for one `anvil` executable and data
directory, so a worktree build never drives the installed binary's host. The
chief host runs the chief session and its leads. A host stops by itself after
15 minutes with no window attached and no work left (a running turn or
background call, a shell job kept at quit, a waiting prompt); the chief host
waits while any lead is open. What a stopping host leaves unfinished resumes
in the next host for its directory.

| Command | Does |
| --- | --- |
| `anvil serve` | Run a host. `anvil` starts one when needed, so there's rarely a reason to run it by hand. `--chief` runs the chief host (`--fresh` starts a new chief session); `--yolo` sets the host's permission level |
| `anvil hosts` | List the running hosts: key, pid, state, build, whether busy, queued prompts, shell jobs, directory |
| `anvil hosts ensure` | Print the endpoint JSON of the host for the current directory (or `--cwd`), the host running `--session <id>`, or the chief host (`--chief`), starting it when the caller has a terminal |
| `anvil hosts stop <key\|dir>` | Stop a host as an idle one stops, listing the shell jobs it will kill and asking first. `--yes` skips the question |
| `anvil hosts restart <key\|dir>` | Restart a host in place as `/reload-instance` does, after checking the new binary, listing the shell jobs it will kill and asking first. `--yes` skips the question. A host also restarts by itself for a new install: at once when idle, or 5 minutes after the install while turns run, waiting for running shell jobs |

Stopping a host with windows still attached drains it, and the windows then
start a fresh host for their directory.

### Going back to standalone or an older build

Hosts keep running after their windows close, hold their sessions' runner
claims, and the chief host holds the chief lease, so stop them first:

1. Wait until `anvil hosts` shows no host busy or with queued prompts:
   stopping a host parks its running turns and queued prompts, and only a
   host resumes them, so a standalone window or an older build would leave
   them parked.
2. Run `anvil hosts stop <key>` for each host (`--yes` skips the question).
   The chief host's key is `chief`.
3. Then run windows with `--standalone` (or `ANVIL_STANDALONE=1`), or install
   the older build. A host only restarts onto a binary that can host and carry
   its turns, so installing an older build never takes a running host down,
   but it also won't stop it.

If the older build is already installed, it has no `anvil hosts`, and running
hosts refuse to restart onto it, so stop them by signal: each host's pid is in
`<data dir>/run/*.json` (`anvil dirs` names the data dir; the chief host's is
`chief.json`), and `kill -TERM <pid>` stops it the same way, parking its
running turns where no older build resumes them. An older `anvil --chief`
refused with an unknown holder while a newer client is polling the chief
lease can simply be run again.

## Clients of a running host

These reach a host that already runs and never start one. A client picks the
host with `--pid`, or else the first that matches of: the host it runs under
(an agent's shell), the plain host of its own executable whose directory most
deeply contains the current one, and the chief host.

| Command | Does |
| --- | --- |
| `anvil attach` | Run the TUI against the host. Several attached TUIs can share one host. `--attach-any` allows a different build |
| `anvil api info\|call\|events` | Call the contract directly: `info`, `call <method> [json]`, or stream `events` (`--scopes`, `--since`, `--count`). Calls from processes an agent started may only read, stream, and create or drive their own sessions |
| `anvil review submit` | Send review comments, a JSON array on stdin, to the lead that changed the branch; a stopped lead's chief gets them about it. With no owner, the chief host's chief gets them. `--worktree`, `--branch` default to the current directory's. Editor extensions run this |

## `anvil permissions`

| Command | Does |
| --- | --- |
| `triage` | Propose rules from calls you keep approving. `--days` (7), `--min-count` (5), `--scope global\|workspace`, `--yes` applies the safest tier without asking, `--json` only prints. |
| `stats` | How calls were decided, and how the bouncer is doing. `--days` (30), `--json` |

See [Turning approvals into rules](./permissions.md#turning-approvals-into-rules).

## Everything else

| Command | Does |
| --- | --- |
| `anvil models [term]` | List models from known providers, filtered by `term`; unconfigured providers are marked |
| `anvil mcp auth <server>` | Sign in to an OAuth MCP server. `--force` signs in again even with a valid token. See [MCP OAuth](./configuration.md#oauth). |
| `anvil logs` | Print the last 1000 log lines. `--tail <n>`, `--follow` |
| `anvil dirs` | Show the config and data directories Anvil is using |
| `anvil wtp ...` | Manage git worktrees with the bundled [wtp](https://github.com/Broderick-Westrope/wtp) |
