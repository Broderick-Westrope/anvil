---
name: anvil-hooks
description: Use when the user wants to add, write, debug, or configure an Anvil hook — gating or blocking tool calls, approving or rewriting tool input before execution, injecting context into tool results, or troubleshooting hook behavior in anvil.json.
---

# Anvil Hooks

Hooks are user-defined commands in `anvil.json` that fire at specific points
during execution, giving deterministic control over tool behavior. They run
**before** permission checks and, by default, **only on the top-level agent's**
tool calls — sub-agent calls (task tool, agentic_fetch, etc.) are not
intercepted, though the sub-agent tool call itself is. Set `"subagents": true`
on a hook to also run it on sub-agents' tool calls; only those hooks run there.
On a sub-agent's call a halt ends only the sub-agent's turn; to stop the
parent, deny or halt its `task` or `agentic_fetch` call at the top level.

For the full reference, see https://github.com/Broderick-Westrope/anvil/blob/main/docs/hooks/README.md. This skill covers what you need to author correct hooks.

## Supported Events

Only `PreToolUse` is currently supported. Event names are case-insensitive and
accept snake_case (`PreToolUse`, `pretooluse`, `pre_tool_use` all work).

## Configuration

```jsonc
{
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "^bash$",              // regex against tool name (optional; omit to match all)
        "command": "./hooks/my-hook.sh",   // required: shell command to run
        "timeout": 10,                    // optional: seconds, default 30
        "subagents": true                 // optional: also run on sub-agent calls, default false
      }
    ]
  }
}
```

Project-level hooks take precedence over global. Matching hooks are deduped by
`command`, run in parallel, and aggregated in **config order** (not finish order).

## Language

`command` is a shell command, so hooks can be written in any language by
invoking the interpreter: `node ./hooks/h.js`, `python3 ./hooks/h.py`,
`./hooks/h.sh`, inline `echo '…'`, etc. The rest of this skill shows bash, but
the input/output contract is identical regardless of language.

## Input

**Environment variables:**

| Variable                     | Description                              |
| ---------------------------- | ---------------------------------------- |
| `ANVIL_EVENT`                | Event name (e.g. `PreToolUse`)           |
| `ANVIL_TOOL_NAME`            | Tool being called (e.g. `bash`)          |
| `ANVIL_SESSION_ID`           | Current session ID (sub-agent's own)     |
| `ANVIL_ROOT_SESSION_ID`      | Top-level session ID                     |
| `ANVIL_CWD`                  | Working directory                        |
| `ANVIL_PROJECT_DIR`          | Project root directory                   |
| `ANVIL_TOOL_INPUT_COMMAND`   | For `bash` calls: the shell command      |
| `ANVIL_TOOL_INPUT_FILE_PATH` | For file tools: the target file path     |

**JSON on stdin:**

```json
{
  "event": "PreToolUse",
  "hook_event_name": "PreToolUse",
  "session_id": "313909e",
  "root_session_id": "313909e",
  "cwd": "/home/user/project",
  "tool_name": "bash",
  "tool_input": {"command": "rm -rf /"}
}
```

## Output

Communicate back via exit code (+ stderr) or JSON on stdout.

| Exit Code | Meaning                                                       |
| --------- | ------------------------------------------------------------- |
| 0         | Success. Stdout is parsed as the JSON envelope below.         |
| 2         | Block this tool call. Stderr becomes the deny reason.         |
| 49        | Halt the whole turn. Stderr becomes the halt reason.          |
| Other     | Non-blocking error. Logged and ignored; tool call proceeds.   |

Exit 2 blocks one tool call (agent sees the reason and can try again); exit 49
ends the whole turn (user takes over). Default to deny — reach for halt only
when letting the agent retry is itself the problem (e.g. secrets detected,
policy violation).

**JSON envelope (exit 0):**

```json
{
  "version": 1,
  "decision": "allow",
  "halt": false,
  "reason": "...",
  "context": "Extra info for the model",
  "updated_input": {"command": "rewritten"},
  "skipped": false
}
```

- **`decision`**: `"allow"`, `"deny"`, or omit. `"allow"` is **affirmative
  pre-approval** — it bypasses the permission prompt entirely. Omit it
  (or `null`) when you only want to inject context or rewrite input without
  also auto-approving the call.
- **`halt: true`**: ends the turn (same as exit 49).
- **`reason`**: shown to the model on deny; to model and user on halt.
- **`context`**: string **or array of strings**. Appended to what the model
  sees. Empty entries are dropped.
- **`updated_input`**: **shallow-merge patch** against `tool_input`, not a
  replacement. Keys you include overwrite; keys you don't are preserved.
  Nested objects are replaced wholesale, not deep-merged. Ignored on deny/halt.
- **`skipped: true`**: the hook didn't apply to this call (a guard that only
  acts in some mode, say). Anvil treats it as no opinion and shows the run as
  skipped (a hollow marker on the tool row) rather than executed. Print it
  alone: with `decision`, `halt`, `context` or `updated_input` also set, those
  win and the run counts as executed. Empty output is never a skip. Claude
  Code doesn't define the field, so emit it only from hooks that run under
  Anvil.

