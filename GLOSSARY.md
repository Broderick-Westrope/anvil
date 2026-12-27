# Glossary

Terms used in this codebase. Code, docs and conversations use these words with these meanings.

## Background Task Call

A task call made with `run_in_background`: the tool returns the `subagent_id` at once, the subagent keeps running, and its result reaches the parent later as a **child result**, a notice delivered like job events at the parent's next step or by waking it. Only top-level sessions in the interactive TUI can make one; elsewhere the call runs in the foreground. Its `subagent_calls` row records its state, the process running it and its notice, so a crash or quit ends it with exactly one notice. A host runs the calls of the windows attached to it and stays up while any runs, so quitting such a window ends none.

- **Code:** `runSubAgentInBackground`, the registry `backgroundCalls` of running ones, each exported as an `agent.BackgroundTask` (`internal/agent/subagent_background.go`); rows listed by `session.ListPendingBackgroundCalls`; results queued as `jobevents.ChildResult`. The TUI calls them background subagents
- **Not:** job. A job is a shell command; a background task call runs a subagent.

## Bouncer

A classifier that judges whether a tool call that would otherwise prompt the user needs a human: allow it, deny it, or escalate to the prompt. It calls a System One model, and any skipped or failed assessment escalates.

- **Code:** `bouncer.Bouncer` (`internal/bouncer`), configured by `config.Bouncer`
- **Not:** permission service. The permission service owns allow-lists and prompts; the bouncer is one input to it.

## Branch

One root-to-leaf path through a session's message tree. Sending from an earlier message starts a new branch in the same session; the other branches stay reachable through `/tree`.

- **Code:** `message/tree.go`, `session.Session.LeafMessageID` marks the current branch's tip
- **Not:** a separate session. A branch never creates a new session.

## Branch Ledger

The facts a branch summary records from the abandoned branch's tool calls rather than from the model: files modified and read, and each state-changing `git`, `gh` or `wtp` command with how it ended and the SHAs and pull request URLs it printed. Later summaries carry it forward.

- **Code:** `message.BranchLedger`, `message.LedgerEvent`; built by `branchsummary.Ledger`
- **Not:** a transcript or current state. It records what was attempted and observed.

## Branch Summary

A summary of the branch the user left by rewinding, written by a summarizer agent and stored as a message under the point they rewound to, so the conversation they return to knows what the tangent changed, decided and left open. It carries a ledger built in code from the tangent's tool calls.

- **Code:** `message.BranchSummaryContent` and `message.BranchLedger` (`internal/message`), `coordinator.SummarizeBranch` (`internal/agent/branch_summary.go`), range, ledger and prompt in `internal/agent/branchsummary`, runs owned by `branchsummaries.Service` (`internal/app/branchsummaries`)
- **Not:** compaction (summary), which replaces history on the current branch to save context; a branch summary describes a different branch.

## Carried Notice

A job_event message that gives a branch the background results its path started but doesn't hold: copies of ones delivered on another branch, and ones held for it while the user was elsewhere. A result belongs to the branches whose path holds its **start**, the tool message with the result of the call that started its job; one started only on another branch is **held** there instead of landing on the current one. Anvil writes a carried notice under the leaf when the user moves to a branch, the way a branch summary is stored, and as a backstop at a turn's first step. Moving to a branch never wakes the agent.

