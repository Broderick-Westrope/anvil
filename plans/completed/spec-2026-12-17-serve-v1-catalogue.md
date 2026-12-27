# `anvil serve` v1 Catalogue

The contract the client/server build implements. Reasoning is in `plans/completed/design-2026-12-17-serve-contract-v1.md` (the "v1 design"). Wire mechanics (carrier, envelope, journal, classes, scopes, snapshots, idempotency, read-your-writes) are `plans/completed/design-2026-12-16-serve-contract.md` §1-19 (the "spike design"). The spike already carries the rows marked **spike**. Rows marked **reshaped** exist in the spike in a different shape, which v1 replaces.

**Access:**
- **read**: anyone, agents included.
- **agent**: agents may call it on sessions their own client ID created.
- **human**: never agents (`forbidden`).
- **revu**: human, plus callers whose ancestry reaches VS Code or Cursor and no Anvil (v1 design §6).

All calls are `POST /v1/call/{method}`. `GET /v1/info` and `GET /v1/events` are as in the spike design.

## 1. Workspace methods (121)

Each method has one fate:
- **call**: a method on the wire.
- **entity**: the client reads a state entity from its store.
- **client**: computed in the client library.
- **host**: internal to the serving process, not on the wire.
- **dropped**: with a reason.

### Sessions (10)

| Workspace method | Fate | Wire | Access |
|---|---|---|---|
| `CreateSession` | call | `session.create {title}` **spike**. A chief window refuses with `chief_window` | agent |
| `GetSession` | call | `session.get {id}` **spike** | read |
| `ListSessions` | call | `session.list {working_dir?}` **spike** (`""` = all projects) | read |
| `SaveSession` | call | `session.rename {id, title, custom: true}`. Its only UI caller saves an edited title (`dialog/sessions.go` `updateSessionCmd`) | human |
| `RenameSession` | call | `session.rename {id, title, custom}` | human |
| `SetSessionPin` | call | `session.pin {id, pinned, note?}` | human |
| `DeleteSession` | call | `session.delete {id}` | human |
| `CreateAgentToolSessionID` | client | `messageID$$toolCallID`, a client library function | - |
| `ParseAgentToolSessionID` | client | same | - |
| `ChiefSessionID` | entity | `instance.chief_session_ids` (a list, v1 design §12) | read |

### Messages (7)

| Workspace method | Fate | Wire | Access |
|---|---|---|---|
| `ListMessages` | call | `message.list {session_id}` **spike** | read |
| `ListUserMessages` | call | `message.list_user {session_id}` | read |
| `ListUserMessagesByWorkingDir` | call | `message.list_user {working_dir}` | read |
| `GetBranchPath` | call | `message.branch_path {session_id, leaf_id, call_id?, before?, limit?}`. Flushes the session first, unlike today, so its result carries a cursor like `message.list`. Since 26 Dec, `limit` above 0 reads a window of the session's branch instead (one above 500 reads 500; 0 or less reads the whole branch, as without it): the newest `limit` messages of the branch ending at `leaf_id` (by default the session's current leaf), or, with `before` (a message on that branch, at any depth since 27 Dec, else `bad_request`), of those before it. A window that doesn't hold the branch's start is cut where it can be read: at its first turn start, by the TUI's turn fold rule (`message.StartsTurn`, metadata entries passed over), when that lies in its oldest half; otherwise only its leading tool-result and metadata (`system`) messages are dropped, so it never opens on a tool result without its call. A window holding nothing else is kept whole. Since 27 Dec, `call_id` (one of `runs`, else `bad_request` since 28 Dec) narrows the window to that run's messages on the branch, by the same attribution as each message's `call_id`: the newest `limit` of them, or of those before `before` (which pages back within the run), cut as any window; `has_earlier` then says the run holds earlier messages, whatever precedes it on the branch. `call_id` or `before` without `limit` is `bad_request` (`before`'s since 28 Dec). → `{messages[], seq, has_earlier?, runs[]?, asks[]?, tasks[]?}`: `has_earlier` (left out when false) says the branch holds messages before the window, dropped ones included, so page back with `before` set to the window's first message, which ends the next page just before it; `runs` are every task call that ran in the session, oldest first (in a window always sent since 27 Dec, `[]` when there are none, so a client can tell an older host by its absence), each `{call_id, kind (new, resume), state, created_at, finished_at (Unix seconds, 0 while it runs), cost, opener_id?, opener_text?, source?, by_user?, opened_at?, opened_by}`; since 27 Dec each names its opener whether or not the window holds it: `opener_id` is the message that opened the run (the branch's first message, when it's a user message, for the first run; the first `resume` injection of the call on the branch for a later one; left out when there's neither), `opener_text` its first 300 characters of text (the brief's, or the injection's `text`), `source` and `by_user` the injection's (left out for the first run), and `opened_at` the message's `created_at` (Unix seconds); for a job wake, `opener_text` is instead the first job notice (`job_event` message) the run holds, the injection's text when it holds none. Since 27 Dec, `opened_by` says who opened each run: `brief` for the first, then by the call's ID, `you` for the user's close (`user-close-…`) and `job` for a job wake (`job-wake-…`), else `you` for a run whose opening injection delivers the user's answer (as `by_user`), and `chief` otherwise. `asks` (since 27 Dec, left out when empty) says where each `ask_chief` call in the window stands, in window order, each `{tool_call_id, question_id, state (open, proposed, answered, dismissed), answer?, by_user?}` from the lead's question: the one its result's `question_id` metadata names, or for an older ask without it, the lead's one question whose body is the call's `question` input, when no other question of the lead's has that body (since 28 Dec; an ask can't be told from its twins in other windows) and no other call in the window matched it. `answer` is the question's answer (or dismissal reason) as stored, in flight or read; `by_user` is the last injection delivering it to the lead, as the question doesn't record who answered. An injection from before injections carried `by_user` counts as the user's when it carries a `question_id` and its text opens with the host's words for the user's answers ("The user answered your question q"); the same rule sets a run's `by_user`. `tasks` (since 27 Dec, left out when empty) are the `task` tool calls in the window that started or resumed a specialist, in window order, each `{tool_call_id, call_id, session_id, state}` from the stored call whose ID is `<message id>$$<tool call id>`: `call_id` is that ID, `session_id` the specialist's session (a resume's is the session it resumed) and `state` the call's state; a call with no stored call is left out. A call matching no question is left out. In a window of a session with runs, each message carries `call_id`, the run it belongs to by the TUI's rule: the first run owns messages up to the first `subagent_injection` holding a `resume` injection, and each resume owns from its injected message to the next; a resume of a call not in `runs` starts no run. In a window, a message whose bulky parts were cut comes `trimmed: true`, and `message.get` reads it whole: a tool output over 4096 bytes is cut to 4096 (on a character boundary), a tool output's `data` (image or binary base64) is dropped (its `mime_type` stays), its `metadata` over 1024 bytes is dropped (an edit's holds whole files; small metadata such as hook info stays), and a tool call's `input` over 4096 bytes keeps its short fields (since 27 Dec; before, it became `{}`): each string field over 512 bytes is cut to 512 (on a character boundary) and each longer array or object field is emptied (`[]`, `{}`), so a path, command, description or question stays whole; an `ask_chief` call's `question` is never cut, as its ask card draws it; an input that isn't an object becomes `{}`. Since 28 Dec, every window also empties its reasoning parts (thinking, signatures and provider data; their times stay) and its binary parts' data (path and `mime_type` stay) in place, so part indices match the stream's, and that alone doesn't mark a message `trimmed`. Without `limit`, as before | read |
| `GetAllSessionMessages` | call | `message.tree {session_id}` | read |
| `MoveLeaf` | call | `session.move_leaf {session_id, leaf_id}` | human |
| `WriteMetadataEntry` | call | `message.write_metadata {session_id, message_type, parts}`. Parts use the DB encoding | human |

