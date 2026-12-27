//! A two-endpoint model for scenes and tests: the chief host in the topics hub, holding every
//! lead, and a directory host in `tidepool/` with two prompts, one from a lead's subagent (shown) and
//! one from an ordinary session (not), built by feeding snapshots through the same path live data
//! takes.

use std::cell::Cell;
use std::collections::BTreeMap;

use serde_json::{Value, json};

use crate::api::Endpoint;
use crate::model::{Model, Update};
use crate::transcript::{Receipt, ReceiptState, Transcript};
use crate::wire::StreamMsg;

/// The fixture's clock, Unix ms: 15:12 on 20 Dec 2026, UTC.
pub const NOW: i64 = 1_797_779_520_000;

const MIN: i64 = 60_000;

/// A path whose file name has nowhere to break, wider than any card, that [`stretched`] appends
/// to human text.
pub const LONG_TOKEN: &str = "~/dev/tidepool/charts/tidepool_tide_decay_backfill_for_the_november_ferry_schedule_and_the_studio_site_export_with_every_gate_owner_and_its_rollout_date.json";

/// The fields [`stretched`] lengthens: text a person reads. IDs, keys, handles, states, kinds,
/// URLs, hashes and times stay as they are.
const TEXT_FIELDS: &[&str] = &[
    "label",
    "result",
    "body",
    "proposal",
    "answer",
    "reason",
    "waiting_on",
    "error",
    "pr_error",
    "subject",
    "path",
    "branch",
    "worktree",
    "repo",
    "title",
    "lead_title",
    "content",
    "active_form",
    "text",
    "description",
    "summary",
    "input",
    "question",
];

thread_local! {
    static STRETCHING: Cell<bool> = const { Cell::new(false) };
}

/// Runs `f` with every fixture it builds stretched: each non-empty human text field gains a space
/// and [`LONG_TOKEN`], so layouts are tested against words wider than their boxes.
pub fn stretched<R>(f: impl FnOnce() -> R) -> R {
    STRETCHING.set(true);
    let out = f();
    STRETCHING.set(false);
    out
}

/// `value` with its human text stretched, while [`stretched`] runs.
fn stretch(mut value: Value) -> Value {
    if STRETCHING.get() {
        lengthen(&mut value);
    }
    value
}

fn lengthen(value: &mut Value) {
    match value {
        Value::Object(fields) => {
            for (name, field) in fields {
                match field {
                    // A string holding JSON (a tool call's input) is data, not text.
                    Value::String(text) if TEXT_FIELDS.contains(&name.as_str()) && !text.is_empty() && !text.starts_with('{') => {
                        text.push(' ');
                        text.push_str(LONG_TOKEN);
                    }
                    _ => lengthen(field),
                }
            }
        }
        Value::Array(items) => items.iter_mut().for_each(lengthen),
        _ => {}
    }
}

/// `text`, stretched while [`stretched`] runs.
fn stretch_text(text: &str) -> String {
    if STRETCHING.get() { format!("{text} {LONG_TOKEN}") } else { text.to_string() }
}

/// The briefs read for the leads whose host doesn't say what Brodie asked: the done
/// `lead-sse` and `lead-alerts`, whose question is open.
pub fn briefs() -> BTreeMap<String, crate::focus::Brief> {
    [("lead-sse", "Add an SSE event stream to anvil serve for the GUI"), ("lead-alerts", "Pick how studio-site escalates unacked pages")]
        .into_iter()
        .map(|(lead, brief)| (lead.to_string(), crate::focus::Brief::Found(stretch_text(brief))))
        .collect()
}

fn event(kind: &str, key: String, data: Value) -> crate::api::Event {
    crate::api::Event { kind: kind.into(), key, data: stretch(data), ..Default::default() }
}

fn endpoint(key: &str, dir: &str, chiefs: &[&str]) -> Endpoint {
    Endpoint {
        key: key.into(),
        pid: 100,
        socket: format!("/tmp/anvil-fixture/{key}.sock"),
        working_dir: dir.into(),
        chief_session_ids: chiefs.iter().map(|id| id.to_string()).collect(),
        protocol: 1,
        state: "ready".into(),
        ..Endpoint::default()
    }
}

fn snapshot(global: Value) -> StreamMsg {
    StreamMsg::Snapshot(serde_json::from_value(json!({"seq": "e1.10", "scopes": {"global": stretch(global)}})).expect("fixture snapshot"))
}

/// The done lead with one change, an open PR whose checks pass, reporting `result`.
fn lint_lead(result: &str) -> serde_json::Value {
    let ago = |minutes: i64| NOW - minutes * MIN;
    json!({
        "session_id": "lead-lint", "chief_session_id": "chief-topics", "handle": "tally-lint",
        "label": "Add lint rules for deploy-gate owners", "display_state": "done", "state_since": ago(14), "unseen": true,
        "result": result,
        "asked": {"kind": "prompt", "text": "Add a lint rule so every deploy gate names an owner, as a warning until January", "at": ago(62), "chief_message_id": "msg-chief-lint"},
        "created_at": ago(61), "cost": 2.41,
        "changes": [{
            "repo": "/Users/brodie/dev/tally", "worktree": "/Users/brodie/wt/tally-lint", "branch": "lint-rules",
            "base": "main", "ahead": 12, "unpushed": 0, "uncommitted": 0,
            "files": [{"path": "lint/rules/gate-owner.yaml", "added": 13, "deleted": 0}, {"path": "lint/config.go", "added": 5, "deleted": 1}],
            "commits": [
                {"sha": "4be1c0d9a2f37e6b8c5d0a1f2e3b4c5d6e7f8091", "subject": "Add the gate-owner lint rule as a warning", "committed_at": ago(40), "pushed": true},
                {"sha": "9c2e7a1b3d4f5e6a7b8c9d0e1f2a3b4c5d6e7f80", "subject": "Default Severity() to warning during a rollout", "committed_at": ago(30), "pushed": true},
                {"sha": "e07f3d2c1b0a9f8e7d6c5b4a3f2e1d0c9b8a7f61", "subject": "Rename the rollout test", "committed_at": ago(20), "pushed": true}
            ],
            "commits_base": "1a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d", "commits_head": "e07f3d2c1b0a9f8e7d6c5b4a3f2e1d0c9b8a7f61",
            "pr": {"number": 412, "url": "https://github.com/example/tally/pull/412", "state": "open", "checks": "success", "review_decision": "review_required"}
        }],
        "recorded": [{
            "repo": "/Users/brodie/notes/tally", "worktree": "/Users/brodie/notes/tally", "branch": "main", "on_default_branch": true,
            "files": [{"path": "open.md", "added": 1, "deleted": 1}, {"path": "notes.md", "added": 9, "deleted": 0}],
            "commits": [{"sha": "5d1e0f9a8b7c6d5e4f3a2b1c0d9e8f7a6b5c4d3e", "subject": "Record the gate-owner rollout", "committed_at": ago(15), "pushed": false}]
        }]
    })
}