- **Code:** `noticeRouter.carry` (`internal/agent/notice_branches.go`), called by `coordinator.CarryResults` and `turn.carryMissedResults`; starts in the `background_starts` table; each notice's sources in `message.NoticeSourcesContent`
- **Not:** branch summary, which a model writes about the branch the user left. A result *held* for another branch is not a reservation (`jobevents.Store.Holding`, which holds back a child's notices until its result is ready) or an admission hold (`coordinator.Hold`).

## Carried Prompt

A queued prompt a restart's drain took out of its session's queue and wrote to the database, with the session's handed-back steers and grants, so the process that resumes the session queues it again in order. A host stopped for good leaves them for the next host of its directory.

- **Code:** `restart.Prompt`, `restart.Store` (`internal/restart`); carried by `Coordinator.Drain` (`internal/agent/admission_drain.go`), restored by `ResumeAfterRestart` and `ResumeStranded`
- **Not:** parked prompt, which the user holds back on purpose; carried notice, which is a background result copied to a branch.

## Chief Ask

Something the chief needs from the user, a decision or an action only he can take, filed with `question_ask` as a row in his queue. It is a lead question whose lead session is the chief's own, so it shares the q-id sequence and the dock, and it is notified when created, so it never comes back to the chief as a notice, is never recovered and never holds a wake. It is never edited: the chief dismisses one and files another. His answer from the queue reaches the chief as a turn starting `About @chief (answer to ask qN)`, and the ask closes when that turn starts; an answer he gives in chat is recorded by the chief with `question_answer`. Open asks keep the chief host up, so his queue keeps showing them; they never get a chief verdict. A replaced chief's open asks stay open in the table but drop out of every listing, which goes by chief.

- **Code:** `session.LeadQuestion.IsChiefAsk`, `CreateChiefAsk`, `ResolveChiefAsk`, `ListChiefAsks`, `coordinator.questionAskTool`, `AnswerChiefAsk`, `DismissChiefAsk` (`internal/agent/lead_questions.go`), `question.dismiss`, the snapshot's `asks`
- **Not:** a note. News with no action stays in the chief's chat.

## Chief Host

The host that runs the chief session and its leads, whatever directory or executable started it. Its key is `chief` and its host lock is the chief lease, so it excludes an older standalone `anvil --chief`. Every `anvil --chief`, and any `--session` naming the chief's or a lead's session, attaches to it.

- **Code:** `hosts.ChiefKey` (`internal/hosts`), `runChiefHostClient`, `ensureChiefHost`, `vetChiefHost` (`internal/cmd/chief_host.go`), `anvil serve --chief`
- **Not:** a plain host in the chief's directory. A plain `anvil` there gets its own host, and both run side by side.

## Chief Lease

The exclusive lock on `locks/chief.lock` in the global data dir that the chief host (or an older standalone `anvil --chief`) takes before its workspace starts, so at most one process is the chief. It is the chief host's host lock. `chief.json` names the holder, so a refused start can point at it. The lease says which process is the chief; the chief mark, a `chief_session` row, says which session is, and only the lease holder writes to that session (`docs/adr/0012`).

- **Code:** `takeChiefLease`, `chiefHolder` (`internal/cmd/chief.go`); the holder sets `config.Overrides.ChiefSessionID`; the mark is read by `session.Leads.ChiefSessionID` and guarded by `session.RefuseChiefWrite`
- **Not:** task call lease, which holds one subagent's child session for one call.

## Chief of Staff

The one session the user talks to across his Anvil windows, run in the chief host and opened with `anvil --chief`. It has the tools any session has, under the user's permission rules, except that its shell is a quick one (commands stop after 30 seconds, output capped) and its `task` starts only leads; its prompt, not its tools, steers it: it edits and commits topic docs itself, keeps the shell to checks that answer a question, holds every discussion with him itself (goals, priorities, ideas, decisions), hands all real work to leads, answers their questions where a standing rule settles them, and brings the user only what needs him. It runs at depth 4, so its leads keep an orchestrator's delegation depth.

- **Code:** `coordinator.chiefMode`, `isChief`, `chiefDepth` (`internal/agent/chief.go`), `templates/chief.md`, the quick shell `tools.NewChiefBashTool` (`internal/agent/tools/bash_chief.go`); created by `session.Leads.CreateChiefSession`
- **Not:** orchestrator. The chief is the orchestrator agent in a chief process, with its own prompt section and tools. "The chief" always means this.

## Chief Watch

A command in `options.chief.watches` that the chief host runs when it starts and then every `every_minutes` (default 60), from the home directory, stopped after two minutes. Whatever a run prints reaches the chief as an update, framed as other people's words to weigh as data, and wakes it; the chief files what needs the user as an ask or a Today item and drops the rest. A run that prints nothing tells it nothing; a failed run's output is discarded and logged, and the third failure in a row tells the chief once. The command owns the rest: it prints only what's new since its last run, keeps its own state and decides its hours. `scripts/chief-watch-github.py` is one for GitHub. Runs happen only while the chief host is up, which without an open window, lead or ask is until it idles out; an update queued when the host stops is lost, though the command has already counted it as shown. Its wakes count against the chief's wake budgets like a lead's updates (per watch, until the user next writes).

- **Code:** `config.ChiefWatch`, `Options.ChiefWatches`, `App.WatchForChief`, `chiefWatch`, `App.notifyChief` (`internal/app/chief_watches.go`)
- **Not:** a job's watch (`job_output`'s pattern), and not a background job: a run belongs to no session and leaves no job to read.

## Child Session

A session linked to the session that started it: the session a subagent runs in (a task session), the one used to generate a title, or the one a branch summarizer runs in. Child sessions stay out of the session list. A session is **conversational** when it has no parent: the user talks to it directly, and what they type there is the intent for it and its subagents. Old databases may also hold child sessions made by workflow runs, which nothing in the TUI reaches any more.

- **Code:** `session.Session.ParentSessionID`, `session.Session.Conversational`, `CreateTaskSession`, `CreateTitleSession`
- **Not:** branch. A child session is a separate session; a branch is a path inside one.

## Command