### Turns and queue (21)

| Workspace method | Fate | Wire | Access |
|---|---|---|---|
| `AgentRun` | call | `turn.submit {session_id, prompt, input}` → `{disposition, turn_id}` **spike**. The Go client waits for `turn.finished` to keep `AgentRun`'s blocking shape, and returns `ErrRestarting`, neither success nor failure, for outcome `restarting` or when a resync to a new epoch finds the turn neither busy nor resumed (hosts design §5). `input.forwarded` (since 23 Dec) marks a message the user sent a stopped lead, forwarded to the chief headed `About <handle>: `; a lead the run starts keeps it as `asked` without that prefix. `input.untyped` (since 23 Dec) marks a prompt the user didn't type (an agent's, a review, `/init`, his answer to a chief ask, whose ask doesn't cross the wire), which no lead the run starts keeps as `asked`; the server sets it on an agent's submit and on every queued answer | agent |
| `AgentCancel` | call | `turn.cancel {session_id}` **spike** | agent |
| `AgentIsBusy` | entity | `instance.busy` | read |
| `AgentIsSessionBusy` | entity | `busy.busy` **reshaped** (the spike's `session.busy` gains turn fields, see Entities) | read |
| `AgentIsStepRunning` | entity | `busy.running_step_message_id == id` | read |
| `AgentModel` | entity | `instance.model` (selected model plus catalogue entry) | read |
| `AgentIsReady` | entity | `instance.ready` | read |
| `AgentQueuedPrompts` | entity | `queue` entity, `len(items)` **spike** | read |
| `AgentQueuedItems` | entity | `queue.items` **spike** | read |
| `AgentQueuedPromptsTotal` | entity | `instance.queued_total` (the quit warning and the reload prompt) | read |
| `AgentQueuedItemsBySession` | call | `instance.reload_preview` → `queued_by_session` | human |
| `AgentRemoveQueued` | call | `queue.remove {session_id, item_id}` **spike** | human |
| `AgentEditQueued` | call | `queue.edit {session_id, item_id}` **spike** | human |
| `AgentMoveQueued` | call | `queue.move {session_id, item_id, delta}` **spike** | human |
| `AgentSetQueuePaused` | call | `queue.pause {session_id, paused}` **spike** | human |
| `AgentQueuePaused` | entity | `queue.paused` **spike** | read |
| `AgentEndQueueEdit` | call | `queue.release {session_id, hold_id}` **spike** (the edit's hold) | human |
| `AgentSetQueueDialogOpen` | call | `queue.hold` / `queue.release` **spike** | human |
| `AgentClearQueue` | call | `queue.clear {session_id}` **spike** | human |
| `SetComposerState` | call | `client.presence` **spike**, plus `herdr_tab_id?` and `herdr_pane_id?`, the client's Herdr tab and pane (hosts design §4) | read |
| `AgentIsForegroundBusy` | entity | `instance.foreground_busy` | read |

### Subagents, leads and questions (18)

| Workspace method | Fate | Wire | Access |
|---|---|---|---|
| `AgentSteerSubagent` | call | `subagent.steer {child_session_id, text, interrupt}` | human |
| `AgentCancelSubagent` | call | `subagent.cancel {child_session_id}` → `{cancelled}`; also how a client cancels a lead | human |
| `AgentSubagentRunning` | entity | `subagent_call.state == running` | read |
| `AgentCallRunning` | call | `subagent_call.running {...}`: another process's liveness is the server's to judge | read |
| `AgentRunningBackgroundTasks` | entity | `background_task` entities, `global` scope | read |
| `AgentBackgroundRequester` | entity | `permission.requester_session_id` | read |
| `AgentInterruptBackgroundTasks` | host | part of the restart drain (upgrade design) | - |
| `GetSubagentCall` | call | `subagent_call.get {id}`. `not_found` maps to `sql.ErrNoRows` | read |
| `AgentTakeReturnedSteers` | entity + call | `returned_steers` entity; `steers.ack {root_session_id, ids[]}` takes the steers the client showed | human |
| `AgentSubagentQueuedMessages` | entity | `subagent_call.pending_steers` | read |
| `AgentRemoveSubagentSteer` | call | `subagent.steer_remove {child_session_id, id}` | human |
| `AgentTakeBackSubagentSteer` | call | `subagent.steer_take_back {child_session_id, id}` → `{text}` | human |
| `AnswerLeadQuestion` | call | `question.answer {id, text}` → `{answer_sent_at}`. Lead's chief endpoint only, else `wrong_endpoint`. Since 21 Dec, on a chief ask (a question whose `lead_id` is its `chief_id`) it submits a chief turn `About @chief (answer to ask q<id>): <first line>` then the text, and returns `{turn_id}` instead (`answer_sent_at` is omitted); the ask closes when that turn starts, and an answer to an ask already resolved is still submitted. Empty text on an ask is `bad_request` | human |
| `ChiefLeads` | call + entity | `lead.list {chief_session_id?, include_closed?, closed_since?}`; `lead` entities. Open leads are always listed; `include_closed` adds every closed lead, and `closed_since` (Unix ms) only those closed at or after it (it implies `include_closed`) | read |
| `MarkLeadViewed` | call | `lead.mark_viewed {session_id}`, open or closed lead; publishes the lead, closed ones included; also refreshes the lead's changes | human |
| `AgentRegenerateTitle` | call | `session.regenerate_title {id}` | human |
| `AgentSummarize` | call | `session.compact {id}` | human |
| `AgentCarryResults` | call | `session.carry_results {id}` → `{leaf_id}` | human |

### Branch summaries (6)

| Workspace method | Fate | Wire | Access |
|---|---|---|---|
| `AgentStartBranchSummary` | call | `branch_summary.start {session_id, from_leaf_id, target_id, agent, focus}` → `{run_id}` | human |
| `AgentCancelBranchSummary` | call | `branch_summary.cancel {session_id}` | human |
| `AgentBranchSummaryRunning` | entity | `branch_summary` entity, `session` scope | read |
| `AgentDiscardBranchSummary` | call | `branch_summary.discard {session_id, summary_id}` | human |
| `AgentBranchSummarizers` | call | `branch_summary.agents` | read |
| `AgentBranchWorthSummarizing` | call | `branch_summary.worth {from_leaf_id, target_id}` | read |

### Model and agent lifecycle (4)

| Workspace method | Fate | Wire | Access |
|---|---|---|---|
| `AgentPause` | host | the restart drain | - |
| `UpdateAgentModel` | host | The server rebuilds after `model.set_preferred`, `provider.set_credential`, `config.set` on `providers.*.auth_mode`, and MCP state changes (v1 design §7). Write results carry `rebuild_error` | - |
| `InitOrchestratorAgent` | call | `agent.init` (onboarding) | human |
| `GetDefaultSmallModel` | call | `model.default_small {provider}` | read |

### Permissions (12)

| Workspace method | Fate | Wire | Access |
|---|---|---|---|
| `PermissionGrant` | call | `permission.answer {id, decision: allow_once}` **spike** | human |
| `PermissionGrantSession` | call | `permission.answer {id, decision: allow_session, tool_pattern, input_patterns[]}` **reshaped**: the spike takes one `input_pattern` and refuses to grant when the rule fails to save. v1 takes the TUI's split patterns and still allows once, with `rule_error` in the result, as the TUI does today (`ui.go:2645-2660`) | human |
| `PermissionGrantForever` | call | same with `decision: allow_forever, scope: global \| workspace` **reshaped** | human |
| `PermissionDeny` | call | `permission.answer {id, decision: deny, reason?}` **spike** | human |
| `PermissionPending` | entity | `permission` entity **spike**. Several may be pending at once (one per root session, hosts design §9), so the Go client keeps every pending prompt by ID | read |
| `PermissionYoloLevel` | entity | `modes.yolo_level` **spike** | read |
| `PermissionSetYoloLevel` | call | `modes.set {yolo_level}` **spike** | human |
| `PermissionBouncerConfigured` | entity | `modes.bouncer_configured` **spike** | read |
| `PermissionBouncerMode` | entity | `modes.bouncer` **spike** | read |
| `PermissionSetBouncerMode` | call | `modes.set {bouncer}` **spike** | human |
| `PermissionUnresolvedCount` | call | `permission.unresolved_count {since}` | read |
| `PermissionLastTriage` | entity | `config.last_permission_triage` in the projection (a top-level config field) | read |

### File tracker, LSP, jobs (9)

| Workspace method | Fate | Wire | Access |
|---|---|---|---|
| `FileTrackerRecordRead` | call | `filetracker.record_read {session_id, path}`; path absolute on the server | human |
| `FileTrackerLastReadTime` | call | `filetracker.last_read {session_id, path}` | read |
| `FileTrackerListReadFiles` | call | `filetracker.list {session_id}` | read |
| `LSPStart` | call | `lsp.start {path}` | human |
| `LSPStopAll` | dropped | It disturbs other clients; idle reaping covers it (spike design §15) | - |
| `LSPGetStates` | entity | `lsp` entities, `project` scope | read |
| `LSPGetDiagnosticCounts` | entity | `lsp.diagnostics` | read |
| `ListSessionJobs` | entity | `job` entities whose `session_id` or `ancestor_session_ids` holds the session, `project` scope | read |
| `RunningJobs` | entity | same, `done == false` | read |

### Config (20)

| Workspace method | Fate | Wire | Access |
|---|---|---|---|
| `Config` | call + entity | `config.get`; `config.changed` (v1 design §7) | read |
| `DiagramsEnabled` | entity | `instance.diagrams_enabled` | read |
| `WorkingDir` | entity | `info.instance.working_dir` **spike** | read |
| `Resolver` | call | `provider.has_key {provider}`; the resolver never leaves the host | human |
| `TestProviderAPIKey` | call | `provider.test {provider, api_key}` → `{ok, error?}`; the server tries the key, since it will use it | human |
| `UpdatePreferredModel` | call | `model.set_preferred {scope, type, model}` | human |
| `SetCompactMode` | call | `config.set {scope, key: "options.tui.compact_mode", value}` | human |
| `SetTransparentBackground` | call | `config.set {scope, key: "options.tui.transparent", value}` | human |
| `SetProviderAPIKey` | call | `provider.set_credential {scope, provider, api_key \| oauth_token}`, write-only | human |
| `SetConfigField` | call | `config.set {scope, key, value}`; key on the allow-list below, else `forbidden` | human |
| `RemoveConfigField` | dropped | No callers | - |
| `RefreshOAuthToken` | dropped | No UI callers; the host refreshes tokens itself | - |
| `InitializePrompt` | call | `project.init_prompt` → `{prompt}` | read |
| `ReloadConfigAndPlugins` | call | `config.reload` → `{config_error?, apply_error?, plugins_error?, warnings[]}`, errors as strings | human |
| `Skills` | call + entity | `skill.list` → `{states, builtin, active}` in one call: discovery states; builtin skills (name, description), so the client stops calling `skills.DiscoverBuiltin`; and the active skills with their instructions, so the slash menu and skill picker never ask for one skill at a time. `skills.changed` **spike** carries the states, replayed in snapshots; the client reads `skill.list` again for the active skills | read |
| `CustomCommands` | call + entity | `command.list`, custom and plugin commands; `commands.changed`, replayed in snapshots | read |
| `ActiveSkillByName` | call | `skill.get {name}` → skill with instructions | read |
| `Subscribe` | call | `GET /v1/events` **spike** | read |
| `Shutdown` | host | - | - |

### MCP (14)

| Workspace method | Fate | Wire | Access |
|---|---|---|---|
| `MCPGetStates` | entity | `mcp` entities (`name, state, error, counts`), `project` scope, **spike** event `mcp.changed` | read |
| `MCPRefreshPrompts` | call | `mcp.refresh {name, what: prompts}` | human |
| `MCPRefreshResources` | call | `mcp.refresh {name, what: resources}` | human |
| `RefreshMCPTools` | call | `mcp.refresh {name, what: tools}` | human |
| `MCPRoutes` | call | `mcp.routes` → `{routes[], enabled}` | read |
| `MCPPromptCommands` | call + entity | `command.list`, kind `mcp_prompt`; `commands.changed` | read |
| `MCPResources` | call | `mcp.resource_list` → `[{server, uri, name, mime_type?}]` in server order, for `@` completions | read |
| `ReadMCPResource` | call | `mcp.resource_read {name, uri}`; human-only, since the agent's own tool asks permission | human |
| `GetMCPPrompt` | call | `mcp.prompt_get {client_id, prompt_id, args}`; the 30s timeout becomes the server's | human |
| `EnableDockerMCP` | call | `mcp.docker_set {enabled: true}` | human |
| `DisableDockerMCP` | call | `mcp.docker_set {enabled: false}` | human |
| `EnableMCP` | call | `mcp.set_enabled {name, enabled: true}` | human |
| `DisableMCP` | call | `mcp.set_enabled {name, enabled: false}` | human |
| `MCPAuthenticate` | call | `mcp.authenticate {name}`. The server opens the browser on its own host, and progress arrives as `mcp_auth.progress` events. v1 is same-host only (a Unix socket), so `same_host_required` waits for TCP | human |

That makes 10 + 7 + 21 + 18 + 6 + 4 + 12 + 9 + 20 + 14 = 121.

### `config.set` allow-list

Exactly the keys the UI writes today. A new key is added here when a UI write needs it.

| Key | Value | Written by |
|---|---|---|
| `options.tui.compact_mode` | bool | `SetCompactMode` |
| `options.tui.transparent` | bool | `SetTransparentBackground` |
| `options.tui.mouse` | bool | `ui.go:3856` |
| `options.disable_notifications` | bool | `ui.go:2399` |
| `providers.<id>.auth_mode` | string | `ui.go:6321`; triggers a rebuild |
| `recent_models.<type>` | `[]SelectedModel` | `dialog/models.go:489` |

Model selection goes through `model.set_preferred`, and MCP enable flags through `mcp.set_enabled`, not `config.set`.

## 2. Calls with no Workspace method

| Call | Purpose | Access |
|---|---|---|
| `events.scope {add[], remove[]}` | Refocus without reconnecting **spike** | read |
| `client.ping` | Keep holds alive without a stream **spike** | read |
| `queue.get`, `modes.get`, `permission.get` | Point reads of state the stream also carries **spike**; kept for `anvil api` | read |
| `lead.message {session_id, text, interrupt?}` | A running lead gets a steer and the chief a "You messaged" notice. A stopped lead's text is queued to its chief as "About @handle: <text>" (v1 design §4). → `{delivered: steer \| chief, turn_id?}`. A lead running in another process counts as stopped. Refusals: `not_found`, `lead_closed`, `wrong_endpoint` | human |
| `lead.close {session_id}` | As the `lead_close` tool. → `{call_id}`. Refusals: `not_found`, `lead_closed`, `lead_running`, `lead_open_questions`, `running_elsewhere`, `wrong_endpoint` | human |
| `lead.artifacts {session_id}` | Since 25 Dec: what a lead touched across every run, open or closed, read on demand (`lead.list` reads no changes for closed leads). → `{changes[], recorded[], files[{path, first_at, last_at, edits}], prs[], partial}`: `changes` and `recorded` as on the `lead` entity; `files` are the absolute paths its and its specialists' (resumed ones included) `write`, `edit` and `multiedit` calls named, as the model wrote them (not cleaned, since cleaning `link/../c.go` before resolving `link` can name another file), not as a hook rewrote them, counting only calls whose result is in and not an error (not one in flight or interrupted), with the first and last call's start (Unix ms) and the call count, newest `last_at` first, ties by path; `prs[]` (pull request shape as on a change's `pr`) are the GitHub pull request URLs the lead's run reports name in its own words (not the task, steers, follow-ups or jobs a stored result also quotes), each once whatever its case, first named first, with `url` as named, less those a `changes` entry's `pr` already holds (compared case-insensitively; a `recorded` one's doesn't count); one gh couldn't read has only `number` and `url`. The whole call gets 8s, so takes about 9s at most since a git or gh the deadline kills gets a second to let go of its output, within the GUI's 10s call timeout: the lead's check, the walk of the lead's and its specialists' messages and reports, then git and gh, which share the background change reader's three slots and run one after the other in one, git first, then gh for the 8 PRs named most recently (by each one's latest mention, though `prs[]` lists it where first named), most recent first; an older one comes back with only `number` and `url`, which alone isn't `partial`. Whatever was read by then comes back; with no slot free in time, or the 8s spent before one frees, only `files` and `prs` come back, each PR with only `number` and `url`; the walk reads past a session whose messages it can't read, and takes a task call it can't read to have run in its derived session (so a resumed specialist's original one may be missed), and reports that can't be read leave `prs` empty. `partial: true` (left out when false) says the reply may be missing some or all of what the lead has: no slot freed in time, the 8s ran out, the walk skipped a session or task call it couldn't read or was cut short (`files` may be short too), the reports couldn't be read, git couldn't read part of it, or gh couldn't look a PR up, a `changes` or `recorded` entry's (its `pr_error`) included, for a reason other than it or the branch's not existing (network, rate limit, deadline); a client that holds an earlier whole reply keeps it untouched on a partial one. Human-only, since it's the costliest read and nothing in an agent needs it: an agent polling it would hold the background change reader's slots. Refusals: `not_found`, `wrong_endpoint` | human |
| `message.get {id}` | Since 26 Dec: one message whole, as `message.branch_path` would carry it untrimmed (the lead page opens a trimmed tool row with it). Refusals: `not_found` | read |
| `question.list {chief_session_id?, state?, chief_verdict?, since?, limit}` | The GUI's ledger of what the chief settled alone (`chief_verdict: answered \| dismissed`). Reads the shared DB. It includes chief asks, which never carry a `chief_verdict` | read |
| `question.dismiss {id}` | Since 21 Dec: Brodie drops one of the chief's own asks; the chief hears of it at its next turn without being woken. → `{}`. Refusals: `not_found` (no such question, or a lead's question, which only the chief dismisses), `wrong_endpoint` | human |
| `usage.summary {from, to, chief_session_id?}` | Cost from `step_usage` grouped by chief session and by lead, for the GUI's cost breakdown. Each lead row carries its `handle` and `label`, closed leads included. Times are Unix ms; the client picks its local day. Reads the shared DB, so call one endpoint. It prices rows at list cost (flat-rate and estimated rows count 0, OpenRouter's billed cost isn't stored), so it can differ from `lead.cost`, which is the session's billed cost: show one per view, not both side by side | read |
| `review.submit {worktree, branch, comments[{path, line, end_line?, body}], owner_only}` | Revu's send-back. `path` is relative to the worktree root; lines are in the working-tree file. Routing is in v1 design §6: while `worktree` is on `branch` and that isn't the default branch, the owner is the lead with the greatest `state_since`, ties going to the later-listed, among leads whose session tree wrote a file in that exact worktree, matched by git toplevel (so a file in a linked worktree or submodule nested inside it doesn't count). A worktree or transcript that can't be read is an error, never `not_owner`, so a client never moves on to another chief. → `{delivered: steer \| chief, session_id}` or `not_owner` | revu |
| `steers.ack {root_session_id, ids[]}` | Take the returned steers a client showed a person, by ID; others see them go | human |
| `instance.get` | The `instance` entity, for a client before its stream opens | read |
| `background.requester {session_id}` | `AgentBackgroundRequester`: needs the session tree, so a call | read |
| `subagent_call.running {session_id, state, instance_id, pid, instance_start_token}` | `AgentCallRunning`: liveness of another process's call is the server's to judge | read |
| `config.get` | The config projection | read |
| `provider.has_key`, `provider.test`, `provider.set_credential` | See Config | human |
| `instance.reload_preview` | Before `/reload-instance`: `{queued_by_session, jobs_to_kill[], turns_to_stop[]}`, `turns_to_stop` naming the sessions with a running turn | human |
| `instance.reload {confirmed}` | Start the restart drain in the upgrade design, once the person has confirmed what `instance.reload_preview` showed (hosts design §10). Preflight runs on the host. Refusals: `preflight_failed` | human |
| `instance.stop {confirmed}` | Stop a host as an idle one stops (hosts design §7): it says `stopping`, stops serving and drains, killing the shell jobs `instance.reload_preview` listed. `anvil hosts stop` sends it. Refusals: `bad_request` unconfirmed or from a window | human |
| `client.count` | `{clients}`: how many clients have an event stream open, the caller included, so a quitting window knows it's the host's last (hosts design §8) | read |
| `job.keep {ids[]}` | Keep shell jobs running after the host's last window quits: they keep the host up until they end (hosts design §8) | human |
| `job.kill {ids[]}` | Kill shell jobs, as quitting the host's last window and choosing to stop them does | human |

## 3. Entities

All are `state` class: a later value replaces an earlier one per key. Fields are snake_case. Times are Unix ms except session and message rows, which stay Unix seconds as stored.

| Entity (key) | Scope | Fields beyond today's type | Source |
|---|---|---|---|
| `instance` (`instance`) | global | `chief_session_ids[]`, `ready`, `busy`, `foreground_busy`, `queued_total`, `model`, `diagrams_enabled`, `draining`, `build_id`, `update_available {version}?` (replaces `app.UpdateAvailableMsg`), `update_ready {build_id, jobs[], restart_at?}?` (a newer binary is installed and waiting for the restart; `jobs` are the shell jobs it would kill; `restart_at`, Unix ms, is the earliest a busy host restarts by itself once no shell runs, absent when idle), `update_failed {build_id, reason}?` (the host couldn't restart onto an installed binary, such as its preflight failing; withdrawn when a newer build turns up). Docker MCP availability is `config.docker_mcp_available` in the projection, not an `instance` field | app, admission, coordinator |
| `modes` (`modes`) | global | as spike | permission service |
| `session` (`session:<id>`) | session, and global for conversational sessions | as spike `api.Session` | session service |
| `busy` (`busy:<session_id>`) | session | `busy`, `turn_id?`, `resumes?`, `running_step_message_id?`, `deferred_tool_call_ids[]` | admission, turn loop, restart resume |
| `queue` (`queue:<session_id>`) | session | `items[]`, `paused`, `holds[]` | admission |
| `permission` (`permission:<id>`) | global and session | `tool`, `params` (the tool's permissions params as JSON, tagged by `tool`), `requester_session_id`, `bouncer`, `review`, `root_session_id`, `created_at` (Unix ms when the prompt was shown), `confirm_rule` (the confirm rule that raised the prompt; such a prompt takes only `allow_once` or `deny`, and `permission.answer` refuses the grants with `bad_request`), `audience` (an array of client IDs, or the string `all`; absent when prompts never leave the process, so every reader treats it as addressed to it). Several may be pending at once | permission service, apiserver (audience) |
| `subagent_call` (`call:<id>`) | session (parent) | `state`, `background`, `pending_steers[]` while running, `updated_at`. Running calls are re-read every second, since queued steers have no event; an ended call is never republished running | coordinator |
| `background_task` (`bg:<call_id>`) | global | as `agent.BackgroundTask`; `removed: true` once it stops | coordinator |
| `lead` (`lead:<session_id>`) | global (unclosed only) | `chief_session_id`, `handle`, `title`, `label`, `display_state` (working, error, done, waiting (since 21 Dec: its latest call completed with its own background jobs still running, which wake it, not the chief, when they end or match a watch it set), interrupted, idle, closed), `waiting_on?` (on a waiting lead, which jobs: `job: <label>` or `jobs: <label>; <label>`; a waiting lead's call end isn't activity, so it moves neither `last_activity_at` nor `unseen` until the lead reports), `state_since`, `unseen` (its latest activity came after `viewed_at`), `last_activity_at` (Unix ms of that activity, 0 when none: the latest of its work's end, its latest call's `finished_at` or, on a closed lead, whose latest call is the close, the call before's (since 20 Dec), unless the user stopped that call (`cancelled`) or closed the lead; the `created_at` of its latest question that reached the user, in any state (one the chief answered or dismissed itself never did; one it only proposed an answer to did). The chief's close isn't activity (since 20 Dec), so a lead seen once its work ended stays seen. `finished_at` is from seconds, so it counts as seen only once `viewed_at` is at least `finished_at + 999`), `runs_elsewhere`, `current_activity {tool, description?}?` (`description` is the call's own, such as a bash call's "Build GUI binary", since 21 Dec), `cost`, `created_at`, `finished_at`, `viewed_at`, `closed_at`, `closed_by?` (`chief` or `user` on a closed lead), `result?` (what the latest call returned once it ended: the lead's report, or why it failed or stopped), `changes[]` (each with `pr_error?` when gh couldn't tell), `recorded[]` (since 21 Dec: changes in repos at or under the config's `options.notes_roots`, the same shape, moved out of `changes[]` so clients leave them out of the change count and review), `asked? {kind, text, question?, at, chief_message_id?, via?}` (since 23 Dec: what the user asked that led the chief to start it, stored once when it starts. `kind` is `prompt` (his prompt to the chief: its first 500 characters as typed, without the `About @handle (kind):` quotes heading it, attachments named on a last `Attached:` line) or `answer` (his answer to a chief ask: `question` is the ask's first line, `text` the answer). `via` is set when it's inherited: the chief started it in a wake carrying only one lead's report, so it's that lead's `asked` (kind included) and `via` that lead's handle. Clients show a kind they don't know as they show no `asked`. `at` is when the chief's run started (Unix ms); `chief_message_id` the chief's message holding the prompt or answer. Absent when that isn't known for sure (a run that, before starting it, heard a job's notice, a lead question, an update (a chief watch's, "You answered", "You messaged") or a notice from a child it can't name; a prompt or answer run that had also received any lead's notice but a closed lead's (a waiting or cancelled lead's included); a wake that heard a second lead; a prompt with nothing written but quotes, skills and attachments; a prompt the user didn't type, such as one an agent sent, a restart carried or a review sent to the chief) and on leads from before it) | coordinator, session, changes refresher, 30s liveness sweep |
| `question` (`question:<id>`) | global | today's `LeadQuestion` plus `chief {verdict, reason}?` (verdict = the chief's first action) and `updated_at`, a stored column every change moves forward by at least 1 ms, so it never goes back. Since 20 Dec also `notified_at`, `wake_held_at` and `wake_held_reason` (`budget`, `paused`, `draft` or `restart`): an open question not yet notified whose wake was held waits on the user while the chief is idle | session (DB claim) |
| `returned_steers` (`returned:<root_session_id>`) | session (root) | `root_session_id`, `items[{id, session_id, steers[], reason, client}]`; empty once taken | coordinator |
| `branch_summary` (`branch_summary:<session_id>`) | session | `run_id`, `agent`, `state`, `summary_id`, `error?` | branch summaries |
| `job` (`job:<id>`) | project | as `shell.JobInfo`, snake_case, plus `ancestor_session_ids`; `last_output_at` to 10s; `removed: true` once the manager drops it | shell manager |
| `mcp` (`mcp:<name>`) | project | `state`, `error`, `counts` | MCP |
| `lsp` (`lsp:<name>`) | project | `state`, `error`, `diagnostics {errors, warnings, hints, info}` | LSP |
| `skills` (`skills`) | project | `states[]` with `error` as a string | skills |
| `commands` (`commands`) | project | `commands[]` (user, project, plugin, MCP prompt) | commands, MCP |
| `config` (`config`) | project | the projection | config store |

A change in `lead.changes[]`:

```json
{"repo": "/abs/repo", "worktree": "/abs/worktree", "branch": "feat/x", "base": "main",
 "ahead": 3, "unpushed": 1, "uncommitted": 2,
 "files": [{"path": "internal/a.go", "added": 10, "deleted": 2}],
 "commits": [{"sha": "3f2a...", "subject": "Add the retry", "committed_at": 1797800000000, "pushed": false}],
 "commits_base": "9c1e...", "commits_head": "3f2a...",
 "pr": {"number": 231, "url": "https://github.com/...", "state": "open", "draft": false, "checks": "pending", "review_decision": "approved"}, "pr_error": ""}
```

`pr.state` is `open`, `merged` or `closed`, and `draft` is separate. `review_decision` is GitHub's review decision lowercased (`approved`, `changes_requested`, `review_required`), absent when the repo asks for none. With no PR, the field is absent, and the client shows a local branch. `base` is the PR's base when a PR exists, else the remote's default branch. A gh stack is one change per layer, and the client groups layers by matching `base` to another change's `branch`.

**Merging across endpoints** (v1 design §12):
- `session`, `message`, `lead`, `question`, `subagent_call`, `background_task` and `permission` merge by key.
- Only the chief's endpoint publishes a `lead`.
- `session`, `question` and `subagent_call` carry `updated_at`; the newest copy wins. A lead only comes from its chief's endpoint, so it needs no tiebreak.
- All other entities are per process and keyed by endpoint plus key. Job IDs, for one, are per-process counters.

A change also carries `on_default_branch`. Such a change never makes its lead the owner in `review.submit`. `base`, `ahead` and `unpushed` are omitted when the repo has no remote default branch; they and `uncommitted` describe the worktree, not the lead.

What the lead itself changed (added 21 Dec 2026, additive): in an Anvil shell, every git command that makes commits (`commit`, `merge`, `rebase`, `cherry-pick`, `revert`, `am`, `pull`) runs with `GIT_REFLOG_ACTION=<command> anvil[<root session id>]` (`shell.ReflogTag`); a lead's shells, and its specialists', have the lead as their root. Checkouts and resets keep git's own messages. `commits` are the commits the lead's tagged entries made: the entry reads `<command> anvil[<id>]: …` or `<command> anvil[<id>] (<step>): …` but not a rebase's start or finish or a fast-forward, the new commit's first parent is the entry's old commit (or, for an amend, the old commit's first parent), and the commit is at most 60s older than its entry. A commit belongs to whoever made the first commit with its author, author date and subject in any worktree of the repo, so a rebase or amend by anyone keeps a lead's commits its own and doesn't claim another's. They're looked for in the worktrees the lead wrote files or ran shells in and every other worktree of their repos, kept while HEAD or a local branch reaches them, oldest first. `commits_base` is the first parent of the oldest and `commits_head` the newest, both omitted when the oldest is a root commit, when any of the lead's commits is a merge, or unless that range holds every one of them (not so when they're split across branches); Revu's focus link takes them as `base=<sha>&head=<sha>` (base to head; base to the working tree when head is the checked-out commit on a feature branch, never on the trunk). On a shared trunk, others' commits between the lead's fall in that range (accepted, 21 Dec); `commits` and `files` are the exact record. `files` counts the lines those commits changed (the net diff when the range holds only the lead's commits, else summed per commit) plus the uncommitted lines of files the lead wrote with the file tools; uncommitted changes made through the shell aren't counted. A worktree is a change when the lead wrote a file or committed there; `review.submit` counts both for ownership. Only each worktree's last 5000 reflog entries (and 4 MiB) are read, and a removed worktree's reflog goes with it, so older commits drop off the card. A commit belongs to a lead only when its author email is the entry's committer email, so rebasing a colleague's fetched commits doesn't claim them, and merge commits add no files.

