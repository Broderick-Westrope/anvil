# Leads as Tabs Design Doc

**TL;DR:** In the GUI, a lead becomes a thread Brodie opens and talks to directly: its whole conversation, what he asked that started it, its questions in place, and a composer that steers it while it runs and resumes it when it doesn't. Open leads sit in tabs above the focus pane; the queue stays the triage list. The key decision is that a message Brodie sends a lead stays between him and the lead: the chief learns of it from notices on its next turn and is never woken by it.

**Problem:** The GUI is an attention queue over one chief. When a lead asks something or finishes, Brodie has to recall which lead it is, its context and what he asked for originally, and he can't see it in a thread (`notes.md` § T90 in the topics hub, 23 Dec). The lead sheet shows a working lead's last 200 tool calls as trace lines and a done or failed lead's report, never the lead's own words in between; and a message to a lead that isn't running goes to the chief as "About @handle: …", so discussing the work with the agent that holds its context means going through one that doesn't. The TUI can show a lead's full session; the GUI can't (gap list, `tooling/reports/2026-12-23 GUI vs TUI gap list.md`, rank 1).

**Goal:** From the GUI, Brodie can open any lead, see what he asked that started it, read everything it has said and done since its brief, answer its questions where they were asked, steer or interrupt it while it runs, and carry on a conversation with it after it stops, without the chief relaying or waking. Several leads stay open in tabs.

**Scope:**
- In, as four slices built and landed in order:
  1. **Server, with the minimal GUI use:** a lead's `asked` (what Brodie asked that led to it) on the contract and on the question card and queue row; `lead.message {direct}` that delivers to the lead whether or not it runs, and never to the chief; the lead prompt rule for direct messages; the GUI's Retry, Resume and steer box switched to `direct`.
  2. **The read-only thread:** a lead's whole conversation in the focus pane under its existing cards.
  3. **The composer:** send, interrupt and stop from the thread.
  4. **Tabs.**
- Out, each as its own later doc in this order (prior art report § What to borrow):
  1. Ordinary sessions in the GUI (list, open, start, talk): the thread built here is the session view they need.
  2. A side chat on a running lead (Xum `/side`, Claude Code `/btw`). Until then, "ask a lead while it works" is a steer phrased as a question.
  3. The chief on demand, which searches leads and sessions and then goes away. Brodie asked to keep the current chief working until he has tried this shape (`notes.md` § T90); nothing here changes the chief beyond the notices it reads.
  4. Grouping several leads per topic in the queue (reflection question 4) and search by original ask, PR or URL.
  5. A board: the prior art found none that helps beyond a list grouped by attention state, which the queue is (report row 13).

