# Sessions

## Finding sessions after a restart or force-quit

Anvil automatically records the current conversation in each interactive window,
including its working directory, full session ID, and title. After a restart,
logout, or force-quit, run this from any directory:

```bash
anvil session recover
anvil session recover --print-commands
```

The list shows the windows lost in the most recent interruption, grouped by
when they stopped. Add `--all` to include earlier interruptions, or `--json`
for machine-readable output. Windows still running (including detached
terminal multiplexer windows) are excluded, as are sessions that were deleted
or never got a message. Titles come from the session store, so they reflect
titles generated after the window was lost. No pinning or action before a
restart is needed, and listing records does not consume them or restart any
work.

`--print-commands` prints each session's title as a comment, followed by a
command that changes into its original directory and reopens it:

```bash
# Fix the flaky login test
cd '/path/to/project' && anvil --session <session-id>
```

Paste each `cd` line into a new terminal tab. Reopening a session dismisses its
interrupted record, so the list shrinks as you work through it. To dismiss
the rest without reopening them, run `anvil session recover --clear`. This
does not delete conversations or records owned by running windows. To
dismiss only some, pass their session IDs:
`anvil session recover --clear <session-id>...`. A script that closes a
window on purpose, such as killing its terminal tab, can use this so the
window isn't listed as interrupted.

A window counts as interrupted when it is killed, loses its terminal, or
receives `SIGTERM` (as macOS sends during restart and logout). Quitting
normally removes its record.

Records are private files in the global Anvil data directory's `recovery/`
folder (normally `~/.local/share/anvil/recovery/`). They are saved atomically
by a background writer when the current session or title changes, and
refreshed every minute so windows lost together can be grouped. A sudden kill
immediately after a switch can leave the previous session recorded. This only
tracks windows started with a build that supports recovery; it cannot
reconstruct windows killed before the feature was installed, and records
written before grouping existed are grouped by when they last changed. It does
not restore terminal layouts, in-flight tools, or unsent input.

## When the network or provider fails

A turn keeps going on its own through the failures that clear up by
themselves, so you can leave it running and come back later:

- **The network drops**, as when the laptop sleeps or the Wi-Fi goes.
  Anvil checks every minute or so whether the provider can be reached, and
  resumes the turn once it can, however long that takes. The status bar
  says it's waiting; esc stops the wait. After 10 minutes a desktop
  notification says which host doesn't answer, in case the network is fine
  and the provider or its URL isn't. A refused connection (a stopped local
  server, a wrong port) isn't treated as an outage: Anvil retries it twice
  and then says so.
- **The provider is overloaded or rate-limited.** Anvil retries up to five
  times, waiting 5s, 30s, then 2, 5 and 10 minutes, or what the provider
  asks for when that's longer, about 18 minutes in all. The status bar
  shows how long until the next try.

If the turn still fails, Anvil stops and says why in the chat, with a
desktop notification. Wakes that deliver a background result and the turn
that continues after the conversation is compacted recover the same way.
`anvil run` doesn't wait for the network, since nobody is watching: it
retries within the same budget and then exits with the error.

## Pinned Sessions

Sessions you plan to return to weeks later get lost. Pinning makes quitting
consequence-free: pin the work with a note, quit, and recall it later from
anywhere.

**Pin from the TUI:** open the command palette (`ctrl+p`) and select **Pin
Session**, optionally adding a note (e.g. "waiting on upstream fix").
Re-invoking it on a pinned session lets you update the note or unpin.

**Settle at quit:** quitting while the active session is pinned asks what to
do with the pin — keep it (default, one keystroke), unpin, or edit the note.
`Esc` cancels the quit. Crashes and `SIGKILL` never touch pins; only an
explicit choice changes them.

**Recall from anywhere:**

```bash
anvil session pinned          # interactive cross-project picker
anvil session list --pinned   # plain list; supports --json
```

In the picker: type to filter, `enter` resumes the session in its original
working directory (replacing the picker process), `tab` toggles a transcript
preview of where the session left off, `ctrl+x` unpins without resuming
(after a `y/n` confirmation), and `esc` quits. Sessions whose working
directory no longer exists are marked and can't be resumed until you point
them elsewhere with `--cwd`.

Pinned sessions also sort to the top of the in-TUI session switcher with a
`●` marker, and deleting one asks for extra confirmation.

The switcher refuses to delete a session while background subagents it
started are still running; wait for them or cancel them first.

## Titles

Anvil names a session after its first exchange, not just your opening
prompt, so "can you look at this?" still gets a useful title. The small
model writes it, falling back to the large model.

From the command palette (`ctrl+p`):

- **Rename Session** sets your own title, which Anvil then never changes.
  `anvil session rename <id> <title>` does the same from the shell.
- **Regenerate Title** writes a fresh one from the whole conversation so
  far. It replaces a title you set yourself and hands naming back to Anvil.

## Branching

Try a different prompt or continue from an earlier reply without deleting the original conversation.
All three entry points use the same navigation and send flow:

- **Shift+B:** press **Tab** to focus the root chat, select a user or assistant message with
  **↑/↓** or **j/k**, then press **Shift+B**. Lowercase **b** pages up.
