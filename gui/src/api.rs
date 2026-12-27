//! The parts of Anvil's serve contract (`internal/api` in the Anvil repo) this slice reads.
//! Every struct takes defaults for missing fields and ignores unknown ones, as the contract's
//! additive-change rule (v1 design §14) requires of clients.

use std::collections::BTreeMap;

use serde::Deserialize;
use serde_json::Value;

/// The contract version this client speaks; `GET /v1/info` reports the server's.
pub const PROTOCOL: i64 = 1;

/// A run file, `<data dir>/run/<key>.json` for a host or `<pid>.json` for an older
/// `--listen` window.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct Endpoint {
    pub pid: i64,
    pub socket: String,
    pub working_dir: String,
    pub chief_session_ids: Vec<String>,
    pub build_id: String,
    pub protocol: i64,
    pub key: String,
    pub state: String,
}

impl Endpoint {
    /// How the GUI names an endpoint: its host key, or its pid for an older window.
    pub fn id(&self) -> String {
        if self.key.is_empty() { format!("pid:{}", self.pid) } else { self.key.clone() }
    }
}

/// One entry of the event stream.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct Event {
    pub seq: String,
    #[serde(rename = "type")]
    pub kind: String,
    pub class: String,
    pub scope: String,
    pub key: String,
    pub data: Value,
}

/// The body of `GET /v1/info`.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct Info {
    pub protocol: i64,
    pub build_id: String,
    pub version: String,
    pub pid: i64,
    pub epoch: String,
    pub head: String,
    pub instance: InstanceInfo,
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct InstanceInfo {
    pub working_dir: String,
    pub chief_session_ids: Vec<String>,
}

/// The first event of a stream, or the one after `resync`.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct Snapshot {
    pub seq: String,
    pub scopes: BTreeMap<String, ScopeSnapshot>,
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct ScopeSnapshot {
    pub info: Option<Info>,
    pub instance: Option<InstanceState>,
    pub pending_permission: Option<Permission>,
    pub pending_permissions: Vec<Permission>,
    pub leads: Vec<Lead>,
    pub asks: Vec<Question>,
    pub background_tasks: Vec<BackgroundTask>,
    pub subagent_calls: Vec<SubagentCall>,
    /// A `session:<id>` scope's session, busy state and prompt queue.
    pub session: Option<SessionRef>,
    pub busy_state: Option<SessionBusy>,
    pub queue: Option<Queue>,
}

/// The serving process's own state, key `instance`.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct InstanceState {
    pub chief_session_ids: Vec<String>,
    pub ready: bool,
    pub busy: bool,
    pub draining: bool,
    pub build_id: String,
    /// The host's `options.links`, where compact references point.
    pub links: Links,
}

/// Where compact references point when the links seen don't say: owners for a bare `repo#12`,
/// in order, and the Linear workspace URL the listed teams' issue keys link into.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct Links {
    pub github_owners: Vec<String>,
    pub linear_workspace: String,
    pub linear_teams: Vec<String>,
}

/// One of a chief's leads, key `lead:<session_id>`. Times are Unix ms.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct Lead {
    pub session_id: String,
    pub chief_session_id: String,
    pub handle: String,
    pub title: String,
    pub label: String,
    pub display_state: DisplayState,
    /// On a waiting lead, the jobs it waits on, such as `job: gh pr checks --watch`.
    pub waiting_on: String,
    pub state_since: i64,
    /// Its latest activity came after it was last viewed: its call ending (not one Brodie
    /// stopped or closed), its latest question, or the chief closing it.
    pub unseen: bool,
    /// When that latest activity was, Unix ms; 0 when it has none.
    pub last_activity_at: i64,
    pub runs_elsewhere: bool,
    pub current_activity: Option<LeadActivity>,
    pub last_call_state: String,
    pub cost: f64,
    pub created_at: i64,
    pub finished_at: i64,
    pub viewed_at: i64,
    pub closed_at: i64,
    /// `chief` or `user` on a closed lead.
    pub closed_by: String,
    /// What its latest call returned once it ended: its report, or why it failed or stopped.
    pub result: String,
    pub questions: Vec<Question>,
    pub changes: Vec<LeadChange>,
    /// Its changes in notes repos (the host's `options.notes_roots`), which the host keeps out
    /// of `changes`: bookkeeping, not something to review.
    pub recorded: Vec<LeadChange>,
    /// What Brodie asked that led the chief to start it; none when the host can't say for
    /// sure, and from hosts older than it.
    pub asked: Option<Box<LeadAsked>>,
}

