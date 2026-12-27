# Leads as Tabs Design Doc

**TL;DR:** In the GUI, a lead becomes a page Brodie opens and talks to directly: one timeline across every run of it, the artifacts it touched (PRs, commits, files), its whole conversation, what he asked that started it, its questions in place, and a composer that steers it while it runs and carries on the conversation when it doesn't. Open leads sit in tabs above the focus pane; the queue stays the triage list. The key decision is that a conversation Brodie has with a lead stays between him and the lead: it doesn't replace the lead's report, and the chief reads it on its next turn instead of being woken by it.

**Problem:** The GUI is an attention queue over one chief. When a lead asks something or finishes, Brodie has to recall which lead it is, its context and what he asked for originally, and he can't see it in a thread (`notes.md` § T90 in the topics hub, 23 Dec). The lead sheet shows a working lead's last 200 tool calls as trace lines and a done or failed lead's report, never the lead's own words in between; and a message to a lead that isn't running goes to the chief as "About @handle: …", so discussing the work with the agent that holds its context means going through one that doesn't. The TUI can show a lead's full session; the GUI can't (gap list, `tooling/reports/2026-12-23 GUI vs TUI gap list.md`, rank 1).

**Goal:** From the GUI, Brodie can see on any lead what he asked that started it, open it and read everything it has said and done since its brief, answer its questions where they were asked, steer or interrupt it while it runs, and talk with it after it stops, without the chief relaying or waking. Several leads stay open in tabs.

**Scope:**
- In, as five slices, each built and landed before the next:
  - **1a `asked`:** what Brodie asked that led to each lead, on the contract and on the question card, done and failed cards and the queue row's tooltip.
  - **2 The lead page (read-only):** a header about the ask and the run, a timeline across every run of the lead, and the artifacts it touched, in the focus pane under its existing cards; `lead.artifacts` and windowed reads on the contract; every question, row and card links to its lead's page. (Moved ahead of 1b on 23 Dec: Brodie's lead-page idea, below, ranks first for recall, and 1b's server work doesn't depend on it.)
  - **1b `direct`, server only:** `lead.message {direct}`, a conversation with a lead that never goes to the chief, doesn't wake it and doesn't replace the lead's report; the lead prompt rule. No GUI change until the composer (slice 3).
  - **3 The composer:** send, interrupt and stop from the thread; the steer box and composer switch to `direct` here, with the returned-steer handling.
  - **4 Tabs.**
