# GUI v1: acting from the GUI (20 Dec 2026)

The read-only slice in `gui/` (anvil#236) shows the attention queue, the lead list and a focus sheet. v1 lets Brodie act from it, in five slices, one PR each. The design reference is the accepted blend mock (topics hub, `tooling/mockups/gui-poc-2026-12-16/visual/blend.html`); where this doc and the mock differ, this doc says why.

## One chief

v1 is built around one chief, which is how Anvil works today (Brodie, 20 Dec). Nothing in v1 builds per-topic chief structure, and nothing walls it off:

- Entities still merge by key across every endpoint (contract v1 §12), since a single chief still means several hosts: the chief host plus one per directory.
- Lead and question writes go to the endpoint whose `chief_session_ids` holds the lead's `chief_session_id`, found per call, not to a remembered "the chief" endpoint.
- What only existed for several chiefs goes: the lead list's chief headers, the topic (the chief's directory) on queue rows and "under <chief>" in the lead sheet. With one chief they repeat the same word on every row.
- Future work, not v1: the global snapshot and lead publisher read `ws.ChiefSessionID()`, so a host holding several chiefs sends only the first's leads.

## Writes

- Every write is a `POST /v1/call/{method}` to one endpoint, made on a worker thread; its result comes back down the update channel with the waker, like stream news. The UI thread never blocks on a socket.
- A send that the lead will act on is held 5 seconds on the client before the call goes out, with a toast and Undo (`z`), as the mock's undo (the 17 Dec comparison moved undo client-side). While held or in flight the item leaves the queue; Undo or a refusal puts it back, and a refusal's reason shows in the toast (`already_resolved: another client answered first`).
- After an action the cursor moves to the next item that needs Brodie, else the row after it.
- The GUI must not run as an agent caller: launched from an Anvil shell it is refused writes (`forbidden`), as designed. Hand tests start it from a terminal that Anvil didn't spawn.

## Slice 1: the decision dock

Server:
- A permission prompt carries `created_at`, Unix ms when it was shown, so its row has an age and sorts with the rest of Needs you.
- `permission.resolved` carries the key `permission:<request_id>` when a person's prompt ended, so clients drop it by key like any other entity.
- No question list in the global snapshot: open and proposed questions, answers sent but not yet read included, come nested in each lead, every change is a `lead_question.changed` with key `question:<id>`, and `question.list` covers the chief-handled ledger. A second list would repeat them (the chief and Brodie agreed, 20 Dec).

GUI, as the mock's dock at the foot of the focus sheet:
- Question with a proposal: Accept (`y`) sends the proposal, Edit (`e`) opens it in a field, Write my own (`a`) opens an empty one, `⌘↵` sends the field, `esc` goes back. Without a proposal the field is open. Calls `question.answer {id, text}`.
- Permission: Allow once (`y`), Deny (`x`), and a follow-up field (`f`) that denies with the text as the reason, so the lead answers and asks again. Calls `permission.answer {id, decision}` on the endpoint that published the prompt.
- Keys: `j`/`k` move through the queue, `n` jumps to the next item that needs Brodie.
- Not in v1: the follow-up field on questions and the follow-up thread. Without the thread a question's follow-up is the same call as Write my own, so it would be a duplicate; it comes back with a thread view if one is wanted.

## Slice 2: steer, close and mark viewed

Server: a lead carries `result`, what its latest call returned once it completed or failed (its report, or why it failed), capped at 16 KiB and without the `subagent_id` line meant for the chief. Slice 4 renders a done lead's report from the same field.

GUI, as the mock's sheets, with these differences, each because the server has no call to match (chief, 20 Dec):
- Working lead: Specialists (its task calls) and Trace (its last 8 tool calls), read from the lead's own session (`message.list`, then a stream of `session:<lead>` and `session:<chief>` while it's selected, after 0.4s on it). A steer field: Enter steers at the lead's next tool boundary (`lead.message {interrupt: false}`); the mock's Queue button and Option-Enter are dropped, since a running lead's call is one turn with no next-turn queue. Receipts go queued, then delivered once the lead's call stops listing the steer, or returned to the chief if the call ends first. Stop (`x`) cancels it (`subagent.cancel`). No Goal section: the lead would have to report it.
- Failed lead: the headline and "The failure" from `result`, then Retry (`y`), Steer (`a`) and Close (`x`, `lead.close`). The mock's Stop has nothing to cancel on a lead that isn't running, and "What the lead tried" would have to be reported.
- Stopped lead: a banner without a reason, and Resume (`r`).
- Retry and Resume send "Retry" and "Resume" through `lead.message`, which reaches the chief as "About @handle" for a lead that isn't running, and the chief resumes it; the contract has no `lead.resume`.
- Done lead: Accept and record (`y`, `lead.close`; "Close" when every PR is merged) and Request changes (`r`, `lead.message`). No Discard: it would be `lead.close` under another name.
- Opening an unseen lead marks it viewed (`lead.mark_viewed`) after 0.4s on it, while the window has focus.
- A held lead send is dropped at its due time if the lead's state no longer matches what it assumed.

