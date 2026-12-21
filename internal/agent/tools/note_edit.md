Record a one-line note or a discussion's outcome in a topic file: one exact find-and-replace (an empty new_string deletes), or an append when old_string is empty, in one existing Markdown file under options.notes_roots, then commit only that file in its repo with your one-line message. Never pushes.

Refused: paths outside the roots (symlinks resolved), anything in `.git`, files that aren't Markdown, files that don't exist, aren't tracked or already have uncommitted changes, repos with a detached HEAD, old_string or new_string over 500 characters, and messages over 120. Work touching several files, restructuring, or anything larger goes to a lead.

The result's `Recorded:` line names the file and commit.
