# Chief of Staff and Leads Design Doc

**TL;DR:** An Anvil window started with `--chief` holds a cross-window lease and runs one "chief of staff" session. The chief starts "leads": background child sessions, each owning one piece of work, which can ask the chief questions without stopping. The chief answers a question, proposes an answer, or asks the user. Leads are built on phase 1's background `task` children with a new `lead` role, so no host for several sessions is needed. The chief can't do work itself: it has no shell, edit or terminal tools. **Amended 21 Dec:** the chief has a quick shell (commands stop after 30 seconds, no background, output capped at 8,000 characters) under the user's permission rules, for checks that answer a question; its prompt, not its tools, keeps that shell to reads, and it still has no edit or terminal tools. The user chose this over a read-only allowlist because quick `gh` and `git` questions were costing a lead each. **Amended 22 Dec:** the chief also has `note_edit`, one capped change to a committed Markdown file under `options.notes_roots`, committed alone, so it records discussion outcomes and one-line notes itself instead of starting a lead for each (a default set overnight for the user's veto). **Amended 22 Dec, later:** `note_edit` is gone and the chief has every tool a session has (still the quick shell); its prompt steers it to edit and commit topic docs itself and hand code and anything needing a worktree, tests or review to a lead. The user's call: "why not just give it edit but dont motivate it to edit anything other than topic docs. same goes for other tools". How leads look in the TUI is a separate doc.

**Problem:** The user runs several orchestrator sessions at once, each in its own multiplexer tab. Each blocks while it works, one that needs him sits idle until he switches to it, and nothing sees across them. A second "main" session opened by mistake would duplicate work without knowing what the first started. (Background and decisions: topics hub `tooling/notes.md` § T43; spike branch `spike/main-session`.)

**Goal:** The user talks to one chief. The chief stays free for him, hands all real work to leads, answers the questions standing rules settle, and brings him only what needs him. Leads keep topic files current as they go. A lead ends when it's closed, and closing wraps it.

**Scope:**
- In:
  - The chief: `--chief` mode, the lease, prompt, tools and session.
  - The `lead` role: phrase handles, starting and resuming leads, closing them.
  - Questions: persisted with per-question state, delivered, recovered after a crash, and answered.
  - The chief's tools for reading leads without interrupting them.
  - Busy checks, so running leads don't lock the chief's model controls.
  - Starting a lead on a slash command (`task` with `command` and `arguments`), so leads can follow `/build` and the user's other commands. Commands typed in the chief window become leads, except user-only and chief-follow ones.
  - What the TUI doc (`plans/completed/design-2026-12-07-chief-and-leads-tui.md`) needs from this layer:
    - `SubagentCallChanged`, `LeadQuestionChanged` and `SessionBusyChanged` events, published with `PublishMustDeliver` (details in the TUI doc);
    - on a question, the answer in flight and its send time, set by `question_answer` and cleared when the follow-up comes back unread;
    - `question_answer` refusing a question that already has an answer in flight;
    - on a question, `wake_held_at`, set when `RunWake` refuses a wake with that question pending, and published as a change;
    - `SessionBusyChanged` published after `admission.mu` is released.
    - the question notice format `- Lead <handle> ("<title>"[, /<command>[, interactive]]) asks, question <id>:`, the same in both docs;
    - a non-waking "You messaged <handle>" notice to the chief when the user steers a lead directly;
    - lease methods to list, remove and take back a pending human steer by ID, plus a list that includes the chief's follow-ups;
    - `question_answer` callable from the TUI for an answer the user types in a lead, followed by a non-waking `You answered q<id>` notice to the chief.
  - A companion change in claude-essentials (`anvil/commands/wrap/scripts/sweep`), built in the same effort:
    - the `/today` sweep also picks up unclosed lead sessions that have gone idle, and wraps them the same way;
    - it skips the session marked as the chief, whose own messages are mostly lead notices already covered by the leads;
    - it only reads a lead's messages: it never resumes or closes one, and it skips leads with `open` or `proposed` questions;
    - leads come from a second query on `leads where closed_at is null`, joined to their sessions, since the existing query keeps only top-level sessions;
    - it checks `sqlite_master` for the new tables first, so a database no chief-aware Anvil has migrated still works;
    - frontmatter keys: `user_only: true` on `wrap`, `today` and `shutdown`; `chief: follow` on `sitrep`; `interactive: true` on `grill`.
