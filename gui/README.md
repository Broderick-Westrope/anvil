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

## Not in this slice

- Any write: answering questions, permissions, steering or messaging leads, closing them, `lead.mark_viewed`. Rows only select.
- The decision dock, the chief pane, topic tabs, search, the cost popover and the light theme from the mockup.
- Transcripts, session scopes, closed leads (`lead.list {include_closed}`) and the question ledger.
- Starting hosts (`anvil hosts ensure`); the GUI only watches.

