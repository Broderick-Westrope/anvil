# Terminal Status and Resume

Outside a [Herdr](../herdr/) pane, the interactive Anvil TUI tells its
terminal what it is doing and how to reopen it, using two open terminal
protocols:

- [Program Status](https://www.superlogical.com/rex/docs/build/program-status)
  (OSC 7501): idle, working, done or blocked.
- [Program Resume](https://www.superlogical.com/rex/docs/build/program-resume)
  (OSC 7577): the command that reopens the window after the terminal
  restarts.

[Rex](https://www.superlogical.com/rex) reads both. Other terminals ignore
the sequences. There is nothing to configure in Anvil. `anvil run` never
reports.

## What Anvil Reports

- **Status**, as program `anvil`, titled with the displayed session title:
  - `blocked` (kind `permission`) while a permission prompt is pending,
    with the tool's name.
  - `working` while a run is going.
  - `done` once a run finishes, until the next run or a switch to another
    session. The terminal decides when to stop showing it, usually once
    you return to the window.
  - `idle` otherwise.
- **Resume command**, once a session exists: `anvil --session <id>
  --there`, or `anvil --chief` in the chief window. It is updated when you
  switch sessions and cleared when you start an empty one.

Quitting Anvil yourself clears both, so the terminal neither flags the
window nor reopens it. When the terminal closes or restarts with Anvil
still running, both are kept, so the terminal can bring the window back.

## Resuming in Rex

Rex only reopens commands you trust. Add rules for Anvil to
`~/.config/rex/init.lua`:

```lua
rex.set("resume.trust.anvil-session", {
  command = { "anvil", "--session", rex.match.uuid },
  flags = { ["--there"] = "keep" },
})
rex.set("resume.trust.anvil-chief", {
  command = { "anvil", "--chief" },
})
```

Then run `rex config check` and `rex config reload`. Until then Rex lists
Anvil's records as untrusted (`untrusted_reason: no_rule`).

- The command names `anvil`, not a path, so Rex finds it on your shell's
  `PATH` and an upgrade that moves the binary still resumes.
- Flags such as `--data-dir` or `--yolo` aren't carried, as in the resume
  hint Anvil prints on exit.

## The Resume Token

Rex gives each terminal a token in `OSC7577_TOKEN`, and a report counts
only if it proves it knows the token. Anvil removes the token from its
environment at startup, so its tool shells, MCP servers, language servers
and hosts never see it and can't register commands of their own. Only an
Anvil that replaces the window, such as `/reload-instance` or the session
picker, gets it back.