- Out:
  - The TUI (header chips, pop-out Leads panel, steer composer), which is in `plans/completed/design-2026-12-07-chief-and-leads-tui.md`, stacked on this one.
  - A server or client/server mode. Needing the same chief from any window is the trigger to build one (see Risks).
  - A working directory per lead. Leads share the chief's, as the user's sessions do today from `~/dev/topics`. Build it when a lead is seen needing its repo's LSP, memory file or permission scope.
  - Background specialists under a lead. Phase 1 excludes them.
  - Confidence scores and a Jev send-gate. The triage eval found two prompt rules enough for now.

**Constraints:**
- Build order: the claude-essentials companion change, which adds the `user_only`, `chief` and `interactive` keys, lands before the Anvil change. `user_only` is the only guard against `task(command="wrap")`.
- Builds on phase 1 (`plans/completed/design-2026-12-05-background-task.md`):
  - background calls;
  - follow-up injection into a running child;
  - exactly-once notice delivery through a conditional `notified_at` claim inside `deliverNotices`;
  - liveness by pid plus start token;
  - interrupted-call notices;
  - wake rules: wakes are held while the composer has a draft.
- Several Anvil processes share one database, and older builds must keep working with it. So migrations only add tables or columns.
- macOS and Linux are first class. Windows is best effort: the lease uses `internal/lock`, which supports it.
- Without `--chief`, the prompt, tools, `task` schema and agent list are exactly today's.

**Design:**

```mermaid
sequenceDiagram
    participant U as User
    participant C as Chief (depth 4)
    participant L as Lead (background, depth 3)
    participant S as Specialists (depth 2)
    U->>C: "fix the HERDR env leak"
    C->>L: task(lead, "HERDR env leak") forced to background
    L->>S: task (foreground)
    L-->>C: ask_chief(question) returns at once
    Note over C: woken by the question notice
    alt standing answer in the docs
        C->>L: question_answer(id, text)
    else unsure or the user's call
        C->>U: proposal (question_propose) or question
        U->>C: reply
        C->>L: question_answer(id, text)
    end
    L-->>C: report ending "Recorded: files, commit"
    C->>L: lead_close: background close prompt, closed on success
```

*Chief mode and the lease.*
- **Startup:** `anvil --chief` takes an exclusive lock on `locks/chief.lock` in the global data dir before the workspace starts.
  - If the lock is held, it exits, naming the holder from `chief.json`: pid, start time, working dir and herdr pane.
  - `anvil run --chief` is refused.
- **`chief.json`:** holder information only (pid, start time, working dir, herdr pane), written atomically (temp file, then rename) when the lease is taken. The chief session ID lives only in the database (below).
- **Chief session:** `--chief` opens the session marked as the chief, or creates one and marks it. It changes to that session's working directory first, as `--there` does, so leads always get the same directory, config and memory files.
  - `--chief --session X` is allowed only when X is the chief session. Reload, the printed resume hint and Herdr's resume command pass `--chief` alone, which opens the chief in its own directory; accepting the chief's ID keeps older hints working. Any other ID is refused.
  - `--chief --there` is accepted and redundant. `--chief --continue` is refused.
  - `--chief --fresh` creates a new chief session and moves the mark to it in one transaction. It is refused while the old one has unclosed leads, because `resume` only reaches direct children, so those leads would become unreachable.
- **The window holds only the chief:** in a chief process, starting a new session or switching sessions is refused with a message. The refusal sits inside the UI's `newSession` and `loadSession`, so every path through them, the deleted-session handler included, is covered. Ordinary work belongs in another window. So the process-wide orchestrator only ever serves the chief session, and every tool rebuild (`UpdateModels`, `RefreshMCPTools`, `ReloadPlugins`) keeps the chief's tool set, because chief mode is applied inside `buildToolsWithState`.
- **Deletion:** current builds refuse to delete the chief session and unclosed lead sessions, because deletion cascades and would orphan the leads. Older builds sharing the database can still delete them, which phase 1 already accepted.
- **Reload and resume:** `/reload-instance` passes `--chief` through (`reload.Options`, `reload.Args`). So do the printed resume hint and the resume command reported to herdr (`internal/herdr/resume.go`).
  - The lock is released during the exec, since files are opened close-on-exec. The new process re-takes it.
  - If another window took the lease in the gap, the new process exits with the usual message. The chief session is unharmed, because only a lease holder writes to it (below).
