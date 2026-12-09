# 0012: One chief by a file lease and a marked session, and lead questions claimed in deliverNotices

**Status:** Accepted
**Date:** 2026-12-08

## Context

The user runs many Anvil windows against one database, and wants exactly one chief of staff among them (`plans/completed/design-2026-12-06-chief-and-leads.md`). Two windows acting as the chief would each start leads the other can't see, and any window can open any session, including the chief's. Leads ask the chief questions that must reach it exactly once, even when the chief's process crashes or reloads between a question's insert and its notice, and older binaries without the chief guards may still be running against the same database.

## Decision

The chief is decided twice, at two levels. `anvil --chief` takes an exclusive file lock, `locks/chief.lock` in the global data dir, before its workspace starts, and only the holder sets `config.Overrides.ChiefSessionID`. Which session is the chief is a `chief_session` row, the chief mark, moved only by `CreateChiefSession` (`--chief --fresh`) in the same transaction that creates the new session. Every process that doesn't hold the lease refuses writes to the marked session through `session.RefuseChiefWrite`, and refuses them too when it can't read the mark. Lead questions are rows in `lead_questions`, and a question's notice is delivered only by claiming `notified_at` with a conditional update inside the `deliverNotices` transaction that persists the notice, as background results claim `subagent_calls.notified_at`. Only the lease holder queues question notices, and it recovers questions and answers other processes left behind on every jobs heartbeat.

## Alternatives

- **A lease row in the database.** It needs a staleness rule, and after a laptop sleep every heartbeat looks stale. The kernel drops a file lock when its process dies, crash or exec included, with no rule at all.
- **Keep the chief session ID in `chief.json`.** A window that isn't the chief would have to trust a file another process may be rewriting, and `--fresh` couldn't move the mark atomically with creating the session.
- **A server that every window talks to.** It's the clean end state if the user wants the same chief in every window, but it's a large, hard-to-reverse bet on an unproven concept, and Anvil removed its server stack in https://github.com/Broderick-Westrope/anvil/pull/37.
- **Questions as `subagent_calls` rows, or tracked in memory.** A call row can't hold several open questions or a proposal, and memory doesn't survive the crash recovery has to handle.
- **Deliver question notices outside `deliverNotices`.** Two processes, or one process across a reload, could each deliver the same question.

## Consequences

- Losing the lease race on `/reload-instance` costs a restart, not the chief session, since only the holder writes to it.
- A window that can't read the mark refuses every write the guard covers and adopts no background calls until it can read it again, rather than risk writing into the chief.
- Outside chief mode, every top-level run (`Run`, `RunWake`, `Summarize`) reads the chief mark once to refuse a run of the chief's session, and fails closed when it can't. A child session's run also looks up whether it's a lead's; a session whose ID isn't a task call's is never a lead, so top-level runs skip that lookup.
- Binaries from before the chief existed skip every guard, so all of them must be replaced and restarted before the first `anvil --chief`.
- Anything that delivers a question's notice must claim `notified_at` in the notice's transaction. Revisit both halves if the chief moves to a server.
- Exactly-once delivery covers questions and background results only. The `ResultUpdate` notices that tell the chief "You answered", "You messaged" or that a question is open again have no row: they live in this process's notice queue and are lost if it crashes or reloads before delivering them.
