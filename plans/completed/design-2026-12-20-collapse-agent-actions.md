# Collapse Agent Actions Design Doc

**TL;DR:** In every chat view, everything in a turn before its latest text segment (tool calls, specialist calls, intermediate narration, hook results) folds into one summary line under that text, such as `14 tools · 2 agents · 3 hooks · 1m40s`; Enter, space or a click expands it in place. Hooks lose their own lines and become a marker on the tool row, with a new `"skipped": true` output field so a hook that bowed out shows differently from one that acted.

**Problem:** A finished turn puts every tool call, specialist row and hook line between the user's message and the reply. Brodie reads the reply and only occasionally the actions, so in the chief, in leads and in ordinary sessions he scrolls past a wall of rows to find the answer. Hook lines repeat on every matching tool call (wrap-guard matches everything), and a hook that exited early because it didn't apply (wrap-guard without `HUB_WRAP`) looks the same as one that checked the call and allowed it.

**Goal:** A finished turn reads as the user's message, the reply and one line saying what it took. Action detail is one keypress away, streams live while a turn works, and folds away once text arrives. Hooks are visible on the rows they ran for, with executed and skipped told apart, and their full result is in the tool's drill-in. One key or setting shows everything expanded for debugging.

**Scope:**
- In: the TUI chat list (top-level sessions and drill-in child chats alike, so chief, leads, specialists and ordinary sessions all fold); the hook marker on tool rows and the hook section of the tool drill-in; the `skipped` field in the hook output envelope, `HookInfo`, `docs/hooks/README.md` and the builtin `anvil-hooks` skill; a `tui.expand_actions` option with a key and a command palette entry; wrap-guard in claude-essentials emitting `skipped` (separate PR in dotagents, landed after the Anvil PR); guidance for the Rune GUI in tooling's T82 notes and `gui/AGENTS.md`.
- Out: GUI code (another lead owns `gui/`); how the chief's steer and resume `task` calls render (the steer-rendering lead's PR, which this builds on: those rows are `task` items and fold like any other agent row); nested tool calls inside agent rows (already hidden, only counted); hook events other than PreToolUse (none exist); persisting a turn's expanded state across reloads (nobody has asked for it).

**Constraints:**
- Code starts only after the steer-rendering PR merges to `main`, and builds on it.
- The Anvil PR (envelope field, `HookInfo`, TUI) lands and is installed before the wrap-guard PR, so the guard never emits a field Anvil ignores. The field is additive: hooks that don't emit it behave as today, and old Anvil builds ignore it (unknown fields already parse to nothing), so the order is about the marker showing correctly, not about breaking anything.
- `HookInfo` gains fields additively; stored tool results from older sessions decode with them empty and show as executed, as they were.
- The UI layering in `internal/ui/AGENTS.md` holds: the fold is a feature behind the `feature` interface or lives in `Chat`, not new branches in upstream-shaped `UI.Update` cases; state changes happen in `Update`, never in a `tea.Cmd`.
- Every chat item keeps its ID and stays findable (`idInxMap`, `SetResult`, `UpdateNestedToolIDs` and spinner code look items up by ID), so folding hides items rather than deleting them. `list.List` can't hide an item in place: an empty render still counts as one line, and about a dozen methods add the item gap unconditionally. So `Chat` owns the full item slice and the ID map, and hands the list only the visible items with `SetItems` (which keeps render caches for items that stay, `retainCacheFor`); `SpliceItems` and `RemoveItem` drop caches and aren't used for folding. `SetItems` keeps positions as indices and resets the line offset, so every change to the visible set goes through one `Chat` method that records the top item and its line offset, the selected item and the summary's screen row by identity, calls `SetItems`, and maps them back (falling back to the summary or the nearest visible item when the old one is now hidden) through a new clamping `list.SetScrollPosition(idx, line)`.
- Tests follow the chat package's style: `ansi.Strip(item.Render(w))` with `require.Contains`/`NotContains`, and model tests through `newTestUI()`; the mutation check passes.

