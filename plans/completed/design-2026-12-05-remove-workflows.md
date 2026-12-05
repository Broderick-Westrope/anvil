# Remove Workflows Design Doc

**TL;DR:** Delete the JavaScript workflow system (the `workflow:` command type, its goja runtime, the workflow host and the run view), keeping only the pieces other features now depend on and enough of the old data shape that existing sessions still open. The prose `/build` has replaced the one workflow that existed, and the code it frees sits right where the planned main session and orchestrators have to change.

**Problem:** Workflows let a command run a script that sequences agents, so a model couldn't skip a review, lose count of rounds or show a critic too much (`plans/completed/design-2026-10-10-workflows.md`). Models now do this from prose. Since 14 Oct there have been about 108 runs of the prose `/build-prose` against 4 runs of the workflow `/build` (1 completed, 2 failed, 1 aborted). In the prose runs, 107 ran devil's-advocate reviews and 97 also ran code review, nobody had to correct a skipped step, and 1 of 483 devil's-advocate prompts leaked earlier findings. The workflow `/build` is the only workflow anywhere, and its rebuild path is broken: it calls the removed `workflow.focus()`. The system is about 8k lines of non-test code plus edits through shared code, including the session, drill-in and agent code that the main session work (phase 2) has to change.

**Goal:** Anvil has no workflow feature. Sessions created by old workflow runs still open and read correctly, every other feature behaves as before, and the shared pieces workflows introduced survive under names that don't mention workflows. The read-only shims kept for old data (below) keep their workflow names, since that's what they decode.

**Scope:**
- In:
  - Remove `internal/workflow`, `internal/app/workflowhost`, the workflow UI (run node, run view, approval and ask dialogs, pause and abort keys), `anvil workflow check`, the `workflow:` command type (the key is only parsed to reject it), the workflow queries in `internal/db/sql/workflows.sql`, and the `goja` dependency (workflows are its only user).
  - Keep and rename the shared pieces (see Design).
  - Update docs and ADRs that describe workflows.
  - In claude-essentials, delete the workflow `build` command and make the prose command the `/build`.
- Out:
  - Dropping the `workflow_*` tables and the workflow columns on `sessions`. They stay as unused schema (see Decisions).
  - The main session, orchestrators and background `task`. Those are separate docs; this change only clears the ground.
  - Agent-written scripts in the style of Claude Code's dynamic workflows. If that's ever wanted it gets its own design; git history keeps this code for reference.

**Constraints:**
- Anvil must open a global DB that already holds workflow runs, workflow events and script-sent prompts, without errors and without a migration that rewrites old rows. Brodie's DB has 4 runs, all from 14 and 18 Oct, before run links existed (`20261019000000_add_workflow_run_links.sql`): it holds 20 `<workflow_turn>` prompts in 6 top-level sessions ("Add front-end event tracking for HIP download", "/build approach 2", "/build approach 3", "Tracking HIP download button press event" and two "New Session") and 19 `/build: <agent>` child sessions, but no run markers, forks or run-owned sessions.
- claude-essentials lands first. The prose command already works on today's Anvil, so `/build` is never broken in between.
- No behaviour change for sessions that never used a workflow, including branch summaries, subagents, job wakes and the bouncer.
- `task lint` and `task test` stay green.

**Design:**

The change is a deletion plus three kinds of keep:

