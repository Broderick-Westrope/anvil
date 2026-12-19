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
- The chat list keeps every item and its ID (`idInxMap`, `SetResult`, `UpdateNestedToolIDs` and spinner code look items up by ID), so folding hides items rather than removing them. The list adds a one-line gap between items, so a hidden item must take no height and no gap.
- Tests follow the chat package's style: `ansi.Strip(item.Render(w))` with `require.Contains`/`NotContains`, and model tests through `newTestUI()`; the mutation check passes.

**Design:**

*Turns and the fold.* A turn is the run of items from one user-role item (a human message, an injected steer or resume, a `job_event` notice) up to the next. Within a turn, the **reply** is the latest assistant text segment: the last assistant message with non-empty text, including its diagram segments (`<id>#n`). The **folded set** is every item in the turn before the reply: tool rows, agent rows, assistant messages that came earlier (their text and their "Thought for" line). Items after the reply stay visible: tools the reply's own message called, a trailing error, a hook halt, tools still running after a cancel. A turn with no text yet folds nothing.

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

The same rule gives the in-progress behaviour: when a step starts streaming text, everything earlier in the turn folds into the line under that text, and the step's own tool calls stream below it as now. If a later step streams new text, the earlier text joins the fold and the line moves under the new text. A turn that ends with tools but no text (cancelled, errored, halted, or a model that ended silently after tools) keeps whatever came after its latest text visible, which is what Brodie needs to see when something went wrong.

*The summary line.* It sits directly under the reply and is the one line for the folded set: `▸ 14 tools · 2 agents · 3 hooks · 1m40s`, with `▾` when expanded. Parts with a zero count are left out. Tools counts non-agent tool rows, agents counts `task` and `agentic_fetch` rows (steer and resume calls included), hooks counts hook runs that executed (skipped runs show only as markers), and the duration is the turn so far (the same span the footer computes today). Failed tools and hook denials get their own part in the error style, `· 2 failed`, `· 1 blocked`, so trouble isn't hidden behind the fold. When the turn has finished with `end_turn`, the summary and the existing model footer share one line (`◇ Opus via Anthropic in 1m40s · 14 tools · 2 agents · 3 hooks ▸`), so a finished turn gains no extra line. A turn with nothing folded shows the footer as today. The line is focusable, so j/k reach it; Enter, space and a click toggle it. Enter is not bound in chat focus today, so binding it there for this line doesn't clash with sending a message (that's the editor's Enter).

*Expanding.* An expanded turn shows its folded items in their original place, chronologically between the user message and the reply, rendered exactly as today apart from hook lines. The summary line stays where it was on screen (the list keeps its anchor, as `Chat.toggleExpanded` does now), so the content grows upwards. Each turn remembers its own expanded state in memory; a turn the user expanded stays expanded as the fold grows. If the selected item gets folded, selection moves to the summary line. When the view follows the bottom it keeps following; otherwise folding keeps the top visible item steady.

*Hook markers.* Hook results no longer get lines above the tool header in the chat. A tool row whose call ran hooks ends with a marker per outcome: `▣` for executed, `□` for skipped, each followed by a count when more than one hook had that outcome. An executed marker is in the error style when a hook denied or halted, and the warning style when a hook rewrote the input. Shape, not colour alone, separates executed from skipped. Hooks whose matcher doesn't match the tool still produce nothing. The tool drill-in keeps its full hook section, one line per hook with name, matcher and decision (OK, Denied, Halted, Rewrote input, Skipped), followed by the hook's output: its reason and its context.

*The skipped signal.* A hook that exits 0 and prints `{"skipped": true}` tells Anvil it didn't apply to this call. Anvil records the run as skipped (`HookInfo.Skipped`) and treats it as no opinion. If the same output also sets `decision`, `halt`, `context` or `updated_input`, those win and the run counts as executed, with a warning logged: a guard that mistakenly says both skip and deny must still deny. Exit codes 2 and 49 are unchanged, and a skip is never inferred from empty output, since a silent hook that checked the call and found nothing to say is an executed hook. `HookInfo` also gains `Context`, the context that hook returned, so the drill-in can show each hook's output; today only the aggregate context is kept. The envelope `version` stays 1, since the field is optional and older readers ignore it.

*Showing everything.* `tui.expand_actions` (default false) turns the fold off: every turn renders fully expanded, hook markers included. `A` in chat focus and a command palette entry ("Toggle action detail") flip it and persist it like the compact-mode toggle, invalidating render caches so existing turns re-render at once.

