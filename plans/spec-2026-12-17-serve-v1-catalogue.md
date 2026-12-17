# `anvil serve` v1 Catalogue

The contract the client/server build implements. Reasoning is in `plans/design-2026-12-17-serve-contract-v1.md` (the "v1 design"). Wire mechanics (carrier, envelope, journal, classes, scopes, snapshots, idempotency, read-your-writes) are `plans/design-2026-12-16-serve-contract.md` §1-19 (the "spike design"). The spike already carries the rows marked **spike**.

**Access:**
- **read**: anyone, agents included.
- **agent**: agents may call it on sessions their own client ID created.
- **human**: never agents (`forbidden`).
- **revu**: human, plus callers whose ancestry reaches VS Code or Cursor and no Anvil (v1 design §6).

All calls are `POST /v1/call/{method}`. `GET /v1/info` and `GET /v1/events` are as in the spike design.

## 1. Workspace methods (116)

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
| `GetBranchPath` | call | `message.branch_path {session_id, leaf_id}`. Flushes the session first, unlike today, so its result carries a cursor like `message.list` | read |
| `GetAllSessionMessages` | call | `message.tree {session_id}` | read |
| `MoveLeaf` | call | `session.move_leaf {session_id, leaf_id}` | human |
| `WriteMetadataEntry` | call | `message.write_metadata {session_id, message_type, parts}`. Parts use the DB encoding | human |

### Turns and queue (21)

