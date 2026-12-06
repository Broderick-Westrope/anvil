List background jobs started by bash (run_in_background or auto-backgrounded).
Background subagents started with task are not listed; their results arrive
as notices.

<usage>
- Call with no parameters to list jobs owned by the current session
- Set all=true to list jobs from every session in this Anvil process,
  including other sessions and other agents' jobs
- Without all, the list also includes this session's jobs from earlier
  Anvil runs and from other Anvil processes; job IDs are unique across
  restarts
</usage>

<when_to_use>
- Rediscover job IDs after context loss or compaction
- Before starting a long-lived server, tunnel, or watcher, check whether
  one is already running that you can reuse
- Check which jobs are still running before finishing a task
</when_to_use>

<tips>
- Use job_output with a listed ID to read its output
- Use job_kill with a listed ID to stop a job you no longer need
</tips>
