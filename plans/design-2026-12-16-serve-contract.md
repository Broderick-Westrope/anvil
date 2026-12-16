# `anvil serve` Contract Design Doc

**TL;DR:** Frontends reach Anvil through one contract: RPC-shaped JSON calls (`POST /v1/call/{method}`) plus one ordered event stream per client (`GET /v1/events`, SSE framing), carried over HTTP on a user-only Unix socket. Every change is stamped with an instance-wide sequence number when its service publishes it, and entities carry revisions so a late publish can't overwrite a newer one; clients get a snapshot, then ordered changes, then cursor resume. Prompts and questions are state plus an answer command where the first answer wins, and only a human's client may answer. The contract is served first from inside an ordinary Anvil process (`--listen`), not a new daemon, so the GUI gets real data without moving the TUI or deciding topology. The spike runs in three phases, each with a kill criterion, ending with a measured answer to "what does it cost to put the TUI on the contract?".

**Problem:** Every Anvil window is its own process and its own frontend. The GUI (T82), one chief reachable from every window (T43), a phone, an ACP adapter and agent test harnesses all need a second client to reach a running Anvil, and nothing can. The in-process seam (`workspace.Workspace`, 116 methods) can't go on a wire: it passes closures and `*tea.Program`, returns interface-typed parts and `error` fields, and its live state is read from `Draw` with no events (`plans/survey-2026-12-16-serve-contract-inventory.md`, the "inventory").

**Goal:** One versioned contract the Go TUI, a TypeScript GUI, the `anvil api` CLI and later an ACP adapter can use. Whether it's served by a window, the chief, or a daemon hosting many projects is a topology choice behind the contract.

**Scope:**
- In: the wire (carrier, framing, envelope, errors, versioning, identity, auth on the Unix socket); the journal with revisions and delivery classes; scopes and snapshots; prompts, questions, holds and presence; the runtime-scope rules; `--listen`; `anvil api`; an attach-mode TUI client (`anvil attach`) far enough to measure the cost of moving the TUI.
- Out (each with its trigger):
  - A general daemon (auto-start, drain-and-restart, in-process fallback): when "every window is a client" or memory is felt in use.
  - Several projects in one process: MCP, LSP, skills, shell and `os.Chdir`/`os.Setenv` are process-global (inventory §6). The package-global brokers also have one tap slot each, so only one serving App per process for now.
  - TCP with token and `Origin` allow-list: when the GUI client exists. Windows: builds, serves nothing (no named pipe yet).
  - `anvil run` as a client: its per-run model override rebuilds the process's models today (`OverridePreferredModel`), and it needs its own submission flags.
  - Per-session permission prompt slots: one pending prompt per process stays, as today.
  - A TypeScript client and schema generation; server-side notifications; journal coalescing tuning beyond "resync on overflow".

**Constraints:** One maintainer plus agents. macOS first; Linux; Windows must build. Endpoint reachable only by the current user (ADR 0005). Old binaries keep running against the same DB, so the ADR 0012 lease and DB claims stay. The TUI keeps working, in-process, at every step. Agents can't use `curl`/`wget`/`nc` from Anvil's bash tool, so `anvil api` is their way in, and it must not become a way around permission prompts.

**Design:**

```mermaid
flowchart LR
  subgraph proc["Anvil process (window, chief, or later a daemon)"]
    svc["services: messages, sessions, permissions,<br/>coordinator, MCP, LSP, skills, admission queue"] -- "publish / mark dirty<br/>(tap, same goroutine)" --> j["journal: seq, ring,<br/>revisions"]
    svc --> ui["in-process TUI (AppWorkspace, client 'local')"]
    j --> srv["api server"]
    srv -- "calls" --> svc
  end
  srv <-- "HTTP over unix socket:<br/>POST /v1/call, GET /v1/events" --> tui2["attached TUI (RemoteWorkspace)"]
  srv <--> cli["anvil api"]
  srv -. "later: TCP + token" .-> gui["GUI"]
```

