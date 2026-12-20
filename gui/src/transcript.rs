//! One lead's session as its sheet shows it. The worker threads decode `message.list` and the
//! session stream into a slim shape (tool calls and task results only, see [`slim`] and
//! [`news`]); the UI thread keeps the last [`MAX_CALLS`] tool calls, the lead's task calls, and its
//! own call in its chief's scope (whose `pending_steers` tell when a steer reached it), and works
//! out the specialists and trace once per change. Only the selected lead's session is held.

use std::collections::{BTreeMap, VecDeque};

use serde_json::Value;

use crate::api::{Message, Part, SubagentCall, ToolCall};
use crate::wire::StreamMsg;

/// How many tool calls the trace shows.
pub const TRACE_LEN: usize = 8;
/// How many tool calls a transcript keeps.
pub const MAX_CALLS: usize = 200;
/// How long a queued steer may go without a copy of its call listing it before it counts as
/// delivered, ms: the server republishes `pending_steers` only on a one-second poll.
pub const UNSEEN_STEER: i64 = 3_000;

/// A tool call, as much of it as the sheet shows. `task` is a task call's specialist.
#[derive(Clone, Debug, PartialEq)]
pub struct SlimCall {
    pub id: String,
    pub name: String,
    pub summary: String,
    pub at: i64,
    pub finished: bool,
    pub task: Option<String>,
    pub description: String,
}

/// A message, as much of it as the sheet shows: its tool calls, and the first line of any task
/// call's result it carries.
#[derive(Clone, Debug, PartialEq)]
pub struct SlimMessage {
    pub id: String,
    pub calls: Vec<SlimCall>,
    pub results: Vec<(String, String)>,
}

fn input(call: &ToolCall) -> serde_json::Map<String, Value> {
    serde_json::from_str::<Value>(&call.input).ok().and_then(|v| v.as_object().cloned()).unwrap_or_default()
}

fn field(input: &serde_json::Map<String, Value>, names: &[&str]) -> String {
    names.iter().find_map(|name| input.get(*name).and_then(Value::as_str)).unwrap_or_default().to_string()
}

fn first_line(text: &str) -> String {
    text.lines().map(str::trim).find(|line| !line.is_empty()).unwrap_or_default().to_string()
}

fn clip(text: &str, max: usize) -> String {
    if text.chars().count() <= max {
        return text.to_string();
    }
    let cut: String = text.chars().take(max.saturating_sub(1)).collect();
    format!("{}…", cut.trim_end())
}

fn is_task(name: &str) -> bool {
    name == "task" || name == "agent"
}

/// What a tool call did, in a few words: the bash command, the file it touched, the pattern.
fn summary(call: &ToolCall, input: &serde_json::Map<String, Value>) -> String {
    let detail = match call.name.as_str() {
        "bash" => field(input, &["command"]),
        "view" | "read" | "edit" | "multiedit" | "write" => field(input, &["file_path", "path"]),
        "grep" | "glob" => field(input, &["pattern"]),
        "fetch" | "agentic_fetch" | "download" => field(input, &["url"]),
        "task" | "agent" => field(input, &["description", "prompt"]),
        _ => input.values().find_map(Value::as_str).unwrap_or_default().to_string(),
    };
    let detail = first_line(&detail);
    if detail.is_empty() { call.name.clone() } else { clip(&format!("{} {detail}", call.name), 96) }
}

/// Decodes a message into its slim shape; runs on a worker thread.
pub fn slim(message: &Message) -> SlimMessage {
    let mut out = SlimMessage { id: message.id.clone(), calls: Vec::new(), results: Vec::new() };
    for part in &message.parts {
        match part {
            Part::ToolCall(call) => {
                let input = input(call);
                let task = is_task(&call.name).then(|| {
                    let name = field(&input, &["subagent_type", "handle", "description"]);
                    if name.is_empty() { "task".to_string() } else { name }
                });
                out.calls.push(SlimCall {
                    id: call.id.clone(),
                    name: call.name.clone(),
                    summary: summary(call, &input),
                    at: if call.started_at > 0 { call.started_at } else { message.created_at * 1000 },
                    finished: call.finished,
                    task,
                    description: clip(&first_line(&field(&input, &["description", "prompt"])), 90),
                });
            }
            Part::ToolResult(result) if is_task(&result.name) => {
                out.results.push((result.tool_call_id.clone(), clip(&first_line(&result.content), 90)));
            }
            _ => {}
        }
    }
    out
}

