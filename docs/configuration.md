# Configuration

> [!TIP]
> Anvil ships with a builtin `anvil-config` skill for configuring itself. In
> many cases you can simply ask Anvil to configure itself.

Anvil runs great with no configuration. That said, if you do need or want to
customize Anvil, configuration can be added either local to the project itself,
or globally, with the following priority:

1. `.anvil.json`
2. `anvil.json`
3. `$HOME/.config/anvil/anvil.json`
4. `$HOME/.local/share/anvil/anvil.json` (written by Anvil itself)

Configuration itself is stored as a JSON object:

```json
{
  "this-setting": { "this": "that" },
  "that-setting": ["ceci", "cela"]
}
```

As an additional note, Anvil also stores persistent data in one additional
location. Anything you set in your own config files takes precedence over what
Anvil has written here, so a model picked in the UI only sticks for settings
your config leaves unset:

```bash
# Unix
$HOME/.local/share/anvil/anvil.json   # application state
$HOME/.local/share/anvil/anvil.db     # sessions, messages, files, OAuth tokens

# Windows
%LOCALAPPDATA%\anvil\anvil.json
%LOCALAPPDATA%\anvil\anvil.db
```

If you previously used Anvil with per-project databases (stored in `.anvil/`),
they are automatically migrated into the global database on first startup.

> [!TIP]
> You can override the user and data config locations by setting:
>
> - `ANVIL_GLOBAL_CONFIG`
> - `ANVIL_GLOBAL_DATA`

After editing config or running `anvil permissions triage`, run **Reload
Config & Plugins** from the command palette (`ctrl+p`). Permission rules,
bouncer thresholds, hooks, agents, and plugins apply immediately, and model
changes apply from the next turn. Changes to MCP servers, LSPs, the
bouncer connection, and `secrets` need `/reload-instance`, and the reload
names any that are pending.

## Reloading

`/reload-instance` (or **Reload Instance** in the palette) restarts Anvil on
the `anvil` binary currently on disk, resuming the same session in the same
terminal. Unlike **Reload Config & Plugins**, it applies everything: new code,
MCP servers, LSPs, and the bouncer connection. It carries over unsent editor
text, the yolo level, the bouncer mode, `--debug`, and `--data-dir`.
Background jobs are stopped, background subagents are interrupted (each
parent gets a notice saying how to resume them, even if the reload then
fails), and attachments are dropped, so Anvil asks first when any of these
would be lost, and it refuses while a turn is running. The new
binary is checked before the old one exits; if it still fails to start, the
terminal shows a command that resumes where you were. A reload behaves like
quitting and resuming by hand: the new process starts from the environment
Anvil started with, then loads `.env` and config afresh. On Windows each
reload keeps the previous process waiting as a parent. A newer binary may
migrate the database while older instances are still running.

## LSPs

Anvil can use LSPs for additional context to help inform its decisions, just
like you would. LSPs can be added manually like so:

```json
{
  "$schema": "https://raw.githubusercontent.com/Broderick-Westrope/anvil/main/schema.json",
  "lsp": {
    "go": {
      "command": "gopls",
      "env": {
        "GOTOOLCHAIN": "go1.24.5"
      }
    },
    "typescript": {
      "command": "typescript-language-server",
      "args": ["--stdio"]
    },
    "nix": {
      "command": "nil"
    }
  }
}
```

### Shared gopls daemon

When gopls is auto-detected (no `lsp.gopls` entry in your config), Anvil
starts it with `-remote=auto`. This is gopls's built-in daemon mode: each
Anvil session spawns a small forwarder process, and they all share a single
gopls daemon. Running several sessions in the same repo costs roughly one
gopls worth of memory instead of one per session. The daemon exits on its
own about a minute after the last session disconnects.

If you configure `lsp.gopls` yourself, your args are used verbatim and no
daemon flag is added. That's also the opt-out: a minimal explicit config
gets you a private per-session gopls.

```json
{
  "$schema": "https://raw.githubusercontent.com/Broderick-Westrope/anvil/main/schema.json",
  "lsp": {
    "gopls": { "command": "gopls" }
  }
}
```

One tradeoff to know about: with a shared daemon, a gopls crash affects
every connected session at once. The `lsp_restart` tool recovers by
respawning the forwarder, which respawns the daemon.

### Idle shutdown

LSP servers that haven't been used for a while are stopped to reclaim
memory. This applies to every LSP server, not just gopls. A stopped server
restarts transparently the next time a tool needs it.

