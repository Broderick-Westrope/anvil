//! The chief's conversation: Brodie's prompts and the chief's replies, which draw, and the
//! notices, steps and failed tool results that say where a wake turn starts and how it ended
//! ([`entries`] folds them as the TUI does). The chief stream's thread decodes and filters (see
//! [`chief_news`]); the UI thread keeps the window ([`MAX_LINES`]), applies streamed text by
//! offset, and tracks whether the chief is busy and which prompts wait in its queue.

use std::collections::VecDeque;

use serde_json::Value;

use crate::api::{Compaction, Message, Part, PartAppend, Queue, SessionBusy, SubagentCall, Todo};
use crate::wire::StreamMsg;

/// How many prompts and replies the conversation keeps.
pub const MAX_LINES: usize = 200;
/// How many lines it keeps in all, notices and steps included.
pub const MAX_HELD: usize = 1_000;
/// Seconds between repaints while the chief's reply streams in.
pub const STREAM_FRAME: f64 = 1.0 / 30.0;

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Role {
    You,
    /// A step of the chief's: reply text, or empty when it only ran tools.
    Chief,
    /// A notice in front of the chief, carrying this many lead updates.
    Notice(usize),
    Compaction,
    /// Tool results of the chief's, this many of them failed.
    Failed(usize),
}

/// One message in the conversation. A reply's text is kept per part, so streamed text lands by offset;
/// `quote` is the line a discussed item put above Brodie's prompt.
#[derive(Clone, Debug, PartialEq)]
pub struct Line {
    pub id: String,
    pub role: Role,
    pub parts: Vec<(usize, String)>,
    pub quote: Option<String>,
    /// Unix ms.
    pub at: i64,
    /// Shown before the server has it: replaced when its `message.created` arrives.
    pub pending: bool,
    pub finish: String,
    /// The names of files and images sent with a prompt.
    pub files: Vec<String>,
    pub compacted: Option<Compaction>,
}

impl Line {
    pub fn text(&self) -> String {
        self.parts.iter().map(|(_, text)| text.trim()).filter(|text| !text.is_empty()).collect::<Vec<_>>().join("\n\n")
    }

    pub fn you(&self) -> bool {
        self.role == Role::You
    }

    pub fn reply(&self) -> bool {
        self.role == Role::Chief && !self.text().is_empty()
    }
}

/// The prefix a discussed item puts on a prompt: `About @handle (kind): snippet`, then a blank
/// line; or a sheet quote's heading, `About @handle (kind):`, then a blank line and the quote.
pub const ABOUT: &str = "About ";

pub fn sheet_heading(handle: &str, kind: &str) -> String {
    format!("{ABOUT}{handle} ({kind}):")
}

pub fn is_sheet_heading(line: &str) -> bool {
    line.strip_prefix(ABOUT).is_some_and(|rest| rest.starts_with('@') && rest.ends_with("):"))
}

/// Splits a prompt about an item into its quote and its text: the GUI's own
/// `About @handle (kind): snippet` or sheet heading `About @handle (kind):`, then a blank line,
/// or the server's forward of a message about a lead, `About handle: text` (its handle shown as
/// `@handle`).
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

pub fn updates(notice: &str) -> usize {
    notice.lines().filter(|line| line.starts_with("- ") && !line.starts_with("- You ")).count()
}

/// A message as the conversation keeps it, or none: a user message that is neither a prompt
/// nor a notice (an injection, a workflow's prompt), a tool result that didn't fail, or a
/// marker. An assistant message is kept even while empty, so streamed text has somewhere to
/// land and its finish says how the turn ended.
pub fn line(message: &Message) -> Option<Line> {
    let ordinary = message.message_type.is_empty() || message.message_type == "message";
    let role = match (message.role.as_str(), message.message_type.as_str()) {
        ("user", _) if ordinary => Role::You,
        ("user", "job_event") => Role::Notice(0),
        ("assistant", _) if ordinary => Role::Chief,
        ("assistant", "compaction") => Role::Compaction,
        ("tool", _) => {
            let failed = message.parts.iter().filter(|part| matches!(part, Part::ToolResult(r) if r.is_error)).count();
            if failed == 0 {
                return None;
            }
            Role::Failed(failed)
        }
        _ => return None,
    };
    let mut parts = Vec::new();
    let mut finish = String::new();
    let mut files = Vec::new();
    let mut compacted = None;
    let mut failure = String::new();
    for (at, part) in message.parts.iter().enumerate() {
        match part {
            Part::Text(text) => parts.push((at, text.clone())),
            Part::Finish { reason, details } => {
                finish = reason.clone();
                if role == Role::Compaction && reason == "error" {
                    failure = details.trim().to_string();
                }
            }
            Part::Binary(path) => files.extend(std::path::Path::new(path).file_name().map(|name| name.to_string_lossy().into_owned())),
            Part::Compaction(compaction) if role == Role::Compaction => compacted = Some(compaction.clone()),
            _ => {}
        }
    }
    let at = if message.created_at > 0 { message.created_at * 1000 } else { 0 };
    let mut line = Line { id: message.id.clone(), role, parts, quote: None, at, pending: false, finish, files, compacted };
    match role {
        Role::You => {
            let text = line.text();
            if text.is_empty() || workflow_turn(&text) {
                return None;
            }
            let (quote, body) = split_quote(&text);
            line.quote = quote;
            line.parts = vec![(0, body)];
        }
        Role::Notice(_) => {
            line.role = Role::Notice(updates(&line.text()));
            line.parts.clear();
        }
        Role::Compaction => line.parts = if failure.is_empty() { Vec::new() } else { vec![(0, failure)] },
        Role::Failed(_) => line.parts.clear(),
        Role::Chief => {}
    }
    Some(line)
}

