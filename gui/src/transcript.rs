//! One lead's session as its sheet shows it: the messages `message.list` returned and the
//! session scope's events keep current, the task calls it made, and its own call in its chief's
//! scope (whose `pending_steers` tell when a steer reached it). Only the selected lead's session
//! is held, so this stays bounded.

use std::collections::BTreeMap;

use serde_json::Value;

use crate::api::{Message, Part, SubagentCall, ToolCall, ToolResult};
use crate::wire::StreamMsg;

/// How many tool calls the trace shows.
pub const TRACE_LEN: usize = 8;

#[derive(Clone, Debug, Default)]
pub struct Transcript {
    pub lead: String,
    pub chief: String,
    order: Vec<String>,
    messages: BTreeMap<String, Message>,
    /// The lead's task calls, by call ID.
    calls: BTreeMap<String, SubagentCall>,
    /// The lead's own call, as its chief's scope carries it.
    pub lead_call: Option<SubagentCall>,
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

    /// Takes `message.list`'s messages, in their order, keeping any the stream brought that the
    /// list doesn't have.
    pub fn set_messages(&mut self, list: Vec<Message>) {
        let mut order: Vec<String> = list.iter().map(|m| m.id.clone()).collect();
        order.extend(self.order.iter().filter(|id| !order.contains(id)).cloned().collect::<Vec<_>>());
        for message in list {
            self.messages.insert(message.id.clone(), message);
        }
        self.order = order;
    }

    fn put_message(&mut self, message: Message) {
        if message.session_id != self.lead {
            return;
        }
        if !self.messages.contains_key(&message.id) {
            self.order.push(message.id.clone());
        }
        self.messages.insert(message.id.clone(), message);
    }

    /// Applies news from the session stream; returns the lead's own call when it changed.
    pub fn apply(&mut self, msg: &StreamMsg) -> Option<SubagentCall> {
        match msg {
            StreamMsg::Snapshot(snapshot) => {
                let mut changed = None;
                for scope in snapshot.scopes.values() {
                    for call in &scope.subagent_calls {
                        changed = self.put_call(call.clone()).or(changed);
                    }
                }
                changed
            }
            StreamMsg::Event(event) => match event.kind.as_str() {
                "message.created" | "message.updated" => {
                    if let Ok(message) = serde_json::from_value::<Message>(event.data.clone()) {
                        self.put_message(message);
                    }
                    None
                }
                "message.deleted" => {
                    if let Some(id) = event.data.get("id").and_then(Value::as_str) {
                        self.messages.remove(id);
                        self.order.retain(|held| held != id);
                    }
                    None
                }
                "subagent_call.changed" => {
                    serde_json::from_value::<SubagentCall>(event.data.clone()).ok().and_then(|call| self.put_call(call))
                }
                _ => None,
            },
            _ => None,
        }
    }

    fn put_call(&mut self, call: SubagentCall) -> Option<SubagentCall> {
        if call.session_id == self.lead {
            if self.lead_call.as_ref().is_some_and(|held| held.updated_at > call.updated_at) {
                return None;
            }
            self.lead_call = Some(call.clone());
            return Some(call);
        }
        if call.parent_id == self.lead {
            self.calls.insert(call.call_id.clone(), call);
        }
        None
    }

    fn tool_calls(&self) -> Vec<(i64, &ToolCall)> {
        self.order
            .iter()
            .filter_map(|id| self.messages.get(id))
            .flat_map(|m| {
                m.parts.iter().filter_map(move |part| match part {
                    Part::ToolCall(call) => Some((if call.started_at > 0 { call.started_at } else { m.created_at * 1000 }, call)),
                    _ => None,
                })
            })
            .collect()
    }

