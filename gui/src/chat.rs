//! The chief's conversation as its pane shows it: Brodie's own prompts and the chief's replies,
//! nothing else (no tool calls, notices the harness put in front of the model, injections or
//! markers). The chief stream's thread decodes and filters (see [`chief_news`]); the UI thread
//! keeps the last [`MAX_LINES`], applies streamed text by offset, and tracks whether the chief
//! is busy and which prompts wait in its queue.

use std::collections::VecDeque;

use serde_json::Value;

use crate::api::{Message, Part, PartAppend, Queue, SessionBusy, SubagentCall};
use crate::wire::StreamMsg;

/// How many messages the pane keeps.
pub const MAX_LINES: usize = 200;
/// Seconds between repaints while the chief's reply streams in.
pub const STREAM_FRAME: f64 = 1.0 / 30.0;

/// One message in the pane. A reply's text is kept per part, so streamed text lands by offset;
/// `quote` is the line a discussed item put above Brodie's prompt.
#[derive(Clone, Debug, PartialEq)]
pub struct Line {
    pub id: String,
    pub you: bool,
    pub parts: Vec<(usize, String)>,
    pub quote: Option<String>,
    /// Unix ms.
    pub at: i64,
    /// Shown before the server has it: replaced when its `message.created` arrives.
    pub pending: bool,
}

impl Line {
    pub fn text(&self) -> String {
        self.parts.iter().map(|(_, text)| text.trim()).filter(|text| !text.is_empty()).collect::<Vec<_>>().join("\n\n")
    }
}

/// The prefix a discussed item puts on a prompt: `About @handle (kind): snippet`, then a blank
/// line.
pub const ABOUT: &str = "About ";

/// Splits a prompt about an item into its quote and its text: the GUI's own
/// `About @handle (kind): snippet` then a blank line, or the server's forward of a message
/// about a lead, `About handle: text` (its handle shown as `@handle`).
pub fn split_quote(text: &str) -> (Option<String>, String) {
    let Some(rest) = text.strip_prefix(ABOUT) else { return (None, text.to_string()) };
    if let Some((quote, body)) = rest.split_once("\n\n")
        && quote.starts_with('@')
    {
        return (Some(quote.to_string()), body.to_string());
    }
    if let Some((handle, body)) = rest.split_once(": ")
        && !handle.is_empty()
        && !handle.contains(char::is_whitespace)
    {
        return (Some(format!("@{}", handle.trim_start_matches('@'))), body.to_string());
    }
    (None, text.to_string())
}

/// A prompt a workflow sent rather than Brodie typing it, as the TUI's history skips it: a
/// whole `<workflow_turn command="…">` element.
fn workflow_turn(text: &str) -> bool {
    let text = text.trim();
    text.starts_with("<workflow_turn command=\"") && text.ends_with("</workflow_turn>")
}

/// A message as the pane keeps it, or none when the pane doesn't show it: a user message that
/// isn't an ordinary prompt (a notice, an injection), a tool result, or anything without text.
/// An assistant message is kept even while empty, so its streamed text has somewhere to land.
pub fn line(message: &Message) -> Option<Line> {
    let ordinary = message.message_type.is_empty() || message.message_type == "message";
    let you = match message.role.as_str() {
        "user" if ordinary => true,
        "assistant" if ordinary => false,
        _ => return None,
    };
    let parts: Vec<(usize, String)> = message
        .parts
        .iter()
        .enumerate()
        .filter_map(|(at, part)| if let Part::Text(text) = part { Some((at, text.clone())) } else { None })
        .collect();
    let at = if message.created_at > 0 { message.created_at * 1000 } else { 0 };
    let mut line = Line { id: message.id.clone(), you, parts, quote: None, at, pending: false };
    if you {
        let text = line.text();
        if text.is_empty() || workflow_turn(&text) {
            return None;
        }
        let (quote, body) = split_quote(&text);
        line.quote = quote;
        line.parts = vec![(0, body)];
    }
    Some(line)
}