| Piece | What happens |
|---|---|
| `internal/workflow`, `internal/app/workflowhost`, `internal/ui/model/workflow*.go`, `internal/ui/dialog/workflow*.go`, `internal/ui/chat/workflow_run.go`, `internal/cmd/workflow.go`, `FormatWorkflowTurnXML` (tests that use it switch to literal strings), the `Workflow*` workspace methods and `AnnotateCommands`, the workflow wiring in `internal/app/app.go` including `PruneRunDirs`, the workflow parts of `anvil run` | Deleted |
| Workflow-only code that won't fail to compile when left behind: the builder half of `internal/ui/model/compose_target.go` (sending from the editor to a drilled-in builder, refusing commands from one), `AgentDrillInMsg.Conversational` and `drillStack.conversational`, `Coordinator.RunTurn` and `HasAgent`, `internal/agent/catalog.go` (only `anvil workflow check` uses it), the `commandFeature` and `panelFeature` surfaces in `features.go` (no other implementer), the named-MCP and lazy-connect path in `buildWorkflowAgent` and `mcpListing.named`, `Session.Discard` and `SetWorkflowOwner`, `childSession.Owner`, and the session queries `SetSessionWorkflowOwner`, `ListSessionsByWorkflowRun` and `ListWorkflowChildSessionIDs` (`internal/db/sql/sessions.sql`) | Deleted |
| `runWorkflowAgent` / `buildWorkflowAgent` / `runWorkflowTurn` in `internal/agent/workflow_agent.go`, which branch summaries run through (`internal/agent/branch_summary.go`) | Kept, renamed for what it is (running a one-off agent in a child session) and moved out of the workflow file. Branch summaries behave exactly as today, including which session their context is rooted at, since hooks and bash key on it. The `"workflow: "` title default goes, and so does `KeepJobs`, which has no effect on summaries because the summarizer has no bash. `RunWorkflowAgent`, the `submit_result` structured-output tool and the `WorkflowAgentCall` fields only it uses (`Model`, `OnSession`, `Schema`, `Validate`) go |
| "Script turn" handling in `internal/agent/admission.go` (`isScriptTurn`, its use in `nextInQueue`, `queued` and `dropPrompts`) | Kept and renamed to awaited turns. `isScriptTurn` is really "awaited and not silent", and every `task` subagent attempt and branch summary submits that way (`subagent_call.go:292`), so the rules that a failed turn doesn't hold an awaited job and Esc doesn't drop one protect them from hanging. Only names and comments that mention scripts change, including `TestClearingAQueueKeepsAScriptsQueuedTurn` and its `"<workflow_turn>"` fixture prompt |
| `WorkflowKindAgent` stopping the bouncer's intent lookup from walking to the parent (`internal/app/bouncer.go`) | Deleted. Only `SetSessionWorkflowOwner` ever sets it |
| `Session.Conversational()` | Becomes "has no parent session". Its callers keep working |
| `WorkflowOwner`, `CreateWorkflowSession`, `ListByWorkflowRun`, `WorkflowDescendants`, the `ErrWorkflowRunning` / `ErrWorkflowSessionInUse` delete guards, the workflow-child cascade in `deleteSessionTree`, fork and `message.CopyBranch` | Deleted. Only workflows call them. Deleting a session that ran a workflow then leaves its old builder sessions orphaned, the same as task children already are; don't replace the cascade with a generic child cascade, which would change task children |
| Old `<workflow_turn>` prompts (`ParseWorkflowTurnXML`, the transcript item that renders them, `isWorkflowTurn` in `internal/ui/model/history.go`) | Kept as read-only support for old data: the 6 sessions that hold them open in the TUI, so they must render as readable turns, not raw XML, and stay out of up-arrow history. Keeping today's item or unwrapping into a plain user message is the builder's call |
| `MessageTypeWorkflowRun` and its content type, and the `forked_from_message_id` filter in `ListUserMessagesByWorkingDir` | Kept as cheap insurance for a DB with runs from after 19 Oct (another machine's, or a restored backup): markers keep decoding and stay out of model context, as `MessageTypeMCPToggle` did in ADR 0008, and copied prompts don't appear twice in history |
| `UI.features` registry (`internal/ui/model/features.go`) | Kept; workflows were only its first user |
| The rest of `compose_target.go`: stashing the root draft while a drill-in hides the editor (`syncDraft`), the pills' session and the busy and cancel targets | Kept, collapsed to "the root session unless drilled in". It arrived with workflows, but main stashes the draft for subagent drill-ins too, so deleting it would change sessions that never used a workflow |

Old data stays where it is. Child sessions a run made (the 19 `/build: <agent>` sessions here, or run-owned builders in a newer DB) have no task call to drill into, so the TUI can't reach them once the run node is gone; on this DB they already couldn't, since these runs predate the node. That's accepted.

A command whose `COMMAND.md` still sets `workflow:` loads with the problem "workflow commands were removed". Today only workflow code refuses to run a command with problems (`internal/ui/model/workflow.go`, `internal/cmd/workflow.go`, `refuseWorkflowCommand` in `internal/cmd/run.go`), and the load warning in `command_load.go` covers only workflows, so this becomes a general rule: the TUI refuses to run any command with problems and the load warning covers every command. Without it, the old `build/COMMAND.md`, whose body is empty, would run as a prompt command and send an empty prompt. Parsing the key for that check is all that stays of the field. `anvil run` sends slash text literally, so it needs no guard.

With `PruneRunDirs` gone, nothing cleans `~/.local/share/anvil/workflows/`. It's empty today, so it's left alone.

Documentation follows the code: the workflow sections of `README.md`, `docs/extending.md`, `docs/cli.md`, `docs/keybindings.md` (the Workflows section and its `ctrl+x` / `alt+x` bindings), `AGENTS.md`, `internal/ui/AGENTS.md` (which uses the workflow feature as its worked example of a UI feature), `docs/README.md`, `docs/plugins.md`, `docs/hooks/README.md` and `GLOSSARY.md`. Unrelated uses of the word stay: the orchestrator prompt's `<Workflow>` block and `BuildDelegationWorkflow`, `gh workflow run` in permission triage, and `.github/workflows` protection in the bouncer. A new ADR records the removal and marks ADR 0010 (workflow sessions are child sessions) superseded, following how ADR 0008 superseded ADR 0002; it also notes that ADR 0004 and ADR 0006 mention goja staying for workflows, and those ADRs stay as written. The completed workflow design docs in `plans/completed/` stay as history.

**Decisions:**

### Delete the runtime too, or keep it for later?

**Delete it.** Nothing uses it once the `build` workflow goes, and the case for a script runtime in 2026 is agent-written scripts for large fan-out, which needs a different design (no hand-approved bundles, no mid-run `ask`, no run view). Git history keeps the code. Declined: keeping `internal/workflow` without the command and UI, because unmaintained code still costs every refactor that touches admission, sessions and messages.

### Drop the workflow tables and columns?

**No. Leave them as unused schema with no migration.** The existing precedent is to leave columns rather than rebuild tables (`20260601000000_add_working_dir.sql`), and a table rebuild of `sessions` to drop four columns and an index risks the one table every feature reads. The cost is a few empty or stale tables in the DB. Declined: a drop migration, because it buys nothing a user can see.

### What happens to the claude-essentials commands?

**Delete `anvil/commands/build/` (the workflow) and rename `build-prose` to `build`.** The prose command's description already calls itself the fallback for `/build`, and Brodie uses it as the real one. Its description loses the "fallback" wording, its `references/test-driven-development.md` stops saying `/build-prose`, and claude-essentials' `README.md` drops the workflow `/build`, the `workflow.js` convention and its node tests. This lands as its own commit in claude-essentials.

### Keep `Coordinator.RunTurn` for the orchestrators?

**No.** Only workflows call it today. Phase 2 of the main session work picks its own entry point for running orchestrator turns and can bring it back if it fits.

**Risks and Tradeoffs:**
- **Mistaking shared code for workflow code.** The admission rules above looked workflow-only and aren't. Tests that look like workflow tests may cover shared behaviour (`admission_await_test.go`), and several non-workflow tests use workflow fixtures that need rewriting, not deleting (`step_usage_test.go`, `bouncer_test.go`, `job_waker_test.go`, `resolve_session_test.go`, `message/copy_test.go`, `diagram_check_test.go`).
- **Old run children stay TUI-unreachable.** They can only be read by looking them up in the DB. With 4 runs, a drill-in placeholder isn't worth building.
- **Losing enforcement for good.** If a future prose command keeps skipping a step that matters, there's no script runtime to fall back on. The fix then is a sentence in the command, then a hook, then a new design, in that order.

**Success Criteria:**
- [x] After `go mod tidy`, `go.mod` no longer lists `github.com/dop251/goja` (pele-go still requires it in its own module, but not in a package Anvil imports), and `rg '"github.com/Broderick-Westrope/anvil/internal/(workflow|app/workflowhost)"|WorkflowKind|WorkflowOwner|IsWorkflow|RunTurn|submit_result' --type go -g '!internal/db/*.sql.go' -g '!internal/db/models.go'` matches nothing.
- [x] `task lint` and `task test` pass.
- [x] Starting Anvil against a copy of the current global DB opens without errors, and each of the 6 sessions holding `<workflow_turn>` prompts opens in the TUI and shows them as readable messages with no raw XML.
- [x] A command with `workflow:` in its frontmatter shows the "workflow commands were removed" problem at load and doesn't run, and a test covers refusing any command with problems.
- [x] `TestAwaitQueuedRunsAfterPreviousOwnerFails`, `TestAwaitBehindQueuedUserWorkRunsAfterUserTurnFails` and the test that was `TestClearingAQueueKeepsAScriptsQueuedTurn`, under its new name, still pass.
- [x] Up-arrow prompt history in a directory where a workflow ran shows no `<workflow_turn>` XML and no duplicated prompts.
- [x] A branch summary on rewind still works, through the renamed child-agent path.
- [x] `ctrl+x` and `alt+x` no longer do anything workflow-related, and `docs/keybindings.md` has no Workflows section.
- [x] The docs listed under Design no longer describe workflows, a new ADR records the removal, and ADR 0010 is marked superseded.
- [x] In claude-essentials, `/build` runs the prose build and `anvil/commands/build-prose/` no longer exists.

**Context Files:**
- `plans/completed/design-2026-10-10-workflows.md`, `plans/completed/design-2026-10-14-workflow-run-node.md`: what workflows were for and what the run node added.
- `internal/agent/workflow_agent.go`, `internal/agent/branch_summary.go`: the child-agent path that survives.
- `internal/agent/admission.go`: script turns to remove, silent jobs to keep.
- `internal/session/session.go`: `Conversational()`, workflow session helpers and delete guards.
- `internal/message/content.go`, `internal/message/tree.go`: the marker message type and its context filter.
- `internal/app/app.go`, `internal/app/bouncer.go`, `internal/app/job_waker.go`: workflow wiring and shared uses.
- `internal/commands/commands.go`, `internal/cmd/run.go`, `internal/cmd/root.go`, `internal/cmd/workflow.go`: entry points.
- `internal/ui/model/features.go`, `internal/ui/model/ui.go`: the feature registry and run drill-in.
- `docs/adr/0008-remove-lazy-loading.md`, `docs/adr/0010-workflow-sessions-are-child-sessions.md`: removal precedent and the ADR to supersede.
- `internal/db/migrations/20261010000000_add_workflows.sql`, `20261019000000_add_workflow_run_links.sql`: the schema that stays.
- `~/dev/helse/claude-essentials/anvil/commands/build/`, `build-prose/`: the commands to delete and rename.

**What building it taught:**
- More than the table listed was workflow-only: six `featureHost` methods (`EnsureSession`, `Navigate`, `DrillInto`, `Notify`, `ComposerHasContent`, `Reloading`), `Chat.ReplaceMessages` and `Chat.Selected`, the System-role rendering path for run markers, and the `CopyMessage` and `CountRunningBackgroundJobsBySession` queries. They went too.
- `ActionRunCustomCommand.Command` (the whole command, added so a feature could run palette commands) became `Problems []string`, which is all the general refusal needs.
- Old `workflow_runs` rows left at `running` are never marked interrupted now that startup no longer sweeps them. Nothing reads them.
- The root draft stash, kept for subagent drill-ins, shrank to one stashed draft. On the way it stopped losing text put in the hidden editor while drilled in (steers a subagent hands back): that text now follows the draft when the editor returns, where before it was stashed until the next drill-in. It's the one deliberate change for sessions that never used a workflow.
- A refused slash command now stays in the editor instead of being cleared.

**Checked after merging:** with the installed build against a backup copy of the global DB, all 6 sessions opened and their 20 `<workflow_turn>` prompts rendered as "Workflow /build" turns with no raw XML. A rewind in a fresh session on the same copy offered the summarizer, ran it as a child of the session, and stored the `branch_summary` under the rewind target.