- **The chief session is marked:** a `chief_session` row (session ID), the single source of truth for which session is the chief. Outside the lease holder:
  - The chief session is read-only. The coordinator refuses `Run`, `RunWake` and `Summarize` on it. One guard at the workspace layer refuses every other write to it: `MoveLeaf`, `WriteMetadataEntry` (model and effort changes), `RunInSession`, branch summaries and title regeneration. So it can be opened to read, but nothing in that window writes there.
  - Notices for the chief session are never queued or adopted. That covers background results and questions.
  - `task` refuses `subagent_type="lead"` and any resume of a lead.
  - The lead tools aren't registered.

*The chief agent.*
- **Depth:** the chief runs at depth 4, so leads run at 3 and their specialists keep `task` at 2. That way `tester → fixer` and `planner → devils-advocate` keep working under a lead, and so does `/build`'s delegation when a lead is started on it (below).
  - One `rootDepth()` (4 in chief mode, 3 otherwise) replaces every hardcoded top-level depth: the eager build and the rebuilds in `UpdateModels`, `RefreshMCPTools` and `ReloadPlugins`. A model switch or MCP reconnect then can't drop the chief to depth 3.
  - The `isSubAgent` flag splits in two:
    - Wake callbacks (`onIdle`, `shellWakes`, `backgroundTasks`) key on `depth == rootDepth()`, so only the chief is woken.
    - Hooks, the todo reminder and diagram checks key on role: the orchestrator, the chief and leads get them, and specialists don't. Leads do the real work, so they keep the user's hooks.
  - Agents stay cached by name and depth.
- **Prompt:** the orchestrator prompt plus a chief section with these rules, settled by the spike and its triage eval (`tooling/evals/chief-triage/`):
  - Delegate everything beyond a quick read (**amended 21 Dec:** a quick check, run with the quick shell).
  - Before escalating, look for a standing answer in the topic entry file, the hub and the repo's `AGENTS.md`.
  - A question the docs record as open, or waiting on someone, is the user's call.
  - Check each lead's `Recorded:` line, and send a lead back if it recorded nothing.
  - Give a new task a new lead, briefed from the topic docs and excerpts of the old lead. Steer an existing lead only for the same task.
- **Tools:**

  | Group | Tools |
  |---|---|
  | Read tools | `view`, `glob`, `grep`, `ls`, `fetch`, `agentic_fetch`, `sourcegraph`, LSP read tools, `anvil_info`, `anvil_logs` |
  | Work | `task` (limited to `lead`), `todos`, skills, `job_output`, `job_kill`, `job_list` |
  | Quick shell (added 21 Dec) | `bash` from `tools.NewChiefBashTool`: stops a command after 30 seconds, refuses `&`, no background options, output capped at 8,000 characters, the user's permission rules |
  | MCP | All servers except `terminal`, which is a shell (all servers since 22 Dec) |
  | Lead tools | `lead_list(include_closed?)`, `session_search(pattern, handle?, regex?, kind?, include_tool_results?, include_closed?)`, `session_read(handle, message_id?, before?, after?, full?)`, `question_answer(id, text)`, `question_propose(id, text)`, `question_dismiss(id, reason)`, `lead_close(handle)` |

  - Removed: `edit`, `multiedit`, `write`, `download`, `lsp_rename` (and `bash` until 21 Dec, when the quick shell replaced it). **Amended 22 Dec, later:** none are removed; the chief has every tool a session has, and its prompt keeps code with leads.
  - The job tools stay, because a lead's running jobs are handed to its parent when its call ends, and reading or stopping a job isn't doing the work.
  - `task` accepts only `lead`. A foreground specialist would block the chief and has no handle, no `Recorded:` line and no close, and the chief has its own read tools.
  - Write-capable MCP tools (Linear, Slack) are trusted to the prompt.
- **Background is forced:** in chief mode, `task` with `subagent_type="lead"` and every resume of a lead run in the background whatever `run_in_background` says, and the tool result says so.
  - `question_answer` and `lead_close` resume a lead through the same internal resume path, so each makes a background `subagent_calls` row as a `task` resume would.
  - Today the TUI treats a call as background only when the stored `task` input has `run_in_background=true`. In a chief window the UI doc treats every `task` call as background instead.
