# Anvil GUI

A native window onto every running Anvil host, built on [Rune](https://github.com/anomalyco/rune). It sits beside the TUI: it finds each host's endpoint under Anvil's data dir, follows each one's event stream, and lays it out as the accepted blend mock (topics hub, `tooling/mockups/gui-poc-2026-12-16/visual/blend.html`; deliberate cuts are in `PRUNE.md` beside it):

- **the top bar** over the queue: the wordmark, which is also the window's titlebar band (on macOS it starts clear of the traffic lights), and **cost today** on the right (`$14.12 today`), which opens a breakdown: the chief's own cost, each lead dearest first, and the total. It reads `usage.summary` from local midnight on one host (the chief's when it can) once the hosts settle, every minute and when the popover opens, and shows nothing until the first answer. The gap before it is kept for search.
- **the attention queue**, in the mock's sections: **Needs you** (always shown: unanswered questions, pending permissions, failed leads; an answered question leaves, and its lead shows as any other), **To review** (done leads, with a glyph for their PR state), **Working** (working and idle leads, by when they started) and **Stopped** (interrupted leads). Each lead shows once: while it has a question or permission in the queue, that row stands for it. Only prompts from the chief's work show: a permission whose session, or the session tree it belongs to, is a chief or a lead. An ordinary Anvil window's prompts stay with that window. Oldest first; ages read `<1m`, `52m`, `1h14`. The first row is selected when nothing is.
- **a focus sheet** for the selected row: the question with the lead's message rendered as Markdown and the chief's proposal, the permission's exact command, or the lead's state, with **the decision dock** at its foot for a question or a permission.
- **the chief rail**: the chief pane, collapsed. It opens nothing yet; `\` is kept for it.

The window title reads `(N) anvil` while N items need you. The foot of the queue speaks only when something is wrong: no hosts running, or a host whose stream is lost or refused.

The fonts are the mock's, bundled in `assets/fonts/` under the SIL Open Font Licence (Newsreader, Instrument Sans, JetBrains Mono; the licences are beside them).

It is built around one chief, as Anvil runs today, but assumes nothing about where it lives: entities merge across endpoints by key with `updated_at` (serve contract v1 §12), and each write goes to the endpoint that owns it, found per call.

## The decision dock

- A question with a proposal: **Accept** (`y`) sends the proposal, **Edit** (`e`) opens it in a field, **Write my own** (`a`) opens an empty one; in a field `⌘↵` sends and `esc` goes back to the proposal. Without a proposal the field is open. It calls `question.answer {id, text}` on the endpoint holding the question's chief.
- A permission: **Allow once** (`y`), **Deny** (`x`), and a follow-up field (`f`, Enter sends) that denies with the text as the reason, so the lead answers and asks again. It calls `permission.answer {id, decision[, reason]}` on the endpoint that published the prompt.
- Every send is held 5 seconds on the client with a toast over the sheet whose bar drains as the hold runs out; **Undo** (`z`) takes back the newest send still held, and the toast stays up while any is. While held or in flight the row leaves the queue; undo or a refusal brings it back, and a refusal's reason shows in a second toast below (`already_resolved: another client answered first`). When the hold ends the send goes to whichever endpoint holds its target then; if the target was answered elsewhere or its host stopped, nothing is sent and a toast says so. A held key repeats only `j`/`k` and the arrows. After a send the cursor moves to the next item that needs you.
- `j`/`k` (or the arrow keys) move through the queue, `n` jumps to the next item in Needs you. Letter keys act only while no field has focus.
- Each call runs on a short-lived thread of its own and its result comes back down the update channel, so the window never waits on a socket. Started from a shell Anvil spawned, the GUI counts as an agent caller and its writes are refused (`forbidden`); start it from your own terminal.

## Running it

```sh
cargo run                                   # watches ~/.local/share/anvil (or $XDG_DATA_HOME/anvil)
ANVIL_GLOBAL_DATA=/path/to/data cargo run   # another data dir, such as a sandbox
cargo run -- --scene queue --snap out.png   # a fixture scene, headless (scenes: queue, lead, permission, failed, working, stopped, cost,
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

- Steering, messaging or closing leads, `lead.mark_viewed`, and any dock for failed or finished leads.
- The chief pane (the rail is inert), the review card, search, the "Chief handled" fold and the light theme from the mockup.
- A question's follow-up field and follow-up thread.
- Transcripts, session scopes, closed leads (`lead.list {include_closed}`) and the question ledger.
- Starting hosts (`anvil hosts ensure`); the GUI only watches.
