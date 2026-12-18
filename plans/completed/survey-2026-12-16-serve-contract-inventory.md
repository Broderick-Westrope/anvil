# Anvil serve-contract inventory

Baseline is `spike/anvil-serve-contract` at `f923f5741`. Paths are relative to the repo root. `workspace.go` is `internal/workspace/workspace.go` (interface at L87-322) and `app_workspace.go` is its only implementation.

## 0. Headline findings

1. **Prior art exists in git.** A full server stack (`internal/backend`, `client`, `proto`, `server`) was deleted in `782c46073` (PR #37). Stale remnants:
   - `workspace.go:3-4` still says "Two implementations exist".
   - `config/resolve.go:20-29` has an `identityResolver` "used in client mode".
   - `pubsub/events.go:18-32` defines `Payload`/`PayloadType` with 7 discriminators and zero users.
   - `plans/survey-2026-10-10-workspace.md` surveys the forwarding layer.
2. **The event bus is a Go-type fan-in.** `app.events` is a `Broker[tea.Msg]` (app.go:157) carrying 14 different Go types. Nothing is discriminated or versioned. `Event.MustDeliver` is `json:"-"` (events.go:53), so it would be lost on the wire.
3. **Message events are whole cumulative snapshots.** The payload is a full `message.Message`, not a delta. They arrive at up to about 30/s per streaming message (33ms debounce, message.go:23), for every session in the process, with no per-session filtering.
4. **Several flows are not RPC-shaped.**
   - `AgentRun` blocks for the whole turn when the session is idle, and returns `nil, nil` immediately when it queues (admission.go:306-373).
   - `AgentPause`/`AgentInterruptBackgroundTasks` return resume funcs. `AgentSetQueueDialogOpen`, `SetComposerState` and `AgentSetQueuePaused` set server-side holds that nothing releases if the client dies.
   - `MCPAuthenticate` takes two callbacks.
5. **A daemon needs per-project instances, not one `App`.** Working dir is fixed at process start via `os.Chdir` and `config.Init`. MCP, LSP, skills and the shell manager are package-level globals. Tools, prompt, permissions and LSP read `store.WorkingDir()`, never `session.WorkingDir`.
6. **The TUI reads a lot of server-side state outside the Workspace seam.** Examples: `app.GetLSPStates()`, `mcp.PromptCommands()`, `skills.GetLatestStates()`, `commands.LoadAllCommands`, direct file reads for attachments, and `fsext.ListDirectory(".")`. See §5.
7. **Cross-process coordination assumes one host.** `InstanceDead` uses pid and start token ("Every process sharing the database runs on this host", jobstore/liveness.go:24). Flocks and DB claims are the other mechanisms.

---

## 1. Workspace interface classification (116 methods)

**Legend**
- **Kind:** query, command, live (live-state read polled from Update/Draw), hint (UI-local hint with a server-side effect), config, lifecycle, pure (no IO).
- **Wire:**
  - ✔ round-trips with `encoding/json` as-is.
  - ✔u encodes but the struct has no JSON tags. Keys would be Go-case; the repo style is snake_case (AGENTS.md "Code style").
  - ✘ not as-is, with the reason.
- **time.Time** is fine (RFC3339). Session timestamps are int64 Unix seconds, except chief/lead tables, which are Unix ms (AGENTS.md).
- **Calls:** `count/files, example`, counted over `internal/ui` and `internal/cmd`, excluding tests and comments.
- **Hot:**
  - D = every `Draw`/`View`.
  - U = every `Update`.
  - T = 1s elapsed tick (ui.go:2016).
  - E = per message/session event handler.
  - "–" = user action or startup only.
  - Hot-path evidence:
    - `UI.Draw` calls `updateSidebarScrollState`, which rebuilds the whole sidebar every Draw in non-compact chat (ui.go:3695, sidebar.go:153-216).
    - `defer m.syncQueue()` runs on every Update (ui.go:812).
    - `trackHerdrState` runs after every Update (ui.go:804).

Impl notes: `refuseChiefWrite` guards every method marked **G**. It is `session.RefuseChiefWrite` (session/lead.go:34-46) with `ChiefSessionID() != ""` as the lease flag (app_workspace.go:72).

### 1.1 Sessions (10)

| Method (workspace.go L) | Kind | Args → return; wire | Calls | Hot |
|---|---|---|---|---|
| CreateSession (89) | command | `(ctx, title) → (session.Session, error)`; ✔u. Returns `ErrChiefWindowSessions` in a chief window; stamps the store's working dir, symlinks resolved (app_workspace.go:77-87) | 1/1, ui.go:5163 | – |
| GetSession (90) | query | `(ctx, id) → (Session, error)`; ✔u (`Todos []Todo` is tagged) | 9/3, model/session.go:75 | – |
| ListSessions (91) | query | `(ctx, workingDir) → ([]Session, error)`; ✔u. `""` = all projects (dialog/sessions.go:574) | 5/3, dialog/sessions.go:75 | – |
| SaveSession (92) | command | `(ctx, Session) → (Session, error)`; ✔u. Writes title/tokens/todos only, never Cost (session.go:120-124). **G** | 1/1, dialog/sessions.go:433 | – |
| RenameSession (93) | command | `(ctx, id, title, custom bool) → error`; ✔. **G** | 1/1, ui.go:2456 | – |
| SetSessionPin (94) | command | `(ctx, id, pinned, note) → error`; ✔. **G** | 2/1, ui.go:5672 | – |
| DeleteSession (95) | command | `(ctx, id) → error`; ✔. Also `coordinator.ForgetSession` (app_workspace.go:125). No **G**; the service refuses the chief itself (`ErrDeleteChief`) | 1/1, dialog/sessions.go:396 | – |
| CreateAgentToolSessionID (96) | pure | `(messageID, toolCallID) → string` (`messageID$$toolCallID`); ✔. Could be a client library function | 2/2, background_tasks.go:221 | – |
| ParseAgentToolSessionID (97) | pure | `(id) → (msgID, callID, ok)`; ✔ | 4/3, subagent_steer.go:191 | E (ui.go:2203 per child message) |
| ChiefSessionID (101) | config (process identity) | `() → string`; ✔. Reads `store.Overrides().ChiefSessionID` | 9/8, subagent_steer_lead.go:48 | E (`toolItemOptions` on new tool items, ui.go:1652-1658, 1998) |

### 1.2 Messages (7)

| Method | Kind | Args → return; wire | Calls | Hot |
|---|---|---|---|---|
| ListMessages (104) | query | `(ctx, sid) → ([]message.Message, error)`; ✘ `Parts []ContentPart` is an interface. Calls `Messages.FlushAll` first (app_workspace.go:145) | 3/2, session.go:89 | – |
| ListUserMessages (105) | query | `(ctx, sid) → ([]Message, error)`; ✘ | 1/1, history.go:42 | – |
| ListUserMessagesByWorkingDir (106) | query | `(ctx, dir) → ([]Message, error)`; ✘ | 1/1, history.go:44 | – |
| GetBranchPath (107) | query | `(ctx, leafID) → ([]Message, error)`; ✘. No flush, unlike ListMessages | 3/3, dialog/branch.go:38 | – |
| GetAllSessionMessages (108) | query | `(ctx, sid) → ([]Message, error)`; ✘. Whole tree, all branches | 1/1, dialog/tree.go:77 | – |
| MoveLeaf (109) | command | `(ctx, sid, leafID) → error`; ✔. **G** | 1/1, ui.go:5503 | – |
| WriteMetadataEntry (113) | command | `(ctx, sid, message.CreateMessageParams) → error`; ✘ `Parts []ContentPart`. **G**; rejects non-empty `ParentMessageID`; runs through the session queue via `RunInSession` (app_workspace.go:179-194) | 1/1, ui.go:2834 | – |

### 1.3 Agent (49)

| Method | Kind | Args → return; wire | Calls | Hot |
|---|---|---|---|---|
| AgentRun (118) | command | `(ctx, sid, prompt, agent.QueuedInput) → error`; ✔u (`Attachments[].Content []byte`, base64, ≤5MB each, common.go:20). **Blocks to turn end** on an idle session; `nil` when queued. UI passes `context.Background()` and treats `context.Canceled` as success (ui.go:5143) | 1/1, ui.go:5141 | – |
| AgentCancel (119) | command | `(sid)`; ✔ | 2/1, ui.go:5220 | – |
| AgentIsBusy (120) | live | `() → bool`; process-wide | 1/1, ui.go:5035 | D (progress bar, ui.go:3906) |
| AgentIsSessionBusy (121) | live | `(sid) → bool`; ✔ | 9/7, dialog/sessions.go:451 | dialog render; polled 200ms ≤25× during tree nav (ui.go:5443) |
| AgentIsStepRunning (125) | live | `(assistantMsgID) → bool`; ✔ | 1/1, tool_timer.go:60 | **T**, once per timer-candidate tool item in every chat |
| AgentModel (126) | live | `() → AgentModel{catwalk.Model, config.SelectedModel}`; ✔ (tagged upstream), large copy | 3/3, landing.go:16 | **D** (sidebar `modelInfo`, landing) |
| AgentIsReady (127) | live | `() → bool` (= coordinator non-nil) | 12/6, dialog/sessions.go:447 | **U** (`syncQueue`, pills.go:353), D (landing.go:15) |
| AgentQueuedPrompts (128) | live | `(sid) → int` | 2/2, ui.go:5219 | **U** (`syncQueue`) |
| AgentQueuedItems (129) | live | `(sid) → []agent.QueuedItem`; ✔u | 4/2, queue_controls.go:193 | D (pills.go:310, expanded queue); per event while the queue dialog is open (queue_controls.go:216-223) |
| AgentQueuedPromptsTotal (130) | live | `() → int` | 2/2, reload.go:287 | – |
| AgentQueuedItemsBySession (131) | live | `() → map[string][]QueuedItem`; ✔u | 1/1, reload.go:321 | – |
| AgentRemoveQueued (132) | command | `(sid, itemID) → (QueuedInput, error)`; ✔u. Sentinel `ErrNotQueued` | 2/1, queue_controls.go:305 | – |
| AgentEditQueued (133) | command | same; also pauses the queue | 1/1, queue_controls.go:368 | – |
| AgentMoveQueued (134) | command | `(sid, itemID, delta int) → error`; ✔ | 1/1, queue_controls.go:300 | – |
| AgentSetQueuePaused (135) | command (server-held state) | `(sid, paused)`; ✔ | 2/1, queue_controls.go:274 | – |
| AgentQueuePaused (136) | live | `(sid) → bool` | 3/2, queue_controls.go:207 | **U** (`syncQueue`, pills.go:357) |
| AgentEndQueueEdit (137) | hint | `(sid)`; releases a pause the edit set | 1/1, queue_controls.go:178 | – |
| AgentSetQueueDialogOpen (138) | hint, server-side hold | `(sid, open)`; holds queued prompts while a dialog is open. **Leaks if the client dies** | 2/1, queue_controls.go:410 | – |
| AgentClearQueue (139) | command | `(sid)` | 1/1, queue_controls.go:296 | – |
| AgentSteerSubagent (142) | command | `(childSID, text, interrupt) → error`; ✔ | 1/1, subagent_steer.go:351 | – |
| AgentCancelSubagent (144) | command | `(childSID) → bool` | 1/1, subagent_steer.go:318 | – |
| AgentSubagentRunning (147) | live | `(childSID) → bool` | 9/4, subagent_steer_lead.go:101 | D (`isViewedSubagentRunning`, sidebar.go:134), T (ui.go:1416) |
| AgentCallRunning (151) | live | `(session.SubagentCall) → bool`; ✔u. Server-side liveness via `CallOwnedElsewhere` | 1/1, background_tasks.go:236 | – |
| AgentRunningBackgroundTasks (154) | live | `(parentSID or "") → []agent.BackgroundTask`; ✔u | 3/2, dialog/sessions.go:464 | 30s resync (background_tasks.go:105, 331), dialog render |
| AgentBackgroundRequester (158) | live | `(sid) → string`; "reads only memory, so the TUI may call it from Update" | 1/1, ui.go:5876 | permission-dialog open |
| AgentInterruptBackgroundTasks (162) | lifecycle | `(ctx) → (reopen func())`; ✘ func. Refuses and interrupts all background calls, process-wide | 1/1, reload.go:384 | – |
| GetSubagentCall (165) | query | `(ctx, callID) → (session.SubagentCall, error)`; ✔u. Callers match `sql.ErrNoRows` (ui.go:1736, background_tasks.go:227, 288) | 2/2, background_tasks.go:225 | – |
| AgentTakeReturnedSteers (168) | command (destructive read) | `(rootSID) → []agent.SubagentSteersReturned`; ✔u. Returns and forgets | 1/1, subagent_steer.go:399 | – |
| AgentSubagentQueuedMessages (172) | live | `(childSID) → []agent.PendingSteer`; ✔u | 3/2, subagent_steer.go:448 | footer render |
| AgentRemoveSubagentSteer (176) | command | `(childSID, id) → error`; sentinel `ErrSteerDelivered` | 1/1, subagent_steer_queue.go:55 | – |
| AgentTakeBackSubagentSteer (177) | command | `(childSID, id) → (string, error)` | 1/1, subagent_steer_queue.go:71 | – |
| AnswerLeadQuestion (181) | command | `(ctx, id int64, text) → (answerSentAt int64, error)`; sentinels in §4 | 1/1, subagent_steer_lead.go:112 | – |
| AgentIsForegroundBusy (184) | live | `() → bool` | 1/1, ui.go:5045 | herdr snapshot, U when herdr is on (herdr.go:50-52) |
| ChiefLeads (187) | query | `(ctx, chiefSID) → ([]workspace.ChiefLead, error)`; ✔u. Embeds `session.ChiefLead` and `[]LeadQuestion`. Liveness computed server-side | 1/1, leads.go:208 | 30s resync, 1s age tick, plus on 6 event types (leads.go:121-123) |
| MarkLeadViewed (190) | command | `(ctx, sid) → error` | 1/1, leads.go:376 | – |
| AgentSummarize (191) | command | `(ctx, sid) → error` | 1/1, ui.go:2425 | – |
| AgentStartBranchSummary (196) | command | `(agent.BranchSummaryRequest) → (runID string, error)`; ✔u. **G**, no ctx. Progress arrives as `branchsummaries.Event` | 1/1, branch_summary.go:418 | – |
| AgentCancelBranchSummary (198) | command | `(sid)` | 1/1, branch_summary.go:143 | – |
| AgentBranchSummaryRunning (201) | live | `(sid) → bool` | 1/1, branch_summary.go:115 | – |
| AgentDiscardBranchSummary (203) | command | `(ctx, sid, summaryID) → error`; **G**; sentinel `ErrBranchSummaryInUse` | 1/1, branch_summary.go:450 | – |
| AgentBranchSummarizers (206) | query | `() → []string` | 1/1, branch_summary.go:291 | – |
| AgentCarryResults (211) | command | `(ctx, sid) → (newLeaf string, error)` | 1/1, ui.go:5516 | – |
| AgentBranchWorthSummarizing (214) | query | `(ctx, fromLeaf, target) → (bool, error)` | 1/1, branch_summary.go:235 | – |
| AgentRegenerateTitle (215) | command | `(ctx, sid) → error`; **G** | 1/1, ui.go:2477 | – |
| AgentPause (219) | lifecycle | `(ctx, budget) → (resume func(), error)`; ✘ func. Process-wide; `ErrBusy` | 1/1, reload.go:386 | – |
| UpdateAgentModel (220) | command (rebuild) | `(ctx) → error` | 5/1, ui.go:2514 | – |
| InitOrchestratorAgent (221) | lifecycle | `(ctx) → error`. Swaps `app.AgentCoordinator` and attaches 4 event sources (app.go:613-648) | 1/1, ui.go:2928 | – |
| SetComposerState (225) | hint | `(sid, open, hasDraft, navigating)`; per-process, no TTL. Feeds `jobWaker.composer` (job_waker.go:49) | 2/1, composer_state.go:48 | **U** (`syncComposerState`, on change only) |
| GetDefaultSmallModel (226) | query/config | `(providerID) → config.SelectedModel`; ✔ | 1/1, ui.go:2889 | – |

### 1.4 Permissions (12)

| Method | Kind | Args → return; wire | Calls | Hot |
|---|---|---|---|---|
| PermissionGrant (229) | command | `(permission.PermissionRequest)`; ✘ `Params any` (type-switched in the dialog). Impl needs only `ID`/`ToolCallID` (permission.go:232-247) | 3/1, ui.go:2643 | – |
| PermissionGrantSession (230) | command | `(sid, toolPat, inputPat, config.PermissionAction) → error`; ✔ | 1/1, ui.go:2647 | – |
| PermissionGrantForever (231) | command | `(toolPat, inputPat, action, config.Scope) → error`; writes project or global config | 1/1, ui.go:2661 | – |
| PermissionDeny (232) | command | `(PermissionRequest, reason)`; same `Params` issue | 1/1, ui.go:2674 | – |
| PermissionPending (233) | live | `() → (permission.PendingPermission, bool)`; ✔u. At most one pending per process (permission.go:97-98) | 2/2, tool_timer.go:40 | **T** (once per pass), **U** with herdr (herdr.go:44) |
| PermissionYoloLevel (234) | live | `() → config.YoloLevel` (int, has `String()`) | 4/3, reload.go:408 | – |
| PermissionSetYoloLevel (235) | command | `(level)` | 1/1, ui.go:6396 | – |
| PermissionBouncerConfigured (236) | live | `() → bool` | 6/4, commands.go:583 | D (`FullHelp`, ui.go:4119, 4212) |
| PermissionBouncerMode (237) | live | `() → permission.BouncerMode` (string). A distinct `config.BouncerMode` also exists, config/bouncer.go:24 | 5/5, sidebar.go:96 | **D** |
| PermissionSetBouncerMode (238) | command | `(mode)` | 1/1, ui.go:6414 | – |
| PermissionUnresolvedCount (239) | query | `(ctx, since time.Time) → (int, error)`; ✔ | 1/1, ui.go:6446 | – |
| PermissionLastTriage (240) | query | `() → time.Time`; reads the in-memory config copy (app_workspace.go:512) | 1/1, ui.go:6454 | – |

### 1.5 FileTracker (3), LSP (4), Jobs (2)

| Method | Kind | Args → return; wire | Calls | Hot |
|---|---|---|---|---|
| FileTrackerRecordRead (243) | command | `(ctx, sid, path)`. Server reads and hashes `path`, so it must exist on the server host; relative paths use the process cwd (filetracker/service.go:112-118) | 1/1, compose_target.go:128 | – |
| FileTrackerLastReadTime (244) | query | `(ctx, sid, path) → time.Time` | 1/1, ui.go:4918 | – |
| FileTrackerListReadFiles (245) | query | `(ctx, sid) → ([]string, error)` | 1/1, session.go:80 | – |
| LSPStart (248) | command (no error) | `(ctx, path)`; `path` is a server path | 2/2, compose_target.go:129 | – |
| LSPStopAll (249) | command | `(ctx)`; runs on session switch (ui.go:5952) | 1/1, ui.go:5952 | – |
| LSPGetStates (250) | live | `() → map[string]workspace.LSPClientInfo`; ✘ `Error error` | 1/1, header.go:107 | **D** (compact header) |
| LSPGetDiagnosticCounts (251) | live | `(name) → lsp.DiagnosticCounts`; ✔u. Reads the live `*lsp.Client` | 1/1, lsp.go:37 | **D** (once per client) |
| ListSessionJobs (257) | live | `(sid) → []shell.JobInfo`; ✔u. In-process manager only, plus ancestry walk (job_sessions.go) | 1/1, jobs.go:44 | **D** (sidebar, jobs.go:91), T |
| RunningJobs (259) | live | `() → []shell.JobInfo`; in-process only | 1/1, reload.go:281 | – |

### 1.6 Config and lifecycle

| Method | Kind | Args → return; wire | Calls | Hot |
|---|---|---|---|---|
| Config (262) | config | `() → *config.Config`; ✘ as-is (see below) | 48 `.Config()` sites; wrapper `Common.Config()` common.go:46 | **D, E** |
| DiagramsEnabled (264) | config | `() → bool` (startup snapshot) | 1/1, ui.go:493 | – |
| WorkingDir (265) | config | `() → string` | 14/9, dialog/sessions.go:75 | **D, View** (ui.go:3896, header.go:292, sidebar.go:167, landing.go:27) |
| Resolver (266) | config | `() → config.VariableResolver`; ✘ interface | 3/2, api_key_input.go:294 | – |
| UpdatePreferredModel (269) | command | `(Scope, SelectedModelType, SelectedModel) → error`; ✔ | 4/1, ui.go:2511 | – |
| SetCompactMode (270) | command | `(Scope, bool) → error`; TUI preference stored in shared config | 1/1, ui.go:4288 | – |
| SetTransparentBackground (271) | command | same | 1/1, ui.go:2531 | – |
| SetProviderAPIKey (272) | command | `(Scope, providerID, apiKey any) → error`. `any` is a `string` (api_key_input.go:310) or `*oauth.Token` (oauth.go:621); then `SignalAuthComplete` | 2/2, api_key_input.go:310 | – |
| SetConfigField (273) | command | `(Scope, key, value any) → error`. Values seen: bool, string, `[]config.SelectedModel` (models.go:489, ui.go:2399, 3856, 6321) | 4/2, models.go:489 | – |
| RemoveConfigField (274) | command | 0 callers (dead) | 0 | – |
| RefreshOAuthToken (275) | command | 0 UI callers (coordinator calls the store directly, coordinator.go:1894) | 0 | – |
| InitializePrompt (278) | query | `() → (string, error)` | 1/1, ui.go:5103 | – |
| ReloadConfigAndPlugins (285) | lifecycle | `(ctx) → workspace.ReloadReport`; ✘ 3× `error`, `[]PluginWarning{Err error}`. Calls `Pause(2s)` internally (app_workspace.go:648-677) | 1/1, reload_report.go:37 | – |
| SkillStates (288) | query | `() → []*skills.SkillState`; ✘ `Err error` | 1 call, reload_report.go:42 | – |
| ActiveSkillByName (291) | query | `(name) → *skills.Skill`; ✔ tagged, includes `Instructions`. Four sites pass it as a func value into `commands.Expand`/`composerFromMessage` (ui.go:980, 2727, 4788, 5621) | 8/2, feature_host.go:254 | – |
| Subscribe (320) | lifecycle | `(*tea.Program)`; ✘ | 1/1, cmd/root.go:233 | – |
| Shutdown (321) | lifecycle | `()`; 0 UI calls; cmd uses the `cleanup` closure (root.go:418) | 0 | – |

**`Config()` as a wire type:**
- It is tagged for file I/O, but `ProviderConfig.APIKey` (`api_key`) and `OAuthToken` (`oauth`) are serialised (config.go:110-114).
- Unexported state is lost: `userAgentOverrides`, `agentsInitialized`.
- UI call-sites use methods and fields:
  - `Providers.Get/Seq2`, `MCP.Sorted()`, `Options.BranchSummaryOffer()`.
  - `Options.TUI.{DiffMode,CompactMode,Mouse,Transparent,Completions.Limits()}`, `Options.DisableNotifications`, `Options.ExpandedTools`, `Options.DisabledSkills`.
  - `Models`, `RecentModels`, `IsConfigured()`, `GetModelByType`, `GetModel`, `GetProviderForModel`.
- One caller mutates the live object: `m.com.Config().SetupAgents()` (ui.go:2927).
- No config-changed event exists. `autoReload` runs only after own writes (store.go:471, 599).

### 1.7 MCP (12)

| Method | Kind | Args → return; wire | Calls | Hot |
|---|---|---|---|---|
| MCPGetStates (294) | live | `() → map[string]mcptools.ClientInfo`; ✘ `Error error`, `Client *ClientSession` (live, with cancel func) | 2/1, ui.go:567 | on `mcp.Event` (ui.go:6249) |
| MCPRefreshPrompts (295) | command | `(ctx, name)` | 1/1, ui.go:6260 | – |
| MCPRefreshResources (296) | command | `(ctx, name)` | 1/1, ui.go:6274 | – |
| RefreshMCPTools (297) | command | `(ctx, name)` | 1/1, ui.go:6267 | – |
| MCPRoutes (300) | query | `() → ([]agenttools.MCPRouteInfo, bool)`; ✔u | 1/1, ui.go:5320 | – |
| ReadMCPResource (301) | query | `(ctx, name, uri) → ([]MCPResourceContents, error)`; ✔ tagged | 1/1, ui.go:4960 | – |
| GetMCPPrompt (302) | query | `(clientID, promptID, args map[string]string) → (string, error)`; no ctx (hidden 30s timeout, app_workspace.go:741) | 1/1, ui.go:6216 | – |
| EnableDockerMCP (303) | command | `(ctx) → error` | 1/1, ui.go:6341 | – |
| DisableDockerMCP (304) | command | `() → error` | 1/1, ui.go:6349 | – |
| EnableMCP (305) | command | `(ctx, name) → error` | 1/1, ui.go:2783 | – |
| DisableMCP (306) | command | `(name) → error` | 1/1, ui.go:2785 | – |
| MCPAuthenticate (312) | lifecycle | `(ctx, name, openURL func(string) error, progress func(mcpauth.Stage, string)) → error`; ✘ 2 funcs | 1/1, mcp_auth.go:120 | – |

**Dead surface** (survey `plans/survey-2026-10-10-workspace.md`): `RemoveConfigField`, `RefreshOAuthToken`, and `workspace.LSPEvent`/`LSPEventType` (workspace.go:60-75). The UI uses `app.LSPEvent` instead.

---

## 2. Event streams

**Wiring**
- `setupEvents` (app.go:557-576) runs 9 `setupSubscriber` goroutines. Each forwards `pubsub.Event[T]` unchanged into `app.events` (`Broker[tea.Msg]`). It picks `PublishMustDeliver` or `Publish` by `event.MustDeliver` (app.go:600-604).
- `InitOrchestratorAgent` adds 4 more (app.go:643-646), only once a coordinator exists.
- `UpdateAvailableMsg` is published straight to `app.events` (app.go:983).
- `App.Subscribe(program)` forwards every event with `program.Send` (app.go:732-762). `SendEvent` (app.go:273) has no callers.
- Broker semantics (pubsub/broker.go):
  - 64-slot buffer per subscriber (:34).
  - `Publish` is lossy and counts drops.
  - `PublishMustDeliver` blocks up to 50ms per subscriber, then drops (:39, 193-227).
  - There is no replay: events published before `Subscribe` are lost (the skills handler comment, ui.go:1109-1118, admits this).
  - Per-source order is preserved. Cross-source order is not (separate goroutines).

| # | Source (registered at) | Payload type (file:line) | Kinds | Delivery | Frequency / size | Serialisable as-is |
|---|---|---|---|---|---|---|
| 1 | messages (app.go:561) | `message.Message` (content.go:275) | created (message.go:470), updated (:648/650), deleted (:271, 323) | Updates are must-deliver only when `shouldFlushNow` (message.go:688-720): finished, tool-call set changed or finished, a tool call's `StartedAt` changed, reasoning finished. All other updates, creates and deletes are lossy | Per stream delta, debounced to 33ms per message (message.go:23, 537). Terminal changes flush at once. **Whole cumulative snapshot** (`snap := p.latest`, :191). Each flush is also a full-parts SQL UPDATE (:662). Fires for every session in the process, including child, title and summarizer sessions. Tool results carry base64 `Data` | ✘ interface `Parts`; see §3 |
| 2 | sessions (app.go:560) | `session.Session` (session.go:66) | created (:199, 219, 239; lead.go:189), updated (:324, 335, 367, 392, 410, 419, 438, 463; subagent.go:327), deleted (:276) | Lossy only | Per `Save`/`AddCost`/`UpdateTitleAndUsage`/leaf move/pin/rename, roughly per step. Full row with todos | ✔u |
| 3 | permissions (app.go:562) | `permission.PermissionRequest` (permission.go:113) | created = prompt, updated = reviewer result | Prompt creation is **lossy** (`s.Publish`, review.go:250, 262). Review update is must-deliver (:234) | Human-paced | ✘ `Params any`; UI type-switches on `tools.*PermissionsParams` (dialog/permissions.go:763-1000) |
| 4 | permissions-notifications (app.go:563) | `PermissionNotification` (permission.go:106) | created | Lossy | 2-3 per permission-gated tool call (permission.go:233, 284; decision.go:213) | ✔ tagged |
| 5 | agent-notifications (app.go:564) | `notify.Notification` (notify/notify.go:40) | created | `TypeAgentFinished` is lossy (agent.go:520). `TypeRunFailed`, `TypeNetworkStuck`, `TypeNetworkBack`, `TypeNetworkWaitStopped` and `TypeRetryWaitStopped` use must-deliver `publishSure` (coordinator.go:695, network_wait.go:154, 162, 182, 212-222). `TypeNetworkWait` and `TypeRetryWait` are lossy (network_wait.go:149, 175) | Low; once per run end or failure | ✔u (`Wait time.Duration` encodes as an int, ns) |
| 6 | mcp (app.go:565) | `mcp.Event` (mcp/init.go:205): `{Type uint, Name, State, Error error, Counts}`. Kinds: StateChanged, ToolsListChanged, PromptsListChanged, ResourcesListChanged, NeedsAuth (:192-202) | updated | Lossy (init.go:735-815, settle.go:21) | Connect/refresh bursts | ✘ `Error error` |
| 7 | lsp (app.go:566) | `app.LSPEvent` (lsp_events.go:21): `{Type, Name, State, Error error, DiagnosticCount}` | updated (:76, 92) | Lossy | Per diagnostics change, can be bursty. The UI then re-reads `app.GetLSPStates()` rather than the payload (ui.go:1107-1108) | ✘ `Error error` |
| 8 | skills (app.go:567) | `skills.Event{States []*SkillState}` (skills.go:89) | updated (skills.go:124) | Lossy; typically published before subscription, so effectively dropped (ui.go:1109-1118) | Once per discovery | ✘ `SkillState.Err error` |
| 9 | branch-summaries (app.go:568) | `branchsummaries.Event` (service.go:41): `{SessionID, RunID, Agent, State, SummaryID, Err error}` | updated | Must-deliver (:130, 147) | Twice per run | ✘ `Err error` |
| 10 | subagent-steers (app.go:643) | `agent.SubagentSteersReturned` (subagent_call.go:42) | created | Lossy "nudge only"; the data stays queued for `TakeReturnedSteers` (subagent_call.go:778-780) | Rare | ✔u |
| 11 | subagent-calls (app.go:644) | `agent.SubagentCallChanged` (agent_events.go:14) | updated | Must-deliver (:85) | Per task-call start, end, lease release | ✔u |
| 12 | lead-questions (app.go:645) | `agent.LeadQuestionChanged` (agent_events.go:26) | updated | Must-deliver (:99) | Per question state change | ✔u |
| 13 | session-busy (app.go:646) | `agent.SessionBusyChanged` (agent_events.go:34) | updated | Must-deliver (:81) | Per run start/end | ✔u |
| 14 | update check (app.go:975-988) | `app.UpdateAvailableMsg` (app.go:49), a bare `tea.Msg` | n/a | Lossy; up to 30s after start; dropped if no subscriber yet | Once | ✔u |

**Message coalescing** (message/message.go)
- `Update` clones the message and buffers it per ID. A timer (33ms) or a terminal change flushes: SQL write, then publish the snapshot (message.go:493-560, 595-660).
- `FlushAll` is called by `AppWorkspace.ListMessages` (app_workspace.go:145) and at shutdown (app.go:895), but not by `GetBranchPath`. `loadSession` therefore buffers and replays events that arrive during its three non-atomic reads (session.go:62-115; ui.go:848-858).
- Bytes per stream grow quadratically in text length (full text per event).
- Message events written by *other* processes are never published here. Only this process's own `Service` publishes.

**State that changes with no event today (UI polls or infers)**
- 1s elapsed tick: `AgentIsStepRunning`, `PermissionPending`, `ListSessionJobs`.
- 30s resync: background tasks (background_tasks.go:105), leads (leads.go:30); plus a 1s leads age tick.
- 250ms herdr poll while not idle (herdr.go:13).
- 200ms idle poll in tree navigation (ui.go:5443).
- Queue contents and pause, yolo and bouncer mode, config changes, job state, MCP route map: no events. After any event, `queueControls.Observe` re-reads `AgentQueuedItems` while its dialog is open (queue_controls.go:216-223).
- Other processes' state (leads, background calls) is visible only through DB reads on those polls.

**Not a stream:** job events (`jobevents.Store`) feed only the agent; the UI sees their results as `job_event` messages (stream #1).

---

## 3. Message/part model and existing JSON

**`message.Message`** (content.go:275-298): `ID, Role, SessionID, Parts []ContentPart, Model, Provider, ParentMessageID, MessageType, CreatedAt, UpdatedAt` (int64 Unix **seconds**) plus unexported `textAccum`/`thinkingAccum` builders. It has **no JSON tags**. `Clone()` is a shallow part copy (content.go:599).
- `Role`: assistant, user, system, tool (:19-26).
- `MessageType`: message, compaction, branch_summary, label, model_change, thinking_level_change, mcp_toggle (legacy), workflow_run (legacy), job_event, subagent_injection (:53-74).
- `FinishReason`: end_turn, max_tokens, tool_use, canceled, error, content_filter, unknown.

**`ContentPart`** is a sealed interface (`isPart()`), with these variants:

| Part (content.go) | Fields | JSON tags |
|---|---|---|
| ReasoningContent :80 | Thinking, Signature, ThoughtSignature, ToolID, `ResponsesData *openai.ResponsesReasoningMetadata` (external type), StartedAt/FinishedAt (Unix s) | yes |
| TextContent :95 | Text | yes |
| ImageURLContent :105 | URL, Detail | yes |
| BinaryContent :116 | Path, MIMEType, Data []byte | **none** (keys `Path`/`MIMEType`/`Data`) |
| ToolCall :132 | ID, Name, Input (JSON string), ProviderExecuted, Finished, StartedAt (Unix ms) | yes |
| ToolResult :152 | ToolCallID, Name, Content, Data (base64), MIMEType, Metadata (JSON string), IsError, FinishedAt (Unix ms) | yes |
| Finish :168 | Reason, Time, Message, Details | yes |
| CompactionContent :178 | Summary, FirstKeptEntryID, TokensBefore | yes |
| BranchSummaryContent :187 | Summary, FromID, ChildSessionID, Agent, `Ledger BranchLedger{Modified, Read, Events []LedgerEvent{Tool, Command, Dir, Status, Refs}}` | yes |
| LabelContent :234 | TargetID, Label | yes |
| ModelChangeContent :242 | Provider, ModelID | yes |
| ThinkingLevelChangeContent :250 | ThinkingLevel | yes |
| MCPToggleContent :258 (legacy) | ServerName, Enabled | yes |
| WorkflowRunContent :267 (legacy) | RunID, Command, Input | yes |
| InjectionContent (injection.go:48) | Source, Kind, Text, CallID, Attempt, MaxAttempts, Reason, QuestionID, `QuestionSentAt` (`json:"-"`, not stored) | yes |
| NoticeSourcesContent (notice_sources.go:28) | `Sources []NoticeSource{ID, Start, Kind, Text}` | yes |

- Type-erased fields the UI decodes: `ToolCall.Input` and `ToolResult.Metadata` are JSON strings. The UI imports about 25 `internal/agent/tools` Params/Metadata types to decode them (BashParams, ViewParams, EditParams/EditResponseMetadata, MultiEdit*, Write*, Fetch*, WebFetch*, AgenticFetch*, Grep/Glob/LS, Todos*, Job*, LSP*, and others). That is 15 UI files. The tool schemas are therefore part of the client contract.

**Existing serialisation (DB):**
- `marshalParts` (message.go:928-981) writes `[{"type": <partType>, "data": <part>}]`. The 16 type tags are at message.go:902-920: reasoning, text, image_url, binary, tool_call, tool_result, finish, compaction, branch_summary, label, model_change, thinking_level_change, mcp_toggle, workflow_run, injection, notice_sources.
- `unmarshalParts` (:1014) decodes through `partDecoders` (:987). **Unknown tags are skipped** with a debug log (:1022-1027), a forward-compat precedent.
- Row columns (`fromDBItem` :883): id, session_id, role, parts, model, provider, parent_message_id, message_type, created_at, updated_at. sqlc emits JSON tags on DB row structs (`sqlc.yaml`: `emit_json_tags: true`).
- Only one other ad hoc JSON shape for sessions and messages exists, `cmd/session.go`: `sessionJSON` (:286), `outputSessionJSON` (:481-513) with its own `convertParts`. It is display-lossy.

**`session.Session`** (session.go:66-84), no JSON tags: `ID, ParentSessionID, Title, TitleIsCustom, MessageCount, PromptTokens, CompletionTokens, LeafMessageID, WorkingDir, EstimatedUsage, SummaryMessageID, Cost float64, Todos []Todo{Content, Status, ActiveForm} (tagged), Pinned, PinNote, CreatedAt, UpdatedAt`.
- `Conversational()` is true when `ParentSessionID == ""`.
- Agent-tool session IDs are `messageID$$toolCallID` (`CreateAgentToolSessionID`).

**`session.SubagentCall`** (subagent.go:56), no tags: `ID, SessionID, Kind (new|resume), Cost, CreatedAt, FinishedAt, Background, State (running|completed|failed|cancelled|interrupted), InstanceID, Pid, InstanceStartToken, Result, NotifiedAt` (times Unix s).
- Related: `Subagent` (:21): `SessionID, ParentSessionID, Handle, Origin, AgentType, Depth, Provider, Model`.
- Related: `BackgroundCall` (:87).

**`ChiefLead`**
- `session.ChiefLead` (chief_leads.go:12-36): `SessionID, Handle, Title, Command, Arguments, Interactive, LastCallID, LastCallState, Running, LastCallInstanceID/Pid/StartToken, CreatedAt, LastCallStartedAt, FinishedAt, ViewedAt, ClosedAt (Unix ms), Cost, LeafMessageID, Questions []LeadQuestion`.
- `workspace.ChiefLead` (chief_leads.go:50-57) adds `Display session.LeadState, StateSince (ms), CurrentTool`.
- `LeadState`: working, error, done, interrupted, idle, closed (:52-61).
- `session.Lead` (lead.go:51): `SessionID, ChiefSessionID, Command, Arguments, Location, Interactive, CreatedAt, ClosedAt, ViewedAt`.

**`session.LeadQuestion`** (lead_question.go:37-57): `ID int64, LeadSessionID, ChiefSessionID, Body, State (open|proposed|answered|dismissed), Proposal, Answer, Dismissal, AnswerSentAt, WakeHeldAt, CreatedAt, ResolvedAt, NotifiedAt (ms), Handle, LeadTitle, Command, Interactive`.

**`agent.QueuedInput`/`QueuedItem`** (admission_queue.go:18-35): `QueuedInput{Text, Attachments []message.Attachment, Skills []string, EndsEdit}`; `QueuedItem{ID "q<n>", Input}`.
- `message.Attachment` (attachment.go:8) is `{FilePath, FileName, MimeType, Content []byte}`, untagged.

**Other agent types:**
- `agent.BackgroundTask` (subagent_background.go:46): `CallID, ChildSessionID, ParentSessionID, Handle, Description, AgentType, StartedAt time.Time`.
- `agent.PendingSteer` (subagent_lease.go:45): `ID, Text, From (user|chief|user answer), Interrupt, QuestionID`.
- `agent.SubagentSteersReturned` (subagent_call.go:42): `RootSessionID, SessionID, Steers []string, Reason`.
- `agent.BranchSummaryRequest` (branch_summary.go:58): `SessionID, FromLeafID, TargetID, Agent, Focus, ChildSessionID`.
- `shell.JobInfo` (shell/background.go:255): `ID, SessionID, Origin, Command, Description, WorkingDir, StartedAt, CompletedAt, LastOutputAt, Done, ExitCode, EndReason`, all untagged.

**Permission types** (permission/permission.go)
- `PermissionRequest` (:113), tagged: `ID, SessionID, ToolCallID, ToolName, Description, Action, Params any, Path, Input, InputSegments, BouncerNote, Bouncer *AssessmentSummary, Review *ReviewSummary`.
- `Params` is a concrete `tools.*PermissionsParams` struct set in-process. After a JSON round-trip it is `map[string]any`, which breaks the dialog's type assertions.
- `PendingPermission` (:139), untagged: `ID, SessionID, ToolCallID, ToolName`.
- `PermissionNotification` (:106), tagged: `ToolCallID, Granted, Denied, Reason`.
- `CreatePermissionRequest` (:75) has `json:"-"` on `Content`, `Diff`, `ArgsJSON` (server-local).
- `AssessmentSummary` and `ReviewSummary` (decision.go:389, review.go:118) are tagged.

---

## 4. Closure / non-serialisable seams

| Seam | Where | What the caller does | Wire would need |
|---|---|---|---|
| `Subscribe(*tea.Program)` | workspace.go:320; root.go:233 (`go ws.Subscribe(program)`); app.go:732-762 | Blocks a goroutine forwarding all events to `program.Send`; Send backpressure shrinks the 64-slot buffers and drops events | A typed, versioned envelope with discriminator, per-session/project filters and a resume cursor. Must-deliver becomes explicit (it is `json:"-"` today). Snapshot-plus-events handoff (ui.go:848-858 shows the current race handling) |
| `AgentPause` resume func | workspace.go:219; reload.go:386, 395-440 | Held in `reloadPausedMsg`, called after exec preflight or on refusal | Token or lease, process-wide pause semantics, auto-resume on disconnect |
| `AgentInterruptBackgroundTasks` reopen func | workspace.go:162; reload.go:384 | Stored as `m.reloadReopen` | Same; paired with the pause above |
| `MCPAuthenticate(openURL, progress)` | workspace.go:312; model/mcp_auth.go:100-130 | `openURL` = `browser.OpenURL` on the client; `progress` is non-blocking-sent into a channel (drops allowed) | A progress stream. The OAuth callback listener binds `127.0.0.1` on the server host (mcpauth/authorize.go:140, callback.go:24-28), so the browser must be on the server host, or use a different redirect |
| `Config()` | 48 sites | Reads fields and methods on a live immutable snapshot; no change notification | A client-config projection without secrets, a change event, and a decision on which methods become server queries |
| `Resolver()` | api_key_input.go:294 (`TestConnection`), ui.go:2944, 2988 (`HasAPIKey`) | Resolves `$VAR`/`$(cmd)` templates on the client side of the seam | Server-side `ProviderHasKey` and `TestProviderConnection`; never ship the resolver |
| `SkillStates()` / `ActiveSkillByName` | ui.go:980, 2727, 4788, 5621 (func values); feature_host.go:254 | `commands.Expand(cmd, args, named, ActiveSkillByName)` runs in the client and embeds skill `Instructions` into the prompt | Cache the skill catalogue client-side with an invalidation event, or expand commands server-side |
| `AgentRun` blocking call | ui.go:5141 | Blocks for the turn in a `tea.Cmd`; `context.Canceled` means success | Async submit plus an ack (queued vs started) and completion events |
| Errors as values | many | `errors.Is` on `sql.ErrNoRows` (GetSubagentCall; ui.go:1736, background_tasks.go:227, 288), `agent.ErrNotQueued` (queue_controls.go:439), `agent.ErrSteerDelivered` (subagent_steer_queue.go:80), `agent.ErrBusy` (reload.go:395), `agent.ErrBranchSummaryInUse` (branch_summary.go:275), `session.ErrAnswerInFlight/ErrQuestionResolved/ErrChiefReadOnly`, `agent.ErrLeadFinishing/ErrLeadClosed` (subagent_steer_lead.go:152-155), `context.Canceled` (ui.go:5143) | Stable error codes with a code→sentinel map |
| Error fields in payloads | `LSPClientInfo.Error`, `LSPEvent.Error`, `mcp.Event.Error`, `mcp.ClientInfo.Error`, `skills.SkillState.Err`, `branchsummaries.Event.Err`, `ReloadReport.{ConfigErr,ApplyErr,PluginsErr}`, `plugin.Warning.Err` (plugin.go:59) | Rendered as text | `error` becomes a string, optionally with a code |
| Live pointers in payloads | `mcp.ClientInfo.Client *ClientSession`, `app.LSPClientInfo.Client *lsp.Client` (lsp_events.go:34; used by lsp.go:19-30), `LSPGetDiagnosticCounts` through `state.Client` | UI embeds `app.LSPClientInfo` | Project to value types |
| `PermissionRequest.Params any` | dialog/permissions.go:763-1000 | Type-switches on 9 params structs | A tagged union per tool, or `{tool, params_json}` |
| `any`-typed config writers | `SetProviderAPIKey(any)`, `SetConfigField(value any)` | Passes string, bool, `*oauth.Token`, `[]SelectedModel` | Typed variants or a JSON `RawMessage` plus schema |
| Destructive reads | `AgentTakeReturnedSteers` | "Take" removes the entries | With several clients, the first caller steals; needs ack semantics |
| `CreateMessageParams.Parts` / `Message.Parts` | WriteMetadataEntry; all message queries and events | Interface values | Reuse the `{type, data}` wrapper (§3) |
| `AgentModel` | per Draw | Copies a large `catwalk.Model` | Cache client-side, invalidate on model change |
| Hidden contexts | `GetMCPPrompt` (30s, app_workspace.go:741); `AgentStartBranchSummary` (none); UI mostly passes `context.TODO()`/`Background()` | – | Explicit deadlines or cancellation tokens |
| Coordinator pointer swap | `InitOrchestratorAgent` replaces `app.AgentCoordinator`; `AppWorkspace` reads the field without sync; nil-coordinator guards on about 40 methods | – | `AgentIsReady` becomes server state with an event |

---

## 5. UI bypasses of the seam

Side column: **S** = move server-side, **C** = stays client-side, **B** = both or needs a path map.

| Bypass | file:line | What it does | Side |
|---|---|---|---|
| `ws.(*workspace.AppWorkspace)` | cmd/run.go:107 → `.App().Sessions` (:110), `.App().RunNonInteractive` (:144) | `anvil run` reaches app services | S |
| same cast | cmd/root.go:234-235 `EnableJobWake()` | Turns on wakes, network wait, background tasks and adoption of dead processes' calls (app.go:703-719) | S (a capability flag for interactive clients) |
| `app.GetLSPStates()` | ui.go:562, 1108; lsp.go:29 (per Draw via the sidebar) | Reads the package-global LSP map and live `*lsp.Client`, bypassing `Workspace.LSPGetStates` | S |
| `app.LSPEvent`, `app.LSPClientInfo`, `app.UpdateAvailableMsg` | ui.go:1107, 1440; lsp.go:19 | UI depends on `internal/app` types | S (types) |
| `mcp.PromptCommands()` | ui.go:654 | Reads global MCP prompt registry | S |
| `mcp.Resources()` | completions/completions.go:423 | Reads global MCP resource registry for completion | S |
| `mcp.Event`/`ClientInfo`/`State` | ui.go:1119-1135; mcp.go; mcp_palette.go | Types and event handling | S (types) |
| `skills.GetLatestStates()` | ui.go:483 | Global skill states at New | S |
| `skills.DiscoverBuiltin()` | model/skills.go:31 | Embedded skills; could stay client-side as embedded data | C |
| `commands.LoadAllCommands(com.Config(), nil)` | model/command_load.go:17 | Reads `COMMAND.md` from user, project and plugin dirs using config | **B** (project and plugin dirs are server-side) |
| `commands.SetCustomCommands/SetMCPPrompts/...` | ui.go:907, 969, 5798-5800 | Process-global command state in the client | C |
| `config.Providers(cfg)` | dialog/models.go:149, 362 | Reads the catwalk catalog and disk cache | S |
| `config.HasSubscriptionLogin` | ui.go:2866, 2982 | Reads stored login state | S |
| `config.DockerMCPAvailabilityCached/Refresh` | dialog/commands.go:149, 263 | Probes local `docker` | S (it gates a server-side MCP) |
| `config.GlobalDataDir()` | model/reload.go:67 | Handoff dir | C |
| `config.GlobalConfigData()` | dialog/api_key_input.go:176 | Displays a path | S |
| `Config().SetupAgents()` | ui.go:2927 | Mutates the live config on onboarding | S |
| OAuth device and browser flows | dialog/oauth.go, oauth_grok.go:57-91, oauth_openai.go:40 | Client talks to provider endpoints (`grok.RequestDeviceCode`, `PollForToken`, `openai.StartBrowserFlow`, which opens a localhost callback). Result goes to `SetProviderAPIKey(token)` (oauth.go:621) | C flow, S persist |
| `providerConfig.TestConnection(Resolver)` | api_key_input.go:294 | Network probe from the client | S |
| `recovery.*` | ui.go:188-189, 1611, 1633-1647; cmd/root.go:211-223 | Per-window recovery record under `GlobalDataDir/recovery` | C |
| `reload.*` | model/reload.go:48-68, 330-450; cmd/reload.go; root.go:203-205, 249-263 | `/reload-instance`: preflight the binary on disk, write a handoff file, re-exec the process | C for the client re-exec; the pause/interrupt half is S |
| herdr | model/herdr.go; cmd/herdr.go:12-29; root.go:197-200 | Pane status reporter (env, `os.Setenv`) | C (snapshot reads `PermissionPending`/`AgentIsForegroundBusy`) |
| `home.*` / `fsext.PrettyPath` on server paths | header.go:292; common/elements.go:22; dialog/permissions.go:756-1005; chat/tools.go, file.go, search.go, references.go, diagnostics.go | Shortens `~` using the *client's* home | B (path mapping) |
| `fsext.ListDirectory(".")` | completions/completions.go:410 | `@`-file completion lists the client's cwd | B (should be the server's project) |
| `fsext.ParsePastedFiles` | ui.go:5997 | Parses pasted paths | C |
| File attachments read in the TUI | dialog/actions.go:245-285; ui.go:4915-4960, 6003-6140; filepicker.go:106-133, 333 | `os.Stat/ReadFile/DetectContentType` → `message.Attachment` with bytes (5MB cap) | C read, then bytes over the wire |
| Read-file bookkeeping | ui.go:4915-4920 | Uses client `filepath.Abs`, `os.Stat` mtime against server `FileTrackerLastReadTime` | B (path namespace and clock) |
| Clipboard | common/common.go:110-124 (OSC52 + `atotto/clipboard`); model/graphics.go:715-725; clipboard_image_exec.go (`wl-copy`/`xclip`) | – | C |
| Editor / open / reveal | model/ui.go:4640-4660 (temp file, `tea.ExecProcess`); file_open.go:40-60, 196, 325; util/util.go:102-115; dialog/commands.go:538 (`os.Getenv("EDITOR")`) | Acts on tool-call paths that came from the server | B |
| Browser open | oauth.go:591, 601; mcp_auth.go:117; graphics.go:299 | `browser.OpenURL` | C |
| Native notifications | ui.go:600-620 | OS toast | C |
| `shell.*` helpers | model/jobs.go:131-132; chat/bash.go:181 | Pure formatting on `shell.JobInfo` | C |
| `ListSessionJobs`/`RunningJobs` | in-process manager | Cannot see jobs started in other processes | S |

---

## 6. Per-working-directory state in `app.App`

**Where the working dir is fixed**
- `ResolveCwd` calls `os.Chdir(--cwd)` (root.go:554-568). `--there` also calls `os.Chdir(sess.WorkingDir)` (root.go:170).
- `config.Init(cwd, dataDir, debug)` (root.go:377) sets `ConfigStore.workingDir` (store.go:94, accessor :326). It has no setter, so it is immutable for the process.
- Anchor points: `permission.NewPermissionService(store.WorkingDir(), …)` (app.go:145), `lsp.NewManager(store)` (app.go:148), `CreateSession` stamps `w.WorkingDir()` (app_workspace.go:81).
- `session.Session.WorkingDir` is metadata only: list filter, `--there`, `resolveSession` (app.go:302, 310). The agent runtime never reads it (grep of agent/app/lsp/permission/workspace).
- Inconsistency: `AppWorkspace.CreateSession` resolves symlinks (app_workspace.go:82-85); `app.resolveSession` (`anvil run`) and `chief.go` normalise separately.

| State | Evidence | Per-project? |
|---|---|---|
| Merged config (global config, global data config, `.anvil/anvil.json`) | store.go:94-98, 1434-1456; `lookupConfigs(workingDir)` | Yes (project layer). User-only fields (bouncer, yolo, secrets, config.go:975-979) are global |
| Project data dir (`options.project_directory`, default under cwd), `.gitignore` | root.go:391-400 | Yes |
| Log file and memory monitor output | root.go:407-408 (`anvillog.Setup`, which sets the global slog default); app/memlog.go | Yes path, global effect |
| Runtime overrides `YoloLevel`, `Headless`, `ChiefSessionID`, `Models` | store.go:56-70; root.go:383-389 | Per window today, not per project |
| Permission service: config rules, session rules, auto-approve sessions, bouncer cache, single active prompt | app.go:119-145; permission.go:97-98, 127-135 | Per app instance. `GrantForever(scope)` writes project or global config (permission.go:632) |
| LSP manager (roots, start, idle reaper) | app.go:148, 224-236; lsp/manager.go:119, 192-216, 249 | Per project, but state map and broker are package globals (lsp_events.go:39-42) |
| MCP clients and registries | `mcp.Initialize` (app.go:201); init.go:40-60 (sessions, states, broker, `initOnce`); tools.go:47; prompts.go:16; resources.go:19; settle.go:13 | **Process-global**; the route map is fixed once per process (ADR 0007, AGENTS.md) |
| Skills discovery (`skills_paths`, plugins, command source paths) | coordinator.go:2133-2149; skills.go:93 | Per project; broker and latest-states global |
| Hooks | coordinator.go:1339 (`Hooks[PreToolUse]`, `WorkingDir()`); agentic_fetch_tool.go:241 | Per project |
| Plugins | `config.Plugins`; `ReloadPlugins`; `ReloadConfigAndPlugins` pauses all runs | Per project |
| Memory/context files | `Options.ContextPaths` defaults config.go:29, merged load.go:677-679; read relative to `WorkingDir` (prompt.go:206-264) | Per project |
| Tools (bash, edit, view, grep, glob, ls, fetch, download) | constructed with `c.cfg.WorkingDir()` (coordinator.go:1364-1394) | Per project |
| File tracker | DB-backed per session (app.go:146) but `abspath` uses process `os.Getwd()` (filetracker/service.go:112-118) | Session scoped; relative paths use process cwd |
| Shell/jobs | `shell.GetBackgroundShellManager()` singleton (background.go:573-579) with event sink and recorder (app.go:163-173); `shell.NewShell` falls back to `os.Getwd()` (shell.go:89, expand.go:107) | Process-global |
| Process env | `os.Setenv` from config `env` (config/load.go:206-211, 631) and `ANTHROPIC_API_KEY` (coordinator_providers.go:62, 67) | Process-global side effects |
| Job waker, composer state | app.go:172-173, 721-729 | Per process |
| Secrets detector | `newSecretsDetector(ctx, store, q, os.Environ())` (app.go:187); `mcp.SetSecretDetector` (:188) | Per process (environ snapshot) |
| DB | `db.ConnectGlobal` single refcounted conn (root.go:402) | Global (ADR 0001) |
| Branch summaries, job events, `anvil_instances` registration | app.go:166-175; app/jobs.go | Per process instance ID |

---

## 7. Cross-process coordination that exists because there are many processes

| Mechanism | Where | What it protects | Single-daemon consequence |
|---|---|---|---|
| Chief lease: flock `locks/chief.lock` + `chief.json` | cmd/chief.go:30-60; root.go:128-148; ADR 0012 | Exactly one chief *process* | Replaced by a daemon-side role |
| Chief mark: `chief_session` row; `RefuseChiefWrite` | session/lead.go:34-46; app_workspace.go:72 (8 methods, §1); agent/chief.go:176-199 (`refuseRun`); subagent_background.go:504; lead_questions.go:303 | Only the lease holder writes the chief session. Fails closed if the mark is unreadable | `holdsLease` has to become per connection or per role |
| `notified_at` claims: `subagent_calls`, `lead_questions`; `CreateClaimed*` | db/subagents.sql.go:45-46; leads.sql.go:39; message.go:64-72 (interface); noticeRouter (AGENTS.md) | A background result or lead question reaches its session exactly once across processes. `ResultUpdate` notices are in-memory only (ADR 0012) | Still needed against old binaries and crash recovery |
| `anvil_instances` heartbeat (30s), `InstanceDead` (pid, start token) | app/jobs.go:19-139, 156-200; jobstore/liveness.go:21-52; `CallOwnedElsewhere` (agent/lead_tools.go:75-79); `runningElsewhere` (subagent_call.go:402-419); `AdoptBackgroundCalls` via `onTick` (app/background_tasks.go:30; app.go:716-717) | Marks orphaned jobs and calls interrupted, adopts dead processes' background calls, tells the UI whether a call runs elsewhere | Host-local pid semantics (liveness.go:24); heartbeat alone is wrong after sleep |
| Task call lease (in-memory `subagentLeases`) | agent/subagent_lease.go; `runningElsewhere` DB check | One task call per subagent child session in-process; DB check across processes | – |
| Admission: owners, queues, `Hold`, `ReserveSession`, `Pause`, queue pause/dialog hold | agent/admission*.go; coordinator.go:20-30; admission_queue.go:39-53 | Serialises turns per session, holds for branch summary and reload. **In-memory per process**; no cross-process per-session run lock was found (only the chief and task-call cases) | Becomes the single authority, so concurrent clients on one session will queue |
| Optimistic leaf: `CreateAtLeaf`, `CreateClaimedAtLeaf`, `AppendToLeaf`, `DeleteChildless`, `ErrLeafMoved` | message.go:52-63, 69-72, 278 | Branch tree integrity under concurrent writers | Still needed (rewind or navigate vs a running turn) |
| `background_starts` table, carried notices | session/background_start.go; migration 20261208000000; agent/notice_branches.go:164 | Per-branch delivery of background results | Unchanged |
| Job-event persistence with instance claims | jobevents/persist.go:157, store.go:308; `Reassign` | A claimed event cannot be won by another instance | – |
| Config writes: no cross-process lock; atomic rename only | store.go:76-81; atomicwrite*.go | Torn-file prevention. Two processes can lose an update | Daemon becomes the single writer |
| OAuth refresh lock `locks/<provider>.refresh.lock` + singleflight | store.go:1179-1186, `refreshSF` | One token exchange at a time across processes | Daemon singleflight suffices; CLI `mcp auth` still writes the DB |
| Secrets key file lock | secrets/key.go:30-37 | Single key creation | – |
| Recovery tracker per-window `.lock` files + `.registry.lock` | recovery/recovery.go:67, 272, 321, 353-356 | "Window was open when Anvil stopped uncleanly" via held flocks | Per client, not per daemon |
| Reload handoff files + re-exec | reload/*; cmd/reload.go | Carries draft, parked prompts and env across `/reload-instance` | Client-only; daemon restart needs its own story |
| Job wake composer state | app/job_waker.go:49-55, 721-729 | Wake only sessions the user isn't typing in. Knows only *this* process's composer | Must aggregate across clients |
| SQLite: WAL, `busy_timeout=30000`, single connection | ADR 0001 | N processes writing one DB | Single process removes most contention |

---

## 8. Non-TUI frontends

**`anvil run`** (cmd/run.go; `RunNonInteractive`, app.go:318-411)
- Startup: `setupLocalWorkspace(headless=true)` (run.go:93). `Overrides().Headless` suppresses diagrams (root.go:388). Run is non-interactive: `EnableJobWake` is never called, so no wakes, no network wait, and task calls run in the foreground (app.go:703-708; background_tasks.go:21).
- Per-run overrides: `--model/--small-model/--reasoning-effort`, applied in memory through `OverridePreferredModel` and `UpdateModels` (app.go:422-488), not persisted.
- Session selection: `--session`/`--continue` through `resolveSession` (app.go:286-313). Creates a session otherwise, using `store.WorkingDir()`.
- Execution:
  - `mcp.WaitForInit` (:336).
  - `AgentCoordinator.Run` in a goroutine, run through `refuseRun` (chief guard).
  - `Permissions.AutoApproveSession(sess.ID)` (:358), which subagents inherit.
- Output: `Messages.Subscribe` directly (:379) and `streamPrinter` (stream_printer.go:24-51). It prints only the appended suffix of `msg.Content()` and errors if content shrinks (:33-36). It depends on cumulative snapshots and on the final update not being dropped (must-deliver).
- Also: stdin prepend (`MaybePrependStdin`, root.go:422), TTY spinner and progress bar (client side).
- Needs: submit prompt with per-run model overrides; session auto-approve; a per-session text stream (delta or cumulative with a guaranteed final); completion result or error; cancel; `interactive=false` capability; headless flag.

**`anvil session list|show|last|delete|rename`** (cmd/session.go)
- Opens `config.Init("", dataDir)` and `db.ConnectGlobal` directly (:111-133). Uses `session.Service` and `message.Service` with no workspace.
- `list` filters on `os.Getwd()` unless `--all` (:157); `show` renders via `outputSessionHuman` using `ui/chat` (:515).
- `delete` and `rename` (:381-419) bypass `RefuseChiefWrite` and `ForgetSession`. A CLI rename of the chief session is not refused (delete is, by `ErrDeleteChief`).
- ID resolution (UUID, hash, prefix) is duplicated three times: `resolveSessionID` (session.go:309), `resolveWorkspaceSessionID` (root.go:526), `resolveThereSession` (root.go:475).
- Needs: list/get/messages/delete/rename by ID or hash prefix, with the same guards as the workspace.

**`session pinned`** (session_picker.go): `ListPinned`, `GetBranchPathTail` in pages of 50 (:416, 438), `SetPin` (:315), and `syscall.Exec` into `anvil --session --there` (session_picker_exec_unix.go:10). Needs paged tail reads and pins.

**`session recover`** (session_recover.go): reads `GlobalDataDir/recovery` files plus `Sessions.Get` per entry (:30-60, 110). Client-side files, one session query.

**`mcp auth <server>`** (cmd/mcp.go:20-103): `config.Init`, `db.ConnectGlobal`, `mcpauth.Authorize` with `browser.OpenURL`. It writes the token to the DB. A running instance isn't told: there is no signal, unlike `Workspace.MCPAuthenticate`, which reconnects and calls `RefreshMCPTools` (app_workspace.go:796-834).

**`permissions triage|stats`** (cmd/permissions.go:53-131, 156+): direct `db.Querier` + config store. Triage writes rules and `LastPermissionTriage` into config. A running process reads `LastPermissionTriage` from its in-memory config (app_workspace.go:512), so it is stale until reload.

**Config-only commands:** `models` (`config.Init`, models.go:35), `logs` (`config.Load`, tails `ProjectDirectory/logs`, logs.go:54), `dirs`, `schema`, `preflight` (config validation only, no DB or network, preflight.go), and `wtp` (a passthrough). These do not touch a running instance.

**Pre-workspace DB users in `rootCmd`:** `resolveChiefSession` (root.go:441-469) and `resolveThereSession` (:475-520) open the DB before the workspace to choose the cwd or the chief. `openChiefSession` and `SetWorkingDir` live in cmd/chief.go:119.

**Test-only construction of a real workspace:** `internal/testutil/branchfixture` builds a real `AppWorkspace`. About 8 UI test stubs embed a nil `workspace.Workspace` (survey `plans/survey-2026-10-10-workspace.md`).