The timeout is configurable via `lsp_idle_timeout` (minutes, default `15`;
`0` disables idle shutdown):

```json
{
  "$schema": "https://raw.githubusercontent.com/Broderick-Westrope/anvil/main/schema.json",
  "options": {
    "lsp_idle_timeout": 30
  }
}
```

Known limitation: after an idle shutdown, project-wide `lsp_diagnostics`
only repopulates as files are re-opened by subsequent tool use.

## MCPs

Anvil also supports Model Context Protocol (MCP) servers through three transport
types: `stdio` for command-line servers, `http` for HTTP endpoints, and `sse`
for Server-Sent Events.

Shell-style value expansion (`$VAR`, `${VAR:-default}`, `$(command)`, quoting,
nesting) works in `command`, `args`, `env`, `headers`, and `url`, so
file-based secrets work out of the box. You can use values like `"$TOKEN"`
or `"$(cat /path/to/secret/token)"`. Expansion runs through Anvil's embedded
shell, so the same syntax works on every supported system, Windows included.

Unset variables expand to the empty string by default, matching bash. For
required credentials, use `${VAR:?message}` so an unset variable fails loudly
at load time with `message` instead of silently resolving to empty:

```json
{ "api_key": "${CODEBERG_TOKEN:?set CODEBERG_TOKEN}" }
```

Headers (both MCP `headers` and provider `extra_headers`) whose value
resolves to the empty string are dropped from the outgoing request rather
than sent as `Header:`. That keeps optional env-gated headers like
`"OpenAI-Organization": "$OPENAI_ORG_ID"` clean when the variable is unset.

Provider `extra_body` is a non-expanding JSON passthrough; put env-driven
values in `extra_headers` or the provider's `api_key` / `base_url`, all of
which do expand.

> **Security note:** `anvil.json` is trusted code. Any `$(...)` in it runs at
> load time with your shell's privileges, before the UI appears. Don't launch
> Anvil in a directory whose `anvil.json` you haven't reviewed.

```json
{
  "$schema": "https://raw.githubusercontent.com/Broderick-Westrope/anvil/main/schema.json",
  "mcp": {
    "filesystem": {
      "type": "stdio",
      "command": "node",
      "args": ["/path/to/mcp-server.js"],
      "timeout": 120,
      "disabled": false,
      "disabled_tools": ["some-tool-name"],
      "env": {
        "NODE_ENV": "production"
      }
    },
    "github": {
      "type": "http",
      "url": "https://api.githubcopilot.com/mcp/",
      "timeout": 120,
      "tool_timeout": 1800,
      "disabled": false,
      "disabled_tools": ["create_issue", "create_pull_request"],
      "headers": {
        "Authorization": "Bearer $GH_PAT"
      }
    },
    "streaming-service": {
      "type": "sse",
      "url": "https://example.com/mcp/sse",
      "timeout": 120,
      "disabled": false,
      "headers": {
        "API-Key": "$(echo $API_KEY)"
      }
    }
  }
}
```

`timeout` bounds connecting to a server. For `http` and `sse` servers,
`tool_timeout` bounds each tool call, in seconds (default 600). Their
connections can die without a word, as over a laptop sleep, and a call on a
dead one would otherwise wait until you cancel the turn. When the limit
passes, the agent is told the call may have run anyway, so it checks before
calling again. `stdio` calls have no limit: they end when the server's
process does, and long ones are usually real work.

### Tool Routing

MCP servers with many tools (Datadog, Slack, Linear) can add 50k+ tokens to
every model request. Anvil keeps them out of the tool list: by default each
server's tools reach the model in one of two ways, decided once when Anvil
starts.

- **Directly.** The server's tools are in the tool list from the first
  step. Anvil does this for a server that is connected at startup and whose
  tools come to under 12,000 bytes (about 5k tokens), so small servers stay
  fast.
- **Through the catalogue.** Everything else, including servers that are
  lazy or in error at startup. The agent gets three tools instead:
  `search_mcp_tools` finds a tool (and, with a server, returns the server's
  instructions), `describe_mcp_tool` returns its input schema, and
  `call_mcp_tool` runs it. A server's schemas never enter the tool list, so
  the prompt cache stays valid for the whole session. A deferred server
  connects on its first search.

A proxied call is the inner tool as far as everything else is concerned:
permission rules, the bouncer, `allowed_mcp`, hooks and the chat all see
`mcp_<server>_<tool>`. A permission rule such as `"mcp_datadog_*": "deny"`
blocks it whether it was listed or proxied.

