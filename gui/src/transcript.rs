//! One lead's session as its sheet shows it. The worker threads decode `message.list` and the
//! session stream into a slim shape (tool calls and task results only, see [`slim`] and
//! [`news`]); the UI thread keeps the last [`MAX_CALLS`] tool calls, the lead's task calls, and its
//! own call in its chief's scope (whose `pending_steers` tell when a steer reached it), and works
//! out the specialists and trace once per change. Only the selected lead's session is held.

use std::collections::{BTreeMap, VecDeque};

use serde_json::Value;

use crate::api::{Message, Part, PartAppend, SubagentCall, ToolCall};
use crate::readable::{self, Label, clip, field};
use crate::wire::StreamMsg;

pub const TRACE_LEN: usize = 5;
pub const HISTORY_LEN: usize = 3;
pub const DETAIL_LINES: usize = 8;
pub const DETAIL_CHARS: usize = 600;
/// How many tool calls a transcript keeps.
pub const MAX_CALLS: usize = 200;
/// How long a queued steer may go without a copy of its call listing it before it counts as
/// delivered, ms: the server republishes `pending_steers` only on a one-second poll.
pub const UNSEEN_STEER: i64 = 3_000;

#[derive(Clone, Debug, PartialEq)]
pub struct SlimCall {
    pub id: String,
    pub name: String,
    pub label: Label,
    pub at: i64,
    pub finished: bool,
    pub task: Option<String>,
    pub resume: String,
    pub description: String,
}

#[derive(Clone, Debug, Default, PartialEq)]
pub struct SlimResult {
    pub id: String,
    pub error: bool,
    pub exit_code: Option<i64>,
    pub outcome: Option<readable::Outcome>,
    pub subagent_id: Option<String>,
    pub receipt: bool,
    pub queued: bool,
    pub refused: bool,
    pub finished_at: i64,
}

#[derive(Clone, Debug, PartialEq)]
pub struct SlimMessage {
    pub id: String,
    pub calls: Vec<SlimCall>,
    pub results: Vec<SlimResult>,
    pub reports: Vec<readable::Report>,
    /// When it was created, Unix ms.
    pub at: i64,
}

fn input(call: &ToolCall) -> serde_json::Map<String, Value> {
    serde_json::from_str::<Value>(&call.input).ok().and_then(|v| v.as_object().cloned()).unwrap_or_default()
}

/// The tool call part of a call's ID, which the server forms as `messageID$$toolCallID`.
fn tool_call_id(call_id: &str) -> &str {
    call_id.rsplit_once("$$").map_or(call_id, |(_, id)| id)
}

fn is_task(name: &str) -> bool {
    name == "task" || name == "agent"
}

/// Decodes a message into its slim shape; runs on a worker thread.
pub fn slim(message: &Message) -> SlimMessage {
    let mut out =
        SlimMessage { id: message.id.clone(), calls: Vec::new(), results: Vec::new(), reports: Vec::new(), at: message.created_at * 1000 };
    for part in &message.parts {
        match part {
            Part::ToolCall(call) => {
                let input = input(call);
                let task = is_task(&call.name).then(|| field(&input, &["subagent_type", "handle"]));
                out.calls.push(SlimCall {
                    id: call.id.clone(),
                    name: call.name.clone(),
                    label: readable::label(&call.name, &input),
                    at: if call.started_at > 0 { call.started_at } else { message.created_at * 1000 },
                    finished: call.finished,
                    task,
                    resume: field(&input, &["resume"]),
                    description: clip(&readable::first_line(&field(&input, &["description"])), 90),
                });
            }
            Part::ToolResult(result) => {
                let task = is_task(&result.name);
                out.results.push(SlimResult {
                    id: result.tool_call_id.clone(),
                    error: result.is_error,
                    exit_code: (result.name == "bash").then(|| readable::exit_code(&result.metadata)).flatten(),
                    outcome: task.then(|| readable::outcome(&result.content)).flatten(),
                    subagent_id: task.then(|| readable::subagent_id(&result.content)).flatten(),
                    receipt: task && readable::is_receipt(&result.content),
                    queued: task && readable::is_queued(&result.content),
                    refused: task && readable::is_finishing(&result.content),
                    finished_at: result.finished_at,
                });
            }
            Part::Text(text) if message.message_type == "job_event" => out.reports.extend(readable::reports(text)),
            _ => {}
        }
    }
    out
}

/// How many messages `message.list_user` returns at most, the newest: the `LIMIT` of
/// `ListUserMessagesBySession` in `internal/db/sql/messages.sql`.
const LIST_USER_CAP: usize = 200;

/// A lead's brief: the first line of the first message in its session that isn't a notice, from
/// `message.list_user`'s messages; none when the list may have dropped older ones, or when the
/// next such message has the same time (seconds), since then which came first isn't known.
/// Runs on a worker thread.
pub fn brief(messages: &[Message]) -> String {
    if messages.len() >= LIST_USER_CAP {
        return String::new();
    }
    let ordinary = |m: &&Message| m.role == "user" && (m.message_type.is_empty() || m.message_type == "message");
    let mut ordinary: Vec<&Message> = messages.iter().filter(ordinary).collect();
    ordinary.sort_by_key(|m| m.created_at);
    let [first, rest @ ..] = ordinary.as_slice() else { return String::new() };
    if rest.first().is_some_and(|next| next.created_at == first.created_at) {
        return String::new();
    }
    let text: Vec<&str> =
        first.parts.iter().filter_map(|part| if let Part::Text(text) = part { Some(text.as_str()) } else { None }).collect();
    readable::first_line(&text.join("\n"))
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
    Message(SlimMessage, Box<Message>),
    /// Streamed text for a message, which only the timeline holds whole.
    Append(PartAppend),
    Deleted(String),
    Call(SubagentCall),
}