const LINT_REPORT: &str = "**Added `gate-owner` as a warning, promoting to an error on 15 Jan.**\n\n- 11 existing gates fail the rule today; none of them block\n- `Severity()` now defaults to warning while a rule has an unpromoted rollout\n\nThe rule keeps its promotion date in its own file:\n\n```yaml\nseverity: warning\nrollout:\n  # promote to error once the backlog is under 5 gates\n  promote_after: 2027-01-15\n```\n\nReviewer flagged one nit (a test name) and it was fixed. No open concerns.";

pub fn model() -> Model {
    let mut model = Model::default();
    model.apply(Update::Hosts(vec![
        endpoint("chief", "/Users/brodie/dev/topics", &["chief-topics"]),
        endpoint("9f2c1a", "/Users/brodie/dev/tidepool", &[]),
    ]));

    let ago = |minutes: i64| NOW - minutes * MIN;
    model.apply(Update::Stream(
        "chief".into(),
        snapshot(json!({
            "leads": [
                {
                    "session_id": "lead-retry", "chief_session_id": "chief-topics", "handle": "pipeline-retry",
                    "label": "Stop flaky e2e tests blocking the deploy gate", "display_state": "working", "state_since": ago(52),
                    "created_at": ago(74), "current_activity": {"tool": "bash"}, "cost": 1.12,
                    "asked": {"kind": "answer", "question": "Make the deploy gate retry flaky e2e runs?", "text": "Yes, but keep it bounded", "at": ago(75)},
                    "questions": [{
                        "question_id": 41, "lead_id": "lead-retry", "chief_id": "chief-topics", "state": "proposed",
                        "handle": "pipeline-retry", "created_at": ago(52), "updated_at": ago(50),
                        "body": "Cap retries at 5, or time-box the retry loop to 10 minutes?\n\nI read through `gates/runner.go` and the last 30 days of CI. The runner retries any non-zero exit with **no cap**, and 41 runs were retried more than 3 times.\n\n- Capping at 5 bounds the cost of a stuck gate.\n- A 10-minute time box bounds the wait instead.\n\nI would like you to pick before I write the retry loop.",
                        "proposal": "Cap at 5 attempts with exponential backoff from 2s, and treat 503 like 429. Fail the gate with the last error attached.",
                        "chief": {"verdict": "proposed", "reason": "The retries doc only covers 429, so nothing says how 503 should behave."}
                    }]
                },
                lint_lead(LINT_REPORT),
                {
                    "session_id": "lead-sse", "chief_session_id": "chief-topics", "handle": "anvil-serve-sse",
                    "label": "serve: SSE event stream for the GUI", "display_state": "done", "state_since": ago(31), "unseen": false,
                    "created_at": ago(95), "cost": 3.80,
                    "changes": [{
                        "repo": "/Users/brodie/dev/anvil", "worktree": "/Users/brodie/wt/serve-sse", "branch": "anvil-serve-sse", "base": "main",
                        "ahead": 3, "uncommitted": 0, "files": [],
                        "pr": {"number": 231, "url": "https://github.com/Broderick-Westrope/anvil/pull/231", "state": "merged"}
                    }]
                },
                {
                    "session_id": "lead-flaky", "chief_session_id": "chief-topics", "handle": "ferry-flaky",
                    "label": "drafting gate retries for ferry", "display_state": "working", "state_since": ago(44),
                    "created_at": ago(44), "current_activity": {"tool": "edit"}
                },
                {
                    "session_id": "lead-cycle", "chief_session_id": "chief-topics", "handle": "cycle-time",
                    "label": "Chart cycle time per tally repo", "display_state": "working", "state_since": ago(18),
                    "created_at": ago(38), "current_activity": {"tool": "read"}, "cost": 0.64
                },
                {
                    "session_id": "lead-gate", "chief_session_id": "chief-topics", "handle": "gate-owners",
                    "label": "Map deploy-gate owners from CODEOWNERS", "display_state": "working", "state_since": ago(9),
                    "created_at": ago(27), "current_activity": {"tool": "grep"}, "cost": 0.38
                },
                {
                    "session_id": "lead-docs", "chief_session_id": "chief-topics", "handle": "serve-docs",
                    "label": "Document the serve contract's v1 writes", "display_state": "idle", "state_since": ago(12),
                    "created_at": ago(83)
                },
                {
                    "session_id": "lead-prune", "chief_session_id": "chief-topics", "handle": "wtp-prune-dry",
                    "label": "wtp prune: list what would be removed", "display_state": "interrupted", "state_since": ago(22), "unseen": true,
                    "created_at": ago(130),
                    "changes": [{
                        "repo": "/Users/brodie/dev/wtp", "worktree": "/Users/brodie/wt/wtp-prune", "branch": "wtp-prune-dry", "base": "main",
                        "ahead": 2, "unpushed": 2, "uncommitted": 1, "files": [{"path": "cmd/prune.go", "added": 48, "deleted": 6}]
                    }]
                },
                {
                    "session_id": "lead-decay", "chief_session_id": "chief-topics", "handle": "tide-decay",
                    "label": "Apply the daily tide decay", "display_state": "error", "state_since": ago(23), "created_at": ago(40),
                    "cost": 0.87,
                    "asked": {"kind": "prompt", "text": "Get tidepool's tides current before the ferry milestone", "at": ago(90), "via": "tidepool-sync"},
                    "result": "go test ./tides/decay/... failed to build\n\n$ go test ./tides/decay/...\n# tidepool/tides/decay\ndecay/apply.go:41:2: undefined: ledger.Snapshot\ndecay/apply.go:58:9: cannot use rate (variable of type float32) as float64 value in argument to ledger.Scale\nFAIL\ttidepool/tides/decay [build failed]\nexit status 1"
                },
                {
                    "session_id": "lead-alerts", "chief_session_id": "chief-topics", "handle": "studio-alerts",
                    "label": "Decide alert escalation", "display_state": "idle", "state_since": ago(31), "created_at": ago(66),
                    "questions": [{
                        "question_id": 57, "lead_id": "lead-alerts", "chief_id": "chief-topics", "state": "open",
                        "handle": "studio-alerts", "created_at": ago(31), "updated_at": ago(31),
                        "body": "An unacked page: escalate to the secondary after 5 minutes, or 10?"
                    }]
                }
            ],
            "pending_permissions": [{
                "id": "perm-1", "session_id": "lead-flaky", "tool_call_id": "call-9", "tool_name": "bash",
                "description": "Run the e2e suite against staging", "path": "/Users/brodie/wt/ferry-flaky",
                "input": "npm run e2e -- --project=staging --repeat-each=5", "created_at": ago(9)
            }]
        })),
    ));
    model.apply(Update::Stream(
        "9f2c1a".into(),
        snapshot(json!({
            "pending_permissions": [{
                "id": "perm-2", "session_id": "ses-tidepool", "tool_call_id": "call-3", "tool_name": "bash",
                "description": "Run the decay tests", "path": "/Users/brodie/dev/tidepool",
                "input": "go test ./tides/decay/... -run TestDecay -count=1", "created_at": ago(4)
            }, {
                "id": "perm-3", "session_id": "sub-cycle-1", "root_session_id": "lead-cycle", "tool_call_id": "call-5",
                "tool_name": "bash", "description": "Read merge times for the tally repos", "path": "/Users/brodie/dev/tally",
                "input": "gh pr list --state merged --limit 200 --json mergedAt,createdAt,author", "created_at": ago(6)
            }]
        })),
    ));
    model.apply(Update::Usage(
        serde_json::from_value(stretch(json!({
            "from": NOW - 15 * 60 * MIN, "to": NOW,
            "chiefs": [{
                "chief_session_id": "chief-topics", "cost": 14.12, "own_cost": 3.18,
                "leads": [
                    {"session_id": "lead-retry", "cost": 1.12},
                    {"session_id": "lead-lint", "cost": 2.41},
                    {"session_id": "lead-sse", "cost": 3.80},
                    {"session_id": "lead-cycle", "cost": 0.64},
                    {"session_id": "e7709e60-closed", "cost": 2.62, "handle": "decay-backfill", "label": "Backfill decay for November"},
                    {"session_id": "abe2ac90-unnamed", "cost": 0.35}
                ]
            }]
        })))
        .expect("fixture usage"),
    ));
    model
}

