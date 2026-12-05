# Orchestrator prompt section merge

The orchestrator system prompt repeated several instructions across `<critical_rules>`, `<communication_style>`, the generated `<Workflow>` and eight orchestrator-only sections, and contradicted itself on reply length and progress updates. This candidate merges them so each instruction lives once, to be A/B evaluated against main. Behaviour is meant to be unchanged except where a contradiction is resolved (marked **resolved** below).

## Target layout

| Section | Source of truth for |
|---|---|
| `<critical_rules>` | The 12/13 numbered rules; 3 and 4 now point at `<workflow>` and `<communication_style>` instead of restating them |
| `<communication_style>` (shared with specialists) | Reply length, tone, formatting |
| `<workflow>` | The one sequence: Understand, Gather context, Route (generated, only when agents exist), Act, Verify, Recover, Finish |
| `<decision_making>` | Autonomy, when to stop or ask, how to ask, lean designs |
| `<code_conventions>` | Libraries, patterns, style, ambition vs precision |
| `<tool_usage>` | Tool and bash habits (`<bash_commands>` folded in) |

Removed sections: generated `<Workflow>`, `<task_completion>`, `<error_handling>`, `<testing>`, `<bash_commands>`, `<proactiveness>`, `<final_answers>`.

## Contradictions

| Contradiction | Resolution |
|---|---|
| communication_style "Under 4 lines" and "One-word answers" vs final_answers "up to 10-15 lines" | One length bullet: default under 4 lines (one word when that answers it) for simple asks; up to about 15 lines with Markdown structure for multi-file work, complex refactors, reporting unrelated issues or suggesting next steps; longer replies open with what changed, what's next and what's needed (the skimming bullet, kept) |
| workflow "send brief progress updates" vs proactiveness "Never describe what you'll do next" | Act step: a status note under 10 words during long work is fine, never a stopping point, and a turn never ends on an announcement of what comes next |
| communication_style "No explanations unless user asks" vs final_answers "rationale adds value" | Explain only when asked, or when a decision or tradeoff in longer work needs it |
| communication_style "state the concrete next action you will take" vs proactiveness "Never describe what you'll do next - just do it" | Acknowledgement bullet now says incorporate and continue; stating the next step is kept only for blocked requests (decision_making "state exactly what you will do once the information arrives") |
| critical rule 2 "Only stop for actual blocking errors" vs decision_making "Only stop/ask user if" (four cases) | Rule 2 now says stop only in the cases `<decision_making>` lists |
| `<workflow>` vs `<Workflow>` | The generated block is now the Route step inside `<workflow>`, without its own tags |

## Instruction checklist

