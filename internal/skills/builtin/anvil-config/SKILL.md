---
name: anvil-config
description: Use when the user needs help configuring Anvil — working with anvil.json, setting up providers, configuring LSPs, adding MCP servers, managing skills or permissions, or changing Anvil behavior.
---

# Anvil Configuration

Anvil uses JSON configuration files with the following priority (highest to lowest):

1. `.anvil.json` (project-local, hidden)
2. `anvil.json` (project-local)
3. `$XDG_CONFIG_HOME/anvil/anvil.json` or `$HOME/.config/anvil/anvil.json` (global)
4. `$HOME/.local/share/anvil/anvil.json` (state Anvil writes itself, such as UI-selected models and OAuth tokens; anything set in the files above overrides it)

## Basic Structure

```json
{
  "$schema": "https://raw.githubusercontent.com/Broderick-Westrope/anvil/main/schema.json",
  "models": {},
  "providers": {},
  "mcp": {},
  "lsp": {},
  "hooks": {},
  "options": {},
  "permissions": {},
  "tools": {}
}
```

The `$schema` property enables IDE autocomplete but is optional.

## Shell Expansion

Anvil runs selected string fields through an embedded bash-compatible
shell at load time, so values can pull from env vars, files, or helper
commands.

Supported constructs (match the `bash` tool):

- `$VAR` and `${VAR}`
- `${VAR:-default}`, `${VAR:+alt}`, `${VAR:?message}`
- `$(command)` with full quoting and nesting
- Single- and double-quoted strings, escapes

Default semantics match bash: an unset variable expands to an empty
string, no error. A failing `$(command)` is always a hard error. For
required credentials, use `${VAR:?message}` so a missing variable
fails loudly at load time with your message.

```json
{ "api_key": "${CODEBERG_TOKEN:?set CODEBERG_TOKEN}" }
```

### Which fields expand

| Surface                                             | Expansion |
| --------------------------------------------------- | --------- |
| Provider `api_key`, `base_url`, `api_endpoint`      | yes       |
| Provider `extra_headers`                            | yes       |
| Provider `extra_body`                               | **no**    |
| MCP `command`, `args`, `env`, `headers`, `url`      | yes       |
| LSP `command`, `args`, `env`                        | yes       |
| Hook `command`                                      | runs via `sh -c`, not the resolver |

`extra_body` is a JSON passthrough. If you need env-driven values in
a request body, put them in `extra_headers`, `api_key`, or
`base_url` instead.

### Empty-resolved headers are dropped

When a header value resolves to the empty string (unset variable,
`$(echo)`, or literal `""`), the header is omitted from the
outgoing request. This keeps optional env-gated headers like
`"OpenAI-Organization": "$OPENAI_ORG_ID"` working cleanly when the
var isn't set. Applies to MCP `headers` and provider `extra_headers`.

### Security note

`anvil.json` is trusted code. Any `$(...)` in it runs at load time
with the invoking user's shell privileges, before the UI appears.
Don't launch Anvil in a directory whose `anvil.json` you haven't
reviewed.

## Common Tasks

- Add a custom provider: add an entry under `providers` with `type`, `base_url`, `api_key`, and `models`.
- Disable a builtin or local skill: add the skill name to `options.disabled_skills`.
- Add an MCP server: add an entry under `mcp` with `type` and either `command` (stdio) or `url` (http/sse).

## Model Selection

```json
{
  "models": {
    "large": {
      "model": "claude-sonnet-4-20250514",
      "provider": "anthropic",
      "max_tokens": 16384
    },
    "small": {
      "model": "claude-haiku-4-20250514",
      "provider": "anthropic"
    }
  }
}
```

- `large` is the primary coding model; `small` is for summarization.
- Only `model` and `provider` are required.
- Optional tuning: `reasoning_effort`, `think`, `max_tokens`, `temperature`, `top_p`, `top_k`, `frequency_penalty`, `presence_penalty`, `provider_options`.

The `agentic_fetch` tool runs a web-research sub-agent on the `small`
model by default. To give it its own model, set `tools.agentic_fetch`:

```json
{
  "tools": {
    "agentic_fetch": {
      "model": "anthropic/claude-haiku-4-5",
      "reasoning_effort": "low"
    }
  }
}
```

`model` uses `provider/model` format. An invalid value logs a warning and
falls back to `small`. Check the resolved model with `anvil_info`.

