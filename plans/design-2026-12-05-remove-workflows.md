# Remove Workflows Design Doc

**TL;DR:** Delete the JavaScript workflow system (the `workflow:` command type, its goja runtime, the workflow host and the run view), keeping only the pieces other features now depend on and enough of the old data shape that existing sessions still open. The prose `/build` has replaced the one workflow that existed, and the code it frees sits right where the planned main session and orchestrators have to change.

**Problem:** Workflows let a command run a script that sequences agents, so a model couldn't skip a review, lose count of rounds or show a critic too much (`plans/completed/design-2026-10-10-workflows.md`). Models now do this from prose. Since 14 Oct there have been about 108 runs of the prose `/build-prose` against 4 runs of the workflow `/build` (1 completed, 2 failed, 1 aborted). In the prose runs, 107 ran devil's-advocate reviews and 97 also ran code review, nobody had to correct a skipped step, and 1 of 483 devil's-advocate prompts leaked earlier findings. The workflow `/build` is the only workflow anywhere, and its rebuild path is broken: it calls the removed `workflow.focus()`. The system is about 8k lines of non-test code plus edits through shared code, including the turn admission and wake code that the main session work (phase 2) has to change.

**Goal:** Anvil has no workflow feature. Sessions created by old workflow runs still open and read correctly, every other feature behaves as before, and the shared pieces workflows introduced survive under names that don't mention workflows.

**Scope:**
- In:
  - Remove `internal/workflow`, `internal/app/workflowhost`, the workflow UI (run node, run view, approval and ask dialogs, pause and abort keys), `anvil workflow check`, the `workflow:` frontmatter field, the workflow queries in `internal/db/sql/workflows.sql`, and the `goja` dependency (workflows are its only user).
  - Keep and rename the shared pieces (see Design).
  - Update docs, prompts and ADRs that describe workflows.
  - In claude-essentials, delete the workflow `build` command and make the prose command the `/build`.
- Out:
  - Dropping the `workflow_*` tables and the workflow columns on `sessions`. They stay as unused schema (see Decisions).
  - The main session, orchestrators and background `task`. Those are separate docs; this change only clears the ground.
  - Agent-written scripts in the style of Claude Code's dynamic workflows. If that's ever wanted it gets its own design; git history keeps this code for reference.

**Constraints:**
- Anvil must open a global DB that already holds workflow runs, workflow events, run marker messages and run-owned child sessions, without errors and without a migration that rewrites old rows.
- No behaviour change for sessions that never used a workflow, including branch summaries, subagents, job wakes and the bouncer.
- `task lint` and `task test` stay green.

**Design:**

The change is a deletion plus three kinds of keep:

| Piece | What happens |
|---|---|
| `internal/workflow`, `internal/app/workflowhost`, `internal/ui/model/workflow*.go`, `internal/ui/dialog/workflow*.go`, `internal/ui/chat/workflow_run.go`, `internal/ui/chat/workflow_turn.go`, `internal/cmd/workflow.go`, the `workflow:` field in `internal/commands`, `FormatWorkflowTurnXML`, the `Workflow*` workspace methods, the workflow wiring in `internal/app/app.go`, the `anvil run` refusal | Deleted |
| `runWorkflowAgent` / `buildWorkflowAgent` in `internal/agent/workflow_agent.go`, which branch summaries run through (`internal/agent/branch_summary.go`) | Kept, renamed for what it is (running a one-off agent in a child session) and moved out of the workflow file. `RunWorkflowAgent` and the `submit_result` structured-output tool go, since only workflows call them |
| Script-turn handling in `internal/agent/admission.go` (`isScriptTurn`, the script branch of `nextInQueue`, `dropPrompts`) | Script turns go. The silent-job handling in the same code stays, since it isn't workflow-specific |
| `WorkflowKindAgent` giving a subagent its own bouncer state (`internal/app/bouncer.go`) | Kept if any non-workflow caller needs it; otherwise deleted |
| `Session.Conversational()` | Becomes "has no parent session". Its callers keep working |
| `WorkflowOwner`, `CreateWorkflowSession`, `ListByWorkflowRun`, `WorkflowDescendants`, the `ErrWorkflowRunning` / `ErrWorkflowSessionInUse` delete guards, fork and `message.CopyBranch` | Deleted, unless a caller outside workflows turns up while building. `ForkedFromMessageID` is only ever set through a workflow owner today |
| `MessageTypeWorkflowRun` and its content type | Kept so old sessions decode, filtered out of model context as now, and not rendered. The same treatment `MessageTypeMCPToggle` got in ADR 0008 |
| `UI.features` registry (`internal/ui/model/features.go`) | Kept; workflows were only its first user |