- **Busy checks:**
  - Switching model or reasoning effort depends only on whether the chief's own turn is running (`IsSessionBusy`). A running lead keeps the model it started with.
  - Suspend still waits for every running lead, because `tea.Suspend` stops the whole process.
  - Reload and quit ask before interrupting leads, as in phase 1.
  - The herdr state reported for the chief's pane uses the chief's own turn, so a running lead doesn't keep it at "working".

*The lead role.*
- **Built-in agent:** `lead`, available only to the chief.
  - It gets the orchestrator prompt plus a lead section, and the orchestrator's tools plus `ask_chief`.
  - It may delegate to every configured specialist.
  - It starts on the chief's current model and effort, and resumes keep the stored model.
- **Filter points:** every place that today tests `agentName == orchestrator` must treat `lead` explicitly, and the role must be hidden from:
  - prompt choice;
  - task-tool inclusion;
  - `delegationRefusal`;
  - model selection;
  - the `<Agents>` block;
  - the "valid types" error.
- **Lead section:** the chief is the lead's contact.
  - Use `ask_chief` and keep working on anything that doesn't depend on the answer. If it can't go on, end the turn saying which question it's waiting on.
  - Record findings, decisions and state changes to topic files as they come up, in small commits.
  - End every question and report with `Recorded: <files and commit>` or `Recorded: nothing new`. Since 21 Dec 2026 a final report follows it with `Read:`, what the user should open: absolute paths of documents written for him (day plans, reports, design docs, mocks) and URLs of PRs the lead opened or pushed to that need his review, never missing when the lead left commits or a PR, for the GUI to show as chips (a follow-up); `Recorded:` stays what the chief checks.
- **Handle:** the task description, lowercased, split on anything that isn't `[a-z0-9]`, joined with `-`, at most four words and 40 characters (`herdr-env-leak`). An empty result falls back to `lead-<hex>`. A handle already taken under the same chief gets the usual hex suffix. `CreateSubagent` needs a path that accepts a preferred handle.
- **Storage:** a `leads` row with `session_id` and `closed_at`. The chief session and the phrase are already in `subagents` (`parent_session_id`, `handle`) and the child session's title.

*Slash commands under the chief.*
- **The gap:** only the TUI expands slash commands, when the user types one (`internal/ui/model/command_load.go`), so no agent can follow `/build`, `/review` or any other command today.
- **Starting a lead on a command:** the chief's `task` gains `command` and `arguments`. The coordinator expands the command and starts the lead on it. The chief never reads the expansion, so its context stays small and the command's text can't pull it into doing the work.
  - **Schema:** the chief gets its own params type (`chiefTaskParams`: `prompt`, `description`, `command`, `arguments`, `resume`), used only in chief mode and mapped to an internal request. `TaskParams`, which the orchestrator and the UI decode, is unchanged.
  - **New leads only:** `command` with `resume` is refused with "a new command is a new task; start a new lead".
  - **Refusals,** after any PreToolUse hook has changed the input:
    - a `user_only` command;
    - an unknown name, with close matches;
    - a command with load problems (for example a `workflow:` key);
    - a command with a `$UPPER` placeholder other than `$ARGUMENTS`, which would force a value nobody gave.
  - **Names:** matched exactly as `MatchSlash` matches them (`SlashName()`: `build`, or `ce:build` when collided). The TUI built-ins (`new`, `sessions`, `tree`, `branch`, `reload-instance`) are never commands here.
- **One expansion function:** extract `commands.Expand(cmd, rawArguments, namedArgs, skillLookup)` from the TUI's two copies (`ui.go`, the typed-command path and the palette path). It returns the preloaded skills, the substituted content and the `<command_expansion command="/x args" location="...">` wrapper. The TUI and `task` call it with the same active-skill lookup (`ActiveSkillByName`, which leaves out disabled skills), so their output can't drift.
- **The lead's first message,** in this order:
  1. the chief's brief, first so the sweep's and title regeneration's truncation keep it;
  2. a framing line: "The chief started you on the user's behalf with the command below. Where it says to ask, confirm with or hand over to the user, use `ask_chief`.";
  3. the preloaded skills and the expansion.

  `EscapeInjectionTags` runs on the whole composed message. The lead's drill-in collapses the expansion to its `/x args` line, as it does for a typed command.
