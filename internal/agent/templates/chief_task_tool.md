Start a lead: a background subagent that owns one piece of work. Every call starts or resumes a lead, and every lead runs in the background: the call returns the lead's `subagent_id` at once, and its result arrives on its own as a notice at your next step, or starts a new turn if you're idle. Don't poll or redo the lead's work while you wait. When nothing else is left, end your turn: that is how you wait.

`prompt` is the lead's brief and `description` names the work in 2-4 words starting with its topic; it becomes the lead's handle. `label` is required for a new lead: at most 8 words telling the user what the lead is doing, the title of its sheet in his queue.

To start a lead on a command from `<available_commands>`, set `command` to its name without the slash and `arguments` to its arguments as they'd be typed after its name; `skills` adds skills to the ones the command preloads. The lead gets your brief, then the command expanded. You never see the command's text.

To steer a lead you started, call `task` with `resume` set to its `subagent_id` and `prompt` set to your message. A running lead reads it at its next step; a stopped one continues in the background with its history, so don't repeat context it already has. A command can't be sent with `resume`: a new command is a new task for a new lead.