/// A lead's `display_state` (Go's `session.LeadState`).
#[derive(Clone, Copy, Debug, Default, Deserialize, PartialEq, Eq)]
#[serde(rename_all = "snake_case")]
pub enum DisplayState {
    Working,
    Error,
    Done,
    /// Its latest call completed with its own background jobs still running, which wake it
    /// when they end.
    Waiting,
    Interrupted,
    Idle,
    Closed,
    /// Missing, or a state this client doesn't know.
    #[default]
    #[serde(other)]
    Unknown,
}

impl DisplayState {
    /// The wire word; empty for [`DisplayState::Unknown`].
    pub fn as_str(self) -> &'static str {
        match self {
            DisplayState::Working => "working",
            DisplayState::Error => "error",
            DisplayState::Done => "done",
            DisplayState::Waiting => "waiting",
            DisplayState::Interrupted => "interrupted",
            DisplayState::Idle => "idle",
            DisplayState::Closed => "closed",
            DisplayState::Unknown => "",
        }
    }
}

/// What Brodie asked that led the chief to start a lead.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct LeadAsked {
    /// prompt, or answer (to a chief ask); other kinds show as no asked.
    pub kind: String,
    /// His prompt as typed or his answer, up to 500 characters.
    pub text: String,
    /// The ask he answered; empty for a prompt.
    pub question: String,
    /// When the chief's run started, Unix ms.
    pub at: i64,
    pub chief_message_id: String,
    /// The handle of the lead it was inherited from (the one lead whose report the chief acted
    /// on); empty when it wasn't.
    pub via: String,
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct LeadActivity {
    pub tool: String,
    pub description: String,
}

/// What a lead changed in one worktree.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct LeadChange {
    pub repo: String,
    pub worktree: String,
    pub branch: String,
    pub base: String,
    pub ahead: Option<i64>,
    pub unpushed: Option<i64>,
    pub uncommitted: i64,
    pub on_default_branch: bool,
    pub files: Vec<ChangedFile>,
    /// The commits the lead and its specialists made in this worktree, oldest first. Empty from
    /// hosts older than anvil#267 and for leads that committed before it, which carry no tag.
    pub commits: Vec<LeadCommit>,
    /// The first parent of the oldest commit and the newest, set only when that range holds
    /// every one of `commits`.
    pub commits_base: String,
    pub commits_head: String,
    pub pr: Option<PullRequest>,
    pub pr_error: String,
}

/// One commit a lead made.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct LeadCommit {
    pub sha: String,
    pub subject: String,
    /// Committer time, Unix ms.
    pub committed_at: i64,
    /// Whether a remote-tracking branch reaches it.
    pub pushed: bool,
}

/// The result of `lead.artifacts`: what a lead touched across every run, closed leads included.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct LeadArtifacts {
    pub changes: Vec<LeadChange>,
    pub recorded: Vec<LeadChange>,
    /// PRs the lead's reports name across every run, with their state when the host could look
    /// it up, leaving out those on `changes[].pr`.
    pub prs: Vec<PullRequest>,
    /// The files the lead and its specialists wrote or edited, newest `last_at` first.
    pub files: Vec<TouchedFile>,
    /// The host's read was cut short (no slot free, its deadline, its walk of the lead's runs
    /// cut short, or `gh` couldn't look a PR up), so `changes`, `recorded`, `prs` and `files`
    /// may be missing some or all of theirs.
    pub partial: bool,
}