/// Filters and decodes one stream message for `lead`; everything else (the chief's own
/// messages, control) is dropped before it reaches the UI thread.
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
                (message.session_id == lead).then(|| SessionNews::Message(slim(&message), Box::new(message)))
            }
            "message.append" => serde_json::from_value(event.data).ok().map(SessionNews::Append),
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
    Failed,
}

#[derive(Clone, Debug, PartialEq)]
pub struct SpecCall {
    pub at: i64,
    /// When it ended, Unix ms; 0 while it runs or when unknown.
    pub ended_at: i64,
    pub description: String,
    pub state: SpecState,
    pub outcome: Option<readable::Outcome>,
}

#[derive(Clone, Debug, PartialEq)]
pub struct Specialist {
    pub kind: String,
    pub calls: Vec<SpecCall>,
}

impl Specialist {
    pub fn name(&self) -> String {
        readable::specialist_name(&self.kind)
    }

    pub fn running(&self) -> usize {
        self.calls.iter().filter(|call| call.state == SpecState::Running).count()
    }

    pub fn state(&self) -> SpecState {
        if self.running() > 0 {
            return SpecState::Running;
        }
        self.latest().map_or(SpecState::Idle, |call| call.state)
    }

    fn by_end(&self) -> Vec<&SpecCall> {
        let mut calls: Vec<&SpecCall> = self.calls.iter().collect();
        calls.sort_by_key(|call| if call.ended_at > 0 { call.ended_at } else { call.at });
        calls
    }

    fn latest(&self) -> Option<&SpecCall> {
        self.by_end().last().copied()
    }

    pub fn summary(&self) -> Summary {
        if let Some(call) = self.calls.iter().rev().find(|call| call.state == SpecState::Running) {
            let detail = if call.description.is_empty() { "Running".to_string() } else { format!("Running: {}", call.description) };
            return Summary::said("", detail);
        }
        let ended = self.by_end();
        let Some(call) = ended.last() else { return Summary::said("", String::new()) };
        match ended.iter().rev().find_map(|call| call.outcome.as_ref()) {
            Some(earlier) if call.state == SpecState::Idle => Summary::of("Last report: ", earlier),
            _ if self.calls.len() > 1 => {
                let summary = call.summary();
                let prefix = if summary.prefix.is_empty() { "Latest: " } else { "Latest: Failed: " };
                Summary { prefix, ..summary }
            }
            _ => call.summary(),
        }
    }
}

#[derive(Clone, Debug, Default, PartialEq)]
pub struct Summary {
    pub prefix: &'static str,
    pub verdict: String,
    pub detail: String,
}

impl Summary {
    fn said(prefix: &'static str, detail: impl Into<String>) -> Summary {
        Summary { prefix, verdict: String::new(), detail: detail.into() }
    }

    fn of(prefix: &'static str, outcome: &readable::Outcome) -> Summary {
        Summary { prefix, verdict: outcome.verdict.clone(), detail: outcome.detail.clone() }
    }
}

impl std::fmt::Display for Summary {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        let outcome = readable::Outcome { verdict: self.verdict.clone(), detail: self.detail.clone() };
        write!(f, "{}{outcome}", self.prefix)
    }
}

impl SpecCall {
    pub fn summary(&self) -> Summary {
        match (self.state, &self.outcome) {
            (SpecState::Running, _) => Summary::said("", "Running"),
            (SpecState::Done, Some(outcome)) => Summary::of("", outcome),
            (SpecState::Done, None) => Summary::said("", "Finished"),
            (SpecState::Failed, Some(outcome)) if outcome.verdict.is_empty() && outcome.detail.starts_with("Failed") => {
                Summary::of("", outcome)
            }
            (SpecState::Failed, Some(outcome)) => Summary::of("Failed: ", outcome),
            (SpecState::Failed, None) => Summary::said("", "Failed"),
            (SpecState::Idle, _) => Summary::said("", "Stopped before it reported"),
        }
    }
}

#[derive(Clone, Debug, PartialEq)]
pub struct Step {
    pub at: i64,
    pub source: String,
    pub tool: String,
    pub verb: String,
    pub objects: Vec<String>,
    pub details: Vec<String>,
    pub failed: bool,
}

impl Step {
    pub fn count(&self) -> usize {
        self.objects.len()
    }

    pub fn repeats(&self) -> bool {
        self.objects.windows(2).all(|pair| pair[0] == pair[1])
    }

    pub fn text(&self) -> String {
        let object = if self.repeats() {
            self.objects.first().cloned().unwrap_or_default()
        } else {
            let mut seen: Vec<&str> = Vec::new();
            for object in &self.objects {
                if !seen.contains(&object.as_str()) {
                    seen.push(object);
                }
            }
            match seen.as_slice() {
                [only] => only.to_string(),
                [first, second] => format!("{first} and {second}"),
                [first, second, third] => format!("{first}, {second} and {third}"),
                [first, second, rest @ ..] => format!("{first}, {second} and {} more", rest.len()),
                [] => String::new(),
            }
        };
        if object.is_empty() { self.verb.clone() } else { format!("{} {object}", self.verb) }
    }