Old data stays where it is. Run-owned child sessions keep their `parent_session_id`, so they remain children of the session that ran the workflow and never appear as top-level sessions. Opening one shows its transcript like any child session. Old run marker messages render as nothing.

Documentation follows the code: the workflow sections of `README.md`, `docs/extending.md`, `docs/cli.md`, `docs/keybindings.md` (the Workflows section and its `ctrl+x` / `alt+x` bindings), `AGENTS.md`, `internal/ui/AGENTS.md` (which uses the workflow feature as its worked example of a UI feature) and `GLOSSARY.md`. A new ADR records the removal and marks ADR 0010 (workflow sessions are child sessions) superseded, following how ADR 0008 superseded ADR 0002. The completed workflow design docs in `plans/completed/` stay as history.

**Decisions:**

### Delete the runtime too, or keep it for later?

**Delete it.** Nothing uses it once the `build` workflow goes, and the case for a script runtime in 2026 is agent-written scripts for large fan-out, which needs a different design (no hand-approved bundles, no mid-run `ask`, no run view). Git history keeps the code. Declined: keeping `internal/workflow` without the command and UI, because unmaintained code still costs every refactor that touches admission, sessions and messages.

### Drop the workflow tables and columns?

**No. Leave them as unused schema with no migration.** The existing precedent is to leave columns rather than rebuild tables (`20260601000000_add_working_dir.sql`), and a table rebuild of `sessions` to drop four columns and an index risks the one table every feature reads. The cost is a few empty or stale tables in the DB. Declined: a drop migration, because it buys nothing a user can see.

### What happens to the claude-essentials commands?

**Delete `anvil/commands/build/` (the workflow) and rename `build-prose` to `build`.** The prose command's description already calls itself the fallback for `/build`, and Brodie uses it as the real one. Its description loses the "fallback" wording. This lands as its own commit in claude-essentials.

**Risks and Tradeoffs:**
- **A hidden caller of a shared piece.** Fork, `CopyBranch` and the bouncer's per-subagent state might have a caller the survey missed. The build checks with references before deleting each one, and the test suite catches the rest.
- **Old sessions render oddly.** A session that ran a workflow loses its run node, so the transcript has a gap where the run was. That's accepted: the run's sessions stay reachable as children.
- **Losing enforcement for good.** If a future prose command keeps skipping a step that matters, there's no script runtime to fall back on. The fix then is a sentence in the command, then a hook, then a new design, in that order.

**Success Criteria:**
- [ ] `go.mod` no longer lists `github.com/dop251/goja`, and the only Go code mentioning workflows is the kept marker message type, the old migrations and the sqlc models for the columns that remain.
- [ ] `task lint` and `task test` pass.
- [ ] Starting Anvil against a copy of the current global DB (which holds 4 workflow runs and their sessions) opens without errors, and the session list, the session that ran a workflow and one of its run-owned child sessions all open and display their messages.
- [ ] A branch summary on rewind still works, through the renamed child-agent path.
- [ ] A command with `workflow:` in its frontmatter is either rejected with a clear message or treated as a plain prompt command; the builder picks one and records it.
- [ ] `ctrl+x` and `alt+x` no longer do anything workflow-related, and `docs/keybindings.md` has no Workflows section.
- [ ] The docs listed under Design no longer describe workflows, a new ADR records the removal, and ADR 0010 is marked superseded.
- [ ] In claude-essentials, `/build` runs the prose build and `anvil/commands/build-prose/` no longer exists.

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