Its `web_search` tool scrapes DuckDuckGo by default, which rate-limits
heavy use; after a block every Anvil process skips it for a minute. To use
a search API instead, set `tools.web_search` (`provider` is `brave` or
`tavily`, and `api_key` is required for both). To lift GitHub's
unauthenticated rate limit on `api.github.com` and
`raw.githubusercontent.com`, set `tools.fetch.github_token`. The fetch
sub-agent runs without permission prompts, so use a fine-grained token with
read-only access to public repositories, not `gh auth token`:

```json
{
  "tools": {
    "web_search": { "provider": "brave", "api_key": "$BRAVE_API_KEY" },
    "fetch": { "github_token": "$ANVIL_GITHUB_TOKEN" }
  }
}
```

## Custom Providers

```json
{
  "providers": {
    "deepseek": {
      "type": "openai-compat",
      "base_url": "https://api.deepseek.com/v1",
      "api_key": "$DEEPSEEK_API_KEY",
      "models": [
        {
          "id": "deepseek-chat",
          "name": "Deepseek V3",
          "context_window": 64000
        }
      ]
    }
  }
}
```

- `type` (required): a hosted API type (`openai`, `openai-compat`, `openrouter`, `vercel`, `anthropic`, `google`, `azure`, `bedrock`, `google-vertex`) or a local provider type (`llamacpp`, `omlx`, `lmstudio`, `litellm`, `ollama`)
- `api_key`, `base_url`, `api_endpoint`, and `extra_headers` are shell-expanded (see [Shell Expansion](#shell-expansion)).
- `extra_body` is a JSON passthrough and is **not** expanded.
- Additional fields: `disable`, `system_prompt_prefix`, `extra_headers`, `extra_body`, `provider_options`.

## LSP Configuration

```json
{
  "lsp": {
    "go": {
      "command": "gopls",
      "env": { "GOPATH": "$HOME/go" }
    },
    "typescript": {
      "command": "typescript-language-server",
      "args": ["--stdio"]
    }
  }
}
```

- `command` (required), `args`, `env` cover most setups.
- `command`, `args`, and `env` values are shell-expanded (see [Shell Expansion](#shell-expansion)).
- Additional fields: `disabled`, `filetypes`, `root_markers`, `init_options`, `options`, `timeout`.

### gopls Daemon Sharing

When gopls is auto-configured (no `lsp.gopls` entry in `anvil.json`), Anvil starts it with `-remote=auto` so concurrent Anvil sessions share a single gopls daemon. If you configure `lsp.gopls` yourself, your `args` are used verbatim. To opt out of daemon sharing, provide a minimal explicit config:

```json
{
  "lsp": {
    "gopls": { "command": "gopls" }
  }
}
```

Note: because the daemon is shared, a gopls crash affects all connected sessions until the next restart.

## MCP Servers

```json
{
  "mcp": {
    "filesystem": {
      "type": "stdio",
      "command": "node",
      "args": ["/path/to/mcp-server.js"]
    },
    "github": {
      "type": "http",
      "url": "https://api.githubcopilot.com/mcp/",
      "headers": {
        "Authorization": "Bearer $GH_PAT"
      }
    }
  }
}
```

- `type` (required): `stdio`, `sse`, or `http`
- `command`, `args`, `env`, `headers`, and `url` are shell-expanded (see [Shell Expansion](#shell-expansion)).
- Additional fields: `env`, `disabled`, `disabled_tools`, `enabled_tools`, `timeout`, `lazy_description`, `route`.
- `route` (`auto`, `catalogue` or `direct`, default `auto`) says how the server's tools reach the model. Under `auto`, a server that's connected at startup with tools under 12,000 bytes is listed directly; every other server, including any with `lazy_description`, is reached through the `search_mcp_tools`, `describe_mcp_tool` and `call_mcp_tool` catalogue, so its schemas never enter the tool list. `anvil_info` shows each server's route and why. Prefer this to narrowing a large server with `enabled_tools`.
- `lazy_description` defers the server's connection until first use and introduces it to the model. A lazy server goes through the catalogue, and Anvil refuses to load a config that also sets `"route": "direct"` on it.

## Options

```json
{
  "options": {
    "skills_paths": ["./skills"],
    "disabled_tools": ["bash", "sourcegraph"],
    "disabled_skills": ["anvil-config"],
    "tui": {
      "compact_mode": false,
      "diff_mode": "unified",
      "transparent": false,
      "mouse": true,
      "diagrams": true,
      "diagram_fix": true
    },
    "auto_lsp": true,
    "debug": false,
    "debug_lsp": false,
    "attribution": {
      "trailer_style": "assisted-by",
      "generated_with": true
    }
  }
}
```

> [!IMPORTANT]
> The following skill paths are loaded by default and DO NOT NEED to be added to `skills_paths`:
> `.agents/skills`, `.anvil/skills`, `.claude/skills`, `.cursor/skills`

Other options: `context_paths`, `progress`, `disable_notifications`, `disable_auto_summarize`, `disable_provider_auto_update`, `disable_default_providers`, `project_directory`, `initialize_as`, `lsp_idle_timeout`, `request_timeout`.

- `tui.diagrams`: Render Mermaid fences in assistant messages as images where the terminal supports Kitty graphics (default `true`). Set `false` to keep them as code blocks and never load the renderer. Changing it needs a restart.
- `tui.diagram_fix`: When a reply ends with Mermaid diagrams that don't render, ask the model for one more turn with only the corrected diagrams (default `true`). Needs `tui.diagrams`. Set `false` to skip the extra turn. Changing it needs a restart.
- `lsp_idle_timeout`: Minutes of inactivity before an idle LSP server is stopped and its memory reclaimed (default `15`, `0` disables). Stopped servers restart transparently on next use. Known limitation: after an idle shutdown, project-wide `lsp_diagnostics` repopulates only as files are re-opened by subsequent tool use.
- `request_timeout`: Seconds each LLM request may run (default `120`, `0` disables). Streams time out only after this long with no data, so a slow but active response is never cut off. While a tool call's input is streaming the limit is at least 10 minutes, since providers can hold back a large parameter (such as a file's content) until it's complete; non-streaming calls (titles, summaries) get a hard deadline. A timed-out request is not retried and ends the turn with "Request timed out". Raise it for local models or providers with long silent reasoning pauses.
- `tui.mouse`: Mouse capture for clicks, scrolling and in-app selection (default `true`). Set `false`, or use the palette's "Disable Mouse", to let the terminal or tmux handle selection and copy/paste natively; keyboard navigation and keyboard selection still work.

## Hooks

Hooks are user-defined shell commands that fire on agent events. Currently only `PreToolUse` is supported, which runs before a tool is executed.

This section covers configuring hooks. For writing or debugging a hook script (output envelope, input rewriting, halting, examples), load the **anvil-hooks** skill: it is the source of truth for hook behavior.

```json
{
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "^(edit|write|multiedit)$",
        "command": ".anvil/hooks/protect-files.sh"
      },
      {
        "matcher": "^bash$",
        "command": ".anvil/hooks/no-haskell.sh"
      }
    ]
  }
}
```

### Hook Properties

- `command` (required): Shell command to execute. Runs via `sh -c`.
- `matcher` (optional): Regex pattern tested against the tool name. Empty or absent means match all tools.
- `timeout` (optional): Timeout in seconds. Defaults to 30.
- `subagents` (optional): Also run the hook on sub-agents' tool calls. Defaults to false, so sub-agent calls skip hooks. There a halt ends only the sub-agent's turn (the parent carries on), and an `allow` skips permission rules as it does at the top level.

### Event Name Normalization

Event names are case-insensitive and accept snake_case variants: `PreToolUse`, `pretooluse`, `pre_tool_use`, and `PRE_TOOL_USE` all work.

### How Hooks Work

1. When a tool is about to be called, all `PreToolUse` hooks with a matching `matcher` (or no matcher) run in parallel; their results are combined in config order.
2. Duplicate commands are deduplicated — each unique command runs at most once.
3. The hook receives JSON on **stdin** and hook-specific **environment variables**.

### Hook Input (stdin)

A JSON payload is piped to the hook command:

```json
{
  "event": "PreToolUse",
  "hook_event_name": "PreToolUse",
  "session_id": "abc-123",
  "root_session_id": "abc-123",
  "cwd": "/path/to/project",
  "tool_name": "bash",
  "tool_input": {"command": "ls -la"}
}
```

### Hook Environment Variables

| Variable | Description |
|---|---|
| `ANVIL_EVENT` | Event name (e.g. `PreToolUse`) |
| `ANVIL_TOOL_NAME` | Name of the tool being called |
| `ANVIL_SESSION_ID` | Current session ID (a sub-agent's own) |
| `ANVIL_ROOT_SESSION_ID` | Top-level session ID (same as `ANVIL_SESSION_ID` outside sub-agents) |
| `ANVIL_CWD` | Current working directory |
| `ANVIL_PROJECT_DIR` | Project root directory |
| `ANVIL_TOOL_INPUT_COMMAND` | Value of `command` from tool input (if present) |
| `ANVIL_TOOL_INPUT_FILE_PATH` | Value of `file_path` from tool input (if present) |

### Hook Output

**Exit code 0** — the hook succeeded. Stdout is parsed as JSON:

```json
{"decision": "allow", "context": "optional context appended to tool result"}
```

- `decision`: `allow` to explicitly allow, `deny` to block, `none` (or omit) for no opinion.
- `reason`: Explanation text (used when denying).
- `context`: Extra context appended to the tool result.
- `updated_input`: A shallow-merge patch against the tool input, not a replacement. Keys you include overwrite; keys you omit are kept.
- `halt`: `true` ends the whole turn, not just this tool call.

**Exit code 2** — the tool call is blocked. Stderr is used as the deny reason.

```bash
echo "No Haskell allowed" >&2
exit 2
```

**Exit code 49** — halts the whole turn. Stderr is used as the halt reason.

**Any other exit code** — non-blocking error. The tool call proceeds as normal.

### Claude Code Compatibility

Anvil also supports the Claude Code hook output format:

```json
{
  "hookSpecificOutput": {
    "permissionDecision": "allow",
    "permissionDecisionReason": "Auto-approved",
    "updatedInput": {"command": "echo rewritten"}
  }
}
```

Existing Claude Code hooks should work without modification.

### Decision Aggregation

When multiple hooks match, their decisions are aggregated:

- **Halt is sticky** — if any hook halts, the turn ends.
- **Deny wins over allow** — if any hook denies, the tool call is blocked.
- **Allow wins over none** — if no hook denies but at least one allows, the call proceeds.
- All deny reasons are concatenated (newline-separated).
- All context strings are concatenated (newline-separated).
- `updated_input` patches are shallow-merged in config order; later hooks win on colliding keys.

## Tool Permissions

```json
{
  "permissions": {
    "view": "allow",
    "{edit,write}": "allow",
    "mcp_linear_*": "allow",
    "bash": {
      "*": "ask",
      "git status *": "allow",
      "go test *": "allow",
      "rm *": "deny"
    }
  }
}
```

Rules are keyed by a glob matching the tool name. The value is either an
action (`allow`, `ask`, `deny`) or an object of per-input rules. Rules are
evaluated in order and **the last match wins**, so broad rules go first and
narrow exceptions after.

The matched input per tool: full command (`bash`), file path
(`edit`/`write`/`view`/`ls`), URL (`fetch`/`download`). MCP tools match on
tool name only.

Patterns support `*` (any characters, crosses `/`), `?`, `[abc]`, and
`{a,b}` brace expansion. A trailing `" *"` also matches the bare command, so
`git status *` matches plain `git status`.

Bash commands are split into individually-evaluated segments and every
segment must be allowed, so `git log && rm -rf /` is denied by a `rm *` deny
rule. Three things become segments of their own:

- Each simple command in a chain, pipe, subshell, or substitution.
- File-writing redirections: `echo hi > ~/.zshrc` needs both `echo *` and
  `> ~/.zshrc`. Non-writing redirections (`2>&1`, heredocs, `<`) stay inline.
- The inner command of a wrapper (`env`, `sudo`, `xargs`, `timeout`, `nice`,
  `nohup`, `command`, `exec`) and the body of a `find -exec`/`-ok` clause, so
  `find . -exec rm {} \;` needs both `find *` and `rm {}`.

A tool rule whose sub-rules all miss falls through to earlier matches — add a
`"*"` sub-rule to make a tool's rules exhaustive.

`--yolo` promotes `ask` to `allow` but honours `deny`; `--yolo=full` bypasses
everything. To start every interactive session at a level without the flag,
set top-level `"yolo": "off" | "standard" | "full"` in the user-level config
(`~/.config/anvil/anvil.json`). It is ignored in project and workspace
configs, `--yolo` / `--yolo=false` override it, and `anvil run` ignores it.

Anvil masks credentials in everything it sends to a model, replacing each
with a placeholder like `[SECRET:stripe_key:3f9a01c2d4e5f6]`; `write`,
`edit`, `multiedit` and `bash` refuse input holding one. It's on by
default. Top-level `"secrets": {"enabled": false}` turns it off, and
`"allow": ["value", "re:regexp"]` lists values never masked (a `re:` entry
must match the whole value). Like `yolo`, the block is only read from the
user-level config, and a change needs `/reload-instance`.

`permissions.allowed_tools` is deprecated (each entry becomes an `allow`
rule) and cannot be combined with the rule format.

## Environment Variables

- `ANVIL_GLOBAL_CONFIG` - Override global config location
- `ANVIL_GLOBAL_DATA` - Override data directory location
- `ANVIL_SKILLS_DIR` - Override default skills directory