/// `lead-sse` with a second change, for the multi-change review: its merged PR in `anvil`, from
/// a host that sends no `commits`, and local work in `wtp`, the lead's two commits not pushed
/// and no range for Revu.
pub fn two_changes() -> crate::api::Event {
    event(
        "lead.changed",
        "lead:lead-sse".into(),
        json!({
            "session_id": "lead-sse", "chief_session_id": "chief-topics", "handle": "anvil-serve-sse",
            "label": "serve: SSE event stream for the GUI", "display_state": "done", "state_since": NOW - 31 * MIN,
            "created_at": NOW - 95 * MIN, "cost": 3.80,
            "result": "Streams every scope over SSE with cursor resume; `wtp` learns to list a host's run dir, not yet pushed.",
            "changes": [{
                "repo": "/Users/brodie/dev/anvil", "worktree": "/Users/brodie/wt/serve-sse", "branch": "anvil-serve-sse", "base": "main",
                "ahead": 3, "unpushed": 0, "uncommitted": 0,
                "files": [{"path": "internal/serve/sse.go", "added": 212, "deleted": 4}, {"path": "internal/serve/sse_test.go", "added": 140, "deleted": 0}],
                "pr": {"number": 231, "url": "https://github.com/Broderick-Westrope/anvil/pull/231", "state": "merged", "checks": "success"}
            }, {
                "repo": "/Users/brodie/dev/wtp", "worktree": "/Users/brodie/wt/wtp-prune", "branch": "wtp-prune-dry", "base": "main",
                "ahead": 2, "unpushed": 2, "uncommitted": 0, "files": [{"path": "cmd/run_dir.go", "added": 31, "deleted": 2}],
                "commits": [
                    {"sha": "5d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e", "subject": "List a host's run dir", "committed_at": NOW - 50 * MIN, "pushed": false},
                    {"sha": "6e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e0f", "subject": "Test the run dir listing", "committed_at": NOW - 40 * MIN, "pushed": false}
                ]
            }]
        }),
    )
}

/// The row kinds the main fixture lacks, for the `kinds` scene: a done lead whose PR is approved
/// and green, one whose report's first line is short, one with neither (a long report and no PR),
/// and a lead waiting on its own job.
pub fn row_kinds() -> Vec<crate::api::Event> {
    let ago = |minutes: i64| NOW - minutes * MIN;
    let leads = json!([
        {
            "session_id": "lead-ferry", "chief_session_id": "chief-topics", "handle": "ferry-sync",
            "label": "Get the ferry sync job (#318) merged", "display_state": "done", "state_since": ago(40), "created_at": ago(180),
            "result": "#318 is approved and its checks are green, so it only needs your merge.\n\nThe lead can't merge its own PR.",
            "changes": [{
                "repo": "/Users/brodie/dev/tally", "worktree": "/Users/brodie/wt/ferry-sync", "branch": "ferry-sync", "base": "main",
                "ahead": 4, "unpushed": 0, "uncommitted": 0, "files": [],
                "pr": {"number": 318, "url": "https://github.com/example/tally/pull/318", "state": "open", "checks": "success", "review_decision": "approved"}
            }]
        },
        {
            "session_id": "lead-disk", "chief_session_id": "chief-topics", "handle": "disk-cleanup",
            "label": "Free disk space: clear regenerable caches", "display_state": "done", "state_since": ago(12), "created_at": ago(35),
            "result": "Disk picks for you\n\nCleared 41 GB of caches that rebuild themselves. Another 60 GB is yours to choose from: old worktrees, simulator runtimes and model downloads."
        },
        {
            "session_id": "lead-bare", "chief_session_id": "chief-topics", "handle": "notes-tidy",
            "label": "Tidy the topic notes", "display_state": "done", "state_since": ago(8), "created_at": ago(20),
            "result": "Merged the three duplicate notes into one file and dropped the stale links, so every topic points at it."
        },
        {
            "session_id": "lead-tidepool", "chief_session_id": "chief-topics", "handle": "tidepool-charts",
            "label": "Land the tidepool charts for tomorrow's milestone", "display_state": "waiting", "state_since": ago(15), "created_at": ago(120),
            "waiting_on": "job: #427 review"
        }
    ]);
    let Value::Array(leads) = leads else { unreachable!("a JSON array") };
    leads
        .into_iter()
        .map(|lead| event("lead.changed", format!("lead:{}", lead["session_id"].as_str().expect("fixture session ID")), lead))
        .collect()
}

/// `@studio-alerts`'s question as one long paragraph with inline code and no blank line, the
/// shape real leads write.
pub fn long_question() -> crate::api::Event {
    event(
        "lead_question.changed",
        "question:57".into(),
        json!({
            "question_id": 57, "lead_id": "lead-alerts", "chief_id": "chief-topics", "state": "open", "handle": "studio-alerts",
            "created_at": NOW - 31 * MIN, "updated_at": i64::MAX,
            "body": "Should an unacked page escalate to the secondary after 5 minutes or 10? `alerts/escalate.go` hard-codes `SecondaryAfter = 10 * time.Minute`, and the last 30 days show 4 pages acked between minute 5 and 10, all by the primary, so 5 would have woken the secondary 4 times for nothing. The on-call doc (`docs/oncall.md`) says 5 but was written before the paging change in commit fe8b8e7a6c1394b96c3e3ac2658567ca9d69126c. I can change the constant and the doc together once you pick, or leave both at 10."
        }),
    )
}