/// What the chief's session stream says, decoded on its thread.
#[derive(Clone, Debug, PartialEq)]
pub enum ChiefNews {
    /// A snapshot of the chief's scope: its lead calls, busy state and queue. `again` when it
    /// isn't the stream's first (a resync), so the messages are read again.
    Snapshot {
        calls: Vec<SubagentCall>,
        busy: Option<bool>,
        queue: Option<Vec<String>>,
        leaf: Option<String>,
        again: bool,
    },
    Line(Line),
    /// A message of the chief's the pane doesn't show: its ID still says which branch is held.
    Hidden(String),
    /// The chief session's leaf moved (`session.updated`, or a snapshot's session).
    Leaf(String),
    Deleted(String),
    Append(PartAppend),
    Busy(bool),
    Queue(Vec<String>),
    /// A lead's call, as its chief's scope carries it: steer receipts read its `pending_steers`.
    Call(SubagentCall),
}

fn queue_texts(queue: Queue) -> Vec<String> {
    queue.items.into_iter().map(|item| item.input.text).collect()
}

/// Filters and decodes one message from the chief's stream for `chief`.
pub fn chief_news(chief: &str, msg: StreamMsg, snapshots: &mut usize) -> Option<ChiefNews> {
    match msg {
        StreamMsg::Snapshot(snapshot) => {
            *snapshots += 1;
            let mut calls = Vec::new();
            let (mut busy, mut queue, mut leaf) = (None, None, None);
            for scope in snapshot.scopes.into_values() {
                calls.extend(scope.subagent_calls);
                leaf = scope.session.filter(|s| s.id == chief && !s.leaf_message_id.is_empty()).map(|s| s.leaf_message_id).or(leaf);
                busy = scope.busy_state.filter(|b| b.session_id == chief || b.session_id.is_empty()).map(|b| b.busy).or(busy);
                queue = scope.queue.map(queue_texts).or(queue);
            }
            Some(ChiefNews::Snapshot { calls, busy, queue, leaf, again: *snapshots > 1 })
        }
        StreamMsg::Event(event) => {
            let data = event.data;
            match event.kind.as_str() {
                "message.created" | "message.updated" => {
                    let message: Message = serde_json::from_value(data).ok()?;
                    if message.session_id != chief {
                        return None;
                    }
                    Some(line(&message).map_or_else(|| ChiefNews::Hidden(message.id.clone()), ChiefNews::Line))
                }
                "session.updated" => {
                    let session: crate::api::SessionRef = serde_json::from_value(data).ok()?;
                    (session.id == chief && !session.leaf_message_id.is_empty()).then_some(ChiefNews::Leaf(session.leaf_message_id))
                }
                "message.deleted" => data.get("id").and_then(Value::as_str).map(|id| ChiefNews::Deleted(id.to_string())),
                "message.append" => serde_json::from_value(data).ok().map(ChiefNews::Append),
                "session.busy" => {
                    let busy: SessionBusy = serde_json::from_value(data).ok()?;
                    (busy.session_id == chief).then_some(ChiefNews::Busy(busy.busy))
                }
                "queue.changed" => {
                    let queue: Queue = serde_json::from_value(data).ok()?;
                    (queue.session_id == chief || queue.session_id.is_empty()).then(|| ChiefNews::Queue(queue_texts(queue)))
                }
                "subagent_call.changed" => serde_json::from_value(data).ok().map(ChiefNews::Call),
                _ => None,
            }
        }
        _ => None,
    }
}

/// A prompt sent while the chief was working, waiting in its queue.
#[derive(Clone, Debug, PartialEq)]
pub struct Queued {
    pub text: String,
    /// A copy of the queue has listed it.
    pub seen: bool,
}

/// How many message IDs a chat remembers seeing, shown or not.
const KNOWN: usize = 1_000;

