# `anvil serve` Contract Spike Report (16-17 Dec 2026)

**Verdict:** the contract holds and the cost of putting the TUI on it is low. All three phases passed their kill criteria. The attached TUI ran a real session over the socket (new session, streamed reply, auto-allowed and prompted bash calls, permission dialog answered remotely, title generation) with **zero UI files changed**. What's left is breadth (80 of 116 Workspace methods aren't carried yet) and a short list of real roadblocks, none of which forces a different contract.

Design: `plans/completed/design-2026-12-16-serve-contract.md`. Inventory: `plans/completed/survey-2026-12-16-serve-contract-inventory.md`. Brainstorm and reviews: topics hub `tooling/research_notes/anvil-serve-contract/`.

## Phase results

| Phase | Kill criterion | Result |
|---|---|---|
| 1. Journal at the source | Randomized flushes diverge from the DB; `turn.finished` before the final revision; tap > 1ms p99 | **Pass.** `TestRandomFlushesConvergeOnTheStoredMessage` (time-seeded, 4 runs under `-race`) converges byte for byte. Every turn yields exactly one `turn.finished`/`queue.item_dropped`. The tap costs **14µs per streaming flush** on a 24 KB message (`BenchmarkRecorderStreamingFlush`), 70x under budget |
| 2. Two clients on one App | First-wins or hold release needs a restructure | **Pass.** First-wins took a 30-line `permission.Answer` (claim under `activeRequestMu`, answer, then publish). Holds and presence fit the existing patterns (`clients`/`holds` in the server, `presence.go` in app) |
| 3. TUI attach | > 40 UI files or > 5k lines of store and converters; `Update` stall > 50ms | **Pass.** 0 UI files changed; `remote` is 1,233 lines (about 500 of them generated stubs) plus 225 in `apiconv`. Calls are sub-millisecond on the socket; no stall was visible in the live session (not instrumented, see Gaps) |

## Measurements

- **Streaming bytes:** a 2.4 KB reply streamed in 12 chunks sent 11 appends totalling 3.2 KB, against 19.3 KB of whole-message snapshots for the same updates (6x). The ratio grows with reply length, since snapshots are quadratic.
- **Code added** (non-test): `api` 415, `journal` 199, `apiserver` 1,973, `apiclient` 364, `apiconv` 225, `remote` 1,233, `cmd` about 300. Existing packages: 1,964 insertions across `agent`, `app`, `permission`, `message`, `pubsub`, `cmd`, including their tests. Tests for the new code: about 1,550 lines.
- **Workspace coverage:** 36 of 116 methods carried. The other 80 return zero values; 13 of them were called during the live session (listed below). The 80 are called from 26 UI files, but carrying them needs server methods, not UI edits, because `remote` hands the UI its own types.

## Roadblocks found

1. **The UI assumes it is the only client.** The host window's permission dialog stayed open after the attached TUI answered; pressing a key there is harmless (`Answer` refuses the stale prompt) but confusing. The dialog should close on a `permission.resolved` for its prompt: the first real UI change the contract needs.
2. **Bypasses of the Workspace seam show up as missing data in attach mode:** skills (`skills.GetLatestStates` reads this process's globals, so the attached sidebar listed builtin skills only), LSP and MCP status (`app.GetLSPStates`, `mcp.PromptCommands`), prompt history (`ListUserMessages*` not carried, so `loadPromptHistory` logged errors), and config (read from this host's disk, inventory §5). Each needs a server method or projection.
3. **Config has no projection.** `remote` reads config from the attached process's own disk, which only works on the same host and goes stale when the server writes config. Needed before a GUI or phone.
4. **`AgentRun` keeps its blocking semantics in `remote`** (wait for `turn.finished`), which is right for the TUI but means the Bubble Tea command goroutine holds for the whole turn, as in-process.
5. **Per-process globals still cap a server at one App** (inventory §6). The package-global brokers (MCP, LSP, skills) have one tap slot each.
6. **`SubmitInput` during a `/reload-instance` drain** admits and returns at once; the run then waits at the Pause gate with the session claimed, where `RunInput` would have blocked the caller.
7. **Queues left at shutdown** get no `queue.item_dropped`.

## Gaps in this spike