## 4. Events

Each type is listed once, with its class. Unknown types are skipped by clients.

| Type | Class | Scope | Notes |
|---|---|---|---|
| `snapshot`, `resumed`, `resync`, `head` | control | - | spike |
| `session.created`, `session.deleted` | ordered | session, global | spike |
| `session.updated` | state | session, global | spike |
| `session.busy` | state | session | **reshaped**: the spike records it in `project` scope; v1 moves it to `session` and makes it carry the `busy` entity. A `session:<id>` snapshot carries the entity as `busy_state`, and the spike's bare `busy` flag is gone |
| `message.created`, `message.deleted` | ordered | session | spike |
| `message.updated` | ordered if terminal, else state | session | spike |
| `message.append` | append | session | spike |
| `turn.started {session_id, turn_id, resumes?}` | ordered | session | new; `resumes` after a restart |
| `turn.finished {session_id, turn_id, outcome, reason?, error?}` | ordered | session | `outcome` added: done, failed, cancelled, restarting. The spike's `reason` and `error` carry a failure. `restarting`, like `permission.resolved`'s `deferred`, is only sent once the upgrade design's drain is built; clients handle it from v1. Until then `busy.resumes`, `busy.deferred_tool_call_ids` and `instance.draining` are reserved and always empty |
| `queue.changed` | state | session | spike |
| `queue.item_dropped {turn_id, reason}` | ordered | session | spike; `reason` adds `shutdown`, never for carried queues |
| `permission.requested`, `permission.resolved` | ordered | global, session | spike; `resolved` gains the request ID, the winning client and `outcome` (`granted`, `denied`, `deferred` when a restart withdraws the prompt), which replaces the spike's `granted` and `denied` booleans. A `resolved` that names a request ID carries the prompt's key, `permission:<id>` |
| `permission.reviewed` | state | global, session | spike; also carries a prompt readdressed when who views its session tree changes. A client opens a prompt that becomes addressed to it, and closes one that stops being addressed to it |
| `modes.changed`, `instance.changed` | state | global | `instance.changed` is new |
| `subagent_call.changed` | state | session (parent) | spike, now the full `subagent_call` entity |
| `background_task.changed` | state | global | new, one entity per key |
| `lead.changed` | state | global | new |
| `lead_question.changed` | state | global | spike; carries the full `question` entity, chief asks included (`lead_id == chief_id`). Since 21 Dec the `global` snapshot also carries the chief's open asks as `asks`, since they nest in no lead |
| `returned_steers.changed` | state | session (root) | new, one entity per root; the `steers.returned` nudge stays for the TUI |
| `branch_summary.changed` | state | session | spike |
| `job.changed` | state | project | new, one entity per key |
| `mcp.changed`, `lsp.changed`, `skills.changed` | state | project | spike |
| `commands.changed`, `config.changed` | state | project | new |
| `mcp_auth.progress {name, stage}` (key `mcp_auth:<name>`) | state | project | new; no URL, since agents may read the stream |
| `notification` | ordered | global | spike; clients of the contract ignore `run_failed` for a turn they saw finish. Gains `audience`, as the `permission` entity's, so two windows don't both notify, and type `permission_waiting` (`detail` the tool) for a prompt nobody has viewed for 30 seconds, sent to every client. Since 20 Dec also type `wake_held` (`detail` the hold reason, as `question.wake_held_reason`), sent once while held questions wait, for a hold that lasts until the user acts (never `draft`) |