/// A file a lead wrote or edited. Times are Unix ms.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct TouchedFile {
    pub path: String,
    pub first_at: i64,
    pub last_at: i64,
    pub edits: i64,
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct ChangedFile {
    pub path: String,
    pub added: i64,
    pub deleted: i64,
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct PullRequest {
    pub number: i64,
    pub url: String,
    /// open, merged or closed.
    pub state: String,
    pub draft: bool,
    pub base: String,
    /// success, failure or pending, or empty with no checks.
    pub checks: String,
    /// GitHub's review decision: approved, changes_requested or review_required, or empty when
    /// none is asked for.
    pub review_decision: String,
}

/// A question a lead asked its chief, key `question:<question_id>`. Times are Unix ms.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct Question {
    pub question_id: i64,
    pub lead_id: String,
    pub chief_id: String,
    /// open, proposed, answered or dismissed.
    pub state: String,
    pub body: String,
    pub proposal: String,
    pub answer: String,
    pub dismissal: bool,
    pub answer_sent_at: i64,
    pub created_at: i64,
    pub resolved_at: i64,
    pub handle: String,
    pub lead_title: String,
    pub updated_at: i64,
    pub chief: Option<ChiefVerdict>,
}

impl Question {
    pub fn is_ask(&self) -> bool {
        !self.chief_id.is_empty() && self.lead_id == self.chief_id
    }
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct ChiefVerdict {
    pub verdict: String,
    pub reason: String,
}

/// A permission prompt waiting for a person, key `permission:<id>`.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct Permission {
    pub id: String,
    pub session_id: String,
    pub tool_call_id: String,
    pub tool_name: String,
    pub description: String,
    pub action: String,
    pub path: String,
    pub input: String,
    pub root_session_id: String,
    /// When the prompt was shown, Unix ms.
    pub created_at: i64,
}

/// How a permission prompt ended. A person's prompt ends with the key `permission:<id>`; older
/// servers send no key, so the event also names the prompt by request and tool call.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct PermissionResolved {
    pub tool_call_id: String,
    pub request_id: String,
    pub outcome: String,
}

/// A running background task call, key `bg:<call_id>`; `removed` once it stops.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct BackgroundTask {
    pub call_id: String,
    pub child_session_id: String,
    pub parent_session_id: String,
    pub handle: String,
    pub description: String,
    pub removed: bool,
}

/// The result of `usage.summary {from, to}`: what each chief and its leads cost between two
/// instants (Unix ms).
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct UsageSummary {
    pub from: i64,
    pub to: i64,
    pub chiefs: Vec<ChiefUsage>,
}

/// One chief's cost: `cost` is everything under it, `own_cost` its own session and the
/// subagents that aren't leads.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct ChiefUsage {
    pub chief_session_id: String,
    pub cost: f64,
    pub own_cost: f64,
    pub leads: Vec<LeadUsage>,
}

/// One lead's cost, its subagents' included.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct LeadUsage {
    pub session_id: String,
    pub cost: f64,
    /// Name the lead, closed ones included.
    pub handle: String,
    pub label: String,
}

/// A task call as its parent session's scope carries it, key `call:<call_id>` (the task tool
/// call's ID). `pending_steers` are messages queued for it while it runs.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct SubagentCall {
    pub call_id: String,
    pub session_id: String,
    pub parent_id: String,
    /// running, or how it ended.
    pub state: String,
    pub background: bool,
    pub pending_steers: Vec<PendingSteer>,
    pub updated_at: i64,
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct PendingSteer {
    pub id: String,
    pub text: String,
    pub from: String,
}