/// `@studio-alerts`'s question as the wall real leads write, a 600-character paragraph, with
/// the chief's proposal in two paragraphs and a list and its reason for being unsure.
pub fn structured_question() -> crate::api::Event {
    event(
        "lead_question.changed",
        "question:58".into(),
        json!({
            "question_id": 58, "lead_id": "lead-alerts", "chief_id": "chief-topics", "state": "proposed", "handle": "studio-alerts",
            "created_at": NOW - 12 * MIN, "updated_at": i64::MAX,
            "body": "Which pages should page the secondary at night?\n\nThe escalation policy in `alerts/policy.yaml` pages the secondary for every unacked page after 10 minutes, day or night, and the last 30 days show 23 night pages, of which 19 were the nightly export's disk warning that clears itself by morning and 4 were real outages that the primary acked within 6 minutes, so the secondary was woken 19 times for a warning nobody needed to act on and never for an outage, and the on-call doc says night pages should be outages only but nothing in the policy says which alerts count as outages, so I would need a rule for that before I change the policy file or the doc.",
            "proposal": "Page the secondary at night only for alerts tagged `severity: critical`, and leave the export's disk warning to the morning.\n\nBefore changing the policy:\n\n- tag the 4 outage alerts `critical` in `alerts/rules.yaml`\n- add a test that a `warning` never escalates between 22:00 and 07:00\n- update the on-call doc in the same PR",
            "chief": {"verdict": "proposed", "reason": "The on-call doc and the policy disagree, and **only Brodie** knows which one the team meant."}
        }),
    )
}

pub fn asks() -> Vec<crate::api::Event> {
    let ask = |id: i64, minutes: i64, body: &str, proposal: &str| {
        event(
            "lead_question.changed",
            format!("question:{id}"),
            json!({
                "question_id": id, "lead_id": "chief-topics", "chief_id": "chief-topics",
                "state": if proposal.is_empty() { "open" } else { "proposed" }, "body": body, "proposal": proposal,
                "created_at": NOW - minutes * MIN, "notified_at": NOW - minutes * MIN, "updated_at": NOW - minutes * MIN
            }),
        )
    };
    vec![
        ask(
            61,
            22,
            "Point ferry at v0.1.1?\n\nThe release workflow cut tidepool v0.1.1 this morning, and ferry still pins it to an untagged commit. I'd rather not tag by hand. If you agree I'll start a lead to change the pin.",
            "Yes, v0.1.1 from the workflow",
        ),
        ask(
            62,
            11,
            "Start a lead on TLY-88?\n\nTLY-88 has a story, and the context a lead would need is in the studio-site PR's details. Nothing is started yet.",
            "",
        ),
    ]
}

/// `lead-lint` reporting with a Mermaid diagram.
pub fn diagram_report() -> crate::api::Event {
    let lead = lint_lead(
        "**Gate owners now come from CODEOWNERS.**\n\n```mermaid\nflowchart LR\n  co[CODEOWNERS] --> lint[gate-owner rule]\n  cfg[gate config] --> lint\n  lint -->|warning until 15 Jan| ci[CI]\n```\n\nThe rule reads both and warns on a gate with no owner.",
    );
    event("lead.changed", "lead:lead-lint".into(), lead)
}

/// `lead-lint` with a `Read:` line naming its PR and two documents, written to the user's own temp folder so
/// the `done-read` scene's chips show as there.
pub fn read_report() -> crate::api::Event {
    let dir = std::env::temp_dir().join("anvil-fixture-read");
    let docs = ["days/2026-12-21.md", "plans/design-2026-12-21-gate-owners.md", "notes.md"];
    for doc in docs {
        let path = dir.join(doc);
        std::fs::create_dir_all(path.parent().expect("fixture document folder")).expect("fixture document folder");
        std::fs::write(path, "# Fixture\n").expect("fixture document");
    }
    let dir = dir.display();
    let lead = lint_lead(&format!(
        "**Gate owners now come from CODEOWNERS.** The rule warns on a gate with no owner until 15 Jan, then fails.\n\nRecorded: `{dir}/notes.md`, commit 4f1c2d9\nRead: https://github.com/example/tally/pull/412, `{dir}/{}`, `{dir}/{}`",
        docs[0], docs[1]
    ));
    event("lead.changed", "lead:lead-lint".into(), lead)
}

/// `lead-lint` after its PR lookup failed, for the error line under its change.
pub fn failed_lookup() -> crate::api::Event {
    let mut lead = lint_lead(LINT_REPORT);
    lead["changes"][0]["pr_error"] = json!("gh pr view failed: HTTP 502 from api.github.com");
    event("lead.changed", "lead:lead-lint".into(), lead)
}

/// A small PNG, as Rune hands over a pasted screenshot.
pub fn screenshot() -> Vec<u8> {
    let mut pixels = Vec::new();
    for y in 0..60u32 {
        for x in 0..96u32 {
            pixels.extend_from_slice(&[(x * 2) as u8, (y * 3) as u8, 160, 255]);
        }
    }
    rune::ClipboardImage::from_rgba(96, 60, &pixels).expect("a test image").png().to_vec()
}

/// A text file to attach, under the temp folder's `anvil-fixture-attach`.
pub fn attached_notes() -> std::path::PathBuf {
    let path = std::env::temp_dir().join("anvil-fixture-attach").join("decay-plan.md");
    std::fs::create_dir_all(path.parent().expect("fixture folder")).expect("fixture folder");
    std::fs::write(&path, "# Decay plan\n").expect("fixture file");
    path
}