- **Stored command:** the `leads` row stores the command name and whether it's interactive. `lead_list` and question notices show both (see the notice format in Scope).
- **Lead rules for commands:**
  - Where a command says to ask the user, use `ask_chief`. A lead finishing `/build` sends its finishing options (open a PR, keep the branch, and so on) through `ask_chief` and ends its turn, so pushing and PRs stay the user's call through the chief.
  - After a compaction summary, re-read the command from its `location` with `view(file_path)` before continuing, since the expansion isn't kept word for word. The lead's own agent makes this possible. A lead compacts inside `summarizeOwned`, not through the coordinator's `Summarize`, so a `SessionAgentOptions` callback set for lead agents from the `leads` row returns `Started on /<command> <arguments> (<location>)`. `summarizeOwned` appends it next to the background-tasks section.
  - A lead that needs a second command reads its `COMMAND.md` by path, as `/build` already does for `/review`.
- **Chief rule for interactive commands:** questions from a lead whose stored command is interactive (marked `interactive: true`, as `grill` will be) go to the user unanswered. The chief's standing-answer rule doesn't apply to them. The notice says `interactive`, so the chief doesn't need to know command names.
- **Commands typed in the chief window:** in chief mode, the TUI doesn't expand typed or palette-run custom commands for the chief. It acts on new frontmatter keys:
  - **`user_only: true`** (the companion change sets it on `wrap`, `today` and `shutdown`): refused locally with an info message, and nothing is sent. `/today` and `/shutdown` get "This runs in an ordinary Anvil window, not the chief's". `/wrap` gets "The chief session isn't wrapped; close its leads instead".
  - **`chief: follow`** (set on `sitrep`): expanded and sent as today, and the chief follows it, because the command is about the chief's own conversation.
  - **Any other custom command:** the chief gets `<command_request name="<SlashName>" skills="<chip names>">raw arguments</command_request>`. The arguments go in the element body. Arguments containing the literal `</command_request` are refused locally, so nothing needs escaping and the chief copies the body as is. Skill chips travel as names, not text. A chief rule turns the request into `task(command=..., arguments=..., skills=...)` with the body copied exactly.
    - `chiefTaskParams` gains `skills`, which `Expand` adds to the command's own preload list.
    - **Display:** a `CollapseCommandRequestXML` maps the element back to `/name args` and returns its skill names, which restore rebuilds into chips. It's used wherever `CollapseExpansionXML` is (the chat render, `composerFromMessage` for history and edit restore, and the chip stripping). So the user sees and gets back what he typed.
    - **Named arguments:** a command that declares named arguments is refused locally in chief mode, with an info message. None of the user's commands has any.
  - **MCP prompts,** which have no `COMMAND.md`: sent as today. The chief follows the prompt if reading is enough, and otherwise briefs a lead with its text.
- **Discovery:** the chief's prompt lists the commands it can start leads on (name, description and argument hint) in an `<available_commands>` block sorted by name, about 1.5 KB for the user's 14 commands. Leads don't get the list.
- **Loading the commands:** the coordinator loads commands with `commands.LoadAllCommands(cfg, plugins)` at build time and again on `ReloadPlugins`, so the names match the TUI's.
- **The `choosing-extension-types` builtin skill,** which says commands are invoked by the user only, gets a line about the chief starting leads on them and the new `user_only`, `chief` and `interactive` keys.

*Questions.*
- **Asking:** `ask_chief(question)` writes a `lead_questions` row (ID, lead session, chief session, body, state, proposal, answer, created and resolved times, `notified_at`) and queues a notice. It returns the ID at once.
- **States:** `open`, `proposed`, `answered`, `dismissed`.
- **Delivery:** in the same `deliverNotices` claim as background results, by a conditional update of `notified_at`, so it arrives exactly once across processes. Questions are their own notice kind and wake like a completed child result:
  - they ignore the `wake_on_event` option;
  - they get past an Esc suppression within the budget below;
  - `HasWakingResult` and `RunWake` count them.
- **Recovery:** on every jobs heartbeat, the lease holder queues every row in its chief session with null `notified_at` that isn't already queued and returns every answer still in flight, skipping the questions this process asked and the answers it sent, which it holds in memory by question ID, since its own may be between their write and their queue or lease. A timestamp cut-off would miss rows from the old process's last second, as `/reload-instance` execs within milliseconds. Recovered questions arrive at the next turn or wake and don't wake the chief themselves, as in phase 1. Non-chief processes never queue question rows.
- **Wake budget** (revised 20 Dec, T56: a lead's questions were refused for hours once its 3 wakes were spent; now questions always wake the chief within a per-lead bound of 30 and a session bound of 100, results get 20 per lead and 60 in total, all only to stop runaway loops, and a lead_close that recorded nothing doesn't wake the chief at all; `internal/agent/lead_wakes.go`):
  - A new question, and a lead's completed or failed result, may wake an idle chief up to 3 times per lead without user input, so one chatty lead can't use up the others' budget.
  - A session cap of 12 wakes per user input bounds the total, so a chief that starts new leads from its wakes can't run unattended for long. That cap is the job `maxExemptWakes` does today.
  - A wake is exempt when a pending waking notice comes from a lead with budget left. Only a wake's first delivery charges: one wake for each lead whose notice it claimed. Later deliveries in the same turn are free.
  - Both limits reset on user input.
