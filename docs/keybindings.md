# Keybindings

## Anywhere

| Keys | Action |
| --- | --- |
| `ctrl+p` | Command palette |
| `ctrl+l` (`ctrl+m` where supported) | Switch model |
| `ctrl+s` | Switch session |
| `ctrl+n` | New session |
| `tab` | Move focus between the prompt and the chat |
| `esc` | Cancel the running turn (press twice). Queued prompts are kept and paused, never cleared; a notice says so, and the queue dialog resumes or clears them. Drilled into a subagent, it cancels only that subagent (see below). Background subagents keep running; cancel each from its drill-in. |
| `alt+q` | Open the queue dialog (also "Edit Queue" in the palette, next to "Pause Queue" or "Resume Queue" and "Clear Queue") |
| `ctrl+c` | Close a popup, clear the prompt, cancel the agent (keeping queued prompts, paused), or quit, in that order |
| `ctrl+y` | Cycle yolo mode: off, auto, standard (full only with `--yolo=full`) |
| `ctrl+q` | Cycle the bouncer: off, shadow, enforce |
| `ctrl+b` | Toggle the sidebar |
| `ctrl+t` (`ctrl+space`) | Toggle the to-do and queue pills |
| `ctrl+d` | Toggle details (compact mode only) |
| `ctrl+end` | Jump to the bottom and follow new output |
| `ctrl+z` | Suspend Anvil |
| `ctrl+g` | Show all keybindings in the help bar |

## Prompt