`anvil_info` and the MCP palette (Ctrl+P → "MCP Servers") show each
server's route and why. Set `route` to override it:

```json
{
  "mcp": {
    "muninn": { "type": "stdio", "command": "muninn", "route": "direct" },
    "terminal": { "type": "stdio", "command": "terminal-mcp", "route": "catalogue" }
  }
}
```

| `route` | Meaning |
| --- | --- |
| `auto` (default) | Direct when connected at startup and under 12,000 bytes, else the catalogue. |
| `catalogue` | Always through the catalogue. |
| `direct` | Always in the tool list. Not allowed on a lazy server (see below). |

Routes don't change while Anvil runs: a server that grows past the limit,
reconnects or is toggled in the palette keeps its route until restart, and
`anvil_info` notes a direct server that has since grown past the limit.
Servers missing from the startup routes (Docker MCP, or one disabled in
the config at startup and connected later) are listed directly once
connected.

To take the catalogue tools away from an agent, leave the servers out of
its `mcps:`, add `"!call_mcp_tool"` (and the other two) to a negative
`tools:` list, or list them in `options.disabled_tools`.

### Lazy Loading

Add `lazy_description` to a server to defer its connection until it's
first needed. The description introduces the server to the model:

```json
{
  "mcp": {
    "datadog": {
      "type": "http",
      "url": "https://mcp.datadoghq.com/...",
      "auth": "oauth",
      "lazy_description": "Datadog monitoring, observability, and APM."
    }
  }
}
```

