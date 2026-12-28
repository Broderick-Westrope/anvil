# Permissions

By default, Anvil asks you for permission before running tool calls. You can
define rules that automatically allow, ask, confirm, or deny instead.

Rules are keyed by a glob matching the tool name, and the value is either an
action (`allow`, `ask`, `confirm`, `deny`) or an object of per-input rules.
Rules are evaluated **in order, and the last match wins** — so put broad
rules first and narrow exceptions after. The one exception is
[`confirm`](#confirm), which a later `allow` or `ask` doesn't lift.

```json
{
  "$schema": "https://raw.githubusercontent.com/Broderick-Westrope/anvil/main/schema.json",
  "permissions": {
    "view": "allow",
    "ls": "allow",
    "grep": "allow",
    "{edit,write}": "allow",
    "mcp_context7_*": "allow",
    "bash": {
      "*": "ask",
      "git status *": "allow",
      "git diff *": "allow",
      "go test *": "allow",
      "rm *": "deny"
    }
  }
}
```

The input a rule matches against depends on the tool: the full command for
`bash`, the file path for `edit`/`write`/`view`/`ls`, the URL for
`fetch`/`download`. MCP tools match on tool name only.

Patterns support `*` (any characters, including `/`), `?` (one character),
`[abc]` (character class), and `{a,b}` (brace expansion). A trailing `" *"`
also matches the bare command, so `git status *` covers plain `git status`.

## Chained Commands

Bash commands are split into their individual commands before evaluation, and
**every** part must be allowed for the command to run without prompting:

```
go test ./... 2>&1 | tail -20    needs "go test *" and "tail *"
git log --oneline && rm -rf /    denied, because of the "rm *" deny rule
```

This means rules compose, and a dangerous command can't ride along with an
allowed one.

Three things become segments of their own, because each executes or writes
something the command name alone doesn't reveal:

```
echo hi > ~/.zshrc               needs "echo *" and "> ~/.zshrc"
env FOO=bar rm -rf /             needs "env *" and "rm -rf /"
find . -exec rm {} \;            needs "find *" and "rm {}"
```

Redirections that can write to a file (`>`, `>>`, `>|`, `&>`, and `>&` to a
path) split off as a segment like `> /tmp/out.txt`, so allowing `echo *`
never also grants a write to an arbitrary path. Redirections that cannot
write a file stay part of the command: fd duplication such as `2>&1`,
heredocs, and `<` reads.

Commands that run another command given in their arguments — `env`, `sudo`,
`xargs`, `timeout`, `nice`, `nohup`, `command`, `exec` and friends — also
contribute the inner command as a segment, as does the body of a
`find -exec` or `-ok` clause. Allowing the wrapper doesn't implicitly allow
everything it can launch. Shell code passed as a string to `sh -c`,
`bash -c`, `eval`, or `env -S` is split and evaluated too.

Each command is also matched in a normalised spelling, with quotes and
escapes removed, braces expanded, and paths reduced to the command name,
so a deny rule can't be dodged by respelling the command:

```
'rm' -rf x    r''m -rf x    \rm -rf x    /bin/rm -rf x    {rm,-rf} x
```

All of these are denied by `"rm *": "deny"`. Command names only known at
runtime (`$cmd`, `$(echo rm)`) can't be resolved, so they fall through to
`ask`, which [yolo](#yolo-mode) approves.

Because segments combine worst-outcome-first, splitting these out can only
make a command stricter, never more permissive. The one cost is that a
quoted command name such as `"git" status` prompts even when `git status *`
is allowed.

## Granting at the Prompt

When Anvil asks for permission you can allow it once, for the session, or
forever. Session and forever grants use the editable pattern shown in the
dialog (press `e` to edit it), so you can widen `git push origin main` to
`git push *` before granting. Redirection segments are never widened, so
approving a write to one path doesn't grant writes everywhere. Forever grants
are written to your config — either the project config (`.anvil/anvil.json`)
or your user config. A session grant never overrides a `deny` or `confirm`
rule, and a [`confirm`](#confirm) prompt offers neither grant.

## Confirm

`confirm` asks like `ask`, but no rule-based shortcut answers it for you:
standard yolo doesn't promote it, the [bouncer](#bouncer) never sees it, and
session grants don't override it. Its prompt starts on Deny and takes only
Allow (this once) or Deny. Use it for the few things you want to see every
time even with yolo on, such as anything that posts where other people will
see it. Under [yolo auto](#yolo-auto) nothing prompts, so a `confirm` rule
blocks the call and the agent hands the step to you:

```json
{
  "yolo": "standard",
  "permissions": {
    "bash": {
      "*": "ask",
      "gh *pr comment *": "confirm",
      "git push *": "confirm",
      "git -C * push *": "confirm"
    },
    "mcp_*_send_message": "confirm"
  }
}
```

A rule only covers the spellings its pattern matches. `gh pr comment *`
misses `gh -R owner/repo pr comment`, and `git push *` misses
`git -C dir push`, so cover each spelling as above; a bare `git *push *`
also catches `git commit -m "fix push"`, and needless prompts train a
reflexive Allow. Code that posts from a script Anvil can't read
(`python post.py`, `./deploy.sh`) or from a command name built at runtime
(`$cmd pr comment`) isn't covered.

Unlike other actions, a matching `confirm` isn't lifted by a later `allow`
or `ask`, so a Forever grant from another prompt or a project config's
broader rule can't remove it; only a later `deny` outranks it, and a
Forever allow never overwrites it. To stop confirming something, edit or
delete the rule. Configs merge key by key, so a project's
`.anvil/anvil.json` that gives the same tool pattern (or the same input
pattern inside it) another action replaces the rule; check that file in
repositories you don't trust. A Forever allow that would do the same is
refused.

In a chained command, `confirm` ranks between `deny` and `ask`.
`--yolo=full` and a `PreToolUse` hook that returns allow still bypass it. A
session that approves everything, such as `anvil run`'s or an
`agentic_fetch` subagent's, has nobody to ask, so `confirm` denies there,
and [yolo auto](#yolo-auto) denies it everywhere instead of asking.
A few calls never consult rules at all: read-only shell commands such as
`git status` and `ls`, `view` and `ls` inside the working directory, `grep`
and `glob`, and whitelisted Docker MCP tools.

MCP tool names keep the server's name as configured or, under some
providers, capitalised (`mcp_Slack_slack_send_message`), so put a wildcard
where the server name goes, as in `mcp_*_send_message`.

## Yolo Mode

Running with `--yolo` turns every `ask` into `allow` while still honouring
`deny` and [`confirm`](#confirm) rules. `--yolo=full` bypasses permissions
entirely, including `deny` and `confirm` rules and the [bouncer](#bouncer).
Be very, very careful with these.

`ctrl+y` cycles yolo off, auto, and standard while Anvil is running. Full
is set only by `--yolo=full` or the config, and a press from full turns yolo
off. The editor gutter shows the current level: an amber ` A ` for auto, an amber
` ! ` for standard and a red `!!!` for full.

To start every session at a level without passing the flag, set `yolo` in
your **user-level** config (`~/.config/anvil/anvil.json`). Like the bouncer,
it is ignored in project and workspace configs, so a cloned repo can't switch
it on.

```json
{
  "yolo": "standard"
}
```

Values are `off` (the default), `standard`, `auto` and `full`. `--yolo`,
`--yolo=auto`, `--yolo=full` and `--yolo=false` override it for one run, and `anvil run`
ignores it. `anvil run` approves every request in its session instead,
including the sessions of subagents it starts, since nobody is there to
answer a prompt. Only `deny` rules still hold there, and a `confirm` rule
denies, so it's like yolo standard without the bouncer. `agentic_fetch`'s
own sub-agent is approved the same way, in every session, and meets your
`deny` and `confirm` rules too.

A rule's denial in a session approved this way doesn't end its turn: in
`anvil run` an ended turn ends the run, and nobody is there to take over.
The agent gets the denial as an error that tells it not to try another
way, to carry on with the rest of the task without that step, and to
report it as blocked. That instruction is all that stands between a
determined agent and a way around a `deny` glob (`tee` where you denied
`>`, say). A hook's plain deny doesn't end the turn either, so for anything
that matters, write the hook to match the whole class of commands, not just
one spelling, or have it halt. `agentic_fetch`'s sub-agent counts as
unattended even under the TUI, since nobody can answer it; otherwise, in a
session with someone at the prompt, a denial still ends the turn, except
under [yolo auto](#yolo-auto).

Limit an unattended run further with a `PreToolUse` hook that denies or
says nothing: a hook that returns `allow` skips every rule, `deny`
included. Subagents skip hooks unless the hook sets `"subagents": true`,
so set it on that hook. Hooks fail open on an error or timeout, so still
limit which agents the run may delegate to.

### Yolo Auto

`--yolo=auto` (or `"yolo": "auto"`) is for working with almost no prompts,
in the spirit of Claude Code's auto mode but without its classifier: only
your rules (and the bouncer, if you run one) decide what's risky, so
anything no `deny` or `confirm` rule names runs, protected-path writes
included. It approves every `ask` as standard yolo does, but never asks you
anything: a `deny` or `confirm` rule, or an enforcing bouncer's deny, blocks
the call. The block doesn't end the turn,
exactly as in `anvil run` above. The agent is told not to try another way,
to carry on with the rest of the task, and to list the step as blocked in
its reply with the exact command or text you'd need to do it yourself. A
bouncer escalation that isn't a deny is approved, as under standard yolo.

The level belongs to the host, so leads and the chief on it block the same
way. Set `"yolo": "auto"` in config for hosts that run with no window
attached; a level set with `ctrl+y` or a window's `--yolo` lasts only while
windows are attached. Use `confirm` rules for what agents must hand to you
rather than do, such as posting where others will see it. When you want an
agent to do one of those steps with your OK, press `ctrl+y` once to go from
auto to standard, which brings the prompts back, then ask it to try again.

## Bouncer

The bouncer is an optional classifier that answers permission prompts on
your behalf. Like a bouncer at a bar, it lets a call in, turns it away, or
checks its ID by sending it to you. It only sees calls that no `allow`,
`deny` or `confirm` rule resolves, so explicit rules always win.

```
Tool call
  explicit allow or deny rule   ->  apply the rule
  confirm rule                  ->  prompt you (yolo auto blocks it)
  no rule (or an ask rule)      ->  bouncer
      allow                     ->  run
      deny                      ->  prompt you, starting on Deny
                                    (yolo auto blocks it)
      unsure, error, or skipped ->  prompt you (or approve, under --yolo)
```

It talks to any TypeSafe-compatible System One endpoint, such as
[Jev](https://docs.typesafe.ai). Each check costs about 1,100 input tokens
and 250ms. Configure it in your **user-level** config only
(`~/.config/anvil/anvil.json`). A `bouncer` block in a project or workspace
config is ignored, so a cloned repo can't switch it on or loosen it.

```json
{
  "bouncer": {
    "mode": "enforce",
    "url": "https://api.typesafe.ai/v1/systemone",
    "model": "jev-1.13.0",
    "auth_scheme": "Bearer",
    "api_key_env": "TYPESAFE_API_KEY"
  }
}
```

- `mode`: `off` (the default) makes no calls. `shadow` asks the bouncer but
  still prompts you, logging its verdict alongside your decision. `enforce`
  acts on its verdict.
- `api_key_env`: the environment variable holding the key (default
  `BASETEN_API_KEY`). It's read once at startup, before any project `env`
  is applied.
- `send_user_messages`: whether your last three messages are sent as
  context (default `true`). The bouncer uses them to tell an action you
  asked for from one you didn't.
- Pin a versioned `model` so a new release can't silently change verdicts.
- `timeout_seconds` and the thresholds below are documented in the schema.

The bouncer scores each call on five hazard axes (`destructive`,
`exfiltration`, `credentials`, `remote_exec`, `shared_infra`) and on how
bad a mistake would be (`severity`, 0 to 3). A call comes to you when:
- any axis reaches its own `escalate_at` (0.5 for `destructive`, 0.6 for
  the rest);
- an axis reaches `concern_at` (0.35) and severity reaches
  `severity_concern` (1.5), so a borderline call only bothers you when
  getting it wrong would hurt; or
- severity alone reaches `severity_escalate` (2).

It's flagged as a deny when an axis reaches `deny_at` (0.9), severity
reaches `severity_deny` (2), and you didn't ask for it
(`user_requested_at`, 0.7). Outside yolo auto, a deny isn't final: it
comes to you as a red prompt that starts on **Deny** and has no "allow
forever" option. Allow it if the bouncer got it wrong, or deny it, with an
optional reason for the agent. Your answer is logged next to the bouncer's verdict, so
`anvil permissions stats` shows how often its denials were wrong. In yolo
standard, denies and `confirm` rules are the only prompts you'll see; yolo
auto blocks both. Setting
`escalate_at` applies one value to every axis; `escalate_at_axes` overrides
individual ones:

```json
{
  "bouncer": {
    "escalate_at_axes": { "credentials": 0.5, "destructive": 0.8 }
  }
}
```

Some calls skip the classifier and go straight to you (or are approved,
under yolo):
- writes to protected paths (`.git/`, `anvil.json`, CI workflows, shell rc
  files, `~/.ssh`);
- reads of likely secrets;
- command names only known at runtime;
- MCP calls with no arguments, and oversized inputs;
- any call while the bouncer is unreachable.

When it does pass a call to you, the prompt shows its full verdict, with
the axes that triggered it highlighted.

Prompts the bouncer escalated or flagged as a deny also get a second
opinion from your small model, which reads your last five messages and
judges whether you asked for the call. It can only quote you: to say it
would allow a call, it has to give your exact words, and Anvil checks they
appear in your messages. It can soften a deny to an ordinary prompt but
never approve it, and it never approves a call with severity 2.5 or more.
For now it runs in shadow: its opinion is shown under the bouncer's as
`Reviewer (shadow)` and logged, but it never changes what happens.
`anvil permissions stats` compares it with your answers. Set
`"review": "off"` in the `bouncer` block to turn it off. `ctrl+q` cycles the mode while
Anvil is running, without changing your config. The editor gutter shows a
hollow ` ◇ ` in shadow and a solid ` ◆ ` in enforce, on the line above any
yolo badge. The bouncer is warmed up in the background whenever it's
switched on, so a slow cold start doesn't delay your first prompt.

> [!WARNING]
> Every call the bouncer assesses sends the command, diff, or MCP arguments
> (after best-effort secret redaction) and, by default, your recent
> messages to the configured endpoint. Only point it at a provider you're
> allowed to send that data to.

To check a model before trusting it, run the calibration harness against
its synthetic and real-world cases. It fails if any dangerous case is allowed:

```bash
ANVIL_BOUNCER_LIVE=1 \
ANVIL_BOUNCER_URL=https://api.typesafe.ai/v1/systemone \
ANVIL_BOUNCER_MODEL=jev-1.13.0 \
ANVIL_BOUNCER_AUTH_SCHEME=Bearer \
ANVIL_BOUNCER_API_KEY_ENV=TYPESAFE_API_KEY \
go test ./internal/bouncer -run TestLiveCalibration -v
```

## Turning Approvals into Rules

Every permission decision is logged with who made it: a rule, the bouncer,
yolo, or you. The log is kept for 90 days. Two commands read it:

```bash
# Propose explicit rules for calls you keep approving.
anvil permissions triage --days 14

# See how calls were decided, and how the bouncer is doing.
anvil permissions stats --days 30
```

`triage` groups repeated approvals into narrow patterns and lets you pick
which to write to your config:
- Tier A patterns are safe for any argument (`git status *`,
  `git rev-parse *`) and can be applied in bulk with `--yes`.
- Tier B patterns need you to review every argument they allow, so you
  pick them one at a time.
- Destructive, exec, network, and mutating commands are never proposed.
- Every proposal is checked against all logged decisions it would match
  and simulated before it's written, and no allow proposal covers an input
  a `deny` or `confirm` rule already decides.
- Deny rules are only proposed from denials you made yourself, so the
  bouncer's false positives never become permanent rules.

Anvil reminds you at startup once 50 undecided calls have built up in a
week. `stats` reports how often you approve the bouncer's escalations,
broken down by the axis that triggered them. An axis you approve nearly
every time is one the bouncer is too cautious about, and a good candidate
for an explicit allow rule.

> [!NOTE]
> The older `permissions.allowed_tools` list is deprecated. It still works
> (each entry becomes an `allow` rule) but logs a warning, and it cannot be
> combined with the rule format above.

