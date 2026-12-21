# Getting started

## Install and run

```bash
go install github.com/Broderick-Westrope/anvil@latest
anvil
```

The first run asks you to pick a provider and paste an API key. If you'd
rather use environment variables, a subscription plan, or a local model,
see [Providers and models](./providers.md).

Anvil works out of the box, but the orchestrator has nobody to delegate to
until you install a plugin with some specialist agents. Install
[dotagents](https://github.com/Broderick-Westrope/dotagents) to get a full
set, or see [Plugins](./plugins.md) to write your own.

## Pick your models

Anvil uses two models. The **large** model does the real work: it runs the
orchestrator, any agent that doesn't name its own model, and conversation
summaries. The **small** model handles cheap side jobs: session titles,
the `agentic_fetch` web research tool, and the permission bouncer's second
opinion.

Press `ctrl+l` (or `ctrl+m` in terminals that tell them apart), or pick
**Switch Model** from the command palette, then `tab` between **Large Task**
and **Small Task**. Your choice is saved for every project. Switching
mid-session keeps the conversation, so you can start a hard problem on an
expensive model and drop to a cheaper one once the plan is clear.

To pin agents to their own models, see
[Agent models](./extending.md#agent-models).

## Tell Anvil about your project

Anvil reads project instructions from files like `AGENTS.md` and
`CLAUDE.md` in the working directory, so existing ones just work. To have
Anvil write one, run **Initialize Project** from the command palette; it
explores the codebase and writes build commands, conventions and patterns
to `AGENTS.md`. See [Context files](./configuration.md#context-files) for
the full list of files it reads.

## Talking to Anvil

- `enter` sends, and `shift+enter` (or `ctrl+j`) adds a newline.
- `@` mentions a file or MCP resource, and `ctrl+f` attaches an image or
  file.
- `/` on an empty prompt lists slash commands and skills.
- `ctrl+p` opens the command palette, which is where most actions live:
  renaming, pinning and summarizing sessions, toggling thinking, reloading
  config, and more.
- `ctrl+o` writes the prompt in `$EDITOR`.

While the agent works you can keep typing; prompts queue and run in order.
Press `esc` twice to cancel the turn.

## Reading what happened

Tool calls and subagent runs collapse to one line each. Press `tab` to move
focus to the chat, move between items with `j` and `k`, and press `space`
to expand one or `l` to drill into it: a subagent's whole session, a tool's
full input and output, or a diagram at full size. `h` comes back out. On
a tool's row or in its detail, `o` opens the file it worked on, `e` opens
it in `$EDITOR`, and `r` shows it in your file manager.

A subagent that's still running can be redirected without cancelling the
whole turn. Drill into it, press `tab`, and type a message: `enter` sends
it at the subagent's next step, and `alt+i` interrupts it to start over
with your message. `esc` stops just that subagent.

The orchestrator can also start subagents in the background and keep
talking to you while they work. Their rows keep showing them running, and
each one's result arrives on its own, starting a new turn if the session
is idle. Cancelling the turn with `esc` leaves background subagents
running; drill into one and press `esc` to stop it. While any of them
runs, Anvil counts as busy: switching model or reasoning effort and
suspending are refused until they finish.

See [Keybindings](./keybindings.md) for the full list.

## Long sessions

When the context window gets close to full, Anvil summarizes the older
part of the conversation with the large model and carries on. For windows
of 200k tokens or more that happens with 20k tokens left; for smaller ones
at 20% left. Run **Summarize Session** from the palette to do it early, or
set `options.disable_auto_summarize` to `true` to turn it off. A summary
that fails (one you ran or one for a full window), such as when the provider is overloaded, leaves the
conversation as it was and shows the error in the chat; run **Summarize
Session** again to retry. If the conversation is too long for the model to
summarize at all, switch to a model with a larger context window or rewind
to an earlier message instead.

The chief of staff compacts much earlier: once its context reaches 120k
tokens and it has sat idle for 5 minutes, it keeps your last few exchanges
and a short summary, and re-reads its leads and topic files when it next
replies. Typing or sending a message stops it. Each compaction shows as one
line in the chat that opens to its summary.

## Without the TUI

`anvil run` sends one prompt and prints the answer to stdout, which makes
Anvil scriptable:

```bash
anvil run "Explain the use of context in Go"
git diff | anvil run "Write a commit message for this diff"
anvil run --model anthropic/claude-haiku-4-5 --quiet "Summarise README.md"
```

See the [CLI reference](./cli.md) for every command and flag.
