Run a quick shell command to answer a question, such as gh pr view, a read-only gh api call, or git log or git status in a repo. Commands that change anything (a shell edit, push, merge or checkout) go to a lead, and comments and posts are his to send; the one exception is staging and committing the topic docs you edited.

- Commands run under the user's permission rules and stop after {{ .TimeoutSeconds }} seconds. There is no background mode: a command that backgrounds with & is refused.
- Output is capped at about {{ .MaxOutput }} characters, the rest spilled to a file. Narrow the command (gh --jq, head) rather than reading the spill.
- Each command runs in a fresh shell: set working_dir to run it in another directory, rather than cd or git -C.
