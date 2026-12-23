# Leads as Tabs Design Doc

**TL;DR:** In the GUI, a lead becomes a thread Brodie opens and talks to directly: its whole conversation with tool rows he can open, what he asked that started it, its questions in place, and a composer that steers it while it runs and resumes it when it doesn't. Open leads sit in tabs above the focus pane; the queue stays the triage list. The key decision is that a message to a lead goes to the lead, not through the chief, and the chief is told afterwards.

**Problem:** The GUI is an attention queue over one chief. When a lead asks something or finishes, Brodie has to recall which lead it is, its context and what he asked for originally, and he can't see it in a thread (`notes.md` § T90 in the topics hub, 23 Dec). The lead sheet shows only the last 200 tool calls as trace lines, never the lead's own words, and a message to a lead that isn't running goes to the chief as "About @handle: …", so discussing work with the agent that holds its context means going through one that doesn't. The TUI can show a lead's full session; the GUI can't (gap list, `tooling/reports/2026-12-23 GUI vs TUI gap list.md`, rank 1).

**Goal:** From the GUI, Brodie can open any lead, read everything it has said and done since its brief with the message that started it at the top, open any tool call's output or diff, answer its questions where they were asked, steer or interrupt it while it runs, and pick a conversation back up with it after it stops, without the chief relaying. Several leads stay open in tabs at once.

**Scope:**
- In: a lead's origin on the contract (the message that started the chief turn which started it); `lead.message` delivering straight to a lead that isn't running; the GUI's lead thread view (transcript, tool rows with drill-in, specialists folded, questions inline, composer with steer, interrupt and stop); lead tabs.
- Out, each as its own later doc in this order (prior art report § What to borrow):
  1. Ordinary sessions in the GUI (list, open, start, talk): the thread view built here is the session view they need, so they follow it.
  2. A side chat on a running lead (Xum `/side`, Claude Code `/btw`: a frozen read-only copy of its context). Until then, "ask a lead while it works" is a steer phrased as a question, which the lead answers at its next tool boundary.
  3. The chief on demand: a chief Brodie summons to search leads and sessions, then dismisses. Brodie asked to keep the current chief working until he has tried this shape (`notes.md` § T90), so nothing here changes the chief beyond telling it about direct messages.
  4. Several leads per topic grouped by topic in the queue (reflection question 4), and search by original ask, PR or URL.
  5. A board. The prior art found no board that helps beyond a list grouped by attention state, which the queue already is (report row 13); none is planned.

**Constraints:**
- `gui/` is a client of the serve contract; a contract change and the GUI's use of it land in the same PR (`gui/AGENTS.md`). Migrations stay additive and idempotent (`AGENTS.md` § Gotchas).
- `message.list` returns a whole session, and a long lead has thousands of parts: the GUI draws a bounded window from the newest end with "Show earlier", and a stream keeps it live as the lead sheet's focus already does.
- Another lead (`tooling-gui-polish`) is cleaning up `gui/` at the same time; each slice rebases onto `main` first and lands before the next starts.
- Sends follow Brodie's 22 Dec call that a prompt sends on ⌘Enter, not Enter (topics `open.md` § Tonight).
- The 5s client-side hold with Undo applies to every send to a lead, as it does today.

**Design:**

```mermaid
sequenceDiagram
    participant B as Brodie (GUI)
    participant S as Host (serve)
    participant L as Lead
    participant C as Chief
    B->>S: lead.message {session_id, text, direct: true}
    alt lead running
        S->>L: steer at next tool boundary (or interrupt)
    else lead stopped, done or idle
        S->>L: resume its call with text as the next prompt
        S-->>C: note: "Brodie messaged @handle directly: <first line>"
    end
    L-->>S: messages stream on session:<lead>
    S-->>B: thread updates live
    L-->>C: report when the resumed call ends (as today)
```

*Origin.* When the chief starts a lead, the server records what started the chief's current turn: Brodie's prompt, his answer to a chief ask, or a wake (a lead's report or a job's end, naming that lead or job). The `lead` entity gains `origin {kind, text, at, from}`: `kind` is `prompt`, `answer` or `wake`; `text` is the first 500 characters of that message as he wrote it (quotes and attachments named, not inlined); `from` names the lead or question for `wake` and `answer`. Leads started before this ships have no origin and show none. A lead resumed later keeps its first origin.

*Direct messages.* `lead.message` gains `direct`. With `direct: true` and the lead running, it steers exactly as today (`interrupt` as given). With `direct: true` and the lead not running (stopped, failed, done, idle), the server resumes the lead's call with the text as its next prompt over the same path that already delivers Brodie's answer to a stopped lead (`answerQuestion` → `sendToLead`, the `task` resume path, under the same lead lease rules); it then adds a non-waking `ResultUpdate` notice to the chief, as `userAnswerNotice` and `leadSteersNotice` already do ("- You messaged @handle: <first line>"), so the chief's picture stays current when it next wakes, and the lead's report wakes the chief as any lead result does. A closed lead refuses with `lead_closed` as today. Without `direct`, behaviour is unchanged, so the chief, the TUI and the current Retry and Resume keep working.

