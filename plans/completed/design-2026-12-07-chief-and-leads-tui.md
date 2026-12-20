# Chief and Leads TUI Design Doc

**TL;DR:** The chief window shows what needs the user without making him watch leads:
- state chips in the header;
- a pop-out Leads panel on ctrl+x, grouped by urgency;
- lead questions shown in full in the chief's chat, with a toast only when a question is actually left for him or a lead fails.

Inside a lead, the message composer becomes the main composer: an address line, a next-step/interrupt badge, multi-line input, and queued messages he can take back or delete. This sits on top of `plans/completed/design-2026-12-06-chief-and-leads.md`.

**Problem:** In the spike's first version, leads looked like any other subagent. The only overview was a sidebar section the user never opens, and what a lead was doing felt detached from the interface. The message box inside a subagent is a one-line input that looks unlike the main composer: no multi-line input, no visible delivery mode, and queued messages shown only as a count. (Background: topics hub `tooling/notes.md` § T43; mockups `tooling/mockups/orchestrator-ui/index.html`; spike branch `spike/main-session`.)

**Goal:** The chief's chat stays the user's home screen. At a glance he sees whether anything is left for him, failing, done or working. One key lists every lead, named by its topic phrase and grouped by urgency, and one more opens it. Messaging a lead feels like messaging the chief.

**Scope:**
- In:
  - Header chips.
  - The pop-out Leads panel.
  - Lead display states.
  - Event-driven refresh.
  - How questions and results show in the chief's chat, and the toasts.
  - Opening a lead and returning.
  - The subagent composer.
  - The two events this needs from the agent side (below), which the agent doc gains in its scope.
- Outside chief mode, four things change:
  - the subagent composer;
  - background subagent tracking, which moves from a 1-second poll per running call to the new call event plus a 30-second resync of running rows (below), so a call another process ends shows within 30 seconds rather than one;
  - the footer under any drill-in, which can grow;
  - prompt history (↑), which skips background job notices in every window (`internal/ui/model/history.go`), not only the chief's.
- Out, each to build once a need is seen:
  - the always-on rail (mockup 9);
  - tabs per lead (6);
  - full-screen boards (1, 2), the timeline (3), the triage inbox (4) and the standup digest (7), which can come later as a message the chief writes on request;
  - attachments in the subagent composer;
  - reordering queued messages;
  - mouse-wheel scrolling in the panel.

**Constraints:**
- Fork features follow `internal/ui/AGENTS.md`: own types behind the `feature` interface, IO in commands, semantic colours, and new host surfaces declared in `features.go`.
- No periodic database queries. Refresh on events, debounced.
- Widths from 80 columns up must work.

**Design:**

*Events from the agent side.* Added to the agent doc's scope, wired like `subagent-steers` in `app.go`, and published with `PublishMustDeliver`. That narrows the chance of a lost event a great deal, though a subscriber more than 50ms behind can still miss one and fix it only at the next trigger. `SessionBusyChanged` is published after `admission.mu` is released, so a slow UI can't stall admission.
- **`SubagentCallChanged{CallID, SessionID, ParentID, State}`**, published when a call row is created or ended, when it's marked interrupted at startup, and when a call's lease is released (which covers an end-of-call row write that failed).
- **`LeadQuestionChanged{QuestionID, LeadID, ChiefID, State}`**, published on every question state change, including an answer being sent or handed back.
- **`SessionBusyChanged{SessionID, Busy}`**, published by admission when a session's run starts or ends, for user turns, wakes and auto-compaction alike.

`backgroundTasksFeature` moves onto `SubagentCallChanged`:
- it keeps loading on the call's tool result, as today;
- it doesn't load on the create event, which fires before the child counts as running;
- the elapsed tick runs while any background item runs, so elapsed times keep moving.
- while any runs, it re-reads their rows every 30 seconds, since the events are in-process only and a call another process adopts as interrupted never reaches this window.

The UI also refreshes once on session load and whenever the panel opens.

*Lead display state.* Derived per lead, in this priority order:

| State | Condition |
|---|---|
| `needs you` | A question has no answer to it in flight, and is `proposed`, or is `open` with all of these true: the chief's session isn't busy, and either it has been delivered to the chief or its wake was held. That's a question left for the user: the chief asked him, or can't act (wake budget spent, Esc suppression, a draft, branch navigation or a paused queue). |
| `error` | The last call failed, and the user hasn't viewed the lead since. |
| `working` | A call is running. |
| `done` | The last call completed after the user last viewed the lead. |
| `interrupted` | The last call was interrupted by a quit or crash. |
| `idle` | Anything else. A cancelled lead is `idle`, with "cancelled" on its line. |