| Workspace method | Fate | Wire | Access |
|---|---|---|---|
| `AgentRun` | call | `turn.submit {session_id, prompt, input}` → `{disposition, turn_id}` **spike**. The Go client waits for `turn.finished` to keep `AgentRun`'s blocking shape | agent |
| `AgentCancel` | call | `turn.cancel {session_id}` **spike** | agent |
| `AgentIsBusy` | entity | `instance.busy` | read |
| `AgentIsSessionBusy` | entity | `session.busy` **spike** | read |
| `AgentIsStepRunning` | client | true while the session is busy and the assistant message has no `finish` part | - |
| `AgentModel` | entity | `instance.model` (selected model plus catalogue entry) | read |
| `AgentIsReady` | entity | `instance.ready` | read |
| `AgentQueuedPrompts` | entity | `queue` entity, `len(items)` **spike** | read |
| `AgentQueuedItems` | entity | `queue.items` **spike** | read |
| `AgentQueuedPromptsTotal` | call | in `instance.reload_preview` (see Lifecycle) | human |
| `AgentQueuedItemsBySession` | call | same | human |
| `AgentRemoveQueued` | call | `queue.remove {session_id, item_id}` **spike** | human |
| `AgentEditQueued` | call | `queue.edit {session_id, item_id}` **spike** | human |
| `AgentMoveQueued` | call | `queue.move {session_id, item_id, delta}` **spike** | human |
| `AgentSetQueuePaused` | call | `queue.pause {session_id, paused}` **spike** | human |
| `AgentQueuePaused` | entity | `queue.paused` **spike** | read |
| `AgentEndQueueEdit` | call | `queue.release {session_id, hold_id}` **spike** (the edit's hold) | human |
| `AgentSetQueueDialogOpen` | call | `queue.hold` / `queue.release` **spike** | human |
| `AgentClearQueue` | call | `queue.clear {session_id}` **spike** | human |
| `SetComposerState` | call | `client.presence` **spike** | read |
| `AgentIsForegroundBusy` | entity | `instance.foreground_busy` | read |

### Subagents, leads and questions (18)

| Workspace method | Fate | Wire | Access |
|---|---|---|---|
| `AgentSteerSubagent` | call | `subagent.steer {child_session_id, text, interrupt}` | human |
| `AgentCancelSubagent` | call | `subagent.cancel {child_session_id}` → `{cancelled}` | human |
| `AgentSubagentRunning` | entity | `subagent_call.state == running` | read |
| `AgentCallRunning` | entity | `subagent_call.runs_elsewhere` (the server computes `CallOwnedElsewhere`) | read |
| `AgentRunningBackgroundTasks` | entity | `background_task` entities, `global` scope | read |
| `AgentBackgroundRequester` | entity | `permission.requester_session_id` | read |
| `AgentInterruptBackgroundTasks` | host | part of the restart drain (upgrade design) | - |
| `GetSubagentCall` | call | `subagent_call.get {id}`. `not_found` maps to `sql.ErrNoRows` | read |
| `AgentTakeReturnedSteers` | entity + call | `returned_steers` entity; `steers.ack {root_session_id, id}` | human |
| `AgentSubagentQueuedMessages` | entity | `subagent_call.pending_steers` | read |
| `AgentRemoveSubagentSteer` | call | `subagent.steer_remove {child_session_id, id}` | human |
| `AgentTakeBackSubagentSteer` | call | `subagent.steer_take_back {child_session_id, id}` → `{text}` | human |
| `AnswerLeadQuestion` | call | `question.answer {id, text, source?}` → `{answer_sent_at}` | human |
| `ChiefLeads` | call + entity | `lead.list {chief_session_id?}`; `lead` entities | read |
| `MarkLeadViewed` | call | `lead.mark_viewed {session_id}` | human |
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
| `AgentBranchWorthSummarizing` | call | `branch_summary.worth {session_id, from_leaf_id, target_id}` | read |

### Model and agent lifecycle (4)

| Workspace method | Fate | Wire | Access |
|---|---|---|---|
| `AgentPause` | host | the restart drain | - |
| `UpdateAgentModel` | dropped | The server rebuilds models itself after any write that changes them (`model.set_preferred`, `config.set` on `models.*`), so clients never ask | - |
| `InitOrchestratorAgent` | call | `agent.init` (onboarding) | human |
| `GetDefaultSmallModel` | call | `model.default_small {provider}` | read |

### Permissions (12)

| Workspace method | Fate | Wire | Access |
|---|---|---|---|
| `PermissionGrant` | call | `permission.answer {id, decision: allow}` **spike** | human |
| `PermissionGrantSession` | call | `permission.answer {id, decision: allow, remember: {scope: session, patterns[]}}`. A rule that fails to save still allows once, and the result carries `rule_error` (the TUI's current behaviour) | human |
| `PermissionGrantForever` | call | same, with `scope: project \| global` | human |
| `PermissionDeny` | call | `permission.answer {id, decision: deny, reason?}` **spike** | human |
| `PermissionPending` | entity | `permission` entity **spike** | read |
| `PermissionYoloLevel` | entity | `modes.yolo` **spike** | read |
| `PermissionSetYoloLevel` | call | `modes.set {yolo}` **spike** | human |
| `PermissionBouncerConfigured` | entity | `modes.bouncer_configured` **spike** | read |
| `PermissionBouncerMode` | entity | `modes.bouncer` **spike** | read |
| `PermissionSetBouncerMode` | call | `modes.set {bouncer}` **spike** | human |
| `PermissionUnresolvedCount` | call | `permission.unresolved_count {since}` | read |
| `PermissionLastTriage` | entity | `config.options.last_permission_triage` in the projection | read |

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
| `ListSessionJobs` | entity | `job` entities (`session_id` field), `project` scope | read |
| `RunningJobs` | entity | same, `done == false` | read |

### Config (17)

| Workspace method | Fate | Wire | Access |
|---|---|---|---|
| `Config` | call + entity | `config.get`; `config.changed` (v1 design §7) | read |
| `DiagramsEnabled` | entity | `instance.diagrams_enabled` | read |
| `WorkingDir` | entity | `info.instance.working_dir` **spike** | read |
| `Resolver` | call | `provider.has_key {provider}`, `provider.test {provider}`; the resolver never leaves the host | human |
| `UpdatePreferredModel` | call | `model.set_preferred {scope, type, model}` | human |
| `SetCompactMode` | call | `config.set {scope, key: "options.tui.compact_mode", value}` | human |
| `SetTransparentBackground` | call | `config.set {scope, key: "options.tui.transparent", value}` | human |
| `SetProviderAPIKey` | call | `provider.set_credential {scope, provider, api_key \| oauth_token}`, write-only | human |
| `SetConfigField` | call | `config.set {scope, key, value}`; key on the server's allow-list, else `forbidden` | human |
| `RemoveConfigField` | dropped | No callers | - |
| `RefreshOAuthToken` | dropped | No UI callers; the host refreshes tokens itself | - |
| `InitializePrompt` | call | `project.init_prompt` → `{prompt}` | read |
| `ReloadConfigAndPlugins` | call | `config.reload` → `{config_error?, apply_error?, plugins_error?, warnings[]}`, errors as strings | human |
| `SkillStates` | call + entity | `skill.list`; `skills.changed` **spike**, replayed in snapshots | read |
| `ActiveSkillByName` | call | `skill.get {name}` → skill with instructions | read |
| `Subscribe` | call | `GET /v1/events` **spike** | read |
| `Shutdown` | host | - | - |

### MCP (12)

| Workspace method | Fate | Wire | Access |
|---|---|---|---|
| `MCPGetStates` | entity | `mcp` entities (`name, state, error, counts`), `project` scope, **spike** event `mcp.changed` | read |
| `MCPRefreshPrompts` | call | `mcp.refresh {name, what: prompts}` | human |
| `MCPRefreshResources` | call | `mcp.refresh {name, what: resources}` | human |
| `RefreshMCPTools` | call | `mcp.refresh {name, what: tools}` | human |
| `MCPRoutes` | call | `mcp.routes` → `{routes[], enabled}` | read |
| `ReadMCPResource` | call | `mcp.resource_read {name, uri}` | read |
| `GetMCPPrompt` | call | `mcp.prompt_get {client_id, prompt_id, args}`; the 30s timeout becomes the server's | read |
| `EnableDockerMCP` | call | `mcp.docker_set {enabled: true}` | human |
| `DisableDockerMCP` | call | `mcp.docker_set {enabled: false}` | human |
| `EnableMCP` | call | `mcp.set_enabled {name, enabled: true}` | human |
| `DisableMCP` | call | `mcp.set_enabled {name, enabled: false}` | human |
| `MCPAuthenticate` | call | `mcp.authenticate {name}`. The server opens the browser on its own host, and progress arrives as `mcp_auth.progress` events. A caller that isn't on the same host gets `same_host_required` | human |

That makes 10 + 7 + 21 + 18 + 6 + 4 + 12 + 9 + 17 + 12 = 116.

## 2. Calls with no Workspace method

| Call | Purpose | Access |
|---|---|---|
| `events.scope {add[], remove[]}` | Refocus without reconnecting **spike** | read |
| `client.ping` | Keep holds alive without a stream **spike** | read |
| `lead.message {session_id, text, interrupt?}` | Steer a running lead; resume an idle, done or failed one in the background as the chief's call (v1 design §4). Refused with `lead_closed`, or `lead_finishing` while a close runs | human |
| `lead.cancel {session_id}` | Cancel the lead's running call | human |
| `lead.close {session_id}` | As the `lead_close` tool. Refused with `lead_running` or `lead_open_questions` | human |
| `question.list {chief_session_id?, state?, answered_by?}` | The GUI's ledger of chief-handled questions | read |
| `usage.summary {from, to}` | Cost from `step_usage` grouped by chief session and by lead, for the GUI's cost breakdown. Times are Unix ms; the client picks its local day | read |
| `review.submit {worktree, branch, comments[{path, line, body}]}` | Revu's send-back; routing in v1 design §6. → `{routed_to: lead \| chief, session_id}` or `not_owner` | revu |
| `steers.ack {root_session_id, id}` | Acknowledge returned steers | human |
| `config.get` | The config projection | read |
| `provider.has_key`, `provider.test`, `provider.set_credential` | See Config | human |
| `instance.reload_preview` | Before `/reload-instance`: `{preflight_ok, preflight_error?, queued_by_session, jobs_to_kill[]}` | human |
| `instance.reload {confirmed}` | Start the restart drain in the upgrade design. `preflight_failed` if the new binary fails its check | human |

## 3. Entities

All are `state` class: a later value replaces an earlier one per key. Fields are snake_case. Times are Unix ms except session and message rows, which stay Unix seconds as stored.

| Entity (key) | Scope | Fields beyond today's type | Source |
|---|---|---|---|
| `instance` (`instance`) | global | `chief_session_ids[]`, `ready`, `busy`, `foreground_busy`, `model`, `diagrams_enabled`, `draining`, `build_id` | app, admission, coordinator |
| `modes` (`modes`) | global | as spike | permission service |
| `session` (`session:<id>`) | session, and global for conversational sessions | as spike `api.Session` | session service |
| `queue` (`queue:<session_id>`) | session | `items[]`, `paused`, `holds[]` | admission |
| `permission` (`permission:<id>`) | global and session | `tool`, `params` (the tool's permissions params as JSON, tagged by `tool`), `requester_session_id`, `bouncer`, `review` | permission service |
| `subagent_call` (`call:<id>`) | session (parent) | `state`, `background`, `runs_elsewhere`, `pending_steers[]`, `cost` | coordinator |
| `background_task` (`bg:<call_id>`) | global | as `agent.BackgroundTask` | coordinator |
| `lead` (`lead:<session_id>`) | global | `chief_session_id`, `handle`, `title`, `label`, `display_state` (working, error, done, interrupted, idle, closed), `state_since`, `current_activity {tool, summary, since}?`, `cost`, `created_at`, `finished_at`, `viewed_at`, `closed_at`, `last_error?`, `changes[]`, `pr_error?` | coordinator, session, changes refresher |
| `question` (`question:<id>`) | global and lead's session | today's `LeadQuestion` plus `answered_by`, `chief {verdict, proposal, reason}`, `source?` | session (DB claim) |
| `returned_steers` (`returned:<root_session_id>`) | session (root) | `items[{id, session_id, steers[], reason}]` | coordinator |
| `branch_summary` (`branch_summary:<session_id>`) | session | `run_id`, `agent`, `state`, `summary_id`, `error?` | branch summaries |
| `job` (`job:<id>`) | project | as `shell.JobInfo`, snake_case | shell manager |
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
 "pr": {"number": 231, "url": "https://github.com/...", "state": "open", "draft": false, "checks": "pending"}}
```

`pr.state` is `open`, `merged` or `closed`, and `draft` is separate. With no PR, the field is absent, and the client shows a local branch. A gh stack is one change per layer, and the client groups layers by matching `base` to another change's `branch`.

## 4. Events

Each type is listed once, with its class. Unknown types are skipped by clients.

| Type | Class | Scope | Notes |
|---|---|---|---|
| `snapshot`, `resumed`, `resync`, `head` | control | - | spike |
| `session.created`, `session.deleted` | ordered | session, global | spike |
| `session.updated` | state | session, global | spike |
| `session.busy` | state | session | spike |
| `message.created`, `message.deleted` | ordered | session | spike |
| `message.updated` | ordered if terminal, else state | session | spike |
| `message.append` | append | session | spike |
| `turn.started {session_id, turn_id, resumes?}` | ordered | session | new; `resumes` after a restart |
| `turn.finished {session_id, turn_id, outcome, error?}` | ordered | session | `outcome` added: done, failed, cancelled, restarting |
| `queue.changed` | state | session | spike |
| `queue.item_dropped {turn_id, reason}` | ordered | session | spike; `reason` adds `shutdown`, never for carried queues |
| `permission.requested`, `permission.resolved` | ordered | global, session | spike; `resolved` carries the request ID and the winning client |
| `permission.reviewed` | state | global, session | spike |
| `modes.changed`, `instance.changed` | state | global | `instance.changed` is new |
| `subagent_call.changed` | state | session (parent) | spike |
| `background_task.changed` | state | global | new |
| `lead.changed` | state | global | new |
| `lead_question.changed` | state | global, session | spike; carries the full `question` entity |
| `returned_steers.changed` | state | session (root) | replaces the `steers.returned` nudge |
| `branch_summary.changed` | state | session | spike |
| `job.changed` | state | project | new |
| `mcp.changed`, `lsp.changed`, `skills.changed` | state | project | spike |
| `commands.changed`, `config.changed` | state | project | new |
| `mcp_auth.progress {name, stage, detail}` | state | project | new |
| `notification` | ordered | global | spike; clients of the contract ignore `run_failed` for a turn they saw finish |

## 5. Error reasons

The spike's reasons stay: `bad_request`, `unknown_method`, `not_implemented`, `internal`, `not_found`, `not_queued`, `steer_delivered`, `busy`, `branch_summary_in_use`, `answer_in_flight`, `question_resolved`, `chief_read_only`, `lead_finishing`, `lead_closed`, `leaf_moved`, `already_resolved`, `same_host_required`, `forbidden`, `cancelled`.

New:

| Reason | When | Maps to |
|---|---|---|
| `chief_window` | `session.create` in a chief window | `ErrChiefWindowSessions` |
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
| Inventory §5 | `mcp.PromptCommands`, `mcp.Resources`, MCP types | `commands` entity, `mcp.resource_read`, `mcp` entity |
| Inventory §5 | `skills.GetLatestStates` | `skills` entity in the snapshot |
| Inventory §5 | `commands.LoadAllCommands` (project and plugin dirs) | `commands` entity |
| Inventory §5 | `config.Providers`, `HasSubscriptionLogin`, `GlobalConfigData` | fields in the config projection |
| Inventory §5 | `DockerMCPAvailabilityCached/Refresh` | `config.docker_mcp_available` in the projection; refreshed by `mcp.docker_set` |
| Inventory §5 | `Config().SetupAgents()` | `agent.init` |
| Inventory §5 | OAuth device and browser flows | Client runs the flow, then `provider.set_credential` |
| Inventory §5 | `TestConnection(Resolver)` | `provider.test` |
| Inventory §5 | `EnableJobWake` cast in `cmd/root.go` | Host: the serving process enables wakes; attach clients don't |
| Inventory §5 | `fsext.ListDirectory(".")`, `PrettyPath`, attachments, editor, file tracker paths | Same host in v1: the client uses server paths directly. Path mapping waits for TCP or a phone |
| Inventory §5 | Clipboard, notifications, browser, recovery, herdr, `shell.*` formatting, reload handoff | Client |
| Inventory §4 | `PermissionRequest.Params any` | `permission.params` JSON tagged by `tool`; the tool param types are part of the contract |
| Inventory §4 | `AgentTakeReturnedSteers` destructive read | `returned_steers` + `steers.ack` |
| Inventory §4 | `AgentPause` / `AgentInterruptBackgroundTasks` closures | Host; `instance.reload` |
| Inventory §4 | `MCPAuthenticate` callbacks | `mcp.authenticate` + `mcp_auth.progress` |
| Inventory §4 | `any`-typed config writers | `config.set` with a JSON value against the allow-list; `provider.set_credential` |
| Inventory §4 | Coordinator pointer swap | `instance.ready` |