*The lead thread.* Opening a lead shows, top to bottom:
1. A header: handle, label, state, cost, PR chips (as the review card's), and "From your message:" with the origin text, or "Started after @x reported" for a wake; clicking it scrolls the chief pane to that message.
2. The existing decision or review card when the lead has an open question, failed or is done, unchanged, so nothing the current sheet does is lost.
3. The conversation, oldest at the top: the brief (collapsed to its first lines, expandable), the lead's text as Markdown, each tool call as one row in the words `readable.rs` already uses, with an age; a click opens the call's input and output (bash output, file content, a unified diff for edits, images), and specialist calls fold into one row each that opens to the specialist's own steps. Brodie's steers and answers show as his messages, with their receipt state. Each `ask_chief` call shows the question in place with its state and, while open, the same Accept, Edit and Write my own as the dock.
4. A composer at the foot. ⌘Enter sends with `direct: true`; while the lead runs that steers at the next tool boundary, and ⌘⇧Enter interrupts the current step instead; a Stop button cancels the running call (`subagent.cancel`). The placeholder says which will happen ("Steer @x at its next step", "Message @x (resumes it)").

*Tabs.* A strip above the focus pane holds open leads. Selecting a queue row shows that lead in a preview tab, which the next selection replaces; Enter, a double-click or typing in its composer keeps it, so a lead he is discussing stays open. ⌘1-9 switch tabs, ⌘W closes a tab (never the lead), and a tab shows the lead's state dot. Tabs persist across GUI restarts per window; a closed lead's tab stays until he closes it. Home and the chief pane work as today.

**Decisions:**
- Messages go to the lead, not the chief: Brodie's T90 reasoning, and the prior art (Claude Projects: telling the coordinator "proceed" leaves the thread waiting; Factory: the agent asks you directly). Declined: forwarding through the chief as today, because the chief lacks the lead's context, which is the pain.
- The chief is told after, by a notice that doesn't wake it: Factory's lesson that direct talk needs a sync step, without the noise Brodie complained about in T43. Declined: waking the chief on each direct message (noise), and telling it nothing (its asks and Today go stale).
- `direct` is a new flag rather than a change to `lead.message`'s default: the chief and the TUI rely on today's routing, and Brodie wants the current chief to keep working.
- Origin is recorded at start, not derived later from the chief's history: the chief's branch can be compacted or edited, and a wake turn's prompt isn't his. Declined: asking the chief to restate the ask in the brief (prompt-only, unreliable, and the 20 Dec T86 option 1 already tried by hand).
- Tabs over a split grid: prior art uses tabs for working in and the list for triage (report row 1); a grid is for watching, which the queue covers.
- The thread sits under the existing cards instead of replacing the sheet: everything the sheet does keeps working, and the trace becomes the conversation's tool rows rather than a second view.

**Your calls** (conservative default taken; each is reversible):
1. Direct messages resume a stopped or done lead without the chief, and the chief only gets a non-waking note. Alternative: keep routing finished leads through the chief.
2. Send is ⌘Enter, steer by default while running, ⌘⇧Enter interrupts. Alternative: Enter queues as the chief pane does today.
3. "Ask while working" is a steer until the side chat ships. Alternative: build the side chat first.
4. No board.

**Risks and Tradeoffs:**
- A resumed lead's report wakes the chief, which may then act on work Brodie is already discussing with the lead. Watch the first week for chief replies that duplicate or contradict a direct conversation; the fix would be a prompt line on the note.
- Long leads make the thread heavy; the bounded window and folding specialists keep it drawable, at the cost of a "Show earlier" click.
- Two ways to reach a lead (thread composer and chief chat) can interleave. Accepted: the thread shows every message whoever sent it.
- If Brodie stops using the queue once tabs exist, the queue's attention grouping still drives notifications and the dot, so nothing is lost; if he never opens tabs, this was the wrong call, and the sheet alone (with the conversation) is the fallback.

**Success Criteria:**
- [ ] A lead started from a prompt shows "From your message:" with that prompt's opening text; one started in a wake turn names the lead or job that woke the chief; a lead from before the change shows no origin.
- [ ] Opening a lead shows its brief, its own text and every tool call since, live while it runs; a bash row opens to its output and an edit row to its diff.
- [ ] A specialist call is one row that opens to the specialist's steps.
- [ ] An open question appears where the lead asked it and can be answered there; the answer reaches the lead, not the chief.
- [ ] ⌘Enter to a running lead is delivered at its next tool boundary; ⌘⇧Enter interrupts the current step; Stop cancels the call.
- [ ] ⌘Enter to a done lead resumes it in its own session; the chief's session gains a note and the chief doesn't run until the lead's report arrives.
- [ ] `lead.message` without `direct` behaves exactly as before (existing tests unchanged).
- [ ] Three leads open in tabs; ⌘2 switches, ⌘W closes a tab and the lead stays open; tabs come back after a GUI restart.

**Context Files:**
- `internal/agent/lead_calls.go`: `MessageLead`, `steerLead` and `forwardToChief`, where `direct` goes.
- `internal/agent/lead_questions.go`: `answerQuestion`, `sendToLead`, `userAnswerNotice` and `leadSteersNotice`, the existing resume-from-the-user path and non-waking chief notices that direct messages reuse.
- `internal/agent/subagent_call.go`: where a lead is created (`CreateLeadSubagent`), where origin is recorded, and how the chief's resume works.
- `internal/db/migrations/20261207120000_add_chief_and_leads.sql`: the `leads` table the origin joins.
- `internal/api/events.go`: the `Lead` entity.
- `internal/workspace/apiserver/leads.go`: `lead.message`.
- `gui/src/transcript.rs`, `gui/src/focus.rs`, `gui/src/readable.rs`, `gui/src/leads.rs`, `gui/src/ui/lead.rs`: today's lead sheet, its stream and sends.
- `gui/src/chat.rs`, `gui/src/compose.rs`: the chief conversation and composer to reuse.
- `internal/ui/model/chat.go` (TUI `AgentDrillIn`): what the TUI shows of a lead.
- `plans/completed/design-2026-12-20-gui-v1.md`: the GUI's slices and their reasons.
- Topics hub `tooling/reports/2026-12-23 Agent UI prior art.md` and `2026-12-23 GUI vs TUI gap list.md`: the evidence.
