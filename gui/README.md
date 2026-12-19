# Anvil GUI

A native window onto every running Anvil host, built on [Rune](https://github.com/anomalyco/rune). It sits beside the TUI: it finds each host's endpoint under Anvil's data dir, follows each one's event stream, and shows

- **the attention queue**: questions waiting for an answer, pending permissions and failed leads ("Needs you"), finished or unseen leads ("To review"), questions you answered that the lead hasn't read ("Waiting on lead"), and working leads;
- **the lead list**: every lead in one list, with its state, current tool and changes (repo, branch against base, PR state and checks);
- **a focus sheet** for the selected row, with **the decision dock** at its foot for a question or a permission.

It is built around one chief, as Anvil runs today, but assumes nothing about where it lives: entities merge across endpoints by key with `updated_at` (serve contract v1 §12), and each write goes to the endpoint that owns it, found per call.

## The decision dock

- A question with a proposal: **Accept** (`y`) sends the proposal, **Edit** (`e`) opens it in a field, **Write my own** (`a`) opens an empty one; in a field `⌘↵` sends and `esc` goes back to the proposal. Without a proposal the field is open. It calls `question.answer {id, text}` on the endpoint holding the question's chief.
- A permission: **Allow once** (`y`), **Deny** (`x`), and a follow-up field (`f`, Enter sends) that denies with the text as the reason, so the lead answers and asks again. It calls `permission.answer {id, decision[, reason]}` on the endpoint that published the prompt.
- Every send is held 5 seconds on the client with a toast; **Undo** (`z`) takes it back. While held or in flight the row leaves the queue; undo or a refusal brings it back, and a refusal's reason shows in the toast (`already_resolved: another client answered first`). After a send the cursor moves to the next item that needs you.
- `j`/`k` move through the queue, `n` jumps to the next item in Needs you. Letter keys act only while no field has focus.
- Calls run on a worker thread and their results come back down the update channel, so the window never waits on a socket. Started from a shell Anvil spawned, the GUI counts as an agent caller and its writes are refused (`forbidden`); start it from your own terminal.

## Running it

```sh
cargo run                                   # watches ~/.local/share/anvil (or $XDG_DATA_HOME/anvil)
ANVIL_GLOBAL_DATA=/path/to/data cargo run   # another data dir, such as a sandbox
cargo run -- --scene queue --snap out.png   # a fixture scene, headless (scenes: queue, lead, permission, failed,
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
- The chief pane, the review card, topic tabs, search, the cost popover and the light theme from the mockup.
- A question's follow-up field and follow-up thread.
- Transcripts, session scopes, closed leads (`lead.list {include_closed}`) and the question ledger.
- Starting hosts (`anvil hosts ensure`); the GUI only watches.