pub fn gate_messages() -> serde_json::Value {
    let at = |minutes: i64| NOW - minutes * MIN;
    let secs = |minutes: i64| at(minutes) / 1000;
    let call = |id: &str, name: &str, input: Value, minutes: i64, finished: bool| json!({"type": "tool_call", "data": {"id": id, "name": name, "input": stretch(input).to_string(), "finished": finished, "started_at": at(minutes)}});
    let result = |id: &str, name: &str, content: &str| json!({"type": "tool_result", "data": {"tool_call_id": id, "name": name, "content": content}});
    let failed = |id: &str, name: &str, content: &str| json!({"type": "tool_result", "data": {"tool_call_id": id, "name": name, "content": content, "metadata": json!({"exit_code": 1, "output": content}).to_string()}});
    let message = |id: &str, role: &str, minutes: i64, parts: Vec<Value>| json!({"id": id, "role": role, "session_id": "lead-gate", "parts": parts, "created_at": secs(minutes), "updated_at": secs(minutes), "message_type": "normal"});
    let review_one = "# Code Review\n\n**Verdict: REQUEST CHANGES** — two owners are guessed.\n\n## Critical\n\nNone.\n\n## Important\n\n- `owners.yaml:12` — tally's owner comes from the wiki\n- `owners.yaml:30` — ferry has two owners\n\n## Suggestions\n\n1. sort the file\n\nsubagent_id: reviewer-1";
    let review_two = "# Code Review\n\nOutcome: **APPROVE**. Both owners now come from CODEOWNERS.\n\n## Critical\n\nNone.\n\n## Important\n\nNone.\n\nsubagent_id: reviewer-2";
    let worktree = "/Users/brodie/Library/Application Support/wtp/worktrees/tally/feat/gate-owners";
    json!({"seq": "e1.40", "messages": [
        message("m1", "assistant", 40, vec![call("call-glob", "glob", json!({"pattern": "**/CODEOWNERS"}), 40, true)]),
        message("m2", "tool", 40, vec![result("call-glob", "glob", "tally/CODEOWNERS")]),
        message("m3", "assistant", 38, vec![
            json!({"type": "text", "data": {"text": stretch_text("Mapping the gates first.")}}),
            call("call-exp", "task", json!({"subagent_type": "explorer", "description": "Find every gate config and its owner", "prompt": "List each gate config and who owns it."}), 38, true),
        ]),
        message("m4", "tool", 33, vec![result("call-exp", "task", "Found 14 gates across 3 repos; 2 have no owner.\n\nsubagent_id: explorer-1")]),
        message("m5", "assistant", 32, vec![
            call("call-view", "view", json!({"file_path": format!("{worktree}/gates/registry.go")}), 32, true),
            call("call-view2", "view", json!({"file_path": format!("{worktree}/gates/owners.go")}), 32, true),
        ]),
        message("m6", "tool", 32, vec![result("call-view", "view", "package gates"), result("call-view2", "view", "package gates")]),
        message("m7", "assistant", 30, vec![call("call-test", "bash", json!({"command": format!("cd \"{worktree}\" && go test ./gates/... -run TestOwners -count=1 2>&1 | tail -40"), "description": "Run the owner tests"}), 30, true)]),
        message("m8", "tool", 29, vec![failed("call-test", "bash", "FAIL gates/owners_test.go:41")]),
        message("m9", "assistant", 27, vec![call("call-rev1", "task", json!({"subagent_type": "reviewer", "description": "Review the owners map", "prompt": "Review."}), 27, true)]),
        message("m10", "tool", 22, vec![result("call-rev1", "task", review_one)]),
        message("m11", "assistant", 20, vec![call("call-test2", "bash", json!({"command": format!("cd \"{worktree}\" && go test ./gates/... -count=1"), "description": "Run the gate tests"}), 20, true)]),
        message("m12", "tool", 19, vec![result("call-test2", "bash", "ok")]),
        message("m13", "assistant", 18, vec![call("call-rev2", "task", json!({"resume": "reviewer-1", "description": "Recheck the owners map", "prompt": "Recheck."}), 18, true)]),
        message("m14", "tool", 14, vec![result("call-rev2", "task", review_two)]),
        message("m15", "assistant", 9, vec![call("call-fix", "task", json!({"subagent_type": "fixer", "description": "Write owners.yaml from the map", "prompt": "Write owners.yaml."}), 9, false)]),
    ]})
}

/// `lead-gate`'s session as the working sheet holds it: its messages, its running fixer, and its
/// own call with one steer still waiting.
pub fn gate_transcript() -> Transcript {
    let mut t = Transcript::new("lead-gate", "chief-topics");
    let list: crate::api::Messages = serde_json::from_value(gate_messages()).expect("fixture messages");
    t.set_messages(list.messages.iter().map(crate::transcript::slim).collect());
    let calls = StreamMsg::Snapshot(
        serde_json::from_value(json!({"seq": "e1.41", "scopes": {
            "session:lead-gate": {"subagent_calls": [
                {"call_id": "call-fix", "session_id": "sub-fix", "parent_id": "lead-gate", "state": "running", "updated_at": NOW - MIN}
            ]},
            "session:chief-topics": {"subagent_calls": [
                {"call_id": "call-gate", "session_id": "lead-gate", "parent_id": "chief-topics", "state": "running", "updated_at": NOW - MIN / 2,
                    "pending_steers": [{"id": "s2", "text": stretch_text("Skip the vendored gates"), "from": "anvil-gui-1"}]}
            ]}
        }}))
        .expect("fixture calls"),
    );
    let mut snapshots = 0;
    if let Some(news) = crate::transcript::news("lead-gate", calls, &mut snapshots) {
        t.apply(news);
    }
    t
}

