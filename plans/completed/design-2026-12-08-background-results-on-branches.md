# Background Results on Branches Design Doc

**TL;DR:** A background result belongs to the branches that started its job, not to the session. When the user moves to a branch, Anvil writes any finished result that branch started but doesn't yet hold as one carried-results notice under the new leaf, the way a branch summary is stored. A result whose job was started on another branch waits there instead of landing on the current one.

**Problem:** A finished background result reaches the model as one `job_event` user message, written at whatever leaf is current when it's delivered: the next step of a running turn (`internal/agent/turn.go:328`) or a wake (`turn.go:235`). `subagent_calls.notified_at` then makes delivery once per session (`deliverNotices`, `internal/agent/job_events.go:41`). Two things go wrong when the user branches:

1. **The result is lost to sibling branches.** Turn A starts a background explorer, turn B asks something else, and the result arrives mid-way through turn C. If the user rewinds to just after B and carries on, the new branch holds the `task` call that said "you will be notified" but never gets the result. The parent has no tool that reads a finished background result back, and the tool instructions tell it not to poll.
2. **The result lands on a branch that never started it.** If the user rewinds to before A while the explorer is still running, its result is written at the new leaf, on a path whose model has never heard of the job.

**Goal:** On any branch, the model sees each finished result of a job started on that branch's path once, and no result of a job started only on another branch, except a shell job with a watch, which reports to whichever branch is current. Moving between branches never wakes the agent; carried results sit before the user's next message, visible in the chat.

**Scope:**
- In: background subagent results and shell job completions; tree navigation in the TUI (Shift+B, `/branch`, `/tree`, editing a user message, Esc back to the branch left); delivery at a step or wake.
- Out:
  - Holding results from earlier turns until the current turn ends (T69's second proposal). It changes wake counts, which T68 (`fix/wake-cap-own-children`) is reworking, so it gets its own doc.
  - Results with no recorded start (see Design), such as jobs a subagent handed to its parent and anything started before this change: delivered at the current leaf as today, never carried. So a background child's result, held for the branch that started it, can say it handed over a job whose completion then reaches whichever branch is current; if that's seen to confuse, the fix is to give a background child's handed-over jobs the child call's start (and have the carry respect reservations again). A pre-change subagent result already delivered has `notified_at` set and no notice listing it, so it is skipped, not delivered again.
  - Shell completions the model saw through `job_output` or `job_kill`: `Observe` supersedes the event session-wide (`jobevents/store.go:229`), so a sibling branch reads the job with `job_list` instead.
  - A `task resume` queued onto a still-running call (`subagent_call.go:258`) reports with that call's result, on the branch that started it.

**Constraints:**
- Build after T68 lands, against its wake budget, since the held-result filter decides which wakes are exempt.
- Messages are append-only on a branch. Nothing is inserted behind a node the model has already answered from, since that would rewrite its context and break the prompt cache.
- Older builds skip a message part type they don't know (`unmarshalParts`), so the new part costs nothing on rollback. The new `background_starts` table and index are created with `IF NOT EXISTS`, as ADR 0013 requires, and the down step drops them.
- Exactly-once across processes and restarts keeps working as today (`ClaimSubagentNotices`, adoption in `internal/agent/subagent_background.go`).

**Design:**

**Starts.** A job's start is the ID of the tool message holding the result of the call that started it. `onToolResult` (`turn.go:575`) stores it when it persists that result, as a `background_starts` row keyed by the session and the call ID or job ID (bash metadata's `ShellID`, for `run_in_background` and auto-backgrounded commands alike), written only when that call has a background row or that job belongs to the session. The start is **recorded** when the session asking has such a row, so a job handed to another session has none there. Jobs a subagent handed over (`handOffSubagentJobs` moves the owner) and jobs whose result was never stored, because the process died first, have no recorded start. Keying on the tool result rather than the assistant message matters because Shift+B on an assistant message leaves its tool calls without results, which the model sees as interrupted and may retry (`agent/agent.go:1032`). The result is stored before the next step claims anything, so a child that finishes fast is deliverable at once.

**Sources.** Every new `job_event` message records its sources in a structured part, `NoticeSourcesContent`, left out of model context: each source's call or job ID, its start, and its rendered entry text. A result is **on a path** when a `job_event` message on the path lists it, and the notice holding a source is found by a query over the session's `job_event` messages. Every path check reads the full branch path, never the compaction-trimmed context, so a start or notice before a compaction still counts.

