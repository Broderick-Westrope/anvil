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

/// Splits a prompt that discusses an item into its quote and its text.
pub fn split_quote(text: &str) -> (Option<String>, String) {
    if let Some(rest) = text.strip_prefix(ABOUT)
        && let Some((quote, body)) = rest.split_once("\n\n")
        && quote.starts_with('@')
    {
        return (Some(quote.to_string()), body.to_string());
    }
    (None, text.to_string())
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
        if text.is_empty() {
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
        again: bool,
    },
    Line(Line),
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
            let (mut busy, mut queue) = (None, None);
            for scope in snapshot.scopes.into_values() {
                calls.extend(scope.subagent_calls);
                busy = scope.busy_state.filter(|b| b.session_id == chief || b.session_id.is_empty()).map(|b| b.busy).or(busy);
                queue = scope.queue.map(queue_texts).or(queue);
            }
            Some(ChiefNews::Snapshot { calls, busy, queue, again: *snapshots > 1 })
        }
        StreamMsg::Event(event) => {
            let data = event.data;
            match event.kind.as_str() {
                "message.created" | "message.updated" => {
                    let message: Message = serde_json::from_value(data).ok()?;
                    (message.session_id == chief).then(|| line(&message)).flatten().map(ChiefNews::Line)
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

#[derive(Clone, Debug, Default)]
pub struct Chat {
    pub chief: String,
    pub lines: VecDeque<Line>,
    pub busy: bool,
    pub queued: Vec<Queued>,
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

    /// Takes `message.list`'s messages, keeping pending prompts and any line the stream brought
    /// that the list doesn't have.
    pub fn set_lines(&mut self, list: Vec<Line>) {
        let extra: Vec<Line> = self.lines.drain(..).filter(|held| held.pending || !list.iter().any(|l| l.id == held.id)).collect();
        self.lines = list.into_iter().collect();
        for line in extra {
            self.put(line);
        }
        self.trim();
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

    fn trim(&mut self) {
        while self.lines.len() > MAX_LINES {
            self.lines.pop_front();
        }
    }

    /// Applies news; returns whether the pane shows something new, the lead calls that arrived
    /// (for steer receipts), and whether the messages need reading again.
    pub fn apply(&mut self, news: ChiefNews) -> (bool, Vec<SubagentCall>, bool) {
        match news {
            ChiefNews::Snapshot { calls, busy, queue, again } => {
                let mut changed = false;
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

    /// Lands streamed text when it lines up with what the part holds; otherwise waits for the
    /// message's next update.
    fn append(&mut self, append: PartAppend) -> bool {
        let Some(line) = self.lines.iter_mut().find(|line| line.id == append.message_id && !line.you) else { return false };
        match line.parts.iter_mut().find(|(at, _)| *at == append.part) {
            Some((_, text)) if text.len() == append.offset => text.push_str(&append.text),
            None if append.offset == 0 => {
                line.parts.push((append.part, append.text));
                line.parts.sort_by_key(|(at, _)| *at);
            }
            _ => return false,
        }
        true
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
        chat.set_lines(list.messages.iter().filter_map(line).collect());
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
        assert_eq!(chief_news("c", event("message.created", notice), &mut snapshots), None);
        let other = json!({"id": "o", "role": "user", "session_id": "lead", "message_type": "message", "parts": [{"type": "text", "data": {"text": "hi"}}]});
        assert_eq!(chief_news("c", event("message.created", other), &mut snapshots), None);
        let tool = json!({"id": "t", "role": "tool", "session_id": "c", "parts": [{"type": "tool_result", "data": {"tool_call_id": "x", "content": "ok"}}]});
        assert_eq!(chief_news("c", event("message.created", tool), &mut snapshots), None);
        let busy = json!({"session_id": "c", "busy": true});
        assert_eq!(chief_news("c", event("session.busy", busy), &mut snapshots), Some(ChiefNews::Busy(true)));
    }

    #[test]
    fn streamed_text_lands_by_offset() {
        let mut chat = Chat::new("c");
        let reply = Line { id: "r".into(), you: false, parts: vec![], quote: None, at: 0, pending: false };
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
