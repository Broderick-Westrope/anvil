---
name: ui-ideas
description: Brainstorms improvements to Anvil's TUI from how it is actually used, and draws them as a ranked HTML gallery of character-grid mockups. Use when asked for UI improvement ideas, a UI brainstorm or review grounded in usage, or to re-run an earlier one.
---

# UI Ideas

A run turns Anvil's own session database into evidence, finds the friction it shows, and proposes UI changes that each answer an observed failure. The output is one self-contained HTML gallery: a card per idea with a mockup drawn in the real TUI's palette, its evidence, a rough size and its keys, then your ranking. The user ticks picks in the browser and pastes them back.

Every idea needs **evidence**: a count from the data or a dated quote of the user describing the problem. An idea with neither is a guess; leave it out.

## 1. Measure

Run the queries read-only. The database is `anvil.db` in Anvil's data directory (`~/.local/share/anvil` unless the config moves it):

```bash
sqlite3 -readonly <data-dir>/anvil.db -cmd '.parameter set :days 60' \
  -cmd ".parameter set :home $HOME" < queries.sql
```

It prints one `metric|value` row each: session shape (per day, length, span, concurrency, resumes), turn endings, subagents, permissions, slash commands, and `ask_*` counts of short prompts that ask in words what the screen should have shown.

- **Check the session filter first.** Nothing in the schema marks a headless `anvil run`, so `isess` excludes them by title, working directory and opening text, and the patterns fit one setup. List a sample of included and excluded titles; if benchmarks or review runs get in, or real sessions fall out, edit the patterns at the top of `queries.sql`.
- **`ask_*` counts are leads.** Before citing one, read 20 or so of its matching prompts and cite the number that are really that ask. GLOB treats `?` as a wildcard, so a literal question mark is `[?]`, and short patterns match inside other words. Fix a pattern in `queries.sql` when it misfires, so the next run inherits the fix.
- Quote only short, UI-related snippets. Prompts hold work data; never copy secrets, credentials or personal data about anyone into the gallery.

Done when every number you will cite came from a query you ran, and every `ask_*` you cite was checked by reading its matches.

## 2. Read the friction

Counts say where; the user's own words say what. Read prompts that describe the screen: sessions whose working directory is the Anvil repo (where the user asks for UI changes and says why), and prompts that mention what they see (selection, copy, scroll, wrap, stuck, flicker, where is, can't see, drill-in, dialog, key names). Delegate this to an explorer when the window is large; give it the schema and ask for findings grouped by theme with dates and short quotes.

Done when you have a list of themes, each with dated examples.

## 3. Map what exists

- Read `internal/ui/AGENTS.md`, `internal/ui/model/keys.go` and `docs/keybindings.md`, and `git log --oneline -- internal/ui` since the last run. An idea that is already built is out; one that clashes with an existing key needs a different key.
- Find earlier galleries and the user's record of picks and rejections. The user's memory file or notes say where they live; otherwise search for earlier `ui-ideas` galleries. A rejected idea comes back only when the evidence changed, and its card says what changed.
- Leave out areas another design already owns, and link to it instead.

Done when each candidate idea is checked against the code, the keymap and past decisions.

## 4. Propose

Group ideas by the pain they answer (a section each). Aim for 15-30 across the range from one-day polish to larger features. For each idea write:

- **pitch**: what it is and how it behaves, two or three sentences;
- **why**: the evidence, numbers in `<b>`, plus any quote and its date, and any past decision that cuts against it;
- **effort**: `S` (days), `M` (a week or so) or `L` (more);
- **keys**: the bindings it adds or uses;
- **frames**: the states worth stepping through (before and after, or the states of the feature).

## 5. Draw

Copy `assets/gallery-template.html` to the output location and replace the block between `IDEAS START` and `IDEAS END`: the `I.push({...})` ideas, `GROUPS` and `GALLERY` (title, a `storageKey` unique to this run, the intro notes with the headline numbers, your ranking and quick wins, the footer). Give each idea `rank` (its place in your ranking, or 0).

Each idea's `draw(g, f)` paints frame `f` onto a character grid `g` of `w` × `h` cells:

- Text takes inline markup `{spec text}`, where `spec` joins colour tokens and flags with dots: `{acc.b bold accent}`, `{ink.@tl2 dark on teal}`. Colours come from the palette `P` at the top of the template (the TUI's theme); flags are `b`, `i`, `u`, `d` (dim), `k` (blink). The text itself can't contain `{` or `}`.
- Canvas: `g.text(x, y, markup, maxWidth)`, `g.textR`, `g.textC`, `g.box(x, y, w, h, {k: 'round', title})`, `g.rect`, `g.hl`, `g.vl`, `g.dim(t)`.
- Widgets: `frame(g, {title, right, composer, help})` draws the header, composer and help bar; `uMsg`, `aMsg`, `tool`, `thought`, `agentRow`, `todoLines`, `composerMain`, `helpMain`, `gapRule`, `dlg`, `dimAll`, `selRow`, `chip`, `okToast`.

Draw the TUI as it really is: the default layout, real key names from `keys.go`, real component shapes. A mockup that flatters today's screen or invents chrome misleads the ranking.

## 6. Check

```bash
node scripts/check-gallery.js <gallery.html>
```

It renders every frame and fails on drawing outside the grid, unknown colour tokens, exceptions, duplicate ids and ranking entries that name no idea. Then open the gallery in a browser and look at each card.

Done when the script reports 0 problems and every card has been looked at.

## 7. Rank and hand off

Rank the ideas you would build first, favouring a large pain at a small cost, and pair ideas that work as one change. List the quick wins separately. In the reply, open with the gallery's path and your top picks with a line of evidence each; then note any number you corrected against an earlier run. Record the run where the user keeps notes (the gallery path, the ranking, and that picks are awaited).