- An `open` question that doesn't meet the `needs you` test shows in the panel as "with chief". It gets no chip and no toast.
- **Answer in flight:** `question_answer` stores the answer and its send time on the question. A follow-up handed back unread clears both. That way a lead that's mid-Bash when the answer is sent doesn't light the chip. `question_answer` refuses a question that already has an answer in flight, with "already answered, waiting for the lead to read it".
- **Wake held:** when `RunWake` refuses a wake with a question pending, the agent side sets `wake_held_at` on that question and publishes `LeadQuestionChanged`. A question no turn has picked up still reaches the user.
- **The lead on screen counts as viewed,** whatever `viewed_at` says, so watching a lead fail or finish never toasts.
- Closed leads are hidden.
- **`viewed_at`** (a `leads.viewed_at` column) is written when the lead's drill-in opens, when it closes, and when the viewed lead's call ends. It's written only in the chief window.
- **One query:** `ChiefLeads(chiefSessionID)` returns every unclosed lead with its title, handle, state inputs, time in state, cost, current tool, and its open and proposed questions.

*Refresh.*
- **Triggers:**
  - `SubagentCallChanged` and `LeadQuestionChanged` for the chief's leads;
  - `SessionBusyChanged` for the chief;
  - session events for the chief's children;
  - message create and finish in those sessions, but not streaming updates.
- **Throttle:**
  - The first trigger schedules a load 250ms out, and later triggers only set a dirty flag.
  - One load runs at a time. When it finishes dirty, the next load runs no sooner than 250ms after the last.
  - A stream of events can then delay a refresh by at most one interval, never indefinitely.
- **Elapsed tick:** it runs while the panel is open, any lead is working, or any background item runs, and it updates age and elapsed text only, with no query.

*Header chips.*
- **Contents:** one chip per non-empty state, as glyph and count:
  - `? 2` in the warning colour;
  - `× 1` in the error colour;
  - `✓ 1` in the success colour;
  - `● 3` in the busy colour;
  - `! 1` muted.

  Idle isn't shown.
- **Placement:** in the header bar, left of the working-directory and context info.
- **Dropping when narrow:** while chips show, this drop order replaces the `minHeaderTitleWidth` reserve and the right-hand truncation of the details; a header with no chips, such as any outside the chief window, keeps the old layout:
  1. the sparkle;
  2. the title, down to nothing;
  3. the `ctrl+d` hint;
  4. chips one at a time, from the lowest priority (`!`, `●`, `✓`).

  `?` and `×` stay as long as anything does.
- **With the sidebar shown,** there's no header, so the chips are a fixed row under the sidebar's logo, outside its scrolling content. Both places that split the logo from the content (the scroll-state update and the draw) include the row, and so do the scroll and mouse offsets.
- **Wiring:** the chips come through a new header surface in `features.go`, with a workspace query that says whether this is the chief window. Non-chief windows show none.

*Leads panel.*
- **Opening:** ctrl+x, or "Leads" in the command palette, toggles the panel. The panel is a dialog, so while it's open it gets every key ahead of the subagent composer and its Esc handling.
  - Dialogs are drawn with the full screen, so the panel asks the host for the main-area rect when it draws and positions itself inside it.
  - While it's open, mouse events go to the panel, so the chat behind it doesn't scroll. That's accepted for a pop-out.
- **Placement:** anchored to the right edge of the main chat area, the layout rect left of any sidebar, between the header (if any) and the editor. It never covers the editor or the sidebar.
- **Width:** `min(44, main-area width/3)`, or the full main area when that's under 30 columns. That means a full-width panel when the main area is under about 90 columns.
- **Layout:** groups follow the state order, each with a muted header and count; empty groups are left out. Each lead shows:
  - its glyph and phrase title in bold;
  - a muted `handle · state for 4m · $1.20` line;
  - for `needs you`, its question wrapped to two lines, plus "+n more" or "chief proposes: …";
  - for an open question still with the chief, a muted "with chief: …" line;
  - for `working`, its current tool.

  The lead on screen is marked `›`.
- **Keys:**
  - ↑/↓, or j/k while the filter is empty, move.
  - Enter opens the selected lead.
  - ctrl+x closes, as does Esc; if a filter is set, Esc clears it first.
  - Typing filters by substring on title, handle and question, shown as one `/ text` line.
- **While open:** the panel refreshes in place and keeps its selection by session ID.
- **Rendering:** the focused row is rendered plain inside the selection style.
- **Sidebar:** the permanent sidebar has no Leads section.

