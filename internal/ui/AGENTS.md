# UI Development Instructions

## General guidelines

- Mutate children or state directly rather than sending a command to do it.
- Separate logic into its own files; don't nest models.
- Do IO and expensive work in a `tea.Cmd`, never in `Update`.
- Never change model state inside a command; return a message and update the state in the main `Update` loop.
- Prefer methods on the model over inline functions when writing a `tea.Cmd`.
- Manipulate strings that might hold ANSI codes with `github.com/charmbracelet/x/ansi`, never at byte level.
- Use the semantic colour fields in `styles.Styles`, never hardcoded colours.

## Components

- `UI` (`model/ui.go`) is the sole Bubble Tea model. New components expose imperative methods (returning a `tea.Cmd` when there are side effects) that `UI.Update` decides when to call, not `Update(tea.Msg)`.
- Chat items in `chat/` are simple renderers that cache their output and invalidate it when their data changes (see `cachedMessageItem` in `chat/messages.go`).
- `Chat` owns every item and `idInxMap` indexes its own slice; `list.List` holds only the items the turn fold leaves visible (`model/chat_fold.go`). `Chat.SetSelected`, `ScrollToIndex`, `Len` and `ItemAt` take indices into Chat's slice; only code inside `Chat` touches list indices, and every change to the visible set goes through `setVisible`, which keeps the view and selection by item identity.

## Feature routing

- Keep upstream (Crush) logic and state in `UI`; a fork feature lives in its own type behind the `feature` interface in `model/features.go`, so upstream's cases in `update`, `handleDialogMsg` and `handleKeyPressMsg` keep their Crush shape and cherry-picks still apply (`docs/adr/0003-ui-complexity.md`).
- A feature never holds `*UI`: it asks through `featureHost` (`model/feature_host.go`) and declares the narrow workspace interface it needs. Add a host method only when a second feature needs it or it's a `UI`-owned operation the others can't express, and document its side effects.
- Test a feature through its surface with a fake host, and its routing through `UI.Update`.
- Diagrams are the one feature wired into upstream-shaped code, because chat items are built in `UI` (compactions only add a `CompactionItem` case and `chat.HasInfoFooter` where `UI` already builds and updates assistant items); route new diagram wiring through the existing `m.graphics`, `m.diagrams` and `Chat` diagram methods rather than adding more.
- Queue controls (`model/queue_controls.go`) are the second: the queue is upstream's (the pill, `cancelAgent`, the composer's send), so `UI` calls `m.queue` from the send path (`submitInput`, `sendInput`), the quit and reload paths, the pills and `syncQueue`. Add queue behaviour to `queueControls` and keep new touch points in those places.