/// One stored message, as `message.list` and the `message.*` events carry it. `parts` are
/// tagged `{type, data}`; times are Unix seconds.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct Message {
    pub id: String,
    pub role: String,
    pub session_id: String,
    /// `message` (or empty) for a conversation turn; `job_event` for a notice the harness put
    /// in front of the model, `subagent_injection` for a message injected into a subagent, and
    /// others for markers.
    pub message_type: String,
    pub parts: Vec<Part>,
    pub created_at: i64,
    pub updated_at: i64,
    /// `message.branch_path` cut it short (a tool result's output, data or metadata, or a tool
    /// call's large input, its short fields kept and long ones cut); `message.get` reads it whole.
    pub trimmed: bool,
    /// The run (task call) it belongs to, in a `message.branch_path` window; empty elsewhere.
    pub call_id: String,
}

/// The parts of a message this client reads; any other type decodes as `Other`.
#[derive(Clone, Debug, PartialEq)]
pub enum Part {
    Text(String),
    ToolCall(ToolCall),
    ToolResult(ToolResult),
    Finish {
        reason: String,
        details: String,
    },
    /// A file or image sent with a prompt: its path, or its name when pasted.
    Binary(String),
    Compaction(Compaction),
    /// The audit record of a message injected into a running subagent (Go's
    /// `message.InjectionContent`), after the rendered text the model saw.
    Injection(Injection),
    Other,
}

/// Who injected a message into a subagent and why: `source` is human, orchestrator or harness,
/// `kind` steer, resume, follow_up, retry and others; `call_id` the task call it went to, and
/// `question_id` the lead question it answers or, `dismissed`, dismisses, 0 for none; `by_user`
/// when Brodie wrote it (an answer the chief relays included), and `answer` the raw answer it
/// delivers, empty for a dismissal and from a host that predates it.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct Injection {
    pub source: String,
    pub kind: String,
    pub text: String,
    pub call_id: String,
    pub question_id: i64,
    pub dismissed: bool,
    pub by_user: bool,
    pub answer: String,
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct Compaction {
    pub summary: String,
    pub tokens_before: u64,
    pub tokens_after: u64,
}

impl<'de> Deserialize<'de> for Part {
    fn deserialize<D: serde::Deserializer<'de>>(deserializer: D) -> Result<Part, D::Error> {
        #[derive(Deserialize)]
        struct Tagged {
            #[serde(rename = "type", default)]
            kind: String,
            #[serde(default)]
            data: Value,
        }
        #[derive(Deserialize, Default)]
        #[serde(default)]
        struct TextData {
            text: String,
        }
        #[derive(Deserialize, Default)]
        #[serde(default)]
        struct BinaryData {
            #[serde(rename = "Path")]
            path: String,
        }
        #[derive(Deserialize, Default)]
        #[serde(default)]
        struct FinishData {
            reason: String,
            details: String,
        }
        let tagged = Tagged::deserialize(deserializer)?;
        let decode = |data: Value| -> Option<Part> {
            match tagged.kind.as_str() {
                "text" => serde_json::from_value::<TextData>(data).ok().map(|t| Part::Text(t.text)),
                "tool_call" => serde_json::from_value(data).ok().map(Part::ToolCall),
                "tool_result" => serde_json::from_value(data).ok().map(Part::ToolResult),
                "binary" => serde_json::from_value::<BinaryData>(data).ok().map(|b| Part::Binary(b.path)),
                "finish" => serde_json::from_value::<FinishData>(data).ok().map(|f| Part::Finish { reason: f.reason, details: f.details }),
                "compaction" => serde_json::from_value(data).ok().map(Part::Compaction),
                "injection" => serde_json::from_value(data).ok().map(Part::Injection),
                _ => None,
            }
        };
        Ok(decode(tagged.data).unwrap_or(Part::Other))
    }
}

/// A tool call in an assistant message. `input` is the tool's JSON params as a string;
/// `started_at` is Unix ms, 0 when unknown.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct ToolCall {
    pub id: String,
    pub name: String,
    pub input: String,
    pub finished: bool,
    pub started_at: i64,
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct ToolResult {
    pub tool_call_id: String,
    pub name: String,
    pub content: String,
    pub mime_type: String,
    pub metadata: String,
    pub is_error: bool,
    pub finished_at: i64,
}

/// The result of `message.list`.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct Messages {
    pub messages: Vec<Message>,
    pub seq: String,
}

