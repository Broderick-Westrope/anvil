# `anvil serve` Contract v1 Design Doc

**TL;DR:** This fixes the full v1 contract that the client/server build implements. The wire mechanics from the spike stand unchanged. The new parts: a catalogue covering all 116 Workspace methods (`plans/completed/spec-2026-12-17-serve-v1-catalogue.md`), the entities the GUI and Revu need (leads with state, changes and cost; questions with the chief's verdict; `review.submit`), a config projection and server-side replacements for the seam bypasses, the restart outcomes from the upgrade design, and rules that keep a chief per topic possible. The key decision is that the server sends entities and the client works out attention, grouping and "seen", so the contract never encodes one chief or one GUI layout.

**Problem:** The spike (`plans/completed/design-2026-12-16-serve-contract.md`, the "spike design") proved the wire and carried 36 of 116 Workspace methods. Three sources of requirements were left out: the 80 uncarried methods and the seam bypasses the spike report found, the GUI's additions (`tooling/mockups/gui-poc-2026-12-16/contract-comparison.md` in the topics hub), and the restart behaviour from `plans/completed/design-2026-12-17-serve-upgrades.md`. The spike design also assumes a single `--listen` chief, while the chief-per-session trial (week of 21 Dec) may pick several. Building client/server against that leaves each of these open, to be decided ad hoc mid-build.

**Goal:** One contract document set that a builder can implement method by method, where the TUI, the Rune GUI and Revu all fit without wire changes, and the only later changes are additive.

**Scope:**
- In: every Workspace method's fate (carried, reshaped, client-side, host-internal or dropped); new entities and calls for leads, questions, usage and review; the config projection; the skills, commands, MCP, LSP, jobs and prompt-history projections; the multi-client UI rule; restart outcomes on the wire; agent-caller policy, including the Revu exception; topology rules; error reasons; how v1 freezes.
- Out:
  - Wire mechanics: carrier, envelope, journal, revisions, delivery classes, scopes, snapshots, idempotency and read-your-writes stay as spike design §1-19. This doc amends them only where it says so.
  - Restart mechanics: those are the upgrade design. This doc only fixes what clients see.
  - The daemon, several projects per process, TCP and phone, path mapping: each keeps the trigger the spike design gave.
  - `anvil run` and the `anvil session` CLI as clients: unchanged, for the spike design's reasons.
  - GUI-only state: queue grouping, the last-seen time, undo, settle, snooze and pin live in the client and never reach the server.
  - Per-topic chief leases: the chief lease (ADR 0012) allows one chief process. Several chiefs need a lease per topic, which waits for the trial. The contract only has to not block it.

**Constraints:**
- v1 is same host, same user. Paths on the wire are the server's absolute paths, and clients may read files at them.
- The TUI keeps working in-process at every step of the build.
- Old binaries share the DB, so new columns are additive with defaults.
- Agents reach the server only through `anvil api` (no `curl` in the bash tool).
- No secrets cross the wire in either direction except write-only credential calls.

**Design:**

```mermaid
flowchart LR
  subgraph host["Anvil process (--listen)"]
    svc["services"] --> j["journal"]
    j --> srv["api server"]
    srv --> svc
    gh["gh pr view (at turn end and on view)"] --> svc
  end
  tui["TUI (in-process or attach)"] <--> srv
  gui["Rune GUI"] <--> srv
  revu["Revu: anvil review submit"] --> srv
  cli["agents: anvil api"] <--> srv
```

1. **Catalogue.** `plans/completed/spec-2026-12-17-serve-v1-catalogue.md` lists every method, event and entity with its scope, delivery class, who may call it, and the Workspace method it replaces. That file is the contract. This doc says why.

2. **Entities, not views.** The server sends what it knows, and the client derives the rest:
   - The GUI's attention queue is built from pending permissions, open and proposed questions, leads whose last turn failed, and leads with `unseen` set. The server computes `unseen`, because `finished_at` is stored in seconds and the rule needs care (`ChiefLead.EndSeen`, `internal/session/chief_leads.go:46`).
   - "Waiting on lead" means an item the client answered whose lead hasn't read the answer yet: `answer_sent_at` is set while `state` is still open.
   - Seen times, grouping and undo are client state.
   - The server never stores an inbox, item list or layout.
   - This keeps one contract serving the TUI's sidebar, the GUI's queue and a future phone.

3. **Leads are a first-class entity** (`lead`, state class, key `lead:<session_id>`). It joins what `ChiefLeads` returns today with what the GUI needs:
   - `display_state`, `state_since` and `unseen`.
   - `runs_elsewhere`: another live process runs the lead's call.
   - `current_activity {tool, description?}`, the tool the running call is on.
   - `label`: free text the chief sets when it starts the lead. It needs a `label` argument on the chief's `task` call, required for leads, and a column on `leads`. Rows from before the column fall back to the session title.
   - `cost`, `viewed_at`, `finished_at` and `closed_at`.
   - `changes[]`: one per repo the lead changed, with repo, worktree, branch, base, commits ahead, unpushed count, uncommitted count, per-file add and delete counts, and an optional `pr {number, url, state, draft, base, checks}`. No hunks: review happens in Revu.

   The server publishes a lead entity whenever a call, question, session or changes refresh touches it. A 30s sweep in the server recomputes liveness for calls owned by other processes and publishes on change, so a lead whose host process died flips to interrupted with no client polling. This replaces the TUI's own 30s resync. Snapshots carry unclosed leads. `lead.list {include_closed}` reads closed ones.

   Changes are derived on the server (since 21 Dec 2026, a lead's changes are the commits its shells made, found by a reflog tag; see the catalogue spec's `lead.changes[]` section, which supersedes the repos, files and ownership rules below):
   - **Repos:** those containing a path written by a file-writing tool (edit, multiedit, write) in the lead's session or any descendant session, resolved with `git rev-parse --show-toplevel`. Reads don't count. Bash calls don't either, because a bash call with no working dir runs in the process cwd and would list the hub. A lead that changes a repo only through shell commands is missed. That's accepted (Risks).
   - **Files:** only the paths the lead's session tree wrote, with their counts against `base`. A repo several leads touch, such as a topic repo on its default branch, shows only each lead's own files, not the others' edits.
   - **Ownership:** a change on the repo's default branch is flagged `on_default_branch` and never makes its lead the owner for `review.submit`. Review is for branches.
   - **Base:** the PR's base when a PR exists, else the remote's default branch (`refs/remotes/origin/HEAD`). With neither (an unpushed topic repo), `base`, `ahead` and `unpushed` are omitted.
   - **When:** computed for every unclosed lead at startup, then recomputed, `gh pr view <branch> --json` included, when one of the lead's turns finishes and after `lead.mark_viewed`. The refresh runs in the background after the call returns, with at most one in flight per lead and at least 30s between refreshes, because the TUI marks a lead viewed on open, on leave and on each call end. There's no timed polling until stale CI status is seen to matter. Changes live in the chief process's memory, not the DB. A failed or missing `gh` leaves that change's `pr` empty with its `pr_error` set; gh saying the branch has no PR is no error. It never fails the lead.

4. **Lead calls.** Three calls cover the GUI's lead actions. Cancelling a lead is the existing `subagent.cancel`.
   - `lead.message {session_id, text, interrupt?}` does what the TUI does today when Brodie types into a lead (`subagentSteer.send`, `internal/ui/model/subagent_steer.go:334-341`):
     - A running lead gets a steer, and the chief gets the usual "You messaged @handle" notice (`leadSteersNotice`, `internal/agent/lead_questions.go:361`).
     - A stopped lead isn't resumed directly. The text is queued to its chief as "About @handle: <text>" (`forwardToChief`), because the chief is the one who resumes leads. A lead running in another process is treated the same way, as the TUI does today.
     - It returns `{delivered: steer | chief, turn_id?}`.
   - `lead.close` runs exactly what the `lead_close` tool does and returns `{call_id}`. Its refusals map to `not_found`, `lead_closed`, `lead_running`, `lead_open_questions` and `running_elsewhere` (`closableLead`, `internal/agent/lead_close.go:52-80`). Those refusals are untyped tool-refusal text today, so the build gives them typed errors rather than matching strings. That includes the race where a close starts while the lead runs.
   - `lead.mark_viewed` records that a client viewed the lead and refreshes its changes.

   Lead and question calls run in the process that holds the lead's chief, since those code paths read the chief from the process (`chiefID()`, `lead_questions.go:301-309`). Another endpoint answers `wrong_endpoint`, where the code returns `ErrChiefReadOnly` or a wrapped not-found today. Clients send these calls, and `lead.list`, to the endpoint whose `chief_session_ids` contains the lead's `chief_session_id`.

   `lead.start` is deliberately absent: leads start only through the chief (17 Dec). Follow-ups on needs-you items need no new call. A question follow-up is a free-text `question.answer`. A permission follow-up is `permission.answer {decision: deny, reason}`. An error follow-up is `lead.message`, which reaches the chief because a failed lead has stopped.

5. **The chief's verdict on a question.**
   - The `question` entity gains `chief {verdict, reason}`. `verdict` is the chief's *first* action on the question: `answered`, `proposed` or `dismissed`, or absent while it has taken none. The proposal is the existing `proposal` field.
   - The first action matters because it says whether the chief settled the question alone. A proposal Brodie later approves in chat still ends in a chief `question_answer` call, so the last action can't tell the two apart.
   - Filling it needs two new columns (`chief_verdict`, `chief_reason`) and an optional `reason` argument on `question_answer` and `question_propose` (`question_dismiss` has one).
   - `question.list {chief_session_id?, state?, chief_verdict?, since?, limit}` is the GUI's ledger of what the chief settled alone. Overrule is a `lead.message`.
   - `question.answer {id, text}` keeps ADR 0012's DB claim.

6. **Review from Revu.** `review.submit {worktree, branch, comments[{path, line, end_line?, body}], owner_only}` sends review comments to whoever owns that worktree and branch:
   - `path` is relative to the worktree root, and `line` and `end_line` are lines in the working-tree file.
   - **The owner:** only while the worktree is on `branch` and that isn't the default branch, the lead whose session tree wrote a file or (since 21 Dec 2026) made a commit in that exact worktree, matched by git toplevel, so a file in a linked worktree or submodule nested inside it doesn't count. When several did, it's the one with the greatest `state_since`, ties going to the later-listed.
   - A worktree git can't read, or a transcript that can't be read, is an error, never `not_owner`, so `anvil review submit` never moves on to another chief.
   - **Delivery:** the comments are formatted as one message and delivered as `lead.message` would: a steer if the lead runs, else queued to its chief as "About @handle".
   - With no owning lead and `owner_only: false`, the comments go to this endpoint's chief session as a queued prompt.
   - Otherwise the call fails with `not_owner`.

   Revu calls it through `anvil review submit`, which routes in two passes:
   1. Every endpoint in the run dir that reports a chief, with `owner_only: true`. The first acceptance wins.
   2. If none owns it and exactly one chief endpoint exists, that endpoint with `owner_only: false`.

   With several chiefs and no owner, the command fails and lists them, rather than guess. So Revu never needs to know which chief owns a worktree.

   Revu's process has no controlling terminal, so it would count as an agent. The exception: `review.submit`, and nothing else, is allowed when the caller's ancestry reaches a VS Code or Cursor process and no Anvil process. An `anvil` run from an agent inside VS Code's terminal still descends from Anvil and is refused.

7. **Config projection.**
   - `config.get` returns an explicit wire struct (`api.Config`) holding only the fields the UI reads at its `Config()` call sites, plus `has_credential` booleans per provider and MCP server. It's an allow-list, not a copy with secrets removed. The config holds secrets in many places (provider `api_key`, `oauth` and `extra_headers`, MCP `headers`, `env` and `client_secret`, LSP `env`, `tools.web_search.api_key`, `tools.fetch.github_token`), and a new field stays off the wire until someone adds it on purpose.
   - It also returns derived values the UI calls methods for today: the configured providers and models, the selected and recent models, `is_configured`, the effective options and `last_permission_triage`.
   - `config.changed` (state, `project`) carries the same projection after any write by this process. Writes by other processes are picked up on the next `config.reload`, as now.
   - Writes are typed calls. `config.set {scope, key, value}` takes a dotted key from the allow-list in the catalogue, which is exactly what the UI writes today. `provider.set_credential {scope, provider, api_key | oauth_token}` is write-only. `provider.test {provider}` and `provider.has_key {provider}` replace shipping the `Resolver`.
   - Model rebuilds move to the server. Today the UI calls `UpdateAgentModel` after model writes, MCP state changes and an Anthropic auth-mode switch (`ui.go:1123, 2514, 6251, 6324`), and `UpdatePreferredModel` deliberately leaves the rebuild to it (`internal/config/store.go:605-613`). The server now rebuilds after each of those, and after `provider.set_credential`. A write's result carries `rebuild_error` if the rebuild failed.
   - All config writes are human-only.

8. **Bypasses become projections.** Each read the spike report found outside the seam gets a call or a state entity on the server:
   - skills: `skill.list`, `skill.get`, and `skills.changed` replayed in snapshots, which fixes today's lost startup event;
   - commands: `command.list`, the server's user, project and plugin `COMMAND.md` files plus MCP prompts, with `commands.changed`;
   - MCP: `mcp` status entities;
   - LSP: `lsp` status entities with diagnostic counts;
   - jobs: `job` entities;
   - prompt history: `message.list_user {session_id | working_dir}`.

   Command expansion stays in the client, which fetches skill instructions with `skill.get`. Moving expansion to the server would change how the composer builds prompts, for no gain on one host.

   Clipboard, notifications, editor and browser opening, recovery files, herdr and attachment reads stay client-side. They act on server paths, which v1 allows.

9. **Multi-client UI rule.** Any client surface bound to an entity closes or updates when that entity resolves elsewhere:
   - a permission dialog on `permission.resolved`;
   - a question card on a `question` with `answer_sent_at` set;
   - a queue edit on `queue.item_dropped`.

   `already_resolved` shows who won ("answered in another window"). This is the first UI change the build makes, since the spike found the host's dialog left open.

10. **Destructive reads become acknowledged state.** `AgentTakeReturnedSteers` becomes a `returned_steers` entity per root session and `steers.ack {id}`. With two clients, the first reader would otherwise steal the steers from the other.

11. **Restart on the wire** (from the upgrade design, fixed here as contract):
    - `turn.finished` gains `outcome`: `done`, `failed`, `cancelled` or `restarting`. The spike's `reason` and `error` fields stay and carry a failure's reason. The upgrade design's `{reason: restarting}` means `outcome: restarting`. The Go client's `AgentRun` returns `ErrRestarting` for it, which the TUI treats as neither success nor failure, as the upgrade design requires.
    - A new ordered `turn.started {session_id, turn_id, resumes?}` marks each turn's start. A resume may start before a client reconnects, so the session's `busy` state also carries `turn_id`, `resumes` and `running_step_message_id`, and a snapshot shows what's running and what it resumes. `running_step_message_id` also replaces `AgentIsStepRunning` exactly (`runningSteps`, `internal/agent/turn.go`).
    - The `instance` entity carries `draining` while a restart drains. Clients show "Anvil is restarting", and on reconnect they see a new epoch and resync.
    - Deferred tool calls are listed in the session's `deferred_tool_call_ids` until their resume writes results. Clients show them as "waiting for restart", as the upgrade design says the TUI does.
    - A permission prompt withdrawn by the drain resolves with `permission.resolved {outcome: deferred}`, and the dialog closes under §9.
    - A queue that is carried across the restart produces no `queue.item_dropped`. Only work actually discarded does, with `reason: shutdown`.

12. **Topology rules**, so a chief per topic or a daemon needs no wire change:
    - No call implies "the chief". Lead and question calls take IDs, and lists take an optional `chief_session_id`.
    - `info.instance.chief_session_ids` is a list, replacing `chief_session_id`. Run-dir endpoint files carry the same list.
    - A client may hold several endpoints, with one stream and cursor each.
    - **Merging:** entities keyed by IDs unique across processes merge by key: sessions, messages, leads, questions, subagent calls, background tasks and permissions (session UUIDs, question IDs from the shared DB, UUIDs elsewhere).
      - Only the endpoint holding a lead's chief publishes that `lead` entity.
      - Entities backed by DB rows (`session`, `question`, `subagent_call`) carry `updated_at`, and the newest copy wins, so a lagging stream can't overwrite a fresher read.
      - `runs_elsewhere: false` breaks a tie between two copies of a live call.
      - Every other entity is per process (`instance`, `modes`, `config`, `skills`, `commands`, `mcp`, `lsp`, `job`, `queue`, `busy`), and the client keys it by endpoint and key.
    - **Shared-DB reads:** `question.list` and `usage.summary` read the shared DB, so their results are the same at every endpoint. A client calls one endpoint for them, never sums across endpoints. `lead.list` adds changes from the chief's memory, so it goes to the chief's endpoint.
    - No cross-endpoint order is promised. Each entity's updates come from the process that changes it.
    - The GUI discovers endpoints by watching the run dir. A later front process or daemon that owns one sequencer can replace several endpoints, since cursors are opaque.

13. **Agent callers.** The spike's allow-list stands: reads, `events.*`, `client.*`, `session.create`, and `turn.submit`/`turn.cancel` on sessions the agent created. The spike design's open question is settled with no wider agent write access. If the chief needs to change modes or config across windows, that will be a chief tool that goes through the normal permission prompt, added when the need is seen. Revu's single exception is in point 6. Amended 20 Dec 2026: a peer with no terminal still counts as a person when launchd is its parent and its executable file (`proc_pidpath`: its current path, symlinks resolved) is the installed GUI (`Anvil.app/Contents/MacOS/anvil-gui` in `~/Applications` or `/Applications`), because an app LaunchServices starts never has a terminal, so every GUI write was refused; getting past the path pin takes putting a program at the installed GUI's path, and release GUI builds write only on input (synthetic events, which need Accessibility permission, are the residual). Only cgo builds on macOS read the path (`task install`); release and nix builds use `CGO_ENABLED=0` and still count the app as an agent.

14. **Freezing v1.** `protocol: 1` is frozen once the TUI runs on the contract in attach mode for the core flows. After that, changes are additive only: new methods, new optional fields, new event types (clients skip unknown types, as parts already do). A removal or a change of meaning bumps the protocol. Go clients re-exec on a new build, so no older protocol is served. The GUI, built separately, checks `info.protocol` on connect and refuses a protocol it doesn't speak, with a message saying to update it.

**Decisions:**
- **Leads as their own entity, not derived by clients from subagent calls and questions:** the TUI and the GUI both need display state, age, unseen and current tool. Deriving them twice, in Go and in Rust, would drift: `EndSeen`'s seconds-to-ms rule is already one subtle case. Declined: a client-side join, because the server already computes liveness (`CallOwnedElsewhere`) and the client can't.
- **`lead.message` keeps today's TUI semantics (steer, or forward to the chief), not a direct resume:** the TUI forwards text for a stopped lead to the chief on purpose, since the chief resumes leads. This keeps one behaviour across the TUI, the GUI and Revu. It changes the 17 Dec mock's Revu routing, where a lead in review resumed directly. Now the chief resumes it after one chief turn. Declined: a direct resume as the chief's call. It would bypass the chief's view of its leads, and two clients would behave differently for the same gesture. Also declined: separate `lead.steer` and `lead.resume`, which push the state check into every client, racing with the lead finishing.
- **Changes on the lead entity, not a `diff.get` call:** once review moved to Revu, the GUI needs only metadata, and it needs it on every queue row (PR icons), not on demand. Declined: `diff.get` with hunks, because nothing consumes the hunks.
- **Changes refresh on events, not on a timer:** PRUNE.md left CI status for later, and a refresh at turn end and on view covers review. Declined: polling `gh` once a minute per lead with an open PR, because no need has been seen.
- **Revu goes through `anvil review submit`, not its own socket client:** endpoint discovery, the two-pass routing and the agent check then live in one Go place. Revu stays a thin extension. Declined: Revu speaking HTTP over the socket from Node, which duplicates discovery.
- **Config as an allow-listed projection with allow-listed writes, not per-field methods:** the UI reads about 48 config sites. One projection plus `config.changed` carries them all. Typed allow-listed writes keep `any`-typed writers off the wire. Declined: shipping `*config.Config` minus a deny-list of secret fields, since review found five secret fields the first deny-list missed. Also declined: a method per field (about 30 methods for one shape).
- **`chief_session_ids` as a list though a process holds one chief today:** a chief per topic or a daemon would otherwise change the type of a frozen field. The list costs nothing now.
- **Command expansion stays client-side:** on one host it needs only `skill.get`. Server-side expansion is the path-mapping problem in disguise and waits for the same trigger.
- **The client works out attention:** the server knows the facts but not the layout. The 17 Dec prune also removed every GUI element that would have needed server-side inbox state.
- **No wider agent writes:** gating `anvil api` by command text is easy to slip past, so the safe extension is a chief tool behind a prompt. The spike design's open question is closed this way.

**Risks and Tradeoffs:**
- Deriving changes from file-writing tools misses repos a lead changed only through shell commands (generators, `git -C /other/repo`). Resolved 21 Dec 2026 by the reflog tag (catalogue spec). Accepted for v1, because leads edit in their own worktree. It's wrong if review rows are seen missing repos. Then bash calls with an explicit working dir are added.
- PR state and CI checks go stale between refreshes. It's wrong if Brodie acts on stale checks, and then a timer for leads with open PRs follows.
- Several endpoints with no shared order is fine while each entity's updates come from one process. A lead's call run by a process other than its chief's appears at both endpoints, and `updated_at` then `runs_elsewhere` pick one. It's wrong if that rule is seen flickering, and then a front process with one sequencer moves up.
- A question's verdict is the chief's first action, so when Brodie tells the chief in chat what to answer and the chief answers without proposing first, the ledger counts it as settled by the chief alone. Accepted: the ledger is a review aid, not an audit.
- `lead.message` to a stopped lead costs a chief turn before the lead resumes, including for Revu comments. It's wrong if that latency or cost is felt, and then the direct-resume option in Decisions comes back.
- Config written by another process stays stale until `config.reload`, as today.
- A chief on an older binary answers without recording a verdict, and an older binary returning an unread answer doesn't clear one, so the ledger can miss or overstate the chief's answers until every window runs this build. Accepted: the ledger is a review aid.
- The Revu exception trusts process ancestry. A same-user process started under VS Code can submit review comments to a lead. That has the same threat model as the agent check: it stops accidents, not a determined local process.
- Freezing at "TUI on attach for core flows" could freeze before the GUI exercises lead calls. The GUI's needs are all additive to what's here, so that's acceptable.

**Success Criteria:**
- [ ] The catalogue gives every one of the 116 Workspace methods exactly one fate, and every carried or reshaped method names its call and its human/agent access.
- [ ] Every GUI addition in `contract-comparison.md` and its 17 Dec addendum maps to a catalogue entry, or is marked client-side or dropped with a reason.
- [ ] Every roadblock and bypass in the spike report maps to a catalogue entry or a point above.
- [ ] Every client-visible behaviour in the upgrade design (outcomes, `turn.started`, draining, deferred calls, carried queues) appears in the catalogue.
- [ ] Nothing in the catalogue assumes a single chief or a single endpoint.
- [ ] No catalogue entry sends a secret to a client.

**Context Files:**
- `plans/completed/spec-2026-12-17-serve-v1-catalogue.md`: the catalogue itself.
- `plans/completed/design-2026-12-16-serve-contract.md`: wire mechanics §1-19, unchanged.
- `plans/completed/report-2026-12-16-serve-contract-spike.md`: the coverage table and roadblocks this closes.
- `plans/completed/survey-2026-12-16-serve-contract-inventory.md`: per-method detail, bypasses (§5), closures (§4).
- `plans/completed/design-2026-12-17-serve-upgrades.md`: restart behaviour.
- `internal/api/`, `internal/workspace/apiserver/`: the spike's types, methods and reasons to extend.
- `internal/agent/lead_close.go`, `lead_questions.go`, `task_tool.go`: the chief tools whose behaviour the lead and question calls reuse.
- Topics hub `tooling/mockups/gui-poc-2026-12-16/contract-comparison.md` and `visual/blend.html`: the GUI's needs.