**Design:**

*Turns and the fold.* A turn is one agent run, decided by message type first. A human-authored user message (`MessageTypeMessage`, a workflow turn, a branch summary) always starts a turn and is never folded. An injected user-role item (`job_event` notices, carried missed results, `subagent_injection` steers and resumes, which `turn.prepareStep` adds between steps, including the first) joins the current turn when the nearest preceding message that isn't a tool result (at the item level: the message owning the previous item, a tool row counting as its assistant message) is user-role or an assistant message that finished with `tool_use`; otherwise (after `end_turn`, `canceled`, `error`, other terminal reasons, or a message with no Finish part, which counts as terminal) it starts a turn, as a wake-started run does. So the chief's mid-run lead notices don't split a run, a notice delivered on a run's first step folds into that run, and a human message after a run that a stop condition ended on `tool_use` (loop detection, a restart drain) still starts a new turn. Within a turn, the **reply** is the latest assistant text segment: the last assistant message with non-empty text, including its diagram segments (`<id>#n`). Compaction messages (`MessageTypeCompaction`, assistant-role with summary text) and branch summaries are never the reply. The **folded set** is every item in the turn before the reply: tool rows, agent rows, injected notices, assistant messages that came earlier (their text and their "Thought for" line). Items after the reply stay visible: tools the reply's own message called, a notice that arrived after it, a trailing error, a hook halt, tools still running after a cancel. A turn with no text yet folds nothing.

```mermaid
stateDiagram-v2
    [*] --> Streaming: user message
    Streaming --> Streaming: tool or agent rows arrive (shown live)
    Streaming --> Folded: a text segment starts streaming
    Folded --> Folded: rows after the text arrive (shown live)
    Folded --> Folded: a newer text segment starts (fold grows to everything before it)
    Folded --> Expanded: Enter, space or click on the summary line
    Expanded --> Folded: Enter, space or click again
    Folded --> [*]: turn ends
    Expanded --> [*]: turn ends
```

The same rule gives the in-progress behaviour: when a step starts streaming text, everything earlier in the turn folds into the line under that text, and the step's own tool calls stream below it as now. If a later step streams new text, the earlier text joins the fold and the line moves under the new text. A turn that ends with tools but no text (cancelled, errored, halted, or a model that ended silently after tools) keeps whatever came after its latest text visible, which is what Brodie needs to see when something went wrong. (Since the quiet-wakes change, a wake that ends on `end_turn` with no text, no message from a person and no compaction folds whole instead; see the Turn Fold glossary entry.)

*The summary line.* One summary item per turn, owned by `Chat`, sits directly after the reply's last segment, before any rows the reply's own message called; it moves when a newer text segment becomes the reply. It reads `▸ 14 tools · 2 agents · 3 hooks · 1m40s`, with `▾` when expanded. Parts with a zero count are left out. Tools counts folded non-agent tool rows; agents counts `task` and `agentic_fetch` rows (steer and resume calls included); hooks counts executed hook runs on those rows, each hook once per call even when a retarget ran it twice (skipped runs show only as markers; hooks that ran on a specialist's own tool calls aren't counted). The duration runs from the turn's first item to the latest finish, so it isn't reset by mid-run notices, and ticks while the turn runs. Failed tools and blocked calls get their own parts in the error style, `· 2 failed`, `· 1 blocked`; a call a hook denied counts only as blocked. Counts can change after `end_turn` (a background `task` row finishes later), so the item is never frozen: it bumps its version whenever its counts, duration or state change. When the turn finished with `end_turn` and nothing visible sits between the summary and the model footer, they share one line (`◇ Opus via Anthropic in 1m40s · 14 tools · 2 agents · 3 hooks ▸`), so a finished turn gains no line; otherwise (a hook halt after the reply, say) they stay two lines. A turn with nothing folded shows no summary and the footer as today. The summary is focusable and clickable only when it has a fold, so j/k don't gain a stop on every turn; Enter, space and a click toggle it, through its own route into `Chat` since the item-local `toggleExpanded` can't reach the turn's fold state. Space reaches `Chat.Expand` before page-down, and Enter is unbound in chat focus (the editor's Enter sends), so neither clashes.