/// The result of `message.branch_path {session_id, limit, before}`: a window of a session's
/// branch, oldest first, starting where a turn starts; whether older messages come before it;
/// the session's calls (runs), each a task call that started or resumed it, `None` from a host
/// too old to send them and empty before its first; the window's
/// `ask_chief` calls, each with the question it filed; and its specialists' task calls, each with
/// the run and session it started or resumed. With `call_id` it is a window of that run's
/// messages alone, `has_earlier` saying earlier ones of that run exist.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct BranchWindow {
    pub messages: Vec<Message>,
    pub seq: String,
    pub has_earlier: bool,
    pub runs: Option<Vec<Run>>,
    pub asks: Vec<BranchAsk>,
    pub tasks: Vec<BranchTask>,
}

/// One call of a lead: `kind` new or resume, the message that opened it (`opener_id`, the first
/// 300 characters of the brief or resume prompt as `opener_text`, a job wake's its job notice,
/// the injection's `source`, empty for the first run, and whether Brodie wrote it), and who opened
/// it, `opened_by` (`brief`, `chief`, `you`, `job` or `anvil`; empty from an older host). Times are
/// Unix seconds; `finished_at` 0 while it runs.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct Run {
    pub call_id: String,
    pub kind: String,
    pub state: String,
    pub created_at: i64,
    pub finished_at: i64,
    pub cost: f64,
    pub opener_id: String,
    pub opener_text: String,
    pub source: String,
    pub by_user: bool,
    pub opened_at: i64,
    pub opened_by: String,
}

/// An `ask_chief` call in a branch window and the question it filed: `state` open, proposed,
/// answered or dismissed, with the answer and whether Brodie gave it.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct BranchAsk {
    pub tool_call_id: String,
    pub question_id: i64,
    pub state: String,
    pub answer: String,
    pub by_user: bool,
}

/// A specialist's task call in a branch window (`tool_call_id`): the run it started or resumed
/// (`call_id`, `<message id>$$<tool call id>`), the specialist's session (a resume's being the
/// session it resumed) and the run's `state`, running or how it ended.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct BranchTask {
    pub tool_call_id: String,
    pub call_id: String,
    pub session_id: String,
    pub state: String,
}

/// The result of `lead.message`: `steer` when the running lead got it, `chief` when its chief
/// did.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct LeadMessageResult {
    pub delivered: String,
    pub turn_id: String,
}

/// Whether a session is running a turn, key `busy:<session_id>` (event `session.busy`).
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct SessionBusy {
    pub session_id: String,
    pub busy: bool,
}

/// A session's queue of prompts waiting for its turn to end, key `queue:<session_id>`.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct Queue {
    pub session_id: String,
    pub items: Vec<QueuedItem>,
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct QueuedItem {
    pub id: String,
    pub input: QueuedInput,
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct QueuedInput {
    pub text: String,
}

/// The result of `turn.submit`: `started`, or `queued` behind the running turn.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct TurnTicket {
    pub turn_id: String,
    pub disposition: String,
}

/// Streamed text for a message's part: `text` goes at byte `offset` of part `part`.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct PartAppend {
    pub message_id: String,
    pub part: usize,
    pub offset: usize,
    pub text: String,
}

/// The part of a session the GUI reads: its leaf, the newest message on the branch it shows,
/// and its todo list, which on the chief's session is Brodie's Today. The server leaves an empty
/// list out.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct SessionRef {
    pub id: String,
    pub leaf_message_id: String,
    pub todos: Vec<Todo>,
}

/// One item of a session's todo list. `status` is pending, in_progress or completed.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct Todo {
    pub content: String,
    pub status: String,
    pub active_form: String,
}

#[cfg(test)]
mod tests {
    use super::*;

    const KNOWN: [DisplayState; 7] = [
        DisplayState::Working,
        DisplayState::Error,
        DisplayState::Done,
        DisplayState::Waiting,
        DisplayState::Interrupted,
        DisplayState::Idle,
        DisplayState::Closed,
    ];