**Held results.** The current path ends at the leaf `deliverNotices` writes under (`parentID`), which is also the stored leaf, since every insert advances it (`message.go:428`). The store's `ClaimNotices`, `HasWakingResult` and `HasPending` take a predicate saying whether a source is deliverable there, in place of the bare session ID: with a recorded start, only if the start is on the path; without one, always. The waker, `RunWake`'s own `HasWakingResult` check (`agent.go:564`, which decides T68's exemption) and `deliverNotices` all build it from that leaf, so a held result never makes a wake exempt or starts one that delivers nothing. It isn't cached, because one path read per step while something is pending is cheap and a cache would miss a job started earlier in the same turn. The "+N more pending" count includes only deliverable sources. A job with a watch, and so every watch match, is never held: job tools see a job from every branch, so a branch that didn't start it can set the watch, and the watch promised it a notice of matches and of the exit. Such a job reports to whichever branch is current, as today.

**Carry at navigation.** After the TUI moves the leaf and before it reloads the session (`navigateToTreeNode`, `internal/ui/model/ui.go:5474`), while `m.navigating` still blocks wakes, it calls a new coordinator method. The method holds the session and collects every finished result whose start is on the new path and that isn't on it yet:
- a result delivered on another branch, copied from the entry text of the notice that delivered it;
- a held result, delivered here for the first time and claimed as `deliverNotices` claims it (`notified_at` for subagents, the store's persister for shell events). The carry ignores reservations (`Holding`), which only order a child's result before the jobs it hands over: it takes only ready results, and handed-over jobs have no recorded start.

If the leaf already has a `job_event` child listing all of them, carried or not, the leaf moves onto it, whatever is under it, as moving onto any inner node does. Otherwise one new `job_event` message is written under the leaf, with the claim and the leaf check in one transaction (a `CreateClaimedAtLeaf` beside today's `CreateAtLeaf` and `CreateClaimed`). The notice opens with a carried preamble ("These results reached another branch of this conversation, or arrived while the user was on one; this branch started their jobs.") and then the usual sections through `Notice.Format`, so subagent output keeps `ResultsTitle`'s data-not-instructions framing and its `<system_reminder` escaping. There is no five-entry cap, since the branch was already promised these. The TUI then loads the path to the new leaf, and the branch summary offer uses it as its `TargetID` (`observeRewind`, `branch_summary.go:232`), because `SummarizeBranch` drops a summary whose target is no longer the leaf (`ErrStaleBranchSummary`).

```mermaid
sequenceDiagram
  participant TUI
  participant Coord as Coordinator
  participant DB
  TUI->>DB: MoveLeaf(target)
  TUI->>Coord: CarryResults(session)
  Coord->>DB: Hold session, read the full path
  Coord->>DB: finished results started on path, not on path
  alt a notice child lists them
    Coord->>DB: MoveLeaf(that child)
  else any found
    Coord->>DB: CreateClaimedAtLeaf(job_event, Carried)
  end
  Coord-->>TUI: new leaf
  TUI->>DB: GetSession, GetBranchPath(new leaf)
  Note over TUI: summary offer targets the new leaf
```

**Backstop.** Only on a retry of an accepted prompt and on the turn after a failed carry (the coordinator passes the failure into the turn's run state), the first step runs the same scan for copies over the turn's full path (the raw path `getSessionMessages` already returns, `agent.go:377`); held results go through the step's own `deliverNotices`, since one that arrived while the user stayed on the branch wasn't carried from anywhere and shouldn't say so. A backstop failure is logged, not fatal to the turn. It writes after the user's message, as step-time notices do today, so stored and sent order agree, retries through `acceptedUserID` included. That catches a carry that failed (the leaf moved, or a database error; navigation completes and the TUI warns) and a notice that fell off the path when a retry moved the leaf back to the user message (`restoreAttempt`, `run_state.go:69`). After a failed carry, recorded while the session is still held, no wake runs until a user turn gets through with its backstop, because the results the carry found are deliverable once the leaf has moved and would otherwise wake the agent. The record is in memory, so a restart in that window loses the backstop: held results still arrive through ordinary delivery, but copies wait for the next navigation. The TUI bounds the carry at 10 seconds, and the carry first adopts results left by a previous process, so they're carried rather than delivered later.

**Decisions:**

### Copy at navigation, or carry at the next turn?

**Copy at navigation, as branch summaries do, with the next turn as the backstop.** `SummarizeBranch` (`internal/agent/branch_summary.go:103`) already stores rewind context as a node under the target, before the user's return message. Writing carried results the same way shows them in the chat before the user types, needs no model call, and works with summaries switched off. Declined: carrying only at the next turn, because the results would arrive unannounced after the user's prompt.

### Does arriving at a branch with results wake the agent?

**No.** The user branches in order to type something, and a wake would answer before they do.

### Reuse or delete a carried notice the user steps off?

**Reuse it, and never delete.** It can be the only record of a first delivery, and it can be the return target of a later rewind's Esc snapshot (`ui.go:5463`). Moving onto an existing notice keeps repeated visits from piling up siblings. Watch matches aren't recorded as sources, so they're never copied: they were live progress for the branch they reached. For a fixed node, the set of results it needs only grows, so "lists all of them" is the right test.

### How does a notice know its sources?

**A structured part recording each source's ID, start and entry text.** Notices batch up to five entries, so attributing one to a job can't rely on the text, and keeping the text makes a copy exact after settled shell events are pruned (10 minutes, `jobevents/store.go:22`). Declined: re-rendering from `subagent_calls.result` and the job store, which can't rebuild pruned shell events and adds a second rendering path.

### Record the start at `Publish` or when the tool result is stored?

**When the tool result is stored.** `onToolResult` has the tool message ID in hand, so "started on path" is one ID lookup on the path, and a job whose result never got stored has no start without a special case. Declined: recording the assistant message and tool call ID at `Publish`, which needs a session-wide search of unindexed `parts` JSON to check a result exists, and pair matching because some providers reuse call IDs.

**Risks and Tradeoffs:**
- A result whose job was started only on a branch the user never returns to never reaches the model. That is intended. A branch can still see such a shell job through `job_list` or the note bash adds about other running jobs, and read it with `job_output`; only a watch makes it report there. If Brodie is seen losing work this way, the fix is a visible "held on another branch" count, not delivery to the wrong branch.
- Held results stay pending indefinitely: unnotified `subagent_calls` rows are re-listed on each adoption tick (`app/app.go:713`), and pending shell events aren't pruned. They are a handful per session; an expiry is the fix if they pile up. A held memory-only event is lost at restart, where today it would have gone out within a step.
- The waker's skip after a failed carry is in memory, so a restart in that window can wake the session once.
- Childless carried notices accumulate in `/tree`, at most one per set of results under a node.

**Success Criteria:**
- [x] Start a background `task` on turn A, ask something on turn B, let the result arrive during turn C, then rewind to after B. A carried notice under B shows the result before the composer, and the next request holds it once, under `ResultsTitle`.
- [x] Rewind from there back to turn C's branch: nothing new is written.
- [x] Rewind to before A while the child runs. When it finishes, nothing is written on that branch, no wake runs, and the "+N more pending" count excludes it. Navigating to A's branch carries it there, and no wake follows.
- [ ] Restart Anvil while a subagent result and a shell completion are held, then navigate to A's branch: both are carried. (Subagent half: `TestACarryRightAfterARestartCarriesAResultNotYetAdopted` and a sandboxed TUI run; the shell half across a restart is untested.)
- [x] Shift+B on the assistant message holding the background `task` call carries nothing.
- [ ] Rewind with a carry, press Esc, rewind to the same point: the leaf moves onto the first carried notice, and Esc from a rewind that started on it returns to it. (Reuse is tested; the Esc half isn't.)
- [ ] With branch summaries on `ask`, a rewind that carries results also stores its summary, under the carried notice. (The summary offer targets the carried notice, `TestNavigationLandsOnTheCarriedNotice`; not checked end to end.)
- [ ] Force the carry to fail in a test: no wake runs for a subagent result or a shell completion, and the next turn's first step delivers them. (Tested for a subagent result; not for a shell completion.)
- [ ] A result whose start sits before a compaction is carried, and one whose notice sits before it isn't copied again. (The first half is tested, `TestAStartBeforeACompactionIsCarried`.)
- [x] The rewind checks pass for a backgrounded `bash` completion, and a job handed off by a subagent is still delivered at the leaf.
- [x] No request holds `NoticeSourcesContent` data.

**Context Files:**
- `internal/agent/job_events.go`, `internal/jobevents/`: delivery, the claim and wake queries, `Notice.Format` and `EventEntry`.
- `internal/agent/turn.go`, `internal/agent/agent.go`, `internal/agent/run_state.go`: steps, `onToolResult`, `RunWake`, retries.
- `internal/agent/subagent_background.go`, `internal/agent/job_handoff.go`, `internal/app/job_waker.go`: child results, adoption, handoff, the waker.
- `internal/ui/model/ui.go`, `internal/ui/model/branch_summary.go`, `internal/agent/branch_summary.go`: navigation, the Esc snapshot, summaries.
- `internal/message/message.go`, `internal/message/tree.go`: parts, `CreateAtLeaf`, `CreateClaimed`, context filtering.
- `plans/completed/design-2026-12-05-background-task.md` and branch `fix/wake-cap-own-children`: the delivery and wake rules this builds on.
