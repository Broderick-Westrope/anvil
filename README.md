# Anvil

A coding agent harness where you talk to one agent, the chief of staff. The chief briefs a lead for each piece of work, answers the leads' questions when your notes or a repo's `AGENTS.md` already settle them, and brings the rest to you. With a plugin of specialist agents installed, each lead runs its own team. You work with it in the terminal, and a macOS app shows the leads and the decisions waiting on you.

![The Anvil app: a queue of leads, a lead's question with the chief's proposal, a finished lead's review card, and an answer held five seconds for undo](./assets/gui-demo.gif)

<sub>The real app, recorded headlessly from scripted clicks against a sandbox: two fictional repos (`tally`, `ferry`), a notes folder holding one recorded retry rule, and leads that had run on Claude Haiku.</sub>

> [!NOTE]
> Anvil started as a fork of [Crush](https://github.com/charmbracelet/crush/) by Charmbracelet, Inc. It's opinionated, experimental and built for how I work. If you want your own, fork Crush and cherry-pick whatever you like from here.

## Quick start

```bash
go install github.com/Broderick-Westrope/anvil@latest
anvil            # an orchestrator session in this directory
anvil --chief    # the chief of staff
```

Pick a provider, paste an API key, and start asking. Anthropic, OpenAI, Gemini, Bedrock, Vertex, OpenRouter, Groq, local models through Ollama or LM Studio, and anything with an OpenAI- or Anthropic-compatible API all work. Anvil builds for macOS, Linux, Windows and the BSDs; on Windows there are no hosts (below), so the chief's leads stop when its window closes, and the app is macOS only.

A plain `anvil` session talks to the orchestrator, which, like each lead, hands work to specialist agents. Anvil ships none of its own; they come from [plugins](./docs/plugins.md). Install [dotagents](https://github.com/Broderick-Westrope/dotagents), the set I use, or write your own as Markdown files. The [getting started guide](./docs/getting-started.md) covers picking models, project instructions and the keys you'll use most.

## One chief, many leads

`anvil --chief` opens the chief of staff: one chief session that every `anvil --chief` window shares, run by a single background host. The chief has the same tools as any session, under your permission rules, except that its shell is a quick one (commands stop after 30 seconds) and it starts only leads. Its prompt, not its tools, steers what it does with them: it edits and commits topic notes itself, and anything beyond that or a quick check goes to a lead, a background agent named after its task (`ferry-stale-sync-lock`) that owns the work until it's closed and delegates to the specialists.

When a lead is stuck, it asks the chief. Before bringing the question to you, the chief looks for a standing answer in your notes and the `AGENTS.md` files it reads. When a rule or a decision you recorded settles it, the chief answers and cites where it says so; when nothing does, the question waits for you, usually with the chief's proposal: one key accepts it in the app, or you answer from the lead's composer in the terminal.

The prompts assume how I keep notes: a folder per topic with an entry file the chief briefs leads to read and leads record their findings in, plus a top-level `AGENTS.md`. That layout isn't documented here yet; without it, the chief has only each repo's `AGENTS.md` to settle questions from.

```mermaid
sequenceDiagram
    actor You
    participant Chief as Chief
    participant Lead as Lead (one per task)
    participant Spec as Specialists
    You->>Chief: Start three leads...
    Chief->>Lead: Brief: goal, notes to read, when to ask
    Lead->>Spec: Search, implement, review
    Lead->>Chief: ask_chief: which retry policy?
    Chief->>Chief: Check your notes and AGENTS.md files
    Chief-->>Lead: Settled: answer, citing the note
    Lead->>Chief: ask_chief: warn or refuse on takeover?
    Chief->>You: Needs you, with a proposal
    You-->>Lead: Accept (the chief is told)
    Lead->>Chief: Done: report and branch
    Chief->>You: To review
```

The chief is told to stay quiet while it works: a turn spent handling lead updates folds into one "handled 3 lead updates" line, and it closes finished leads that need nothing from you. You can still go straight to any lead. In the chief window, `ctrl+x` opens the Leads panel, grouped by what needs you, and drilling into a lead gives you its composer, where `enter` answers its open question or steers it at its next step.

![The chief window in the terminal, with the chief's summary and the Leads panel open](./assets/tui-chief.png)

<sub>A real `anvil --chief` session from the same sandbox, rendered from a tmux capture.</sub>

Hat tip to [Ryan Vogel](https://x.com/ryanvogel) and [Chris Tate](https://x.com/ctatedev) for the inspiration of a coordinator agent.

## Sessions that outlive their windows

On macOS and Linux, `anvil` is a client of a host: a headless `anvil serve` that runs every session of its directory. A bare `anvil` attaches to the directory's host and starts one if none runs, so closing the window leaves turns, background agents and leads running, and a second window in the same directory sees the same sessions live. The chief and its leads run in their own chief host.

A host stops by itself after 15 minutes with no window attached and no work left. When you install a new build, running hosts restart onto it: within a minute or two when idle, or about 5 minutes after they notice it when busy (once running shell jobs finish), and turns that were running resume in the new build. `anvil hosts` lists them. On Windows, and with `--standalone`, the agent runs in the window's own process. See the [CLI reference](./docs/cli.md#hosts).

## The app (macOS)

A native window onto every running host, built on [Rune](https://github.com/anomalyco/rune), that shows the chief's work:

- **The queue:** Needs you (questions, permission prompts and failed leads), To review (finished leads, with their PR state), Working and Stopped, plus a Chief handled fold listing what the chief answered or dismissed on its own today.
- **The decision dock:** `y` accepts the chief's proposal, `e` edits it, `a` writes your own; a permission shows its exact command with Allow once and Deny. Every send is held five seconds, and `z` takes it back.
- **The chief pane** (`\`): the chief's conversation and a composer to talk to it.
- **The review card:** a finished lead's report, its branches with PR state and checks, and Request changes, Review in Revu (`D`) or Accept and record.
- **The rest:** `⌘K` jumps to a lead or steers one with `@handle text`, `?` lists the keys, and a macOS notification tells you when something new needs you while you're away.

Install it from a clone with [Task](https://taskfile.dev) and a Rust toolchain:

```bash
git clone https://github.com/Broderick-Westrope/anvil && cd anvil
task install-gui    # builds gui/ and installs ~/Applications/Anvil.app
```

The app watches hosts but never starts them, so run `anvil --chief` first. It's new: whole transcripts and everything outside the chief's work stay in the terminal. [gui/README.md](./gui/README.md) has the details.

## Review in Revu

[Revu](https://github.com/Broderick-Westrope/revu) is my VS Code and Cursor extension for reading a branch against its parent and leaving private comments. `D` on a review card opens the lead's worktree in Revu in VS Code (not Cursor yet), and **Revu: Send Review to Anvil** sends the branch's unsent comments back through `anvil review submit`: to the lead that made the change while it runs, or otherwise to the chief, which decides what happens next.

## Why Anvil

### Specialists instead of one overloaded agent

The orchestrator (and every lead) delegates to agents with focused prompts and tools. Each agent can run on its own model, so codebase search runs on something cheap and fast while the hard reasoning gets the expensive one. You can open any of them to see the full input, output and reasoning.

### A chat you can read

Each finished turn folds its tool calls, agents and narration into one line under the reply, such as `▸ 14 tools · 2 agents · 3 hooks · 1m40s`, so the chat reads as a conversation. With the chat focused (`tab`), `space` opens a turn's actions and `A` expands or folds every turn's actions at once.

### Permissions that don't nag

Write rules like "allow `git status *`, deny `rm *`" and Anvil splits every shell command into its parts before checking them, so `git log && rm -rf /` can't sneak through on the back of an allowed command. An optional bouncer classifier answers the prompts your rules don't cover, and `anvil permissions triage` turns the calls you keep approving into rules.

### Hooks you can see

[Hooks](./docs/hooks/) are shell commands that block, approve or rewrite a tool call before it runs, or add context for the model; they're Claude Code-compatible. A tool row shows what its hooks did: `▣` for a hook that ran (coloured when it denied, halted, rewrote or failed) and `□` for one that skipped, and the drill-in gives each hook's outcome and reason.

### Sessions you don't lose

Every session lives in one global database, so history follows you across projects. Branch a conversation to try another approach without losing the first, pin a session with a note and resume it next month from any directory, or run `anvil session recover` after a reboot to reopen every window that was killed.

### Built to run many at once

If you run a dozen agents side by side, what each one holds adds up. Sessions in the same Go repo share one gopls daemon, idle language servers shut down and restart on demand, and MCP servers with huge tool lists stay out of the context (often 50k+ tokens each) until the agent asks for them.

### And the rest

- **Mermaid diagrams** render as images in terminals with Kitty graphics.
- **Skills and commands:** bundle them into plugins, or use the [Agent Skills](https://agentskills.io) you already have in `~/.claude/skills`.
- **Git worktrees** through the bundled [wtp](https://github.com/Broderick-Westrope/wtp) (`anvil wtp`).
- **[Herdr](https://herdr.dev) integration** shows which agents are working, idle or waiting on you.
- **[Terminal status and resume](./docs/terminal-status/)** tell terminals such as [Rex](https://www.superlogical.com/rex) the same, and how to reopen each window after a restart.
- **MCP** over stdio, HTTP and SSE, with OAuth.
- **No telemetry.** Anvil phones home to nobody.

## Docs

| Guide | Covers |
| --- | --- |
| [Getting started](./docs/getting-started.md) | First run, picking models, project instructions, the basics |
| [Keybindings](./docs/keybindings.md) | Every shortcut and built-in slash command |
| [CLI reference](./docs/cli.md) | `anvil --chief`, hosts, `anvil run`, sessions, permissions and the rest |
| [The app](./gui/README.md) | The macOS GUI: queue, decision dock, chief pane, review card, install |
| [Providers and models](./docs/providers.md) | API keys, subscriptions, custom and local providers |
| [Configuration](./docs/configuration.md) | Config files, context files, LSPs, MCPs, TUI and tool options |
| [Permissions](./docs/permissions.md) | Rules, chained commands, yolo mode, the bouncer |
| [Sessions](./docs/sessions.md) | Recovery, pinning, titles, [branching](./docs/sessions.md#branching) |
| [Plugins](./docs/plugins.md) | Installing plugins, writing agents, skills and commands |
| [Agents, skills and commands](./docs/extending.md) | Per-agent models, skills, custom commands |
| [Hooks](./docs/hooks/) | Running your own commands around tool calls |
| [Troubleshooting](./docs/troubleshooting.md) | Logs, memory diagnostics, clipboard |

Or just ask Anvil to configure itself; it ships with a skill for that.

## Contributing

Bug reports are welcome as GitHub issues. Please hold off on feature requests: this is a personal tool I keep public so others can learn from it. If you want something it doesn't do, fork Crush and take what you need from Anvil.

## License

Anvil is source available under the [Functional Source License, Version 1.1, MIT Future License](./LICENSE.md) (FSL-1.1-MIT). You can use, change and share it for anything except a competing commercial product or service, and each version becomes MIT-licensed two years after it's released.

---

Not part of Charm, but I still love open source :)