- **Holding wakes:** wakes stay held while the composer has a draft, as today. For the chief only, they are also held while its prompt queue is paused, and un-pausing triggers the waker. Other sessions keep today's behaviour.
- **Answering:** `question_answer(id, text)` sends the answer to the lead, with the question ID, over the resume path.
  - A running lead gets it as a follow-up at its next step. A stopped lead is resumed in the background with it.
  - The follow-up injection carries the question ID. The question becomes `answered` in the same write that persists the injected message (running lead) or the resume's first user message (stopped lead). A crash can't split the two, and a resume that fails before its message is saved leaves the question `open`.
  - A refused or failed send leaves it `open`. An unread follow-up returned when the lead's call ends puts it back to `open`.
  - On a lead that is finishing its call, `question_answer` returns at once with "retry once its result arrives" rather than waiting.
  - `task resume` remains for messages that aren't answers.
- **Proposing:** `question_propose(id, text)` stores the chief's proposal and sets `proposed`. The chief shows it to the user, and once he approves or corrects it, sends it with `question_answer`.
- **Dismissing:** `question_dismiss(id, reason)` tells the lead over the same path as an answer, and the question becomes `dismissed` once the lead reads it. Until then the dismissal is in flight like an answer (`answer` holds its reason), and it goes back the same way when the lead never reads it.

*Closing a lead.*
- **Close prompt:** `lead_close(handle)` resumes the lead with a close prompt, not the user's `/wrap` command.
  - The installed `/wrap` launches a separate wrap run and closes the current herdr tab, using the root session and tab IDs that a lead inherits from the chief. Inside a lead, that would close the chief's window and target the chief session.
  - The prompt is configurable (`options.chief.close_prompt`). The default is: "You are being closed. Make sure everything worth keeping from this conversation is recorded in the topic files and committed, then report what you recorded." The user's config points it at the hub's wrap procedure.
- **Refusals:** it refuses a running lead, or one with `open` or `proposed` questions, and names them.
- **Running:** otherwise it resumes the lead in the background with the close prompt, flagged close-on-success, and returns at once. Esc on the chief doesn't cancel it.
- **Marking closed:** `closed_at` is set in that call's end-of-call write, only when the call completes and the lead has no questions opened during the close. A failed or interrupted close leaves the lead open and reports why.
- **Environment under the chief:** in every session under the chief (leads and their specialists), the variables tools see leave out `HERDR_*` and set `ANVIL_ROOT_SESSION_ID` to the lead's session. That covers foreground and background shells, which filter `HERDR_*` out of `os.Environ()`, and hook input. Scripts that act on "the current tab" or "the root session" then can't reach the chief's.
  - Only the environment builders change. The root-session context key stays the chief, because handing steers back relies on it.
  - MCP servers are started once per process and keep the process environment. Leads use the `terminal` server at their own risk, and since 22 Dec so does the chief.
- Closed leads drop out of `lead_list` unless asked for, and can't be resumed. "Close" is the only lifecycle term; there is no archive.
- **After a restart:** phase 1 leaves an "interrupted, resume with" notice for each interrupted lead. The chief lists them, and resumes those the user confirms.

**Decisions:**
- **The chief starts leads on commands; leads don't load them:** the coordinator expands the command into the lead's first message, so loading can't be forgotten and the chief never reads the text. Declined:
  - a `command_name` selector on `view` for leads, which relied on the lead loading it, put the full expansion of every typed command into the chief's history, and needed new hook-rewrite rules on `view`;
  - pasting command text into briefs, which is brittle and bloats them;
  - giving every agent commands now, which would change prompts and schemas outside chief mode.