    pub fn detail(&self) -> String {
        let mut lines: Vec<&str> = Vec::new();
        for detail in &self.details {
            if !detail.is_empty() && lines.last() != Some(&detail.as_str()) {
                lines.extend(detail.lines());
            }
        }
        let cut = lines.len() > DETAIL_LINES;
        let text = lines.into_iter().take(DETAIL_LINES).collect::<Vec<_>>().join("\n");
        let clipped = clip(&text, DETAIL_CHARS);
        if cut && !clipped.ends_with('…') { format!("{clipped}\n…") } else { clipped }
    }

    fn absorbs(&self, next: &Step) -> bool {
        if self.source != next.source || self.failed || next.failed || self.tool != next.tool {
            return false;
        }
        readable::is_lookup(&self.tool)
            || (self.verb == next.verb
                && self.repeats()
                && self.objects.first() == next.objects.first()
                && self.details.last() == next.details.first())
    }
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
    results: BTreeMap<String, SlimResult>,
    old_tasks: Vec<SlimCall>,
    /// Background specialists' reports with their notice's time, by the notice's ID and the
    /// report's place in it.
    reports: BTreeMap<(String, usize), (i64, readable::Report)>,
    /// The lead's task calls, by tool call ID.
    calls: BTreeMap<String, SubagentCall>,
    /// The lead's own call, as its chief's scope carries it.
    pub lead_call: Option<SubagentCall>,
    pub specialists: Vec<Specialist>,
    pub steps: Vec<Step>,
}

impl Transcript {
    pub fn new(lead: &str, chief: &str) -> Transcript {
        Transcript { lead: lead.to_string(), chief: chief.to_string(), ..Transcript::default() }
    }