*Chief chat.*
- **Notice format:** the agent side renders a question notice as `- Lead <handle> ("<title>"[, /<command>[, interactive]]) asks, question <id>:` followed by the indented body, as the agent doc defines it. The ID is the `lead_questions` ID, shown in short form.
- **Task cards in the chief window** are labelled "Lead", with the phrase title and the `/command` the lead was started on, if any. Resumes don't derive an agent type from the handle.
- **Rendering:** the notice item renders question entries expanded and result entries collapsed, per entry, not per item.
- **Toasts:**
  - Shown when a lead newly enters `needs you` or `error`, after the first refresh: `Needs you: <title> — <question first line>`, or `Stopped with an error: <title>`.
  - Changes within one debounced refresh coalesce into one toast, `3 leads need you`.
  - A question the chief settles while working never toasts.
- **Messaging a lead directly:** when a message the user sent from a lead's drill-in is delivered to the lead, the chief gets a non-waking notice, `You messaged <handle>: <first line>`. That keeps its picture of the lead current. Messages taken back, deleted or handed back unread send nothing.

*Opening a lead.*
- Enter in the panel clears any open drill-in (a host method on main, where the spike's `ClearDrillIns` doesn't exist yet), then drills into the lead.
- In a chief window the breadcrumb reads `Chief › <title>`, through a chief-only hook in `renderBreadcrumb`. Elsewhere it stays `Main > …`.
- Left returns, as today.

*Subagent composer.* The footer under every drilled-in subagent becomes:

```
 Message  lead  Fix HERDR env leak ────────────────────── ● running 4m12s · on Bash
    ◌ 1  also skip the windows path
    ◌ 2  (from chief) answer to q7
 →  your message here
::: second line
  ↳ arrives at its next step, after the current Bash call
 enter send • alt+i interrupt • ctrl+j newline • ↑ queued • tab chat • esc leave
```

- **Address line:** agent badge, title, then `● running <elapsed> · on <current tool>` or `○ stopped`.
- **Input:** the main composer's prompt and `:::` gutter styles, multi-line with ctrl+j, shift+enter or alt+enter, growing up to 5 lines.
- **Layout height:** the footer's height is computed in relayout and read from there at draw time. A pending count that changes between relayouts can't draw the chat at the wrong height. Relayout runs only when the computed height changes.
- **Mode badge:**
  - `→` next step (info colour) is the default.
  - alt+i (and ctrl+enter) cycles through the modes. The hint says what each will do.
  - `!` interrupt (warning colour) cuts off the running tool.
  - When the lead has open or proposed questions with no answer in flight, answer modes come first, one per question, newest first: `↩ answer q<id>` (success colour). The newest is the default. alt+i cycles through them, then `→`, then `!`.
    - An answer sends through `question_answer`, as if the chief had sent it, and the chief gets a non-waking `You answered q<id>` notice. So answering in the lead clears the chip and lets `lead_close` through.
    - The badge re-derives on each `LeadQuestionChanged`. If the question it targets is answered or dismissed while the user types, the badge falls back to `→` with the hint "q<id> was answered; this will go as a message". It never moves to a different question silently.
    - The user's own answer shows in the queued rows as "(your answer)", not "(from chief)".
  - Enter sends in the shown mode, then the badge returns to the default.
  - Today alt+i sends at once with interrupt. That changes for every subagent, and `docs/keybindings.md` changes with it.
- **Queued messages:** up to 3 rows plus "+n more". The user's own next-step messages are numbered.
  - **IDs:** each has an ID, which needs lease methods to list, remove and take back a pending human steer by ID. They fail softly with "already delivered".
  - **Read-only rows:** follow-ups from the chief, question answers among them, show muted with "(from chief)". That needs a lease list method that includes follow-ups.
  - **Selecting:**
    - ↑ on an empty input selects the newest of the user's rows.
    - ↑/↓ moves, and ↓ past the newest row returns to the input.
    - Delete or backspace removes the selected row.
    - Enter takes it back into the input. That's refused while the input has a draft, as the main queue does. A taken-back message goes to the end of the queue when re-sent.
    - Typing any other key deselects the row and types into the input.
  - **No reordering:** a steer lives only until the next step. No dialog either: the main queue dialog is built for prompts.