A prompt defined in a `COMMAND.md` file and run as `/name args`. It can send skills with it. Under `--chief`, the chief also starts leads on commands, and a lead reads a listed one by path for a step its work calls for.

- **Code:** `commands.CustomCommand` (`internal/commands`)
- **Not:** slash command palette entry for built-in actions, MCP prompt.

## Coordinator

Builds the orchestrator and specialist agents, assembles their tools, and routes each prompt to the right session agent.

- **Code:** `agent.Coordinator` (`internal/agent/coordinator.go`)
- **Not:** orchestrator. The coordinator is code that manages agents; the orchestrator is one of the agents.

## Custom Provider

A provider the user defines in `anvil.json` that isn't in the Catwalk catalog, or any configured provider when `disable_default_providers` is set. It needs its own endpoint and models; models can be discovered from its `/models` endpoint.

- **Code:** `prepareCustomProvider`, `discoverCustomProviderModels` (`internal/config/load.go`)
- **Not:** known provider.

## Diagram Node

A chat item showing one top-level Mermaid fence from a finished assistant message, as an image where the terminal can show it and as its code block otherwise. The message stays one `message.Message`; the UI shows it as several nodes in document order. The first node is the head and keeps the message ID; the others are `<id>#<n>`.

- **Code:** `chat.DiagramItem`, `chat.NewAssistantMessageItems` (`internal/ui/chat/diagrams.go`); `graphicsFeature` (`internal/ui/model/graphics.go`)
- **Not:** a message. Lookups by message ID find the head, and branching from any node branches from the message.

## Drill-in

A view that opens on top of the chat to show one item in detail: a subagent's session, a tool call, a message's thinking, or a diagram at full size. Drill-ins stack; the one on top is the only one that may hold a full-size image.

- **Code:** `util.AgentDrillInMsg`, `util.ToolDrillInMsg`, `util.ThinkingDrillInMsg` (`internal/ui/util`), `chat.DiagramOpenMsg`; `drillInFeature`, `UI.topDrillIn` (`internal/ui/model`)
- **Not:** dialog. Dialogs ask for input; drill-ins show detail.

## Feature