    fn state(json: Value) -> DisplayState {
        serde_json::from_value::<Lead>(json).unwrap().display_state
    }

    #[test]
    fn a_display_state_reads_its_wire_word_and_an_unknown_one_still_decodes() {
        for known in KNOWN {
            let word = known.as_str();
            assert_eq!(state(serde_json::json!({"display_state": word})), known, "{word}");
        }
        assert_eq!(state(serde_json::json!({"display_state": "paused"})), DisplayState::Unknown);
        assert_eq!(state(serde_json::json!({"display_state": ""})), DisplayState::Unknown);
        assert_eq!(state(serde_json::json!({})), DisplayState::Unknown);
    }

    fn lead_states(go: &str) -> Vec<&str> {
        go.lines()
            .filter_map(|line| {
                let line = line.trim();
                let line = line.strip_prefix("const ").unwrap_or(line);
                let mut parts = line.split_whitespace();
                let (_name, ty, eq, word) = (parts.next()?, parts.next()?, parts.next()?, parts.next()?);
                let word = word.strip_prefix('"')?.strip_suffix('"')?;
                (ty == "LeadState" && eq == "=" && parts.next().is_none_or(|rest| rest.starts_with("//"))).then_some(word)
            })
            .collect()
    }

    #[test]
    fn an_injection_part_decodes_its_audit_record() {
        let message: Message = serde_json::from_value(serde_json::json!({
            "id": "m9", "role": "user", "message_type": "subagent_injection", "trimmed": true,
            "parts": [
                {"type": "text", "data": {"text": "<injected_message source=\"orchestrator\">Add the ferry case</injected_message>"}},
                {"type": "injection", "data": {"source": "orchestrator", "kind": "resume", "text": "Add the ferry case", "call_id": "call-2", "question_id": 12}}
            ]
        }))
        .unwrap();
        assert!(message.trimmed);
        assert_eq!(
            message.parts[1],
            Part::Injection(Injection {
                source: "orchestrator".into(),
                kind: "resume".into(),
                text: "Add the ferry case".into(),
                call_id: "call-2".into(),
                question_id: 12,
                dismissed: false,
                ..Injection::default()
            })
        );
    }

    #[test]
    fn an_injection_decodes_whether_brodie_wrote_it_and_the_answer_it_delivers() {
        let part: Part = serde_json::from_value(serde_json::json!({"type": "injection", "data": {"source": "orchestrator",
            "kind": "resume", "text": "The user answered your question q12:\n\nYes", "question_id": 12, "by_user": true, "answer": "Yes"}}))
        .unwrap();
        let Part::Injection(inj) = part else { panic!("an injection") };
        assert!(inj.by_user);
        assert_eq!(inj.answer, "Yes");
    }

    #[test]
    fn a_branch_window_decodes_its_runs_and_whether_earlier_messages_exist() {
        let window: BranchWindow = serde_json::from_value(serde_json::json!({
            "messages": [{"id": "m1", "role": "user"}], "seq": "e1.9", "has_earlier": true,
            "runs": [{"call_id": "call-1", "kind": "new", "state": "completed", "created_at": 1000, "finished_at": 2000, "cost": 0.5}]
        }))
        .unwrap();
        assert!(window.has_earlier);
        assert_eq!(window.seq, "e1.9");
        assert_eq!(window.messages.len(), 1);
        assert_eq!(
            window.runs.unwrap(),
            [Run {
                call_id: "call-1".into(),
                kind: "new".into(),
                state: "completed".into(),
                created_at: 1000,
                finished_at: 2000,
                cost: 0.5,
                ..Run::default()
            }]
        );
    }