## Slice 3: the chief pane

No server change. Chief titles aren't sent: the mock's header reads "Chief", and the title was only needed by the per-chief lead headers, now gone (future work if per-topic chiefs come).

GUI, as the mock's chief pane, `\` toggling it against the rail: the chief's branch (`message.branch_path` from its leaf), then a `session:<chief>` stream, showing only Brodie's prompts (sans, on the band) and the chief's replies (serif Markdown, streamed by offset), the last 40 drawn. The composer sends `turn.submit`. Differences from the mock (chief, 20 Dec): Enter sends, and while the chief works the prompt queues server-side and shows as "Queued"; the mock's "Enter steers" needs T60's send-now, out of v1, so ⌥Enter is unbound. `c` attaches the selected item as a quote. The Chief handled fold at the queue's foot lists today's questions the chief answered or dismissed (`question.list`), with a read-only sheet.

## Home

Brodie's ask (20 Dec): somewhere to rest when he isn't looking at anything, so after time away he can tell what he has seen. The design is the mock's (topics hub, `tooling/mockups/gui-poc-2026-12-16/visual/HOME.md`).

Server (on the same branch): a lead's `unseen` counts every activity after `viewed_at` (its call ending, not a user stop or close; its latest question; a chief close), with `last_activity_at` and `closed_by`; `lead.list` takes `closed_since`; `lead.mark_viewed` works on a closed lead and republishes it.

GUI, as the mock: nothing is selected on launch and the focus pane is home, "Since you last looked", the leads the chief closed itself that are unseen or closed since the last coming back, newest first, with a read-only sheet each; "Nothing new" otherwise. `esc`, the wordmark and empty queue space go home; from home `j`/`k` start at the first and last row. A lead counts as seen after a second on screen while Brodie is present (focused, input in the last 10 minutes), restarting on selection, coming back and new activity, paused under the cost popover; this replaces slice 2's 0.4s dwell, which marked leads seen while he was away. The row dot follows `unseen`, the selected row too while he isn't present. Focusing after 3 minutes away drops the selection to home unless the sheet holds a draft, and swallows the focusing click within 300ms. Differences from the mock, each with its reason:
- A question's or permission's row takes its lead's dot, and its sheet marks the lead seen: the server now counts a question as activity, and that row stands for the lead.
- A screen lock, sleep and a switched-out session each count as away, and whichever of focus, unlock or wake ends the away period can be coming back: on macOS a locked or sleeping Mac often leaves the window key, which the mock couldn't simulate. Away and idle run on the wall clock, since Rune's window clock stops during sleep.
- Home reads closes from a day before midnight; the mock had no window. Only lines in view count as seen. The closed sheet has no changes: the server drops a closed lead's changes.
- Brodie's own action on a lead marks it viewed when its held send goes out, so acting within the second never leaves a dot.
- The closed sheet shows cost but no token count: the contract has no tokens.
- Overlays pause seen: the cost popover here, and the palette and keys overlay since slice 5. A notification click selects its item even through a coming back (slice 5), the home spec's exception.
- The swallowed click is a flag every press handler checks (`ui::guard`), set by a window-wide press observer and, when the press came before the focus, by the focus hook. The observer goes by Rune's `press_activation` when the platform says whether the press activated the window (so a click after Cmd-Tab isn't swallowed), and by the 300ms timer otherwise. On macOS the window becomes key before AppKit hands it the activating mouse-down (Rune's `press_activation` and winit's `acceptsFirstMouse:` record the click that way), so the observer case is the usual one; both orders are tested headless.

## Slice 4: reviews and PR state

GUI: a done lead's sheet becomes the mock's review card: one row per change with PR state as icon and word (open, draft, merged, closed, local, `↑N` unpushed), checks, and files with counts; Review in Revu (`D`, `vscode://broderick-westrope.revu/focus?path=<worktree>`), open the PR (`o`). Server gaps are found while building it.