*Expanding.* An expanded turn shows its folded items in their original place, chronologically between the user message and the reply, rendered exactly as today apart from hook lines. The summary line keeps its screen row: `Chat` records the row before expanding or collapsing and restores it after (`Chat.toggleExpanded` today keeps the top of the view, which would push the line down). If that would leave the whole expanded block above the view (a reply taller than the screen), it scrolls the first folded item to the top instead, so expanding always shows something. Each turn remembers its expanded state in memory for the life of that chat view (a drill-in chat rebuilt later starts folded); a turn the user expanded with Enter, space or a click stays expanded as the fold grows. Folding never takes rows from under a reader: when the view isn't following the bottom and a row about to fold is on screen, that turn is auto-expanded instead. Auto-expansion is temporary and tracked apart from the user's choice: the turn folds again once the view follows the bottom again, or once the turn has ended and its rows are off screen. Navigation that selects a hidden item (branch jumps through `SetSelected`, the tree and branch dialogs) expands its turn first, the same temporary way. When the view follows the bottom it keeps following. A mouse selection or copy across a folded turn covers only what's visible.

*Hook markers.* Hook results no longer get lines above the tool header in the chat. A tool row whose call ran hooks ends with a marker per outcome: `▣` for executed, `□` for skipped, each followed by a count when more than one hook had that outcome. An executed marker is in the error style when a hook denied or halted, and the warning style when a hook rewrote the input. Shape, not colour alone, separates executed from skipped. A hook that failed (timed out, abandoned, or exited with a code other than 0, 2 or 49) shows the executed marker in the warning style. Hooks whose matcher doesn't match the tool still produce nothing. Hook metadata joins the tool result when the call finishes, so a running tool has no marker yet. The tool drill-in keeps its full hook section, one line per hook with name, matcher and outcome (OK, Denied, Halted, Rewrote input, Skipped, Failed with its exit code, Timed out), followed by the hook's output: its reason and its context.

*The skipped signal.* A hook that exits 0 and prints `{"skipped": true}` tells Anvil it didn't apply to this call. Anvil records the run as skipped (`HookInfo.Skipped`) and treats it as no opinion. If the same output also sets `decision`, `halt`, `context` or `updated_input`, those win and the run counts as executed, with a warning logged: a guard that mistakenly says both skip and deny must still deny. Exit codes 2 and 49 are unchanged, and a skip is never inferred from empty output, since a silent hook that checked the call and found nothing to say is an executed hook. `skipped` is read whether the rest of the output is in Anvil's shape or Claude Code's `hookSpecificOutput` shape (today `parseStdout` returns early for the latter). Claude Code doesn't define the field, so the docs say to emit it only from hooks that run under Anvil; wrap-guard is one. `HookInfo` also gains `Context` (the context that hook returned, since today only the aggregate is kept) and `Error` (why a hook failed: the exit code, a timeout or an abandon, which today is only logged), so the drill-in can show each hook's own result. The envelope `version` stays 1, since the field is optional and older readers ignore it.

*Showing everything.* `tui.expand_actions` (default false) turns the fold off: every turn renders fully expanded, hook markers included. `A` in chat focus and a command palette entry ("Toggle action detail") flip it and persist it like the compact-mode toggle, invalidating render caches so existing turns re-render at once.

*Rune GUI.* The same rules go to the GUI as guidance only: tooling's `notes.md` § T82 and, since it fits as a short section, `gui/AGENTS.md`: fold by the latest text segment, one summary line with counts and failures, hook markers with executed and skipped shapes, full hook detail in the tool drill-in, and the expand-all setting. Nothing in the serve contract changes beyond the additive `HookInfo` fields, which reach the GUI inside tool result metadata it already decodes leniently.