/// `lead-lint`'s timeline across two runs: the brief and its run, which asks the chief a question
/// (answered), edits, fails a test, takes Brodie's steer and has a reviewer check it; then the
/// chief's resume with Brodie's feedback, whose count's output came trimmed.
pub fn lint_timeline() -> crate::timeline::Timeline {
    let secs = |minutes: i64| (NOW - minutes * MIN) / 1000;
    let message = |id: &str, role: &str, kind: &str, minutes: i64, parts: Vec<Value>| {
        json!({"id": id, "role": role, "session_id": "lead-lint",
        "message_type": kind, "parts": parts, "created_at": secs(minutes), "updated_at": secs(minutes)})
    };
    let text = |t: &str| json!({"type": "text", "data": {"text": t}});
    let finish = |reason: &str| json!({"type": "finish", "data": {"reason": reason}});
    let call = |id: &str, name: &str, input: Value| json!({"type": "tool_call", "data": {"id": id, "name": name, "input": input.to_string(), "finished": true}});
    let result = |id: &str, name: &str, content: &str, error: bool, minutes: i64| {
        json!({"type": "tool_result", "data": {"tool_call_id": id,
        "name": name, "content": content, "is_error": error, "finished_at": NOW - minutes * MIN}})
    };
    let injected = |id: &str, minutes: i64, source: &str, kind: &str, words: &str, call_id: &str, question: i64| {
        message(
            id,
            "user",
            "subagent_injection",
            minutes,
            vec![
                text(&format!("<injected_message source=\"{source}\">{words}</injected_message>")),
                json!({"type": "injection", "data": {"source": source, "kind": kind, "text": words, "call_id": call_id, "question_id": question}}),
            ],
        )
    };
    let rules = "/Users/brodie/wt/tally-lint/lint/rules.go";
    let review = "**Verdict: APPROVE** with one nit.\n\n## Suggestions\n\n- `rules_test.go:12`: name the test for the rule, not the file";
    let mut trimmed =
        message("m17", "tool", "message", 39, vec![result("c-count", "bash", "4\n(cut: 4 KB of gate names follow)", false, 39)]);
    trimmed["trimmed"] = json!(true);
    let mut window = json!({"seq": "e1.60", "has_earlier": false, "runs": [
        {"call_id": "call-lint-1", "kind": "new", "state": "completed", "created_at": secs(120), "finished_at": secs(62), "cost": 1.80},
        {"call_id": "call-lint-2", "kind": "resume", "state": "completed", "created_at": secs(40), "finished_at": secs(36), "cost": 0.61}
    ], "messages": [
        message("m1", "user", "message", 120, vec![text("Add a `gate-owner` lint rule to tally.\n\nEvery gate config in `gates/` needs an owner.\nStart it as a warning: the backlog is about a dozen gates.\nReport the PR when it's up.")]),
        message("m2", "assistant", "message", 119, vec![text("Mapping tally's gate configs first."), call("c-glob", "glob", json!({"pattern": "gates/**/*.yaml"})), finish("tool_use")]),
        message("m3", "tool", "message", 119, vec![result("c-glob", "glob", "gates/ferry.yaml\ngates/tidepool.yaml\ngates/tally.yaml", false, 119)]),
        message("m4", "assistant", "message", 118, vec![call("c-ask", "ask_chief", json!({"question": "Should `gate-owner` fail CI from day one, or start as a warning?"})), finish("tool_use")]),
        message("m5", "tool", "message", 118, vec![result("c-ask", "ask_chief", "Asked the chief: question q12. Its answer arrives as a message at a later step; keep working on anything that doesn't depend on it.", false, 118)]),
        injected("m6", 110, "orchestrator", "follow_up", "The chief answered your question q12:\n\nStart it as a warning; promote it on 15 Jan.", "call-lint-1", 12),
        message("m7", "assistant", "message", 100, vec![call("c-edit", "edit", json!({"file_path": rules, "old_string": "var rules = []Rule{}", "new_string": "var rules = []Rule{\n\tGateOwner{Severity: Warning},\n}"})), finish("tool_use")]),
        message("m8", "tool", "message", 100, vec![result("c-edit", "edit", "Edited lint/rules.go", false, 100)]),
        message("m9", "assistant", "message", 95, vec![call("c-test", "bash", json!({"command": "go test ./lint/... -run TestGateOwner", "description": "Run the lint tests"})), finish("tool_use")]),
        message("m10", "tool", "message", 94, vec![result("c-test", "bash", "--- FAIL: TestGateOwner (0.01s)\n    rules_test.go:41: gates/ferry.yaml has no owner\nFAIL", true, 94)]),
        injected("m11", 90, "human", "steer", "Skip the vendored gates under third_party/", "call-lint-1", 0),
        message("m12", "assistant", "message", 80, vec![call("c-review", "task", json!({"subagent_type": "reviewer", "description": "Review the gate-owner rule", "prompt": "Review the rule."})), finish("tool_use")]),
        message("m13", "tool", "message", 70, vec![result("c-review", "task", review, false, 70)]),
        message("m14", "assistant", "message", 62, vec![text("Added `gate-owner` as a warning, promoting to an error on 15 Jan: https://github.com/example/tally/pull/412"), finish("end_turn")]),
        injected("m15", 40, "orchestrator", "resume", "Brodie wants `gate-owner` to be an error once fewer than five gates lack an owner.\n\nCount them and promote it if so.", "call-lint-2", 0),
        message("m16", "assistant", "message", 39, vec![call("c-count", "bash", json!({"command": "tally lint --rule gate-owner --count", "description": "Count gates without an owner"})), finish("tool_use")]),
        trimmed,
        message("m18", "assistant", "message", 36, vec![text("Four gates lack an owner now, so `gate-owner` is an error from today."), finish("end_turn")]),
    ]});
    window["asks"] = json!([{"tool_call_id": "c-ask", "question_id": 12, "state": "answered", "answer": "Start it as a warning; promote it on 15 Jan."}]);
    window["tasks"] =
        json!([{"tool_call_id": "c-review", "call_id": "m12$$c-review", "session_id": "m12$$c-review", "state": "completed"}]);
    for (at, message) in window["messages"].as_array_mut().expect("messages").iter_mut().enumerate() {
        message["call_id"] = json!(if at < 14 { "call-lint-1" } else { "call-lint-2" });
    }
    let window: crate::api::BranchWindow = serde_json::from_value(stretch(window)).expect("fixture timeline");
    let mut timeline = crate::timeline::Timeline::new("lead-lint");
    timeline.take_newest(window);
    timeline
}

/// Steers sent to `lead-gate`: one delivered, one still waiting for its next tool boundary.
pub fn gate_receipts() -> Vec<Receipt> {
    vec![
        Receipt {
            state: ReceiptState::Delivered,
            seen: true,
            ..Receipt::queued("lead-gate", &stretch_text("Read CODEOWNERS before the wiki"), NOW - 20 * MIN)
        },
        Receipt { seen: true, ..Receipt::queued("lead-gate", &stretch_text("Skip the vendored gates"), NOW - MIN) },
    ]
}

/// A `message.list` result for the chief, in the wire shape: three turns (one reply with a list,
/// one with a code block), plus two wake turns that wrote nothing (notices, tool steps and
/// their finishes), which fold into one line, and a tool call and its result.
pub fn chief_messages() -> serde_json::Value {
    let secs = |minutes: i64| (NOW - minutes * MIN) / 1000;
    let text = |t: &str| json!({"type": "text", "data": {"text": stretch_text(t)}});
    let message = |id: &str, role: &str, kind: &str, minutes: i64, parts: Vec<Value>| {
        json!({"id": id, "role": role, "session_id": "chief-topics", "message_type": kind, "parts": parts,
            "created_at": secs(minutes), "updated_at": secs(minutes)})
    };
    json!({"seq": "e1.60", "messages": [
        message("c0", "assistant", "compaction", 75, vec![
            json!({"type": "compaction", "data": {"summary": stretch_text("## Thread\n\nBrodie started the day with six leads open.\n\n- **@ferry-flaky** is chasing a flaky upload test\n- **@pipeline-retry** is drafting a retry policy\n- **@tally-lint** is queued"),
                "first_kept_entry_id": "c1", "tokens_before": 631_226, "tokens_after": 58_400}}),
            json!({"type": "finish", "data": {"reason": "end_turn", "time": 0}}),
        ]),
        message("c1", "user", "message", 70, vec![text("Which of today's leads can wait until after lunch?")]),
        message("c2", "assistant", "message", 69, vec![
            json!({"type": "reasoning", "data": {"thinking": "weigh the blockers"}}),
            text("Go in order of how much each one blocks:\n\n1. the permission for **@ferry-flaky** is one keypress and unblocks a lead mid-run\n2. the proposal for **@pipeline-retry** is a read-and-accept\n3. **@studio-alerts** has no proposal, so give it a clear half hour\n\nEverything under *To review* can wait until after lunch."),
            json!({"type": "finish", "data": {"reason": "end_turn"}}),
        ]),
        message("c3", "user", "job_event", 60, vec![text("<system_reminder>\n- @studio-alerts asked: An unacked page: escalate after 5 minutes, or 10?\n- You answered q7\nNo message from the user started this turn: it's a wake.\n</system_reminder>")]),
        message("c3a", "assistant", "message", 60, vec![
            json!({"type": "tool_call", "data": {"id": "t0", "name": "lead_answer", "input": "{}", "finished": true}}),
            json!({"type": "finish", "data": {"reason": "tool_use"}}),
        ]),
        message("c3b", "tool", "message", 60, vec![json!({"type": "tool_result", "data": {"tool_call_id": "t0", "name": "lead_answer", "content": "sent"}})]),
        message("c3c", "assistant", "message", 59, vec![json!({"type": "finish", "data": {"reason": "end_turn"}})]),
        message("c3d", "user", "job_event", 50, vec![text("- @gate-owners finished\n- @tally-lint finished")]),
        message("c3e", "assistant", "message", 50, vec![json!({"type": "finish", "data": {"reason": "end_turn"}})]),
        message("c4", "user", "message", 41, vec![text("Show me the retry config you'd use.")]),
        message("c5", "assistant", "message", 40, vec![
            text("Something like this:\n\n```yaml\nretries: 5\nbackoff:\n  initial: 2s\n  on: [429, 503]\n```\n\nIt matches the retries doc and covers 503."),
            json!({"type": "tool_call", "data": {"id": "t1", "name": "view", "input": "{\"file_path\":\"gates/retries.md\"}", "finished": true}}),
            json!({"type": "finish", "data": {"reason": "tool_use"}}),
        ]),
        message("c6", "tool", "message", 40, vec![json!({"type": "tool_result", "data": {"tool_call_id": "t1", "name": "view", "content": "# Retries"}})]),
        message("c7", "user", "message", 28, vec![text("Start a lead to map gate owners from CODEOWNERS.")]),
        message("c8", "assistant", "message", 27, vec![
            text("Started **@gate-owners**. It's in the queue under Working."),
            json!({"type": "finish", "data": {"reason": "end_turn"}}),
        ]),
    ]})
}