#[derive(Clone, Debug, PartialEq)]
pub enum Entry<'a> {
    Line(&'a Line),
    Compaction(&'a Line),
    Wakes { key: String, last: String, turns: usize, updates: usize, failed: usize },
    WakeEnded { key: String, last: String, finish: String },
}

impl Entry<'_> {
    pub fn id(&self) -> &str {
        match self {
            Entry::Line(line) | Entry::Compaction(line) => &line.id,
            Entry::Wakes { key, .. } | Entry::WakeEnded { key, .. } => key,
        }
    }

    pub fn last(&self) -> &str {
        match self {
            Entry::Line(line) | Entry::Compaction(line) => &line.id,
            Entry::Wakes { last, .. } | Entry::WakeEnded { last, .. } => last,
        }
    }

    pub fn whole(&self) -> bool {
        match self {
            Entry::Line(line) => line.you() || !line.finish.is_empty(),
            _ => true,
        }
    }
}

/// How many entries the conversation draws; older ones are in the TUI.
pub const SHOWN: usize = 40;

pub fn entries(lines: &VecDeque<Line>, cut: Option<usize>) -> Vec<Entry<'_>> {
    let mut turns: Vec<(usize, Vec<&Line>)> = Vec::new();
    let mut running = false;
    for (at, line) in lines.iter().enumerate() {
        let starts = match line.role {
            Role::You | Role::Compaction => true,
            Role::Notice(_) => !running,
            _ => false,
        };
        if starts || turns.is_empty() {
            turns.push((at, Vec::new()));
        }
        match line.role {
            Role::You | Role::Notice(_) => running = true,
            Role::Chief => running = line.finish == "tool_use",
            Role::Compaction => running = false,
            Role::Failed(_) => {}
        }
        if let Some((_, turn)) = turns.last_mut() {
            turn.push(line);
        }
    }
    let mut out: Vec<Entry> = Vec::new();
    let mut fold_from = 0;
    for (start, turn) in turns {
        let newest = turn.last().map(|line| line.id.clone()).unwrap_or_default();
        if let Some((updates, failed)) = silent_wake(&turn) {
            let crosses = cut.is_some_and(|cut| fold_from < cut && start >= cut);
            if let Some(Entry::Wakes { turns, updates: total, failed: failures, last, .. }) = out.last_mut()
                && !crosses
            {
                *turns += 1;
                *total += updates;
                *failures += failed;
                *last = newest;
            } else {
                fold_from = start;
                out.push(Entry::Wakes { key: turn[0].id.clone(), last: newest, turns: 1, updates, failed });
            }
            continue;
        }
        let shown: Vec<Entry> = turn
            .iter()
            .copied()
            .filter_map(|line| match line.role {
                Role::Compaction => (line.compacted.is_some() || line.finish == "error").then_some(Entry::Compaction(line)),
                _ => (line.you() || line.reply()).then_some(Entry::Line(line)),
            })
            .collect();
        if shown.is_empty()
            && let Some(finish) = ended_wake(&turn)
        {
            out.push(Entry::WakeEnded { key: turn[0].id.clone(), last: newest, finish });
            continue;
        }
        out.extend(shown);
    }
    out
}

fn ended_wake(turn: &[&Line]) -> Option<String> {
    let Role::Notice(_) = turn.first()?.role else { return None };
    let last = turn.iter().rev().find(|line| line.role == Role::Chief)?;
    (!last.finish.is_empty() && last.finish != "tool_use").then(|| last.finish.clone())
}

