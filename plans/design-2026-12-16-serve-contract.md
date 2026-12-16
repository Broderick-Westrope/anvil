# `anvil serve` Contract Design Doc

**TL;DR:** Frontends reach Anvil through one contract: RPC-shaped JSON calls (`POST /v1/call/{method}`) plus one ordered event stream per client (`GET /v1/events`, SSE framing), carried over HTTP on a user-only Unix socket or named pipe, and on loopback or tailnet TCP with a token. Every event is stamped with an instance-wide sequence number at the moment its service publishes it, so clients get a snapshot, then exact ordered changes, then cursor resume. Prompts and questions are state plus an answer command where the first answer wins. The contract is served first from inside an ordinary Anvil process (`--listen`), not a new daemon, so the GUI gets real data without moving the TUI or deciding topology.

**Problem:** Every Anvil window is its own process and its own frontend. The GUI (T82), one chief reachable from every window (T43), a phone, an ACP adapter and agent test harnesses all need a second client to reach a running Anvil, and nothing can. The in-process seam (`workspace.Workspace`, 116 methods) can't go on a wire: it passes closures and `*tea.Program`, returns interface-typed parts and `error` fields, and its live state is read from `Draw` with no events (`plans/survey-2026-12-16-serve-contract-inventory.md`, the "inventory").

**Goal:** One versioned contract any client can use: Go TUI, TypeScript GUI, `anvil run`, the `anvil api` CLI, later an ACP adapter. Whether it's served by a window, the chief, or a daemon hosting many projects is a topology choice behind the contract, not part of it.

**Scope:**
- In: the wire (carrier, framing, envelope, errors, versioning, identity, auth); the event journal and its delivery classes; scopes and snapshots; prompts, questions and holds; presence; the runtime-scope rules; `--listen`, `anvil api`, and an attach-mode TUI client as a spike to measure the cost of moving the TUI onto the contract.
- Out:
  - A general daemon with auto-start, drain-and-restart and in-process fallback. Built once "every window is a client" or memory is felt in use; the contract doesn't change when it lands.
  - Several projects in one process. MCP, LSP, skills, shell and `os.Chdir`/`os.Setenv` are process-global (inventory §6); removing that is its own project.
  - A TypeScript client and schema generation. The Go types are written so a generator can follow; the GUI POC decides when.
  - Server-side notifications (desktop toast when no client is focused, a phone push hook). The attention entity carries `notified_at` so one channel fires when it lands.

**Constraints:** One maintainer plus agents. macOS first; Linux; Windows must build. Endpoint reachable only by the current user (ADR 0005). Old binaries keep running against the same DB, so the ADR 0012 lease and DB claims stay. The TUI keeps working, in-process, at every step. Agents can't use `curl`/`wget`/`nc` from Anvil's bash tool, so `anvil api` is their way in.

**Design:**

```mermaid
flowchart LR
  subgraph proc["Anvil process (window, chief, or later a daemon)"]
    svc["services: messages, sessions, permissions,<br/>coordinator, MCP, LSP, skills, jobs"] -- "publish (tap, same goroutine)" --> j["journal: seq, ring, entity versions"]
    svc --> ui["in-process TUI (AppWorkspace)"]
    j --> srv["api server"]
    srv -- "calls" --> svc
  end
  srv <-- "HTTP: POST /v1/call, GET /v1/events" --> tui2["attached TUI (RemoteWorkspace)"]
  srv <--> gui["GUI (browser / Tauri)"]
  srv <--> cli["anvil api, anvil run"]
```