**Constraints:**
- A contract change and the GUI's use of it land in the same PR (`gui/AGENTS.md`). Migrations stay additive and idempotent; prompt changes update the orchestrator cassettes (`AGENTS.md` § Gotchas).
- The thread follows `gui/AGENTS.md` § Showing a transcript (the TUI's turn fold): it is not one row per tool call.
- `message.list` returns a whole session with full tool outputs. Slice 2 adds an additive `before`/`limit` window to it (newest first, cursor kept for the stream) so opening a long lead, or several in tabs, doesn't fetch everything.
- `tooling-gui-polish` is cleaning up `gui/` at the same time: each slice rebases onto `main` first, avoids files its open PRs touch, and lands before the next starts.
- Sends follow Brodie's 22 Dec call that a prompt sends on ⌘Enter, not Enter (topics `open.md` § Tonight). Every send to a lead keeps the 5s client-side hold with Undo.

**Design:**

```mermaid
sequenceDiagram
    participant B as Brodie (GUI)
    participant S as Host (serve)
    participant L as Lead
    participant C as Chief
    B->>S: lead.message {session_id, text, direct: true}
    alt lead running
        S->>L: steer (user-sourced injection) at next tool boundary, or interrupt
        Note over S,L: unread when the call ends: kept and resumed, never sent to the chief
    else lead stopped, failed, done or idle
        S->>L: resume its call with the text as a user-sourced injection
    end
    L-->>S: messages stream on session:<lead>
    S-->>B: thread updates live
    S-->>C: non-waking notices: "You messaged @x: …" once read, and its reply when the call ends
```

*Asked.* When the chief's `task` call starts a lead (`recordTaskCall`), the server walks the chief's branch back from the assistant message making the call to the nearest message Brodie wrote: a prompt, a queued prompt injected mid-run, or his answer to a chief ask (with the "About @chief (answer to ask q…)" prefix stripped). Harness prompts (after compaction), carried prompts after a restart and notices don't count. If the walk reaches the turn's start without one, the turn was a wake: the lead inherits the `asked` of the lead whose report woke the chief, marked "via @x"; when several reports came in one wake, the first in the notice. The `lead` entity gains `asked {kind, text, at, chief_message_id, via}`: `kind` is `prompt`, `answer` or `inherited`; `text` is the first 500 characters as he wrote them, attachments named, not inlined. It's recorded once at start in a new `leads` column and never changes. Leads from before this ships, or with nothing found, have none and show none. (`origin` is already `session.Subagent.Origin`, hence the name.)

*Direct messages.* `lead.message` gains `direct` (default false: without it, behaviour is unchanged for the chief and the TUI).
- Running lead: steer as today (`interrupt` as given), but with a sender that keeps an unread steer with the lead instead of forwarding it to the chief: if the call ends first, the server resumes the lead with it, as below. A steer sent while the lead's last step streams still reaches the lead.
- Lead not running: resume its call over the path that delivers Brodie's answers to a stopped lead (`sendToLead`, `resumeSubagent`, under the lead lease), with a new `resumeOptions.direct`. The text goes in as an injection with `Source: user`, as steers already do, so the lead and the GUI can tell Brodie's words from the chief's resume prompts. The call's end notice is `WakeNever`, unless the lead asked the chief something in that call, which wakes it as any `ask_chief` does.
- The chief hears through non-waking `ResultUpdate` notices: "- You messaged @x: <first line>" once the lead reads the message (on read, as `userAnswerNotice` does, so a returned message never shows), and the lead's reply when the call ends. It reads them on its next turn.
- Refusals map to wire reasons: closed (`lead_closed`), runs in another process (`wrong_host`), and the finishing wait's `IsError` response, which `MessageLead` checks as `AnswerLeadQuestion` does.
- `lead.md` gains one rule: a message from the user, not the chief, gets a conversational answer to him; give the usual report only when the work's state changed.

*Asked where the pain is.* The question card in the dock, the done and failed cards and the queue row's tooltip show "You asked: <first line of asked>" (with "via @x" when inherited), so the question card answers "what did I ask" without opening the thread.

*The thread* (slice 2). The focus pane for a lead shows, top to bottom: a header (handle, label, state, cost, PR chips, and "You asked:" in full, which scrolls the chief pane to `chief_message_id` on click); the existing decision, failure or review card, unchanged; then the conversation in turns per the transcript rule. The brief opens collapsed to its first lines. Tool rows show as `readable.rs` words them and open to input and output (bash output, file content, an edit's diff, images); a specialist call is one row that opens to its own session's steps. Brodie's messages (user-sourced injections and answers) show as his, with receipt state; the chief's resume prompts show as the chief's. Each `ask_chief` call shows its question in place with its state and, while open, the dock's Accept, Edit and Write my own. It shows for every lead state, done and closed included, and follows the lead's stream while selected.

*The composer* (slice 3). ⌘Enter sends with `direct: true`; while the lead runs that steers at the next tool boundary, and ⌘⇧Enter interrupts the current step instead; Stop cancels the running call (`subagent.cancel`). The placeholder says what will happen ("Steer @x at its next step", "Message @x; it picks up where it stopped").

*Tabs* (slice 4). A strip above the focus pane holds open leads. Selecting a queue row shows that lead in a preview tab, which the next selection replaces; Enter, a double-click or typing in its composer keeps it. ⌘1-9 switch, ⌘W closes a tab (never the lead), each tab shows the lead's state dot. Tabs persist per window across GUI restarts; a kept tab whose lead the GUI no longer has (closed outside home's window) is fetched by ID through `lead.list {session_ids}`, a filter over the existing `listLeadsIn`. Home and the chief pane work as today.

**Decisions:**
- Brodie's messages go to the lead, never through the chief: his T90 reasoning, and the prior art (Claude Projects: telling the coordinator "proceed" leaves the thread waiting; Factory: the agent asks you directly). Declined: forwarding finished leads through the chief as today, because the chief lacks the lead's context.
- The chief is told by non-waking notices and never woken by a direct exchange: Factory's lesson that direct talk needs a sync step, without the per-message chief wake that reusing the resume path as-is would cause (`endWake` returns `WakeFree` for a completed call). Declined: waking it per message (T43 noise), and telling it nothing (its asks and Today go stale).
- An unread direct steer stays with the lead: today's `steerSender{toChief: true}` would send Brodie's reply to a finishing lead to the chief, the most common timing for a reply.
- `direct` is a flag rather than a new default: the chief and the TUI rely on today's routing, and Brodie wants the current chief to keep working.
- `asked` is recorded at start by walking the chief's branch, not derived later or written by the chief: the branch can be compacted or edited, and a prompt-only fix (T86 option 1) relies on the chief remembering.
- A wake-started lead inherits the waking lead's `asked`: "started after @x reported" doesn't say what he asked, which is the pain.
- Tabs over a split grid: tabs are for working in and the list for triage (report row 1).
- The thread sits under the existing cards rather than replacing the sheet, so everything the sheet does keeps working.

**Your calls** (conservative default taken; each is reversible):
1. A direct exchange never wakes the chief, even when it changes the work's state (a PR opened); the chief reads the notices on its next turn. Alternative: wake it once when the lead's reply reports a state change.
2. Send is ⌘Enter and steers while the lead runs; ⌘⇧Enter interrupts. Alternative: Enter queues, as the chief pane does today.
3. "Ask while working" is a steer until the side chat ships. Alternative: build the side chat first.
4. No board.

**Risks and Tradeoffs:**
- The chief can act on stale knowledge between a direct exchange and its next turn (say, resuming a lead Brodie just redirected). A chief resume of a lead already running becomes a follow-up (`acquireOrFollowUp`), so nothing races; watch for chief replies that contradict a direct conversation.
- Two ways to reach a lead (the thread and the chief chat) can interleave. Accepted: the thread shows every message, labelled by sender.
- `asked` can name the wrong prompt when he sent several in one chief turn; it takes the nearest before the call, the one the chief most likely acted on.
- If he never opens tabs, slice 4 was the wrong call; the thread in the focus pane alone is the fallback.

**Success Criteria:**
- [ ] A lead started in a prompt's turn shows "You asked:" with that prompt's opening text on its question card, queue tooltip and thread header; one started after a queued prompt shows that prompt; one started in a wake turn shows the waking lead's text "via @x"; a lead from before the change shows none.
- [ ] ⌘Enter to a done lead resumes it in its own session; it answers conversationally; the chief's session gains "You messaged @x" and the reply as notices, and the chief does not run because of them.
- [ ] A direct steer sent while a lead's last step streams reaches the lead (it resumes with it), never the chief.
- [ ] `lead.message` without `direct` behaves as before (existing tests unchanged); Retry and Resume in the GUI go direct.
- [ ] Opening a done lead shows its brief, its own text and its tool calls folded per turn; a bash row opens to its output and an edit row to its diff; a specialist row opens to its steps; Brodie's messages are labelled his.
- [ ] An open question appears where the lead asked it and can be answered there.
- [ ] Opening a lead with thousands of parts fetches one window, and "Show earlier" fetches the next.
- [ ] ⌘⇧Enter to a running lead interrupts its current step; Stop cancels the call.
- [ ] Three leads open in tabs; ⌘2 switches, ⌘W closes a tab and the lead stays open; tabs come back after a GUI restart, including one for a lead closed last week.

**Context Files:**
- `internal/agent/lead_calls.go`: `MessageLead`, `steerLead`, `forwardToChief`; where `direct` goes.
- `internal/agent/lead_questions.go`: `answerQuestion`, `sendToLead`, `userAnswerNotice`, `leadSteersNotice`, `returnAnswers`: the resume-from-the-user path and the non-waking notices to reuse.
- `internal/agent/subagent_call.go`: `recordTaskCall` and `CreateLeadSubagent` (where `asked` is recorded), `checkResumable`, `finaliseLease` and `keepUnread` (the unread-steer path).
- `internal/agent/lead_close.go` (`endWake`) and `internal/agent/subagent_background.go`: how a call's end notice wakes the chief.
- `internal/agent/injected_messages.go`, `internal/message/injection.go`: queued prompts and user-sourced injections.
- `internal/agent/templates/lead.md`: the lead prompt rule.
- `internal/db/migrations/20261207120000_add_chief_and_leads.sql`, `internal/api/events.go`, `internal/workspace/apiserver/leads.go`, `internal/workspace/apiserver/methods.go`: the table, the `Lead` entity, `lead.message`, `lead.list`, `message.list`.
- `gui/AGENTS.md` § Showing a transcript; `gui/src/transcript.rs`, `focus.rs`, `readable.rs`, `leads.rs`, `ui/lead.rs`, `chat.rs`, `compose.rs`: today's sheet, stream, sends and the chief conversation to reuse.
- `plans/completed/design-2026-12-20-gui-v1.md`: the GUI's slices and their reasons.
- Topics hub `tooling/reports/2026-12-23 Agent UI prior art.md` and `2026-12-23 GUI vs TUI gap list.md`: the evidence.