#[derive(Clone, Debug, Default)]
pub struct Chat {
    pub chief: String,
    pub lines: VecDeque<Line>,
    pub busy: bool,
    pub queued: Vec<Queued>,
    /// The chief session's leaf, as the stream last said.
    pub leaf: Option<String>,
    /// Every message ID seen on the held branch, shown or not, newest last.
    known: VecDeque<String>,
    next_local: u64,
}

impl Chat {
    pub fn new(chief: &str) -> Chat {
        Chat { chief: chief.to_string(), ..Chat::default() }
    }

    /// The chief's reply is arriving: the newest line is its and has text.
    pub fn streaming(&self) -> bool {
        self.lines.back().is_some_and(|line| !line.you && !line.text().is_empty())
    }

    /// The `.think` dots show while the chief works and nothing streams.
    pub fn thinking(&self) -> bool {
        self.busy && !self.streaming()
    }

    /// Takes the branch's messages (`ids` every message on it, shown or not), keeping any line
    /// the stream brought since and pending prompts the list doesn't already hold.
    pub fn set_lines(&mut self, list: Vec<Line>, ids: Vec<String>) {
        let extra: Vec<Line> = self
            .lines
            .drain(..)
            .filter(|held| {
                if held.pending { !list.iter().any(|l| l.you && l.text() == held.text()) } else { !list.iter().any(|l| l.id == held.id) }
            })
            .collect();
        self.lines = list.into_iter().collect();
        self.known = ids.into_iter().collect();
        for line in extra {
            self.put(line);
        }
        self.trim();
    }

    fn know(&mut self, id: &str) {
        if !self.known.iter().any(|held| held == id) {
            self.known.push_back(id.to_string());
            while self.known.len() > KNOWN {
                self.known.pop_front();
            }
        }
    }

    /// Whether the branch held includes the message `id`.
    pub fn holds(&self, id: &str) -> bool {
        self.known.iter().any(|held| held == id) || self.lines.iter().any(|line| line.id == id)
    }

    /// Shows a prompt at once; its `message.created` replaces it. Returns its local ID.
    pub fn push_pending(&mut self, text: &str, quote: Option<String>, at: i64) -> String {
        self.next_local += 1;
        let id = format!("local-{}", self.next_local);
        self.lines.push_back(Line { id: id.clone(), you: true, parts: vec![(0, text.to_string())], quote, at, pending: true });
        self.trim();
        id
    }

    /// A sent prompt went into the queue instead: it shows under the composer until the queue
    /// lets it go.
    pub fn queue_pending(&mut self, id: &str, prompt: &str) {
        self.lines.retain(|line| line.id != id);
        self.queued.push(Queued { text: prompt.to_string(), seen: false });
    }

    pub fn drop_pending(&mut self, id: &str) {
        self.lines.retain(|line| line.id != id);
    }

    fn put(&mut self, line: Line) {
        if !line.pending {
            self.know(&line.id);
        }
        if let Some(held) = self.lines.iter_mut().find(|held| held.id == line.id) {
            *held = line;
            return;
        }
        if line.you
            && let Some(at) = self.lines.iter().position(|held| held.pending && held.text() == line.text())
        {
            self.lines.remove(at);
        }
        self.lines.push_back(line);
    }

    /// Keeps the last [`MAX_LINES`] lines with text; an empty reply (a step that only ran tools)
    /// stays only while it is the newest, as streamed text may still land in it.
    fn trim(&mut self) {
        let last = self.lines.len().saturating_sub(1);
        let mut at = 0;
        self.lines.retain(|line| {
            let keep = line.you || at == last || !line.text().is_empty();
            at += 1;
            keep
        });
        while self.lines.len() > MAX_LINES {
            self.lines.pop_front();
        }
    }

