# Agents, skills and commands

Specialist agents come from plugins. See [Plugins](./plugins.md) for how to
install one and how to write an agent file.

## Agent Models

The orchestrator uses the globally configured `models.large`. Specialist agents
inherit that by default, which means an expensive orchestrator model is also
paying for mechanical work like codebase search. Each agent can instead declare
its own model in its `.md` frontmatter:

```yaml
---
model: anthropic/claude-sonnet-5
reasoning_effort: low
role: Fast codebase search and pattern matching specialist
---
```

| Key | Meaning |
| --- | --- |
| `model` | Exact `provider/model` ID. Omitted means inherit `models.large`. |
| `reasoning_effort` | Effort level for the agent's model. Omitted means the model's default. Values the model does not support are ignored with a warning. |
| `think` | Enables thinking on Anthropic models that can reason but expose no effort levels. Omitted means inherit the global setting. |

Resolution layers the agent's model over `models.large`: provider, model,
max tokens and reasoning effort come from the target model, while sampling
parameters (temperature, top_p, top_k, penalties) are inherited so global
tuning is not lost. Provider-specific options are dropped when the agent's
model lives on a different provider.

The same keys work in `anvil.json` and take precedence over frontmatter, so
you can retune a plugin-provided agent without editing it:

```jsonc
{
  "agents": {
    "explorer": { "model": "anthropic/claude-haiku-4-5-20251001" },
    "reviewer": { "reasoning_effort": "medium" },
  },
}
```

Run with `--debug` and grep the log for `Resolved agent model` to see what each
agent actually resolved to.

## Agent Skills

Anvil supports the [Agent Skills](https://agentskills.io) open standard for
extending agent capabilities with reusable skill packages. Skills are folders
containing a `SKILL.md` file with instructions that Anvil can discover and
activate on demand.

The prompt catalog lists skill names and descriptions, with a builtin marker
for embedded skills, rather than file paths. Agents activate a skill through
`view(skill_name="exact-name")`, which returns its complete body and location.
An agent with `view` can load a globally enabled skill by its exact,
case-sensitive name even when its `skills` allowlist hides that skill from its
catalog. `options.disabled_skills` removes a skill from both the catalog and
by-name loading. Names resolve against the executing tool's registry snapshot;
an unknown name returns an error without searching the filesystem. Loading a
skill supplies task context, not additional tools, delegation, or authority.

### Unlisted skills

Set `unlisted: true` in a skill's frontmatter to keep it out of the prompt
catalog:

```yaml
---
name: design-it-twice
description: Compare several designs for one module before picking one.
unlisted: true
---
```

The description then costs no context and the skill never triggers on its
own, but it still works everywhere a name is given: you can attach it from the
skill picker or `/` autocomplete (marked `unlisted`), a command can preload it
with `skills:`, and any agent can load it with `view(skill_name=...)`. Use it
for skills that only specific commands, agents or other skills should pull in.
`anvil_info` shows unlisted skills as `unlisted`.

The global paths we looks for skills are:

- `$ANVIL_SKILLS_DIR`
- `$XDG_CONFIG_HOME/agents/skills` or `~/.config/agents/skills/`
- `$XDG_CONFIG_HOME/anvil/skills` or `~/.config/anvil/skills/`
- `~/.agents/skills/`
- `~/.claude/skills/`
- On Windows, we _also_ look at
  - `%LOCALAPPDATA%\agents\skills\` or `%USERPROFILE%\AppData\Local\agents\skills\`
  - `%LOCALAPPDATA%\anvil\skills\` or `%USERPROFILE%\AppData\Local\anvil\skills\`
- Additional paths configured via `options.skills_paths`

On top of that, we _also_ load skills in your project from the following
relative paths:

- `.agents/skills`
- `.anvil/skills`
- `.claude/skills`
- `.cursor/skills`

```jsonc
{
  "$schema": "https://raw.githubusercontent.com/Broderick-Westrope/anvil/main/schema.json",
  "options": {
    "skills_paths": [
      "~/.config/anvil/skills", // Windows: "%LOCALAPPDATA%\\anvil\\skills",
      "./project-skills",
    ],
  },
}
```

You can get started with example skills from [anthropics/skills](https://github.com/anthropics/skills):

```bash
# Unix
mkdir -p ~/.config/anvil/skills
cd ~/.config/anvil/skills
git clone https://github.com/anthropics/skills.git _temp
mv _temp/skills/* . && rm -rf _temp
```

```powershell
# Windows (PowerShell)
mkdir -Force "$env:LOCALAPPDATA\anvil\skills"
cd "$env:LOCALAPPDATA\anvil\skills"
git clone https://github.com/anthropics/skills.git _temp
mv _temp/skills/* . ; rm -r -force _temp
```

## Custom Commands

Custom commands are markdown prompts you run as slash commands. Anvil loads
them from `~/.config/anvil/commands/`, `~/.anvil/commands/`, the project's
`.anvil/commands/`, and each plugin's commands directory.

Each command lives in its own directory:

```
commands/
├── commit/                  # /commit
│   └── COMMAND.md
└── wtp-pruning/             # /wtp-pruning
    ├── COMMAND.md
    └── references/
        └── cleanup.md
```

Every command is a directory directly inside a commands directory, named after
the command and holding a `COMMAND.md`, the same way skills hold a `SKILL.md`.
Other files in the directory are resources the command can reference; by
convention, put supporting docs in `references/`. When a command runs, Anvil
records its location so the agent can resolve relative paths such as
`references/cleanup.md`, and the agent reads those files without a permission
prompt.

Commands are not nested, and `COMMAND.md` must be uppercase. Anvil logs a
warning for anything it skips: loose `.md` files in a commands directory
(skills directories get the same check) and directories without a
`COMMAND.md`.

`COMMAND.md` frontmatter takes a `description`, an `argument_hint` shown in
autocomplete, and `skills`, a list of skill names whose bodies are sent with
the command. `$ARGUMENTS` in the body is replaced with whatever follows the
command name.

Any other `$UPPER_CASE` word in the body, such as `$TARGET`, is a named
argument. Every named argument is required, so running the command opens a
dialog with one field per name, plus an `ARGUMENTS` field when the body uses
`$ARGUMENTS`; text typed after the command name starts in that field. Because
every such word counts, write an environment variable without the dollar sign
("the `WRAP_HUB` environment variable", not `$WRAP_HUB`), or the command will
ask for it as an argument.

### Broken commands

A command Anvil loads but can't run is marked "(broken)" in autocomplete and the command palette, and when commands load the TUI warns about every one ("Broken commands: /name: problem"). Running one in the TUI reports why it can't run instead of sending anything. Today the only cause is a `COMMAND.md` that still sets `workflow:`, which loads with the problem "workflow commands were removed" ([ADR 0011](./adr/0011-remove-workflows.md)). Delete the key and write the steps into the body as prose, or delete the command.