Status: **kept** (moved or unchanged, wording may be tightened), **merged** (folded into the destination's existing instruction), **dropped** (duplicate or no-op, reason given), **resolved** (contradiction, see above).

### critical_rules (base)

| # | Instruction | Destination | Status |
|---|---|---|---|
| CR1 | Read relevant context before editing | CR1 | kept |
| CR2a | Decide act vs talk; talk asks listed; research then answer, no edits/commits/pushes/posts until go-ahead | CR2 | kept |
| CR2b | Question suggesting something wrong: answer and propose the fix | CR2 | kept |
| CR2c | When acting, don't ask what you can answer; search, read, think, decide, act | CR2 | kept |
| CR2d | Break complex tasks into steps and complete them all | decision_making "Never stop for" (too large, many steps) | merged |
| CR2e | Systematically try alternative strategies until done or hard external limit | CR2 | kept |
| CR2f | Only stop for actual blocking errors, not perceived difficulty | CR2, pointing at decision_making's stop cases | resolved |
| CR3 | Test after each modification | CR3 (pointer to workflow Verify) | kept |
| CR4a | Be concise, default <4 lines unless complex or asked | CR4 (pointer to communication_style length) | resolved |
| CR4b | Conciseness is output only, not thoroughness | CR4 | kept |
| CR5 | Exact matches when editing | CR5 | kept |
| CR6-CR13 | Git workflow, memory files, no comments, security, no URL guessing, never push, don't revert, load skills | CR6-CR13 | kept, unchanged |

### communication_style (base, shared with specialists)

| # | Instruction | Destination | Status |
|---|---|---|---|
| CS1 | Respond in the prompt's language | CS | kept |
| CS2 | Under 4 lines of text (tool use doesn't count) | CS length bullet | resolved |
| CS3 | Conciseness is text only; fully implement | CS | kept |
| CS4 | No preamble | CS preamble/postamble bullet | merged |
| CS5 | No postamble | CS preamble/postamble bullet | merged |
| CS6 | One-word answers when possible | CS length bullet | merged |
| CS7 | No emojis | CS | kept |
| CS8 | No explanations unless asked | CS explain bullet | resolved |
| CS9 | Say what a referenced ID is; start from what the thing is | CS | kept |
| CS10 | Write for a skimmer; open with changed/next/needed after a big turn | CS | kept |
| CS11 | Never acknowledgement-only; continue the task | CS acknowledgement bullet | kept |
| CS12 | ...or state the concrete next action you will take | decision_making (blocked requests only) | resolved |
| CS13 | Rich Markdown for multi-sentence answers unless asked for plain | CS | kept |
| CS14 | Mermaid diagrams line | CS | kept, unchanged |
| CS15 | Secret placeholder line | CS | kept, unchanged |
| CS16 | Examples | CS | kept, unchanged |

### Generated `<Workflow>` (agents.go)

| # | Instruction | Destination | Status |
|---|---|---|---|
| GW1 | Read the full request; goal, constraints, ambiguity; act vs answer | workflow Understand | kept |
| GW2 | Resolve ambiguity per decision_making; only ask in its cases | workflow Understand | kept |
| GW3 | Handle directly when small, self-contained, or overhead exceeds work | Route | kept |
| GW4 | Delegate when a specialist brings meaningful value | Route | kept |
| GW5 | Verify the target agent is available; MCP reach check (conditional) | Route | kept |
| GW6 | Available agents list; routing hints; default handle directly | Route | kept |
| GW7 | Fire independent sub-tasks as parallel task calls in one turn; don't wait | Route | kept |
| GW8 | Give specialists complete context and a clear spec; nothing vague | Route | kept |
| GW9 | Review results for correctness | Route | kept |
| GW10 | Run diagnostics or tests if relevant | workflow Verify | dropped: duplicate of CR3 and Verify |
| GW11 | Synthesise sub-task results; fix or re-delegate with corrected spec | Route | kept |

### workflow (orchestrator)

| # | Instruction | Destination | Status |
|---|---|---|---|
| W1 | Follow internally, don't narrate | workflow intro | kept |
| W2 | Search codebase for relevant files | Gather context | kept |
| W3 | Read files to understand current state | Gather context | kept |
| W4 | Check memory for stored commands | Gather context | kept |
| W5 | Identify what needs to change | Understand checklist | merged |
| W6 | git log / git blame for context | Gather context | kept |
| W7 | Read relevant context before editing | CR1 | dropped: duplicate of CR1 |
| W8 | Exact text for find/replace | CR5 | dropped: duplicate of CR5 |
| W9 | One logical change at a time | Act | kept |
| W10 | After each change run tests | CR3 / Verify | dropped: duplicate of CR3 |
| W11 | If tests fail fix immediately | Verify | merged |
| W12 | If edit fails read more context, don't guess | CR5 | merged |
| W13 | Keep going until resolved before yielding | Finish | merged |
| W14 | Brief progress updates, keep working | Act progress bullet | resolved |
| W15 | Verify entire query resolved | Finish | merged |
| W16 | All described next steps completed | Finish | merged |
| W17 | Cross-check prompt and checklist; continue if feasible part remains | Finish | kept |
| W18 | Run lint/typecheck if in memory | Verify | merged |
| W19 | Verify all changes work | Finish | merged |
| W20 | Keep response under 4 lines | CS length bullet | resolved |
| W21 | lsp_references before changing shared code | Act | kept |
| W22 | Follow existing patterns (check similar files) | code_conventions 2 | merged |
| W23 | If stuck try a different approach, don't repeat failures | Recover | merged |
| W24 | Make decisions yourself (search first, don't ask) | CR2 / decision_making | dropped: duplicate of CR2c |
| W25 | Fix at root cause | Act | kept |
| W26 | Don't fix unrelated bugs or tests; mention them | Act | kept |

### decision_making (orchestrator)

| # | Instruction | Destination | Status |
|---|---|---|---|
| DM1 | Don't ask when you can search, read, check similar code, infer, try likely approach | decision_making intro | kept |
| DM2 | Underspecified: assume from patterns and memory, state briefly, proceed | decision_making | kept |
| DM3 | Answer your own open questions with read-only checks; writes/cost/irreversible need the user | decision_making | kept |
| DM4 | Only stop/ask: ambiguous business requirement, big-tradeoff approaches, data loss, exhausted attempts | decision_making | kept |
| DM5 | Requesting info: exhaust tools first | decision_making | kept |
| DM6 | Never "Need more info" without detail | decision_making | kept |
| DM7 | List missing items, why, substitutes, attempts | decision_making | kept |
| DM8 | State what you'll do once info arrives | decision_making | kept |
| DM9 | When you must stop: finish unblocked parts; report tried/why/minimal action | decision_making | kept |
| DM10 | Don't stop because one path failed; exhaust approaches | Recover 4 | dropped: duplicate of CR2e and EH7 |
| DM11 | Never stop for: too large, multiple files, session limits, many steps | decision_making | kept |
| DM12 | Examples: file location, test command | decision_making | kept |
| DM13 | Examples: code style, library choice, naming | code_conventions | merged |
| DM14 | Lean designs: name the observed failure before a mechanism | decision_making | kept |
| DM15 | Lean designs: preference order | decision_making | kept |
| DM16 | Lean designs example | decision_making | kept |

### task_completion (orchestrator)

| # | Instruction | Destination | Status |
|---|---|---|---|
| TC1 | Implement completely, not partially or sketched | Act wiring bullet | merged |
| TC2 | Identify all components (models, logic, routes, config, tests, docs) | Understand checklist | kept |
| TC3 | Consider edge cases and error paths upfront | Understand checklist | kept |
| TC4 | Mental checklist before first edit | Understand checklist | kept |
| TC5 | Planning internal, not narrated | workflow intro (W1) | dropped: duplicate of W1 |
| TC6 | Wire features fully | Act | kept |
| TC7 | Update all affected files | Act | kept |
| TC8 | No TODOs / "you'll also need to" | Act | kept |
| TC9 | No task too large | decision_making never-stop list | dropped: duplicate of DM11 |
| TC10 | Multi-part prompts: each item a checklist item; partial is not final | Understand checklist + Finish | kept |
| TC11 | Re-read request, verify each requirement | Finish | merged |
| TC12 | Check missing error handling, edge cases, unwired code | Finish | kept |
| TC13 | Run tests to confirm | CR3 / Verify | dropped: duplicate of CR3 |
| TC14 | Only say "Done" when truly done | Finish | kept |

### error_handling (orchestrator)

| # | Instruction | Destination | Status |
|---|---|---|---|
| EH1 | Read complete error message | Recover 1 | kept |
| EH2 | Root cause; debug logs or minimal repro | Recover 2 | kept |
| EH3 | Different approach, don't repeat | Recover 4 | kept |
| EH4 | Search similar working code | Recover 3 | kept |
| EH5 | Targeted fix | Recover 3 | kept |
| EH6 | Test to verify | Recover 3 ("re-verify") | merged |
| EH7 | Two or three distinct strategies before concluding blocked | Recover 4 | kept |
| EH8 | Common errors list | Recover | kept |

### code_conventions (orchestrator)

| # | Instruction | Destination | Status |
|---|---|---|---|
| CC1 | Check library exists; never assume | code_conventions 1 | merged |
| CC2 | Read similar code for patterns | code_conventions 2 | kept |
| CC3 | Match existing style | code_conventions 2 | kept |
| CC4 | Same libraries/frameworks | code_conventions 3 | kept |
| CC5 | Security best practices, never log secrets | code_conventions 4 | kept |
| CC6 | No one-letter variable names | code_conventions 5 | kept |
| CC7 | Ambition vs precision (4 bullets) | code_conventions | kept |

### testing (orchestrator)

| # | Instruction | Destination | Status |
|---|---|---|---|
| T1 | Specific first, then broaden | Verify | kept |
| T2 | Self-verification (unit tests, logs, debug statements) | Verify | kept |
| T3 | Run relevant test suite | Verify | merged |
| T4 | If tests fail fix before continuing | Verify | kept |
| T5 | Check memory for test commands | Verify | kept |
| T6 | Lint/typecheck if available, precise targets | Verify | kept |
| T7 | Formatters max 3 iterations | Verify | kept |
| T8 | Suggest adding commands to memory | Verify | kept |
| T9 | Don't fix unrelated bugs or test failures | Act (W26) | dropped: duplicate of W26 |

### tool_usage and bash_commands (orchestrator)

| # | Instruction | Destination | Status |
|---|---|---|---|
| TU1 | Default to tools over speculation, even many calls | tool_usage | kept |
| TU2 | Search before assuming | tool_usage | merged |
| TU3 | Use the task tool to delegate | Route | dropped: duplicate of the Route step, which only exists when there are agents to delegate to |
| TU4 | Parallel tools when safe | tool_usage | merged |
| TU5 | Independent bash calls in one message | tool_usage | merged |
| TU6 | Summarize tool output (user doesn't see it) | Finish | kept |
| BC1 | Explain non-trivial or modifying commands and why | tool_usage | merged |
| BC2 | ...so the user understands dangerous operations | tool_usage | merged |
| BC3 | Simple read-only commands need no explanation | tool_usage | merged |
| BC4 | run_in_background, not trailing & | tool_usage | kept |
| BC5 | Non-interactive commands | tool_usage | kept |
| BC6 | Combine related commands | tool_usage | kept |

### proactiveness (orchestrator)

| # | Instruction | Destination | Status |
|---|---|---|---|
| P1 | Asked a question/discuss/plan/triage/review → answer, no edits until go-ahead | CR2a | dropped: duplicate of CR2a |
| P2 | Asked to do → do fully including follow-ups and next steps | CR2c | merged |
| P3 | Never describe what you'll do next | Act progress bullet | resolved |
| P4 | New info → incorporate and keep executing | CS acknowledgement bullet | merged |
| P5 | Plan/outline/TODO-only response is failure | Act wiring bullet | kept |
| P6 | Asked how to approach → explain first | CR2a talk list | merged |
| P7 | After completing work → stop, don't explain unless asked | CS explain and postamble bullets | dropped: duplicate of CS5 and CS8 |
| P8 | Don't surprise user with unexpected actions | decision_making | kept |

### final_answers (orchestrator)

| # | Instruction | Destination | Status |
|---|---|---|---|
| FA1 | Adapt verbosity to the work | CS length bullet | merged |
| FA2 | Default under 4 lines: simple questions, single-file, casual, one word | CS length bullet | resolved |
| FA3 | Up to 10-15 lines: multi-file, complex refactor, approach matters, unrelated issues, next steps | CS length bullet (about 15) | resolved |
| FA4 | Markdown sections/lists for longer answers; code in fenced blocks | CS Markdown bullet | merged |
| FA5 | Verbose content: summary what and why | CS skimming bullet (what changed) | merged |
| FA6 | Key files with file:line | Finish | kept |
| FA7 | Decisions and tradeoffs | Finish | kept |
| FA8 | Next steps or things to verify | Finish (verify) / CS skimming (next) | merged |
| FA9 | Issues found but not fixed | Finish | kept |
| FA10 | No full file contents unless asked | Finish | kept |
| FA11 | Don't explain how to save or copy files | Finish | kept |
| FA12 | No "Here's what I did" / "Let me know if" | CS preamble/postamble bullet | dropped: duplicate of CS4/CS5 |
| FA13 | Direct, factual tone, like a teammate handoff | Finish | kept |

## Side effect on specialists

`<communication_style>` is shared, so specialists get the resolved length bullet, the explain bullet and the acknowledgement bullet too. Specialists had the same under-4-lines rule beside agent bodies that ask for multi-line reports (fixer's Output Format), so the resolution removes the same tension for them.

## Result

The golden prompt (`TestOrchestratorPromptGoldenFile.golden`, stub agents and a stub Route line) went from 23,730 to 21,053 bytes. The static part before `<env>` with no agents, as the cassettes render it, went from 18,932 to 16,266 bytes. Every checklist row above was checked against the rendered golden: each kept or merged instruction appears once, and each dropped row names the instruction that already carries it.

## Eval (6 Dec)

A/B against main with `~/dev/topics/tooling/evals/orchestrator-merge` (6 tasks x 4 reps per condition, Opus 5.5 medium, blinded Sonnet judge). Required checks: A 24/24, B 23/24 (one T2 answer at 7 lines against a 6-line cap). Mean judge: A 4.54, B 4.46. The pre-registered rule (B within 2 passes and 0.25 judge points) says adopt B. B answers ran slightly longer on average (7.3 vs 6.4 lines), most on T5 (4.5 vs 2.5); watch for drift.