    /// The scope its event stream follows; the lead's own call comes from the chief's stream.
    pub fn scope(&self) -> String {
        format!("session:{}", self.lead)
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
        for result in message.results {
            changed |= self.results.get(&result.id) != Some(&result);
            self.results.insert(result.id.clone(), result);
        }
        for (index, report) in message.reports.into_iter().enumerate() {
            let key = (message.id.clone(), index);
            let held = (message.at, report);
            changed |= self.reports.get(&key) != Some(&held);
            self.reports.insert(key, held);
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
            let calls = self.messages.remove(&id).unwrap_or_default();
            held -= calls.len();
            for call in calls.into_iter().filter(|call| call.task.is_some()) {
                if !self.old_tasks.iter().any(|old| old.id == call.id) {
                    self.old_tasks.push(call);
                }
            }
        }
        let held: std::collections::BTreeSet<&String> = self.messages.values().flatten().chain(&self.old_tasks).map(|c| &c.id).collect();
        self.results.retain(|id, _| held.contains(id));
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
            SessionNews::Message(message, _) => {
                out.visible = self.put(message, true);
                self.trim();
            }
            SessionNews::Deleted(id) => {
                out.visible = self.messages.remove(&id).is_some();
                self.order.retain(|held| *held != id);
            }
            SessionNews::Call(call) => self.put_call(call, &mut out),
            SessionNews::Append(_) => {}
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
            out.visible |= self.lead_call.as_ref().map(|held| &held.state) != Some(&call.state);
            self.lead_call = Some(call.clone());
            out.lead_call = Some(call);
            return;
        }
        if call.parent_id == self.lead {
            let id = tool_call_id(&call.call_id).to_string();
            out.visible |= self.calls.get(&id).map(|held| &held.state) != Some(&call.state);
            self.calls.insert(id, call);
        }
    }

    fn all_calls(&self) -> impl Iterator<Item = &SlimCall> {
        self.order.iter().filter_map(|id| self.messages.get(id)).flatten()
    }

    /// Works out the specialists and trace again.
    fn refresh(&mut self) {
        let mut specialists: Vec<Specialist> = Vec::new();
        let mut kinds_by_id: BTreeMap<String, String> = BTreeMap::new();
        let mut steps: Vec<Step> = Vec::new();
        let mut reports: BTreeMap<&str, Vec<(i64, &readable::Report)>> = BTreeMap::new();
        for (at, report) in self.reports.values() {
            reports.entry(report.handle.as_str()).or_default().push((*at, report));
        }
        for list in reports.values_mut() {
            list.sort_by_key(|(at, _)| *at);
        }
        let mut receipts: BTreeMap<String, usize> = BTreeMap::new();
        let held = self.all_calls().map(|call| (call, true));
        let calls: Vec<(&SlimCall, bool)> = self.old_tasks.iter().map(|call| (call, false)).chain(held).collect();
        let last_result = calls.iter().rposition(|(call, _)| self.results.contains_key(&call.id));
        let lead_running = self.lead_call.as_ref().is_some_and(|call| call.state == "running");
        for (index, (call, in_window)) in calls.into_iter().enumerate() {
            let result = self.results.get(&call.id);
            let kind = call.task.as_ref().map(|kind| {
                let kind = if kind.is_empty() {
                    kinds_by_id.get(&call.resume).cloned().unwrap_or_else(|| readable::kind_of_handle(&call.resume))
                } else {
                    kind.clone()
                };
                if let Some(id) = result.and_then(|r| r.subagent_id.clone()) {
                    kinds_by_id.insert(id, kind.clone());
                }
                kind
            });
            if let Some(kind) = kind.as_ref().filter(|_| !result.is_some_and(|r| r.queued || r.refused)) {
                let tracked = self.calls.get(&call.id);
                let running = tracked.is_some_and(|c| c.state == "running");
                let in_flight = tracked.is_none() && lead_running && last_result.is_none_or(|last| index > last);
                let report = result.filter(|r| r.receipt).and_then(|r| r.subagent_id.as_ref()).and_then(|id| {
                    let nth = receipts.entry(id.clone()).or_default();
                    let found = reports.get(id.as_str()).and_then(|list| list.get(*nth)).copied();
                    *nth += 1;
                    found
                });
                let state = match (result, report) {
                    (Some(r), _) if r.receipt && running => SpecState::Running,
                    (_, Some((_, report))) => match report.state.as_str() {
                        "completed" => SpecState::Done,
                        "failed" => SpecState::Failed,
                        _ => SpecState::Idle,
                    },
                    (Some(r), _) if r.error => SpecState::Failed,
                    (Some(_), _) => SpecState::Done,
                    (None, _) if running || in_flight || !call.finished => SpecState::Running,
                    (None, _) => SpecState::Idle,
                };
                let outcome = match report {
                    Some((_, report)) => report.outcome.clone(),
                    None => result.and_then(|r| r.outcome.clone()),
                };
                let ended_at = match (state, report) {
                    (SpecState::Running, _) => 0,
                    (_, Some((at, _))) => at,
                    _ => result.map_or(0, |r| r.finished_at),
                };
                let spec = SpecCall { at: call.at, ended_at, description: call.description.clone(), state, outcome };
                match specialists.iter_mut().find(|r| &r.kind == kind) {
                    Some(group) => group.calls.push(spec),
                    None => specialists.push(Specialist { kind: kind.clone(), calls: vec![spec] }),
                }
            }
            if !in_window {
                continue;
            }
            let step = Step {
                at: call.at,
                source: kind.as_deref().map_or_else(|| "lead".to_string(), readable::specialist_name),
                tool: call.name.clone(),
                verb: call.label.verb.clone(),
                objects: vec![call.label.object.clone()],
                details: vec![call.label.detail.clone()],
                failed: result
                    .is_some_and(|r| r.error || r.exit_code.is_some_and(|code| readable::command_failed(&call.label.detail, code))),
            };
            match steps.last_mut() {
                Some(last) if last.absorbs(&step) => {
                    last.objects.extend(step.objects);
                    last.details.extend(step.details);
                }
                _ => steps.push(step),
            }
        }
        self.specialists = specialists;
        self.steps = steps;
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

    impl SessionNews {
        fn slim(slim: SlimMessage) -> SessionNews {
            SessionNews::Message(slim, Box::default())
        }
    }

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
    fn a_brief_is_the_first_line_of_the_leads_first_message() {
        let messages: Vec<Message> = serde_json::from_value(json!([
            {"id": "m4", "role": "user", "session_id": "l", "created_at": 50, "parts": [{"type": "text", "data": {"text": "Carry on"}}]},
            {"id": "m3", "role": "user", "session_id": "l", "created_at": 5, "message_type": "job_event",
                "parts": [{"type": "text", "data": {"text": "A notice"}}]},
            {"id": "m2", "role": "assistant", "session_id": "l", "created_at": 2, "parts": [{"type": "text", "data": {"text": "On it"}}]},
            {"id": "m1", "role": "user", "session_id": "l", "created_at": 3, "message_type": "message",
                "parts": [{"type": "text", "data": {"text": "\n  Fix the ferry timetable \nthen its docs"}}]}
        ]))
        .unwrap();
        assert_eq!(brief(&messages), "Fix the ferry timetable", "message.list_user lists newest first");
        assert_eq!(brief(&messages[..1]), "Carry on");
        assert_eq!(brief(&messages[1..3]), "", "a notice or a reply isn't a brief");
        assert_eq!(brief(&[]), "");
    }

    #[test]
    fn a_brief_whose_first_message_shares_its_time_with_the_next_is_none() {
        let messages: Vec<Message> = serde_json::from_value(json!([
            {"id": "m3", "role": "user", "session_id": "l", "created_at": 9, "parts": [{"type": "text", "data": {"text": "Later"}}]},
            {"id": "m2", "role": "user", "session_id": "l", "created_at": 7, "parts": [{"type": "text", "data": {"text": "Carry on"}}]},
            {"id": "m1", "role": "user", "session_id": "l", "created_at": 7, "parts": [{"type": "text", "data": {"text": "Fix the ferry timetable"}}]},
            {"id": "m0", "role": "user", "session_id": "l", "created_at": 7, "message_type": "job_event",
                "parts": [{"type": "text", "data": {"text": "A notice"}}]}
        ]))
        .unwrap();
        assert_eq!(brief(&messages), "", "the list's order doesn't say which came first");
        assert_eq!(brief(&messages[1..]), "", "in either order");
        let mut swapped = messages.clone();
        swapped.swap(1, 2);
        assert_eq!(brief(&swapped), "");
        assert_eq!(
            brief(&[messages[0].clone(), messages[2].clone(), messages[3].clone()]),
            "Fix the ferry timetable",
            "a notice at the same time isn't a brief"
        );
    }

    #[test]
    fn the_cap_is_message_list_users_limit() {
        let path = concat!(env!("CARGO_MANIFEST_DIR"), "/../internal/db/sql/messages.sql");
        let sql = std::fs::read_to_string(path).unwrap();
        let query = &sql[sql.find("-- name: ListUserMessagesBySession ").expect("the query message.list_user reads")..];
        let query = &query[..query.find(';').unwrap()];
        let limit = query.rsplit_once("LIMIT ").map(|(_, n)| n.trim()).expect("a LIMIT");
        assert_eq!(limit.parse::<usize>().unwrap(), LIST_USER_CAP, "{path} changed message.list_user's LIMIT; update LIST_USER_CAP");
    }

    #[test]
    fn a_full_page_of_messages_has_no_brief_since_the_first_may_be_past_it() {
        let page = |n: usize| -> Vec<Message> {
            let list: Vec<_> = (0..n)
                .map(|i| {
                    json!({"id": format!("m{i}"), "role": "user", "session_id": "l", "created_at": n - i,
                    "parts": [{"type": "text", "data": {"text": format!("Step {i}")}}]})
                })
                .collect();
            serde_json::from_value(json!(list)).unwrap()
        };
        assert_eq!(brief(&page(LIST_USER_CAP - 1)), format!("Step {}", LIST_USER_CAP - 2));
        assert_eq!(brief(&page(LIST_USER_CAP)), "");
        assert_eq!(brief(&page(LIST_USER_CAP + 1)), "");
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
        assert_eq!((slim.calls[0].label.verb.as_str(), slim.calls[0].label.object.as_str(), slim.calls[0].at), ("Run", "ls", 5000));
    }

    #[test]
    fn the_worker_forwards_only_what_the_sheet_shows() {
        let mut snapshots = 0;
        let appended = event("message.append", json!({"message_id": "m", "part": 0, "offset": 0, "text": "tok"}));
        assert_eq!(
            news("l", appended, &mut snapshots),
            Some(SessionNews::Append(PartAppend { message_id: "m".into(), part: 0, offset: 0, text: "tok".into() })),
            "the timeline streams text"
        );
        let chiefs = event("message.created", json!({"id": "c1", "session_id": "chief", "parts": []}));
        assert_eq!(news("l", chiefs, &mut snapshots), None);
        let leads = event("message.updated", json!({"id": "m1", "session_id": "l", "parts": [{"type": "text", "data": {"text": "Done"}}]}));
        assert!(
            matches!(news("l", leads, &mut snapshots), Some(SessionNews::Message(m, whole)) if m.id == "m1" && whole.parts == [Part::Text("Done".into())]),
            "the timeline takes the whole message"
        );
        let snapshot = || StreamMsg::Snapshot(serde_json::from_value(json!({"seq": "e1", "scopes": {}})).unwrap());
        assert_eq!(news("l", snapshot(), &mut snapshots), Some(SessionNews::Snapshot { calls: vec![], again: false }));
        assert_eq!(news("l", snapshot(), &mut snapshots), Some(SessionNews::Snapshot { calls: vec![], again: true }));
    }

    #[test]
    fn specialists_group_by_kind_with_what_each_concluded() {
        let mut t = sample();
        let shape: Vec<(String, usize, SpecState)> = t.specialists.iter().map(|r| (r.name(), r.calls.len(), r.state())).collect();
        assert_eq!(
            shape,
            [
                ("Explorer".to_string(), 1, SpecState::Done),
                ("Reviewer".to_string(), 2, SpecState::Done),
                ("Fixer".to_string(), 1, SpecState::Running)
            ]
        );
        assert_eq!(t.specialists[0].summary().to_string(), "Found 14 gates across 3 repos; 2 have no owner.");
        assert_eq!(t.specialists[1].calls[0].summary().to_string(), "Request changes · 2 important, 1 suggestion");
        assert_eq!(
            t.specialists[1].summary().to_string(),
            "Latest: Approve · no findings",
            "a resumed call keeps its kind and the latest wins"
        );
        assert_eq!(t.specialists[2].summary().to_string(), "Running: Write owners.yaml from the map");

        let mut snapshots = 1;
        let ended = json!({"call_id": "call-fix", "session_id": "sub-fix", "parent_id": "lead-gate", "state": "finished", "updated_at": 9});
        let applied = t.apply(news("lead-gate", event("subagent_call.changed", ended), &mut snapshots).unwrap());
        assert!(applied.visible);
        let finished = json!({"id": "m-fix-done", "role": "tool", "session_id": "lead-gate",
            "parts": [{"type": "tool_result", "data": {"tool_call_id": "call-fix", "name": "task", "content": "Wrote owners.yaml. Tests pass.\nmore"}}]});
        let applied = t.apply(news("lead-gate", event("message.created", finished), &mut snapshots).unwrap());
        assert!(applied.visible);
        assert_eq!(t.specialists[2].state(), SpecState::Done);
        assert_eq!(t.specialists[2].summary().to_string(), "Wrote owners.yaml.");
    }

    #[test]
    fn a_background_start_runs_until_its_call_ends() {
        let mut t = Transcript::new("l", "c");
        let call = SlimCall {
            id: "t1".into(),
            name: "task".into(),
            label: Label::default(),
            at: 1,
            finished: true,
            task: Some("reviewer".into()),
            resume: String::new(),
            description: "Review".into(),
        };
        let receipt = SlimResult { id: "t1".into(), receipt: true, subagent_id: Some("rev-1".into()), ..SlimResult::default() };
        t.apply(SessionNews::slim(SlimMessage { id: "m".into(), calls: vec![call], results: vec![receipt], reports: vec![], at: 0 }));
        let state = |state: &str| {
            SessionNews::Call(SubagentCall { call_id: "t1".into(), parent_id: "l".into(), state: state.into(), ..SubagentCall::default() })
        };
        t.apply(state("running"));
        assert_eq!(t.specialists[0].state(), SpecState::Running);
        t.apply(state("finished"));
        assert_eq!(t.specialists[0].summary().to_string(), "Finished");

        let notice = json!({"id": "n1", "role": "user", "session_id": "l", "message_type": "job_event",
            "parts": [{"type": "text", "data": {"text": "Background subagent results:\n- Subagent rev-1 (reviewer, \"Review\") completed:\n  ## Critical\n\n  - one\n"}}]});
        let mut snapshots = 1;
        let applied = t.apply(news("l", event("message.created", notice), &mut snapshots).unwrap());
        assert!(applied.visible);
        assert_eq!(t.specialists[0].summary().to_string(), "1 critical", "the notice's report is the call's outcome");
    }

    #[test]
    fn a_resumed_background_specialist_keeps_each_calls_report() {
        let mut t = Transcript::new("l", "c");
        let call = |id: &str, at: i64, kind: &str, resume: &str| SlimCall {
            id: id.into(),
            name: "task".into(),
            label: Label::default(),
            at,
            finished: true,
            task: Some(kind.into()),
            resume: resume.into(),
            description: String::new(),
        };
        let receipt = |id: &str| SlimResult { id: id.into(), receipt: true, subagent_id: Some("rev-1".into()), ..SlimResult::default() };
        let notice = |id: &str, at: i64, body: &str| {
            let report = readable::Report { handle: "rev-1".into(), state: "completed".into(), outcome: readable::outcome(body) };
            SessionNews::slim(SlimMessage { id: id.into(), calls: vec![], results: vec![], reports: vec![report], at })
        };
        let running = |id: &str, state: &str| {
            SessionNews::Call(SubagentCall {
                call_id: format!("m$${id}"),
                parent_id: "l".into(),
                state: state.into(),
                ..SubagentCall::default()
            })
        };
        let summaries = |t: &Transcript| t.specialists[0].calls.iter().map(|c| c.summary().to_string()).collect::<Vec<_>>();

        t.apply(SessionNews::slim(SlimMessage {
            id: "m1".into(),
            calls: vec![call("t1", 1_000, "reviewer", "")],
            results: vec![receipt("t1")],
            reports: vec![],
            at: 1_000,
        }));
        t.apply(notice("n1", 5_000, "## Critical\n\n- one"));
        t.apply(SessionNews::slim(SlimMessage {
            id: "m2".into(),
            calls: vec![call("t2", 6_000, "", "rev-1")],
            results: vec![receipt("t2")],
            reports: vec![],
            at: 6_000,
        }));
        t.apply(running("t2", "running"));
        assert_eq!(summaries(&t), ["1 critical", "Running"], "the resumed call doesn't reuse the earlier report");
        assert_eq!(t.specialists[0].state(), SpecState::Running);

        let queued = SlimResult { id: "t3".into(), queued: true, subagent_id: Some("rev-1".into()), ..SlimResult::default() };
        t.apply(SessionNews::slim(SlimMessage {
            id: "m3".into(),
            calls: vec![call("t3", 7_000, "", "rev-1")],
            results: vec![queued],
            reports: vec![],
            at: 7_000,
        }));
        assert_eq!(summaries(&t), ["1 critical", "Running"], "a message queued for it is no call of its own");
        assert_eq!(t.steps.iter().map(Step::count).sum::<usize>(), 3, "but stays in the trace");

        t.apply(notice("n2", 9_000, "Verdict: APPROVE"));
        t.apply(running("t2", "completed"));
        assert_eq!(summaries(&t), ["1 critical", "Approve"], "nor does its report overwrite the earlier one");
        t.apply(notice("n1", 5_000, "## Critical\n\n- one"));
        assert_eq!(t.specialists[0].summary().to_string(), "Latest: Approve", "a notice read again counts once");
    }

    #[test]
    fn a_refused_resume_is_no_call_of_its_own() {
        let mut t = sample();
        let before: Vec<usize> = t.specialists.iter().map(|s| s.calls.len()).collect();
        let steps = t.steps.iter().map(Step::count).sum::<usize>();
        let mut snapshots = 1;
        let resume = json!({"id": "m-resume", "role": "assistant", "session_id": "lead-gate", "parts": [{"type": "tool_call", "data": {
            "id": "call-resume", "name": "task", "input": "{\"resume\":\"fixer-1\",\"prompt\":\"Also x\"}", "finished": true}}]});
        t.apply(news("lead-gate", event("message.created", resume), &mut snapshots).unwrap());
        let refused = json!({"id": "m-refused", "role": "tool", "session_id": "lead-gate", "parts": [{"type": "tool_result", "data": {
            "tool_call_id": "call-resume", "name": "task", "is_error": true,
            "content": "Subagent fixer-1 is finishing; resume it after its result arrives.\n\nsubagent_id: fixer-1"}}]});
        t.apply(news("lead-gate", event("message.created", refused), &mut snapshots).unwrap());
        assert_eq!(t.specialists.iter().map(|s| s.calls.len()).collect::<Vec<_>>(), before);
        assert_eq!(t.steps.iter().map(Step::count).sum::<usize>(), steps + 1, "but stays in the trace");
    }

    #[test]
    fn a_foreground_call_with_no_result_runs_while_the_lead_does() {
        let mut t = Transcript::new("l", "c");
        let call = |id: &str, name: &str, task: Option<&str>| SlimCall {
            id: id.into(),
            name: name.into(),
            label: Label::default(),
            at: 1,
            finished: true,
            task: task.map(Into::into),
            resume: String::new(),
            description: String::new(),
        };
        let lead = |state: &str, at: i64| {
            SessionNews::Call(SubagentCall { session_id: "l".into(), state: state.into(), updated_at: at, ..SubagentCall::default() })
        };
        t.apply(SessionNews::slim(SlimMessage {
            id: "m1".into(),
            calls: vec![call("b1", "bash", None), call("t1", "task", Some("explorer"))],
            results: vec![SlimResult { id: "b1".into(), ..SlimResult::default() }],
            reports: vec![],
            at: 0,
        }));
        assert_eq!(t.specialists[0].state(), SpecState::Idle, "not while the lead isn't running");
        assert!(t.apply(lead("running", 1)).visible);
        assert_eq!(t.specialists[0].state(), SpecState::Running);
        t.apply(SessionNews::slim(SlimMessage {
            id: "m2".into(),
            calls: vec![call("b2", "bash", None)],
            results: vec![SlimResult { id: "b2".into(), ..SlimResult::default() }],
            reports: vec![],
            at: 0,
        }));
        assert_eq!(t.specialists[0].state(), SpecState::Idle, "a later call's result means it stopped");
    }

    #[test]
    fn a_running_call_matches_its_task_call_by_the_tool_call_part_of_its_id() {
        let mut t = sample();
        let mut snapshots = 1;
        let ended =
            json!({"call_id": "m9$$call-fix", "session_id": "sub-fix", "parent_id": "lead-gate", "state": "finished", "updated_at": 9});
        t.apply(news("lead-gate", event("subagent_call.changed", ended), &mut snapshots).unwrap());
        let finished = json!({"id": "m-fix-done", "role": "tool", "session_id": "lead-gate",
            "parts": [{"type": "tool_result", "data": {"tool_call_id": "call-fix", "name": "task", "content": "Started subagent fixer-1 in the background.\n\nsubagent_id: fixer-1"}}]});
        t.apply(news("lead-gate", event("message.created", finished), &mut snapshots).unwrap());
        assert_eq!(t.specialists[2].state(), SpecState::Done);
        let running =
            json!({"call_id": "m9$$call-fix", "session_id": "sub-fix", "parent_id": "lead-gate", "state": "running", "updated_at": 10});
        let applied = t.apply(news("lead-gate", event("subagent_call.changed", running), &mut snapshots).unwrap());
        assert!(applied.visible);
        assert_eq!(t.specialists[2].state(), SpecState::Running);
    }

    #[test]
    fn a_specialists_latest_outcome_is_the_call_that_ended_last() {
        let mut t = Transcript::new("l", "c");
        let call = |id: &str, at: i64| SlimCall {
            id: id.into(),
            name: "task".into(),
            label: Label::default(),
            at,
            finished: true,
            task: Some("reviewer".into()),
            resume: String::new(),
            description: String::new(),
        };
        let result = |id: &str, verdict: &str, finished_at: i64| SlimResult {
            id: id.into(),
            outcome: Some(readable::Outcome { verdict: verdict.into(), detail: String::new() }),
            finished_at,
            ..SlimResult::default()
        };
        t.apply(SessionNews::slim(SlimMessage {
            id: "m".into(),
            calls: vec![call("r1", 1_000), call("r2", 2_000)],
            results: vec![result("r1", "Request changes", 9_000), result("r2", "Approve", 5_000)],
            reports: vec![],
            at: 0,
        }));
        assert_eq!(t.specialists[0].summary().to_string(), "Latest: Request changes");
    }

    #[test]
    fn a_specialist_whose_latest_call_stopped_keeps_the_last_outcome() {
        let call = |state: SpecState, outcome: Option<(&str, &str)>| SpecCall {
            at: 0,
            ended_at: 0,
            description: String::new(),
            state,
            outcome: outcome.map(|(verdict, detail)| readable::Outcome { verdict: verdict.into(), detail: detail.into() }),
        };
        let specialist = Specialist {
            kind: "reviewer".into(),
            calls: vec![call(SpecState::Done, Some(("Approve", "no findings"))), call(SpecState::Idle, None)],
        };
        assert_eq!(
            (specialist.state(), specialist.summary().to_string().as_str()),
            (SpecState::Idle, "Last report: Approve · no findings")
        );
        let summary = specialist.summary();
        assert_eq!((summary.prefix, summary.verdict.as_str(), summary.detail.as_str()), ("Last report: ", "Approve", "no findings"));
        let failed = Specialist { calls: vec![call(SpecState::Failed, Some(("", "provider error")))], ..specialist.clone() };
        assert_eq!(failed.summary().to_string(), "Failed: provider error");
        let said_so = Specialist { calls: vec![call(SpecState::Failed, Some(("", "Failed to build.")))], ..specialist.clone() };
        assert_eq!(said_so.summary().to_string(), "Failed to build.");
        let latest =
            Specialist { calls: vec![call(SpecState::Done, None), call(SpecState::Failed, Some(("", "provider error")))], ..specialist };
        assert_eq!(latest.summary().to_string(), "Latest: Failed: provider error");
    }

    #[test]
    fn the_trace_reads_as_steps_with_lookups_folded_and_failures_marked() {
        let t = sample();
        let shape: Vec<(&str, String, bool)> = t.steps.iter().map(|s| (s.source.as_str(), s.text(), s.failed)).collect();
        assert_eq!(
            shape,
            [
                ("lead", "Find **/CODEOWNERS".to_string(), false),
                ("Explorer", "Find every gate config and its owner".to_string(), false),
                ("lead", "Read gates/registry.go and gates/owners.go".to_string(), false),
                ("lead", "Run the owner tests".to_string(), true),
                ("Reviewer", "Review the owners map".to_string(), false),
                ("lead", "Run the gate tests".to_string(), false),
                ("Reviewer", "Recheck the owners map".to_string(), false),
                ("Fixer", "Write owners.yaml from the map".to_string(), false),
            ]
        );
        assert!(
            t.steps[3]
                .detail()
                .starts_with("cd \"/Users/brodie/Library/Application Support/wtp/worktrees/tally/feat/gate-owners\" && go test")
        );
        assert_eq!(t.steps[2].detail().lines().count(), 2, "each folded read keeps its full path");
        let long = Step { details: vec!["x\n".repeat(30)], ..t.steps[0].clone() };
        assert_eq!(long.detail().lines().count(), DETAIL_LINES + 1, "a long input is cut with an ellipsis line");
    }

    #[test]
    fn repeats_of_a_step_fold_into_one_line_with_a_count() {
        let mut t = Transcript::new("l", "c");
        for n in 0..3 {
            let call = SlimCall {
                id: format!("c{n}"),
                name: "bash".into(),
                label: Label { verb: "Wait for CI".into(), object: String::new(), detail: "gh pr checks 7".into() },
                at: n,
                finished: true,
                task: None,
                resume: String::new(),
                description: "Wait for CI".into(),
            };
            t.apply(SessionNews::slim(SlimMessage { id: format!("m{n}"), calls: vec![call], results: vec![], reports: vec![], at: 0 }));
        }
        assert_eq!(t.steps.len(), 1);
        assert!(t.steps[0].repeats());
        assert_eq!(
            (t.steps[0].text(), t.steps[0].count(), t.steps[0].detail()),
            ("Wait for CI".to_string(), 3, "gh pr checks 7".to_string())
        );

        let mut t = Transcript::new("l", "c");
        for (n, command) in ["cargo test", "go test ./..."].into_iter().enumerate() {
            let call = SlimCall {
                id: format!("r{n}"),
                name: "bash".into(),
                label: Label { verb: "Run tests".into(), object: String::new(), detail: command.into() },
                at: n as i64,
                finished: true,
                task: None,
                resume: String::new(),
                description: "Run tests".into(),
            };
            t.apply(SessionNews::slim(SlimMessage { id: format!("r{n}"), calls: vec![call], results: vec![], reports: vec![], at: 0 }));
        }
        assert_eq!(t.steps.len(), 2, "one description over different commands stays two lines");
    }

    #[test]
    fn a_transcript_keeps_only_the_last_calls() {
        let mut t = Transcript::new("l", "c");
        let call = |n: usize| SlimCall {
            id: format!("c{n}"),
            name: "bash".into(),
            label: Label { verb: format!("Step {n}"), ..Label::default() },
            at: n as i64,
            finished: true,
            task: None,
            resume: String::new(),
            description: String::new(),
        };
        for n in 0..(MAX_CALLS + 50) {
            t.apply(SessionNews::slim(SlimMessage { id: format!("m{n}"), calls: vec![call(n)], results: vec![], reports: vec![], at: 0 }));
        }
        assert_eq!(t.steps.len(), MAX_CALLS);
        assert_eq!(t.steps.last().unwrap().text(), format!("Step {}", MAX_CALLS + 49));
        let mut t = Transcript::new("l", "c");
        let task = SlimCall { task: Some("reviewer".into()), ..call(0) };
        t.apply(SessionNews::slim(SlimMessage { id: "first".into(), calls: vec![task], results: vec![], reports: vec![], at: 0 }));
        for n in 1..(MAX_CALLS + 5) {
            t.apply(SessionNews::slim(SlimMessage { id: format!("m{n}"), calls: vec![call(n)], results: vec![], reports: vec![], at: 0 }));
        }
        assert_eq!(t.specialists.len(), 1, "a task call past the window still counts");
        let relisted: Vec<SlimMessage> = std::iter::once(SlimMessage {
            id: "first".into(),
            calls: vec![SlimCall { task: Some("reviewer".into()), ..call(0) }],
            results: vec![],
            reports: vec![],
            at: 0,
        })
        .chain((1..(MAX_CALLS + 5)).map(|n| SlimMessage {
            id: format!("m{n}"),
            calls: vec![call(n)],
            results: vec![],
            reports: vec![],
            at: 0,
        }))
        .collect();
        t.set_messages(relisted);
        assert_eq!(t.specialists[0].calls.len(), 1, "reading the messages again doesn't count it twice");
        assert_eq!(t.steps.len(), MAX_CALLS);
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
        assert_eq!(t.scope(), "session:l");
    }
}