fn silent_wake(turn: &[&Line]) -> Option<(usize, usize)> {
    let Role::Notice(_) = turn.first()?.role else { return None };
    let last = turn.iter().rev().find(|line| !matches!(line.role, Role::Failed(_)))?;
    if last.role != Role::Chief || last.finish != "end_turn" {
        return None;
    }
    let (mut updates, mut failed) = (0, 0);
    for line in turn {
        match line.role {
            Role::Notice(n) => updates += n,
            Role::Failed(n) => failed += n,
            Role::Chief if line.text().is_empty() => {}
            _ => return None,
        }
    }
    Some((updates, failed))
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
        /// The chief's todo list, when the snapshot holds its session.
        todos: Option<Vec<Todo>>,
        again: bool,
    },
    Line(Line),
    /// A message of the chief's the conversation doesn't keep: its ID still says which branch is held.
    Hidden(String),
    /// The chief session changed (`session.updated`): its leaf, when it has one, and its todo
    /// list, Brodie's Today.
    Session {
        leaf: Option<String>,
        todos: Vec<Todo>,
    },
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
            let (mut busy, mut queue, mut leaf, mut todos) = (None, None, None, None);
            for scope in snapshot.scopes.into_values() {
                calls.extend(scope.subagent_calls);
                if let Some(session) = scope.session.filter(|s| s.id == chief) {
                    leaf = Some(session.leaf_message_id).filter(|leaf| !leaf.is_empty()).or(leaf);
                    todos = Some(session.todos);
                }
                busy = scope.busy_state.filter(|b| b.session_id == chief || b.session_id.is_empty()).map(|b| b.busy).or(busy);
                queue = scope.queue.map(queue_texts).or(queue);
            }
            Some(ChiefNews::Snapshot { calls, busy, queue, leaf, todos, again: *snapshots > 1 })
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
                    let leaf = Some(session.leaf_message_id).filter(|leaf| !leaf.is_empty());
                    (session.id == chief).then_some(ChiefNews::Session { leaf, todos: session.todos })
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
    /// The bytes of its attachments, which every copy of the queue carries.
    pub bytes: usize,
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
    pub listed: Vec<String>,
    /// The chief session's leaf, as the stream last said.
    pub leaf: Option<String>,
    /// A snapshot of the chief's scope has arrived, so a missing leaf means no history.
    pub snapshot: bool,
    /// The chief's todo list, which is Brodie's Today.
    pub todos: Vec<Todo>,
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
        self.lines.back().is_some_and(Line::reply)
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
                if held.pending {
                    !list.iter().any(|l| l.you() && l.text() == held.text() && l.quote == held.quote)
                } else {
                    !list.iter().any(|l| l.id == held.id)
                }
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
    pub fn push_pending(&mut self, text: &str, quote: Option<String>, files: Vec<String>, at: i64) -> String {
        self.next_local += 1;
        let id = format!("local-{}", self.next_local);
        let line = Line {
            id: id.clone(),
            role: Role::You,
            parts: vec![(0, text.to_string())],
            quote,
            at,
            pending: true,
            finish: String::new(),
            files,
            compacted: None,
        };
        self.lines.push_back(line);
        self.trim();
        id
    }

    /// A sent prompt went into the queue instead: it shows under the composer until the queue
    /// lets it go.
    pub fn queue_pending(&mut self, id: &str, prompt: &str, bytes: usize) {
        self.lines.retain(|line| line.id != id);
        self.queued.push(Queued { text: prompt.to_string(), bytes, seen: false });
    }

    pub fn drop_pending(&mut self, id: &str) {
        self.lines.retain(|line| line.id != id);
    }

    fn put(&mut self, line: Line) {
        if let Some(held) = self.lines.iter_mut().find(|held| held.id == line.id) {
            *held = line;
            return;
        }
        let dropped = line.role == Role::Chief && line.text().is_empty() && self.known.iter().any(|held| *held == line.id);
        if !line.pending {
            self.know(&line.id);
        }
        if dropped {
            return;
        }
        if line.you()
            && let Some(at) = self.lines.iter().position(|held| held.pending && held.text() == line.text() && held.quote == line.quote)
        {
            self.lines.remove(at);
        }
        self.lines.push_back(line);
    }

    /// Keeps the last [`MAX_LINES`] prompts and replies, with the notices and steps between
    /// them, and never more than [`MAX_HELD`] lines in all, so a chief that mostly wakes can't
    /// grow the window without bound. An empty chief step stays only while no other step
    /// follows it: streamed text may still land in it, and the last step's finish says how its
    /// run ended.
    fn trim(&mut self) {
        let mut keep = Vec::with_capacity(self.lines.len());
        for (at, line) in self.lines.iter().enumerate() {
            let next_is_step = self.lines.get(at + 1).is_some_and(|next| next.role == Role::Chief);
            keep.push(!(line.role == Role::Chief && line.text().is_empty() && next_is_step));
        }
        let mut flags = keep.into_iter();
        self.lines.retain(|_| flags.next().unwrap_or(true));
        let drawn = |line: &Line| line.you() || line.reply();
        let mut count = self.lines.iter().filter(|line| drawn(line)).count();
        while count > MAX_LINES || self.lines.len() > MAX_HELD {
            match self.lines.pop_front() {
                Some(gone) if drawn(&gone) => count -= 1,
                Some(_) => {}
                None => break,
            }
        }
    }

    /// Applies news; returns whether the conversation shows something new, the lead calls that arrived
    /// (for steer receipts), and whether the messages need reading again.
    pub fn apply(&mut self, news: ChiefNews) -> (bool, Vec<SubagentCall>, bool) {
        match news {
            ChiefNews::Snapshot { calls, busy, queue, leaf, todos, again } => {
                let mut changed = !self.snapshot;
                self.snapshot = true;
                if leaf.is_some() {
                    self.leaf = leaf;
                }
                if let Some(todos) = todos {
                    changed |= self.take_todos(todos);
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
            ChiefNews::Session { leaf, todos } => {
                if leaf.is_some() {
                    self.leaf = leaf;
                }
                (self.take_todos(todos), Vec::new(), false)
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
        let Some(line) = self.lines.iter_mut().find(|line| line.id == append.message_id && line.role == Role::Chief) else { return false };
        match line.parts.iter_mut().find(|(at, _)| *at == append.part) {
            Some((_, text)) if text.len() == append.offset => {
                text.push_str(&append.text);
                true
            }
            _ => false,
        }
    }

    fn take_todos(&mut self, todos: Vec<Todo>) -> bool {
        let changed = self.todos != todos;
        self.todos = todos;
        changed
    }

    /// A queued prompt leaves once a copy of the queue no longer lists it, after one listed it.
    fn take_queue(&mut self, queue: Vec<String>) -> bool {
        let before = self.queued.clone();
        for queued in &mut self.queued {
            queued.seen |= queue.contains(&queued.text);
        }
        self.queued.retain(|queued| !queued.seen || queue.contains(&queued.text));
        let relisted = self.listed != queue;
        self.listed = queue;
        relisted || before != self.queued
    }

    pub fn waiting(&self) -> Vec<String> {
        let shown = self.lines.iter().filter(|line| line.pending && line.you()).map(|line| match &line.quote {
            Some(quote) => format!("{ABOUT}{quote}\n\n{}", line.text()),
            None => line.text(),
        });
        shown.chain(self.queued.iter().map(|queued| queued.text.clone())).chain(self.listed.iter().cloned()).collect()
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
    use std::collections::BTreeMap;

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
    fn a_prompt_from_the_server_names_its_attachments() {
        let message: Message = serde_json::from_value(json!({"id": "m1", "role": "user", "session_id": "c", "parts": [
            {"type": "text", "data": {"text": "look"}},
            {"type": "binary", "data": {"Path": "/Users/x/notes.md", "MIMEType": "text/plain; charset=utf-8", "Data": "IyBQbGFu"}},
            {"type": "binary", "data": {"Path": "paste_1.png", "MIMEType": "image/png", "Data": "iVBORw0K"}}]}))
        .unwrap();
        let line = line(&message).unwrap();
        assert_eq!(line.text(), "look");
        assert_eq!(line.files, ["notes.md", "paste_1.png"]);
    }

    #[test]
    fn only_brodies_prompts_and_the_chiefs_replies_show() {
        let chat = sample();
        let shape: Vec<(bool, String)> = entries(&chat.lines, None)
            .into_iter()
            .map(|e| match e {
                Entry::Line(l) => (l.you(), l.text().lines().next().unwrap_or_default().to_string()),
                Entry::Wakes { turns, updates, .. } => (false, format!("{turns} wakes, {updates} updates")),
                Entry::WakeEnded { finish, .. } => (false, format!("wake {finish}")),
                Entry::Compaction(l) => (false, format!("compacted {}", l.id)),
            })
            .collect();
        assert_eq!(
            shape,
            [
                (false, "compacted c0".to_string()),
                (true, "Which of today's leads can wait until after lunch?".to_string()),
                (false, "Go in order of how much each one blocks:".to_string()),
                (false, "2 wakes, 3 updates".to_string()),
                (true, "Show me the retry config you'd use.".to_string()),
                (false, "Something like this:".to_string()),
                (true, "Start a lead to map gate owners from CODEOWNERS.".to_string()),
                (false, "Started **@gate-owners**. It's in the queue under Working.".to_string()),
            ]
        );
    }

    #[test]
    fn the_worker_keeps_notices_and_drops_injections_tools_and_other_sessions() {
        let mut snapshots = 0;
        let notice = json!({"id": "n", "role": "user", "session_id": "c", "message_type": "job_event", "parts": [{"type": "text", "data": {"text": "lead asked"}}]});
        let Some(ChiefNews::Line(notice)) = chief_news("c", event("message.created", notice), &mut snapshots) else {
            panic!("a notice is kept")
        };
        assert_eq!((notice.role, notice.text()), (Role::Notice(0), String::new()), "kept for where a wake starts, never drawn");
        let injected = json!({"id": "i", "role": "user", "session_id": "c", "message_type": "subagent_injection", "parts": [{"type": "text", "data": {"text": "x"}}]});
        assert_eq!(chief_news("c", event("message.created", injected), &mut snapshots), Some(ChiefNews::Hidden("i".into())));
        let other = json!({"id": "o", "role": "user", "session_id": "lead", "message_type": "message", "parts": [{"type": "text", "data": {"text": "hi"}}]});
        assert_eq!(chief_news("c", event("message.created", other), &mut snapshots), None);
        let tool = json!({"id": "t", "role": "tool", "session_id": "c", "parts": [{"type": "tool_result", "data": {"tool_call_id": "x", "content": "ok"}}]});
        assert_eq!(chief_news("c", event("message.created", tool), &mut snapshots), Some(ChiefNews::Hidden("t".into())));
        let busy = json!({"session_id": "c", "busy": true});
        assert_eq!(chief_news("c", event("session.busy", busy), &mut snapshots), Some(ChiefNews::Busy(true)));
    }

    #[test]
    fn the_chiefs_todos_arrive_with_its_session_and_clear_when_a_host_sends_none() {
        let mut snapshots = 0;
        let mut chat = Chat::new("c");
        let todo =
            |content: &str, status: &str| Todo { content: content.into(), status: status.into(), active_form: format!("Next: {content}") };
        let session = json!({"id": "c", "leaf_message_id": "m9", "todos": [
            {"content": "Land @tally-lint", "status": "in_progress", "active_form": "Next: Land @tally-lint"},
            {"content": "Answer q41", "status": "pending", "active_form": "Next: Answer q41"}]});
        let news = chief_news("c", event("session.updated", session), &mut snapshots).expect("the chief's session");
        assert_eq!(
            news,
            ChiefNews::Session {
                leaf: Some("m9".into()),
                todos: vec![todo("Land @tally-lint", "in_progress"), todo("Answer q41", "pending")]
            }
        );
        let (changed, _, _) = chat.apply(news);
        assert!(changed, "a new list draws");
        assert_eq!((chat.leaf.as_deref(), chat.todos.len()), (Some("m9"), 2));

        let older = json!({"id": "c", "leaf_message_id": "m9"});
        let news = chief_news("c", event("session.updated", older), &mut snapshots).unwrap();
        assert!(chat.apply(news).0, "a list emptied draws too");
        assert!(chat.todos.is_empty(), "the server leaves an empty list out, as an older host sends none");

        let unchanged = json!({"id": "c"});
        let news = chief_news("c", event("session.updated", unchanged), &mut snapshots).unwrap();
        assert!(!chat.apply(news).0);
        assert_eq!(chat.leaf.as_deref(), Some("m9"), "a session with no leaf keeps the one held");
        assert_eq!(chief_news("c", event("session.updated", json!({"id": "other", "todos": [{"content": "x"}]})), &mut snapshots), None);

        let mut scopes = BTreeMap::new();
        scopes.insert(
            "session:c".to_string(),
            serde_json::from_value(json!({"session": {"id": "c", "todos": [{"content": "Merge #412", "status": "completed"}]}})).unwrap(),
        );
        let snapshot = StreamMsg::Snapshot(crate::api::Snapshot { seq: "1".into(), scopes });
        let news = chief_news("c", snapshot, &mut snapshots).unwrap();
        assert!(chat.apply(news).0);
        assert_eq!(chat.todos, [Todo { content: "Merge #412".into(), status: "completed".into(), active_form: String::new() }]);
    }

    #[test]
    fn streamed_text_lands_by_offset() {
        let mut chat = Chat::new("c");
        let reply = Line {
            id: "r".into(),
            role: Role::Chief,
            parts: vec![(1, String::new())],
            quote: None,
            at: 0,
            pending: false,
            finish: String::new(),
            files: Vec::new(),
            compacted: None,
        };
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
        chat.push_pending("hello", None, Vec::new(), 1);
        let listed = Line {
            id: "m1".into(),
            role: Role::You,
            parts: vec![(0, "hello".into())],
            quote: None,
            at: 2,
            pending: false,
            finish: String::new(),
            files: Vec::new(),
            compacted: None,
        };
        chat.set_lines(vec![listed.clone()], vec!["m1".into()]);
        assert_eq!(chat.lines.len(), 1);
        assert!(!chat.lines[0].pending);
        assert!(chat.holds("m1"));

        chat.push_pending("why?", Some("@tally-lint (report):".into()), Vec::new(), 3);
        chat.push_pending("why?", Some("@ferry-sync (report):".into()), Vec::new(), 4);
        let quoted =
            Line { id: "m2".into(), parts: vec![(0, "why?".into())], quote: Some("@ferry-sync (report):".into()), ..listed.clone() };
        chat.set_lines(vec![listed.clone(), quoted], vec!["m1".into(), "m2".into()]);
        let pending: Vec<_> = chat.lines.iter().filter(|l| l.pending).map(|l| l.quote.clone()).collect();
        assert_eq!(pending, vec![Some("@tally-lint (report):".to_string())], "a listed prompt drops only the pending copy with its quote");
        chat.set_lines(vec![listed], vec!["m1".into()]);

        let step = |n: usize| Line {
            id: format!("s{n}"),
            role: Role::Chief,
            parts: vec![],
            quote: None,
            at: n as i64,
            pending: false,
            finish: String::new(),
            files: Vec::new(),
            compacted: None,
        };
        chat.apply(ChiefNews::Line(step(1)));
        chat.apply(ChiefNews::Line(step(2)));
        assert_eq!(chat.lines.iter().filter(|l| l.text().is_empty()).count(), 1, "only the newest empty step stays");
        chat.apply(ChiefNews::Hidden("tool-1".into()));
        assert!(chat.holds("tool-1") && !chat.holds("elsewhere"));
    }

    #[test]
    fn a_pending_prompt_is_replaced_by_its_message_and_a_queued_one_leaves_with_the_queue() {
        let mut chat = Chat::new("c");
        let id = chat.push_pending("Look at the flaky gate", None, Vec::new(), 5);
        let server = Line {
            id: "m1".into(),
            role: Role::You,
            parts: vec![(0, "Look at the flaky gate".into())],
            quote: None,
            at: 6,
            pending: false,
            finish: String::new(),
            files: Vec::new(),
            compacted: None,
        };
        chat.apply(ChiefNews::Line(server));
        assert_eq!(chat.lines.len(), 1);
        assert!(!chat.lines[0].pending);
        assert!(id.starts_with("local-"));

        chat.busy = true;
        let id = chat.push_pending("Then the decay job", None, Vec::new(), 7);
        chat.queue_pending(&id, "Then the decay job", 0);
        assert_eq!(chat.lines.len(), 1);
        assert_eq!(chat.queued.len(), 1);
        chat.apply(ChiefNews::Queue(vec!["Then the decay job".into()]));
        assert_eq!(chat.queued.len(), 1, "still listed");
        chat.apply(ChiefNews::Queue(vec![]));
        assert!(chat.queued.is_empty(), "the turn took it");

        let id = chat.push_pending("Unseen", None, Vec::new(), 8);
        chat.queue_pending(&id, "Unseen", 0);
        chat.apply(ChiefNews::Queue(vec![]));
        assert_eq!(chat.queued.len(), 1, "never listed yet: wait");
        chat.busy = false;
        assert!(chat.settle_queue());
        assert!(chat.queued.is_empty());
    }

    #[test]
    fn a_stored_prompt_replaces_the_pending_one_with_its_quote() {
        let mut chat = Chat::new("c");
        chat.push_pending("Why?", Some("@tally-lint (report):".into()), Vec::new(), 1);
        chat.push_pending("Why?", Some("@ferry-sync (report):".into()), Vec::new(), 2);
        let stored = Line {
            id: "m1".into(),
            role: Role::You,
            parts: vec![(0, "Why?".into())],
            quote: Some("@ferry-sync (report):".into()),
            at: 3,
            pending: false,
            finish: String::new(),
            files: Vec::new(),
            compacted: None,
        };
        chat.apply(ChiefNews::Line(stored));
        let pending: Vec<_> = chat.lines.iter().filter(|l| l.pending).map(|l| l.quote.clone()).collect();
        assert_eq!(pending, vec![Some("@tally-lint (report):".to_string())]);
    }

    #[test]
    fn a_discussed_prompt_shows_its_quote() {
        let (quote, body) = split_quote("About @pipeline-retry (question): Cap retries at 5?\n\nCap it.");
        assert_eq!(quote.as_deref(), Some("@pipeline-retry (question): Cap retries at 5?"));
        assert_eq!(body, "Cap it.");
        let heading = sheet_heading("@tally-lint", "report");
        assert!(is_sheet_heading(&heading));
        assert_eq!(
            split_quote(&format!("{heading}\n\n> Fixed.\n\nWhich?")),
            (Some("@tally-lint (report):".into()), "> Fixed.\n\nWhich?".into())
        );
        for line in
            ["About tally-lint (report):", "About @tally-lint (done): label", "  About @tally-lint (report):", "About @x (report): "]
        {
            assert!(!is_sheet_heading(line), "{line:?}");
        }
        assert_eq!(split_quote("About time\n\nyes"), (None, "About time\n\nyes".to_string()));
        assert_eq!(split_quote("About a third of them: yes"), (None, "About a third of them: yes".to_string()));
    }

    #[test]
    fn the_pane_keeps_the_last_lines() {
        let mut chat = Chat::new("c");
        for n in 0..(MAX_LINES + 20) {
            chat.apply(ChiefNews::Line(Line {
                id: format!("m{n}"),
                role: if n % 2 == 0 { Role::You } else { Role::Chief },
                parts: vec![(0, format!("line {n}"))],
                quote: None,
                at: n as i64,
                pending: false,
                finish: String::new(),
                files: Vec::new(),
                compacted: None,
            }));
        }
        assert_eq!(chat.lines.len(), MAX_LINES);
        assert_eq!(chat.lines.back().unwrap().text(), format!("line {}", MAX_LINES + 19));
    }

    fn step(id: &str, role: Role, text: &str, finish: &str) -> Line {
        Line {
            id: id.into(),
            role,
            parts: vec![(0, text.into())],
            quote: None,
            at: 0,
            pending: false,
            finish: finish.into(),
            files: Vec::new(),
            compacted: None,
        }
    }

    fn shape(chat: &Chat) -> Vec<String> {
        entries(&chat.lines, None)
            .into_iter()
            .map(|e| match e {
                Entry::Line(l) => l.text(),
                Entry::Wakes { turns, updates, failed, .. } => {
                    format!("{turns}w{updates}{}", if failed > 0 { format!("f{failed}") } else { String::new() })
                }
                Entry::WakeEnded { finish, .. } => format!("!{finish}"),
                Entry::Compaction(l) => format!("#{}", l.id),
            })
            .collect()
    }

    #[test]
    fn wakes_that_wrote_nothing_fold_and_neighbours_merge() {
        let mut chat = Chat::new("c");
        for line in [
            step("u1", Role::You, "go", ""),
            step("r1", Role::Chief, "Started it.", "end_turn"),
            step("n1", Role::Notice(2), "", ""),
            step("s1", Role::Chief, "", "tool_use"),
            step("n2", Role::Notice(1), "", ""),
            step("s2", Role::Chief, "", "end_turn"),
            step("n3", Role::Notice(1), "", ""),
            step("s3", Role::Chief, "", "end_turn"),
        ] {
            chat.apply(ChiefNews::Line(line));
        }
        assert_eq!(shape(&chat), ["go", "Started it.", "2w4"], "a notice mid-run joins its turn; two silent wakes make one line");
        let Entry::Wakes { key, .. } = &entries(&chat.lines, None)[2] else { panic!() };
        assert_eq!(key, "n1");

        chat.apply(ChiefNews::Line(step("n4", Role::Notice(1), "", "")));
        chat.apply(ChiefNews::Line(step("s4", Role::Chief, "Main's CI is red.", "end_turn")));
        chat.apply(ChiefNews::Line(step("n5", Role::Notice(1), "", "")));
        chat.apply(ChiefNews::Line(step("s5", Role::Chief, "", "")));
        assert_eq!(shape(&chat), ["go", "Started it.", "2w4", "Main's CI is red."], "a wake with text shows it; a running one nothing");
        chat.apply(ChiefNews::Line(step("s5", Role::Chief, "", "error")));
        assert_eq!(shape(&chat).last().map(String::as_str), Some("!error"), "a failed wake shows, unfolded");
        chat.apply(ChiefNews::Line(step("n6", Role::Notice(1), "", "")));
        chat.apply(ChiefNews::Line(compacted("k6")));
        chat.apply(ChiefNews::Line(step("s6", Role::Chief, "", "end_turn")));
        assert_eq!(shape(&chat).last().map(String::as_str), Some("#k6"), "a compaction mid-wake shows on its own");
        chat.apply(ChiefNews::Line(step("n7", Role::Notice(3), "", "")));
        chat.apply(ChiefNews::Line(step("s7", Role::Chief, "", "end_turn")));
        chat.apply(ChiefNews::Line(step("n8", Role::Notice(1), "", "")));
        chat.apply(ChiefNews::Line(step("s8", Role::Chief, "", "canceled")));
        chat.apply(ChiefNews::Line(step("n9", Role::Notice(1), "", "")));
        chat.apply(ChiefNews::Line(step("s9", Role::Chief, "", "end_turn")));
        let tail: Vec<String> = shape(&chat).into_iter().rev().take(3).collect();
        assert_eq!(tail, ["1w1", "!canceled", "1w3"], "a cancelled wake between two silent ones keeps them apart");
    }

    fn compacted(id: &str) -> Line {
        let summary =
            Compaction { summary: "## Thread\nThe chief is watching @tally-lint.".into(), tokens_before: 631_226, tokens_after: 58_400 };
        Line { compacted: Some(summary), ..step(id, Role::Compaction, "", "end_turn") }
    }

    fn message(value: Value) -> Message {
        serde_json::from_value(value).unwrap()
    }

    #[test]
    fn a_finished_compaction_keeps_its_summary_and_sizes() {
        let finished = message(json!({"id": "k", "role": "assistant", "session_id": "c", "message_type": "compaction", "created_at": 60,
            "parts": [{"type": "compaction", "data": {"summary": "## Thread\nOn it.", "first_kept_entry_id": "e1", "tokens_before": 631_226, "tokens_after": 58_400}},
                {"type": "finish", "data": {"reason": "end_turn", "time": 0}}]}));
        let line = line(&finished).unwrap();
        assert_eq!(line.role, Role::Compaction);
        assert_eq!(line.compacted, Some(Compaction { summary: "## Thread\nOn it.".into(), tokens_before: 631_226, tokens_after: 58_400 }));
        assert_eq!((line.at, line.text()), (60_000, String::new()));
        let older = message(json!({"id": "k", "role": "assistant", "session_id": "c", "message_type": "compaction",
            "parts": [{"type": "compaction", "data": {"summary": "s", "tokens_before": 9_000}}]}));
        assert_eq!(super::line(&older).unwrap().compacted.map(|c| c.tokens_after), Some(0), "older compactions have no size after");
    }

    #[test]
    fn a_failed_compaction_shows_and_a_running_one_does_not() {
        let mut chat = Chat::new("c");
        chat.apply(ChiefNews::Line(step("u1", Role::You, "go", "")));
        chat.apply(ChiefNews::Line(step("k1", Role::Compaction, "", "")));
        assert_eq!(shape(&chat), ["go"], "a compaction still being written shows nothing");
        chat.apply(ChiefNews::Line(step("k1", Role::Compaction, "", "error")));
        assert_eq!(shape(&chat), ["go", "#k1"], "a failed one shows on its own");
    }

    #[test]
    fn a_compaction_between_two_silent_wakes_leaves_both_folded() {
        let mut chat = Chat::new("c");
        for line in [
            step("u1", Role::You, "go", ""),
            step("r1", Role::Chief, "Started it.", "end_turn"),
            step("n1", Role::Notice(2), "", ""),
            step("s1", Role::Chief, "", "end_turn"),
            compacted("k1"),
            step("n2", Role::Notice(1), "", ""),
            step("s2", Role::Chief, "", "end_turn"),
        ] {
            chat.apply(ChiefNews::Line(line));
        }
        assert_eq!(shape(&chat), ["go", "Started it.", "1w2", "#k1", "1w1"], "the compaction is its own turn and its own entry");
        let held = entries(&chat.lines, None);
        assert!(held[3].whole() && held[3].id() == "k1" && held[3].last() == "k1");
    }

    #[test]
    fn a_compaction_shows_once_its_summary_is_written() {
        let mut chat = Chat::new("c");
        chat.apply(ChiefNews::Line(step("u1", Role::You, "go", "")));
        chat.apply(ChiefNews::Line(step("r1", Role::Chief, "Started it.", "end_turn")));
        let writing = json!({"id": "k", "role": "assistant", "session_id": "c", "message_type": "compaction",
            "parts": [{"type": "reasoning", "data": {"thinking": "what matters"}}, {"type": "text", "data": {"text": "## Thr"}}]});
        let Some(ChiefNews::Line(writing)) = chief_news("c", event("message.created", writing), &mut 0) else {
            panic!("a compaction is kept while it streams")
        };
        assert!(writing.compacted.is_none());
        chat.apply(ChiefNews::Line(writing));
        assert!(!chat.apply(ChiefNews::Append(PartAppend { message_id: "k".into(), part: 1, offset: 6, text: "ead".into() })).0);
        assert_eq!(shape(&chat), ["go", "Started it."], "nothing shows while the summary is written");
        assert!(!chat.streaming(), "so the thinking dots show");
        chat.apply(ChiefNews::Line(compacted("k")));
        assert_eq!(shape(&chat), ["go", "Started it.", "#k"]);
        assert_eq!(chat.lines.len(), 3, "the finished message replaces the streaming one");
    }

    #[test]
    fn a_dropped_empty_step_stays_dropped() {
        let mut chat = Chat::new("c");
        chat.apply(ChiefNews::Line(step("n1", Role::Notice(1), "", "")));
        chat.apply(ChiefNews::Line(step("s1", Role::Chief, "", "")));
        chat.apply(ChiefNews::Line(step("s2", Role::Chief, "", "end_turn")));
        chat.apply(ChiefNews::Line(step("s1", Role::Chief, "", "tool_use")));
        assert_eq!(chat.lines.iter().map(|l| l.id.as_str()).collect::<Vec<_>>(), ["n1", "s2"]);
        assert_eq!(shape(&chat), ["1w1"]);
    }

    #[test]
    fn a_notice_counts_its_updates_as_the_tui_does() {
        let notice = "<system_reminder>\nLead updates\n- @a finished\n  - nested detail\n- You answered q3\n- @b asked\nNo message from the user started this turn: - not one\n</system_reminder>";
        assert_eq!(updates(notice), 2);
        let message: Message = serde_json::from_value(json!({"id": "s", "role": "assistant", "session_id": "c",
            "parts": [{"type": "finish", "data": {"reason": "end_turn", "time": 5}}]}))
        .unwrap();
        assert_eq!(line(&message).unwrap().finish, "end_turn");
    }

    #[test]
    fn a_silent_wake_whose_tools_failed_says_so_and_the_cap_counts_only_what_draws() {
        let mut chat = Chat::new("c");
        chat.apply(ChiefNews::Line(step("n1", Role::Notice(1), "", "")));
        chat.apply(ChiefNews::Line(step("s1", Role::Chief, "", "tool_use")));
        let failed: Message = serde_json::from_value(json!({"id": "t1", "role": "tool", "session_id": "c",
            "parts": [{"type": "tool_result", "data": {"tool_call_id": "x", "content": "boom", "is_error": true}}]}))
        .unwrap();
        chat.apply(ChiefNews::Line(line(&failed).unwrap()));
        chat.apply(ChiefNews::Line(step("s2", Role::Chief, "", "end_turn")));
        assert_eq!(shape(&chat), ["1w1f1"]);
        let ok: Message = serde_json::from_value(json!({"id": "t2", "role": "tool", "session_id": "c",
            "parts": [{"type": "tool_result", "data": {"tool_call_id": "y", "content": "fine"}}]}))
        .unwrap();
        assert!(line(&ok).is_none(), "results that worked aren't kept");

        let mut chat = Chat::new("c");
        chat.apply(ChiefNews::Line(step("u", Role::You, "hello", "")));
        let wake = |chat: &mut Chat, n: usize| {
            chat.apply(ChiefNews::Line(step(&format!("w{n}"), Role::Notice(1), "", "")));
            chat.apply(ChiefNews::Line(step(&format!("e{n}"), Role::Chief, "", "end_turn")));
        };
        for n in 0..MAX_LINES {
            wake(&mut chat, n);
        }
        assert!(chat.lines.front().is_some_and(|l| l.id == "u"), "wakes don't count against the prompts and replies kept");
        for n in MAX_LINES..MAX_HELD {
            wake(&mut chat, n);
        }
        assert_eq!(chat.lines.len(), MAX_HELD, "but all lines are capped");
    }
}