    /// Applies news; returns whether the pane shows something new, the lead calls that arrived
    /// (for steer receipts), and whether the messages need reading again.
    pub fn apply(&mut self, news: ChiefNews) -> (bool, Vec<SubagentCall>, bool) {
        match news {
            ChiefNews::Snapshot { calls, busy, queue, leaf, again } => {
                let mut changed = false;
                if leaf.is_some() {
                    self.leaf = leaf;
                }
                if let Some(busy) = busy {
                    changed |= self.busy != busy;
                    self.busy = busy;
                }
                if let Some(queue) = queue {
                    changed |= self.take_queue(queue);
                }
                (changed, calls, again)
            }
            ChiefNews::Line(line) => {
                self.put(line);
                self.trim();
                (true, Vec::new(), false)
            }
            ChiefNews::Hidden(id) => {
                self.know(&id);
                (false, Vec::new(), false)
            }
            ChiefNews::Leaf(leaf) => {
                self.leaf = Some(leaf);
                (false, Vec::new(), false)
            }
            ChiefNews::Deleted(id) => {
                let before = self.lines.len();
                self.lines.retain(|line| line.id != id);
                (before != self.lines.len(), Vec::new(), false)
            }
            ChiefNews::Append(append) => (self.append(append), Vec::new(), false),
            ChiefNews::Busy(busy) => {
                let changed = self.busy != busy;
                self.busy = busy;
                (changed, Vec::new(), false)
            }
            ChiefNews::Queue(queue) => (self.take_queue(queue), Vec::new(), false),
            ChiefNews::Call(call) => (false, vec![call], false),
        }
    }

    /// Lands streamed text in a part already held as text, when it lines up with what the part
    /// holds. Anything else (reasoning, a tool call's input, a part not yet seen) waits for the
    /// message's next update, which the server sends when parts are added.
    fn append(&mut self, append: PartAppend) -> bool {
        let Some(line) = self.lines.iter_mut().find(|line| line.id == append.message_id && !line.you) else { return false };
        match line.parts.iter_mut().find(|(at, _)| *at == append.part) {
            Some((_, text)) if text.len() == append.offset => {
                text.push_str(&append.text);
                true
            }
            _ => false,
        }
    }

    /// A queued prompt leaves once a copy of the queue no longer lists it, after one listed it.
    fn take_queue(&mut self, queue: Vec<String>) -> bool {
        let before = self.queued.clone();
        for queued in &mut self.queued {
            queued.seen |= queue.contains(&queued.text);
        }
        self.queued.retain(|queued| !queued.seen || queue.contains(&queued.text));
        before != self.queued
    }