/// The chief's conversation as the GUI holds it: the turns above, the chief at work on a
/// reply, and one prompt waiting in its queue.
pub fn chief_chat() -> crate::chat::Chat {
    let mut chat = crate::chat::Chat::new("chief-topics");
    let list: crate::api::Messages = serde_json::from_value(chief_messages()).expect("fixture chief messages");
    chat.set_lines(list.messages.iter().filter_map(crate::chat::line).collect(), list.messages.iter().map(|m| m.id.clone()).collect());
    let prompt = stretch_text("Push the decay fix too when it builds");
    let id = chat.push_pending(&prompt, None, Vec::new(), NOW - MIN);
    chat.queue_pending(&id, &prompt, 0);
    chat.apply(crate::chat::ChiefNews::Busy(true));
    chat.apply(crate::chat::ChiefNews::Queue(vec![prompt]));
    chat
}

/// The chief's todo list for the `today` scenes, Brodie's Today: the current focus, a PR to
/// review, a done item listed before the last open one (it sinks to the foot), and an item
/// mentioning a question.
pub fn today() -> Vec<crate::api::Todo> {
    serde_json::from_value(stretch(json!([
        {"content": "Unblock @pipeline-retry: answer q41", "status": "in_progress", "active_form": "Accept the 5-attempt cap, or write your own"},
        {"content": "Get the lint rule merged (#412)", "status": "pending", "active_form": "Review @tally-lint's change, then merge"},
        {"content": "Ship the ferry sync fix", "status": "completed", "active_form": "Merge https://github.com/example/tally/pull/318"},
        {"content": "Decide the tidepool alert window", "status": "pending", "active_form": "Answer q57 for @studio-alerts"}
    ])))
    .expect("fixture today")
}

pub fn chief_read() -> crate::unread::Mark {
    crate::unread::Mark { chief: "chief-topics".into(), id: "c2".into(), at: NOW - 69 * MIN, read_at: NOW - 65 * MIN }
}

pub fn long_handled() -> crate::api::Question {
    serde_json::from_value(stretch(json!({"question_id": 20, "lead_id": "lead-sse", "chief_id": "chief-topics", "state": "answered",
        "handle": "prefer-commands-for-leads", "lead_title": "Prefer commands over skills for leads",
        "body": "Should the lead list only the commands the chief can run, so a lead asked to land its PR never reaches for a skill the chief has no tool for, and the TUI's palette and the GUI's palette both read the same list from one place in the host, or should each client keep its own copy as it does today, which means the GUI's copy goes stale whenever a command is added?\n\nOption A keeps one list in the host; option B keeps a copy per client.",
        "answer": "Option A: one list in the host, read by both palettes. `TestOnlyTheChiefListsTheCommands` covers it.",
        "created_at": NOW - 30 * MIN, "resolved_at": NOW - 20 * MIN, "updated_at": NOW - 20 * MIN,
        "chief": {"verdict": "answered", "reason": "Option A is what makes Brodie's approved change work. B can't work, because the GUI's copy would go stale the first time a command is added, and nothing would tell either client that its list was out of date, so a lead would keep offering a command that no longer exists."}})))
    .expect("fixture long handled question")
}

/// `question.list` for today: three questions the chief handled (two answered, one dismissed),
/// and one it proposed on, which the fold leaves out.
pub fn handled_questions() -> Vec<crate::api::Question> {
    let at = |minutes: i64| NOW - minutes * MIN;
    serde_json::from_value(stretch(json!([
        {"question_id": 31, "lead_id": "lead-sse", "chief_id": "chief-topics", "state": "answered", "handle": "anvil-serve-sse",
            "lead_title": "serve: SSE event stream for the GUI", "body": "Should the heartbeat be 15s or 30s?", "answer": "15s, under the GUI's 40s read timeout.",
            "created_at": at(140), "resolved_at": at(70), "updated_at": at(70),
            "chief": {"verdict": "answered", "reason": "The serve contract sets 15s."}},
        {"question_id": 33, "lead_id": "lead-lint", "chief_id": "chief-topics", "state": "answered", "handle": "tally-lint",
            "lead_title": "Add lint rules for deploy-gate owners", "body": "Warn or error on a missing gate owner?", "answer": "Warn until 15 Jan, then error.",
            "created_at": at(90), "resolved_at": at(40), "updated_at": at(40),
            "chief": {"verdict": "answered", "reason": "The rollout plan promotes rules after two weeks."}},
        {"question_id": 35, "lead_id": "lead-prune", "chief_id": "chief-topics", "state": "dismissed", "handle": "wtp-prune-dry",
            "lead_title": "wtp prune: list what would be removed", "body": "Should prune also delete remote branches?", "dismissal": true,
            "created_at": at(50), "resolved_at": at(20), "updated_at": at(20),
            "chief": {"verdict": "dismissed", "reason": "Out of scope: the brief is a dry run."}},
        {"question_id": 29, "lead_id": "lead-sse", "chief_id": "chief-topics", "state": "answered", "handle": "anvil-serve-sse",
            "body": "Keep the SSE cursor format?", "answer": "Yes.", "created_at": at(2000), "resolved_at": at(1990), "updated_at": at(1990),
            "chief": {"verdict": "answered", "reason": "Yesterday's call."}},
        {"question_id": 41, "lead_id": "lead-retry", "chief_id": "chief-topics", "state": "proposed", "handle": "pipeline-retry",
            "body": "Cap retries at 5?", "created_at": at(52), "updated_at": at(50), "chief": {"verdict": "proposed", "reason": "unsure"}}
    ])))
    .expect("fixture handled questions")
}