- Out, each as its own later doc in this order (prior art report § What to borrow):
  1. Ordinary sessions in the GUI (list, open, start, talk): the thread built here is the session view they need.
  2. A side chat on a running lead (Xum `/side`, Claude Code `/btw`). Until then, "ask a lead while it works" is a steer phrased as a question.
  3. The chief on demand, which searches leads and sessions, starts leads (including from a new tab, his "start leads as tabs"), then goes away. Brodie asked to keep the current chief working until he has tried this shape (`notes.md` § T90).
  4. Grouping several leads per topic in the queue (reflection question 4) and search by original ask, PR or URL.
  5. A board: the prior art found none that helps beyond a list grouped by attention state, which the queue is (report row 13).
  6. Leads or the chief as Rex blocks (Rex's Block SDK, Mitchell Hashimoto, 21 Dec; prior art report § Rex blocks): another client of the serve contract beside the TUI and GUI. Not planned; the constraint below keeps it cheap.
  7. From Linear, later: hold-Space peek on queue rows, snooze "until attention is needed", a model-written summary atop long leads, a plan checklist as progress.

**Constraints:**
- A contract change and the GUI's use of it land in the same PR (`gui/AGENTS.md`). Migrations stay additive and idempotent; prompt changes update the orchestrator cassettes (`AGENTS.md` § Gotchas).
- The thread follows `gui/AGENTS.md` § Showing a transcript (the TUI's turn fold): not one row per tool call.
- `tooling-gui-polish` is cleaning up `gui/` at the same time: each slice rebases onto `main` first, avoids files its open PRs touch, and lands before the next starts.
- Sends follow Brodie's 22 Dec call that a prompt sends on ⌘Enter, not Enter (topics `open.md` § Tonight). Every send to a lead keeps the 5s client-side hold with Undo.
- Everything the lead page shows comes from the serve contract, not from client-side digging through transcripts, so the TUI, the GUI and a future Rex block client show the same thing for the cost of rendering it. Clients only lay out and fold.
- The current chief keeps working: what it delegated (Retry, Resume, Request changes on a done lead) keeps today's routing and wakes.

**Design:**

```mermaid
sequenceDiagram
    participant B as Brodie (GUI)
    participant S as Host (serve)
    participant L as Lead
    participant C as Chief
    B->>S: lead.message {session_id, text, direct: true}
    alt lead running, steer accepted
        S->>L: human-sourced steer at next tool boundary, or interrupt
    else lead stopped, done, idle, or finalising
        S->>L: resume its call with a human-sourced injection
    end
    L-->>S: messages stream on session:<lead>
    S-->>B: thread updates live
    S-->>C: non-waking notices: "You messaged @x: …" once read, then the reply's first line
```

*1a Asked.* Captured when the chief's turn starts, after `deliverNotices` (admission doesn't know a wake's sources: it admits a wake with an empty prompt). The turn records what started it: a prompt Brodie typed (his text), his answer to a chief ask (the ask's question and his answer kept apart, read from `askTurns` before it's deleted), or the lead reports its first notices delivered. As the run goes on it also tracks every lead report delivered mid-run. The value is carried across the run's continuations (auto-compaction continues in a new submission). At `recordTaskCall` the chief's `task` call reads it and stores it once, in a new `leads` column, when it starts a lead. The `lead` entity gains `asked {kind, text, question, at, chief_message_id, via}`:
- `prompt`: his text, first 500 characters, attachments named, not inlined.
- `answer`: shown as "You answered 'Point ferry at v0.1.1?': Yes".
- A run whose only delivered lead report so far is one lead's: that lead's `asked`, with `via` naming it.
- None when a prompt or answer run has also received a lead report before the call (the lead may follow the report, not the prompt), when several leads reported, for question and job wakes, and for leads from before this ships: a confidently wrong "You asked" is worse than none.
The GUI shows "You asked: <first line>" (or the answer form, "via @x" when inherited) beside the lead's label on the question card, the done and failed cards and the queue tooltip; with no `asked` it shows the brief's first line instead ("Brief: …"), read from the lead's first message. The label stays because his prompts are often terse ("yes, go ahead").

*1b Direct.* `lead.message` gains `direct` (default false; without it nothing changes).
- Running lead: steer with `Source: human` as today (`interrupt` as given), with the sending client carried from `callContext.client` through `MessageLead` onto the queued steer (today `leadMessage` drops it and `steerLead` hardcodes `toChief: true`). A steer pending when the call fails or is cancelled goes back to that client as `returned_steers`, never to the chief, so Stop stays a stop.
- Finalising lead (the steer is refused): the RPC doesn't block. It replies `queued` at once and, on `context.WithoutCancel`, waits for the call to finish (`acquireOrFollowUp`'s 10s) and resumes as below; if that fails, the text comes back to the client as a returned steer. Blocking would race the GUI's own 10s call timeout (`gui/src/wire.rs`) and invite a duplicate resend.
- Lead not running: resume its call through `sendToLead` and `resumeSubagent` with a new `resumeOptions.direct`, the text as an `InjectionKindSteer` injection with `Source: human`, so the lead and the GUI see it as Brodie's and `injectionSummary` lists it in the durable result notice.
- The wake is decided when the call ends, in `endCallRow`, and written as a column on `subagent_calls` (`took_chief_input`): the call wakes the chief as usual (`stateWake`, full report) if any chief-sourced injection was delivered or left unread during it (a chief `task resume` folded in as a follow-up, or one `requeueUnread` carried over); otherwise `WakeNever`, with the reply's first line. Harness injections (`retry`, `continue`, `restart`, `diagram_fix`) don't count. An `ask_chief` in the call wakes the chief through its own notice, as now.
- Report fields: the lead's state stays the latest call's. Its report (`result`), `finished_at` for `unseen` and `state_since`, and the done card read the latest call that is not a completed direct call without chief input (by that column), so a chat reply neither replaces the report nor marks the lead unseen. A failed direct call is the latest call for the failure card too: it shows its own error.
- Restarts: the call ID keeps its `user-direct-` message prefix across `continueBackgroundCall`, and the chief-input bit is persisted with the lease's delivered set, so a direct call cut by a nightly install still ends without waking the chief.
- The chief hears through non-waking notices: `leadSteersNotice` already says "- You messaged @x: <first line>" once a human-sourced injection is read; the call's end adds the reply's first line. It reads both on its next turn.
- Refusals map to existing wire reasons: `lead_closed`, `running_elsewhere`, and `lead_finishing` when the background wait gives up (`ErrLeadFinishing`, not untyped text).
- `lead.md` gains one rule: when the user, not the chief, messages you, answer him conversationally and ask him your questions in that conversation rather than with `ask_chief`; give the usual report only when the work's state changed.
- No GUI change in 1b (slice 3 switches the steer box and adds `returned_steers` handling, which the GUI lacks today). Retry, Resume and Request changes keep today's routing (Your call 1).

*2 The lead page.* Brodie's idea (23 Dec, `notes.md` § T90): "show the leads progress in more detail, across its lifetime if its been reused, and artifacts its touched across the way for easy reference. and questions/rows pertaining to a lead could reference/link the lead or present some of the info so its easy to recall the context". Its shape follows Linear's issue page, where the issue is the durable spine and each agent session sits under it (prior art report § Linear). The focus pane for a lead shows:
- **Header**: handle, label, state, cost, how many runs, and the full `asked` (from 1a), which opens the chief pane on click. It doesn't scroll to `chief_message_id`: the pane holds only the chief's newest messages, so reaching an older one needs paging the chief's branch, which isn't built. Below it, the existing decision, failure or review card, unchanged.
- **Timeline**: one per lead, across every call (run) of it, oldest first. Each run opens with a marker, "Run 2 · resumed by the chief · 14:02" (or "by you", "retried"), and the first line of what it was resumed with; the brief opens run 1, collapsed to its first lines. Inside a run, turns fold per the transcript rule, agent steps collapsed by default; tool rows read as `readable.rs` words them and open to input and output (bash output, file content, an edit's diff, images); a specialist call is one row that opens to its own steps. Each `ask_chief` call shows its question in place; open, it carries the dock's Accept, Edit and Write my own; answered, it folds to one line ("q12 answered: Yes"). Brodie's messages show as his; the chief's resume prompts as the chief's. Live while selected, for every lead state, closed included.
- **Touched** (a side column, or under the header when the pane is narrow): PRs first, each a chip with its state, review and checks as the review card has them; then the lead's own commits; then files it wrote or edited, newest first, each opening the file by the existing `paths` rules; then its notes-repo records. Closed and merged items sit behind a count.
- **Links from everywhere**: every question row, dock, review card and home line names its lead as a link to this page and shows its `asked` (1a), so recall takes one click at most.

Contract: a new read `lead.artifacts {session_id}` returns, for open and closed leads, the PRs (from its changes and the PR links in its reports), its own commits (the reflog-tagged commits `apiserver.commitsIn` already finds), the files its write and edit calls touched across every run, and its recorded changes, each with when it was first touched; it's computed on the host, so no client walks transcripts. The timeline reads the lead's branch path windowed: `message.branch_path` gains an additive `before`/`limit` (a tail of the path from a message ID, over `GetBranchPathTail`; `ListNewest` won't do, since it has no cursor, orders by seconds and returns every branch), cut where the turn fold starts a turn (the server applies `chat.FoldTurns`' rule, moved below the UI layer if depguard requires) and keeping each tool result with its call; each window marks which call (run) each message belongs to, from `subagent_calls`. Tool outputs past a few KB come trimmed, and a new `message.get {id}` fetches one message whole when its row opens. "Show earlier" is one control at the top edge of the lead's held timeline, reading the window before it, not one per run: every run marker's would read the same window.

*3 The composer.* ⌘Enter sends with `direct: true` (steer while running, carry on otherwise); ⌘⇧Enter interrupts the current step; Stop cancels the running call (`subagent.cancel`). The placeholder says which ("Steer @x at its next step", "Message @x; it picks up where it stopped"). The lead sheet's steer box switches to `direct` too. A returned steer (`returned_steers`, taken and acked) comes back into the composer it was sent from with a toast, and the old "returned to the chief" receipt goes.

*4 Tabs.* A strip above the focus pane holds open leads. Selecting a queue row shows that lead in a preview tab, which the next selection replaces; Enter, a double-click or typing in its composer keeps it. ⌘1-9 switch, ⌘W closes a tab (never the lead), each tab shows the lead's state dot. Tabs persist across GUI restarts in the GUI's prefs (`rune::prefs`, as the read mark is); a kept tab whose lead the GUI no longer has is fetched through `lead.list {session_ids}`, a filter over the existing `listLeadsIn`.

**Decisions:**
- Brodie's messages go to the lead, never through the chief: his T90 reasoning, and the prior art (Claude Projects: telling the coordinator "proceed" leaves the thread waiting; Factory: the agent asks you directly). Declined: forwarding through the chief as today, because the chief lacks the lead's context.
- `asked` is captured at the chief turn's start and tracked through the run, and stored when the lead starts. Declined: walking the chief's branch back at `recordTaskCall`, since stored prompts don't say who wrote them and no turn start is stored in the agent layer; capturing at admission, which doesn't know a wake's sources; and a prompt-only fix (T86 option 1), which relies on the chief remembering.
- No `asked` beats a wrong one: a run that received a lead report before the call, or several, shows the brief's first line instead.
- The wake is decided at the call's end from what it took, so a chief follow-up folded into a direct call still wakes the chief. Declined: `WakeNever` fixed at the start (loses the chief's follow-up results).
- A direct call doesn't replace the report or mark the lead unseen: otherwise every chat reply would become the queue row and re-flag the lead.
- A refused steer to a finalising lead resumes it in the background rather than being kept and replayed: the last-step case already delivers through `finaliseOrTake`, replaying a steer after Stop would undo the stop, and blocking the RPC would race the GUI's timeout.
- 1b ships server-only and the GUI switches with the composer in slice 3: a direct reply would otherwise land where the GUI can't show it.
- Wake and report classification are one fact (did the call take chief input), recorded at the call's end. Declined: a start-time prefix, which disagrees with the end-time wake when a chief follow-up folds in. Declined too: a new injection kind and a restart-marker column, which the existing steer kind and message ID prefix already cover.
- `direct` is a flag, and the chief's delegated actions keep today's routing, so the current chief keeps working.
- Tabs over a split grid: tabs are for working in and the list for triage (report row 1). The lead page sits under the existing cards so nothing the sheet does is lost.
- One timeline across runs with run markers, not a page per run: Linear keeps one issue and marks each agent session in it, and Brodie's "across its lifetime if its been reused". Declined: a run picker, which hides the history he wants to recall.
- Artifacts computed on the host (`lead.artifacts`), not derived in the GUI from transcripts: closed leads lose `changes` today, a Rex block or the TUI would otherwise repeat the digging, and Linear's lesson is that progress is shown by artifacts ("the clearest way to see whether something is complete or not is to show the diff").
- The lead page moves ahead of 1b: it serves the recall pain for every lead at once, while direct talk only helps once the composer exists.

**Your calls** (conservative default taken; each is reversible):
1. Retry, Resume and Request changes on a done lead keep going through the chief (and wake it); only the steer box and the thread composer go direct. Alternative: send them direct too.
2. A direct exchange never wakes the chief, even when it changes the work's state (a PR opened); the chief reads the notices on its next turn. Alternative: wake it once when the reply reports a state change.
3. Send is ⌘Enter and steers while the lead runs; ⌘⇧Enter interrupts. Alternative: Enter queues, as the chief pane does today.
4. "Ask while working" is a steer until the side chat ships. Alternative: build the side chat first.
5. No board.

**Risks and Tradeoffs:**
- The chief can act on stale knowledge between a direct exchange and its next turn. A chief resume that lands on a running direct call becomes a follow-up and wakes the chief at the end; watch for chief replies that contradict a direct conversation.
- A long chat leaves many notices for the chief's next turn; each is one line.
- Two ways to reach a lead (the thread and the chief chat) can interleave. Accepted: the thread shows every message, labelled by sender.
- `asked` takes the prompt that started the chief's run; if he sent several prompts that queued into one run, it names the first.
- "Answers conversationally" is model behaviour: the 1b builder checks it by a sandbox hand test (`scripts/tui-test.sh --hosts`): a direct question to a done lead gets an answer in prose, not the 6-line report. Pass is that, on two of two tries.
- How many leads start in wake runs (and so show the brief instead of `asked`) isn't measured; 1a's builder can count from `anvil.db` read-only and record it.
- If he never opens tabs, slice 4 was the wrong call; the thread in the focus pane alone is the fallback.

**Success Criteria:**
- [ ] 1a: a lead started in a prompt's run shows "You asked:" with that prompt's opening line beside its label on its question card, done card and queue tooltip; one started from an ask answer shows "You answered '<question>': <answer>"; one started in a wake carrying one lead's report shows that lead's text "via @x"; a multi-source wake and a pre-change lead show none.
- [ ] 1a: a lead with no `asked` shows "Brief:" with its brief's first line on the same cards.
- [ ] 1b: `lead.message {direct}` to a done lead resumes it in its own session with Brodie's text as a human steer injection; the chief's session gains "You messaged @x" and the reply's first line as notices, and the chief does not run because of them; the lead's queue row and done card still show its last report and it isn't marked unseen.
- [ ] 1b: a direct call that fails shows its own error on the failed card.
- [ ] 1b: a direct steer refused by a finalising lead returns `queued` within a second and the lead then resumes with it; a steer pending when the lead is stopped comes back to the sending client as a returned steer and the lead stays stopped.
- [ ] 1b: a chief `task resume` that becomes a follow-up of a direct call wakes the chief when the call ends; a harness retry inside a direct call doesn't; a direct call cut by a host restart resumes without waking the chief.
- [ ] 1b: `lead.message` without `direct` behaves as before (existing tests unchanged); refusals carry `lead_closed`, `running_elsewhere` or `lead_finishing`.
- [ ] 2: a lead resumed twice shows one timeline with three run markers, each naming who resumed it and with what.
- [ ] 2: the Touched column of a closed lead lists its PR with state, its commits and the files it edited across all runs; clicking a file opens it.
- [ ] 2: a question row, its dock and a home line each link to the lead's page and show its `asked`.
- [ ] 2: opening a done lead shows its brief, its own text and its tool calls folded per turn; a bash row opens to its output, an edit row to its diff, a specialist row to its steps; Brodie's messages are labelled his; an open question appears where it was asked and can be answered there.
- [ ] 2: opening a lead with thousands of parts fetches one window, and "Show earlier" fetches the next.
- [ ] 3: ⌘Enter from the thread or steer box reaches the lead and its reply shows in the thread; ⌘⇧Enter to a running lead interrupts its current step; Stop cancels the call; a returned steer comes back into the composer.
- [ ] 4: three leads open in tabs; ⌘2 switches, ⌘W closes a tab and the lead stays open; tabs come back after a GUI restart, including one for a lead closed last week.

**Context Files:**
- `internal/agent/lead_calls.go`: `MessageLead`, `steerLead`, `forwardToChief`; where `direct` goes.
- `internal/agent/lead_questions.go`: `sendToLead`, `leadSteersNotice`, `userAnswerNotice`, and the ask-answer prompt format (line ~249).
- `internal/agent/subagent_call.go`: `recordTaskCall`, `checkResumable`, `acquireOrFollowUp`, `finaliseOrTake`, `injectionSummary`; `internal/agent/subagent_lease.go`: `steer`, `recordDelivered`, hand-back.
- `internal/agent/lead_close.go` (`endWake`), `internal/agent/subagent_background.go` (`continueBackgroundCall`), `internal/restart/store.go`: how a call's end wakes the chief and what a restart carries.
- `internal/session/chief_leads.go` (`Unseen`, `UserCloseMessagePrefix`), `internal/db/sql/leads.sql` (`last_call_result`): report and unseen.
- `internal/message/injection.go`, `internal/message/message.go` (`ListNewest`): injection sources and kinds; windowing.
- `internal/agent/templates/lead.md`: the lead prompt rule.
- `internal/api/events.go`, `internal/workspace/apiserver/leads.go`, `methods.go`, `internal/workspace/apiconv/errors.go`: the `Lead` entity, `lead.message`, `lead.list`, `message.list`, wire reasons.
- `gui/AGENTS.md` § Showing a transcript; `gui/src/transcript.rs`, `focus.rs`, `readable.rs`, `leads.rs`, `ui/lead.rs`, `chat.rs`, `compose.rs`.
- `internal/workspace/apiserver/own_commits.go`, `lead_changes.go`, `changes.go`: a lead's own commits and changes, which `lead.artifacts` builds on.
- Topics hub `tooling/research_notes/2026-12-23 Linear UI notes.md`: Linear's issue page, inbox and agent sessions, 27 patterns with sources.
- `plans/completed/design-2026-12-20-gui-v1.md`: the GUI's slices and their reasons.
- Topics hub `tooling/reports/2026-12-23 Agent UI prior art.md` and `2026-12-23 GUI vs TUI gap list.md`: the evidence.