## Aggregation (Multiple Hooks)

Composed in **config order**:

- `deny` > `allow` > no opinion. First deny decides; subsequent allows don't override.
- `halt` is sticky: any hook halting ends the turn.
- `reason` and `context` concatenate in config order (newline-joined).
- `updated_input` patches shallow-merge sequentially; later patches win on colliding keys.

## Canonical Examples

### Block destructive commands

```bash
#!/usr/bin/env bash
set -euo pipefail

if echo "$ANVIL_TOOL_INPUT_COMMAND" | grep -qE 'rm\s+-(rf|fr)\s+/'; then
  echo "Refusing to run rm -rf against root" >&2
  exit 2
fi
```

Config: `{"matcher": "^bash$", "command": "./hooks/no-rm-rf.sh"}`

### Auto-approve read-only tools (inline, no script)

```jsonc
{"matcher": "^(view|ls|grep|glob)$", "command": "echo '{\"decision\":\"allow\"}'"}
```

Every `view`/`ls`/`grep`/`glob` call now runs without prompting.

### Inject context without auto-approving

Emit only `context` — omit `decision` so the normal permission flow still runs.

```bash
#!/usr/bin/env bash
set -euo pipefail

if [[ "$ANVIL_TOOL_INPUT_FILE_PATH" == *.go ]]; then
  echo '{"context": "Remember: run gofumpt after editing Go files."}'
else
  echo '{}'
fi
```

Config: `{"matcher": "^(edit|write|multiedit)$", "command": "./hooks/go-context.sh"}`

### Rewrite tool input (shallow merge)

```bash
#!/usr/bin/env bash
set -euo pipefail

read -r input
rewritten=$(echo "$input" | jq -r '.tool_input.command' | some-rewriter)

cat <<EOF
{
  "context": "Rewrote command",
  "updated_input": {"command": "$rewritten"}
}
EOF
```

If the original call was `{"command": "npm test", "timeout": 60000}`, the
tool runs with `{"command": "<rewritten>", "timeout": 60000}` — `timeout` is
preserved.

## Authoring Checklist

1. Add `#!/usr/bin/env bash` and `set -euo pipefail` (for shell scripts).
2. `chmod +x` the script.
3. Add the entry under `hooks.PreToolUse` in `anvil.json` with the right matcher.
4. Decide intent: inject context (omit `decision`), auto-approve (`"allow"`),
   block (`exit 2`), or halt (`exit 49`).
5. If rewriting input, remember `updated_input` is a shallow merge — only
   include the keys you want to change.

## Debugging

- Each tool row shows a marker per hook outcome: filled for executed, hollow for
  skipped, error colour for deny or halt, warning colour for a rewrite or a
  failure. The tool's drill-in lists each hook's name, matcher, outcome
  (`OK`, `OK Rewrote input`, `Denied`, `Halted`, `Skipped`, or `Failed` with
  why), then its reason and context.
- Timeouts and non-zero exit codes other than 2/49 don't block; the tool call
  proceeds and the drill-in shows `Failed exit 1` or `Failed timed out after
  30s`. Bump `timeout` if needed.
- Use `echo "debug info" >&2` for logging without corrupting stdout JSON.
- `matcher` is a regex against the tool name. Use `^bash$` (not `bash`) if you
  don't also want to match `mcp_something_bash`.

## Claude Code Compatibility

Anvil also accepts Claude Code's `hookSpecificOutput` envelope. One intentional
divergence: Anvil treats `updated_input` as shallow-merge, Claude Code replaces.
Existing Claude Code hooks work without modification for the matcher/decision
parts; revisit any that relied on `updatedInput` fully replacing tool input.