- **Keys while focused:** the composer lets ctrl+x through to the panel before handing keys to the textarea. Routing tests cover ctrl+x focused and unfocused.
- **Stopped:**
  - For a lead with an open question and no answer in flight, answer mode still works: Enter resumes the lead with the answer through `question_answer`.
  - Otherwise, for a lead, Enter sends the text to the chief as `About <handle>: <text>`, queued like any prompt to the chief, and the hint says so.
  - For other subagents, sending is refused with "Its parent resumes it".
- **Esc:**
  - The first press leaves the composer.
  - In a lead, cancelling takes a second Esc within the main chat's double-Esc window (`cancelTimerCmd`), after the hint "Esc again cancels this lead". The chief can also stop a lead.
  - Other subagents keep today's single press.
- **Way back:** in a chief window, the unfocused composer's help row ends with `← back`, the chat's key out of the drill-in, since Esc there leaves the composer or cancels. Esc on a stopped lead says "This lead isn't running. Go back with ← to cancel the chief's turn."

*Background calls in the UI.* In a chief window, every `task` call is followed as a background call, because the chief's `task` accepts only leads, and every lead start and resume runs in the background. Elsewhere, a call is followed when its input has `run_in_background`, as today. Neither costs a query. Resumes made by `question_answer` and `lead_close` aren't drawn as background tool items; the panel shows those leads' state.

**Decisions:**
- **A pop-out panel, not a permanent sidebar or a new screen:** the user doesn't open the sidebar, and he likes herdr's pop-out agent list.
- **Chips always on in the chief window:** mockup 11 was his pick for concise ambient state.
- **`needs you` means left for him, not asked:** every question starts `open`, and the chief settles most of them. Counting all open questions would ping him for each one and clear seconds later, as would counting one whose answer is still in flight. Declined: a separate "escalated" state set by the chief. The idle check covers both the chief asking him and the chief being unable to act, with no extra tool call to forget.
- **No auto-opening panel or rail:** "needs you" comes through the chat, a chip and a toast, so his screen doesn't change under him. Revisit if he misses questions with chips showing.
- **Grouped by urgency.** Declined:
  - tabs (6), which give leads the weight the chief is meant to absorb;
  - the timeline (3), which answers no question he has.