A lazy server goes through the catalogue and connects on its first
search. To connect it sooner, select it in the MCP palette (Ctrl+P → "MCP
Servers") and press Enter.

Routes are decided at startup, so a lazy server that was `disabled` then
isn't in the catalogue. If you re-enable it in the config and connect it
from the palette before restarting, its tools are listed directly, schemas
and all, until Anvil restarts.

A lazy server can't be routed `direct`: it isn't connected when the tool
list is fixed at startup, so Anvil refuses to load a config that sets both
`lazy_description` and `"route": "direct"`. Remove `route` to keep it lazy,
or remove `lazy_description` to connect it at startup and list its tools.

> **Changed:** lazy servers used to load whole through an `enable_mcp`
> tool, which `"route": "direct"` kept for a while. That flow is gone; the
> catalogue covers every lazy server.

### OAuth

Set `"auth": "oauth"` on an `http` or `sse` server to sign in with OAuth
instead of a static header. Anvil discovers the server's OAuth endpoints,
registers itself as a client, opens your browser, and stores the token in
its database:

```bash
anvil mcp auth linear           # sign in
anvil mcp auth linear --force   # sign in again even if the token is valid
```

You don't have to run it up front. When a server needs signing in, Anvil
shows a toast; open **MCP Servers** from the palette (`ctrl+p`), select the
server, and press `enter` to sign in without leaving the TUI. Tokens on
`http` servers refresh on their own.

Most servers need nothing more. For servers that don't support dynamic
client registration, or that need specific scopes or a fixed callback,
set these alongside `auth`:

| Key | Meaning |
| --- | --- |
| `clientId`, `clientSecret` | A client you registered with the server yourself. The secret expands `$VAR` and `$(command)`. |
| `scopes` | Scopes to request. Defaults to what the server asks for. |
| `redirectUri` | A fixed callback such as `http://localhost:3118/callback`. Defaults to a random local port. |
| `clientName` | The name Anvil registers under (default `Anvil MCP Client`). |

OAuth servers get a 30 second connection `timeout` by default instead of
10, to leave room for the token exchange.


## Ignoring Files

Anvil respects `.gitignore` files by default, but you can also create a
`.anvilignore` file to specify additional files and directories that Anvil
should ignore. This is useful for excluding files that you want in version
control but don't want Anvil to consider when providing context.

The `.anvilignore` file uses the same syntax as `.gitignore` and can be placed
in the root of your project or in subdirectories.


## Disabling Built-In Tools

If you'd like to prevent Anvil from using certain built-in tools entirely, you
can disable them via the `options.disabled_tools` list. Disabled tools are
completely hidden from the agent.

```json
{
  "$schema": "https://raw.githubusercontent.com/Broderick-Westrope/anvil/main/schema.json",
  "options": {
    "disabled_tools": ["bash", "sourcegraph"]
  }
}
```

To disable tools from MCP servers, see the [MCP config section](#mcps).

## Disabling Skills

If you'd like to prevent Anvil from using certain skills entirely, you can
disable them via the `options.disabled_skills` list. Disabled skills are hidden
from the agent, including builtin skills and skills discovered from disk.

```json
{
  "$schema": "https://raw.githubusercontent.com/Broderick-Westrope/anvil/main/schema.json",
  "options": {
    "disabled_skills": ["anvil-config"]
  }
}
```


## Desktop notifications

Anvil sends desktop notifications when:

- a tool call requires permission;
- the agent finishes its turn;
- a turn fails in a way Anvil can't recover from on its own, after its automatic
  retries (see [Sessions](sessions.md#when-the-network-or-provider-fails));
- a session has waited 10 minutes for a provider that doesn't answer.

They're only sent when the terminal window isn't focused _and_ your terminal
supports reporting the focus state.

```jsonc
{
  "$schema": "https://raw.githubusercontent.com/Broderick-Westrope/anvil/main/schema.json",
  "options": {
    "disable_notifications": false, // default
  },
}
```

To disable desktop notifications, set `disable_notifications` to `true` in your
configuration. On macOS, notifications currently lack icons due to platform
limitations.

## Context files

Anvil adds these files from the working directory to every session's
system prompt, so instructions written for other tools work as they are:

- `AGENTS.md`, `agents.md`, `Agents.md`
- `ANVIL.md`, `Anvil.md`, `anvil.md`, and their `.local.md` variants
- `CLAUDE.md`, `CLAUDE.local.md`
- `GEMINI.md`, `gemini.md`
- `.github/copilot-instructions.md`, `.cursorrules`, and every file under
  `.cursor/rules/`

Every one that exists is loaded; none takes precedence over another. A
file that two entries reach, by symlink or hard link, is loaded once,
under the entry that sorts first. Anvil doesn't look in parent
directories or in a global location, so add anything else with
`options.context_paths`. Entries add to the defaults rather than
replacing them, can be relative to the working directory or absolute
(`~` and `$VAR` expand), and a directory loads every file inside it:

```json
{
  "$schema": "https://raw.githubusercontent.com/Broderick-Westrope/anvil/main/schema.json",
  "options": {
    "context_paths": ["~/.config/anvil/AGENTS.md", "docs/agents/"]
  }
}
```

Missing files are skipped silently.

## Initialization

When you initialize a project, Anvil analyzes your codebase and creates
a context file that helps it work more effectively in future sessions.
By default, this file is named `AGENTS.md`, but you can customize the
name and location with the `initialize_as` option:

```json
{
  "$schema": "https://raw.githubusercontent.com/Broderick-Westrope/anvil/main/schema.json",
  "options": {
    "initialize_as": "AGENTS.md"
  }
}
```

This is useful if you prefer a different naming convention or want to
place the file in a specific directory (e.g., `ANVIL.md` or
`docs/LLMs.md`). Anvil will fill the file with project-specific context
like build commands, code patterns, and conventions it discovered during
initialization.

## Attribution Settings

By default, Anvil adds attribution information to Git commits and pull requests
it creates. You can customize this behavior with the `attribution` option:

```json
{
  "$schema": "https://raw.githubusercontent.com/Broderick-Westrope/anvil/main/schema.json",
  "options": {
    "attribution": {
      "trailer_style": "co-authored-by",
      "generated_with": true
    }
  }
}
```

- `trailer_style`: Controls the attribution trailer added to commit messages
  (default: `assisted-by`)
  - `assisted-by`: Adds `Assisted-by: Anvil:[ModelID]` as specified in [the convention](https://docs.kernel.org/process/coding-assistants.html#attribution)
  - `co-authored-by`: Adds `Co-Authored-By: Anvil <anvil@noreply>`
  - `none`: No attribution trailer
- `generated_with`: When true (default), adds `💘 Generated with Anvil` line to
  commit messages and PR descriptions


## TUI

Options under `options.tui`:

| Key | Default | Meaning |
| --- | --- | --- |
| `diagrams` | `true` | Render Mermaid diagrams as images. Needs a terminal with Kitty graphics; elsewhere the code block shows. |
| `mouse` | `true` | Capture the mouse for clicks and scrolling. Turn it off to let your terminal or tmux handle selection. |
| `compact_mode` | `false` | A denser layout |
| `expand_actions` | `false` | Start every turn's tool calls, agents and narration expanded above its summary line instead of folded into it (the line sits under the reply, or for a wake that wrote nothing it is a "handled N lead updates" line). Read each time a chat loads a session. Space or enter on a summary line toggles that turn; `A` in the chat and **Expand/collapse all actions** in the palette expand or fold every turn in the chat without changing this setting. |
| `diff_mode` | Automatic | `unified` or `split` diffs in permission prompts. Unset picks split on windows 140 columns or wider. |
| `transparent` | `false` | Don't paint a background. On by default in Apple Terminal. |
| `completions.max_depth`, `completions.max_items` | Unlimited | Limit how far `@` file completion walks |

`diagrams`, `compact_mode` and `transparent` take effect after
`/reload-instance`; the rest apply on **Reload Config & Plugins**.

To always show some tools' output in full rather than as one line, list
them in `options.expanded_tools` (globs work, such as `"mcp_*"`).

## Tools

| Key | Default | Meaning |
| --- | --- | --- |
| `tools.agentic_fetch.model` | The small model | `provider/model` for the web research subagent |
| `tools.agentic_fetch.reasoning_effort` | The model's default | Its reasoning effort |
| `tools.web_search.provider` | `"duckduckgo"` | Search engine for the subagent's `web_search`: `duckduckgo` (no key, rate-limited when used heavily; a block pauses it for a minute in every Anvil process), `brave` or `tavily` |
| `tools.web_search.api_key` | None | Key for `brave` or `tavily`, required for both. Expands `$VAR` and `$(command)` |
| `tools.fetch.github_token` | None | Token sent to `api.github.com` and `raw.githubusercontent.com` by `fetch`, `web_fetch` and `agentic_fetch`, which lifts GitHub's limit of 60 unauthenticated requests an hour. The fetch subagent doesn't ask before fetching, so use a fine-grained token with read-only access to public repositories |
| `tools.grep.timeout` | `"5s"` | How long a search may run |
| `tools.glob.timeout` | `"30s"` | How long a file match may run |
| `tools.ls.max_depth`, `tools.ls.max_items` | Unlimited (2 and 100 outside a git repo) | How much a directory listing returns |

## Other options

| Key | Default | Meaning |
| --- | --- | --- |
| `options.request_timeout` | `120` | Seconds a model request may go without data before it's abandoned. While a tool call's input is streaming, the limit is at least 10 minutes, since providers can hold back a large parameter until it's complete. `0` disables. |
| `options.disable_auto_summarize` | `false` | Stop Anvil summarizing long conversations when the context fills, and the chief compacting itself while idle |
| `options.branch_summary.offer` | `"ask"` | When you rewind: `ask` which summarizer to summarize the branch you left with, `always` use the default one without asking, or `never` summarize. See [Summarize the branch you left](./sessions.md#summarize-the-branch-you-left). |
| `options.auto_lsp` | `true` | Start language servers automatically from project markers like `go.mod` |
| `options.progress` | `true` | Show the terminal's progress indicator during long operations |
| `options.background_jobs.wake_on_event` | `false` | Start a turn in an idle session when one of its background shell jobs finishes. Finished background subagents wake an idle session either way, and a lead's own jobs always wake that lead |
| `options.project_directory` | `.anvil` at the git root | Where project state (logs, workspace config) lives |
| `options.disable_default_providers` | `false` | Ignore the built-in provider list and use only the providers you configure |
| `options.chief.close_prompt` | "You are being closed. Make sure everything worth keeping from this conversation is recorded in the topic files and committed, then report what you recorded." | The message `lead_close` resumes a lead with before marking it closed (`anvil --chief`; see the [CLI reference](./cli.md)). A blank value uses the default |
| `options.chief.watches` | none | Commands the chief host runs on a schedule, each `{"name": "github", "command": "...", "every_minutes": 60}`: once when it starts, then every `every_minutes` (default 60, at most a week), from your home directory, stopped after two minutes. Whatever a run prints wakes the chief with it as an update, which counts against the chief's wake budgets until you next write to it. Nothing printed tells it nothing. A failed run (a non-zero exit or the timeout) has its output discarded and goes to the log, and three in a row tell the chief once, so a command should save its state only after it prints. Entries without a `name` or `command` are skipped, and a project config in the chief's directory can add watches too. The command should print only what's new since its last run and decide its own hours. Runs happen only while the chief host is up (an open chief window, an open lead or an open ask keeps it up), and the list is read when it starts. `scripts/chief-watch-github.py` in the Anvil repo is a read-only one for GitHub review requests, comments and reviews on your open PRs, and @-mentions, run from a checkout with Python 3.9 or later on macOS or Linux, such as `python3 ~/src/anvil/scripts/chief-watch-github.py --owner tally=my-gh-login --hours 8-18 --weekdays`; see its `--help` |
| `options.links.github_owners` | none | GitHub owners for a bare `repo#12` in the GUI, in order. A repo seen under one owner in a GitHub link (a lead's PR, a URL in the chief's or a lead's text) links there; one seen under several links to the first of them listed here; one never seen links to the first owner listed. With none listed, such a reference stays text. `owner/repo#12` always links. A project config's owners come after the global config's, since lists from both are joined |
| `options.links.linear_workspace` | none | Linear workspace URL, such as `https://linear.app/acme`, that the issue keys of `options.links.linear_teams` link into in the GUI |
| `options.links.linear_teams` | none | Linear team keys, such as `ENG`, whose issue keys (`ENG-123`) link into `options.links.linear_workspace`. A team seen in a Linear issue link links to that link's workspace without being listed. A team tied to two workspaces (listed here and seen elsewhere, or seen in both) stays text, as do other keys and project keys like `P-ENG-12` |
| `options.notes_roots` | none | Folders whose git repos hold notes rather than code, such as `["~/notes"]`. A lead's commits in a repo at or under one of them leave its review card's changes, so they don't count towards it being ready to review, and show as one "Recorded" line the GUI can expand to the files. They are also the only place the chief's `note_edit` tool can edit and commit: one tracked, clean Markdown file per call, under your permission rules (`"note_edit": {"*": "allow"}` stops it asking; keep it asking for the files that steer agents by listing `"*/AGENTS.md": "ask"` and `"*/CLAUDE.md": "ask"` after it (the last matching rule wins), or `deny` to fence them off; with an enforcing bouncer that answers explicit asks, only `deny` holds). Lists from the global and project configs are joined, so a project config can widen where `note_edit` writes too |

## Secret Masking

Anvil replaces credentials with placeholders such as
`[SECRET:stripe_key:3f9a01c2d4e5f6]` in the conversation it sends to a
model: your prompts, tool calls and output, history, summaries and
subagent requests. The
chat, the database and logs keep the real values, and nothing turns a
placeholder back into its value.

It masks the credentials Anvil holds (provider keys and OAuth tokens, MCP
headers, env and tokens, the fetch and search keys, and environment
variables named like `*_TOKEN` or `*_PASSWORD`) wherever they appear, and
values shaped like vendor credentials (Stripe, GitHub, AWS, GCP, Slack,
OpenAI, Anthropic and others) or assigned to a secret-looking name.
Identifiers such as `cus_` and publishable `pk_` keys are left alone.

The agent can't write a placeholder into a file or a command: `write`,
`edit`, `multiedit`, `note_edit` and `bash` refuse it and suggest an
environment reference instead. To put a real key in a file, do it
yourself.

```json
{
  "secrets": {
    "enabled": true,
    "allow": ["my-fixture-token-value", "re:ghp_0+"]
  }
}
```

| Key | Default | Meaning |
| --- | --- | --- |
| `secrets.enabled` | `true` | Mask credentials in every model request |
| `secrets.allow` | None | Values never masked, such as sample keys in test fixtures. An entry starting with `re:` is a regular expression that must match the whole value |

The `secrets` block is only read from your user-level config, so a
repository can't turn masking off or allow its own values. Changes need
`/reload-instance`. Masking stops credentials reaching a model by
accident; it can't stop an agent that sets out to leak one, for example by
encoding it. It doesn't cover image and PDF bytes (or a text attachment
Anvil reads as binary), the model's own reasoning, tool definitions, or a
credential no rule recognises that Anvil wasn't given, and MCP tools that
write files aren't guarded. The bouncer's classifier gets its own
redaction.

Placeholders are keyed by `secrets.key`, beside the global database, so
every Anvil instance gives a value the same placeholder. Deleting it
changes every placeholder, which costs each session one prompt-cache miss.

## Environment Variables

The top-level `env` field sets environment variables at startup, before
providers are configured. This is useful for variables that affect provider
setup without needing to wrap the `anvil` command in a shell script or
export them in your shell profile:

```json
{
  "$schema": "https://raw.githubusercontent.com/Broderick-Westrope/anvil/main/schema.json",
  "env": {
    "AWS_PROFILE": "my-sso-profile"
  }
}
```

Values support the same `$VAR` and `$(command)` expansion as other config
fields, so you can reference existing environment variables or shell out for
a value.


## Hooks

See the [hook guide](./hooks/).

## Herdr

See the [Herdr guide](./herdr/).
