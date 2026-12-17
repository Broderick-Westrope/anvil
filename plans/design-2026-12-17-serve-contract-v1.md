# `anvil serve` Contract v1 Design Doc

**TL;DR:** This fixes the full v1 contract that the client/server build implements. The wire mechanics from the spike stand unchanged. The new parts: a catalogue covering all 116 Workspace methods (`plans/spec-2026-12-17-serve-v1-catalogue.md`), the entities the GUI and Revu need (leads with state, changes and cost; questions with the chief's verdict; `review.submit`), a config projection and server-side replacements for the seam bypasses, the restart outcomes from the upgrade design, and rules that keep a chief per topic possible. The key decision is that the server sends entities and the client works out attention, grouping and "seen", so the contract never encodes one chief or one GUI layout.

**Problem:** The spike (`plans/design-2026-12-16-serve-contract.md`, the "spike design") proved the wire and carried 36 of 116 Workspace methods. Three sources of requirements were left out: the 80 uncarried methods and the seam bypasses the spike report found, the GUI's additions (`tooling/mockups/gui-poc-2026-12-16/contract-comparison.md` in the topics hub), and the restart behaviour from `plans/design-2026-12-17-serve-upgrades.md`. The spike design also assumes a single `--listen` chief, while the chief-per-session trial (week of 21 Dec) may pick several. Building client/server against that leaves each of these open, to be decided ad hoc mid-build.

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
    gh["gh pr view (polled for leads in review)"] --> svc
  end
  tui["TUI (in-process or attach)"] <--> srv
  gui["Rune GUI"] <--> srv
  revu["Revu: anvil review submit"] --> srv
  cli["agents: anvil api"] <--> srv
```

1. **Catalogue.** `plans/spec-2026-12-17-serve-v1-catalogue.md` lists every method, event and entity with its scope, delivery class, who may call it, and the Workspace method it replaces. That file is the contract. This doc says why.

2. **Entities, not views.** The server sends what it knows, and the client derives the rest:
   - The GUI's attention queue is built from pending permissions, open and proposed questions, leads whose last turn failed, and leads that are done but unviewed (`finished_at > viewed_at`).
   - "Waiting on lead" means an item the client answered whose lead hasn't read the answer yet: `answer_sent_at` is set while `state` is still open.
   - Seen times, grouping and undo are client state.
   - The server never stores an inbox, item list or layout.
   - This keeps one contract serving the TUI's sidebar, the GUI's queue and a future phone.

3. **Leads are a first-class entity** (`lead`, state class, key `lead:<session_id>`). It joins what `ChiefLeads` returns today with what the GUI needs:
   - `display_state` and `state_since`.
   - `current_activity {tool, summary, since}`, from the running call's last step.
   - `label`: free text the chief sets when it starts the lead. It needs a new optional `label` argument on the chief's `task` call and a column on `leads`.
   - `cost`, `viewed_at`, `finished_at` and `closed_at`.
   - `changes[]`: one per repo the lead changed, with repo, worktree, branch, base, commits ahead, unpushed count, uncommitted count, per-file add and delete counts, and an optional `pr {number, url, state, draft, checks}`. No hunks: review happens in Revu.

   The server publishes a lead entity whenever a call, question, session or changes refresh touches it. That replaces the TUI's 30s resync.

   Changes are derived on the server. The repos come from the working directories and paths of the lead's tool calls, resolved with `git rev-parse --show-toplevel`. The figures are recomputed when a lead's turn finishes. The PR block is fetched with `gh pr view <branch> --json` only for leads that are done and unviewed or have an open PR, at most once a minute per lead. A failed or missing `gh` leaves `pr` empty with `pr_error` set. It never fails the lead.

4. **Lead calls.** Four calls cover the GUI's lead actions:
   - `lead.message {session_id, text, interrupt?}` steers a running lead, as `AgentSteerSubagent` does. On an idle, done or failed lead it resumes the lead in the background with that text, as the chief's call, so the result reaches the chief as a notice, like any lead result.
   - `lead.cancel` cancels the lead's running call.
   - `lead.close` runs exactly what the `lead_close` tool does, with the same refusals mapped to reasons.
   - `lead.mark_viewed` records that a client viewed the lead.

   `lead.start` is deliberately absent: leads start only through the chief (17 Dec). Follow-ups on needs-you items need no new call. A question follow-up is a free-text `question.answer`. A permission follow-up is `permission.answer {decision: deny, reason}`. An error follow-up is `lead.message`.

5. **The chief's verdict on a question.**
   - The `question` entity gains `chief {verdict, proposal, reason}`, with verdict one of `answered`, `proposed`, `dismissed` or `open`. It also gains `answered_by` (`chief` or `human`).
   - Filling them needs an optional `reason` argument on `question_answer` and `question_propose` (`question_dismiss` has one), plus two new columns.
   - `question.list {chief_session_id?, state?, answered_by?}` is the GUI's ledger of what the chief handled. Overrule is a `lead.message`.
   - `question.answer {id, text, source?}` keeps ADR 0012's DB claim. `source` (`accepted`, `edited` or `own`) is stored for audit only.

6. **Review from Revu.** `review.submit {worktree, branch, comments[{path, line, body}]}` routes to the owner of a change whose worktree and branch match:
   - A running lead gets the comments formatted as one steer.
   - An idle lead is resumed with them, as `lead.message`.
   - With no owning lead, the chief session gets them as a queued prompt.
   - With no chief, the call fails with `not_owner`.

   Revu calls it through `anvil review submit`. That command tries the endpoints in the run dir that report a chief, and stops at the first that doesn't answer `not_owner`. So several chiefs work without Revu knowing which one owns the worktree.

   Revu's process has no controlling terminal, so it would count as an agent. The exception: `review.submit`, and nothing else, is allowed when the caller's ancestry reaches a VS Code or Cursor process and no Anvil process. An `anvil` run from an agent inside VS Code's terminal still descends from Anvil and is refused.

7. **Config projection.**
   - `config.get` returns the merged config as JSON, with every secret-bearing field removed and replaced by a `has_<field>` boolean. The removed fields: provider `api_key` and `oauth`, MCP `headers` and `env`, and `env`.
   - It also returns derived values the UI calls methods for today: the configured providers and models, the selected models, `is_configured`, and the effective options.
   - `config.changed` (state, `project`) carries the same projection after any write by this process. Writes by other processes are picked up on the next `config.reload`, as now.
   - Writes are typed calls. `config.set {scope, key, value}` covers dotted keys on a server-side allow-list (TUI options, models, MCP enable flags, permission triage time). `provider.set_credential {scope, provider, api_key | oauth_token}` is write-only. `provider.test {provider}` and `provider.has_key {provider}` replace shipping the `Resolver`.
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
    - `turn.finished` carries `outcome`: `done`, `failed`, `cancelled` or `restarting`, with `error` when failed.
    - A new ordered `turn.started {session_id, turn_id, resumes?}` lets a client waiting on a drained turn follow its resume.
    - The `instance` entity carries `draining` while a restart drains. Clients show "Anvil is restarting", and on reconnect they see a new epoch and resync.
    - Deferred tool calls appear as tool calls with no result until the resume writes one. Clients render them as running.
    - A queue that is carried across the restart produces no `queue.item_dropped`. Only work actually discarded does, with `reason: shutdown`.

12. **Topology rules**, so a chief per topic or a daemon needs no wire change:
    - No call implies "the chief". Lead and question calls take IDs, and lists take an optional `chief_session_id`.
    - `info.instance.chief_session_ids` is a list, replacing `chief_session_id`. Run-dir endpoint files carry the same list.
    - IDs are unique across processes: session UUIDs, and question IDs from the shared DB.
    - A client may hold several endpoints, with one stream and cursor each. It merges the endpoints' entities by ID. No cross-endpoint order is promised or needed, because each session is hosted by exactly one endpoint at a time.
    - The GUI discovers endpoints by watching the run dir. A later front process or daemon that owns one sequencer can replace several endpoints, since cursors are opaque.

13. **Agent callers.** The spike's allow-list stands: reads, `events.*`, `client.*`, `session.create`, and `turn.submit`/`turn.cancel` on sessions the agent created. The spike design's open question is settled with no wider agent write access. If the chief needs to change modes or config across windows, that will be a chief tool that goes through the normal permission prompt, added when the need is seen. Revu's single exception is in point 6.

14. **Freezing v1.** `protocol: 1` is frozen once the TUI runs on the contract in attach mode for the core flows. After that, changes are additive only: new methods, new optional fields, new event types (clients skip unknown types, as parts already do). A removal or a change of meaning bumps the protocol. Clients re-exec on a new build, so no older protocol is served.

**Decisions:**
- **Leads as their own entity, not derived by clients from subagent calls and questions:** the TUI and the GUI both need display state, age and current tool. Deriving them twice, in Go and in Rust, would drift. Declined: a client-side join, because the server already computes liveness (`CallOwnedElsewhere`) and the client can't.
- **`lead.message` as one call for steer and resume:** the GUI's single follow-up box and Revu's routing both need "deliver this to the lead, whatever its state". Splitting it means every client re-implements the state check, racing with the lead finishing. Declined: separate `lead.steer` and `lead.resume`, as the POC comparison proposed.
- **Changes on the lead entity, not a `diff.get` call:** once review moved to Revu, the GUI needs only metadata, and it needs it on every queue row (PR icons), not on demand. Declined: `diff.get` with hunks, because nothing consumes the hunks.
- **Revu goes through `anvil review submit`, not its own socket client:** endpoint discovery, the multi-chief loop and the agent check then live in one Go place. Revu stays a thin extension. Declined: Revu speaking HTTP over the socket from Node, which duplicates discovery.
- **Config as a redacted projection with a write allow-list, not per-field methods:** the UI reads about 48 config sites. One projection plus `config.changed` carries them all. Typed allow-listed writes keep `any`-typed writers off the wire. Declined: shipping `*config.Config` (it leaks secrets) or a method per field (about 30 methods for one shape).
- **Command expansion stays client-side:** on one host it needs only `skill.get`. Server-side expansion is the path-mapping problem in disguise and waits for the same trigger.
- **The client works out attention:** the server knows the facts but not the layout. The 17 Dec prune also removed every GUI element that would have needed server-side inbox state.
- **No wider agent writes:** gating `anvil api` by command text is easy to slip past, so the safe extension is a chief tool behind a prompt. The spike design's open question is closed this way.

**Risks and Tradeoffs:**
- Deriving changes from tool-call paths misses repos a lead changed only through shell commands run elsewhere (`git -C /other/repo commit`). Accepted for v1, because leads work in their own worktree. It's wrong if review rows are seen missing repos.
- Polling `gh` costs API rate and wall time. It's bounded to leads in review and once a minute each. It's wrong if Brodie keeps many leads with open PRs, and then webhooks or a longer interval follow.
- Several endpoints with no shared order is fine for entities hosted by one endpoint each. It breaks if a session ever moves between hosts while clients watch. Then a front process with one sequencer moves up.
- Config written by another process stays stale until `config.reload`, as today.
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
- `plans/spec-2026-12-17-serve-v1-catalogue.md`: the catalogue itself.
- `plans/design-2026-12-16-serve-contract.md`: wire mechanics §1-19, unchanged.
- `plans/report-2026-12-16-serve-contract-spike.md`: the coverage table and roadblocks this closes.
- `plans/survey-2026-12-16-serve-contract-inventory.md`: per-method detail, bypasses (§5), closures (§4).
- `plans/design-2026-12-17-serve-upgrades.md`: restart behaviour.
- `internal/api/`, `internal/workspace/apiserver/`: the spike's types, methods and reasons to extend.
- `internal/agent/lead_close.go`, `lead_questions.go`, `task_tool.go`: the chief tools whose behaviour the lead and question calls reuse.
- Topics hub `tooling/mockups/gui-poc-2026-12-16/contract-comparison.md` and `visual/blend.html`: the GUI's needs.
