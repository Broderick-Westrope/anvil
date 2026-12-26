# Anvil Development Guide

## Layout

`ls internal` lists the packages. They form layers (cmd, ui, workspace, app, agent, then everything else), enforced by the depguard rules in `.golangci.yml`.

- When a lower package needs something from a higher one, inject it from the caller or move the code down; never add a depguard exclusion.
- A function over gocognit's limit mixes concerns or grows a branch per feature: give it a different shape (a lookup table, a state machine, a type that owns the rules), not single-use helpers. Some upstream-shaped TUI functions stay over on purpose; see `docs/adr/0003-ui-complexity.md`.
- When a term is unclear, check `GLOSSARY.md`; before changing a hard-to-reverse design, check `docs/adr/`.
- `gui/` is the Rust GUI, a client of the serve contract with its own Cargo workspace; read `gui/AGENTS.md` before changing it or the contract it reads.

## Gotchas

- Config is read and written through a `*config.ConfigStore` the caller passes in, never global state.
- A prompt submitted to the chief that the user didn't type must set `QueuedInput.Untyped`, and a message he sent a stopped lead `QueuedInput.Forwarded`, or leads its run starts say "You asked" with the wrong text (`internal/agent/lead_asked.go`); anything that carries a queued input (the wire, the reload handoff) must carry both.
- Hooks run before permission checks.
- Every section `taskCall.response` appends after a subagent's report must be listed in `appendedSections` (`internal/agent/report_text.go`) in its place, last appended first, or `lead.artifacts` mines PR links from the steers, follow-ups and jobs it quotes as if the subagent wrote them.
- Only a landed compaction (`Message.LandedCompaction`, one holding its `CompactionContent`) cuts the context; a failed or unfinished summary leaves a `compaction`-typed placeholder that must not, so never test `MessageType` alone.
- Nothing tracks per-branch MCP enable state; old sessions' `mcp_toggle` messages still decode but nothing reads them.
- `repairToolCall` must stay on the `AgentStreamCall` in `internal/agent/turn.go`: fantasy's `Stream` ignores an agent-level repair function.
- The MCP route map is fixed once per process; never let a connect, renewal or reload change it (`docs/adr/0007-mcp-tool-catalogue.md`).
- Fantasy normalises `Info().Parameters` in place, so the MCP registry keeps each tool's parameters normalised on a private copy.
- The orchestrator's `<Agents>` block reads config, never the route map or connection state, so the prompt never changes mid-process.
- Every code path that reads an LSP client must call `Manager.Touch(name)`, or idle reaping stops an active client.
- People run many Anvil instances at once, so per-instance memory multiplies; share it by the cheapest mechanism that meets a measured need (`docs/adr/0005-cross-instance-sharing.md`).
- Never test against the user's default Herdr session; the isolated-session recipe is in `plans/completed/design-2026-10-08-herdr-integration.md`.
- Only a TUI window may hold the terminal's Program Resume token (`OSC7577_TOKEN`, `internal/termstatus`): `reload.CaptureStartup` strips it from the environment and `StartupEnv`, so every child starts without it, and only an exec that replaces the window passes it on (`reload.ReplacementEnv`). A process that keeps it can register a command the terminal runs as the user after a restart.
- Never test against the user's real hosts: anything that can start or reach a host runs with a sandbox `ANVIL_GLOBAL_DATA` (`scripts/tui-test.sh --hosts`). Hosts are on by default, so a test of standalone behaviour passes `--standalone` or sets `ANVIL_STANDALONE=1`.
- A host is one `anvil serve` per (executable, data dir, directory), plus one chief host whose host lock is the chief lease. Only a held host lock (`hosts.Running`) proves a host exists, never its endpoint file or pid (`docs/adr/0014-hosts.md`).
- A host's endpoint file is written by `anvil serve` (its starting or restarting record) until `Server.ListenHost` writes the first ready record, then only by `ListenHost`'s rewrite loop (state through `Listening.SetState`); a write from anywhere else after that is overwritten by the next rewrite.
- A restart's drain kills only published shell jobs and holds foreground shells from becoming jobs on the process-wide shell manager until `ResumeAfterRestart` lifts it; a drain that ends in neither exec, exit nor `ResumeAfterRestart` leaves every later job killed on publish (`plans/completed/design-2026-12-20-restart-while-busy.md`).
- A model chosen in an instance (ctrl+l) is pinned in memory and outranks the config files, so anything that replaces the process must pass the pins on, as restarts and reloads do through `reload.Passed.Models`.
- A host stops or restarts only through the restart drain, which leaves resume markers and carried prompts for the next host of its directory, and a restart passes its host lock across the exec; releasing and retaking the lock lets a client start a second host in the gap.
- When you change the branch-summary prompt or its serialisation, run the live eval: `ANVIL_BRANCH_SUMMARY_EVAL=1 go test ./internal/agent -run TestBranchSummaryEval -v`.
- Each OAuth exchange revokes the access token before it, and every session in a process shares one login, so a 401 refreshes only through `RefreshRejectedOAuthToken` with the token the failed request sent (`turn.sentAuthToken`, `runState.sentAuthToken`), never a model's current token, which another session may already have replaced.
- A serve-socket peer with no terminal is an agent unless launchd is its parent and `lineage.Executable` (libproc, so cgo builds only) is the installed GUI's exact path (`apiserver.classifyPeer`); a GUI run any other way, or talking to a host built without cgo, is an agent.
- Git that Anvil runs itself on a repo agents write takes `gitsafe.Config` before its subcommand, and `gitsafe.ReadEnv` for reads, so the repo's config can't run commands in Anvil's process and a read never takes a lock a lead's git needs.
- Secret masking stops accidental echoes, not an agent set on leaking (encodings and splits get past it).
- A secrets detector knows real credentials, so tests pass `newSecretsDetector` a fixed environ, isolate `HOME` and config, and never print a detector.
- Cache usage metrics are observation only: nothing reads `step_usage` at runtime, and cache-miss classification lives in SQL in the `anvil-cache-triage` skill, not in Go.
- The chief's 1-hour prompt cache is a stopgap until fantasy takes a TTL: its turns and warm summaries mark requests with `hourCacheHeader`, and `hourCacheTransport` rewrites the SDK's exact `cache_control` bytes; such requests record `anthropic_ephemeral_1h` at a write price of 2x input. A 400 on the rewritten body is resent plain, and a 200 then turns the hour off for the process; the run under way stays priced at 1h. Delete both once fantasy can send the TTL itself.
- Prompt changes edit the orchestrator cassettes in `internal/agent/testdata` in place (YAML escapes `'` as `''`).
- A background task call's result and a lead question's notice reach their session only through `noticeRouter.store` (from `deliverNotices` or a carry), which claims `subagent_calls.notified_at` or `lead_questions.notified_at` in the transaction that creates the notice (`message.Service.CreateClaimed`); deliver one any other way and it can arrive twice across processes. `ResultUpdate` notices have no row and aren't claimed, so they stay in this process (`docs/adr/0012-chief-lease-and-question-claims.md`).
- A lead's job events wake the lead only through `coordinator.WakeLead`, which the job waker asks first for any session with a pending job event, from any instance, since only the chief-lease holder wakes leads; give a lead's jobs to its chief (`settleLeadJobs`) only when nothing will wake it.
- The chief and lead tables (`chief_session`, `leads`, `lead_questions`) and `session_runners` store Unix milliseconds, while `subagent_calls` and the older tables store seconds; convert before comparing across them.
- A failed run is reported once: admission reports the user turns it started itself (`reportUnwatched`), and `coordinator.reportFailure` reports the rest; both decide by `submissionOwner.unwatchedUserTurn` and skip a run that `endedWithoutFailure` (finished, or stopped by a restart's drain with `ErrRestarting`), so change those predicates, not one side.
- Migrations must stay additive and idempotent (`IF NOT EXISTS`, or for a column, which SQLite can't guard, a column no other migration adds): goose runs with allow-missing, so it applies a migration older than the newest applied one, and opening a database holds `<db>.migrate.lock` so two processes never migrate it at once (`docs/adr/0013-apply-missing-migrations.md`). Never edit a migration once any build may have run it, a local branch build included, since every build migrates the shared `~/.local/share/anvil/anvil.db`: goose skips it there. Opening a database, and a host before it drains, adds the tables and columns such an edit left out (`db.RepairSchema`), and CI fails a PR that edits a migration on `main`.
- Work submitted with `yields` (the chief's idle compaction) is cancelled by a prompt for its session, an admitted wake, a hold or a restart drain (another exclusive submission is refused busy instead), so it must leave nothing behind when cancelled or failed: its summary drops its placeholder either way (`summaryRun.recordFailure`).
- A drain that can't save a stopped turn's resume marker keeps it in memory (`restart.Store` held markers) and fails, so the restart resumes the turn in place rather than exec without it; the next drain writes held markers to the table first.
- A session runs in one process: admission claims its `session_runners` row before admitting top-level work (`admission.claimRunner`) and releases it once the session has no run and nothing queued; awaited submissions (task calls' child sessions, `RunInSession`) never claim, and work in a session another live process holds fails with `agent.WrongHostError` (wire reason `wrong_host`).
- Judge whether another Anvil process is alive with `jobstore.InstanceDead` (pid, start token, and a stale heartbeat only when there's no token), never by heartbeat alone: after a laptop sleep every heartbeat is stale.
- A lead's commits are the HEAD reflog entries its shells' committing git commands tag with `GIT_REFLOG_ACTION=<command> anvil[<root session>]` (`shell.reflogTagHandler`, read by `apiserver.commitsIn`). Tag only commands that make commits, and keep git's command word first: git builds `@{-N}` and `git checkout -` from checkout entries' messages, and hooks match `$GIT_REFLOG_ACTION` on `rebase*`. Git run through a script, `env`, `bash -c`, an alias or on Windows isn't tagged. The server reads `logs/HEAD` itself rather than `git log -g`, which drops each entry's old commit, the only way to tell a commit from a move onto one; every field read from it is agent-written, so validate it before it reaches a git argument.
- On a tool row or in its drill-in, `o` opens only passive types whose bytes sniff as that type (`openTypes`), because the model chose the path and may have written the file. The GUI mirrors this rule in `gui/src/paths.rs` (`OPEN_TYPES`, `plain_text`); change both together.

## Build and test

- `task --list` shows the build, test, lint and format tasks. `go test ./<pkg> -update` regenerates golden files.
- Install: `task install` from the root checkout once the change is on `main`; a GUI change also needs `task install-gui` (macOS).
- After a behaviour change passes unit tests, build the binary and drive it through the `terminal` MCP to confirm it works in a real session; load the `tui-manual-testing` skill for how.
- Before pushing Go changes, run `scripts/mutation-check.sh origin/main` and add tests for any mutant it lists; each survivor's gap line says what its tests are missing (`input`: a case with the value it names; `propagation`: a test already changes the value but checks nothing it affects). It runs [Chimera](https://github.com/Broderick-Westrope/chimera) on the Go lines the branch changes, takes seconds for a small change and a few minutes for a large one, and is the same script the CI `mutation` check runs. Re-check one mutant after adding a test with `go run github.com/Broderick-Westrope/chimera/cmd/chimera@v0.3.1 run --mutant '<id>' ./<package>`.

## Merge gates

- `main` requires `build` and `lint` on Ubuntu, macOS and Windows, `mutation`, `govulncheck` and `gui`. Never bypass a failing check, merge with `--admin`, or change the ruleset to get a PR in.
- `scripts/ci-code-changed.sh` lets Markdown-only PRs skip the checks (bar Ubuntu `lint`'s `scripts/check_work_terms.sh`, which always runs), and splits Go from `gui/` so each side's PRs skip the other's jobs; if something starts embedding or testing root, `plans/` or `docs/` Markdown, or Go starts reading `gui/`, narrow it in the same PR.
- Fix a failing `mutation` check by adding or tightening tests until each listed mutant makes a test fail, never by weakening the code or config.
- Mutants on package-level `const` declarations and `switch` case expressions are judged like any other, so pin those values with a test. CI doesn't mutate files the Linux runner doesn't build (`_darwin.go`, `_windows.go`), so keep platform files down to the system call.
- A FLAKY mutant means its tests fail even without it, or never reach it when run alone; fix the test, not the code. A disagreement between Chimera's two engines fails the check and is a Chimera bug: tell the user rather than working around it.
- Leave capacity hints out of `make` unless a benchmark shows they matter: their arithmetic mutants can't be killed.
- Sort map keys before building output from a map: random order makes mutants flaky and breaks prompt caching.
- When a mutant can't be killed because it doesn't change behaviour, ask the user before adding the `mutation-exempt` label, and explain in the PR description why each remaining mutant is equivalent.

## Code style

- Mark tests parallel with `t.Parallel()`.
- JSON field names are snake_case.
- Isolate `HOME` and `PATH` with `t.Setenv` when the code under test could find real credentials, such as the Claude CLI's.
- Own-line comments start with a capital letter; wrap comments at 78 columns.
- Fixtures, examples, prompts and docs use fictional projects (`tally`, `ferry`, `tidepool`, `studio-site`), never the maintainer's employer, its systems, tickets or colleagues: the repo is public. `scripts/check_work_terms.sh` (in `task lint` and on every PR, Markdown-only ones included) checks a few public names; add internal ones locally to the untracked `.git/info/work-terms`.

## Committing

- Work and commit in a linked worktree on a feature branch, never in the root checkout; follow the builtin `using-git-worktrees` skill.
- Keep commit messages to one line, not counting attribution; add a body only when the context is truly necessary.
- Land a feature's docs in the PR that ships it: move its design doc and plans from `plans/` to `plans/completed/`, update every link to them, and make the `AGENTS.md`, `GLOSSARY.md` and ADR changes there too.

## TUI

Read `internal/ui/AGENTS.md` before working on the TUI.