**Decisions:**
- Fold intermediate narration with the tools (chief, for Brodie, 20 Dec, q4). Declined: keeping intermediate text visible with one summary line per run of tools, because most of today's clutter would stay. Watch for a model that writes substance mid-turn and ends with "Done"; if it shows up, fix it in the prompts (which already tell agents to open the final reply with what changed), not in the fold.
- Fold everything before the *latest* text segment, recomputed as text arrives. Declined: folding only when the turn finishes, because Brodie wants actions out of the way as soon as the reply starts; folding at `end_turn` only, because a turn that fails after its text would hide the failure.
- Expand in place, above the reply, with the summary line anchored. Declined: rendering expanded items below the summary line, because it breaks chronological order and would need the items re-parented, losing selection and drill-in on them.
- `Chat` keeps every item and passes the list only the visible ones. Declined: replacing folded items with a container item, because item lookups by ID (results, spinners, nested tool IDs) would break; rendering hidden items at zero height, because `list.List` counts an empty render as a line and adds the gap in about a dozen places, and teaching it to skip items would touch all of its scroll arithmetic.
- Turns split only where a run starts. Declined: splitting at every user-role item, because notices and steers injected mid-run would cut one run into many pieces, most with nothing to fold.
- A scrolled-up reader keeps the rows they're looking at (the turn auto-expands). Declined: folding regardless, because a row vanishing mid-read is worse than a turn that stays open.
- Merge the summary into the model footer on finished turns when they're adjacent. Declined: always a separate line, because it adds a line and repeats the duration; always merging, because the footer sits after a halting tool row and the summary must sit right under the reply.
- Fold in drill-in child chats too. Declined: always expanding drill-ins, because a lead is mostly viewed by drilling into it from the chief, and Brodie asked for leads to be cleaner; expanding is one keypress.
- Signal a skip with an output field. Declined: a new exit code, because Claude Code treats unknown non-zero exits as errors and the codes are already a scarce, documented space; inferring a skip from empty output, because that's indistinguishable from a real allow with nothing to say, which is the bug.
- Record failed hooks (`HookInfo.Error`) and mark them in the warning style. Declined: leaving failures as no opinion, because with skips now marked a crashed guard would look healthier than one that bowed out.
- Count only executed hooks in the summary. Declined: counting skipped runs too, because wrap-guard skips on every call outside `/wrap`, so the count would be pure noise; the markers still show those runs.
- No change to the steer and resume rows themselves: they're `task` rows, so they count as agents and fold like any other.

**Risks and Tradeoffs:**
- The line jumps as text segments arrive and the fold grows. Accepted for the shorter screen; if Brodie finds it jarring, folding only at step boundaries (when a text-bearing step finishes) is the fallback.
- Substance written mid-turn can be hidden (above).
- Moving `idInxMap` (about two dozen references) onto backing indices and translating visible indices for selection, mouse hits and highlight is the riskiest part of the build; a bug there shows as the wrong item selected or a click landing on a neighbour.
- The markers are small. If Brodie misses a hook that acted, the executed marker can gain the hook count or a label, without bringing back the lines.
- A hook author who never emits `skipped` keeps showing as executed, which is today's behaviour, not a regression.