`turn_id` is opaque: clients compare it for equality and never parse it, so an epoch-qualified form after a restart changes nothing a client may rely on.

## 5. Error reasons

The spike's reasons stay: `bad_request`, `unknown_method`, `not_implemented`, `internal`, `not_found`, `not_queued`, `steer_delivered`, `busy`, `branch_summary_in_use`, `answer_in_flight`, `question_resolved`, `chief_read_only`, `lead_finishing`, `lead_closed`, `leaf_moved`, `already_resolved`, `same_host_required`, `forbidden`, `cancelled`.

New:

| Reason | When | Maps to |
|---|---|---|
| `chief_window` | `session.create` in a chief window | `ErrChiefWindowSessions` |
| `running_elsewhere` | `lead.close` when another live process runs the lead | `ErrRunningElsewhere` |
| `steer_read_only` | Taking back or removing a steer someone else sent, or a chief follow-up | `ErrSteerReadOnly` |
| `wrong_endpoint` | A lead or question call at an endpoint that doesn't hold the lead's chief | Replaces `ErrChiefReadOnly` and the wrapped not-found that `AnswerLeadQuestion` returns there today |
| `restarting` | `turn.finished` outcome; `AgentRun` in the Go client | `ErrRestarting` |
| `wrong_host` | A submission to a session another live process has claimed (runner claims, hosts design §2). The error carries `pid`, the holding process, by which a client finds its endpoint (§7) when it is a host | the runner claim's refusal |
| `lead_running` | `lead.close` while the lead runs | the `lead_close` refusal |
| `lead_open_questions` | `lead.close` with open or proposed questions | same |
| `not_owner` | `review.submit` at an endpoint with no owner and no chief | - |
| `preflight_failed` | `instance.reload` when the new binary fails its check | the reload preflight error |