- **Frontmatter keys decide what happens to a typed command in the chief, not the chief's judgement:** `user_only` and `chief: follow` are checked in the TUI, so the rule is deterministic, and `/build`'s 7.8 KB never lands in the chief.
- **Leads are background children of the chief:** phase 1 already gives background runs, notices, wakes, follow-ups, resume and recovery. Declined: one process hosting several top-level sessions with their own wake rules, the original phase 2. The spike showed children do the job with far less new code.
- **One chief, enforced by a file lock plus a marked session:** one entry point, and no second chief working blind.
  - Declined: a server now. It's a large, hard-to-reverse bet on an unproven concept, and Anvil dropped its server stack in https://github.com/Broderick-Westrope/anvil/pull/37.
  - Declined: a lease row in the database. The kernel drops a file lock on a crash with no staleness rule.
  - Declined: keeping the lock across reload by clearing close-on-exec. Re-taking the lock is simpler, and losing the race costs only a restart.
- **The chief window holds only the chief (user's call, 6 Dec):** the orchestrator agent is process-wide. A window serving both the chief and ordinary sessions would need two orchestrator agents per process. Declined for now: chief tools chosen per session, which is that refactor. It stays a possible follow-up if the user finds he wants to switch sessions inside the chief window. Nothing here makes it harder later: the chief marker and lease carry over, and only the refusals and the process-wide chief check would become per-session.
- **Leads share the chief's working directory:** the user already works only from `~/dev/topics`, reaching repos through absolute paths and worktrees (the spike's T5 lead opened https://github.com/Broderick-Westrope/anvil/pull/200 that way). Declined for now: a working directory per lead, with tools, LSP, prompt and permissions built per lead.
- **Chief at depth 4:** leads keep the full delegation depth an orchestrator has today. Declined: leads at depth 2, which silently removes the specialists' own delegation.
- **Delegation enforced by tools:** in the spike, the base prompt's "handle small tasks directly" beat the chief section until the shell and edit tools were removed. The `terminal` MCP is a shell, so it goes too. **Amended 21 Dec:** the shell is back as the quick shell above. Edit and write stay removed; in hand-run sandbox chiefs on Haiku and Opus (21 Dec) every write went to a lead and the shell was used only for reads. **Amended 22 Dec:** `note_edit` is the one write the chief makes itself, bounded by its tool rather than its prompt. **Amended 22 Dec, later:** reversed by the user: the chief gets every tool, the terminal MCP included, and its prompt alone keeps code with leads; tighten only if it's seen editing code or holding him up.
- **Triage by prompt rules, no score:** two prompt lines took needless escalations from 7/44 to 0/14 on the risky subset, with no bad sends at the end. Declined: Jev as the router, because without the docs it flags questions the rules already settle as the user's call.
- **Dedicated question tools and table:**
  - Answers need the question ID, and `task` has no field for it.
  - One lead can have two open questions, or keep working while one waits, and a proposal can be awaiting approval. Per-lead state can't express that.
  - Declined: questions as `subagent_calls` rows (the spike), because that overloads task-call rows and keeps state in memory.
  - Declined: an `answers` parameter on `task`, which would change its schema for one caller.
- **Wake budget per lead with a session cap:** the spike's cap of 3 stalled with several leads, and its fix of 50 per user message let one lead drown the rest. A per-lead budget alone would remove the guard against a chief that keeps starting leads from its own wakes.
- **A configurable close prompt, not `/wrap`:** the installed `/wrap` is a launcher built for top-level sessions in their own herdr tab. Declined: running `/wrap` with the lead's environment patched, which would tie Anvil to one plugin's scripts.
- **The chief's `task` takes only `lead`:** everything the chief delegates should be a lead that can be named, asked, recorded and closed.
- **Wrap on close, record as you go:** a lead can be resumed after done, so a wrap at done misses later work. Per-turn wraps cost time, money and context. Recording as you go is the hub's convention, and the chief checks it because it has slipped before.

**Risks and Tradeoffs:**
- **Second window can't drive the chief:** the user has said he'd want any window to reach the same chief. The lease gives a refusal instead. If it gets in his way regularly, build the server. All chief and lead state lives in the database so it can move.
- **One crash stops every lead:** recovery is a restart plus phase 1's resume.
- **Topic file clashes:** two leads editing the same topic files (`open.md` above all) can conflict. Watch for it.
- **Shared working directory:** reads outside `~/dev/topics` may ask permission and get no LSP or repo memory file, which yolo mode hides today. If leads trip over it, build a working directory per lead.
- **Chief context growth:** watch its compaction rate. Its view stays limited to questions, reports and search hits.
- **Wrong answers:** the chief may answer something it shouldn't, and the eval had n=2 with assistant-written labels. If it's seen wrongly sending a push, deploy, delete or spend, add the Jev send-gate.
- **Old binaries skip the chief guards:** an older build that opens the chief session can write turns into it and claim a lead's notice. Replace every installed `anvil` binary (PATH, herdr panes, worktree builds) and restart every running Anvil window (herdr panes keep old code until restarted) before the first `anvil --chief`.
- **The migration stamps the shared database:** never run a branch build against the real data dir before merge; isolate it with `ANVIL_GLOBAL_DATA`, since `--data-dir` doesn't move the database.

**Success Criteria:**
- [ ] **Commands:**
  - `commands.Expand` gives the same text for `/build plans/x.md` from the TUI and from the chief's `task` (unit test).
  - `task(command="build", arguments="plans/x.md")` starts a lead whose first message is the brief, the framing line and the expansion. The lead creates a worktree and dispatches devils-advocate on the doc. The chief's history holds no expansion.
  - A lead started on `build` with empty arguments asks the chief to confirm the doc.
  - `task` with `command` set to `wrap`, `today`, `shutdown` or `reload-instance` is refused. So is an unknown name (with close matches), a broken command (with its problem), and `command` together with `resume`. A collided name (`ce:build`) works.
  - A command added on disk shows up in the chief's `<available_commands>` after `ReloadPlugins`.
  - Outside chief mode, `task`'s schema and the prompt are unchanged.
- [ ] **Interactive commands:** a lead started on `grill` asks its questions, and the chief passes each to the user without answering it.
- [ ] **Typed in the chief:**
  - Typing `/build plans/x.md` in the chief window sends a `<command_request>`, not an expansion, and the chief starts a lead with `command="build"`, `arguments="plans/x.md"`.
  - Typing `/sitrep` there sends the expansion, and the chief answers itself without starting a lead.
  - Typing `/today` there shows the info message and sends nothing to the chief (unit test on the TUI path).
  - After typing `/build plans/x.md`, ↑ restores `/build plans/x.md`, and the chat shows that line, not XML.
  - `/grill` typed with a skill chip starts a lead whose first message includes that skill. The chief's history holds the chip's name only, and ↑ restores `/grill` with its chip.
- [ ] **Compaction:** after a lead started on `build` auto-compacts, its summary holds `Started on /build plans/x.md (<location>)`.
- [ ] **Sweep:** with a lead idle and unclosed past the sweep's idle window, `/today`'s sweep wraps it. A lead with an open or proposed question is skipped. The chief session is never selected. On a database without the new tables, the sweep runs as today.

**Context Files:**
- `plans/completed/design-2026-12-05-background-task.md`: background calls, notices, liveness, recovery and wake rules.
- `internal/agent/task_tool.go`, `subagent_call.go`, `subagent_background.go`: task resolution, per-caller schemas, follow-ups and background runs.
- `internal/agent/job_events.go`, `agent.go`, `internal/jobevents/`: notice claiming and wake caps (`maxExemptWakes`).
- `internal/agent/coordinator.go`: agent build, depth, prompts (`buildPromptWithState`), tool sets (`buildToolsWithState`) and every orchestrator-name check.
- `internal/session/subagent.go`: handles and subagent identity.
- `internal/commands/` (`LoadAllCommands`, `SubstituteArgs`, `FormatExpansionXML`), `internal/ui/model/command_load.go`, `internal/agent/tools/view.go` (`skill_name` mode): how commands expand today, and the selector pattern to copy.
- `internal/lock/`, `internal/reload/reload.go`, `internal/cmd/root.go`: the lease, reload args and startup.
- `internal/agent/tools/bash.go`: the environment lead shells get.
- `internal/app/job_waker.go`, `internal/agent/admission.go`: wake eligibility and queue pause.
- `~/dev/helse/claude-essentials/anvil/commands/wrap/`: why the user's `/wrap` can't run inside a lead.
- `internal/ui/model/ui.go` (suspend, model switch, new and switch session): the busy checks and the session switches the chief window refuses.
- Spike `spike/main-session` (local, never merged): `internal/agent/spike.go` (prompts, `ask_main`, query tools), `internal/cmd/spike_chief.go` (lease), `SPIKE.md`.