1. **Carrier.** HTTP/1.1. `POST /v1/call/{method}` with a JSON body returns `200 {"result": ..., "seq": "<cursor>"}` or an error status with `{"error": {"reason", "message"}, "seq"}`. Method names are `noun.verb` (`turn.submit`, `queue.edit`, `permission.answer`), because the API has far more verbs than nouns. `GET /v1/events?client=<id>&scopes=...&since=<cursor>` streams `text/event-stream`: `id: <cursor>`, `event: <type>`, `data: <json>`; browsers read it with `fetch`, never `EventSource` (which can't send the token header). The first event is `snapshot` (or `resumed`); a `head` event carries the current cursor with every 15s heartbeat.
2. **Envelope.** Every event is `{seq, type, class, scope, version?, data}`. Cursors are opaque strings to clients (today `<epoch>.<seq>`), so a front process can later encode several instances' positions without breaking clients.
3. **Journal.** `pubsub.Broker` gains a tap called synchronously by `Publish`/`PublishMustDeliver` on the publisher's goroutine, before fan-out. The app wires a tap on each of the 13 event sources into one journal, which stamps `seq` under its own mutex and appends to a ring bounded by bytes. Order is publish order, so nothing between the source and the journal can drop or reorder (today's two 64-slot hops can). The journal is not persisted; SQLite stays the source of truth.
4. **Delivery classes.** `ordered` (created/deleted, terminal message updates, turn finished, prompt opened or resolved): never coalesced. `state` (an entity's full current value: session row, queue, modes, job, MCP/LSP server, lead, config projection), keyed by entity with a `version`; a lagging client gets only the latest per key. `append`: when a message update only grows the text of the same-typed last text, reasoning or tool-input part, the journal emits `{message_id, part, offset, text}` instead of the whole message, diffing against the last version it stamped for that message. Anything else (a reset on retry, a new part, a finish) is a full `message.updated`. A client applies an append only if its copy of that part has length `offset`, and refetches the message otherwise.
5. **Slow clients.** Each stream has a cursor into the ring and its own writer; publishing never waits on a client. A writer more than 256 events behind coalesces by class; one that falls off the ring gets `resync` and a fresh snapshot.
6. **Scopes and snapshots.** Three fixed scope kinds, never client-written queries: `global` (instance info, attention items, chief session IDs, background children across sessions, modes), `project` (config projection, MCP/LSP/skills status, jobs, the model), `session:<id>` (messages, queue, holds, steers, running state). A snapshot records the head cursor first, then reads current state from the services; events after that cursor are applied over it, and `state` events are idempotent by version, so no global lock is needed. `events.scope` (a call) changes an open stream's scopes and injects a snapshot for what was added, so moving focus doesn't reconnect.
7. **Queries.** Transcripts, session lists and the message tree are paged calls whose result carries the cursor they are consistent with; a client drops older events for that scope.
8. **Prompts and questions are state.** A pending permission, an open lead question and an MCP OAuth flow are entities in their scope's snapshot and in `global.attention`. `permission.answer {id, decision}` replaces the four grant/deny methods; `question.answer` keeps ADR 0012's DB claim. The first valid answer wins under the owning service's lock; later answers get `already_resolved` naming the winner; everyone sees the `resolved` event. There are no server-to-client requests. OAuth returns an operation whose `url` the calling client opens if it is on the same host (`same_host` is set only for socket peers), else `same_host_required`.
9. **Client identity, presence and holds.** A client picks a `client` ID and sends it on the stream and every call (`X-Anvil-Client`, or the `client` query parameter). It reports presence with `client.presence {viewing, focused, composer: {draft, navigating}}`, which replaces `SetComposerState`. Holds (queue dialog open, queue edit) carry an ID and belong to the client; they are released when the client has neither an open stream nor a call or `client.ping` for 30s. The job waker reads aggregated presence: a draft blocks a wake only while its client was focused in the last 10 minutes.
10. **Commands are idempotent and detached.** Every mutating call carries `Idempotency-Key`; the server remembers results by key for the epoch, so a retry after a dropped connection returns the first result instead of starting a second turn. Handlers run on the instance's context, not the request's, so a dropped connection can't leave a command half done; long operations (OAuth, branch summary) are entities with `operation.cancel`.
11. **Read-your-writes.** A call's result carries the cursor after its effects were published. The Go client's store waits (with a timeout) until its stream passes that cursor before the call returns; `head` events bound the wait when the change is outside the client's scopes.
12. **Runtime scope.** Each runtime setting the inventory found per process gets one scope: instance (yolo and bouncer mode, the preferred model, chief role, job wakes), session (pending permission prompts, a turn's model override, auto-approve for `anvil run`), or client (presence, holds). Per-client actions that disturb others leave the API: `LSPStopAll` (idle reaping covers it), `AgentPause` and `AgentInterruptBackgroundTasks` (they are `/reload-instance`'s drain, internal to the host).
13. **Wire types.** Go structs in `internal/api`, standard library only, snake_case JSON, converted from internal types at the server (never the internal types themselves, so a refactor can't silently change the wire). Unions are `{"type", "data"}` with `marshalParts`' tags; unknown tags and event types are skipped. Tool inputs and result metadata stay JSON strings. Errors are strings; credentials never leave the host (the config projection reports `has_key`).
14. **Errors.** Stable `reason` strings: `not_found`, `not_queued`, `steer_delivered`, `busy`, `branch_summary_in_use`, `answer_in_flight`, `question_resolved`, `chief_read_only`, `lead_finishing`, `lead_closed`, `leaf_moved`, `already_resolved`, `same_host_required`, `bad_request`, `unknown_method`, `not_implemented`, `internal`. The Go client maps them back to the existing sentinels, so `errors.Is` keeps working.
15. **Versioning.** `/v1` in the path; `GET /v1/info` returns `{protocol, build_id, version, pid, epoch, instance: {working_dir, chief}}`. Additive changes need no bump: unknown fields, methods, event types and tags are ignored. A client attaches only to the same `build_id` unless started with `--attach-any`, so a worktree or test binary never drives the installed one.
16. **Endpoint and auth.** `--listen` binds `<data dir>/run/<pid>.sock` (dir `0700`, socket `0600`, peer UID checked) and writes `<data dir>/run/<pid>.json` (pid, start token, socket, working dir, chief). The socket listener refuses requests with `X-Forwarded-*` or `Forwarded` headers, so `tailscale serve` can't turn it into a tokenless door. TCP (`--listen tcp://127.0.0.1:0`) requires `Authorization: Bearer <token>` from `run/<pid>.token` (`0600`) and an `Origin` allow-list. Windows uses a named pipe with a DACL naming only the user's SID.

**Decisions:**

| Option (carrier) | For | Against | Verdict |
|---|---|---|---|
| HTTP calls + one SSE stream | Universal tooling; browser and phone native; concurrent calls without hand-written correlation; Connect-unary-shaped | Two channels need client IDs, idempotency keys and read-your-writes waits | **Chosen** |
| JSON-RPC over one duplex socket (WebSocket remotely) | One connection; LSP/Codex/ACP precedent | Its distinctive feature, server requests, duplicates state we need anyway (MCP 2026-07-28 removed them); one socket queues a 5 MB upload ahead of everything; hand-written correlation and cancel | Declined |
| Connect + protobuf | Typed, `buf breaking`, familiar from work | A second schema language for the easy half; ~25 tool payloads stay JSON strings; camelCase vs repo snake_case; codegen toolchain | Declined |
| REST resources + OpenAPI | Generators | Verbs outnumber nouns; stream generator support is thin | Declined |
| ACP as the core | ~190 clients | v2 preview; ~75 of 116 methods are extensions; branches flatten | Declined; an `anvil acp` adapter later |
| The DB as the API | Already shared | Browser and phone still need a gateway; freezes the storage schema; exposes credentials | Declined; its trigger-fed change log idea is noted for old-binary visibility |
| Server-built sync views | Clients stay thin | No offline or conflicts to solve; every state change must be modelled | Declined; scopes take the useful half |

- **First host is the process that already holds the work (`--listen`), not a daemon:** leads run inside the chief's process, so one embedded server reaches everything the cross-topic GUI shows. Declined: one daemon per project root (no memory gain, every worktree is a project, and a seq that can't span processes); a daemon now (auto-start, identity policy and the TUI migration all on the GUI's critical path).
- **Stamp at publish, not by tapping `app.events`:** the fan-in crosses two lossy buffers and separate goroutines, so "turn finished" can be stamped before "message finished". Declined: a global snapshot lock (services publish after releasing their own locks, so it would deadlock).
- **Appends guarded by type and offset, not stable part IDs:** a retry's reset or a finish's re-append changes the part list, which the guard turns into a full update; stable part IDs would touch `message.Service` and the DB format for no correctness gain. Accepted cost: edit and write tool inputs stream as whole strings until tool-input appends are measured to matter.
- **Holds expire on liveness, not stream presence alone:** half-open connections behind proxies can look alive for minutes, so `client.ping` is the lease.
- **Same-build attach by default:** with "compatible protocol, proceed", a test binary would drive the installed instance and its DB.

**Risks and Tradeoffs:**
- The TUI over the contract costs an estimated 25-40 UI files plus 3-5k lines of store and converters. The spike measures the real figure; if it's far higher, the TUI stays in-process and only new clients use the contract.
- Work done by processes that don't serve (old binaries, windows without `--listen`) never reaches the journal. Clients see it only through queries, until every process serves or a daemon owns the work.
- A host crash drops every attached client; they reconnect to a new epoch and resync.
- Per-instance runtime settings mean two clients on one instance share yolo and the model; that's the intended rule, and wrong if per-window yolo turns out to matter.
- Server-side presence rules for wakes are new behaviour; a forgotten focused tab could still hold wakes for 10 minutes.

**Success Criteria:**
- [ ] `anvil --listen` starts a normal window that also serves `/v1/info`, `/v1/call/*` and `/v1/events` on a `0600` socket, and writes its `run/<pid>.json`.
- [ ] `anvil api info`, `anvil api call session.list '{}'` and `anvil api events --scopes global --count 1` work against it.
- [ ] While the window's agent streams a reply, `anvil api events --scopes session:<id>` prints `append` events whose concatenated text equals the final message text, followed by a `message.updated` with `class: ordered`.
- [ ] Every event has a strictly increasing `seq`; a property test publishing from several goroutines finds no gap or reorder per source.
- [ ] Reconnecting with `since` inside the ring prints only events after it; a stale or foreign cursor yields `resync` then a snapshot.
- [ ] `turn.submit` retried with the same `Idempotency-Key` starts one turn.
- [ ] With two clients attached, a permission prompt answered by one gives the other `already_resolved` on its answer, and both see `permission.resolved`.
- [ ] A queue hold taken by a client that stops pinging is released within 45s.
- [ ] `anvil attach <pid>` runs the TUI against a listening window through `RemoteWorkspace`: open a session, read its transcript, send a prompt and watch it stream, answer a permission prompt, cancel a turn. Methods not yet carried return `not_implemented` and are listed in the spike report with the number of UI files each would touch.
- [ ] A call over the socket carrying `X-Forwarded-For` is refused; a TCP call without the token is refused.

**Context Files:**
- `plans/survey-2026-12-16-serve-contract-inventory.md`: every Workspace method, event stream, closure seam, bypass and per-process state the contract must carry.
- `internal/workspace/workspace.go`, `internal/workspace/app_workspace.go`: the seam the server adapts and `RemoteWorkspace` implements.
- `internal/pubsub/broker.go`: where the tap goes.
- `internal/app/app.go` (`setupEvents`, `InitOrchestratorAgent`): the 13 event sources.
- `internal/message/message.go` (`flushOne`, `marshalParts`): streaming snapshots and the part tags.
- `internal/permission/permission.go`: the one-prompt slot and the grant/deny paths first-answer-wins changes.
- `internal/app/job_waker.go`: the composer rule presence replaces.
- `docs/adr/0005-cross-instance-sharing.md`, `docs/adr/0012-chief-lease-and-question-claims.md`: the shared-process checklist and the claims that stay.
- Topics hub `tooling/research_notes/anvil-serve-contract/`: the six candidates and three reviews behind these decisions.
