# 0011: Remove JavaScript workflows

**Status:** Accepted
**Date:** 2026-12-05
**Supersedes:** [ADR 0010](0010-workflow-sessions-are-child-sessions.md)

## Context

Workflows let a command run a JavaScript script, in goja, that sequenced agents so a model couldn't skip a review, lose count of rounds or show a critic too much. Models now do that from prose. Since 14 Oct there have been about 108 runs of the prose `/build-prose` (now `/build`) against 4 runs of the workflow `/build` (1 completed, 2 failed, 1 aborted), and in the prose runs nobody had to correct a skipped step. The workflow `/build` was the only workflow anywhere, and its rebuild path was already broken. The system was about 8k lines of non-test code, threaded through the session, drill-in and agent code that the main session work has to change next.

## Decision

The workflow feature is gone: `internal/workflow`, `internal/app/workflowhost`, the run node and run view, the approval and ask dialogs, the pause and abort keys, `anvil workflow check`, and the `goja` dependency. A `COMMAND.md` that still sets `workflow:` loads with the problem "workflow commands were removed", and the TUI now refuses any command with problems and warns about all of them at load.

The pieces other features use stay under names that don't mention workflows. Branch summaries run through `coordinator.runChildAgent`, and the awaited-turn admission rules keep protecting `task` subagents and branch summaries.

Old data stays readable without a migration:

- The `workflow_*` tables and the workflow columns on `sessions` stay as unused schema. Rebuilding `sessions` to drop columns risks the table every feature reads, for nothing a user can see. Code outside Anvil reads them too: claude-essentials' wrap `sweep` script filters on `sessions.workflow_run_id`, so a later drop has to update it first.
- Old `<workflow_turn>` prompts still render as readable turns and stay out of up-arrow history.
- `workflow_run` marker messages still decode and stay out of the model's context, as `mcp_toggle` messages do after ADR 0008.

`Session.Conversational` now means "has no parent session". ADR 0010 made a workflow run's orchestrator sessions conversational children; with none left, the session the user talks to is always a top-level one, and every child session is a subagent's, a title generator's or a branch summarizer's.

## Alternatives

- **Keep `internal/workflow` without the command and UI.** Unused code still costs every refactor that touches admission, sessions and messages. Agent-written scripts for large fan-out, the one case left for a script runtime, would need a different design anyway.
- **Drop the tables and columns.** A table rebuild of `sessions` for a few empty tables.

## Consequences

- No script enforces a step any more. If a prose command keeps skipping one that matters, the fix is a sentence in the command, then a hook, then a new design.
- Sessions an old run made (builders, `agent()` subagents) have no task call to drill into, so the TUI can't reach them; they're only readable from the database.
- Deleting a session that ran a workflow leaves its old builder sessions orphaned, as task children already are.
- Nothing prunes `~/.local/share/anvil/workflows/` any more.
- Old `workflow_runs` rows left at `running` stay that way; nothing marks them interrupted or reads them.
- ADR 0004 and ADR 0006 say goja stays in Anvil for workflows. They stay as written; goja is no longer a dependency.

Design: `plans/completed/design-2026-12-05-remove-workflows.md`.
