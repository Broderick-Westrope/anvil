# Anvil GUI

A native window onto every running Anvil host, built on [Rune](https://github.com/anomalyco/rune). It sits beside the TUI: it finds each host's endpoint under Anvil's data dir, follows each one's event stream, and lays it out as the accepted blend mock (topics hub, `tooling/mockups/gui-poc-2026-12-16/visual/blend.html`; deliberate cuts are in `PRUNE.md` beside it):

- **the top bar** over the queue: the wordmark, which is also the window's titlebar band (on macOS it starts clear of the traffic lights), and **cost today** on the right (`$14.12 today`), which opens a breakdown: the chief's own cost, each lead dearest first, and the total. It reads `usage.summary` from local midnight on one host (the chief's when it can) once the hosts settle, every minute and when the popover opens, and shows nothing until the first answer. The gap before it is kept for search.
- **the attention queue**, in the mock's sections: **Needs you** (always shown: unanswered questions, pending permissions, failed leads; an answered question leaves, and its lead shows as any other), **To review** (done leads, with a glyph for their PR state), **Working** (working and idle leads, by when they started) and **Stopped** (interrupted leads). Each lead shows once: while it has a question or permission in the queue, that row stands for it. Only prompts from the chief's work show: a permission whose session, or the session tree it belongs to, is a chief or a lead. An ordinary Anvil window's prompts stay with that window. Oldest first; ages read `<1m`, `52m`, `1h14`. The first row is selected when nothing is.
- **a focus sheet** for the selected row: the question with the lead's message rendered as Markdown and the chief's proposal, the permission's exact command, or the lead (below), with **the decision dock** at its foot.
- **the chief pane** on the right (`\`, the rail, or the header's panel button toggle it; open or closed is remembered across launches): the chief's conversation, Brodie's prompts on a tinted band and the chief's replies as serif Markdown streaming in as they arrive (repainted at most 30 times a second), with pulsing dots while it works and nothing streams. It draws the last 40 messages (older ones: "Earlier messages in the TUI"). Only Brodie's own prompts and the chief's reply text show: notices the harness puts in front of the model (`job_event`), injections, workflow prompts, tool calls and markers stay out, and a lead's forwarded message (`About handle: …`) shows as a quote. The composer sends with Enter (`turn.submit`, not held; Shift+Enter is a newline, `esc` leaves it); the prompt shows at once, and one sent while the chief works shows as "Queued …" until the chief's queue lets it go. `c` opens the pane with the selected item attached as a chip (handle, kind, snippet); the prompt then starts `About @handle (kind): snippet`, shown as a quote on the message. While the pane is open, or a lead's sheet needs steer receipts, the GUI follows the chief's session scope; only the open pane reads messages, the branch the session's leaf ends (`message.branch_path`), again when the leaf moves to a message it hasn't seen, and retrying a failed read after 2s, 5s, 15s, then every minute.
- **the Chief handled fold** at the foot of the queue: today's questions the chief answered or dismissed itself (`question.list {chief_session_id, since, limit: 200}` asked from two days before midnight, kept when resolved today), read once the hosts answer, again after a question changes (at most every 10s while open, every minute while closed) and every minute while open. A refused read shows its reason. Its rows (question, `→` the answer) join `j`/`k` while open; selecting one opens a read-only "Handled by the chief" sheet.

The window title reads `(N) anvil` while N items need you. The foot of the queue speaks only when something is wrong: no hosts running, or a host whose stream is lost or refused.

The fonts are the mock's, bundled in `assets/fonts/` under the SIL Open Font Licence (Newsreader, Instrument Sans, JetBrains Mono; the licences are beside them).

It is built around one chief, as Anvil runs today, but assumes nothing about where it lives: entities merge across endpoints by key with `updated_at` (serve contract v1 §12), and each write goes to the endpoint that owns it, found per call.

## The decision dock

- A question with a proposal: **Accept** (`y`) sends the proposal, **Edit** (`e`) opens it in a field, **Write my own** (`a`) opens an empty one; in a field `⌘↵` sends and `esc` goes back to the proposal. Without a proposal the field is open. It calls `question.answer {id, text}` on the endpoint holding the question's chief.
- A permission: **Allow once** (`y`), **Deny** (`x`), and a follow-up field (`f`, Enter sends) that denies with the text as the reason, so the lead answers and asks again. It calls `permission.answer {id, decision[, reason]}` on the endpoint that published the prompt.
- Every send is held 5 seconds on the client with a toast over the sheet whose bar drains as the hold runs out; **Undo** (`z`) takes back the newest send still held, and the toast stays up while any is. While held or in flight the row leaves the queue; undo or a refusal brings it back, and a refusal's reason shows in a second toast below (`already_resolved: another client answered first`). When the hold ends the send goes to whichever endpoint holds its target then; if the target was answered elsewhere or its host stopped, nothing is sent and a toast says so. A held key repeats only `j`/`k` and the arrows. After a send the cursor moves to the next item that needs you.
- A failed lead: its failure (what its last call returned, the first line as the headline), then **Close** (`x`, `lead.close`; `leads::CLOSE_FAILED` flips it back to Stop), **Steer** (`a`, opens a steer box; Enter sends, `esc` closes it) and **Retry** (`y`, sends "Retry").
- A working or idle lead: **Specialists** (one pill per task call it made, done, running or idle; Details lists each one's latest step), **Trace** (its last 8 tool calls: time, who made it, the tool and what it touched) and **Steer**: a box whose Enter sends `lead.message {session_id, text, interrupt: false}`, which reaches the lead at its next tool boundary. Each steer gets a receipt: queued once the server takes it, delivered once a newer copy of the lead's call no longer lists it in `pending_steers` (or, since that list is only republished every second, once three seconds pass with no copy listing it while the lead works), and "returned to the chief" when the call ends with it still waiting. A working lead's dock has **Stop the lead** (`x`, `subagent.cancel`; "isn't running here" when there was nothing to cancel). Once a lead's selection has held for 0.4s, the GUI reads its messages (`message.list`) and then follows its session scope and its chief's from that list's cursor, one lead at a time; moving away closes the stream at once.
- A stopped lead: "Stopped. Nothing runs until you resume.", a shut steer box, and **Resume** (`r`, sends "Resume"; the chief resumes a lead that isn't running).
- A done lead: its changes, **Request changes** (`r`, a feedback box; `⌘↵` sends it as a `lead.message`, `esc` closes it) and **Accept and record** (`y`, `lead.close`), or **Close** when every change's PR is merged. A refusal (`lead_running`, `lead_open_questions`, `running_elsewhere`) shows the server's message.
- Lead sends are held with Undo like answers and go to the endpoint holding the lead's chief. Each assumes the lead's state when sent (Retry a failed lead, Resume a stopped one, feedback and close a done one, a steer a working, idle or failed one, a stop a working one); if the lead has moved on when the hold ends, nothing is sent and a toast says "@x changed". A message the chief took instead of the lead (Retry, Resume and feedback usually are) toasts "Sent to the chief about @x". A retry, feedback or a close moves the lead on, so its row leaves the queue until its state changes (at most 10 minutes); a steer, stop or resume stays on it. Selecting a lead marked unseen marks it viewed (`lead.mark_viewed`) once, after the selection holds and while the window has focus.
- `\` toggles the chief pane, `c` discusses the selected item with the chief.
- `j`/`k` (or the arrow keys) move through the queue, `n` jumps to the next item in Needs you. Letter keys act only while no field has focus.
- Each call runs on a short-lived thread of its own and its result comes back down the update channel, so the window never waits on a socket. Started from a shell Anvil spawned, the GUI counts as an agent caller and its writes are refused (`forbidden`); start it from your own terminal.

## Running it

```sh
cargo run                                   # watches ~/.local/share/anvil (or $XDG_DATA_HOME/anvil)
ANVIL_GLOBAL_DATA=/path/to/data cargo run   # another data dir, such as a sandbox
cargo run -- --scene queue --snap out.png   # a fixture scene, headless (scenes: queue, lead, permission, failed, failed-steer, working, stopped, done, done-feedback, cost, chief, chief-discuss, handled,
                                            # question-edit, permission-followup, answer-held, empty)
ANVIL_GLOBAL_DATA=... cargo run -- --settle --snap live.png   # live hosts, headless, once every host has sent a snapshot
```

A host counts as alive while it holds its lock (`run/host-<key>.lock`, or `locks/chief.lock` for the chief host), as `anvil hosts` judges it. Older `--listen` windows count while their socket accepts.

## Installing it (macOS)

```sh
task install-gui    # from the repo root
```

This makes a release build and installs it as `~/Applications/Anvil.app` (bundle id `io.github.broderick-westrope.anvil`), so Spotlight and Raycast find it as "Anvil". It takes a few minutes on a cold build, so plain `task install` (the Go binary) doesn't run it; run it again whenever you want a newer GUI. If the app is running, the install quits it and relaunches the new build; otherwise it doesn't open it.

The bundle comes from Rune's own installer, `scripts/mac-app` in the pinned Rune checkout: an ad hoc signed `.app` with a generated `Info.plist`, swapped in atomically and rolled back if the new build doesn't reach Rune's readiness signal. The script then registers it with Launch Services and Spotlight. Signing and the bundle are what `rune-notify` needs to post notifications on macOS.

An app opened from the Dock, Spotlight or Raycast doesn't see your shell's environment, only launchd's (`HOME`, `USER`, `PATH=/usr/bin:/bin:/usr/sbin:/sbin`). The default data dir works from that; if you point Anvil elsewhere with `ANVIL_GLOBAL_DATA` or `XDG_DATA_HOME` in a shell rc, the app won't see it unless you also `launchctl setenv` it.

The icon is the mockup's anvil mark: `gui/macos/make-icon.sh` draws it (`icon.swift`) and rewrites `gui/macos/icon.icns`.

## Not in this slice

- Steer Queue and Option-Enter, Discard, a stop reason, the Goal and "What the lead tried" sections (decided against for v1), and follow-ups on failed leads (they wait for a thread view).
- The review card, search and the light theme from the mockup; the chief's session title (the header reads "Chief"); queueing a chief message on purpose (Option-Enter).
- A question's follow-up field and follow-up thread.
- Whole transcripts and a specialist's own steps (only the lead's tool calls show), closed leads (`lead.list {include_closed}`) and the question ledger.
- Starting hosts (`anvil hosts ensure`); the GUI only watches.