**Success Criteria:**
- [ ] A finished turn with tool calls, a specialist and hooks shows the user message, the reply and one footer line with the counts and duration; nothing between the message and the reply.
- [ ] Enter, space or a click on that line expands the turn's actions in place, chronologically above the reply, without moving the line on screen; the same keys collapse it.
- [ ] While a turn runs, tool and agent rows stream as today until text starts; then they fold into a line under the streaming text, and rows the same step calls appear below it live.
- [ ] A turn whose latest text is followed by a failed tool, a hook halt or a cancel keeps those rows visible after it finishes.
- [ ] A `job_event` notice or steer injected mid-run doesn't split the turn: one summary line covers the whole run, the notice folds with it, and the duration spans the run.
- [ ] A compaction message during a run is never treated as the reply.
- [ ] With the view scrolled up and a tool row on screen, text starting to stream in that turn leaves the row visible (the turn auto-expands); after scrolling back to the bottom, the turn folds again.
- [ ] While not following, a fold growing above the view leaves the top visible row and the selection unchanged.
- [ ] A notice delivered on a run's first step folds into that run, and so does one injected after a step whose tools ran; a human message after a loop-stopped run (last finish `tool_use`) starts a new turn.
- [ ] Expanding and collapsing keeps the summary line on the same screen row (model test with `ScrollPosition`); with a reply taller than the view, expanding scrolls the first folded item to the top.
- [ ] Copying a mouse selection that spans a folded turn copies only visible text.
- [ ] The summary line counts change when a background `task` row finishes after `end_turn`.
- [ ] Folded failures show as `· N failed` and hook denials as `· N blocked` on the summary line.
- [ ] A tool row whose hooks ran shows `▣` for an executed hook and `□` for a skipped one, with no hook lines above it; a hook that exited 1 shows `▣` in the warning style; a tool whose hooks' matchers didn't match shows no marker.
- [ ] The tool drill-in lists each hook's name, matcher, outcome (including Skipped and Failed with its exit code) and its reason and context.
- [ ] A hook printing `{"skipped": true}` (in Anvil's shape or alongside `hookSpecificOutput`) is recorded as skipped and doesn't change the permission flow; one printing `{"skipped": true, "decision": "deny"}` still denies and shows as executed.
- [ ] A call a hook denied counts once, as blocked, not also as failed; a retargeted call's hooks count once.
- [ ] Turning on `tui.expand_actions`, by setting or with `A` in chat focus, renders every turn fully expanded at once and persists.
- [ ] The chief's steer and resume rows count as agents and fold.
- [ ] Older sessions with stored hook metadata load and show executed markers.
- [ ] `docs/hooks/README.md` and the `anvil-hooks` skill document `skipped`, including its Claude Code caveat.
- [ ] wrap-guard prints `{"skipped": true}` when `HUB_WRAP` is unset (checked by running it with and without `HUB_WRAP`), and in a sandboxed Anvil session (`ANVIL_GLOBAL_DATA`) with wrap-guard configured, a tool row shows `□` for it.
- [ ] T82 notes and `gui/AGENTS.md` carry the GUI guidance.

**Context Files:**
- `internal/ui/model/chat.go`: the flat chat list, item lookup by ID, selection and `toggleExpanded`'s anchoring.
- `internal/ui/list/list.go`: `SetItems` and `retainCacheFor`, which keep caches when the visible set changes.
- `internal/agent/turn.go`: `prepareStep`, which injects user-role notices and steers mid-run.
- `internal/ui/model/ui.go`: where items are built and updated (`setSessionMessages`, `appendSessionMessageToChat`, `updateSessionMessageToChat`, `messagesToChatItems`).
- `internal/ui/chat/messages.go`: `ExtractMessageItems`, `AssistantInfoItem` (the footer the summary joins).
- `internal/ui/chat/tools.go`: tool rows and today's hook lines (`toolOutputHookIndicator`).
- `internal/ui/chat/tool_detail.go`: the tool drill-in's hook section.
- `internal/ui/chat/agent.go`: agent rows, including the steer-rendering lead's changes.
- `internal/ui/chat/job_event.go`: a small `Expandable` item to model the summary line on.
- `internal/ui/model/keys.go`, `internal/config/config.go` (`TUIOptions`), `internal/config/store.go`: the key and the persisted option.
- `internal/hooks/hooks.go`, `internal/hooks/input.go`, `internal/hooks/runner.go`: the envelope, `HookInfo` and aggregation.
- `internal/agent/hooked_tool.go`: where hook metadata joins the tool result.
- `docs/hooks/README.md`, `internal/skills/builtin/anvil-hooks/SKILL.md`: hook docs to update.
- `~/dev/helse/claude-essentials/anvil/commands/wrap/scripts/wrap-guard`: emits the skip.
- `internal/ui/AGENTS.md`, `docs/adr/0003-ui-complexity.md`: where fork features live in the UI.