    fn results(&self) -> BTreeMap<&str, &ToolResult> {
        self.messages
            .values()
            .flat_map(|m| m.parts.iter())
            .filter_map(|part| if let Part::ToolResult(r) = part { Some((r.tool_call_id.as_str(), r)) } else { None })
            .collect()
    }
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

fn is_task(call: &ToolCall) -> bool {
    call.name == "task" || call.name == "agent"
}

/// A specialist's name: its subagent type, else what the task call said it was for.
fn specialist_name(call: &ToolCall) -> String {
    let input = input(call);
    let name = field(&input, &["subagent_type", "handle", "description"]);
    if name.is_empty() { "task".to_string() } else { name }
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

pub fn specialists(t: &Transcript) -> Vec<Specialist> {
    let results = t.results();
    t.tool_calls()
        .into_iter()
        .filter(|(_, call)| is_task(call))
        .map(|(_, call)| {
            let description = field(&input(call), &["description", "prompt"]);
            let running = t.calls.get(&call.id).is_some_and(|c| c.state == "running");
            let (state, step) = match results.get(call.id.as_str()) {
                Some(result) => (SpecState::Done, format!("Finished: {}", clip(&first_line(&result.content), 90))),
                None if running || !call.finished => (SpecState::Running, format!("Running: {}", clip(&first_line(&description), 90))),
                None => (SpecState::Idle, format!("Idle · {}", clip(&first_line(&description), 90))),
            };
            Specialist { name: specialist_name(call), state, step }
        })
        .collect()
}

/// One trace line: when the tool call started, who made it (`lead`, or the specialist a task
/// call ran) and the tool with a short summary of its input.
#[derive(Clone, Debug, PartialEq)]
pub struct Step {
    pub at: i64,
    pub source: String,
    pub text: String,
}

/// What a tool call did, in a few words: the bash command, the file it touched, the pattern.
fn summary(call: &ToolCall) -> String {
    let input = input(call);
    let detail = match call.name.as_str() {
        "bash" => field(&input, &["command"]),
        "view" | "read" | "edit" | "multiedit" | "write" => field(&input, &["file_path", "path"]),
        "grep" | "glob" => field(&input, &["pattern"]),
        "fetch" | "agentic_fetch" | "download" => field(&input, &["url"]),
        "task" | "agent" => field(&input, &["description", "prompt"]),
        _ => input.values().find_map(Value::as_str).unwrap_or_default().to_string(),
    };
    let detail = first_line(&detail);
    if detail.is_empty() { call.name.clone() } else { clip(&format!("{} {detail}", call.name), 96) }
}

/// The last [`TRACE_LEN`] tool calls, oldest first, and how many there are in all.
pub fn trace(t: &Transcript) -> (Vec<Step>, usize) {
    let calls = t.tool_calls();
    let total = calls.len();
    let steps = calls
        .into_iter()
        .skip(total.saturating_sub(TRACE_LEN))
        .map(|(at, call)| Step { at, source: if is_task(call) { specialist_name(call) } else { "lead".to_string() }, text: summary(call) })
        .collect();
    (steps, total)
}

/// A steer Brodie sent a running lead: queued once the server took it, delivered once it no
/// longer waits in the lead call's `pending_steers`.
#[derive(Clone, Debug, PartialEq)]
pub struct Receipt {
    pub lead: String,
    pub text: String,
    /// When the server took it, Unix ms.
    pub at: i64,
    pub delivered: bool,
}

/// Marks delivered every queued steer for `call`'s lead that a copy of the call published after
/// it was queued no longer holds, or that the call ended with.
pub fn deliver(receipts: &mut [Receipt], call: &SubagentCall) {
    for receipt in receipts.iter_mut().filter(|r| r.lead == call.session_id && !r.delivered) {
        let waiting = call.state == "running" && call.pending_steers.iter().any(|steer| steer.text == receipt.text);
        if call.updated_at > receipt.at && !waiting {
            receipt.delivered = true;
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::api::{Event, PendingSteer};
    use serde_json::json;

    fn sample() -> Transcript {
        let mut t = Transcript::new("lead-gate", "chief-topics");
        let list: crate::api::Messages = serde_json::from_value(crate::fixture::gate_messages()).unwrap();
        t.set_messages(list.messages);
        t
    }

    #[test]
    fn parts_decode_from_the_wire_shape() {
        let message: Message = serde_json::from_value(json!({
            "id": "m", "role": "assistant", "session_id": "l", "created_at": 5,
            "parts": [{"type": "text", "data": {"text": "hi"}}, {"type": "reasoning", "data": {"thinking": "x"}},
                {"type": "tool_call", "data": {"id": "c", "name": "bash", "input": "{\"command\":\"ls\"}", "finished": true}}]
        }))
        .unwrap();
        assert_eq!(message.parts[0], Part::Text("hi".into()));
        assert_eq!(message.parts[1], Part::Other);
        assert!(matches!(&message.parts[2], Part::ToolCall(call) if call.name == "bash"));
    }

    #[test]
    fn specialists_come_from_task_calls_with_their_state() {
        let mut t = sample();
        let shape: Vec<(String, SpecState)> = specialists(&t).into_iter().map(|s| (s.name, s.state)).collect();
        assert_eq!(shape, [("explorer".to_string(), SpecState::Done), ("fixer".to_string(), SpecState::Running)]);
        assert!(specialists(&t)[0].step.starts_with("Finished: Found 14 gates"));

        let ended = Event {
            kind: "subagent_call.changed".into(),
            data: json!({"call_id": "call-fix", "session_id": "sub-fix", "parent_id": "lead-gate", "state": "finished", "updated_at": 9}),
            ..Event::default()
        };
        t.apply(&StreamMsg::Event(ended));
        let finished = Event {
            kind: "message.created".into(),
            data: json!({"id": "m-fix-done", "role": "tool", "session_id": "lead-gate",
                "parts": [{"type": "tool_result", "data": {"tool_call_id": "call-fix", "name": "task", "content": "Wrote owners.yaml"}}]}),
            ..Event::default()
        };
        t.apply(&StreamMsg::Event(finished));
        assert_eq!(specialists(&t)[1].state, SpecState::Done);
        assert_eq!(trace(&t).1, 5, "a result adds no trace line");
    }

    #[test]
    fn the_trace_is_the_last_tool_calls_with_their_source() {
        let t = sample();
        let (steps, total) = trace(&t);
        assert_eq!(total, 5);
        let shape: Vec<(&str, &str)> = steps.iter().map(|s| (s.source.as_str(), s.text.as_str())).collect();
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
        assert!(steps.windows(2).all(|w| w[0].at <= w[1].at));
    }

    #[test]
    fn a_receipt_is_delivered_once_the_steer_leaves_pending() {
        let mut receipts = vec![Receipt { lead: "l".into(), text: "Skip vendored".into(), at: 100, delivered: false }];
        let call = |at: i64, pending: &[&str]| SubagentCall {
            session_id: "l".into(),
            state: "running".into(),
            updated_at: at,
            pending_steers: pending.iter().map(|text| PendingSteer { text: text.to_string(), ..PendingSteer::default() }).collect(),
            ..SubagentCall::default()
        };
        deliver(&mut receipts, &call(50, &[]));
        assert!(!receipts[0].delivered, "a copy from before it was queued says nothing");
        deliver(&mut receipts, &call(150, &["Skip vendored"]));
        assert!(!receipts[0].delivered, "still pending");
        deliver(&mut receipts, &call(250, &[]));
        assert!(receipts[0].delivered);
    }

    #[test]
    fn the_lead_call_comes_from_the_chiefs_scope_and_the_newest_copy_wins() {
        let mut t = Transcript::new("l", "c");
        let event = |at: i64| {
            StreamMsg::Event(Event {
                kind: "subagent_call.changed".into(),
                data: json!({"call_id": "x", "session_id": "l", "parent_id": "c", "state": "running", "updated_at": at}),
                ..Event::default()
            })
        };
        assert!(t.apply(&event(10)).is_some());
        assert!(t.apply(&event(5)).is_none());
        assert_eq!(t.lead_call.as_ref().unwrap().updated_at, 10);
        assert_eq!(t.scopes(), "session:l,session:c");
    }
}