- **Events plus a throttle, not polling:** the spike polled every 2 seconds, and today's background tracking polls every second per call. Message updates stream at about 30 a second, hence the throttle and ignoring streaming updates. A pure debounce was declined because steady events can stall it. Must-deliver publishing narrows lost events; it doesn't remove them. The events are in-process only, so another process ending a call never reaches this window; a slow resync every 30 seconds runs while any lead is working or has an open or proposed question (whose state hangs on the chief's busy events, which can be dropped), and on background items' rows while any runs.
- **Answering inside the lead:** opening the lead from its question and typing the answer is the natural flow. A plain steer would leave the question open and the chip lit.
- **Queued messages in the composer, not the queue dialog:**
  - the dialog's park, pause, clear and send, and its "starts when closed" hold, don't fit messages that live until the next step;
  - the chief's answers must not be editable, because question state depends on them.
- **Interrupt only when armed:** an accidental interrupt cuts off a running tool, and the badge makes the mode visible before Enter. The cost is that alt+i no longer sends at once.
- **Esc twice to cancel a lead:** Esc also closes the panel and clears its filter, so one habitual press could kill a long-running lead.
- **Stopped lead forwards to the chief:** refusing would make the user retype the message to the chief, and the chief is who resumes leads.
- **Background detection from input, not the row:** reading the row would add a query for every foreground task result in every window.

**Risks and Tradeoffs:**
- **Unattended questions look the same as asked ones:** a question left for the user because the chief's wake budget ran out looks the same as one it asked him. The panel line is the same either way: the question is waiting on him.
- **Chief turns can flicker the state:** a long chief turn hides `needs you` until it ends. If it feels laggy, show `needs you` for questions older than a minute even while the chief works.
- **Chips only in the chief window:** in another window he only notices when he looks at the chief. herdr's pane state for the chief, from the agent doc, is the cross-window signal.
- **Panel width:** a narrow panel squeezes questions. If he keeps opening leads to read the question, widen it or show the selected lead's full question.
- **alt+i and Esc muscle memory:** both now take two steps. Keep them only if they feel better after a few days.

**Success Criteria:**
- [ ] **Chips, fit:** with one lead in each state and cwd `~/dev/topics`:
  - at 160 columns the header shows `? 1  × 1  ✓ 1  ● 1  ! 1`, in that order;
  - at 80 columns it shows at least `? 1  × 1` and stays within the width.
- [ ] **Chips, placement:** with the sidebar shown, the chips are a fixed row under the logo that doesn't scroll. A non-chief window shows none.
- [ ] **No toast for settled questions:**
  - A lead asks a question the chief answers within its turn. No `?` chip or toast appears, and the panel showed it as "with chief" in the meantime.
  - The chief answers a lead that is mid-way through a 60-second Bash call and ends its turn. No chip appears before the lead reads the answer.
- [ ] **Out of budget:** a lead whose question wakes are spent asks a question while the chief is idle (since 20 Dec questions have their own runaway bound of 30 per lead, so this takes a lead asking in a loop). A `?` chip, a toast and a NEEDS YOU row appear.
- [ ] **No double answer:**
  - After the chief answers q7 to a lead that's mid-Bash, the lead's composer offers no `↩ answer q7`.
  - If the chief answers the question while the user types an answer in the lead, the badge falls back to `→` with the hint.
- [ ] **Answer from the lead:** in a lead with an open question, the badge defaults to `↩ answer q<id>`. Enter marks the question answered once the lead reads it, and the chip clears.
- [ ] **Panel over a lead:** with the panel open over a lead whose composer is focused, two Esc presses close the panel, and the lead isn't cancelled.
- [ ] **Resumed leads:** a resumed lead (`task resume=<handle>` with no `subagent_type`) shows as a running background call in the chief window.
- [ ] **Left for the user:** a question the chief leaves for the user, ending its turn without answering, gives a `?` chip, a toast naming the lead and a NEEDS YOU row. Two of those in one refresh give one toast.
- [ ] **Panel:**
  - ctrl+x opens the panel inside the main area, never over the editor or sidebar, grouped as above;
  - the selected row's highlight spans the row;
  - Enter opens the lead with breadcrumb `Chief › <title>`, and Left returns.
- [ ] **Keys in the composer:** ctrl+x opens the panel from a drilled-in lead whether its composer is focused or not.
- [ ] **Refresh:**
  - With the panel open, a lead whose call ends moves to DONE within a second, and the selection holds.
  - While four leads stream, the UI runs at most 4 `ChiefLeads` queries a second, and a lead whose call ends still shows DONE within a second.
  - With nothing changing, it runs none.
- [ ] **Done, unseen:** a lead that completes while the user is in the chief shows `done`. After he opens and leaves it, it shows `idle`, and that survives a restart. A lead he watched finish shows `idle`.
- [ ] **Composer:**
  - the address line shows elapsed time and current tool;
  - ctrl+j adds a line;
  - With no open question, alt+i takes the badge from `→` to `!` and shows the cut-off hint. Enter sends with interrupt, and the badge returns to `→`.
- [ ] **Queued messages:**
  - Two messages sent to a busy subagent show as two numbered rows. ↑ selects one, Delete removes it before delivery, and Enter on the other takes it back into the input.
  - A chief follow-up shows as a read-only "(from chief)" row.
- [ ] **Stopped lead:** Enter in a stopped lead's composer queues `About <handle>: <text>` to the chief.
- [ ] **Esc:** one Esc outside a lead's composer shows the hint and doesn't cancel. Two within 2 seconds cancel it.
- [ ] **Background tracking:** a lead started without `run_in_background` in its input shows as a running background call and updates when it ends. With no background calls running, background tracking runs no queries.

**Context Files:**
- `plans/completed/design-2026-12-06-chief-and-leads.md`: the agent side, its lead and question data, and the events this doc adds to it.
- `internal/ui/AGENTS.md`, `docs/adr/0003-ui-complexity.md`: feature routing.
- `internal/ui/model/features.go`, `feature_host.go`: feature surfaces and host methods.
- `internal/ui/model/header.go`, `sidebar.go`, `ui.go`: `drawHeader`, `renderBreadcrumb`, the drill-in handler, `activeChatArea`, key dispatch order and compact layout.
- `internal/ui/model/subagent_steer.go`: today's subagent composer.
- `internal/agent/subagent_lease.go`: pending follow-ups and steers.
- `internal/ui/model/background_tasks.go`, `internal/ui/chat/tools.go`: background-call tracking and agent tool items.
- `internal/ui/chat/job_event.go`: notice rendering.
- `internal/app/app.go`: event brokers and subscription.
- `internal/session/subagent.go`: call-row writes that gain an event.
- `internal/message/message.go`: the 33ms update debounce.
- Spike `spike/main-session`: `internal/ui/model/spike_orchestrators.go`, `internal/ui/dialog/spike_orchestrators.go`, `subagent_steer.go`.
- Mockups `~/dev/topics/tooling/mockups/orchestrator-ui/index.html`, cards 5, 11, S1 and S2.
