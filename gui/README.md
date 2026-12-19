# Anvil GUI

A native, read-only window onto every running Anvil host, built on [Rune](https://github.com/anomalyco/rune). It sits beside the TUI: it finds each host's endpoint under Anvil's data dir, follows each one's event stream, and shows

- **the attention queue**: questions waiting for an answer, pending permissions and failed leads ("Needs you"), finished or unseen leads ("To review"), questions you answered that the lead hasn't read ("Waiting on lead"), and working leads;
- **the lead list**: every lead grouped under its own chief, with its state, current tool and changes (repo, branch against base, PR state and checks);
- **a focus sheet** for the selected row.

It assumes nothing about chief topology: any endpoint can hold chiefs (`chief_session_ids`), entities merge across endpoints by key with `updated_at` (serve contract v1 §12), and leads group by their own `chief_session_id`.

## Running it

```sh
cargo run                                   # watches ~/.local/share/anvil (or $XDG_DATA_HOME/anvil)
ANVIL_GLOBAL_DATA=/path/to/data cargo run   # another data dir, such as a sandbox
cargo run -- --scene queue --snap out.png   # a fixture scene, headless (scenes: queue, lead, permission, failed, empty)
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

- Any write: answering questions, permissions, steering or messaging leads, closing them, `lead.mark_viewed`. Rows only select.
- The decision dock, the chief pane, topic tabs, search, the cost popover and the light theme from the mockup.
- Transcripts, session scopes, closed leads (`lead.list {include_closed}`) and the question ledger.
- Starting hosts (`anvil hosts ensure`); the GUI only watches.