    #[test]
    fn a_branch_window_decodes_each_runs_opener_and_its_asks() {
        let window: BranchWindow = serde_json::from_value(serde_json::json!({
            "runs": [{"call_id": "call-2", "kind": "resume", "opener_id": "m40", "opener_text": "Promote the rule",
                "source": "orchestrator", "by_user": true, "opened_at": 2005}],
            "asks": [{"tool_call_id": "c-ask", "question_id": 12, "state": "answered", "answer": "Yes", "by_user": true}]
        }))
        .unwrap();
        let run = &window.runs.unwrap()[0];
        assert_eq!(
            (run.opener_id.as_str(), run.opener_text.as_str(), run.source.as_str(), run.by_user, run.opened_at),
            ("m40", "Promote the rule", "orchestrator", true, 2005)
        );
        assert_eq!(
            window.asks,
            [BranchAsk { tool_call_id: "c-ask".into(), question_id: 12, state: "answered".into(), answer: "Yes".into(), by_user: true }]
        );
    }

    #[test]
    fn a_branch_window_tells_runs_left_out_from_none_yet_and_decodes_who_opened_each() {
        let older: BranchWindow = serde_json::from_value(serde_json::json!({"messages": []})).unwrap();
        assert_eq!(older.runs, None);
        let none_yet: BranchWindow = serde_json::from_value(serde_json::json!({"runs": []})).unwrap();
        assert_eq!(none_yet.runs, Some(Vec::new()));
        let woken: BranchWindow = serde_json::from_value(serde_json::json!({"runs": [{"call_id": "c", "opened_by": "job"}]})).unwrap();
        assert_eq!(woken.runs.unwrap()[0].opened_by, "job");
    }

    #[test]
    fn a_branch_window_decodes_its_specialist_tasks() {
        let window: BranchWindow = serde_json::from_value(serde_json::json!({
            "tasks": [{"tool_call_id": "c-again", "call_id": "m17a$$c-again", "session_id": "m12$$c-review", "state": "running"}]
        }))
        .unwrap();
        assert_eq!(
            window.tasks,
            [BranchTask {
                tool_call_id: "c-again".into(),
                call_id: "m17a$$c-again".into(),
                session_id: "m12$$c-review".into(),
                state: "running".into()
            }]
        );
    }

    #[test]
    fn the_injection_part_matches_gos_type_tag_and_fields() {
        let root = concat!(env!("CARGO_MANIFEST_DIR"), "/../internal/message/");
        let message = std::fs::read_to_string(format!("{root}message.go")).unwrap();
        assert!(message.contains(r#"injectionType           partType = "injection""#), "the injection part's type tag moved");
        let injection = std::fs::read_to_string(format!("{root}injection.go")).unwrap();
        for tag in [r#"json:"source""#, r#"json:"kind""#, r#"json:"text""#, r#"json:"call_id""#, r#"json:"question_id,omitempty""#] {
            assert!(injection.contains(tag), "InjectionContent lost {tag}");
        }
        for kind in [r#"InjectionKindResume InjectionKind = "resume""#, r#"InjectionSourceHuman        InjectionSource = "human""#] {
            assert!(injection.contains(kind), "{kind}");
        }
        assert!(injection.contains(r#"InjectionSourceOrchestrator InjectionSource = "orchestrator""#));
    }

    #[test]
    fn the_lead_state_scanner_reads_constants_inside_and_outside_blocks() {
        let go = "type LeadState string\n\nconst (\n\tLeadWorking LeadState = \"working\"\n\tLeadDone    LeadState = \"done\" // finished\n)\n\nconst LeadPaused LeadState = \"paused\"\n\nfunc (s LeadState) String() string { return string(s) }\n";
        assert_eq!(lead_states(go), ["working", "done", "paused"]);
    }

    #[test]
    fn the_display_states_match_gos_lead_states() {
        let go = std::fs::read_to_string(concat!(env!("CARGO_MANIFEST_DIR"), "/../internal/session/chief_leads.go")).unwrap();
        let mut words = lead_states(&go);
        let mut ours: Vec<&str> = KNOWN.iter().map(|s| s.as_str()).collect();
        words.sort();
        ours.sort();
        assert_eq!(words, ours);
        for word in words {
            let read = state(serde_json::json!({"display_state": word}));
            assert!(KNOWN.contains(&read), "{word}");
        }
    }
}