| Keys | Action |
| --- | --- |
| `enter` | Send |
| `shift+enter`, `alt+enter`, `ctrl+j`, or `\` then `enter` | Newline |
| `up` / `down` | Prompt history |
| `/` on an empty prompt | Slash commands and skills |
| `@` | Mention a file or MCP resource |
| `ctrl+f` | Attach an image or file |
| `ctrl+v` | Paste an image from the clipboard |
| `ctrl+shift+v` | Paste text |
| `ctrl+r` then a number | Remove that attachment (`ctrl+r` then `r` removes all) |
| `ctrl+o` | Write the prompt in `$EDITOR` |
| `alt+p` | Park the prompt: keep it to send later from the queue dialog, outside the queue |
| `ctrl+shift+a`, `ctrl+shift+c`, `ctrl+shift+x` | Select all, copy, cut |

## Chat

Press `tab` to focus the chat first.

Each turn's tool calls, agents and earlier narration fold into one line
under its reply, such as `▸ 14 tools · 2 agents · 3 hooks · 1m40s`.
Clicking the line also toggles it. `A` decides by the turns you can see,
then applies to every turn, the running one included; turns that start
later follow `tui.expand_actions`.

| Keys | Action |
| --- | --- |
| `j` / `k` (or arrows) | Next or previous item |
| `space` or `enter` | Expand or collapse the item; on a turn's summary line, show or fold that turn's actions |
| `A` | Expand every turn's actions, or fold them all when every turn on screen is already expanded. Shows a notice and changes nothing until a turn has folded |
| `l` (`right`) | Drill in: a subagent's session, a tool's full detail, or a diagram at full size |
| `h` (`left`) | Back out one level |
| `c` or `y` | Copy the item (a diagram copies its source) |
| `Y` | Copy a diagram, or the image in a tool's detail, as a PNG |
| `o` | Open a diagram in the browser. On a tool's row or in its detail, open the image it returned in your image viewer, or otherwise the file it names in its default app (text, source, images and HTML only) |
| `e` | On a tool's row or in its detail, open the file it names in `$EDITOR`, at the line `view` read from |
| `r` | On a tool's row or in its detail, show the file it names in Finder, Explorer or your file manager |
| `B` | Branch from the selected message |
| `J` / `K` | Scroll one line |
| `d` / `u`, `f` / `b` | Half page, full page |
| `g` / `G` | Top, bottom |
| `L` / `H` | Focus the sidebar, back to the chat |
| `esc` | Clear the selection |

## Queue dialog

Prompts sent while the agent is busy queue and run one turn each. The
dialog lists them in run order, then the parked prompts. While it's open
nothing queued starts.

| Keys | Action |
| --- | --- |
| `up` / `down` (`k` / `j`) | Choose |
| `enter` or `e` | Edit: pull the prompt into the composer and pause the queue (needs an empty composer) |
| `d` (`ctrl+x`, `delete`) | Delete (a parked prompt asks `y`/`n` first) |
| `K` / `J` (`shift+up` / `shift+down`) | Move a queued prompt up or down |
| `p` | Park a queued prompt |
| `s` | Send a parked prompt |
| `space` | Pause or resume the queue |
| `C` then `y` | Clear every queued prompt ("Clear Queue" in the palette opens this question) |
| `esc` | Close |

A paused queue says so in the pill and runs only when you resume it;
resuming with the dialog open starts it once you close the dialog. A
failed or cancelled turn pauses the prompts behind it; a prompt you send
on an idle session still runs straight away. Parked prompts survive
`/reload-instance` (without their files), and prompts still queued come
back parked, so they wait until you send them.

## Drilled into a subagent

Under a drilled-in subagent's chat is its message composer: who you're
messaging and what it's doing, the messages queued for it, and the input.
A message reaches the subagent at its next step, so it doesn't lose what
it's in the middle of; interrupting cuts off the running tool and starts
again with your message. The badge in the input's gutter shows how Enter
will send, and the line under it says what that does.

| Keys | Action |
| --- | --- |
| `tab` | Focus the composer, or go back to the chat |
| `enter` | Send the message in the shown mode |
| `alt+i` (`ctrl+enter` where supported) | Cycle the mode: answer (`↩`, leads only), next step (`→`), interrupt (`!`) |
| `ctrl+j` (`shift+enter`, `alt+enter`) | New line |
| `↑` on an empty input | Select your newest queued message; `↑`/`↓` move, `↓` past the newest returns to the input |
| `enter` on a selected message | Take it back into the input; re-sent, it goes to the end of the queue |
| `delete` or `backspace` on a selected message | Remove it before the subagent reads it |
| `esc` | Leave the composer, keeping what you typed; pressed again, cancel this subagent |

After a send the mode goes back to next step. Messages the chief queued,
its answers among them, show as "(from chief)" and can't be taken back.

In the chief window (`anvil --chief`) a lead's composer does more:

- When the lead has questions with no answer on its way, the mode starts
  on answering the newest (`↩ answer q<id>`); `alt+i` goes through each
  question, newest first, then next step and interrupt. An answer goes to
  the lead as if the chief had sent it, and the chief hears that you
  answered. If the chief answers the question while you type, the mode
  falls back to next step and says so.
- Once the lead has stopped, `enter` answers its question, or otherwise
  sends your message to the chief as `About <handle>: <text>`, queued like
  any prompt. Other stopped subagents take no messages: their parent
  resumes them.
- Cancelling takes a second `esc` within two seconds, so the `esc` that
  closes the Leads panel can't end a lead. `ctrl+x` opens the panel even
  while the composer has focus.

`esc` here never cancels the main turn. Back out with `h` first for that.
A subagent always reads your message before it finishes. If it's cancelled
or fails first, the message comes back to the main prompt so you can pass
it to the orchestrator instead.

## Permission prompts

| Keys | Action |
| --- | --- |
| `a` | Allow once |
| `s` | Allow for this session |
| `f` | Allow forever (writes a rule to your config) |
| `d` | Deny |
| `e` | Edit the pattern before granting |
| `t` | Switch between unified and split diffs |
| `ctrl+f` | Fullscreen |

## Slash commands

Besides your own commands and skills, these are built in:

| Command | Action |
| --- | --- |
| `/new` | Start a new session |
| `/sessions` | Switch session |
| `/tree` | Show the session tree |
| `/branch` | Branch from a message |
| `/reload-instance` | Restart on the `anvil` binary on disk, keeping the session |