In the TUI, a fork feature (one upstream Crush doesn't have) built as a type that owns its state and is routed to from `UI`'s dispatchers through one surface, instead of adding fields to `UI` and cases to its switches. Branch summaries and graphics (Mermaid diagrams and tool images) are features.

- **Code:** `feature`, `featureHost` (`internal/ui/model/features.go`, `feature_host.go`); `branchSummaryFeature` (`internal/ui/model/branch_summary.go`); `graphicsFeature` (`internal/ui/model/graphics.go`)
- **Not:** sub-component such as `Chat` or `Attachments`, which `UI` calls directly; feature flag.

## Hook

A user-defined shell command in `anvil.json` that runs before a tool call and can allow, block or rewrite it. Hooks run before permission checks, and on subagents' calls only when they set `subagents: true`. A hook that printed `{"skipped": true}` and nothing else is a skipped run: no opinion, shown with a hollow marker (`□`) instead of an executed one (`▣`) on the tool row.

- **Code:** `internal/hooks` (`HookInfo` records each run's outcome, including `Skipped`, `Context` and `Error`), applied by `hookedTool` (`internal/agent/hooked_tool.go`); markers in `internal/ui/chat/hook_marker.go`
- **Not:** callback, middleware.

## Host

A headless `anvil serve` process that runs every session of one working directory and serves them over the serve contract, so windows are clients and sessions outlive them. A plain host is keyed by executable, data directory and directory; the chief host is keyed `chief`. `anvil` attaches to its directory's host and starts one when none runs; a host stops after 15 minutes with no client and no work, and restarts in place through a drain for an upgrade.

- **Code:** `internal/hosts` (keys, `Ensure`, endpoint files), `anvil serve` (`internal/cmd/serve.go`), `runHostClient` (`internal/cmd/host.go`), `Server.ListenHost` (`internal/workspace/apiserver/listen.go`)
- **Not:** a standalone window (`--standalone`, `ANVIL_STANDALONE=1`, or Windows), which runs the agent in the TUI's process.

## Host Lock

The flock a host takes on `run/host-<key>.lock` as its first act and holds for life, passing it across a restart's exec by descriptor. A held host lock is the only proof a host exists: endpoint files and pids only say how to reach it. The chief host's lock is the chief lease.

- **Code:** `hosts.Claim`, `hosts.Running`, `lockPath` (`internal/hosts/hosts.go`)
- **Not:** `run/start-<key>.lock`, which a client holds only while it starts a host, so two clients never start the same one.

## Idle Compaction

The chief's own compaction, run while it sits idle: once its last prompt reaches 120k tokens and 5 minutes pass with no message and no draft, the job waker asks for it, and it keeps only the user's last few exchanges and a short summary, since the chief re-reads its state from `lead_list` and topic files. It yields: a prompt, an admitted wake, a hold, a drain or the user starting to type cancels it and leaves no trace. A manual Summarize Session in the chief writes the same small summary.

- **Code:** `coordinator.CompactWhenIdle` (`internal/agent/chief_compaction.go`), `sessionAgent.chiefSummaryCall` (`internal/agent/chief_summary.go`), `jobWaker.offerCompaction` (`internal/app/idle_compaction.go`), `submission.yields` (`internal/agent/admission.go`)
- **Not:** the auto-compaction near the context window (`turn.contextNearlyFull`), which stops a running turn and resumes it after summarising.

## Image Fit

Downscaling an image to a 2576px long edge where it enters a session: a user's attachment, a tool image, and any unfitted image left in stored history. Past 20 images in a request the API rejects any side over 3000px, and every retry resends the history, so one oversized image would fail every later request. The session stores the fitted image. One that can't be fitted goes out as `[Image omitted: <reason>]` instead.

- **Code:** `imagefit.Fit` (`internal/imagefit`); `fitAttachments`, `imageFitTool`, `fitHistory` (`internal/agent/image_fit.go`)
- **Not:** the TUI's resizing of an image to fit terminal cells (`internal/ui/image`), which changes only what is drawn.

## Injection

A message added to a running subagent between its steps instead of as a user prompt. Its source is `human` (a steer), `orchestrator` (a resume prompt, or a follow-up to a subagent still running) or `harness` (a continue after a transient failure or interrupt). A top-level turn, a wake or a compaction continuation resumed after a transient failure starts with a `harness` injection too. The model sees it wrapped in an `<injected_message source="…">` tag, and the stored message keeps a record of the source that compaction never summarises away.

- **Code:** `message.MessageTypeSubagentInjection`, `message.InjectionContent` (`internal/message/injection.go`)
- **Not:** queued prompt, which only runs after the current run ends. Job notices are also mid-run messages but have their own type.

## Job

A long-running shell command moved to the background, with output the agent can read later. Its **origin** says how it got there: **explicit** when the agent asked for `run_in_background`, **auto** when a foreground command was still running at its auto-background threshold.

- **Code:** `internal/shell/background.go`, persisted by `internal/jobstore`; origins are `shell.JobOrigin`
- **Not:** task. A task call runs a subagent.

## Known Provider

A provider from the Catwalk catalog. The user's config for it can override its endpoint, API key and models, and it is used only when it has the credentials its kind needs (an API key, OAuth, AWS or Vertex credentials, or an Azure endpoint).

The `disable_default_providers` option and its error message call known providers "default providers".

- **Code:** `prepareKnownProvider`, `knownProviderCompletions` (`internal/config/load.go`)
- **Not:** catalog provider, custom provider.

## Lazy MCP

An MCP server with `lazy_description` set. It doesn't connect at startup, goes through the MCP catalogue, and connects on its first search. It can't be routed `direct` (see `docs/adr/0008`).

- **Code:** `MCPConfig.IsLazy` (`internal/config/config.go`), `mcp.StateDeferred`
- **Not:** disabled MCP. A disabled MCP is off for every session.

## Lead

A background child of the chief that owns one piece of work, from its start until it's closed. It runs the orchestrator's prompt and tools plus a lead section, the commands it can follow by path, and `ask_chief`, delegates to every specialist, and is named by a handle drawn from its task description (`herdr-env-leak`). The chief starts it on a brief or a command and steers it by resuming it; the user can open it and talk to it directly.

The chief gives it a label of at most 8 words when it starts it, which clients show as the lead's sheet title (queue rows show a status line instead); leads from before labels show their session's title.

A lead whose call completed keeps its own background jobs, unlike other subagents, whose jobs go to their parent: it is **waiting** while any still runs, and a job's end or watch match wakes the lead, not the chief, which hears only the lead's next report. After any other end, or a close, its jobs go to the chief or are killed.

A lead also keeps what the user **asked** that led the chief to start it: the user's prompt as typed or answer to a chief ask that started the chief's run, or, when one lead's report alone woke the run and that report's call took nothing from the user (no message or answer of his), that lead's asked, via that lead. It's none whenever the run may have been acting on something else (any other notice but a closed lead's, a question, a job, several leads, a prompt the user didn't type), since no "You asked" beats a wrong one.

- **Code:** `config.AgentLead`, `session.Lead`, `session.ChiefLead` and its `State` (`internal/session/chief_leads.go`), the `leads` table; waiting: `settleLeadJobs` (`internal/agent/job_handoff.go`), `WakeLead` (`internal/agent/lead_job_wakes.go`); asked: `session.LeadAsked`, `askedRun` and `coordinator.leadAsked` (`internal/agent/lead_asked.go`), `QueuedInput.Untyped` and `Forwarded`, `jobevents.ChildResult.Unsteered`, `api.LeadAsked`
- **Not:** specialist. A lead's specialists work under it; the chief starts only leads.

## Lead Close

The last call of a lead: `lead_close` resumes it in the background with the close prompt to record and commit what's worth keeping. The call's end-of-call write marks the lead closed only when the call completed and no question kept it open: one asked during the close (newer than the lead's newest question when the close started) or one still open or proposed. A closed lead can't be resumed.

- **Code:** `leadCloseTool`, `endCallRow` (`internal/agent/lead_close.go`), `session.Leads.EndLeadCloseCall`
- **Not:** `/wrap`, which launches its own run for a top-level session; archive, which doesn't exist.

## Lead Question

A question a lead asks the chief with `ask_chief`, stored with its state: open, proposed, answered or dismissed. Its notice reaches the chief exactly once, by claiming `lead_questions.notified_at` in the transaction that stores the notice (`noticeRouter.store`). An answer or dismissal stays in flight (`answer_sent_at`) until the lead's session persists the message carrying it, and goes back to the question when it never does. Its chief verdict is the chief's first action on it (answered, proposed or dismissed) with the reason given, which says whether the chief settled it alone; a person's answer never sets it, and an answer that comes back unread clears it.

- **Code:** `session.LeadQuestion`, `internal/agent/lead_questions.go`, the `lead_questions` table
- **Not:** follow-up. An answer reaches a running lead as a follow-up, but the question is its own row with its own state.

## MCP Route

How one MCP server's tools reach the model for the life of the process: `direct` (in the tool list) or `catalogue`. Set by the server's `route`, or under `auto` by the size of its tools in the startup snapshot.

- **Code:** `mcpRoutes`, `deriveMCPRoutes` (`internal/agent/mcp_routes.go`), `mcp.StartupSnapshot`
- **Not:** connection state. A catalogue server can be connected, deferred or in error.

## MCP Tool Catalogue

The three tools (`search_mcp_tools`, `describe_mcp_tool`, `call_mcp_tool`) through which an agent finds and runs the tools of catalogue-routed MCP servers, whose schemas never enter the tool list. A proxied call runs as the inner tool, under its `mcp_<server>_<tool>` name.

- **Code:** `NewCatalogueTools` (`internal/agent/tools/catalogue.go`), `agentMCPTools` (`internal/agent/mcp_tools.go`)
- **Not:** lazy loading through `enable_mcp`, which put a whole server in the tool list until it was removed (`docs/adr/0008`).

## Memory Monitor

The background loop that samples Anvil's memory every few seconds, persists each sample under the project's `logs/memory`, captures heap and goroutine profiles when the capture policy asks, and logs a status line.

- **Code:** `memoryMonitor` (`internal/app/memlog.go`)
- **Not:** memory recorder. The recorder only writes samples and profiles to disk; the monitor decides when.

## Network Wait

What a run does after a network failure, before it resumes: it probes the provider every few seconds, then every minute, until a connection gets through, however long that takes. The resume that follows is a **free resume**: it doesn't count toward the run's resume budget (`maxTransientResumes`), up to 20 a run. Only interactive sessions wait; `anvil run` doesn't. A refused connection isn't a network failure here.

- **Code:** `coordinator.waitForNetwork`, `networkWaiter` (`internal/agent/network_wait.go`); the budget is `resumeBudget` and `nextResume` (`internal/agent/run_retry.go`)
- **Not:** fantasy's step retries, which come first and are always counted; a counted resume, which waits out a fixed backoff instead.

## Orchestrator

The main agent the user talks to. It handles small tasks itself and delegates the rest to specialist agents through the `task` tool.

- **Code:** `config.AgentOrchestrator`, `templates/orchestrator.md.tpl`
- **Not:** coder, coordinator.

## Orphaned Tool Call

A tool call with no result whose step is no longer running, left behind by a crash or a killed process. It shows no timer and is answered only in the model's history.

- **Code:** detected with `Coordinator.IsStepRunning`; recovered for the model by orphan recovery in `internal/agent/agent.go`
- **Not:** a canceled call, which gets an error result.

## Parked Prompt

A prompt the user keeps to send later in the session, outside the queue: it never runs until they send it from the queue dialog, and it survives `/reload-instance` without its files.

- **Code:** `queueControls.parked` (`internal/ui/model/queue_controls.go`), `reload.ParkedItem`
- **Not:** queued prompt, which runs on its own once the session is free; draft, which is what's in the composer.

## Plugin

A directory with an `anvil-plugin.json` manifest that supplies skills, commands and agents.

- **Code:** `plugin.Plugin` (`internal/plugin`)
- **Not:** MCP server, extension.

## Queue Pause

A hold on a session's queued prompts, set by the user's toggle, by editing a queued prompt, or by a failed turn or a cancel (double Esc, the usual way in), that lasts only while a queued prompt or an open edit is left for it to protect. Wakes, silent work, continuations and the user's own send on an idle session still run.

- **Code:** `userQueue.paused` (`internal/agent/admission_queue.go`), `Coordinator.SetQueuePaused`
- **Not:** `Coordinator.Pause`, which stops all runs for a reload; an admission hold (`reserve`/`hold`), which stops any run in a session for a branch summary.

## Queued Prompt

A prompt the user sent while their session was busy. It waits in admission and runs as its own turn once the session is free and the queue isn't paused; the user can edit, delete, reorder or park it from the queue dialog.

- **Code:** `submission` with `isUserPrompt`, `QueuedItem` (`internal/agent/admission*.go`)
- **Not:** injection or steer, which reach a run mid-turn; continuation, silent work and awaited turns, which share the queue but aren't the user's to see or change.

## Run

One task call of a lead or specialist, seen from its session: the first run starts it and each resume (the chief's, a question's answer, a job wake, a close) adds one, so a lead resumed twice has three runs. A branch window lists every run of its session and attributes each message to one, the first run owning the branch up to the first resume injection and each resume owning from its injection to the next.

- **Code:** `subagent_calls` rows of the session (`session.ListSubagentCalls`); attributed by `runIndex` (`internal/workspace/apiserver/message_window.go`) and sent as `api.LeadRun`
- **Not:** turn (one pass of the agent loop inside a run), attempt (one try within a run, ended by a failure or an interrupt).

## Runner Claim

A `session_runners` row saying which live process runs a session, so a session runs in at most one process across hosts, standalone windows and `anvil run`. Admission claims it by conditional insert before admitting top-level work and releases it once the session has nothing running or queued; a stale claim is judged with `jobstore.InstanceDead`. Work in a session another live process holds fails with `wrong_host`.

- **Code:** `admission.claimRunner` (`internal/agent/admission.go`), `agent.WrongHostError` (`internal/agent/errors.go`), `internal/db/sql/session_runners.sql`
- **Not:** task call lease, which holds one subagent's child session for one call.

## Secret Placeholder

What a model sees in place of a credential: `[SECRET:<kind>:<tag>]`, where the tag is a keyed hash of the value (so one value always gets the same placeholder) followed by a check that only the install's key can produce. Nothing turns a placeholder back into its value; the write guard refuses writes and commands that hold one with a valid check.

- **Code:** `secrets.Detector` (`internal/secrets`), applied by `secretMaskModel` (`internal/agent/secret_mask.go`); the guard is `secretGuardTool` (`internal/agent/secret_guard.go`)
- **Not:** `[REDACTED]`, which `bouncer.Redact` writes before System One calls and which carries no tag.

## Reflog Tag

The marker an Anvil shell puts on the HEAD reflog entries of git commands that make commits: `GIT_REFLOG_ACTION=<command> anvil[<root session id>]`. A lead's shells and its specialists' have the lead as their root, so the server reads a lead's own commits from the entries its tag marks, across every worktree of the repo.

- **Code:** `shell.ReflogTag`, `reflogTagHandler` (`internal/shell/reflog_tag.go`), `changeReader.commitsIn` (`internal/workspace/apiserver/own_commits.go`)
- **Not:** git's own reflog action, which checkouts and resets keep; or the lead's branch against a base, which is what a lead's changes were before.

## Resume Marker

The row a turn writes when a restart's drain stops it, recording what its resume needs (leaf, model, the tool calls it deferred, whether its last step finished). The process that takes over the instance, or the next host for the session's directory once that instance is dead, resumes the turn from it. A marker the table refuses is held in memory instead; the drain then fails, so the turn resumes in the same process, and the next drain writes it to the table first.

- **Code:** `restart.Marker`, `restart.Store.SaveMarker`, `restart.Store.FlushHeld` (`internal/restart/store.go`), the `resume_markers` table; resumed by `ResumeAfterRestart` and `ResumeStranded`
- **Not:** an interrupted turn, which a crash or a cancel ends with no marker and nothing resumes.

## Root Session

The user's top-level session that a subagent's work belongs to; for a session that isn't a subagent's, the session itself. Hooks get it as `root_session_id`, and hooks and `bash` as `ANVIL_ROOT_SESSION_ID`.

- **Code:** `tools.RootSessionIDContextKey`, `tools.RootSessionOrCurrent` (`internal/agent/tools`)
- **Not:** parent session, which for a nested subagent is the subagent that started it.

## Session

A conversation between the user and an agent, stored with its message tree, usage and todos. Sessions are stored in one global database and remember the directory they started in.

- **Code:** `session.Session` (`internal/session`)
- **Not:** chat, thread, conversation.

## Side Call

A model request made beside a session's turns: a summary, a session title, or a one-shot small-model completion such as a bouncer review. Its request is framed like a turn's, through the same `frameMessages`, and its step usage is recorded, but it has no tools, except the chief's warm summary, which sends the chief's tools (refusing to run) so it matches the cached prefix.

- **Code:** `sideCall` (`internal/agent/side_call.go`); request framing in `frameMessages` (`internal/agent/anthropic_oauth.go`)
- **Not:** turn, subagent. A subagent runs full turns in a child session.

## Skill

Knowledge or a procedure in a `SKILL.md` file that an agent loads into its conversation when needed. An **unlisted** skill (`unlisted: true`) is left out of the agent's catalog and loads only when something names it.

- **Code:** `skills.Skill` (`internal/skills`)
- **Not:** command, tool.

## Specialist Agent

An agent defined in an agent `.md` file, built in or from a plugin, with its own model, tools and prompt. The orchestrator delegates to it, and it runs in a child session.

- **Code:** built by the coordinator, prompt from `templates/specialist.md.tpl`
- **Not:** subagent. A specialist agent is the definition; a subagent is one instance of it running in a child session. A summarizer agent is defined the same way but is never delegated to.

## Steer

A message a human sends a running subagent from its drill-in view. It's delivered at the subagent's next step boundary; interrupt+steer also cuts off the current attempt so the task call continues with it. A steer the call ends without delivering goes back to the human.

- **Code:** `subagentLease.steer` (`internal/agent/subagent_lease.go`), `subagentSteer` (`internal/ui/model/subagent_steer.go`)
- **Not:** queued prompt, resume, steer row. Only the orchestrator resumes a subagent.

## Steer Row

The chat row of a task call that only delivers its prompt to a subagent that already exists: a follow-up queued for a running one, or a background resume of a stopped one. It reads "Steer → <subagent>" with the delivery and a preview of the message, never the call as completed, and its drill-in shows the whole message and links to the subagent's session. The word is the user's view of the chief or orchestrator messaging a subagent; in the agent layer these are follow-ups and resumes.

- **Code:** `steerKind`, `renderSteer`, `buildSteerDetailItems` (`internal/ui/chat/agent_steer.go`); delivery from `agent.TaskResponseMetadata`
- **Not:** steer, the human's message from a subagent's drill-in. A task call that runs the subagent in the foreground keeps its ordinary card.

## Step

One model request inside a turn, with the assistant message it creates and the tool results that follow. A step is running from when `prepareStep` creates its assistant message until the next step starts or the run ends.

- **Code:** `turn.prepareStep`; running steps are tracked by assistant message ID in the coordinator's `runningSteps` (`Coordinator.IsStepRunning`)
- **Not:** turn. A turn has one or more steps.

## Step Usage

One recorded model response with its normalised token counts, price and request fingerprints, used to study prompt caching.

- **Code:** `step_usage` table, `internal/agent/cacheusage`

## Subagent

One instance of a specialist agent running in a child session for task calls. It keeps its child session, so the orchestrator can resume it with a follow-up. Its handle, the `subagent_id`, names it to the session that spawned it: `<agent type>-<hex suffix>`, unique per parent.

- **Code:** `session.Subagent`, the `subagents` table (`internal/session/subagent.go`)
- **Not:** specialist agent (the definition), child session (the storage, which title generation and branch summaries also use).

## Summarizer Agent

An agent marked `branch_summarizer: true` in its frontmatter, which the user can pick to write a branch summary when they rewind. Anvil ships `branch-summarizer`, and plugins can add their own. It runs with at most the read-only tools `view`, `grep`, `glob` and `ls`, and it is never a delegation target.

- **Code:** `prompt.AgentMD.BranchSummarizer`, `coordinator.BranchSummarizers`; built-in prompt in `internal/agent/templates/agents/branch-summarizer.md`
- **Not:** specialist agent, which the orchestrator delegates to.

## Task Call

One call of the `task` tool: it either starts a new subagent or resumes one. It holds a lease on the subagent's child session for its whole life, including automatic resumes after transient failures, and its result always ends with the `subagent_id`. A resume of a subagent another call is running becomes a **follow-up** to that call instead.

- **Code:** `taskCall`, `runSubAgent` (`internal/agent/subagent_call.go`), linked to its child session in the `subagent_calls` table
- **Not:** turn (one model run inside a task call), attempt (one run within the call, ended by a failure or an interrupt).

## Task Call Lease

The exclusive hold a task call has on its subagent's child session. A second task call for the same subagent never runs alongside it: a resume queues its prompt on the lease as a follow-up, delivered at the subagent's next step. It carries the human's pending steers, the orchestrator's follow-ups and the cancels for the call and its current attempt. Follow-ups a call ends without delivering are kept for the subagent's next lease (a restart carries them), except a lead close's.

- **Code:** `subagentLease`, `subagentLeases` (`internal/agent/subagent_lease.go`)
- **Not:** admission ownership, which covers one run and queues competing submissions.

## Today

The user's focuses for the day, in priority order: the chief's own `todos` list, which it seeds from each `/today` brief or replan and updates as leads finish. Each item's content names the leads, questions and PRs it concerns and its active form is the next step. The GUI pins it above the queue and badges each row an open item mentions; the TUI's chief window calls its todo pill Today. The chief's harness drops the generic todo nudges, and its compaction appends the list to the summary so the chief can keep editing it.

- **Code:** `tools.WithToday`, `coordinator.todosTool` (`internal/agent/chief.go`), `todaySection`, `todayAfterCompaction` (`internal/agent/chief_summary.go`), `gui/src/today.rs`
- **Not:** the day file (`days/<date>.md`), the plan as written; Today is the live one.

## Tool Access

Which tools an agent may use: built-in tools by its `allowed_tools` filter and the global `disabled_tools` list, MCP tools and the MCP catalogue by its `allowed_mcp` map. The job tools come with bash. A positive `allowed_tools` list naming only built-ins keeps the catalogue; `disabled_tools` or a `!name` entry in a negative list removes it.

- **Code:** `toolAccess` (`internal/agent/tool_access.go`)
- **Not:** permissions. Tool access decides which tools the model sees; the permission service decides whether one call may run.

## Tool Image

An image a tool result carries as base64 data with an `image/*` type, from `view` or an MCP tool. It is drawn at its stored size, after image fit, as the Output of the tool's drill-in, by the bitmap producer of the graphics cache; the chat shows only its "Loaded Image" line.

- **Code:** `toolDetailOutputItem`, `chat.ImageRenderer`, `chat.ImageOpenMsg`, `chat.ImageCopyMsg` (`internal/ui/chat/tool_image.go`); `producerBitmap`, `renderBitmap`, `copyBitmap` (`internal/ui/model/tool_image.go`)
- **Not:** an attachment, which the user adds to a prompt; a diagram node.

## Turn

One pass of the agent loop for a prompt: the steps between the user's message (or a job wake) and the end of the agent's reply. Each step is one model request, its assistant message, and the tool results that follow.

- **Code:** `agent.turn` (`internal/agent/turn.go`), which holds a turn's state and implements the stream callbacks; `usageKindTurn` marks its rows in `step_usage`
- **Not:** step. A turn has one or more steps.
- **Not:** run, which is one task call of a lead or specialist and can hold many turns.

## Turn Fold

How the chat hides a turn's actions: everything in the turn before its latest assistant text (tool rows, agent rows, injected notices, earlier narration) collapses into one summary line under that text, which space, enter or a click expands in place. Notices and steers injected mid-run stay in the turn they arrive in. A silent wake (a turn started by a notice that ended with no text and no message from a person) folds whole, notice included, into a line such as "handled 3 lead updates", which opens below it. An expanded turn keeps its line directly under the reply, which is what sets the reply apart from the rows above it. `A` expands or folds every turn at once, and `tui.expand_actions` starts turns expanded.

- **Code:** `chat.FoldTurns` (`internal/ui/chat/turn_fold.go`), `chat.TurnSummaryItem` (`internal/ui/chat/turn_summary.go`), applied and toggled by `Chat` (`internal/ui/model/chat_fold.go`: `toggleTurn` for one turn, `ToggleAllFolds` for `A` through `foldToggle` in `internal/ui/model/fold_toggle.go`)
- **Not:** compaction, which rewrites history (a compaction is a fold of its own, `chat.CompactionItem`, and always starts a turn); the item-level expand of a tool row's output.

## Workspace

The set of operations a frontend (the TUI or the CLI) performs against a running Anvil instance.

- **Code:** `workspace.Workspace` (`internal/workspace`), implemented in process by `AppWorkspace` and over the serve contract by `remote.Workspace`
- **Not:** working directory, project.

## Write Gate

The write tool's refusal to overwrite a file whose current content the session hasn't seen, either because it was never read or because it changed on disk since. The refusal shows the model the current content, so it counts as a read and an immediate retry goes through. Empty files are never refused, since overwriting one loses nothing.

- **Code:** `writeGate` (`internal/agent/tools/write.go`), backed by content hashes in `filetracker.Service`
- **Not:** permission check. The gate runs before the write permission request.