1. **Carrier.** HTTP/1.1 over a Unix socket. `POST /v1/call/{method}` with a JSON body returns `200 {"result": ..., "seq": "<cursor>"}` or an error status with `{"error": {"reason", "message"}, "seq"}`. Methods are `noun.verb` (`turn.submit`, `queue.edit`, `permission.answer`), because the API has far more verbs than nouns. `GET /v1/events?client=<id>&scopes=...&since=<cursor>` streams `text/event-stream` (`id: <cursor>`, `event: <type>`, `data: <json>`). The first event is `snapshot` or `resumed`; `head` events carry the current cursor every 15s and right after each call from that client completes. Browsers will read the stream with `fetch`, not `EventSource`, and one tab per browser holds it (Web Locks), because HTTP/1.1 allows six connections per host.
2. **Envelope.** Every event is `{seq, type, class, scope, key?, data}`. Cursors are opaque strings to clients (today `<epoch>.<seq>`), so a front process can later encode several instances' positions without breaking clients.
3. **Journal and ordering.** `pubsub.Broker` gains a tap called synchronously by `Publish`/`PublishMustDeliver`, on the publisher's goroutine, before fan-out. The server taps every event source the app fans in and appends to one journal, which stamps `seq` under its mutex into a ring bounded by bytes. Publish order isn't always mutation order (`flushOne` publishes after releasing `s.mu`, so a timer flush can publish after a later sync flush), so entities carry a **revision** assigned where they change: messages get one in `beginFlush` under `s.mu` (and in `Create`), and the journal drops any message snapshot older than the last it stamped for that ID. Rule for every source: change, then publish. Not persisted; SQLite stays the source of truth.
4. **State entities without events.** Queue contents, yolo and bouncer modes and job state have no broker today. Their sources call `MarkDirty(kind, key)` after changing; the journal reads the current value through a registered reader when it stamps the mark, so the stamped value is never older than the mark. The spike adds marks for the admission queue and modes and lists the remaining sites with counts.
5. **Delivery classes.** `ordered` (created/deleted, terminal message updates, `turn.finished`, prompt opened or resolved): never dropped or merged. `state` (an entity's full current value), keyed by entity: a later one supersedes earlier ones. `append`: when a message update only grows the text of its last part (text, reasoning, or tool-call input, which grows by prefix in `AppendToolCallInput`) and that part has the same type, the journal emits `{message_id, part, offset, text}` instead of the whole message, diffing against the last revision it stamped. Anything else (a retry's reset, a new part, a finish re-appended by `AddFinish`) is a full `message.updated`. A client applies an append only if its copy of that part has length `offset`, and refetches the message otherwise.
6. **Slow clients.** Each stream has a cursor and its own writer; publishing never waits on a client. A writer that falls behind merges what it reads by class (`journal.Coalesce`); one that falls off the ring gets `resync` and a fresh snapshot.
7. **Scopes and snapshots.** Three fixed scope kinds: `global` (instance info, attention items: pending permission, open lead questions; background children; modes), `project` (MCP/LSP/skills status, the model, jobs), `session:<id>` (queue, busy, holds, and the session's message and session events). A snapshot records the head cursor first, then reads current state; the client applies later events over it, and state entries are full values, so no global lock is needed (one would deadlock against publishers that publish while holding their own lock, such as `promptHuman` under `requestMu`). `events.scope` changes an open stream's scopes and sends a snapshot of what was added, so moving focus doesn't reconnect.
8. **Queries.** Transcripts, session lists and the message tree are calls whose result carries the cursor they are consistent with (after `FlushAll`); a client drops older message events for that session.
9. **Turns.** `turn.submit {session_id, prompt, input}` returns `{disposition: started|queued, turn_id}` at admission. The server runs the turn on the instance's context and records an ordered `turn.finished {session_id, turn_id, error?}` when it ends, after the message's terminal flush, so errors the TUI used to get from `AgentRun`'s return reach every client.
10. **Prompts and questions are state.** A pending permission and an open lead question are entities in `global` and in their session's scope. `permission.answer {id, decision}` replaces the four grant/deny methods; `question.answer` keeps ADR 0012's DB claim. The first valid answer wins under the owning service's lock; later answers get `already_resolved`; everyone sees `permission.resolved`. `Grant`/`Deny` clear the active request before publishing (change, then publish). No server-to-client requests. MCP OAuth stays a same-host operation the TUI drives in its own process in the spike.
11. **Human-only methods.** `permission.answer`, `question.answer`, yolo and bouncer setters, and permanent permission grants are refused with `forbidden` when the caller's socket peer process descends from the serving process (macOS `LOCAL_PEERPID`, Linux `SO_PEERCRED`, then a parent walk). Every shell an agent starts is such a descendant, so an agent can't answer its own prompt through `anvil api`. Other methods stay open to agents.
12. **Client identity, presence and holds.** A client picks an ID and sends it on the stream and every call (`X-Anvil-Client` or `client=`); the in-process TUI is the synthetic client `local`. `client.presence {viewing, focused, composer: {draft, navigating}}` replaces `SetComposerState`. The job waker's rule becomes: a session is open if any client views it, and blocked if any client viewing it has a draft or is navigating and was focused in the last 10 minutes (unknown focus counts as focused); a timer re-checks when that window lapses. Zero viewers means no wake, as today. Holds (queue dialog open, queue edit) carry an ID and belong to their client; on a Unix socket an open stream keeps them alive, otherwise the last call or `client.ping`; they are released 30s after the client goes quiet.
13. **Commands are idempotent and detached.** Mutating calls carry `Idempotency-Key`; results are kept by `(client, key)` for 10 minutes, and a retry arriving while the first is running waits for it. Handlers run on the instance's context, never the request's, so a dropped connection can't leave a command half done.
14. **Read-your-writes.** A call's result carries the cursor after its effects were published. The Go client waits until its stream passes that cursor, bounded by the immediate `head` and a 2s timeout. Some TUI calls run synchronously in `Update` today (queue controls, permission answers, mode toggles), so in attach mode they block `Update` for a round trip: a deliberate, measured exception to `internal/ui/AGENTS.md`'s rule, since the alternative is reworking each call site into a `tea.Cmd`.
15. **Runtime scope.** Instance: yolo and bouncer mode, the preferred model, chief role, job wakes. Session: pending prompts (one slot per process for now). Client: presence, holds. Left out of the API: `LSPStopAll` (it disturbs other clients; idle reaping covers it when `lsp_idle_timeout > 0`), `AgentPause` and `AgentInterruptBackgroundTasks` (they are `/reload-instance`'s drain, internal to the host).
16. **Wire types.** Go structs in `internal/api`, standard library only, snake_case JSON, converted from internal types (`internal/workspace/apiconv`), so an internal refactor can't silently change the wire. Message parts keep the database encoding (`[{"type", "data"}]` with `marshalParts`' tags), which already must stay readable by every binary sharing the DB; unknown tags are skipped. Tool inputs and result metadata stay JSON strings. `error` fields become strings; credentials never leave the host. The Go client's stream reader allows 16 MiB events, so base64 tool results fit; media by reference comes later.
17. **Errors.** Stable `reason` strings (`not_found`, `not_queued`, `steer_delivered`, `busy`, `branch_summary_in_use`, `answer_in_flight`, `question_resolved`, `chief_read_only`, `lead_finishing`, `lead_closed`, `leaf_moved`, `already_resolved`, `same_host_required`, `forbidden`, `bad_request`, `unknown_method`, `not_implemented`, `internal`), mapped back to the existing sentinels by the Go client so `errors.Is` keeps working.
18. **Versioning and identity.** `/v1` in the path; `GET /v1/info` returns `{protocol, build_id, version, pid, epoch, head, instance}`. Additive changes need no bump. `build_id` is the sha256 of the executable. `anvil attach` and `anvil api` refuse a different `build_id` unless given `--attach-any`, so a worktree or test binary never drives the installed instance by accident.
19. **Endpoint.** `--listen` binds `<data dir>/run/<pid>.sock` (dir `0700`, socket `0600`, peer UID checked) and writes `<data dir>/run/<pid>.json` (pid, socket, working dir, chief, build id). The socket refuses requests carrying `Forwarded`, `X-Forwarded-*` or `Tailscale-*` headers, so a proxy can't turn it into a tokenless door. A client talks to one endpoint per user; several listening windows are a known gap (see Risks).

**Spike phases** (each must pass before the next starts):

| Phase | Builds | Kill criterion |
|---|---|---|
| 1. Journal at the source | Tap wiring, revisions, dirty marks for queue and modes, append diffing, `--listen` with `info`, `events`, a few calls, `anvil api` | A randomized test of timer and sync flushes, retries and resets ends with a client store that differs from `ListMessages` after `FlushAll`, or a `turn.finished` before the message's last revision; or the tap adds more than 1ms p99 to `flushOne` |
| 2. Two clients on one App | `permission.answer` first-wins, human-only gate, holds and presence, idempotency | First-wins or hold release can't be made correct without restructuring the permission service or admission queue |
| 3. TUI attach | `RemoteWorkspace` (read path first, then commands), `anvil attach` | More than 40 UI files or more than 5k lines of store and converters needed for the core flows; or worst-case `Update` stall above 50ms locally. Then the TUI stays in-process and only new clients use the contract |

**Decisions:**

| Option (carrier) | For | Against | Verdict |
|---|---|---|---|
| HTTP calls + one SSE stream | Universal tooling; browser and phone native; concurrent calls without hand-written correlation; shaped like Connect's unary calls | Two channels need client IDs, idempotency keys and read-your-writes waits | **Chosen** |
| JSON-RPC over one duplex socket | One connection; LSP/Codex/ACP precedent | Server requests duplicate state we need anyway (MCP 2026-07-28 removed them); one socket queues a 5 MB upload ahead of everything; hand-written correlation and cancel | Declined |
| Connect + protobuf | Typed, `buf breaking`, familiar from work | A second schema language for the easy half; ~25 tool payloads stay JSON strings; codegen toolchain | Declined |
| REST resources + OpenAPI | Generators | Verbs outnumber nouns; thin stream support in generators | Declined |
| ACP as the core | ~190 clients | v2 preview; ~75 of 116 methods are extensions; branches flatten | Declined; an `anvil acp` adapter later |
| The DB as the API | Already shared | Browser and phone still need a gateway; freezes the storage schema; exposes credentials | Declined |
| Server-built sync views | Thin clients | No offline or conflicts to solve; every change modelled twice | Declined; scopes take the useful half |

- **First host is the process that already holds the work (`--listen`):** leads run inside the chief's process, so one embedded server reaches everything the cross-topic GUI shows. Declined: one daemon per project root (no memory gain, every worktree is a project, a seq that can't span processes); a daemon now (auto-start, identity policy and the TUI migration on the GUI's critical path).
- **Stamp at publish plus revisions, not a tap on `app.events`:** the fan-in crosses two lossy buffers and separate goroutines. Revisions cover the remaining publish-after-unlock reorders.
- **Appends guarded by type and offset, not stable part IDs:** resets and re-appended finishes become full updates; stable part IDs would change `message.Service` and the stored format for no correctness gain.
- **Parts keep the DB encoding:** it is already a compatibility contract across binaries; a separate wire type per part would be a second one to keep in step.
- **Human-only by process ancestry, not an env marker:** an agent can unset an environment variable, but can't leave the serving process's tree.
- **Same-build attach by default:** with "compatible protocol, proceed", a test binary would drive the installed instance and its DB.
- **ADR 0005:** `--listen` serves clients rather than sharing memory, so it isn't the step-4 consumer; the daemon will be, and gets its ADR then.

**Deferred** (raised in review, kept out of v1, additive later): `diff.get` and `file.read` for remote review; a `leaf` parameter on transcript reads; failed runs and done-unseen leads as attention kinds; progress fields on background children; session labels for topic grouping; `anvil api wait` and per-reason exit codes; an environment policy for an auto-started daemon (moot while the host is a window the user started).

**Risks and Tradeoffs:**
- Work done by processes that don't serve (old binaries, windows without `--listen`) never reaches the journal; clients see it only through queries.
- With chief-per-session, or `--listen` on several windows, a GUI would merge several endpoints with no shared order. If that's how Brodie ends up working, the daemon (or a front process owning the sequencer) moves up.
- A host crash drops every attached client; they reconnect to a new epoch and resync.
- Instance-wide runtime settings mean two clients share yolo and the model; wrong if per-window yolo turns out to matter.
- Attach mode blocks `Update` on synchronous calls; phase 3 measures how long.

**Success Criteria:**
- [ ] Phase 1: `anvil --listen` serves `/v1/info`, `/v1/call/*` and `/v1/events` on a `0600` socket and writes `run/<pid>.json`; `anvil api info`, `anvil api call session.list '{}'` and `anvil api events` work against it.
- [ ] Phase 1: a client applying the event stream for a streamed reply reconstructs the final message byte for byte; the spike report gives append bytes against today's whole-message snapshot bytes for the same reply, and the tap's p99 cost in `flushOne`.
- [ ] Phase 1: the randomized flush test passes (store equals `ListMessages` after `FlushAll`; no `turn.finished` before the final revision).
- [ ] Phase 1: reconnecting with `since` inside the ring yields only later events; a foreign or evicted cursor yields `resync` then a snapshot.
- [ ] Phase 2: with two clients attached, a permission prompt answered by one gives the other `already_resolved`, and both see `permission.resolved`.
- [ ] Phase 2: `anvil api call permission.answer ...` run from the listening window's own bash tool gets `forbidden`.
- [ ] Phase 2: `turn.submit` retried with the same `Idempotency-Key` starts one turn.
- [ ] Phase 2: a queue hold taken by an attached client is released within 45s of that client disconnecting.
- [ ] Phase 3: `anvil attach <pid>` runs the TUI against a listening window: open a session, read its transcript, send a prompt and watch it stream, see a provider error, answer a permission prompt, cancel a turn.
- [ ] Phase 3: the spike report lists every Workspace method as carried, changed shape, or `not_implemented`, with UI files and lines touched, store and converter lines, and the worst `Update` stall measured.
- [ ] A request over the socket carrying `X-Forwarded-For` is refused.

**Context Files:**
- `plans/survey-2026-12-16-serve-contract-inventory.md`: every Workspace method, event stream, closure seam, bypass and per-process state.
- `internal/workspace/workspace.go`, `internal/workspace/app_workspace.go`: the seam the server adapts and `RemoteWorkspace` implements.
- `internal/pubsub/broker.go`: the tap.
- `internal/app/app.go` (`setupEvents`, `InitOrchestratorAgent`): the event sources.
- `internal/message/message.go` (`flushOne`, `beginFlush`, `marshalParts`): streaming snapshots, revisions, part encoding.
- `internal/permission/permission.go`: the one-prompt slot and the grant/deny publish order.
- `internal/agent/admission*.go`: the queue, its holds, and where dirty marks go.
- `internal/app/job_waker.go`: the composer rule presence replaces.
- `docs/adr/0005-cross-instance-sharing.md`, `docs/adr/0012-chief-lease-and-question-claims.md`.
- Topics hub `tooling/research_notes/anvil-serve-contract/`: the six candidates and the reviews behind these decisions.