*Rune GUI.* The same rules go to the GUI as guidance only: tooling's `notes.md` § T82 and, since it fits as a short section, `gui/AGENTS.md`: fold by the latest text segment, one summary line with counts and failures, hook markers with executed and skipped shapes, full hook detail in the tool drill-in, and the expand-all setting. Nothing in the serve contract changes beyond the additive `HookInfo` fields, which reach the GUI inside tool result metadata it already decodes leniently.

**Decisions:**
- Fold intermediate narration with the tools (chief, for Brodie, 20 Dec, q4). Declined: keeping intermediate text visible with one summary line per run of tools, because most of today's clutter would stay. Watch for a model that writes substance mid-turn and ends with "Done"; if it shows up, fix it in the prompts (which already tell agents to open the final reply with what changed), not in the fold.
- Fold everything before the *latest* text segment, recomputed as text arrives. Declined: folding only when the turn finishes, because Brodie wants actions out of the way as soon as the reply starts; folding at `end_turn` only, because a turn that fails after its text would hide the failure.
- Expand in place, above the reply, with the summary line anchored. Declined: rendering expanded items below the summary line, because it breaks chronological order and would need the items re-parented, losing selection and drill-in on them.
- Hide folded items rather than remove them from the list. Declined: replacing them with a container item, because item lookups by ID (results, spinners, nested tool IDs) would break.
- Merge the summary into the model footer on finished turns. Declined: a separate line under the footer, because it adds a line and repeats the duration.
- Fold in drill-in child chats too. Declined: always expanding drill-ins, because a lead is mostly viewed by drilling into it from the chief, and Brodie asked for leads to be cleaner; expanding is one keypress.
- Signal a skip with an output field. Declined: a new exit code, because Claude Code treats unknown non-zero exits as errors and the codes are already a scarce, documented space; inferring a skip from empty output, because that's indistinguishable from a real allow with nothing to say, which is the bug.
- Count only executed hooks in the summary. Declined: counting skipped runs too, because wrap-guard skips on every call outside `/wrap`, so the count would be pure noise; the markers still show those runs.
- No change to the steer and resume rows themselves: they're `task` rows, so they count as agents and fold like any other.

**Risks and Tradeoffs:**
- The line jumps as text segments arrive and the fold grows. Accepted for the shorter screen; if Brodie finds it jarring, folding only at step boundaries (when a text-bearing step finishes) is the fallback.
- Substance written mid-turn can be hidden (above).
- Hidden list items with zero height need the list's gap and offset arithmetic to skip them; a bug there shows as stray blank lines or a scroll that lands in the wrong place, and is the riskiest part of the build.
- The markers are small. If Brodie misses a hook that acted, the executed marker can gain the hook count or a label, without bringing back the lines.
- A hook author who never emits `skipped` keeps showing as executed, which is today's behaviour, not a regression.

**Success Criteria:**
- [ ] A finished turn with tool calls, a specialist and hooks shows the user message, the reply and one footer line with the counts and duration; nothing between the message and the reply.
- [ ] Enter, space or a click on that line expands the turn's actions in place, chronologically above the reply, without moving the line on screen; the same keys collapse it.
- [ ] While a turn runs, tool and agent rows stream as today until text starts; then they fold into a line under the streaming text, and rows the same step calls appear below it live.
- [ ] A turn whose latest text is followed by a failed tool, a hook halt or a cancel keeps those rows visible after it finishes.
- [ ] Folded failures show as `· N failed` and hook denials as `· N blocked` on the summary line.
- [ ] A tool row whose hooks ran shows `▣` for an executed hook and `□` for a skipped one, with no hook lines above it; a tool whose hooks' matchers didn't match shows no marker.
- [ ] The tool drill-in lists each hook's name, matcher, decision (including Skipped) and its reason and context.
- [ ] A hook printing `{"skipped": true}` is recorded as skipped and doesn't change the permission flow; one printing `{"skipped": true, "decision": "deny"}` still denies and shows as executed.
- [ ] Turning on `tui.expand_actions`, by setting or with `A` in chat focus, renders every turn fully expanded at once and persists.
- [ ] The chief's steer and resume rows count as agents and fold.
- [ ] Older sessions with stored hook metadata load and show executed markers.
- [ ] `docs/hooks/README.md` and the `anvil-hooks` skill document `skipped`; wrap-guard prints `{"skipped": true}` when `HUB_WRAP` is unset, and its run shows `□` in a sandboxed session.
- [ ] T82 notes and `gui/AGENTS.md` carry the GUI guidance.

**Context Files:**
- `internal/ui/model/chat.go`: the flat chat list, item lookup by ID, selection and `toggleExpanded`'s anchoring.
- `internal/ui/list/list.go`: the item gap and offset arithmetic hidden items must skip.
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