- `Update` stall wasn't instrumented; the live session showed none, but a number needs a timer around the synchronous call sites.
- `events.scope` is implemented but has no test.
- No TCP listener, token or `Origin` check (deferred by design); Windows serves nothing.
- The bash tool's "always prompt for `anvil api` outside the allow-list" layer (design §11) isn't built; the server-side allow-list is, and was confirmed live: `anvil api call modes.set` from the agent's own shell got `forbidden`.
- `golangci-lint` passes on the touched packages; `scripts/mutation-check.sh` wasn't run.

## Next steps, in order

1. Decide against the GUI POC's contract (comparison points below).
2. Close the dialog on `permission.resolved`; add server methods for the 13 methods the live session called; add a config projection.
3. Serve from the chief (`anvil --chief --listen`) for the GUI to use, then widen coverage as the GUI needs it.

## What to compare with the GUI POC's contract

1. Grouping key (topic, project, chief, session label) and whether the sidebar comes from the server.
2. The attention item: shape, kinds, and whether seen/snooze/settle are server state.
3. Leads as chief rows or generic background children; one chief vs chief-per-topic.
4. Scopes: one stream or several; how focus changes.
5. Cursor and resume: opaque? Does the POC handle resync?
6. Streaming: whole messages or appends; partial tool input.
7. Answering: answer/propose/escalate as structured replies; Overrule and the ledger as commands or entities.
8. Lifecycle events sent directly vs relayed through chief prose.
9. Diff and file access for accepting a lead.
10. Holds and presence: does the POC send composer or viewing state?
11. Errors: reason strings, `already_resolved`, "answered on TUI".
12. Naming and carrier: `noun.verb` RPC vs REST; verbs or nouns one side lacks.
13. What the POC needed that this lacks, and what this has that the POC never used (the strongest YAGNI evidence).

## Workspace method coverage

"Called live" marks the not-carried methods the attached TUI called during the live session. UI files counts the non-test files under `internal/ui` that call the method.

