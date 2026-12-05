Read output from a background job by ID; returns only new output since the previous call. Set wait=true to block until it completes, a pattern matches, or a timeout; set pattern with wait=false to be notified when a line matches.

<usage>
- Provide the job ID returned by bash or job_list
- Each call returns only output written since the previous job_output call
  on this job; the first call returns everything from the start, even
  after a command was auto-backgrounded with a preview of its output
- Output stays readable after the job ends, including across Anvil
  restarts, for {{ .LogRetentionDays }} days
</usage>

<parameters>
- full: return all output from the start instead of only new output; the
  next incremental call returns only output written after this one
- tail_lines: return only the last N lines of what this call would return,
  with "(K earlier lines omitted)"; the skipped lines count as read
- wait: block until the job completes, pattern matches, or timeout_seconds
  elapses; wait=false (the default) never blocks
- timeout_seconds: with wait=true, the maximum seconds to wait; defaults to
  {{ .DefaultWaitSeconds }}, values above {{ .MaxWaitSeconds }} are clamped to {{ .MaxWaitSeconds }}
- pattern: RE2 regex matched against stdout and stderr line by line,
  including lines that arrived before this call but were not yet read;
  cannot be combined with full=true
  - with wait=true: returns as soon as a line matches, with all new output
  - with wait=false: returns new output immediately and sets a one-shot
    watch; you get a notification when a matching line appears (at once if
    an unread line already matches). Each job has one watch; a new pattern
    replaces the previous one. The watch ends when the job exits
</parameters>

<tips>
- The read position is per job, so two agents reading the same job share
  it; use full=true if you lost track of earlier output
- Recommended workflow: start work with run_in_background=true, set a watch
  for its readiness line if it has one, and keep working; the completion or
  watch notification tells you when to look again
- Use wait=true only when you are blocked on the result
- For servers, use pattern (e.g. "listening on|ready") instead of sleep
  loops: wait=false to keep working, wait=true if you have nothing else to do
</tips>