/// What the session stream says that the sheet cares about, decoded on the worker thread.
#[derive(Clone, Debug, PartialEq)]
pub enum SessionNews {
    /// The task calls a snapshot lists; `again` when it isn't the stream's first (a resync), so
    /// the messages are read again.
    Snapshot {
        calls: Vec<SubagentCall>,
        again: bool,
    },
    Message(SlimMessage),
    Deleted(String),
    Call(SubagentCall),
}

/// Filters and decodes one stream message for `lead`; everything else (token appends, the
/// chief's own messages, control) is dropped before it reaches the UI thread.
pub fn news(lead: &str, msg: StreamMsg, snapshots: &mut usize) -> Option<SessionNews> {
    match msg {
        StreamMsg::Snapshot(snapshot) => {
            *snapshots += 1;
            let calls = snapshot.scopes.into_values().flat_map(|scope| scope.subagent_calls).collect();
            Some(SessionNews::Snapshot { calls, again: *snapshots > 1 })
        }
        StreamMsg::Event(event) => match event.kind.as_str() {
            "message.created" | "message.updated" => {
                let message: Message = serde_json::from_value(event.data).ok()?;
                (message.session_id == lead).then(|| SessionNews::Message(slim(&message)))
            }
            "message.deleted" => {
                let session = event.data.get("session_id").and_then(Value::as_str).unwrap_or(lead);
                let id = event.data.get("id").and_then(Value::as_str)?;
                (session == lead).then(|| SessionNews::Deleted(id.to_string()))
            }
            "subagent_call.changed" => serde_json::from_value(event.data).ok().map(SessionNews::Call),
            _ => None,
        },
        _ => None,
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum SpecState {
    Done,
    Running,
    Idle,
}

/// One task call the lead made, as a pill and a Details line.
#[derive(Clone, Debug, PartialEq)]
pub struct Specialist {
    pub name: String,
    pub state: SpecState,
    /// Its latest step, as the mock's Details reads: `Running: …`, `Finished: …`, `Idle · …`.
    pub step: String,
}

/// One trace line: when the tool call started, who made it (`lead`, or the specialist a task
/// call ran) and the tool with a short summary of its input.
#[derive(Clone, Debug, PartialEq)]
pub struct Step {
    pub at: i64,
    pub source: String,
    pub text: String,
}

/// What applying news changed: whether the sheet shows something new, the lead's own call when
/// a copy of it arrived, and whether the messages need reading again.
#[derive(Clone, Debug, Default, PartialEq)]
pub struct Applied {
    pub visible: bool,
    pub lead_call: Option<SubagentCall>,
    pub relist: bool,
}

#[derive(Clone, Debug, Default)]
pub struct Transcript {
    pub lead: String,
    pub chief: String,
    order: VecDeque<String>,
    messages: BTreeMap<String, Vec<SlimCall>>,
    results: BTreeMap<String, String>,
    /// The lead's task calls, by call ID.
    calls: BTreeMap<String, SubagentCall>,
    /// The lead's own call, as its chief's scope carries it.
    pub lead_call: Option<SubagentCall>,
    pub specialists: Vec<Specialist>,
    /// The last [`TRACE_LEN`] tool calls, oldest first, and how many are held in all.
    pub trace: Vec<Step>,
    pub total: usize,
}

impl Transcript {
    pub fn new(lead: &str, chief: &str) -> Transcript {
        Transcript { lead: lead.to_string(), chief: chief.to_string(), ..Transcript::default() }
    }

    /// The scopes its event stream follows: the lead's session, and its chief's for the lead's
    /// own call.
    pub fn scopes(&self) -> String {
        format!("session:{},session:{}", self.lead, self.chief)
    }

    /// Takes `message.list`'s messages in their order, keeping any the stream brought that the
    /// list doesn't have.
    pub fn set_messages(&mut self, list: Vec<SlimMessage>) {
        let listed: Vec<String> = list.iter().map(|m| m.id.clone()).collect();
        let extra: Vec<String> = self.order.iter().filter(|id| !listed.contains(id)).cloned().collect();
        self.order = listed.into_iter().chain(extra).collect();
        for message in list {
            self.put(message, false);
        }
        self.trim();
        self.refresh();
    }

    fn put(&mut self, message: SlimMessage, append: bool) -> bool {
        let mut changed = false;
        for (id, line) in message.results {
            changed |= self.results.get(&id) != Some(&line);
            self.results.insert(id, line);
        }
        if message.calls.is_empty() {
            return changed;
        }
        if append && !self.messages.contains_key(&message.id) {
            self.order.push_back(message.id.clone());
        }
        changed |= self.messages.get(&message.id) != Some(&message.calls);
        self.messages.insert(message.id, message.calls);
        changed
    }

    fn trim(&mut self) {
        let mut held: usize = self.messages.values().map(Vec::len).sum();
        while held > MAX_CALLS {
            let Some(id) = self.order.pop_front() else { break };
            held -= self.messages.remove(&id).map_or(0, |calls| calls.len());
        }
        let tasks: Vec<String> = self.messages.values().flatten().filter(|c| c.task.is_some()).map(|c| c.id.clone()).collect();
        self.results.retain(|id, _| tasks.contains(id));
        let messages = &self.messages;
        self.order.retain(|id| messages.contains_key(id));
    }

    /// Applies news from the session stream.
    pub fn apply(&mut self, news: SessionNews) -> Applied {
        let mut out = Applied::default();
        match news {
            SessionNews::Snapshot { calls, again } => {
                for call in calls {
                    self.put_call(call, &mut out);
                }
                out.relist = again;
            }
            SessionNews::Message(message) => {
                out.visible = self.put(message, true);
                self.trim();
            }
            SessionNews::Deleted(id) => {
                out.visible = self.messages.remove(&id).is_some();
                self.order.retain(|held| *held != id);
            }
            SessionNews::Call(call) => self.put_call(call, &mut out),
        }
        if out.visible {
            self.refresh();
        }
        out
    }

    fn put_call(&mut self, call: SubagentCall, out: &mut Applied) {
        if call.session_id == self.lead {
            if self.lead_call.as_ref().is_some_and(|held| held.updated_at > call.updated_at) {
                return;
            }
            self.lead_call = Some(call.clone());
            out.lead_call = Some(call);
            return;
        }
        if call.parent_id == self.lead {
            out.visible |= self.calls.get(&call.call_id).map(|held| &held.state) != Some(&call.state);
            self.calls.insert(call.call_id.clone(), call);
        }
    }

    fn all_calls(&self) -> impl Iterator<Item = &SlimCall> {
        self.order.iter().filter_map(|id| self.messages.get(id)).flatten()
    }

    /// Works out the specialists and trace again.
    fn refresh(&mut self) {
        let specialists = self
            .all_calls()
            .filter_map(|call| {
                let name = call.task.clone()?;
                let running = self.calls.get(&call.id).is_some_and(|c| c.state == "running");
                let (state, step) = match self.results.get(&call.id) {
                    Some(result) => (SpecState::Done, format!("Finished: {result}")),
                    None if running || !call.finished => (SpecState::Running, format!("Running: {}", call.description)),
                    None => (SpecState::Idle, format!("Idle · {}", call.description)),
                };
                Some(Specialist { name, state, step })
            })
            .collect();
        let calls: Vec<&SlimCall> = self.all_calls().collect();
        let total = calls.len();
        let trace = calls[total.saturating_sub(TRACE_LEN)..]
            .iter()
            .map(|call| Step { at: call.at, source: call.task.clone().unwrap_or_else(|| "lead".to_string()), text: call.summary.clone() })
            .collect();
        self.specialists = specialists;
        self.trace = trace;
        self.total = total;
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum ReceiptState {
    Queued,
    Delivered,
    /// The call ended with the steer still waiting, so it went back to the chief.
    Returned,
}

/// A steer Brodie sent a running lead.
#[derive(Clone, Debug, PartialEq)]
pub struct Receipt {
    pub lead: String,
    pub text: String,
    /// When the server took it, Unix ms.
    pub at: i64,
    pub state: ReceiptState,
    /// A copy of the call has listed it as pending.
    pub seen: bool,
}

impl Receipt {
    pub fn queued(lead: &str, text: &str, at: i64) -> Receipt {
        Receipt { lead: lead.to_string(), text: text.to_string(), at, state: ReceiptState::Queued, seen: false }
    }
}

/// Moves on every queued steer for `call`'s lead: a running copy published after it was queued
/// that no longer lists it means delivered; an ended copy means delivered, or returned to the
/// chief if it still lists it.
pub fn deliver(receipts: &mut [Receipt], call: &SubagentCall) {
    for receipt in receipts.iter_mut().filter(|r| r.lead == call.session_id && r.state == ReceiptState::Queued) {
        let listed = call.pending_steers.iter().any(|steer| steer.text == receipt.text);
        receipt.seen |= listed;
        if call.state != "running" {
            receipt.state = if listed { ReceiptState::Returned } else { ReceiptState::Delivered };
        } else if call.updated_at > receipt.at && !listed {
            receipt.state = ReceiptState::Delivered;
        }
    }
}

/// A queued steer no copy of its call has listed within [`UNSEEN_STEER`] of queuing, while its
/// lead still runs, counts as delivered: the server's poll would have listed it.
pub fn deliver_unseen(receipts: &mut [Receipt], now: i64, running: impl Fn(&str) -> bool) -> bool {
    let mut changed = false;
    for receipt in receipts.iter_mut().filter(|r| r.state == ReceiptState::Queued && !r.seen) {
        if now - receipt.at >= UNSEEN_STEER && running(&receipt.lead) {
            receipt.state = ReceiptState::Delivered;
            changed = true;
        }
    }
    changed
}

/// When the next queued, unseen steer times out, Unix ms.
pub fn next_unseen(receipts: &[Receipt]) -> Option<i64> {
    receipts.iter().filter(|r| r.state == ReceiptState::Queued && !r.seen).map(|r| r.at + UNSEEN_STEER).min()
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::api::{Event, PendingSteer};
    use serde_json::json;

    fn sample() -> Transcript {
        let mut t = Transcript::new("lead-gate", "chief-topics");
        let list: crate::api::Messages = serde_json::from_value(crate::fixture::gate_messages()).unwrap();
        t.set_messages(list.messages.iter().map(slim).collect());
        t
    }

    fn event(kind: &str, data: Value) -> StreamMsg {
        StreamMsg::Event(Event { kind: kind.into(), data, ..Event::default() })
    }

    #[test]
    fn parts_decode_from_the_wire_shape() {
        let message: Message = serde_json::from_value(json!({
            "id": "m", "role": "assistant", "session_id": "l", "created_at": 5,
            "parts": [{"type": "text", "data": {"text": "hi"}}, {"type": "reasoning", "data": {"thinking": "x"}},
                {"type": "tool_call", "data": {"id": "c", "name": "bash", "input": "{\"command\":\"ls -la\"}", "finished": true}}]
        }))
        .unwrap();
        assert_eq!(message.parts[0], Part::Text("hi".into()));
        assert_eq!(message.parts[1], Part::Other);
        let slim = slim(&message);
        assert_eq!((slim.calls[0].summary.as_str(), slim.calls[0].at), ("bash ls -la", 5000));
    }

    #[test]
    fn the_worker_forwards_only_what_the_sheet_shows() {
        let mut snapshots = 0;
        let appended = event("message.append", json!({"message_id": "m", "part": 0, "offset": 0, "text": "tok"}));
        assert_eq!(news("l", appended, &mut snapshots), None);
        let chiefs = event("message.created", json!({"id": "c1", "session_id": "chief", "parts": []}));
        assert_eq!(news("l", chiefs, &mut snapshots), None);
        let leads = event("message.created", json!({"id": "m1", "session_id": "l", "parts": []}));
        assert!(matches!(news("l", leads, &mut snapshots), Some(SessionNews::Message(m)) if m.id == "m1"));
        let snapshot = || StreamMsg::Snapshot(serde_json::from_value(json!({"seq": "e1", "scopes": {}})).unwrap());
        assert_eq!(news("l", snapshot(), &mut snapshots), Some(SessionNews::Snapshot { calls: vec![], again: false }));
        assert_eq!(news("l", snapshot(), &mut snapshots), Some(SessionNews::Snapshot { calls: vec![], again: true }));
    }

    #[test]
    fn specialists_come_from_task_calls_with_their_state() {
        let mut t = sample();
        let shape: Vec<(String, SpecState)> = t.specialists.iter().map(|s| (s.name.clone(), s.state)).collect();
        assert_eq!(shape, [("explorer".to_string(), SpecState::Done), ("fixer".to_string(), SpecState::Running)]);
        assert!(t.specialists[0].step.starts_with("Finished: Found 14 gates"));

        let mut snapshots = 1;
        let ended = json!({"call_id": "call-fix", "session_id": "sub-fix", "parent_id": "lead-gate", "state": "finished", "updated_at": 9});
        let applied = t.apply(news("lead-gate", event("subagent_call.changed", ended), &mut snapshots).unwrap());
        assert!(applied.visible);
        let finished = json!({"id": "m-fix-done", "role": "tool", "session_id": "lead-gate",
            "parts": [{"type": "tool_result", "data": {"tool_call_id": "call-fix", "name": "task", "content": "Wrote owners.yaml\nmore"}}]});
        let applied = t.apply(news("lead-gate", event("message.created", finished), &mut snapshots).unwrap());
        assert!(applied.visible);
        assert_eq!(t.specialists[1].state, SpecState::Done);
        assert_eq!(t.specialists[1].step, "Finished: Wrote owners.yaml");
        assert_eq!(t.total, 5, "a result adds no trace line");
    }

    #[test]
    fn the_trace_is_the_last_tool_calls_with_their_source() {
        let t = sample();
        assert_eq!(t.total, 5);
        let shape: Vec<(&str, &str)> = t.trace.iter().map(|s| (s.source.as_str(), s.text.as_str())).collect();
        assert_eq!(
            shape,
            [
                ("lead", "glob **/CODEOWNERS"),
                ("explorer", "task Find every gate config and its owner"),
                ("lead", "view gates/registry.go"),
                ("lead", "bash go test ./gates/... -run TestOwners"),
                ("fixer", "task Write owners.yaml from the map"),
            ]
        );
    }

    #[test]
    fn a_transcript_keeps_only_the_last_calls() {
        let mut t = Transcript::new("l", "c");
        let call = |n: usize| SlimCall {
            id: format!("c{n}"),
            name: "bash".into(),
            summary: format!("bash step {n}"),
            at: n as i64,
            finished: true,
            task: None,
            description: String::new(),
        };
        for n in 0..(MAX_CALLS + 50) {
            t.apply(SessionNews::Message(SlimMessage { id: format!("m{n}"), calls: vec![call(n)], results: vec![] }));
        }
        assert_eq!(t.total, MAX_CALLS);
        assert_eq!(t.trace.last().unwrap().text, format!("bash step {}", MAX_CALLS + 49));
        assert_eq!(t.trace.len(), TRACE_LEN);
    }

    fn call(at: i64, state: &str, pending: &[&str]) -> SubagentCall {
        SubagentCall {
            session_id: "l".into(),
            state: state.into(),
            updated_at: at,
            pending_steers: pending.iter().map(|text| PendingSteer { text: text.to_string(), ..PendingSteer::default() }).collect(),
            ..SubagentCall::default()
        }
    }

    #[test]
    fn a_receipt_is_delivered_once_a_newer_copy_drops_the_steer() {
        let mut receipts = vec![Receipt::queued("l", "Skip vendored", 100)];
        deliver(&mut receipts, &call(50, "running", &[]));
        assert_eq!(receipts[0].state, ReceiptState::Queued, "a copy from before it was queued says nothing");
        deliver(&mut receipts, &call(150, "running", &["Skip vendored"]));
        assert_eq!(receipts[0].state, ReceiptState::Queued, "still pending");
        deliver(&mut receipts, &call(250, "running", &[]));
        assert_eq!(receipts[0].state, ReceiptState::Delivered);
    }

    #[test]
    fn a_steer_still_pending_when_the_call_ends_goes_back_to_the_chief() {
        let mut receipts = vec![Receipt::queued("l", "Skip vendored", 100), Receipt::queued("l", "Other", 100)];
        deliver(&mut receipts, &call(200, "finished", &["Skip vendored"]));
        assert_eq!(receipts[0].state, ReceiptState::Returned);
        assert_eq!(receipts[1].state, ReceiptState::Delivered);
    }

    #[test]
    fn an_unseen_steer_counts_as_delivered_after_a_while_if_the_lead_still_runs() {
        let mut receipts = vec![Receipt::queued("l", "a", 1_000), Receipt::queued("l", "b", 1_000)];
        receipts[1].seen = true;
        assert_eq!(next_unseen(&receipts), Some(1_000 + UNSEEN_STEER));
        assert!(!deliver_unseen(&mut receipts, 2_000, |_| true));
        assert!(!deliver_unseen(&mut receipts, 1_000 + UNSEEN_STEER, |_| false), "not while it isn't running");
        assert!(deliver_unseen(&mut receipts, 1_000 + UNSEEN_STEER, |_| true));
        assert_eq!(receipts[0].state, ReceiptState::Delivered);
        assert_eq!(receipts[1].state, ReceiptState::Queued, "one a copy listed waits for that copy to drop it");
    }

    #[test]
    fn the_lead_call_comes_from_the_chiefs_scope_and_the_newest_copy_wins() {
        let mut t = Transcript::new("l", "c");
        let copy = |at: i64| {
            SessionNews::Call(SubagentCall {
                call_id: "x".into(),
                session_id: "l".into(),
                parent_id: "c".into(),
                state: "running".into(),
                updated_at: at,
                ..SubagentCall::default()
            })
        };
        assert!(t.apply(copy(10)).lead_call.is_some());
        assert!(t.apply(copy(5)).lead_call.is_none());
        assert_eq!(t.lead_call.as_ref().unwrap().updated_at, 10);
        assert_eq!(t.scopes(), "session:l,session:c");
    }
}