Built (20 Dec) as the mock's `viewDone`, `chgHtml` and `barDone`, with no server change: the lead's `result` as the report (Markdown through `rune-kit`, Mermaid through its `mermaid` feature), one group per change (open for one, shut for several; a click on a header opens or shuts and selects it), the dock's Request changes, Review in Revu and Accept and record, and the feedback box's Revu placeholder, since Revu's "Send Review to Anvil" exists. Differences from the mock, each with its reason:
- Checks read "checks passing", "failing" or "running", not `3/4 checks`: the server sends one aggregate. Cheap to add if wanted: `gh pr view --json statusCheckRollup` already returns each check, so the server could count them.
- No "uncommitted" mark per file: the server counts uncommitted files per change only. Also cheap: the `git status --porcelain` it already runs names them.
- No gh stack layers, revisions, revision notes or the Revu comment block: the server has no stack grouping or revision count, and Revu's comments go to the lead, not to the GUI.
- The selected change's Revu button is tinted while there are several: the mock marks the selected change nowhere, so `D` and `o` would act on an invisible choice. The PR link and Revu button also select their change.
- Opening Revu first opens the worktree in VS Code (`open -b com.microsoft.VSCode -- <worktree>`), waits 1.5s for its window, then opens the link, on a thread, as `revu open` does with `code`: Revu's URI handler drops a link unless a window already holds that folder, `open` returns before the window exists, and Rune's `open_url` takes only `http:`, `https:` and `mailto:` links. It works on macOS only; elsewhere it says so. The PR opens through `open_url_then`, and only over `https`.
- The diagram has no Rendered/Mermaid source switch or caption, code blocks no language and copy header, and code isn't coloured: `rune-kit` draws neither header, and its `syntax` feature stays off.
- A `gh` error shows as a muted line under its change, not in error colour: it says why the PR is unknown, not that anything failed.
- The queue's PR glyphs keep their colour on hover and say their state and number as a tooltip, as the mock's `.gh` and `rowGlyph` do.

## Slice 5: the palette, the keys overlay and notifications

No server change. Built (20 Dec) as the mock's `openPalette`, `palItems`, `palKey`, `palRun`, `openHelp` and `notifyLead`, with these differences, each with its reason:
- The palette's commands are the mock's `CMDS` the GUI can do, plus Go home, Review in Revu and Show keys, each listed only while it does something (Open the PR and Review in Revu on a done lead with a change, Discuss with something selected, Undo while a send is held, cost once it's known). No "Enable desktop notifications": the first notification asks macOS for permission.
- No `⌥↵` queue, and the footer says only `↵ run`: steer has no next-turn queue (slice 2). `@handle text` steers only a failed, working or idle lead, as the sheet's steer box does; any other lead's entry opens it instead.
- A plain query lists handle matches first, then label matches, then fuzzy ones, each in queue order: the mock's unranked subsequence match put `@anvil-serve-sse` above `@vera-lint` for "vera".
- Undo of a palette steer selects the lead and puts the text back in its steer box, so an undone steer isn't lost.
- The keys overlay lists the keys the window handles, checked by a test against `State::key`: `f` is only a permission's follow-up (questions have none, slice 1), `x` closes a failed lead (`CLOSE_FAILED`), `r` is request changes or resume.
- The top bar's search drops its `⌘K` hint (keeping it in the tooltip) when the queue column is under 336pt: with the traffic lights clearing the wordmark, the mock's bar is 13pt wider than the 316pt column at 1440pt.
- Notifications post through `rune-notify`, which macOS shows only for the bundled, signed app (`task install-gui`, bundle id `io.github.broderick-westrope.anvil`, read from the bundle; nothing to register). One per item each time it begins needing Brodie (a question's or permission's `created_at`, a failure's `state_since`, so a lead that fails again notifies again), from a grow-only set seeded at the first settle (or after 10s, if a host never sends its snapshot), so nothing at launch, a host leaving and coming back, or a snapshot swap notifies; only while Brodie isn't present (home's rule); a row his own held send hid and an undo brought back isn't new. Permission is asked at launch from the bundled app, so macOS asks while he's looking. A notification whose item leaves Needs you is taken back out of Notification Center. A click brings the window forward and selects the item if it still needs him; a coming back in the next 5s keeps that selection instead of dropping to home, whichever of the click and the focus arrives first.
- An undo while another row is selected and holds a draft keeps that selection and draft; the undone send's dock (a palette steer's text, say) waits for its row to be selected. Before, undo always reselected the send's row with its dock, dropping the other draft.
- The palette and the keys overlay pause seen like the cost popover.

## Checks

Each slice: model tests for every derived view and action, headless runtime tests that click and type through the dock, `--snap` scenes for each new state checked by eye, a `--tree` check, Go tests for each server change, the mutation check, a review pass, a hand test against a sandbox host (`ANVIL_GLOBAL_DATA`), then CI green and a squash merge.