/// The chief's closed leads `lead.list {include_closed}` returns: two it closed itself while
/// Brodie was away (unseen, so home lists them), one it closed yesterday that he has seen, and
/// one he closed himself (neither listed).
pub fn closed_leads() -> Vec<crate::api::Lead> {
    let ago = |minutes: i64| NOW - minutes * MIN;
    serde_json::from_value(stretch(json!([
        {
            "session_id": "lead-tidepool", "chief_session_id": "chief-topics", "handle": "tidepool-sync",
            "label": "Fix tidepool sync dropping repos on slow fetches", "display_state": "closed", "closed_by": "chief",
            "state_since": ago(18), "closed_at": ago(18), "last_activity_at": ago(18), "unseen": true, "cost": 2.01, "created_at": ago(98),
            "result": "**Fix tidepool sync dropping repos on slow fetches.**\n\n- The fetch timeout landed first: https://github.com/example/tidepool/pull/86\n- One PR for the sync, tests included\n- Reviewer found nothing blocking\n\nEverything in the brief is covered."
        },
        {
            "session_id": "lead-hero", "chief_session_id": "chief-topics", "handle": "dad-hero",
            "label": "Hero section draft: headline, CTA and switchboard photo", "display_state": "closed", "closed_by": "chief",
            "state_since": ago(52), "closed_at": ago(52), "last_activity_at": ago(52), "unseen": true, "cost": 0.84, "created_at": ago(252),
            "result": "Drafted the hero: a headline, one call to action and the switchboard photo, all in `site/index.html`."
        },
        {
            "session_id": "lead-old", "chief_session_id": "chief-topics", "handle": "old-close", "label": "Closed yesterday and seen",
            "display_state": "closed", "closed_by": "chief", "closed_at": ago(1500), "last_activity_at": ago(1500), "viewed_at": ago(1400)
        },
        {
            "session_id": "lead-mine", "chief_session_id": "chief-topics", "handle": "my-close", "label": "Closed by Brodie",
            "display_state": "closed", "closed_by": "user", "closed_at": ago(10), "last_activity_at": ago(10), "unseen": true
        }
    ])))
    .expect("fixture closed leads")
}

/// What `lead.artifacts` returns for the closed `lead-tidepool`: its sync PR, which only Touched
/// shows, the merged timeout PR its report links, which its chip shows, its commits and files.
pub fn artifacts() -> BTreeMap<String, crate::api::LeadArtifacts> {
    let ago = |minutes: i64| NOW - minutes * MIN;
    let file = |path: &str, minutes: i64, edits: i64| json!({"path": path, "first_at": ago(minutes + 40), "last_at": ago(minutes), "edits": edits});
    let tidepool = json!({
        "changes": [{
            "repo": "/Users/sam/dev/tidepool", "worktree": "/Users/sam/wt/tidepool-sync", "branch": "fix/slow-fetch", "base": "main",
            "pr": {"number": 88, "url": "https://github.com/example/tidepool/pull/88", "state": "merged", "checks": "success", "review_decision": "approved"},
            "commits": [
                {"sha": "7d41a9c03e5b2f6a8c1d9e0f4b3a2c1d0e9f8a7b", "subject": "Keep a repo whose fetch outlives the sync tick", "committed_at": ago(70), "pushed": true},
                {"sha": "b2e98f1a4c6d3e5f7a9b0c1d2e3f4a5b6c7d8e9f", "subject": "Test sync against a slow remote", "committed_at": ago(52), "pushed": true}
            ]
        }],
        "prs": [{"number": 86, "url": "https://github.com/example/tidepool/pull/86", "state": "merged", "checks": "success", "review_decision": "approved"}],
        "files": [
            file("/Users/sam/wt/tidepool-sync/sync/fetch.go", 40, 5),
            file("/Users/sam/wt/tidepool-sync/sync/fetch_test.go", 44, 3),
            file("/Users/sam/Library/Application Support/wtp/worktrees/github.com/example/tidepool/fix/slow-fetch/sync/retry.go", 50, 2),
            file("/Users/sam/wt/tidepool-sync/sync/tick.go", 60, 1)
        ]
    });
    [("lead-tidepool", tidepool)]
        .into_iter()
        .map(|(lead, value)| (lead.to_string(), serde_json::from_value(stretch(value)).expect("fixture artifacts")))
        .collect()
}

/// What `lead.artifacts` returns for the lead pages' scenes: the working `lead-gate`, mid-way with
/// a draft PR, a closed one it found, its commits, files and a record; the done `lead-lint`, whose
/// review card shows its change, with a docs PR its report doesn't name and the files it edited;
/// and the closed `lead-tidepool`'s, as [`artifacts`] has it.
pub fn page_artifacts(lead: &str) -> Option<crate::api::LeadArtifacts> {
    let ago = |minutes: i64| NOW - minutes * MIN;
    let file = |path: &str, minutes: i64, edits: i64| json!({"path": path, "first_at": ago(minutes + 10), "last_at": ago(minutes), "edits": edits});
    let value = match lead {
        "lead-gate" => json!({
            "changes": [{
                "repo": "/Users/brodie/dev/tally", "worktree": "/Users/brodie/wt/gate-owners", "branch": "gate-owners", "base": "main",
                "pr": {"number": 415, "url": "https://github.com/example/tally/pull/415", "state": "open", "draft": true, "checks": "pending"},
                "commits": [{"sha": "c0ffee1d2e3f4a5b6c7d8e9f0a1b2c3d4e5f6a7b", "subject": "Map gate owners from CODEOWNERS", "committed_at": ago(5), "pushed": false}]
            }],
            "prs": [{"number": 402, "url": "https://github.com/example/tally/pull/402", "state": "closed"}],
            "recorded": [{"repo": "/Users/brodie/notes/tally", "worktree": "/Users/brodie/notes/tally",
                "files": [{"path": "open.md", "added": 2, "deleted": 0}]}],
            "files": [file("/Users/brodie/wt/gate-owners/gates/owners.go", 4, 3), file("/Users/brodie/wt/gate-owners/gates/owners_test.go", 6, 1)]
        }),
        "lead-lint" => json!({
            "prs": [{"number": 7, "url": "https://github.com/example/docs/pull/7", "state": "open", "checks": "success"}],
            "files": [file("/Users/brodie/wt/tally-lint/lint/config.go", 30, 2), file("/Users/brodie/wt/tally-lint/lint/rules/gate-owner.yaml", 40, 1)]
        }),
        _ => return artifacts().remove(lead),
    };
    Some(serde_json::from_value(stretch(value)).expect("fixture page artifacts"))
}

/// [`lint_timeline`] as `lead`'s, for the lead pages' scenes.
pub fn timeline_of(lead: &str) -> crate::timeline::Timeline {
    crate::timeline::Timeline { lead: lead.to_string(), ..lint_timeline() }
}

pub const MARKDOWN_DRAFT: &str = "## Before the gate lands\n\
Make **503s** retry like 429s, but *only* in `gates/runner.go`:\n\
- [ ] cap at 5 attempts\n\
- check [the runbook](https://example.com/runbook)\n  \
  1. escalate after https://example.com/page\n\
> the last three incidents were acked late\n\
```go\n\
if code == 503 { retry() }\n\
```";