| Method | Status | UI files | Called live |
|---|---|---|---|
| `CreateSession` | carried | 1 |  |
| `GetSession` | carried | 2 |  |
| `ListSessions` | carried | 2 |  |
| `SaveSession` | not carried | 1 |  |
| `RenameSession` | not carried | 1 |  |
| `SetSessionPin` | not carried | 1 |  |
| `DeleteSession` | not carried | 1 |  |
| `CreateAgentToolSessionID` | carried | 2 |  |
| `ParseAgentToolSessionID` | carried | 5 |  |
| `ChiefSessionID` | carried | 8 |  |
| `ListMessages` | carried | 2 |  |
| `ListUserMessages` | not carried | 1 | yes |
| `ListUserMessagesByWorkingDir` | not carried | 1 | yes |
| `GetBranchPath` | not carried | 3 |  |
| `GetAllSessionMessages` | not carried | 1 |  |
| `MoveLeaf` | not carried | 1 |  |
| `WriteMetadataEntry` | not carried | 1 |  |
| `AgentRun` | carried | 1 |  |
| `AgentCancel` | carried | 1 |  |
| `AgentIsBusy` | carried | 1 |  |
| `AgentIsSessionBusy` | carried | 7 |  |
| `AgentIsStepRunning` | not carried | 1 | yes |
| `AgentModel` | carried | 2 |  |
| `AgentIsReady` | carried | 6 |  |
| `AgentQueuedPrompts` | carried | 2 |  |
| `AgentQueuedItems` | carried | 2 |  |
| `AgentQueuedPromptsTotal` | not carried | 2 | yes |
| `AgentQueuedItemsBySession` | not carried | 1 |  |
| `AgentRemoveQueued` | carried | 1 |  |
| `AgentEditQueued` | not carried | 1 |  |
| `AgentMoveQueued` | carried | 1 |  |
| `AgentSetQueuePaused` | carried | 1 |  |
| `AgentQueuePaused` | carried | 2 |  |
| `AgentEndQueueEdit` | not carried | 1 |  |
| `AgentSetQueueDialogOpen` | not carried | 1 |  |
| `AgentClearQueue` | carried | 1 |  |
| `AgentSteerSubagent` | not carried | 1 |  |
| `AgentCancelSubagent` | not carried | 1 |  |
| `AgentSubagentRunning` | not carried | 4 |  |
| `AgentCallRunning` | not carried | 1 |  |
| `AgentRunningBackgroundTasks` | not carried | 2 | yes |
| `AgentBackgroundRequester` | not carried | 1 | yes |
| `AgentInterruptBackgroundTasks` | not carried | 1 |  |
| `GetSubagentCall` | not carried | 2 |  |
| `AgentTakeReturnedSteers` | not carried | 1 | yes |
| `AgentSubagentQueuedMessages` | not carried | 2 |  |
| `AgentRemoveSubagentSteer` | not carried | 1 |  |
| `AgentTakeBackSubagentSteer` | not carried | 1 |  |
| `AnswerLeadQuestion` | not carried | 1 |  |
| `AgentIsForegroundBusy` | carried | 1 |  |
| `ChiefLeads` | not carried | 1 |  |
| `MarkLeadViewed` | not carried | 1 |  |
| `AgentSummarize` | not carried | 1 |  |
| `AgentStartBranchSummary` | not carried | 1 |  |
| `AgentCancelBranchSummary` | not carried | 1 |  |
| `AgentBranchSummaryRunning` | not carried | 1 | yes |
| `AgentDiscardBranchSummary` | not carried | 1 |  |
| `AgentBranchSummarizers` | not carried | 1 |  |
| `AgentCarryResults` | not carried | 1 |  |
| `AgentBranchWorthSummarizing` | not carried | 1 |  |
| `AgentRegenerateTitle` | not carried | 1 |  |
| `AgentPause` | not carried | 1 |  |
| `UpdateAgentModel` | not carried | 1 |  |
| `InitOrchestratorAgent` | not carried | 1 |  |
| `SetComposerState` | carried | 1 |  |
| `GetDefaultSmallModel` | not carried | 1 |  |
| `PermissionGrant` | carried | 1 |  |
| `PermissionGrantSession` | not carried | 1 |  |
| `PermissionGrantForever` | not carried | 1 |  |
| `PermissionDeny` | carried | 1 |  |
| `PermissionPending` | carried | 2 |  |
| `PermissionYoloLevel` | carried | 3 |  |
| `PermissionSetYoloLevel` | carried | 1 |  |
| `PermissionBouncerConfigured` | carried | 4 |  |
| `PermissionBouncerMode` | carried | 5 |  |
| `PermissionSetBouncerMode` | carried | 1 |  |
| `PermissionUnresolvedCount` | not carried | 1 | yes |
| `PermissionLastTriage` | not carried | 1 |  |
| `FileTrackerRecordRead` | not carried | 1 |  |
| `FileTrackerLastReadTime` | not carried | 1 |  |
| `FileTrackerListReadFiles` | not carried | 1 | yes |
| `LSPStart` | not carried | 2 |  |
| `LSPStopAll` | not carried | 1 |  |
| `LSPGetStates` | not carried | 1 | yes |
| `LSPGetDiagnosticCounts` | not carried | 1 |  |
| `ListSessionJobs` | not carried | 1 | yes |
| `RunningJobs` | not carried | 1 |  |
| `Config` | carried | 13 |  |
| `DiagramsEnabled` | carried | 1 |  |
| `WorkingDir` | carried | 8 |  |
| `Resolver` | carried | 2 |  |
| `UpdatePreferredModel` | not carried | 1 |  |
| `SetCompactMode` | not carried | 1 |  |
| `SetTransparentBackground` | not carried | 1 |  |
| `SetProviderAPIKey` | not carried | 2 |  |
| `SetConfigField` | not carried | 2 |  |
| `RemoveConfigField` | not carried | 0 |  |
| `RefreshOAuthToken` | not carried | 0 |  |
| `InitializePrompt` | not carried | 1 |  |
| `ReloadConfigAndPlugins` | not carried | 1 |  |
| `SkillStates` | not carried | 2 |  |
| `ActiveSkillByName` | not carried | 2 |  |
| `MCPGetStates` | not carried | 1 | yes |
| `MCPRefreshPrompts` | not carried | 1 |  |
| `MCPRefreshResources` | not carried | 1 |  |
| `RefreshMCPTools` | not carried | 1 |  |
| `MCPRoutes` | not carried | 1 |  |
| `ReadMCPResource` | not carried | 1 |  |
| `GetMCPPrompt` | not carried | 1 |  |
| `EnableDockerMCP` | not carried | 1 |  |
| `DisableDockerMCP` | not carried | 1 |  |
| `EnableMCP` | not carried | 1 |  |
| `DisableMCP` | not carried | 1 |  |
| `MCPAuthenticate` | not carried | 1 |  |
| `Subscribe` | carried | 0 |  |
| `Shutdown` | carried | 0 |  |