- **`/branch`:** choose a user message from the current conversation path.
- **`/tree`:** choose a message from the session tree, including other branches.

### Choose a starting point

Anvil stops any running reply before navigating, then focuses the composer.

| Target          | Result                                                                                  |
| --------------- | --------------------------------------------------------------------------------------- |
| User message    | Moves to its parent and prefills the prompt for editing.                                 |
| Assistant reply | Moves to that reply so the next message continues after it. The composer stays unchanged. |
| Notice or summary | Moves onto it, so the next message follows it. The composer stays unchanged. |

Selecting the first user message starts an empty path in the same session.
User prefill replaces the composer with the original message: raw Markdown and line breaks are preserved,
commands appear as `/command args`, skills return as skill pills, and files and images return as attachments.
Skills declared by a command are reloaded when the command runs, rather than added as separate pills.
Up-arrow prompt history restores the same complete composer state; Down past the newest entry or Escape
restores your saved draft, including its files and skills.

Edit the prompt and press **Enter** to send normally. Slash commands and the command palette still work.
Sending clears the composer immediately, so pressing Enter twice without adding content sends the prompt only once.
The original continuation remains reachable through `/tree`.

### Return to the previous point

- **Before sending:** with the composer focused and the agent idle, press **Escape** to return to the
  previous conversation point and restore the original draft, attachments, skills, history and scroll position.
  Escape closes an open dialog, completion or attachment-delete mode first.
- **After sending:** empty the composer, including files and skills, then choose
  **Ctrl+P → Return to pre-branch conversation**. This restores the saved point and draft without deleting
  the new branch, stopping a running reply first if needed.

These return controls apply to all three entry points. If an unsent original draft is saved after sending,
return to it and send or clear it before choosing another branch point.

> [!WARNING]
> The saved pre-branch draft is in memory only. Recover it before quitting; restarting cannot restore it.
> The normal quit confirmation warns when a nonempty saved draft would be lost, but the pinned-session
> quit dialog does not show that warning. Branching and returning never roll back files or undo tool effects.

### Background results on branches

A background subagent's result, or a background command's completion, belongs to the branches that started
it: the ones whose conversation holds the tool call that launched it.

- A result whose job was started only on another branch waits there. It doesn't land on the branch you're
  on, and it doesn't wake the agent.
- When you move to a branch that started a job, Anvil adds the results it's missing as one notice under the
  point you moved to, before you type: results that reached another branch, and ones that waited for this
  one. The notice opens with "These results reached another branch of this conversation…". Moving never
  wakes the agent; it reads them with your next message.
- Returning to the same point reuses that notice instead of adding another.
- A command you set a watch on (`job_output` with a pattern) reports to whichever branch you're on, since
  the watch asked for it there.
- If Anvil can't add the notice, it says so in the status bar and the results arrive with your next message.

### Summarize the branch you left

When you rewind past an assistant reply, Anvil asks whether to summarize the branch you're leaving, so the
conversation you return to knows what it changed, decided and left open. This helps when you went off to do
one item of a plan or chase a bug and come back with "1 is done, let's do 2". Without a summary, the agent
has to rediscover the commits, worktrees and decisions the tangent made.

The picker lists **No summary** and each summarizer agent. Type in its field to tell the summarizer what to
focus on, then press **Enter**. **Escape** cancels the branch itself and returns you to where you were.

The summary runs in the background as a subagent, in the chat where you'll send your next message. You can
keep typing while it works; a message you send queues behind it and lands after it. Once it's done:

- It shows as a subagent like any other. Press **→** or **l** on it, or click it, to open the
  summarizer's own session and read the summary.
- If it fails, the subagent is marked failed and the status bar says why. **Ctrl+P → Dismiss Branch
  Summary Error** removes it.
- It records what the tangent's tool calls did: files changed, and each `git`, `gh` and `wtp` command
  with how it ended and the SHAs and pull request URLs it printed. These come from the commands
  themselves, not the model.
- It reaches the model labelled as a summary written by an agent, not as something you said.

| To | Do |
| --- | --- |
| Stop a summary that's running | **Escape** or **Ctrl+C**, or **Ctrl+P → Cancel Branch Summary**. The rewind stays. |
| Drop a summary before sending | **Ctrl+P → Discard Branch Summary**, or return to the pre-branch conversation |
| Rewind again | Wait for the summary or cancel it first; Anvil won't rewind while one runs |

While a summary runs, toggling an MCP server is refused, and model or reasoning changes take effect without
being recorded in the conversation. Either would move the conversation past the point the summary is for.

A summary you rewind or switch away from is part of the branch you're leaving, so Anvil offers to summarize
it again, even when nothing else was said after it. The new summary carries forward the earlier one's text
and the commands it recorded. Rewinding to the message a summary sits under only offers a summary if the
conversation went on past it.

Summaries are best-effort: the summarizer works from the branch's messages and the tool calls it can see,
with secrets redacted before anything is sent, and it may still get details wrong. It's a snapshot as of the
branch's last message, so check live `git` and `gh` state before relying on it.

Set `options.branch_summary.offer` to `always` to summarize with the default summarizer without asking, or to
`never` to turn summaries off. Plugins can add summarizers; see [Writing an agent](./plugins.md#writing-an-agent).