    /// Lets go of a queued prompt no copy of the queue ever listed (the turn took it before the
    /// next copy), once the chief is no longer busy.
    pub fn settle_queue(&mut self) -> bool {
        if self.busy {
            return false;
        }
        let before = self.queued.len();
        self.queued.retain(|queued| queued.seen);
        before != self.queued.len()
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::api::Event;
    use serde_json::json;

    fn event(kind: &str, data: Value) -> StreamMsg {
        StreamMsg::Event(Event { kind: kind.into(), data, ..Event::default() })
    }

    fn sample() -> Chat {
        let mut chat = Chat::new("chief-topics");
        let list: crate::api::Messages = serde_json::from_value(crate::fixture::chief_messages()).unwrap();
        chat.set_lines(list.messages.iter().filter_map(line).collect(), list.messages.iter().map(|m| m.id.clone()).collect());
        chat
    }

    #[test]
    fn only_brodies_prompts_and_the_chiefs_replies_show() {
        let chat = sample();
        let shape: Vec<(bool, String)> =
            chat.lines.iter().map(|l| (l.you, l.text().lines().next().unwrap_or_default().to_string())).collect();
        assert_eq!(
            shape,
            [
                (true, "Which of today's leads can wait until after lunch?".to_string()),
                (false, "Go in order of how much each one blocks:".to_string()),
                (true, "Show me the retry config you'd use.".to_string()),
                (false, "Something like this:".to_string()),
                (true, "Start a lead to map gate owners from CODEOWNERS.".to_string()),
                (false, "Started **@gate-owners**. It's in the queue under Working.".to_string()),
            ]
        );
    }

    #[test]
    fn the_worker_drops_notices_injections_tools_and_other_sessions() {
        let mut snapshots = 0;
        let notice = json!({"id": "n", "role": "user", "session_id": "c", "message_type": "job_event", "parts": [{"type": "text", "data": {"text": "lead asked"}}]});
        assert_eq!(chief_news("c", event("message.created", notice), &mut snapshots), Some(ChiefNews::Hidden("n".into())));
        let other = json!({"id": "o", "role": "user", "session_id": "lead", "message_type": "message", "parts": [{"type": "text", "data": {"text": "hi"}}]});
        assert_eq!(chief_news("c", event("message.created", other), &mut snapshots), None);
        let tool = json!({"id": "t", "role": "tool", "session_id": "c", "parts": [{"type": "tool_result", "data": {"tool_call_id": "x", "content": "ok"}}]});
        assert_eq!(chief_news("c", event("message.created", tool), &mut snapshots), Some(ChiefNews::Hidden("t".into())));
        let busy = json!({"session_id": "c", "busy": true});
        assert_eq!(chief_news("c", event("session.busy", busy), &mut snapshots), Some(ChiefNews::Busy(true)));
    }

    #[test]
    fn streamed_text_lands_by_offset() {
        let mut chat = Chat::new("c");
        let reply = Line { id: "r".into(), you: false, parts: vec![(1, String::new())], quote: None, at: 0, pending: false };
        chat.apply(ChiefNews::Line(reply));
        assert!(!chat.streaming());
        let append =
            |offset: usize, text: &str| ChiefNews::Append(PartAppend { message_id: "r".into(), part: 1, offset, text: text.into() });
        assert!(chat.apply(append(0, "Hel")).0);
        assert!(chat.apply(append(3, "lo")).0);
        assert!(!chat.apply(append(9, "lost")).0, "an append that doesn't line up waits for the update");
        assert_eq!(chat.lines[0].text(), "Hello");
        assert!(chat.streaming());
    }

    #[test]
    fn appends_to_reasoning_or_a_tool_calls_input_stay_out_of_the_reply() {
        let mut chat = Chat::new("c");
        let reply: Message = serde_json::from_value(json!({"id": "r", "role": "assistant", "session_id": "c", "message_type": "message",
            "parts": [{"type": "reasoning", "data": {"thinking": ""}}, {"type": "text", "data": {"text": "Sure"}},
                {"type": "tool_call", "data": {"id": "t", "name": "bash", "input": ""}}]}))
        .unwrap();
        chat.apply(ChiefNews::Line(line(&reply).unwrap()));
        let append = |part: usize, offset: usize, text: &str| {
            ChiefNews::Append(PartAppend { message_id: "r".into(), part, offset, text: text.into() })
        };
        assert!(!chat.apply(append(0, 0, "let me think")).0, "reasoning");
        assert!(!chat.apply(append(2, 0, "{\"command\":")).0, "a tool call's input");
        assert!(!chat.apply(append(3, 0, "new part")).0, "a part not yet held");
        assert!(chat.apply(append(1, 4, ".")).0);
        assert_eq!(chat.lines[0].text(), "Sure.");
    }

    #[test]
    fn workflow_prompts_hide_and_lead_forwards_quote() {
        let prompt = |text: &str| -> Message {
            serde_json::from_value(json!({"id": "u", "role": "user", "session_id": "c", "message_type": "message",
                "parts": [{"type": "text", "data": {"text": text}}]}))
            .unwrap()
        };
        assert!(line(&prompt("<workflow_turn command=\"review\">\nGo\n</workflow_turn>")).is_none());
        let forward = line(&prompt("About gate-owners: skip the vendored gates")).unwrap();
        assert_eq!(forward.quote.as_deref(), Some("@gate-owners"));
        assert_eq!(forward.text(), "skip the vendored gates");
    }

    #[test]
    fn a_listed_prompt_drops_its_pending_copy_and_empty_steps_dont_count() {
        let mut chat = Chat::new("c");
        chat.push_pending("hello", None, 1);
        let listed = Line { id: "m1".into(), you: true, parts: vec![(0, "hello".into())], quote: None, at: 2, pending: false };
        chat.set_lines(vec![listed], vec!["m1".into()]);
        assert_eq!(chat.lines.len(), 1);
        assert!(!chat.lines[0].pending);
        assert!(chat.holds("m1"));

        let step = |n: usize| Line { id: format!("s{n}"), you: false, parts: vec![], quote: None, at: n as i64, pending: false };
        chat.apply(ChiefNews::Line(step(1)));
        chat.apply(ChiefNews::Line(step(2)));
        assert_eq!(chat.lines.iter().filter(|l| l.text().is_empty()).count(), 1, "only the newest empty step stays");
        chat.apply(ChiefNews::Hidden("tool-1".into()));
        assert!(chat.holds("tool-1") && !chat.holds("elsewhere"));
    }

    #[test]
    fn a_pending_prompt_is_replaced_by_its_message_and_a_queued_one_leaves_with_the_queue() {
        let mut chat = Chat::new("c");
        let id = chat.push_pending("Look at the flaky gate", None, 5);
        let server =
            Line { id: "m1".into(), you: true, parts: vec![(0, "Look at the flaky gate".into())], quote: None, at: 6, pending: false };
        chat.apply(ChiefNews::Line(server));
        assert_eq!(chat.lines.len(), 1);
        assert!(!chat.lines[0].pending);
        assert!(id.starts_with("local-"));

        chat.busy = true;
        let id = chat.push_pending("Then the decay job", None, 7);
        chat.queue_pending(&id, "Then the decay job");
        assert_eq!(chat.lines.len(), 1);
        assert_eq!(chat.queued.len(), 1);
        chat.apply(ChiefNews::Queue(vec!["Then the decay job".into()]));
        assert_eq!(chat.queued.len(), 1, "still listed");
        chat.apply(ChiefNews::Queue(vec![]));
        assert!(chat.queued.is_empty(), "the turn took it");

        let id = chat.push_pending("Unseen", None, 8);
        chat.queue_pending(&id, "Unseen");
        chat.apply(ChiefNews::Queue(vec![]));
        assert_eq!(chat.queued.len(), 1, "never listed yet: wait");
        chat.busy = false;
        assert!(chat.settle_queue());
        assert!(chat.queued.is_empty());
    }

    #[test]
    fn a_discussed_prompt_shows_its_quote() {
        let (quote, body) = split_quote("About @pipeline-retry (question): Cap retries at 5?\n\nCap it.");
        assert_eq!(quote.as_deref(), Some("@pipeline-retry (question): Cap retries at 5?"));
        assert_eq!(body, "Cap it.");
        assert_eq!(split_quote("About time\n\nyes"), (None, "About time\n\nyes".to_string()));
        assert_eq!(split_quote("About a third of them: yes"), (None, "About a third of them: yes".to_string()));
    }

    #[test]
    fn the_pane_keeps_the_last_lines() {
        let mut chat = Chat::new("c");
        for n in 0..(MAX_LINES + 20) {
            chat.apply(ChiefNews::Line(Line {
                id: format!("m{n}"),
                you: n % 2 == 0,
                parts: vec![(0, format!("line {n}"))],
                quote: None,
                at: n as i64,
                pending: false,
            }));
        }
        assert_eq!(chat.lines.len(), MAX_LINES);
        assert_eq!(chat.lines.back().unwrap().text(), format!("line {}", MAX_LINES + 19));
    }
}