## 6. Spike roadblocks and seam bypasses

| Found in | Item | Closed by |
|---|---|---|
| Report, roadblock 1 | Host dialog stays open after another client answers | v1 design §9 |
| Report, roadblock 2; inventory §5 | Skills, LSP and MCP status, prompt history, config read outside the seam | `skills`, `lsp`, `mcp`, `config` entities; `message.list_user` |
| Report, roadblock 3 | No config projection | `config.get`, `config.changed` |
| Report, roadblock 4 | `AgentRun` blocks in `remote` | Kept on purpose for the TUI; other clients use `turn.submit`'s disposition |
| Report, roadblock 5 | One App per process | Out of scope (the daemon's trigger) |
| Report, roadblock 6 | `SubmitInput` during a drain | Upgrade design point 2: the drain queues admissions, and the queue is carried |
| Report, roadblock 7 | Queues at shutdown get no `queue.item_dropped` | `reason: shutdown` for discarded work |
| Inventory §5 | `app.GetLSPStates`, `app.LSPEvent`/`LSPClientInfo` types | `lsp` entity |
| Inventory §5 | `mcp.PromptCommands`, `mcp.Resources`, MCP types | `commands` entity (`Workspace.MCPPromptCommands`), `mcp.resource_list` (`Workspace.MCPResources`), `mcp.resource_read`, `mcp` entity |
| Inventory §5 | `skills.GetLatestStates` | `skills` entity in the snapshot |
| Inventory §5 | `commands.LoadAllCommands` (project and plugin dirs) | `commands` entity |
| Inventory §5 | `config.Providers`, `HasSubscriptionLogin`, `GlobalConfigData` | `config.Providers`: fields in the config projection. `HasSubscriptionLogin` checks the provider ID only, so needs nothing. Still open: the API key dialog shows this host's `GlobalConfigData` path, which isn't in the projection |
| Inventory §5 | `DockerMCPAvailabilityCached/Refresh` | `config.docker_mcp_available` in the projection; refreshed by `mcp.docker_set` |
| Inventory §5 | `Config().SetupAgents()` | `agent.init` |
| Inventory §5 | OAuth device and browser flows | Client runs the flow, then `provider.set_credential` |
| Inventory §5 | `TestConnection(Resolver)` | `provider.test` |
| Inventory §5 | `EnableJobWake` cast in `cmd/root.go` | Host: the serving process enables wakes; attach clients don't |
| Inventory §5 | `fsext.ListDirectory(".")`, `PrettyPath`, attachments, editor, file tracker paths | Same host in v1: the client uses server paths directly. Path mapping waits for TCP or a phone |
| Inventory §5 | Clipboard, notifications, browser, recovery, herdr, `shell.*` formatting, reload handoff | Client |
| Inventory §5 | `app.UpdateAvailableMsg` | `instance.update_available` |
| Inventory §5 | `skills.DiscoverBuiltin` | Builtins included in `skill.list` |
| Inventory §4 | `PermissionRequest.Params any` | `permission.params` JSON tagged by `tool`; the tool param types are part of the contract |
| Inventory §4 | `AgentTakeReturnedSteers` destructive read | `returned_steers` + `steers.ack` |
| Inventory §4 | `AgentPause` / `AgentInterruptBackgroundTasks` closures | Host; `instance.reload` |
| Inventory §4 | `MCPAuthenticate` callbacks | `mcp.authenticate` + `mcp_auth.progress` |
| Inventory §4 | `any`-typed config writers | `config.set` with a JSON value against the allow-list; `provider.set_credential` |
| Inventory §4 | Coordinator pointer swap | `instance.ready` |

## 7. Endpoint files

A listening process writes `<data dir>/run/<pid>.json` (a `--listen` window) or `<data dir>/run/<key>.json` (a host, hosts design §1), by temp file and rename. Clients read them to find a socket; a held host lock, not the file, proves a host exists.

| Field | Set by | Meaning |
|---|---|---|
| `pid`, `socket`, `working_dir`, `chief_session_ids[]`, `build_id`, `protocol` | every listener | as the spike |
| `key` | host | `sha256(executable, data dir, dir)`, or `chief` |
| `executable` | host | the binary's absolute path; a client attaches only to its own executable |
| `start_token` | host | the process start token, judged with `InstanceDead` |
| `state` | host | `starting`, `ready`, `restarting` or `stopping` |
| `dir_id` | host | the working directory's identity (device and inode), opaque to clients, so a removed and recreated directory doesn't match |
| `session_ids[]` | host | sessions with live state here now (a runner claim, a resume marker, a pending prompt or a current viewer); `ensure --session` routes by it |
| `env_digest` | host | hash of the environment the host started with (hosts design §3); a client whose own digest differs suggests a restart |
