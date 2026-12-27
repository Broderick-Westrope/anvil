use std::collections::{BTreeMap, BTreeSet};

use serde_json::json;

use crate::actions::{Call, Read};
use crate::api::{BranchAsk, BranchTask, BranchWindow, Message, Part, PartAppend, Run, SubagentCall};
use crate::app::State;
use crate::transcript::SessionNews;

mod fold;

pub use fold::*;

pub const READING_WHOLE: &str = "Output cut short; reading it whole…";

pub const UNREAD_WHOLE: &str = "Output cut short; the whole of it couldn't be read";

pub const TOO_OLD: &str = "This host is too old to show the timeline";

pub const BRIEF_LINES: usize = 3;

pub const LIMIT: usize = 200;

/// The most of a tool's output a held copy keeps while its row is shut: the host's
/// `maxWindowToolOutput`, so a streamed copy is cut as a window's is.
pub const SHUT_OUTPUT: usize = 4096;

/// The host's `maxWindowToolMetadata`, `maxWindowToolInput` and `maxWindowInputField`: a held
/// copy of a shut row drops bigger metadata, and keeps a bigger input's short fields.
const SHUT_METADATA: usize = 1024;
const SHUT_INPUT: usize = 4096;
const SHUT_INPUT_FIELD: usize = 512;

pub const CALL_SETTLE: f64 = 0.5;

pub const STEPS_EVERY: f64 = 5.0;

/// How long after each failed first read the newest window is read again, seconds; the last
/// repeats.
pub const RETRY_AFTER: [f64; 4] = [2.0, 5.0, 15.0, 30.0];

#[derive(Clone, Debug, Default)]
pub struct Timeline {
    pub lead: String,
    pub messages: Vec<Message>,
    pub runs: Vec<Run>,
    pub asks: BTreeMap<String, BranchAsk>,
    pub tasks: BTreeMap<String, BranchTask>,
    pub has_earlier: bool,
    pub loaded: bool,
    pub too_old: bool,
    pub followed: bool,
    pub reading: bool,
    pub reread_at: Option<f64>,
    pub questions: Vec<(i64, String)>,
    pub reading_earlier: bool,
    pub failed: bool,
    pub failures: usize,
    pub open: BTreeSet<String>,
    /// Messages being read whole, each with the `revision` its read went at.
    pub fetching: BTreeMap<String, u64>,
    pub specialists: BTreeMap<String, Steps>,
    pub version: u64,
    /// Counts streamed changes to held messages; `changed_at` is each message's latest, and
    /// `read_at` the count when the newest window's read went, so a read sent before a change
    /// doesn't undo it.
    pub revision: u64,
    pub changed_at: BTreeMap<String, u64>,
    pub read_at: u64,
}

#[derive(Clone, Debug, Default, PartialEq)]
pub struct Steps {
    pub messages: Vec<Message>,
    pub has_earlier: bool,
    pub loaded: bool,
    pub reading: bool,
    pub reading_earlier: bool,
    pub failed: bool,
    pub reread_at: Option<f64>,
    pub ticking: bool,
}

impl Timeline {
    pub fn new(lead: &str) -> Timeline {
        Timeline { lead: lead.to_string(), ..Timeline::default() }
    }

    pub fn take_newest(&mut self, window: BranchWindow) -> Vec<String> {
        let held = std::mem::take(&mut self.messages);
        let newer: BTreeSet<String> = self.changed_at.iter().filter(|(_, at)| **at > self.read_at).map(|(id, _)| id.clone()).collect();
        let (messages, kept_earlier, recut) = merge_newest(held, self.loaded, window.messages, &newer);
        if !kept_earlier {
            self.has_earlier = window.has_earlier;
        }
        self.take_asks(window.asks);
        self.take_tasks(window.tasks);
        self.messages = messages;
        self.too_old = window.runs.is_none();
        self.runs = window.runs.unwrap_or_default();
        self.loaded = true;
        recut
    }

    /// Prepends an older page, unless a newer window replaced the message it was read before.
    pub fn take_earlier(&mut self, before: &str, window: BranchWindow) {
        if self.messages.first().is_none_or(|m| m.id != before) {
            return;
        }
        self.messages = prepend(window.messages, std::mem::take(&mut self.messages));
        self.has_earlier = window.has_earlier;
        self.take_asks(window.asks);
        self.take_tasks(window.tasks);
        if let Some(runs) = window.runs {
            self.runs = runs;
        }
    }

    pub fn put(&mut self, mut message: Message) -> bool {
        if !self.holds_open(&message) {
            message.trimmed |= cut_outputs(&mut message);
        }
        let id = message.id.clone();
        let changed = self.put_held(message);
        if changed {
            self.streamed(&id);
        }
        changed
    }

    fn lacks_run(&self, message: &Message) -> bool {
        message.parts.iter().any(
            |part| matches!(part, Part::Injection(inj) if inj.kind == "resume" && !self.runs.iter().any(|run| run.call_id == inj.call_id)),
        )
    }

    fn holds_open(&self, message: &Message) -> bool {
        message.parts.iter().any(|part| match part {
            Part::ToolResult(r) => self.open.contains(&tool_key(&r.tool_call_id)),
            Part::ToolCall(call) => self.open.contains(&tool_key(&call.id)),
            _ => false,
        })
    }

    fn streamed(&mut self, id: &str) {
        self.revision += 1;
        self.changed_at.insert(id.to_string(), self.revision);
    }

    fn put_held(&mut self, mut message: Message) -> bool {
        match self.messages.iter_mut().find(|m| m.id == message.id) {
            Some(held) if message.call_id.is_empty() && !held.call_id.is_empty() => {
                message.call_id = held.call_id.clone();
                let changed = *held != message;
                *held = message;
                changed
            }
            Some(held) if *held == message => false,
            Some(held) => {
                *held = message;
                true
            }
            None => {
                self.messages.push(message);
                true
            }
        }
    }

    /// Lands streamed text in a held message's text part when it lines up with what the part
    /// holds, as the chief's conversation does; anything else waits for the message's update.
    pub fn append(&mut self, append: &PartAppend) -> bool {
        let Some(held) = self.messages.iter_mut().find(|m| m.id == append.message_id) else { return false };
        match held.parts.get_mut(append.part) {
            Some(Part::Text(text)) if text.len() == append.offset => {
                text.push_str(&append.text);
                self.streamed(&append.message_id);
                true
            }
            _ => false,
        }
    }

    fn delete(&mut self, id: &str) -> bool {
        let before = self.messages.len();
        self.messages.retain(|m| m.id != id);
        self.streamed(id);
        before != self.messages.len()
    }

    fn take_asks(&mut self, asks: Vec<BranchAsk>) {
        self.asks.extend(asks.into_iter().map(|ask| (ask.tool_call_id.clone(), ask)));
    }

    fn take_tasks(&mut self, tasks: Vec<BranchTask>) {
        self.tasks.extend(tasks.into_iter().map(|task| (task.tool_call_id.clone(), task)));
    }

    fn task_of_run(&self, call: &str) -> Option<&BranchTask> {
        self.tasks.values().find(|task| task.call_id == call)
    }

    fn changed(&mut self) {
        self.version += 1;
    }
}

/// `newer` names messages the stream changed after the window's read went, whose held copy (or
/// absence, once deleted) stands over the window's.
fn merge_newest(
    mut held: Vec<Message>,
    loaded: bool,
    mut window: Vec<Message>,
    newer: &BTreeSet<String>,
) -> (Vec<Message>, bool, Vec<String>) {
    window.retain(|m| !newer.contains(&m.id) || held.iter().any(|h| h.id == m.id));
    for message in window.iter_mut().filter(|m| newer.contains(&m.id)) {
        let Some(copy) = held.iter().find(|h| h.id == message.id) else { continue };
        let call_id = std::mem::take(&mut message.call_id);
        *message = copy.clone();
        if message.call_id.is_empty() {
            message.call_id = call_id;
        }
    }
    let mut recut = Vec::new();
    for message in window.iter_mut().filter(|m| m.trimmed) {
        let Some(whole) = held.iter().find(|h| h.id == message.id && !h.trimmed) else { continue };
        if whole.updated_at != message.updated_at || !whole.parts.iter().filter_map(same).eq(message.parts.iter().filter_map(same)) {
            recut.push(message.id.clone());
            continue;
        }
        let call_id = std::mem::take(&mut message.call_id);
        *message = whole.clone();
        if message.call_id.is_empty() {
            message.call_id = call_id;
        }
    }
    let first = window.first().map(|m| (m.id.clone(), m.created_at));
    let ids: BTreeSet<String> = window.iter().map(|m| m.id.clone()).collect();
    if loaded && !ids.is_empty() && !held.iter().any(|m| ids.contains(&m.id)) {
        held.clear();
    }
    let split = match &first {
        Some((id, at)) => held.iter().position(|m| &m.id == id).unwrap_or_else(|| held.iter().take_while(|m| m.created_at < *at).count()),
        None => held.len(),
    };
    let (mut older, mut newer) = (Vec::new(), Vec::new());
    for (at, message) in held.into_iter().enumerate().filter(|(_, m)| !ids.contains(&m.id)) {
        if at < split { older.push(message) } else { newer.push(message) }
    }
    let kept_earlier = loaded && !older.is_empty();
    (older.into_iter().chain(window).chain(newer).collect(), kept_earlier, recut)
}

/// What a cut copy must share with a held whole one for the whole one to stand: its text and
/// which tool calls and results it holds, how they ended.
fn same(part: &Part) -> Option<(u8, &str, &str, bool)> {
    match part {
        Part::Text(text) => Some((0, text, "", false)),
        Part::ToolCall(call) => Some((1, &call.id, &call.name, call.finished)),
        Part::ToolResult(r) => Some((2, &r.tool_call_id, &r.name, r.is_error)),
        _ => None,
    }
}

fn cut_outputs(message: &mut Message) -> bool {
    let mut cut = false;
    for part in &mut message.parts {
        match part {
            Part::ToolResult(r) => {
                if r.content.len() > SHUT_OUTPUT {
                    truncate_at_char(&mut r.content, SHUT_OUTPUT);
                    cut = true;
                }
                if r.metadata.len() > SHUT_METADATA {
                    r.metadata.clear();
                    cut = true;
                }
            }
            Part::ToolCall(call) if call.input.len() > SHUT_INPUT => {
                call.input = cut_input(&call.input, if call.name == "ask_chief" { "question" } else { "" });
                cut = true;
            }
            _ => {}
        }
    }
    cut
}

fn truncate_at_char(text: &mut String, max: usize) {
    let at = (0..=max).rev().find(|at| text.is_char_boundary(*at)).unwrap_or(0);
    text.truncate(at);
}

/// The host's `trimInput`: each field but `keep` whose JSON is over `SHUT_INPUT_FIELD` bytes
/// is cut, a string to that many bytes and an array or object emptied.
fn cut_input(input: &str, keep: &str) -> String {
    let Ok(serde_json::Value::Object(mut fields)) = serde_json::from_str(input) else { return "{}".into() };
    for (_, value) in fields.iter_mut().filter(|(key, _)| *key != keep) {
        if value.to_string().len() <= SHUT_INPUT_FIELD {
            continue;
        }
        match value {
            serde_json::Value::String(text) => truncate_at_char(text, SHUT_INPUT_FIELD),
            serde_json::Value::Array(items) => items.clear(),
            serde_json::Value::Object(inner) => inner.clear(),
            _ => {}
        }
    }
    serde_json::Value::Object(fields).to_string()
}

fn prepend(earlier: Vec<Message>, mut held: Vec<Message>) -> Vec<Message> {
    let ids: BTreeSet<&str> = held.iter().map(|m| m.id.as_str()).collect();
    let mut out: Vec<Message> = earlier.into_iter().filter(|m| !ids.contains(m.id.as_str())).collect();
    out.append(&mut held);
    out
}

impl State {
    fn timeline_lead(&self) -> Option<(String, String, bool)> {
        let lead = self.page_lead()?;
        let followed = self.followed_lead().is_some_and(|(id, _)| id == lead.session_id);
        Some((lead.session_id.clone(), lead.chief_session_id.clone(), followed))
    }

    fn lead_questions(&self, lead: &str) -> Vec<(i64, String)> {
        let mut questions: Vec<(i64, String)> =
            self.model.questions().filter(|q| q.lead_id == lead).map(|q| (q.question_id, q.state.clone())).collect();
        questions.sort();
        questions
    }

    fn read_window(&mut self, lead: &str, chief: &str, before: Option<String>) -> bool {
        let Some(socket) = self.model.chief_socket(chief) else { return false };
        let mut params = json!({"session_id": lead, "limit": LIMIT});
        if let Some(before) = &before {
            params["before"] = json!(before);
        }
        self.actions.read(Call { socket, method: "message.branch_path".into(), params }, Read::Timeline { lead: lead.to_string(), before });
        true
    }

    fn read_newest(&mut self, lead: &str, chief: &str) -> bool {
        let reading = self.read_window(lead, chief, None);
        if let Some(t) = self.timeline.as_mut().filter(|t| reading && t.lead == lead) {
            t.read_at = t.revision;
        }
        reading
    }

    pub fn read_timeline(&mut self) -> bool {
        let want = self.timeline_lead();
        let mut changed = false;
        if self.timeline.as_ref().map(|t| &t.lead) != want.as_ref().map(|(lead, ..)| lead) {
            changed = self.timeline.take().is_some();
        }
        let Some((lead, chief, followed)) = want else { return changed };
        let questions = self.lead_questions(&lead);
        let clock = self.clock;
        if let Some(t) = self.timeline.as_mut()
            && t.questions != questions
        {
            (t.questions, t.reread_at) = (questions.clone(), Some(clock + CALL_SETTLE));
            let model = &self.model;
            for ask in t.asks.values_mut() {
                if let Some(q) = model.question(ask.question_id).filter(|q| q.lead_id == lead && q.state != ask.state) {
                    (ask.state, ask.answer) = (q.state.clone(), q.answer.clone());
                    changed = true;
                }
            }
            if changed {
                t.changed();
            }
        }
        if !self.dwelt() || (followed && !self.followed.following(&lead)) {
            return changed;
        }
        if let Some(t) = &self.timeline {
            let settled = t.reread_at.is_some_and(|at| self.clock >= at);
            if t.reading || (t.followed == followed && !settled) {
                return changed;
            }
            let reading = self.read_newest(&lead, &chief);
            let t = self.timeline.as_mut().expect("held");
            (t.reading, t.followed) = (reading, followed);
            t.reread_at = None;
            if !t.loaded {
                t.changed();
                return true;
            }
            return changed;
        }
        let mut timeline = Timeline::new(&lead);
        if !self.read_window(&lead, &chief, None) {
            return changed;
        }
        timeline.reading = true;
        timeline.followed = followed;
        timeline.questions = questions;
        self.timeline = Some(timeline);
        true
    }

    /// Reads the newest window again now, after a failed first read.
    pub fn retry_timeline(&mut self) {
        let clock = self.clock;
        if let Some(t) = self.timeline.as_mut().filter(|t| t.failed && !t.reading) {
            t.reread_at = Some(clock);
            self.read_timeline();
        }
    }

    pub fn timeline_due(&self) -> Option<f64> {
        let t = self.timeline.as_ref()?;
        let steps = t.specialists.values().filter(|steps| !steps.reading).filter_map(|steps| steps.reread_at);
        t.reread_at.filter(|_| !t.reading).into_iter().chain(steps).min_by(f64::total_cmp)
    }

    pub(crate) fn timeline_call(&mut self, call: &SubagentCall) {
        let clock = self.clock;
        let Some(t) = self.timeline.as_mut() else { return };
        let unnamed = call.parent_id == t.lead && t.task_of_run(&call.call_id).is_none();
        if t.lead == call.session_id || unnamed {
            t.reread_at = Some(clock + CALL_SETTLE);
        }
        if !call.state.is_empty()
            && let Some(task) = t.tasks.values_mut().find(|task| task.call_id == call.call_id)
        {
            task.state = call.state.clone();
        }
        if let Some(steps) = t.specialists.get_mut(&call.call_id) {
            (steps.reread_at, steps.ticking) = (Some(clock + CALL_SETTLE), false);
        }
    }

    pub fn reread_steps(&mut self) -> bool {
        let clock = self.clock;
        let Some(t) = self.timeline.as_mut() else { return false };
        let mut due: Vec<BranchTask> = Vec::new();
        let mut changed = false;
        for task in t.tasks.values() {
            let open = t.open.contains(&tool_key(&task.tool_call_id));
            match t.specialists.get_mut(&task.call_id) {
                None if open => {
                    t.specialists.insert(task.call_id.clone(), Steps::default());
                    due.push(task.clone());
                    changed = true;
                }
                Some(steps) if !steps.reading && steps.reread_at.is_some_and(|at| clock >= at) => {
                    let lapsed = !open || (steps.ticking && task.state != RUNNING);
                    steps.reread_at = None;
                    if !lapsed {
                        due.push(task.clone());
                    }
                }
                _ => {}
            }
        }
        if due.is_empty() {
            return changed;
        }
        let lead = t.lead.clone();
        let socket = self.timeline_lead().and_then(|(_, chief, _)| self.model.chief_socket(&chief));
        for task in due {
            let reading = socket.clone().is_some_and(|socket| {
                self.read_steps(socket, &lead, &task, None);
                true
            });
            if let Some(steps) = self.timeline.as_mut().and_then(|t| t.specialists.get_mut(&task.call_id)) {
                steps.reading = reading;
                steps.failed |= !reading && steps.messages.is_empty();
            }
        }
        if let Some(t) = self.timeline.as_mut() {
            t.changed();
        }
        true
    }

    fn read_steps(&mut self, socket: String, lead: &str, task: &BranchTask, before: Option<String>) {
        let mut params = json!({"session_id": task.session_id, "call_id": task.call_id, "limit": LIMIT});
        if let Some(before) = &before {
            params["before"] = json!(before);
        }
        let read = Read::Steps { lead: lead.to_string(), session: task.session_id.clone(), call: task.call_id.clone(), before };
        self.actions.read(Call { socket, method: "message.branch_path".into(), params }, read);
    }

    pub fn show_earlier_steps(&mut self, call: &str) {
        let Some(t) = self.timeline.as_ref() else { return };
        let Some(task) = t.task_of_run(call).cloned() else { return };
        let Some(steps) = t.specialists.get(call).filter(|steps| steps.has_earlier && !steps.reading_earlier) else { return };
        let Some(oldest) = steps.messages.first().map(|m| m.id.clone()) else { return };
        let lead = t.lead.clone();
        let Some(socket) = self.timeline_lead().and_then(|(_, chief, _)| self.model.chief_socket(&chief)) else { return };
        self.read_steps(socket, &lead, &task, Some(oldest));
        if let Some(t) = self.timeline.as_mut()
            && let Some(steps) = t.specialists.get_mut(call)
        {
            steps.reading_earlier = true;
            t.changed();
        }
    }

    pub fn show_earlier(&mut self) {
        let Some((lead, chief, _)) = self.timeline_lead() else { return };
        let Some(t) = self.timeline.as_ref().filter(|t| t.lead == lead && t.has_earlier && !t.reading_earlier) else { return };
        let Some(oldest) = t.messages.first().map(|m| m.id.clone()) else { return };
        if self.read_window(&lead, &chief, Some(oldest)) {
            let t = self.timeline.as_mut().expect("held");
            t.reading_earlier = true;
            t.changed();
        }
    }

    pub fn timeline_arrived(&mut self, lead: &str, before: Option<String>, window: Option<BranchWindow>) -> bool {
        let Some(t) = self.timeline.as_mut().filter(|t| t.lead == lead) else { return false };
        match (before, window) {
            (None, Some(window)) => {
                let seq = window.seq.clone();
                t.reading = false;
                (t.failed, t.failures) = (false, 0);
                let recut = t.take_newest(window);
                t.changed();
                self.follow_from(lead, &seq);
                self.fetch_whole_open(recut);
                return true;
            }
            (None, None) => {
                t.reading = false;
                t.failed = !t.loaded;
                t.reread_at = Some(self.clock + RETRY_AFTER[t.failures.min(RETRY_AFTER.len() - 1)]);
                t.failures += 1;
            }
            (Some(before), window) => {
                t.reading_earlier = false;
                if let Some(window) = window {
                    t.take_earlier(&before, window);
                }
            }
        }
        t.changed();
        true
    }

    pub(crate) fn timeline_news(&mut self, lead: &str, news: &SessionNews) -> bool {
        let reread = matches!(news, SessionNews::Snapshot { again: true, .. });
        if let SessionNews::Call(call) = news {
            self.timeline_call(call);
        }
        let clock = self.clock;
        let Some(t) = self.timeline.as_mut().filter(|t| t.lead == lead) else { return false };
        let changed = match news {
            SessionNews::Message(_, message) => {
                if t.lacks_run(message) {
                    t.reread_at = Some(clock + CALL_SETTLE);
                }
                t.put((**message).clone())
            }
            SessionNews::Append(append) => t.append(append),
            SessionNews::Deleted(id) => t.delete(id),
            SessionNews::Snapshot { .. } | SessionNews::Call(_) => false,
        };
        if changed {
            t.changed();
        }
        if reread && t.reading {
            t.reread_at = Some(self.clock);
        } else if reread {
            let chief = self.timeline_lead().map(|(_, chief, _)| chief).unwrap_or_default();
            let reading = self.read_newest(lead, &chief);
            if let Some(t) = self.timeline.as_mut() {
                t.reading = reading;
            }
        }
        changed
    }

    pub fn toggle_fold(&mut self, key: &str) {
        let Some(t) = self.timeline.as_mut() else { return };
        if !t.open.remove(key) {
            t.open.insert(key.to_string());
        }
        t.changed();
    }

    pub fn toggle_tool(&mut self, call_id: &str) {
        let key = tool_key(call_id);
        self.toggle_fold(&key);
        let Some(t) = self.timeline.as_ref().filter(|t| t.open.contains(&key)) else { return };
        let held = || t.messages.iter().chain(t.specialists.values().flat_map(|steps| &steps.messages));
        let holds = |m: &Message| {
            m.parts.iter().any(|part| match part {
                Part::ToolResult(r) => r.tool_call_id == call_id,
                Part::ToolCall(call) => call.id == call_id,
                _ => false,
            })
        };
        let whole: Vec<String> =
            held().filter(|m| m.trimmed && holds(m)).map(|m| m.id.clone()).filter(|id| !t.fetching.contains_key(id)).collect();
        let clock = self.clock;
        let t = self.timeline.as_mut().expect("held");
        if let Some(task) = t.tasks.get(call_id)
            && let Some(steps) = t.specialists.get_mut(&task.call_id).filter(|steps| !steps.reading)
            && (task.state == RUNNING || steps.failed)
        {
            (steps.reread_at, steps.ticking) = (Some(clock), task.state == RUNNING);
        }
        self.fetch_whole(whole);
        self.reread_steps();
    }

    fn fetch_whole_open(&mut self, ids: Vec<String>) {
        let Some(t) = self.timeline.as_ref() else { return };
        let open = |id: &str| t.open.contains(&tool_key(id));
        let holds_open = |m: &Message| {
            m.parts.iter().any(|part| match part {
                Part::ToolResult(r) => open(&r.tool_call_id),
                Part::ToolCall(call) => open(&call.id),
                _ => false,
            })
        };
        let held = || t.messages.iter().chain(t.specialists.values().flat_map(|steps| &steps.messages));
        let due: Vec<String> =
            ids.into_iter().filter(|id| !t.fetching.contains_key(id) && held().any(|m| &m.id == id && holds_open(m))).collect();
        self.fetch_whole(due);
    }

    fn fetch_whole(&mut self, ids: Vec<String>) {
        let Some(t) = self.timeline.as_ref() else { return };
        let lead = t.lead.clone();
        let Some(socket) = self.timeline_lead().and_then(|(_, chief, _)| self.model.chief_socket(&chief)) else { return };
        for id in ids {
            let call = Call { socket: socket.clone(), method: "message.get".into(), params: json!({"id": id}) };
            self.actions.read(call, Read::Whole { lead: lead.clone(), id: id.clone() });
            if let Some(t) = self.timeline.as_mut() {
                t.fetching.insert(id, t.revision);
            }
        }
    }

    pub fn steps_arrived(&mut self, lead: &str, call: &str, before: Option<String>, window: Option<BranchWindow>) -> bool {
        let clock = self.clock;
        let Some(t) = self.timeline.as_mut().filter(|t| t.lead == lead) else { return false };
        let running = t.task_of_run(call).is_some_and(|task| task.state == RUNNING);
        let Some(steps) = t.specialists.get_mut(call) else { return false };
        let mut recut = Vec::new();
        match (before, window) {
            (None, window) => {
                steps.reading = false;
                match window {
                    Some(window) => {
                        let held = std::mem::take(&mut steps.messages);
                        let (messages, kept_earlier, cut) = merge_newest(held, steps.loaded, window.messages, &BTreeSet::new());
                        if !kept_earlier {
                            steps.has_earlier = window.has_earlier;
                        }
                        (steps.messages, steps.loaded, steps.failed) = (messages, true, false);
                        recut = cut;
                    }
                    None => steps.failed = steps.messages.is_empty(),
                }
                if running && steps.reread_at.is_none() {
                    (steps.reread_at, steps.ticking) = (Some(clock + STEPS_EVERY), true);
                }
            }
            (Some(before), window) => {
                steps.reading_earlier = false;
                if let Some(window) = window.filter(|_| steps.messages.first().is_some_and(|m| m.id == before)) {
                    steps.messages = prepend(window.messages, std::mem::take(&mut steps.messages));
                    steps.has_earlier = window.has_earlier;
                }
            }
        }
        t.changed();
        self.fetch_whole_open(recut);
        true
    }

    pub fn whole_arrived(&mut self, lead: &str, id: &str, message: Option<Message>) -> bool {
        let Some(t) = self.timeline.as_mut().filter(|t| t.lead == lead) else { return false };
        let sent_at = t.fetching.remove(id).unwrap_or_default();
        let changed_since = t.changed_at.get(id).is_some_and(|at| *at > sent_at);
        if let Some(mut message) = message
            && let Some(held) =
                t.messages.iter_mut().chain(t.specialists.values_mut().flat_map(|steps| &mut steps.messages)).find(|m| m.id == id)
            && !changed_since
            && held.updated_at <= message.updated_at
        {
            message.trimmed = false;
            if message.call_id.is_empty() {
                message.call_id = std::mem::take(&mut held.call_id);
            }
            *held = message;
        }
        t.changed();
        true
    }
}

const RUNNING: &str = "running";

pub fn tool_key(call_id: &str) -> String {
    format!("tool:{call_id}")
}

#[cfg(test)]
mod tests {
    use serde_json::{Value, json};

    use super::fold::starts_turn;
    use super::*;
    use crate::api::{Injection, ToolCall, ToolResult};

    fn msg(id: &str, role: &str, kind: &str, secs: i64, parts: Vec<Value>) -> Message {
        serde_json::from_value(json!({"id": id, "role": role, "message_type": kind, "session_id": "lead-tally",
            "created_at": secs, "updated_at": secs, "parts": parts}))
        .unwrap()
    }

    fn text(t: &str) -> Value {
        json!({"type": "text", "data": {"text": t}})
    }

    fn call(id: &str, name: &str, input: Value) -> Value {
        json!({"type": "tool_call", "data": {"id": id, "name": name, "input": input.to_string(), "finished": true}})
    }

    fn result(id: &str, name: &str, content: &str, error: bool, at: i64) -> Value {
        json!({"type": "tool_result", "data": {"tool_call_id": id, "name": name, "content": content, "is_error": error, "finished_at": at}})
    }

    fn finish(reason: &str) -> Value {
        json!({"type": "finish", "data": {"reason": reason}})
    }

    fn injection(source: &str, kind: &str, t: &str, call_id: &str) -> Message {
        let mut message = msg(
            &format!("inj-{call_id}-{kind}"),
            "user",
            "subagent_injection",
            2_000,
            vec![
                text(&format!("<injected_message source=\"{source}\">{t}</injected_message>")),
                json!({"type": "injection", "data": {"source": source, "kind": kind, "text": t, "call_id": call_id}}),
            ],
        );
        message.call_id = call_id.to_string();
        message
    }

    fn in_run(messages: Vec<Message>, call_id: &str) -> Vec<Message> {
        messages.into_iter().map(|m| Message { call_id: call_id.to_string(), ..m }).collect()
    }

    fn brief() -> Message {
        msg("m1", "user", "message", 1_000, vec![text("Add a lint rule for tally's gates\n\nKeep it a warning.")])
    }

    fn run(call_id: &str, at: i64) -> Run {
        Run { call_id: call_id.into(), kind: "new".into(), state: "completed".into(), created_at: at, ..Run::default() }
    }

    fn texts(items: &[Item]) -> Vec<String> {
        items
            .iter()
            .map(|item| match item {
                Item::Prompt { who, text, .. } => format!("{}: {text}", who.word()),
                Item::Notice { text, .. } => format!("notice: {text}"),
                Item::Text { text, .. } => format!("text: {text}"),
                Item::Tool(tool) => format!("{}{}", tool.call.name, if tool.running { " (running)" } else { "" }),
            })
            .collect()
    }

    fn finished_run() -> Vec<Message> {
        vec![
            brief(),
            msg(
                "m2",
                "assistant",
                "message",
                1_010,
                vec![text("Looking at the gates."), call("c1", "view", json!({"file_path": "/w/tally/gates.go"})), finish("tool_use")],
            ),
            msg("m3", "tool", "message", 1_011, vec![result("c1", "view", "package gates", false, 1_011_000)]),
            msg(
                "m4",
                "assistant",
                "message",
                1_020,
                vec![call("c2", "bash", json!({"command": "go test ./...", "description": "Run the tests"})), finish("tool_use")],
            ),
            msg("m5", "tool", "message", 1_100, vec![result("c2", "bash", "FAIL", true, 1_130_000)]),
            msg("m6", "assistant", "message", 1_131, vec![text("Added the rule as a warning."), finish("end_turn")]),
        ]
    }

    #[test]
    fn turns_start_where_gos_starts_turn_says() {
        #[derive(serde::Deserialize)]
        struct Case {
            name: String,
            prev: Message,
            cur: Message,
            want: bool,
        }
        let path = concat!(env!("CARGO_MANIFEST_DIR"), "/../internal/message/testdata/turn_starts.json");
        let cases: Vec<Case> = serde_json::from_str(&std::fs::read_to_string(path).unwrap()).unwrap();
        assert!(!cases.is_empty());
        let wrong: Vec<&str> = cases.iter().filter(|c| starts_turn(&c.prev, &c.cur) != c.want).map(|c| c.name.as_str()).collect();
        assert!(wrong.is_empty(), "differs from Go's message.StartsTurn: {wrong:?}");
    }

    #[test]
    fn the_shut_row_limits_match_the_hosts_window_limits() {
        let go =
            std::fs::read_to_string(concat!(env!("CARGO_MANIFEST_DIR"), "/../internal/workspace/apiserver/message_window.go")).unwrap();
        for (name, ours) in [
            ("maxWindowToolOutput", SHUT_OUTPUT),
            ("maxWindowToolMetadata", SHUT_METADATA),
            ("maxWindowToolInput", SHUT_INPUT),
            ("maxWindowInputField", SHUT_INPUT_FIELD),
        ] {
            assert_eq!(crate::api::go_decl(&go, name), Some(format!("= {ours}")), "{name}");
        }
    }

    #[test]
    fn a_turn_folds_everything_before_its_latest_text() {
        let messages = finished_run();
        let turns = turns(&messages, &[], true, false);
        assert_eq!(turns.len(), 1);
        let turn = &turns[0];
        assert_eq!(turn.key, "m1");
        assert_eq!(texts(&turn.head), ["Brief: Add a lint rule for tally's gates\n\nKeep it a warning."]);
        assert_eq!(texts(&turn.folded), ["text: Looking at the gates.", "view", "bash"]);
        assert_eq!(
            turn.reply.as_ref().map(|r| texts(std::slice::from_ref(r))),
            Some(vec!["text: Added the rule as a warning.".to_string()])
        );
        assert!(turn.after.is_empty());
        let counts = turn.counts.clone().expect("a fold");
        assert_eq!((counts.tools, counts.agents, counts.failed, counts.running), (1 + 1, 0, 1, 0));
        assert_eq!(counts.duration_ms, 131_000, "to the reply");
    }

    #[test]
    fn rows_after_the_latest_text_stay_visible_and_run_while_the_lead_does() {
        let messages = vec![
            brief(),
            msg("m2", "assistant", "message", 1_010, vec![call("c1", "glob", json!({"pattern": "**/*.go"})), finish("tool_use")]),
            msg("m3", "tool", "message", 1_011, vec![result("c1", "glob", "gates.go", false, 0)]),
            msg("m4", "assistant", "message", 1_020, vec![text("Running the tests."), call("c2", "bash", json!({"command": "go test"}))]),
        ];
        let turn = &turns(&messages, &[], true, true)[0];
        assert_eq!(texts(&turn.folded), ["glob"]);
        assert_eq!(texts(&turn.after), ["bash (running)"]);
        assert_eq!(turn.counts.as_ref().map(|c| c.running), Some(0), "the running row isn't folded");
        let stopped = &turns(&messages, &[], true, false)[0];
        assert_eq!(texts(&stopped.after), ["bash"], "a call whose lead stopped doesn't run");
    }

    #[test]
    fn a_window_that_starts_mid_turn_folds_before_its_latest_text_and_says_earlier_steps_are_unloaded() {
        let messages = finished_run();
        let turns = turns(&messages[1..], &[], false, false);
        assert_eq!(turns.len(), 1);
        let turn = &turns[0];
        assert!(turn.head.is_empty());
        assert_eq!(texts(&turn.folded), ["text: Looking at the gates.", "view", "bash"]);
        assert!(turn.reply.is_some());
        let parts = turn.counts.as_ref().expect("a fold").parts();
        assert_eq!(parts.last(), Some(&("earlier steps not loaded".to_string(), false)), "{parts:?}");
    }

    #[test]
    fn a_window_that_opens_on_an_injection_folds_it_as_mid_turn() {
        let run = finished_run();
        let mut messages = vec![injection("human", "steer", "Skip the vendored gates", "")];
        messages.extend(run[3..].iter().cloned());
        let turns = turns(&messages, &[], false, false);
        assert_eq!(turns.len(), 1);
        let turn = &turns[0];
        assert!(turn.head.is_empty(), "not a turn's start: {:?}", texts(&turn.head));
        assert_eq!(texts(&turn.folded), ["You: Skip the vendored gates", "bash"]);
        let parts = turn.counts.as_ref().expect("a fold").parts();
        assert_eq!(parts.last(), Some(&(UNLOADED.to_string(), false)), "{parts:?}");
        let whole = super::turns(&messages, &[], true, false);
        assert_eq!(texts(&whole[0].head), ["You: Skip the vendored gates"], "the session's own first message starts a turn");
    }

    #[test]
    fn opening_or_reading_in_one_turn_leaves_the_others_versions_alone() {
        let mut messages = finished_run();
        messages.push(injection("orchestrator", "follow_up", "Also cover ferry", "call-1"));
        messages.push(msg(
            "m7",
            "assistant",
            "message",
            2_010,
            vec![call("c7", "bash", json!({"command": "go test"})), finish("tool_use")],
        ));
        messages.push(msg("m8", "tool", "message", 2_011, vec![result("c7", "bash", "ok", false, 2_011_000)]));
        messages.push(msg("m9", "assistant", "message", 2_020, vec![text("Covered ferry."), finish("end_turn")]));
        let t = Timeline { messages, ..Timeline::new("lead-tally") };
        let versions =
            |t: &Timeline| -> Vec<u64> { turns(&t.messages, &[], true, false).iter().map(|turn| turn_version(turn, t)).collect() };
        let before = versions(&t);
        assert_eq!(before.len(), 2);
        let second = turns(&t.messages, &[], true, false)[1].key.to_string();
        let mut opened = t.clone();
        opened.open.extend([format!("turn:{second}"), tool_key("c7")]);
        opened.fetching.insert("m8".into(), 0);
        let after = versions(&opened);
        assert_eq!(before[0], after[0], "the first turn is reused");
        assert_ne!(before[1], after[1], "the opened turn builds again");
    }

    #[test]
    fn a_streamed_message_changes_only_its_own_turns_version() {
        let mut messages = finished_run();
        messages.push(injection("orchestrator", "follow_up", "Also cover ferry", "call-1"));
        messages.push(msg("m7", "assistant", "message", 2_010, vec![text("Covering ferry")]));
        let t = Timeline { messages: messages.clone(), ..Timeline::new("lead-tally") };
        let before: Vec<u64> = turns(&t.messages, &[], true, true).iter().map(|turn| turn_version(turn, &t)).collect();
        let mut grown = t.clone();
        grown.put(msg("m7", "assistant", "message", 2_010, vec![text("Covering ferry, and tidepool")]));
        let after: Vec<u64> = turns(&grown.messages, &[], true, true).iter().map(|turn| turn_version(turn, &grown)).collect();
        assert_eq!(before.len(), 2);
        assert_eq!(before[0], after[0], "the first turn is reused");
        assert_ne!(before[1], after[1], "the streamed turn builds again");
    }

    #[test]
    fn an_edit_of_the_same_length_in_the_same_second_changes_its_turns_version() {
        let mut messages = finished_run();
        messages.push(msg("m7", "assistant", "message", 2_010, vec![text("Covering ferry")]));
        let t = Timeline { messages, ..Timeline::new("lead-tally") };
        let version = |t: &Timeline| turns(&t.messages, &[], true, true).iter().map(|turn| turn_version(turn, t)).next_back();
        let mut edited = t.clone();
        edited.put(msg("m7", "assistant", "message", 2_010, vec![text("Covering tally")]));
        assert_ne!(version(&t), version(&edited));
    }

    #[test]
    fn a_streamed_copy_keeps_the_run_its_windowed_copy_named() {
        let mut t = Timeline { messages: in_run(finished_run(), "call-1"), ..Timeline::new("lead-tally") };
        let streamed = msg("m6", "assistant", "message", 1_131, vec![text("Added the rule as an error."), finish("end_turn")]);
        assert!(t.put(streamed));
        let held = t.messages.iter().find(|m| m.id == "m6").unwrap();
        assert_eq!(held.call_id, "call-1");
        assert_eq!(held.parts[0], Part::Text("Added the rule as an error.".into()));
    }

    #[test]
    fn a_streamed_output_is_cut_as_a_window_cuts_it_unless_its_row_is_open() {
        let long = format!("{}é", "x".repeat(4095));
        let output = || msg("m3", "tool", "message", 1_011, vec![result("c1", "bash", &long, false, 0)]);
        let content = |t: &Timeline| match &t.messages[0].parts[0] {
            Part::ToolResult(r) => r.content.clone(),
            other => panic!("{other:?}"),
        };
        let mut shut = Timeline::new("lead-tally");
        shut.put(output());
        assert_eq!(content(&shut), "x".repeat(4095), "cut before the character that crosses 4096 bytes");
        assert!(shut.messages[0].trimmed, "so opening it reads it whole");
        let mut open = Timeline::new("lead-tally");
        open.open.insert(tool_key("c1"));
        open.put(output());
        assert_eq!(content(&open), long);
        assert!(!open.messages[0].trimmed);
    }

    #[test]
    fn a_streamed_outputs_big_metadata_is_dropped_as_a_window_drops_it() {
        let mut part = result("c1", "edit", "Edited", false, 0);
        part["data"]["metadata"] = json!("m".repeat(1025));
        let mut t = Timeline::new("lead-tally");
        t.put(msg("m3", "tool", "message", 1_011, vec![part]));
        assert!(matches!(&t.messages[0].parts[0], Part::ToolResult(r) if r.metadata.is_empty()));
        assert!(t.messages[0].trimmed);
        let mut small = result("c2", "bash", "ok", false, 0);
        small["data"]["metadata"] = json!("m".repeat(1024));
        t.put(msg("m4", "tool", "message", 1_012, vec![small]));
        assert!(matches!(&t.messages[1].parts[0], Part::ToolResult(r) if r.metadata.len() == 1024));
        assert!(!t.messages[1].trimmed);
    }

    #[test]
    fn a_streamed_calls_big_input_keeps_its_short_fields_as_a_window_does() {
        let input = json!({"file_path": "/w/a.go", "content": format!("{}é{}", "x".repeat(511), "y".repeat(5000)),
            "edits": vec!["e".repeat(600)], "opts": {"k": "v".repeat(600)}, "n": 3});
        let mut t = Timeline::new("lead-tally");
        t.put(msg("m2", "assistant", "message", 1_010, vec![call("c1", "write", input)]));
        let Part::ToolCall(held) = &t.messages[0].parts[0] else { panic!() };
        let got: Value = serde_json::from_str(&held.input).unwrap();
        assert_eq!(got, json!({"file_path": "/w/a.go", "content": "x".repeat(511), "edits": [], "opts": {}, "n": 3}));
        assert!(t.messages[0].trimmed);
    }

    #[test]
    fn a_streamed_ask_keeps_its_question_whole() {
        let question = "q".repeat(5000);
        let mut t = Timeline::new("lead-tally");
        t.put(msg("m2", "assistant", "message", 1_010, vec![call("c1", "ask_chief", json!({"question": question}))]));
        let Part::ToolCall(held) = &t.messages[0].parts[0] else { panic!() };
        assert_eq!(serde_json::from_str::<Value>(&held.input).unwrap(), json!({"question": question}));
    }

    #[test]
    fn a_streamed_calls_small_input_is_kept_whole() {
        let input = json!({"command": "c".repeat(4000)});
        let mut t = Timeline::new("lead-tally");
        t.put(msg("m2", "assistant", "message", 1_010, vec![call("c1", "bash", input.clone())]));
        let Part::ToolCall(held) = &t.messages[0].parts[0] else { panic!() };
        assert_eq!(held.input, input.to_string());
        assert!(!t.messages[0].trimmed);
    }

    #[test]
    fn a_turn_with_nothing_before_its_text_folds_nothing() {
        let messages = vec![brief(), msg("m2", "assistant", "message", 1_010, vec![text("Done already."), finish("end_turn")])];
        let turn = &turns(&messages, &[], true, false)[0];
        assert!(turn.folded.is_empty());
        assert_eq!(turn.counts, None);
    }

    #[test]
    fn a_steer_mid_run_stays_in_its_turn_and_is_labelled_brodies() {
        let mut messages = in_run(finished_run(), "call-1");
        messages.insert(3, injection("human", "steer", "Skip the vendored gates", "call-1"));
        let turns = turns(&messages, &[], true, false);
        assert_eq!(turns.len(), 1);
        assert!(texts(&turns[0].folded).contains(&"You: Skip the vendored gates".to_string()), "{:?}", texts(&turns[0].folded));
    }

    #[test]
    fn an_injection_after_an_ended_run_starts_a_turn() {
        let mut messages = finished_run();
        messages.push(injection("orchestrator", "follow_up", "Also cover ferry", "call-1"));
        messages.push(msg("m7", "assistant", "message", 2_010, vec![text("Covered ferry."), finish("end_turn")]));
        let turns = turns(&messages, &[], true, false);
        assert_eq!(turns.len(), 2);
        assert_eq!(texts(&turns[1].head), ["The chief: Also cover ferry"]);
        assert_eq!(turns[1].marker, None, "a follow-up isn't a run");
    }

    #[test]
    fn the_brief_opens_run_1_and_a_matching_resume_opens_the_next() {
        let mut messages = in_run(finished_run(), "call-1");
        messages.push(injection("orchestrator", "resume", "Promote the rule to an error\nonce the backlog is under five", "call-2"));
        messages.push(msg("m7", "assistant", "message", 2_010, vec![text("Promoted."), finish("end_turn")]));
        let runs = [run("call-1", 1_000), run("call-2", 2_005)];
        let turns = turns(&messages, &runs, true, false);
        assert_eq!(turns.len(), 2);
        assert_eq!(turns[0].marker, Some(Marker { run: 1, by: None, at: 1_000_000, line: String::new(), continued: false }));
        assert_eq!(turns[1].marker, Some(Marker { run: 2, by: Some(Opener::Chief), at: 2_005_000, line: String::new(), continued: false }));
        assert_eq!(texts(&turns[1].head), ["The chief: Promote the rule to an error\nonce the backlog is under five"]);
    }

    #[test]
    fn a_window_that_starts_mid_run_heads_it_as_continued() {
        let messages = in_run(finished_run(), "call-2");
        let runs = [run("call-1", 1_000), run("call-2", 1_005)];
        let turns = turns(&messages[1..], &runs, false, false);
        let marker = turns[0].marker.clone().expect("a marker");
        assert_eq!((marker.run, marker.by, marker.continued), (2, None, true));
        assert_eq!(marker.heading("14:02"), "Run 2 (continued)");
    }

    #[test]
    fn a_new_call_without_a_resume_prompt_still_opens_its_run() {
        let mut messages = in_run(finished_run(), "call-1");
        let mut retry = in_run(
            vec![
                msg("r1", "user", "message", 3_000, vec![text("Carry on from where the host restarted.")]),
                msg("r2", "assistant", "message", 3_010, vec![text("Carried on."), finish("end_turn")]),
            ],
            "call-2",
        );
        messages.append(&mut retry);
        let runs = [run("call-1", 1_000), run("call-2", 2_990)];
        let turns = turns(&messages, &runs, true, false);
        let marker = turns.last().unwrap().marker.clone().expect("a marker");
        assert_eq!((marker.run, marker.by, marker.continued, marker.at), (2, None, false, 2_990_000));
        assert_eq!(marker.heading("14:02"), "Run 2 · 14:02");
    }

    #[test]
    fn a_window_that_starts_on_a_resume_heads_it_as_resumed() {
        let messages = vec![
            injection("human", "resume", "Promote it", "call-2"),
            msg("m7", "assistant", "message", 2_010, vec![text("Promoted."), finish("end_turn")]),
        ];
        let messages = in_run(messages, "call-2");
        let turns = turns(&messages, &[run("call-1", 1_000), run("call-2", 2_005)], false, false);
        let marker = turns[0].marker.clone().expect("a marker");
        assert_eq!((marker.run, marker.by, marker.continued), (2, Some(Opener::You), false));
    }

    #[test]
    fn a_marker_reads_who_resumed_the_run() {
        let resumed = Marker { run: 2, by: Some(Opener::Chief), at: 0, line: String::new(), continued: false };
        assert_eq!(resumed.heading("14:02"), "Run 2 · resumed by the chief · 14:02");
        assert_eq!(
            Marker { by: Opener::of(None, Some(&Injection { source: "human".into(), ..Injection::default() })), ..resumed.clone() }
                .heading("14:02"),
            "Run 2 · resumed by you · 14:02"
        );
        assert_eq!(Marker { run: 1, by: None, ..resumed }.heading("09:10"), "Run 1 · 09:10");
    }

    fn opened(call_id: &str, at: i64, opener: &str, words: &str, source: &str) -> Run {
        Run { opener_id: opener.into(), opener_text: words.into(), source: source.into(), opened_at: at, ..run(call_id, at) }
    }

    fn resumed_twice() -> (Vec<Message>, Vec<Run>) {
        let runs = vec![
            opened("call-1", 1_000, "m1", "Add a lint rule for tally's gates\n\nKeep it a warning.\nReport the PR.\nAnd more", ""),
            opened("call-2", 2_000, "m40", "Promote the rule to an error\nonce the backlog is small", "orchestrator"),
            Run { by_user: true, ..opened("call-3", 3_000, "m90", "Count them again", "orchestrator") },
        ];
        let messages = in_run(
            vec![
                msg("m95", "assistant", "message", 3_100, vec![call("c9", "bash", json!({"command": "tally lint"})), finish("tool_use")]),
                msg("m96", "tool", "message", 3_101, vec![result("c9", "bash", "4", false, 3_101_000)]),
                msg("m97", "assistant", "message", 3_102, vec![text("Four now."), finish("end_turn")]),
            ],
            "call-3",
        );
        (messages, runs)
    }

    #[test]
    fn a_cut_window_marks_every_run_whose_opener_it_lacks_oldest_first() {
        let (messages, runs) = resumed_twice();
        let markers = earlier_markers(&messages, &runs, true);
        let headings: Vec<String> = markers.iter().map(|m| m.heading("14:02")).collect();
        assert_eq!(headings, ["Run 1 · 14:02", "Run 2 · resumed by the chief · 14:02", "Run 3 · resumed by you · 14:02"]);
        assert_eq!(markers[0].line, "Add a lint rule for tally's gates\n\nKeep it a warning.", "the brief's first lines");
        assert_eq!(markers[1].line, "Promote the rule to an error");
        assert_eq!(markers[1].at, 2_000_000);
        let turns = turns(&messages, &runs, false, false);
        assert_eq!(turns[0].marker, None, "run 3's marker is up front, not again as continued");
    }

    #[test]
    fn a_marker_says_who_opened_its_run_by_opened_by_over_its_source() {
        let (messages, runs) = resumed_twice();
        let cases = [("chief", "resumed by the chief"), ("you", "resumed by you"), ("job", "woken by a job")];
        for (opened_by, words) in cases {
            let runs: Vec<Run> = runs
                .iter()
                .cloned()
                .map(|r| Run { opened_by: opened_by.into(), source: "human".into(), by_user: opened_by != "chief", ..r })
                .collect();
            let markers = earlier_markers(&messages, &runs, true);
            assert_eq!(markers[1].heading("14:02"), format!("Run 2 · {words} · 14:02"), "{opened_by}");
        }
    }

    #[test]
    fn a_marker_in_place_says_who_opened_its_run_by_opened_by_over_its_injection() {
        let (mut messages, mut runs) = resumed_twice();
        let mut resume = injection("orchestrator", "resume", "A background job you left running ended", "call-3");
        resume.id = "m90".into();
        messages.insert(0, resume);
        runs[2].opened_by = "job".into();
        let turns = turns(&messages, &runs, false, false);
        assert_eq!(turns[0].marker.as_ref().map(|m| m.heading("14:02")), Some("Run 3 · woken by a job · 14:02".into()));
    }

    #[test]
    fn a_marker_keeps_its_time_when_show_earlier_brings_its_opener_in() {
        let (mut messages, mut runs) = resumed_twice();
        runs[2].created_at = 2_950;
        let up_front = earlier_markers(&messages, &runs, true)[2].at;
        let mut resume = injection("orchestrator", "resume", "Count them again", "call-3");
        resume.id = "m90".into();
        messages.insert(0, resume);
        let in_place = turns(&messages, &runs, false, false)[0].marker.as_ref().map(|m| m.at);
        assert_eq!(in_place, Some(up_front), "both read when the run was opened");
    }

    #[test]
    fn a_run_whose_opener_the_window_holds_keeps_its_marker_in_place() {
        let (mut messages, runs) = resumed_twice();
        let mut resume = injection("orchestrator", "resume", "Count them again", "call-3");
        resume.id = "m90".into();
        messages.insert(0, resume);
        let markers = earlier_markers(&messages, &runs, true);
        assert_eq!(markers.iter().map(|m| m.run).collect::<Vec<_>>(), [1, 2]);
        let turns = turns(&messages, &runs, false, false);
        assert_eq!(turns[0].marker.as_ref().map(|m| (m.run, m.continued)), Some((3, false)));
    }

    #[test]
    fn a_window_that_starts_the_session_needs_no_markers_up_front() {
        let (messages, runs) = resumed_twice();
        assert!(earlier_markers(&messages, &runs, false).is_empty());
        let old: Vec<Run> = runs.into_iter().map(|r| Run { opener_id: String::new(), ..r }).collect();
        assert!(earlier_markers(&messages, &old, true).is_empty(), "a host that doesn't name openers");
    }

    #[test]
    fn a_resume_matching_no_later_run_opens_none() {
        let mut messages = finished_run();
        messages.push(injection("orchestrator", "resume", "Go on", "call-9"));
        let turns = turns(&messages, &[run("call-1", 1)], true, false);
        assert_eq!(turns.last().unwrap().marker, None);
    }

    #[test]
    fn a_window_that_starts_after_the_brief_has_no_run_1() {
        let messages = finished_run();
        let turns = turns(&messages, &[run("call-1", 1)], false, false);
        assert_eq!(turns[0].marker, None);
        assert_eq!(texts(&turns[0].head), ["The chief: Add a lint rule for tally's gates\n\nKeep it a warning."]);
    }

    #[test]
    fn a_silent_wake_folds_whole() {
        let mut messages = finished_run();
        messages.push(msg("n1", "user", "job_event", 3_000, vec![text("Job tally-ci finished.")]));
        messages.push(msg(
            "m8",
            "assistant",
            "message",
            3_001,
            vec![call("c9", "job_output", json!({"shell_id": "7"})), finish("tool_use")],
        ));
        messages.push(msg("m9", "tool", "message", 3_002, vec![result("c9", "job_output", "ok", false, 3_002_000)]));
        messages.push(msg("m10", "assistant", "message", 3_003, vec![finish("end_turn")]));
        let turns = turns(&messages, &[], true, false);
        let wake = turns.last().unwrap();
        assert!(wake.head.is_empty());
        assert_eq!(texts(&wake.folded), ["notice: Job tally-ci finished.", "job_output"]);
        assert_eq!(wake.counts.as_ref().map(|c| c.tools), Some(1));
    }

    #[test]
    fn the_summary_counts_agents_apart_and_failures_in_red() {
        let counts = Counts { tools: 2, agents: 1, running: 1, failed: 1, duration_ms: 130_400, unloaded: false };
        assert_eq!(
            counts.parts(),
            [
                ("2 tools".to_string(), false),
                ("1 agent".to_string(), false),
                ("1 running".to_string(), false),
                ("1 failed".to_string(), true),
                ("2m10s".to_string(), false)
            ]
        );
        assert_eq!(Counts::default().parts(), [("earlier text".to_string(), false)]);
    }

    #[test]
    fn durations_read_as_go_prints_them() {
        assert_eq!(duration_words(45_900), "45s");
        assert_eq!(duration_words(130_000), "2m10s");
        assert_eq!(duration_words(3_720_000), "1h2m0s");
        assert_eq!(duration_words(0), "");
    }

    fn an_ask(state: &str, answer: &str, by_user: bool) -> BranchAsk {
        BranchAsk { tool_call_id: "c-ask".into(), question_id: 12, state: state.into(), answer: answer.into(), by_user }
    }

    #[test]
    fn an_ask_reads_its_number_state_and_answer_from_the_windows_asks() {
        assert_eq!(ask_line(&an_ask("answered", "Use ferry's\nowners", false)).as_deref(), Some("q12 answered: Use ferry's"));
        assert_eq!(ask_line(&an_ask("answered", "Yes", true)).as_deref(), Some("You answered q12: Yes"));
        assert_eq!(ask_line(&an_ask("dismissed", "", false)).as_deref(), Some("q12 dismissed"));
        assert_eq!(ask_line(&an_ask("open", "", false)), None);
        assert_eq!(ask_line(&an_ask("proposed", "", false)), None);
    }

    #[test]
    fn a_timeline_keeps_every_windows_asks_the_newest_winning() {
        let mut t = Timeline::new("lead-tally");
        let mut asked = an_ask("open", "", false);
        let window = |asks: Vec<BranchAsk>, id: &str| BranchWindow {
            messages: vec![msg(id, "user", "message", 5, vec![text("Go")])],
            runs: Some(vec![run("call-1", 1)]),
            asks,
            has_earlier: true,
            ..BranchWindow::default()
        };
        t.take_newest(window(vec![asked.clone()], "m9"));
        let earlier = BranchAsk { tool_call_id: "c-old".into(), question_id: 9, ..an_ask("dismissed", "", false) };
        t.take_earlier("m9", window(vec![earlier], "m1"));
        asked.state = "answered".into();
        asked.answer = "Yes".into();
        t.take_newest(window(vec![asked], "m9"));
        assert_eq!(t.asks.get("c-ask").map(|a| a.state.as_str()), Some("answered"));
        assert_eq!(t.asks.get("c-old").map(|a| a.question_id), Some(9));
    }

    #[test]
    fn a_newest_window_keeps_a_held_whole_copy_over_its_cut_one_until_the_message_changes() {
        let mut t = Timeline::new("lead-tally");
        let cut = |updated_at: i64, said: &str| Message {
            trimmed: true,
            updated_at,
            call_id: "call-1".into(),
            ..msg("m1", "tool", "message", 5, vec![text(said), result("c1", "bash", "cut", false, 0)])
        };
        let window =
            |message: Message| BranchWindow { messages: vec![message], runs: Some(vec![run("call-1", 1)]), ..BranchWindow::default() };
        let whole = msg("m1", "tool", "message", 5, vec![text("Ran it"), result("c1", "bash", "whole", false, 0)]);
        t.take_newest(window(cut(5, "Ran it")));
        t.messages[0] = Message { call_id: String::new(), ..whole.clone() };
        assert!(t.take_newest(window(cut(5, "Ran it"))).is_empty(), "nothing to read again");
        assert!(!t.messages[0].trimmed);
        assert_eq!(t.messages[0].parts, whole.parts);
        assert_eq!(t.messages[0].call_id, "call-1", "the window's run");
        assert_eq!(t.take_newest(window(cut(9, "Ran it"))), ["m1"], "changed since it was read whole");
        assert!(t.messages[0].trimmed);
    }

    #[test]
    fn a_newest_window_whose_text_differs_from_a_held_whole_copy_in_the_same_second_replaces_it() {
        let mut t = Timeline::new("lead-tally");
        let whole = msg("m1", "tool", "message", 5, vec![text("Ran it"), result("c1", "bash", "whole", false, 0)]);
        t.messages = vec![whole];
        t.loaded = true;
        let cut = Message { trimmed: true, ..msg("m1", "tool", "message", 5, vec![text("Ran on"), result("c1", "bash", "cut", false, 0)]) };
        let recut = t.take_newest(BranchWindow { messages: vec![cut], runs: Some(Vec::new()), ..BranchWindow::default() });
        assert_eq!(recut, ["m1"]);
        assert_eq!(t.messages[0].parts[0], Part::Text("Ran on".into()));
    }

    #[test]
    fn a_newest_window_whose_tool_parts_differ_from_a_held_whole_copy_in_the_same_second_replaces_it() {
        let cases = [
            ("a failure", result("c1", "bash", "cut", true, 0)),
            ("another call", result("c2", "bash", "cut", false, 0)),
            ("another tool", result("c1", "view", "cut", false, 0)),
        ];
        for (what, changed) in cases {
            let mut t = Timeline::new("lead-tally");
            t.messages = vec![msg("m1", "tool", "message", 5, vec![result("c1", "bash", "whole", false, 0)])];
            t.loaded = true;
            let cut = Message { trimmed: true, ..msg("m1", "tool", "message", 5, vec![changed]) };
            let recut = t.take_newest(BranchWindow { messages: vec![cut], runs: Some(Vec::new()), ..BranchWindow::default() });
            assert_eq!(recut, ["m1"], "{what}");
            assert!(t.messages[0].trimmed, "{what}");
        }
        let mut t = Timeline::new("lead-tally");
        let unfinished = json!({"type": "tool_call", "data": {"id": "c1", "name": "bash", "input": "{}", "finished": false}});
        t.messages = vec![msg("m1", "assistant", "message", 5, vec![unfinished])];
        t.loaded = true;
        let cut = Message { trimmed: true, ..msg("m1", "assistant", "message", 5, vec![call("c1", "bash", json!({"command": "ls"}))]) };
        let recut = t.take_newest(BranchWindow { messages: vec![cut], runs: Some(Vec::new()), ..BranchWindow::default() });
        assert_eq!(recut, ["m1"], "a call that finished since");
    }

    fn by_user(mut message: Message) -> Message {
        for part in &mut message.parts {
            if let Part::Injection(inj) = part {
                inj.by_user = true;
            }
        }
        message
    }

    #[test]
    fn an_injection_brodie_wrote_is_labelled_his_whatever_its_source() {
        let mut messages = in_run(finished_run(), "call-1");
        messages.insert(3, by_user(injection("orchestrator", "steer", "Skip the vendored gates", "call-1")));
        let turns = turns(&messages, &[], true, false);
        assert!(texts(&turns[0].folded).contains(&"You: Skip the vendored gates".to_string()), "{:?}", texts(&turns[0].folded));
    }

    #[test]
    fn a_run_brodies_answer_starts_is_resumed_by_him() {
        let mut messages = in_run(finished_run(), "call-1");
        messages.push(by_user(injection("orchestrator", "resume", "Yes, as a warning", "call-2")));
        let turns = turns(&messages, &[run("call-1", 1_000), run("call-2", 2_005)], true, false);
        let marker = turns[1].marker.clone().expect("a marker");
        assert_eq!(marker.heading("14:02"), "Run 2 · resumed by you · 14:02");
        assert_eq!(texts(&turns[1].head), ["You: Yes, as a warning"]);
    }

    fn tool_of<'a>(call: &'a ToolCall, result: Option<&'a ToolResult>) -> Tool<'a> {
        Tool { call, result, holder: None, running: false, from: "", from_trimmed: false }
    }

    fn a_call(name: &str, input: Value) -> ToolCall {
        ToolCall { id: "c1".into(), name: name.into(), input: input.to_string(), ..ToolCall::default() }
    }

    fn a_result(content: &str) -> ToolResult {
        ToolResult { tool_call_id: "c1".into(), content: content.into(), ..ToolResult::default() }
    }

    #[test]
    fn a_bash_row_opens_to_its_command_and_output() {
        let call = a_call("bash", json!({"command": "go test ./gates", "description": "Run the tests"}));
        let result = a_result("ok  gates");
        assert_eq!(
            detail(&tool_of(&call, Some(&result))),
            [("Command", Section::Code("go test ./gates".into())), ("Output", Section::Code("ok  gates".into()))]
        );
    }

    #[test]
    fn an_edit_row_opens_to_its_diff() {
        let call = a_call("edit", json!({"file_path": "/w/tally/lint.go", "old_string": "warn\nold", "new_string": "error"}));
        let result = a_result("edited");
        assert_eq!(
            detail(&tool_of(&call, Some(&result))),
            [
                ("File", Section::Code("/w/tally/lint.go".into())),
                ("Change", Section::Diff(vec![('-', "warn".into()), ('-', "old".into()), ('+', "error".into())]))
            ]
        );
        let multi = a_call(
            "multiedit",
            json!({"file_path": "/w/f.go", "edits": [{"old_string": "a", "new_string": "b"}, {"old_string": "c", "new_string": "d"}]}),
        );
        assert_eq!(
            detail(&tool_of(&multi, None))[1],
            ("Change", Section::Diff(vec![('-', "a".into()), ('+', "b".into()), ('-', "c".into()), ('+', "d".into())]))
        );
    }

    #[test]
    fn a_view_row_opens_to_the_file_and_a_write_to_what_it_wrote() {
        let view = a_call("view", json!({"file_path": "/w/ferry/sync.go"}));
        let content = a_result("1| package sync");
        assert_eq!(
            detail(&tool_of(&view, Some(&content))),
            [("File", Section::Code("/w/ferry/sync.go".into())), ("Content", Section::Code("1| package sync".into()))]
        );
        let write = a_call("write", json!({"file_path": "/w/ferry/a.go", "content": "package a"}));
        assert_eq!(detail(&tool_of(&write, Some(&a_result("wrote"))))[1], ("Content", Section::Code("package a".into())));
    }

    #[test]
    fn a_specialist_row_opens_to_its_result_as_markdown() {
        let call = a_call("task", json!({"subagent_type": "reviewer", "description": "Review it", "prompt": "Review the rule."}));
        let result = a_result("**Verdict: APPROVE**");
        assert_eq!(detail(&tool_of(&call, Some(&result))), [("Result", Section::Markdown("**Verdict: APPROVE**".into()))]);
    }

    #[test]
    fn an_image_output_is_a_note_and_a_long_output_is_cut() {
        let call = a_call("view", json!({"file_path": "/w/shot.png"}));
        let image = ToolResult { mime_type: "image/png".into(), ..a_result("") };
        assert!(matches!(&detail(&tool_of(&call, Some(&image)))[1], ("Content", Section::Note(_))));
        let long: Vec<String> = (0..OUTPUT_LINES + 5).map(|n| format!("line {n}")).collect();
        let result = a_result(&long.join("\n"));
        let ("Content", Section::Code(shown)) = &detail(&tool_of(&call, Some(&result)))[1] else { panic!("code") };
        assert_eq!(shown.lines().count(), OUTPUT_LINES + 1);
        assert!(shown.ends_with("… 5 more lines"), "{shown}");
    }

    #[test]
    fn a_failed_or_unfinished_call_says_so() {
        let call = a_call("glob", json!({"pattern": "**/*.go"}));
        let failed = ToolResult { is_error: true, ..a_result("no such dir") };
        assert_eq!(detail(&tool_of(&call, Some(&failed)))[1], ("Error", Section::Code("no such dir".into())));
        assert_eq!(detail(&Tool { running: true, ..tool_of(&call, None) })[1], ("Output", Section::Note("Running…".into())));
        assert_eq!(detail(&tool_of(&call, None))[1], ("Output", Section::Note("No result".into())));
        assert_eq!(detail(&tool_of(&call, None))[0], ("Input", Section::Code("{\n  \"pattern\": \"**/*.go\"\n}".into())));
    }
    mod reads {
        use rune::{App, Env};
        use serde_json::{Value, json};

        use crate::app::{State, spec};
        use crate::focus::DWELL;
        use crate::model::{Target, Update};
        use crate::transcript::{SessionNews, slim};

        fn runtime(target: Target) -> rune::Runtime<State> {
            let mut rt = crate::app::hooks(App::new(spec())).headless_runtime((1440.0, 2400.0), Env::new(true, 2.0));
            rt.window_focus(true);
            rt.state.timeline = None;
            rt.state.select(Some(target));
            rt.frame(0.0);
            rt
        }

        fn reads(rt: &rune::Runtime<State>, method: &str) -> Vec<(String, Value)> {
            rt.state.actions.reads().iter().filter(|c| c.method == method).map(|c| (c.socket.clone(), c.params.clone())).collect()
        }

        fn feed(rt: &mut rune::Runtime<State>, updates: Vec<Update>) {
            let (tx, inbox) = std::sync::mpsc::channel();
            rt.state.inbox = Some(inbox);
            for update in updates {
                tx.send(update).unwrap();
            }
            rt.frame(1.0 / 60.0);
            rt.frame(1.0 / 60.0);
        }

        fn message(id: &str, session: &str, secs: i64, words: &str) -> Value {
            json!({"id": id, "role": "assistant", "session_id": session, "message_type": "message", "created_at": secs, "updated_at": secs,
                "parts": [{"type": "text", "data": {"text": words}}, {"type": "finish", "data": {"reason": "end_turn"}}]})
        }

        fn window(messages: Vec<Value>, has_earlier: bool) -> Option<crate::api::BranchWindow> {
            Some(serde_json::from_value(json!({"messages": messages, "seq": "e1.50", "has_earlier": has_earlier})).unwrap())
        }

        fn held(rt: &rune::Runtime<State>) -> Vec<String> {
            rt.state.timeline.as_ref().map(|t| t.messages.iter().map(|m| m.id.clone()).collect()).unwrap_or_default()
        }

        const CHIEF: &str = "/tmp/anvil-fixture/chief.sock";

        #[test]
        fn a_lead_reads_its_newest_window_once_the_selection_holds() {
            let mut rt = runtime(Target::Lead("lead-lint".into()));
            assert!(reads(&rt, "message.branch_path").is_empty(), "nothing before the selection holds");
            rt.frame(DWELL + 0.05);
            assert_eq!(reads(&rt, "message.branch_path"), [(CHIEF.to_string(), json!({"session_id": "lead-lint", "limit": 200}))]);
            rt.frame(1.0);
            assert_eq!(reads(&rt, "message.branch_path").len(), 1, "one read for the selection");
        }

        #[test]
        fn a_closed_lead_reads_its_timeline_too() {
            let mut rt = runtime(Target::Closed("lead-tidepool".into()));
            rt.frame(DWELL + 0.05);
            assert_eq!(reads(&rt, "message.branch_path"), [(CHIEF.to_string(), json!({"session_id": "lead-tidepool", "limit": 200}))]);
        }

        fn fails(rt: &mut rune::Runtime<State>) {
            feed(rt, vec![Update::Timeline { lead: "lead-lint".into(), before: None, window: None }]);
        }

        #[test]
        fn a_failed_first_read_is_tried_again_after_2_5_15_then_every_30_seconds() {
            let mut rt = runtime(Target::Lead("lead-lint".into()));
            rt.frame(DWELL + 0.05);
            for (n, wait) in [2.0, 5.0, 15.0, 30.0, 30.0].into_iter().enumerate() {
                fails(&mut rt);
                rt.frame(wait - 0.1);
                assert_eq!(reads(&rt, "message.branch_path").len(), n + 1, "not before {wait}s");
                rt.frame(0.15);
                assert_eq!(reads(&rt, "message.branch_path").len(), n + 2, "after {wait}s");
            }
        }

        #[test]
        fn a_failed_first_read_says_so_and_retries_when_pressed() {
            let mut rt = runtime(Target::Lead("lead-lint".into()));
            rt.frame(DWELL + 0.05);
            fails(&mut rt);
            assert!(rt.find("timeline-retry").is_some(), "a retry line");
            let texts: Vec<String> = rt.elements().into_iter().filter_map(|e| e.text).collect();
            assert!(texts.contains(&"Couldn't be read · Retry".to_string()), "{texts:?}");
            rt.click("timeline-retry");
            rt.frame(1.0 / 60.0);
            assert_eq!(reads(&rt, "message.branch_path").len(), 2);
            let texts: Vec<String> = rt.elements().into_iter().filter_map(|e| e.text).collect();
            assert!(texts.contains(&"Reading…".to_string()), "{texts:?}");
        }

        #[test]
        fn a_window_without_runs_says_the_host_is_too_old() {
            let mut rt = runtime(Target::Lead("lead-lint".into()));
            rt.frame(DWELL + 0.05);
            feed(
                &mut rt,
                vec![Update::Timeline {
                    lead: "lead-lint".into(),
                    before: None,
                    window: window(vec![message("m1", "lead-lint", 10, "Hi")], false),
                }],
            );
            let texts: Vec<String> = rt.elements().into_iter().filter_map(|e| e.text).collect();
            assert!(texts.contains(&super::super::TOO_OLD.to_string()), "{texts:?}");
            assert!(!texts.contains(&"Timeline".to_string()), "no empty Timeline: {texts:?}");
            assert!(!texts.contains(&"Hi".to_string()));
        }

        #[test]
        fn a_window_with_no_runs_yet_is_from_a_host_that_windows() {
            let mut rt = runtime(Target::Lead("lead-lint".into()));
            rt.frame(DWELL + 0.05);
            let mut win = window(vec![message("m1", "lead-lint", 10, "Hi")], false);
            win.as_mut().unwrap().runs = Some(Vec::new());
            feed(&mut rt, vec![Update::Timeline { lead: "lead-lint".into(), before: None, window: win }]);
            let texts: Vec<String> = rt.elements().into_iter().filter_map(|e| e.text).collect();
            assert!(!texts.contains(&super::super::TOO_OLD.to_string()), "{texts:?}");
            assert!(texts.contains(&"Hi".to_string()), "{texts:?}");
        }

        fn lint_under(rt: &mut rune::Runtime<State>, chief: &str) {
            let data = json!({"session_id": "lead-lint", "chief_session_id": chief, "handle": "tally-lint",
                "label": "Add lint rules for deploy-gate owners", "display_state": "done", "last_activity_at": crate::fixture::NOW});
            let event = crate::api::Event { kind: "lead.changed".into(), key: "lead:lead-lint".into(), data, ..Default::default() };
            rt.state.model.apply(Update::Stream("chief".into(), crate::wire::StreamMsg::Event(event)));
            rt.frame(1.0 / 60.0);
        }

        #[test]
        fn a_first_read_no_host_could_take_is_tried_on_a_later_poll() {
            let mut rt = runtime(Target::Lead("lead-lint".into()));
            lint_under(&mut rt, "chief-gone");
            rt.frame(DWELL + 0.05);
            assert!(reads(&rt, "message.branch_path").is_empty());
            assert!(rt.state.timeline.is_none(), "nothing held for a read that never went");
            lint_under(&mut rt, "chief-topics");
            rt.frame(1.0 / 60.0);
            assert_eq!(reads(&rt, "message.branch_path").len(), 1, "read once its chief's host is known");
        }

        fn lint_changed(rt: &mut rune::Runtime<State>, state: &str) {
            let data = json!({"session_id": "lead-lint", "chief_session_id": "chief-topics", "handle": "tally-lint",
                "label": "Add lint rules for deploy-gate owners", "display_state": state, "last_activity_at": crate::fixture::NOW + 1_000});
            let event = crate::api::Event { kind: "lead.changed".into(), key: "lead:lead-lint".into(), data, ..Default::default() };
            rt.state.model.apply(Update::Stream("chief".into(), crate::wire::StreamMsg::Event(event)));
            rt.frame(1.0 / 60.0);
        }

        fn cursors(rt: &rune::Runtime<State>) -> Vec<Option<String>> {
            match &rt.state.sessions {
                crate::live::Sessions::Capture { since, .. } => since.clone(),
                crate::live::Sessions::Live { .. } => unreachable!(),
            }
        }

        #[test]
        fn a_done_lead_resumed_while_open_reads_its_newest_window_again() {
            let mut rt = runtime(Target::Lead("lead-lint".into()));
            rt.state.followed = Default::default();
            rt.frame(DWELL + 0.05);
            feed(
                &mut rt,
                vec![Update::Timeline {
                    lead: "lead-lint".into(),
                    before: None,
                    window: window(vec![message("m1", "lead-lint", 10, "Done")], false),
                }],
            );
            lint_changed(&mut rt, "working");
            let opened = cursors(&rt).len();
            feed(&mut rt, vec![Update::Messages { lead: "lead-lint".into(), seq: Some("e1.40".into()), messages: Some(Vec::new()) }]);
            rt.frame(1.0 / 60.0);
            assert_eq!(reads(&rt, "message.branch_path").len(), 2, "read again once it's followed");
            let mut resume = message("m2", "lead-lint", 20, "");
            resume["role"] = json!("user");
            resume["message_type"] = json!("subagent_injection");
            resume["parts"] =
                json!([{"type": "injection", "data": {"source": "orchestrator", "kind": "resume", "text": "Go on", "call_id": "call-2"}}]);
            let mut resumed = window(vec![message("m1", "lead-lint", 10, "Done"), resume], false).unwrap();
            resumed.seq = "e1.70".into();
            feed(&mut rt, vec![Update::Timeline { lead: "lead-lint".into(), before: None, window: Some(resumed) }]);
            assert_eq!(held(&rt), ["m1", "m2"]);
            assert_eq!(
                cursors(&rt)[opened..],
                [Some("e1.40".to_string())],
                "a stream opened from a cursor misses nothing the window doesn't hold"
            );
            lint_changed(&mut rt, "done");
            rt.frame(1.0 / 60.0);
            assert_eq!(reads(&rt, "message.branch_path").len(), 3, "and again once it stops");
        }

        #[test]
        fn a_stream_opened_from_now_follows_on_from_the_first_window_only() {
            let mut rt = runtime(Target::Lead("lead-lint".into()));
            rt.state.followed = Default::default();
            lint_changed(&mut rt, "working");
            rt.frame(DWELL + 0.05);
            let opened = cursors(&rt).len();
            feed(&mut rt, vec![Update::Messages { lead: "lead-lint".into(), seq: None, messages: None }]);
            for seq in ["e1.70", "e1.90"] {
                let mut win = window(vec![message("m1", "lead-lint", 10, "Working")], false).unwrap();
                win.seq = seq.into();
                feed(&mut rt, vec![Update::Timeline { lead: "lead-lint".into(), before: None, window: Some(win) }]);
            }
            assert_eq!(cursors(&rt)[opened..], [None, Some("e1.70".to_string())]);
        }

        #[test]
        fn a_resync_whose_window_doesnt_overlap_what_is_held_replaces_it() {
            let mut rt = runtime(Target::Lead("lead-lint".into()));
            rt.frame(DWELL + 0.05);
            feed(
                &mut rt,
                vec![Update::Timeline {
                    lead: "lead-lint".into(),
                    before: None,
                    window: window(vec![message("m1", "lead-lint", 10, "One"), message("m2", "lead-lint", 20, "Two")], false),
                }],
            );
            feed(
                &mut rt,
                vec![Update::Session { lead: "lead-lint".into(), news: SessionNews::Snapshot { calls: Vec::new(), again: true } }],
            );
            assert_eq!(reads(&rt, "message.branch_path").len(), 2);
            feed(
                &mut rt,
                vec![Update::Timeline {
                    lead: "lead-lint".into(),
                    before: None,
                    window: window(vec![message("m300", "lead-lint", 3_000, "Later"), message("m301", "lead-lint", 3_010, "Latest")], true),
                }],
            );
            assert_eq!(held(&rt), ["m300", "m301"]);
            assert!(rt.state.timeline.as_ref().unwrap().has_earlier);
        }

        fn resync() -> Update {
            Update::Session { lead: "lead-lint".into(), news: SessionNews::Snapshot { calls: Vec::new(), again: true } }
        }

        #[test]
        fn a_resync_while_a_read_is_out_reads_again_once_it_is_back() {
            let mut rt = runtime(Target::Lead("lead-lint".into()));
            rt.frame(DWELL + 0.05);
            feed(&mut rt, vec![resync()]);
            assert_eq!(reads(&rt, "message.branch_path").len(), 1, "never while a read is out");
            feed(
                &mut rt,
                vec![Update::Timeline {
                    lead: "lead-lint".into(),
                    before: None,
                    window: window(vec![message("m1", "lead-lint", 10, "One")], false),
                }],
            );
            rt.frame(1.0 / 60.0);
            assert_eq!(reads(&rt, "message.branch_path").len(), 2, "read once the one out is back");
        }

        #[test]
        fn a_failed_read_after_the_first_is_tried_again_after_2_seconds() {
            let mut rt = runtime(Target::Lead("lead-lint".into()));
            rt.frame(DWELL + 0.05);
            feed(
                &mut rt,
                vec![Update::Timeline {
                    lead: "lead-lint".into(),
                    before: None,
                    window: window(vec![message("m1", "lead-lint", 10, "One")], false),
                }],
            );
            feed(&mut rt, vec![resync()]);
            assert_eq!(reads(&rt, "message.branch_path").len(), 2);
            fails(&mut rt);
            rt.frame(2.0 - 0.1);
            assert_eq!(reads(&rt, "message.branch_path").len(), 2, "not before 2s");
            rt.frame(0.15);
            assert_eq!(reads(&rt, "message.branch_path").len(), 3, "after 2s");
            assert!(rt.find("timeline-retry").is_none(), "what's held still shows");
        }

        #[test]
        fn moving_away_drops_the_timeline() {
            let mut rt = runtime(Target::Lead("lead-lint".into()));
            rt.frame(DWELL + 0.05);
            feed(
                &mut rt,
                vec![Update::Timeline {
                    lead: "lead-lint".into(),
                    before: None,
                    window: window(vec![message("m1", "lead-lint", 10, "Hi")], false),
                }],
            );
            assert_eq!(held(&rt), ["m1"]);
            rt.state.select(Some(Target::Question(41)));
            rt.frame(1.0 / 60.0);
            assert!(rt.state.timeline.is_none());
        }

        #[test]
        fn show_earlier_reads_before_the_oldest_held_message_and_prepends() {
            let mut rt = runtime(Target::Lead("lead-lint".into()));
            rt.frame(DWELL + 0.05);
            feed(
                &mut rt,
                vec![Update::Timeline {
                    lead: "lead-lint".into(),
                    before: None,
                    window: window(vec![message("m3", "lead-lint", 30, "Three"), message("m4", "lead-lint", 40, "Four")], true),
                }],
            );
            rt.update(|s: &mut State, _: &mut rune::Tx| s.show_earlier());
            assert_eq!(
                reads(&rt, "message.branch_path")[1],
                (CHIEF.to_string(), json!({"session_id": "lead-lint", "limit": 200, "before": "m3"}))
            );
            rt.update(|s: &mut State, _: &mut rune::Tx| s.show_earlier());
            assert_eq!(reads(&rt, "message.branch_path").len(), 2, "one earlier read at a time");
            feed(
                &mut rt,
                vec![Update::Timeline {
                    lead: "lead-lint".into(),
                    before: Some("m3".into()),
                    window: window(vec![message("m1", "lead-lint", 10, "One"), message("m2", "lead-lint", 20, "Two")], false),
                }],
            );
            assert_eq!(held(&rt), ["m1", "m2", "m3", "m4"]);
            assert!(!rt.state.timeline.as_ref().unwrap().has_earlier);
        }

        #[test]
        fn an_earlier_page_for_a_branch_a_newer_window_replaced_is_dropped() {
            let mut rt = runtime(Target::Lead("lead-lint".into()));
            rt.frame(DWELL + 0.05);
            let newest = |rt: &mut rune::Runtime<State>, ids: [(&str, i64); 2]| {
                let messages = ids.iter().map(|(id, at)| message(id, "lead-lint", *at, id)).collect();
                feed(rt, vec![Update::Timeline { lead: "lead-lint".into(), before: None, window: window(messages, true) }]);
            };
            newest(&mut rt, [("m3", 30), ("m4", 40)]);
            rt.update(|s: &mut State, _: &mut rune::Tx| s.show_earlier());
            newest(&mut rt, [("m300", 3_000), ("m301", 3_010)]);
            feed(
                &mut rt,
                vec![Update::Timeline {
                    lead: "lead-lint".into(),
                    before: Some("m3".into()),
                    window: window(vec![message("m1", "lead-lint", 10, "One"), message("m2", "lead-lint", 20, "Two")], false),
                }],
            );
            assert_eq!(held(&rt), ["m300", "m301"]);
            let t = rt.state.timeline.as_ref().unwrap();
            assert!(t.has_earlier && !t.reading_earlier);
        }

        #[test]
        fn a_working_lead_reads_once_its_stream_opens_and_takes_its_streamed_messages() {
            let mut rt = runtime(Target::Lead("lead-gate".into()));
            rt.state.followed = Default::default();
            rt.frame(DWELL + 0.05);
            assert_eq!(reads(&rt, "message.list").len(), 1);
            assert!(reads(&rt, "message.branch_path").is_empty(), "the window waits for the stream, so nothing falls between them");
            feed(&mut rt, vec![Update::Messages { lead: "lead-gate".into(), seq: Some("e1.40".into()), messages: Some(Vec::new()) }]);
            rt.frame(1.0 / 60.0);
            assert_eq!(reads(&rt, "message.branch_path").len(), 1);
            feed(
                &mut rt,
                vec![Update::Timeline {
                    lead: "lead-gate".into(),
                    before: None,
                    window: window(vec![message("m1", "lead-gate", 10, "Mapping")], false),
                }],
            );
            let posted = |value: Value| {
                let message: crate::api::Message = serde_json::from_value(value).unwrap();
                Update::Session { lead: "lead-gate".into(), news: SessionNews::Message(slim(&message), Box::new(message)) }
            };
            feed(
                &mut rt,
                vec![
                    posted(message("m2", "lead-gate", 20, "Writing owners.yaml")),
                    posted(message("m1", "lead-gate", 10, "Mapped the gates")),
                ],
            );
            assert_eq!(held(&rt), ["m1", "m2"]);
            let first = &rt.state.timeline.as_ref().unwrap().messages[0];
            assert_eq!(first.parts[0], crate::api::Part::Text("Mapped the gates".into()), "an update replaces the held copy");
            feed(&mut rt, vec![Update::Session { lead: "lead-gate".into(), news: SessionNews::Deleted("m2".into()) }]);
            assert_eq!(held(&rt), ["m1"]);
        }

        fn streamed(id: &str, part: usize, offset: usize, words: &str) -> Update {
            let append = crate::api::PartAppend { message_id: id.into(), part, offset, text: words.into() };
            Update::Session { lead: "lead-gate".into(), news: SessionNews::Append(append) }
        }

        fn first_text(rt: &rune::Runtime<State>) -> crate::api::Part {
            rt.state.timeline.as_ref().unwrap().messages[0].parts[0].clone()
        }

        #[test]
        fn streamed_text_grows_the_held_message_where_it_lines_up() {
            let mut rt = gate_loaded();
            feed(&mut rt, vec![streamed("m1", 0, 7, " the gates")]);
            assert_eq!(first_text(&rt), crate::api::Part::Text("Mapping the gates".into()));
            feed(&mut rt, vec![streamed("m1", 0, 40, " lost"), streamed("m1", 1, 0, "finish"), streamed("m9", 0, 0, "unheld")]);
            assert_eq!(first_text(&rt), crate::api::Part::Text("Mapping the gates".into()), "what doesn't line up waits for the update");
        }

        fn posted(value: Value) -> Update {
            let message: crate::api::Message = serde_json::from_value(value).unwrap();
            Update::Session { lead: "lead-gate".into(), news: SessionNews::Message(slim(&message), Box::new(message)) }
        }

        fn bash_result(updated_at: i64, words: &str) -> Value {
            json!({"id": "m2", "role": "tool", "session_id": "lead-gate", "created_at": 11, "updated_at": updated_at,
                "parts": [{"type": "tool_result", "data": {"tool_call_id": "c1", "name": "bash", "content": words}}]})
        }

        fn result_words(rt: &rune::Runtime<State>) -> String {
            let held = rt.state.timeline.as_ref().unwrap().messages.iter().find(|m| m.id == "m2").unwrap();
            match &held.parts[0] {
                crate::api::Part::ToolResult(r) => r.content.clone(),
                other => panic!("{other:?}"),
            }
        }

        fn gate_reading_whole() -> rune::Runtime<State> {
            let mut rt = gate_loaded();
            feed(&mut rt, vec![Update::Timeline { lead: "lead-gate".into(), before: None, window: cut_bash(11) }]);
            rt.update(|s: &mut State, _: &mut rune::Tx| s.toggle_tool("c1"));
            assert_eq!(reads(&rt, "message.get").len(), 1);
            rt
        }

        #[test]
        fn a_whole_read_older_than_the_held_copy_is_dropped() {
            let mut rt = gate_reading_whole();
            feed(&mut rt, vec![posted(bash_result(12, "streamed"))]);
            let whole = serde_json::from_value(bash_result(11, "read whole")).unwrap();
            feed(&mut rt, vec![Update::Whole { lead: "lead-gate".into(), id: "m2".into(), message: Some(whole) }]);
            assert_eq!(result_words(&rt), "streamed");
        }

        #[test]
        fn a_whole_read_sent_before_a_streamed_change_in_the_same_second_is_dropped() {
            let mut rt = gate_reading_whole();
            feed(&mut rt, vec![posted(bash_result(11, "streamed"))]);
            let whole = serde_json::from_value(bash_result(11, "read whole")).unwrap();
            feed(&mut rt, vec![Update::Whole { lead: "lead-gate".into(), id: "m2".into(), message: Some(whole) }]);
            assert_eq!(result_words(&rt), "streamed");
        }

        #[test]
        fn a_window_read_before_a_streamed_change_keeps_the_streamed_copy() {
            let mut rt = gate_loaded();
            feed(&mut rt, vec![own_call("lead-gate", "call-2", "running")]);
            rt.frame(super::super::CALL_SETTLE + 0.05);
            rt.frame(1.0 / 60.0);
            assert_eq!(reads(&rt, "message.branch_path").len(), 2);
            feed(&mut rt, vec![posted(message("m1", "lead-gate", 10, "Mapped the gates"))]);
            feed(
                &mut rt,
                vec![Update::Timeline {
                    lead: "lead-gate".into(),
                    before: None,
                    window: window(vec![message("m1", "lead-gate", 10, "Mapping")], false),
                }],
            );
            assert_eq!(first_text(&rt), crate::api::Part::Text("Mapped the gates".into()));
        }

        fn own_call(lead: &str, call_id: &str, state: &str) -> Update {
            let data = json!({"call_id": call_id, "session_id": lead, "parent_id": "chief-topics", "state": state});
            Update::Session { lead: lead.into(), news: SessionNews::Call(serde_json::from_value(data).unwrap()) }
        }

        fn gate_loaded() -> rune::Runtime<State> {
            let mut rt = runtime(Target::Lead("lead-gate".into()));
            rt.state.followed = Default::default();
            rt.frame(DWELL + 0.05);
            feed(&mut rt, vec![Update::Messages { lead: "lead-gate".into(), seq: Some("e1.40".into()), messages: Some(Vec::new()) }]);
            rt.frame(1.0 / 60.0);
            feed(
                &mut rt,
                vec![Update::Timeline {
                    lead: "lead-gate".into(),
                    before: None,
                    window: window(vec![message("m1", "lead-gate", 10, "Mapping")], false),
                }],
            );
            assert_eq!(reads(&rt, "message.branch_path").len(), 1);
            rt
        }

        fn resume_in(call_id: &str) -> Update {
            let mut resume = message(&format!("r-{call_id}"), "lead-gate", 20, "");
            resume["role"] = json!("user");
            resume["message_type"] = json!("subagent_injection");
            resume["parts"] =
                json!([{"type": "injection", "data": {"source": "orchestrator", "kind": "resume", "text": "Go on", "call_id": call_id}}]);
            posted(resume)
        }

        #[test]
        fn a_streamed_resume_for_a_run_the_window_lacks_reads_the_newest_window_once_it_settles() {
            let mut rt = gate_loaded();
            rt.state.timeline.as_mut().unwrap().runs = vec![crate::api::Run { call_id: "call-1".into(), ..Default::default() }];
            feed(&mut rt, vec![resume_in("call-1")]);
            rt.frame(super::super::CALL_SETTLE + 0.05);
            rt.frame(1.0 / 60.0);
            assert_eq!(reads(&rt, "message.branch_path").len(), 1, "a run it holds");
            feed(&mut rt, vec![resume_in("call-2")]);
            assert_eq!(reads(&rt, "message.branch_path").len(), 1, "not before it settles");
            rt.frame(super::super::CALL_SETTLE + 0.05);
            rt.frame(1.0 / 60.0);
            assert_eq!(reads(&rt, "message.branch_path").len(), 2, "a run it lacks");
        }

        #[test]
        fn a_burst_of_changes_to_the_leads_own_call_reads_the_newest_window_once_it_settles() {
            let mut rt = gate_loaded();
            feed(&mut rt, vec![own_call("lead-gate", "call-2", "running"), own_call("lead-gate", "call-2", "running")]);
            feed(&mut rt, vec![own_call("lead-gate", "call-2", "running")]);
            assert_eq!(reads(&rt, "message.branch_path").len(), 1, "not mid-burst");
            rt.frame(super::super::CALL_SETTLE + 0.05);
            rt.frame(1.0 / 60.0);
            assert_eq!(reads(&rt, "message.branch_path").len(), 2, "once the burst settles");
            rt.frame(1.0);
            assert_eq!(reads(&rt, "message.branch_path").len(), 2, "and only once");
        }

        #[test]
        fn a_change_to_the_leads_own_call_waits_for_a_read_thats_out() {
            let mut rt = gate_loaded();
            feed(&mut rt, vec![own_call("lead-gate", "call-2", "running")]);
            rt.frame(super::super::CALL_SETTLE + 0.05);
            rt.frame(1.0 / 60.0);
            assert_eq!(reads(&rt, "message.branch_path").len(), 2);
            feed(&mut rt, vec![own_call("lead-gate", "call-2", "completed")]);
            rt.frame(super::super::CALL_SETTLE + 0.05);
            rt.frame(1.0 / 60.0);
            assert_eq!(reads(&rt, "message.branch_path").len(), 2, "never while a read is out");
            feed(
                &mut rt,
                vec![Update::Timeline {
                    lead: "lead-gate".into(),
                    before: None,
                    window: window(vec![message("m1", "lead-gate", 10, "Mapping")], false),
                }],
            );
            rt.frame(1.0 / 60.0);
            assert_eq!(reads(&rt, "message.branch_path").len(), 3, "read once the one out is back");
        }

        #[test]
        fn a_change_to_the_leads_call_on_its_chiefs_stream_reads_the_newest_window_too() {
            let mut rt = gate_loaded();
            let data = json!({"call_id": "call-2", "session_id": "lead-gate", "parent_id": "chief-topics", "state": "running"});
            let news = crate::chat::ChiefNews::Call(serde_json::from_value(data).unwrap());
            feed(&mut rt, vec![Update::Chief { chief: "chief-topics".into(), news }]);
            rt.frame(super::super::CALL_SETTLE + 0.05);
            rt.frame(1.0 / 60.0);
            assert_eq!(reads(&rt, "message.branch_path").len(), 2);
        }

        fn question(id: i64, lead: &str, state: &str) -> Update {
            let event = crate::api::Event {
                kind: "lead_question.changed".into(),
                key: format!("question:{id}"),
                data: json!({"question_id": id, "lead_id": lead, "chief_id": "chief-topics", "state": state, "updated_at": i64::MAX}),
                ..Default::default()
            };
            Update::Stream("chief".into(), crate::wire::StreamMsg::Event(event))
        }

        #[test]
        fn a_change_to_one_of_the_leads_questions_reads_the_newest_window_once_it_settles() {
            let mut rt = gate_loaded();
            feed(&mut rt, vec![question(70, "lead-other", "open")]);
            rt.frame(super::super::CALL_SETTLE + 0.05);
            rt.frame(1.0 / 60.0);
            assert_eq!(reads(&rt, "message.branch_path").len(), 1, "another lead's question");
            feed(&mut rt, vec![question(71, "lead-gate", "answered")]);
            feed(&mut rt, vec![question(72, "lead-gate", "dismissed")]);
            assert_eq!(reads(&rt, "message.branch_path").len(), 1, "not mid-burst");
            rt.frame(super::super::CALL_SETTLE + 0.05);
            rt.frame(1.0 / 60.0);
            assert_eq!(reads(&rt, "message.branch_path").len(), 2, "once its changes settle");
            rt.frame(1.0);
            assert_eq!(reads(&rt, "message.branch_path").len(), 2, "and only once");
        }

        #[test]
        fn an_ask_answered_after_it_left_the_newest_window_settles_from_its_question() {
            let mut rt = gate_loaded();
            let ask = |state: &str| crate::api::BranchAsk {
                tool_call_id: "c-ask".into(),
                question_id: 71,
                state: state.into(),
                ..Default::default()
            };
            let mut win = window(vec![message("m1", "lead-gate", 10, "Mapping")], false).unwrap();
            win.asks = vec![ask("open")];
            feed(&mut rt, vec![Update::Timeline { lead: "lead-gate".into(), before: None, window: Some(win) }]);
            let event = crate::api::Event {
                kind: "lead_question.changed".into(),
                key: "question:71".into(),
                data: json!({"question_id": 71, "lead_id": "lead-gate", "chief_id": "chief-topics", "state": "answered",
                    "answer": "Use the v2 schema", "updated_at": i64::MAX}),
                ..Default::default()
            };
            feed(&mut rt, vec![Update::Stream("chief".into(), crate::wire::StreamMsg::Event(event))]);
            rt.frame(super::super::CALL_SETTLE + 0.05);
            rt.frame(1.0 / 60.0);
            assert_eq!(reads(&rt, "message.branch_path").len(), 2);
            feed(
                &mut rt,
                vec![Update::Timeline {
                    lead: "lead-gate".into(),
                    before: None,
                    window: window(vec![message("m400", "lead-gate", 4_000, "Later")], true),
                }],
            );
            let held = &rt.state.timeline.as_ref().unwrap().asks["c-ask"];
            assert_eq!((held.state.as_str(), held.answer.as_str()), ("answered", "Use the v2 schema"));
        }

        fn specialists_call(rt: &mut rune::Runtime<State>) {
            let data = json!({"call_id": "m4$$t1", "session_id": "m4$$t1", "parent_id": "lead-gate", "state": "running"});
            feed(rt, vec![Update::Session { lead: "lead-gate".into(), news: SessionNews::Call(serde_json::from_value(data).unwrap()) }]);
            rt.frame(super::super::CALL_SETTLE + 0.05);
            rt.frame(1.0 / 60.0);
        }

        #[test]
        fn a_specialist_started_after_the_read_reads_the_leads_window_again_once_it_settles() {
            let mut rt = gate_loaded();
            specialists_call(&mut rt);
            assert_eq!(reads(&rt, "message.branch_path").len(), 2);
        }

        #[test]
        fn a_specialist_the_window_names_doesnt_read_the_leads_window_again() {
            let mut rt = gate_loaded();
            let mut win = window(vec![message("m1", "lead-gate", 10, "Mapping")], false).unwrap();
            win.tasks = vec![crate::api::BranchTask {
                tool_call_id: "t1".into(),
                call_id: "m4$$t1".into(),
                session_id: "m4$$t1".into(),
                state: "running".into(),
            }];
            feed(&mut rt, vec![Update::Timeline { lead: "lead-gate".into(), before: None, window: Some(win) }]);
            specialists_call(&mut rt);
            assert_eq!(reads(&rt, "message.branch_path").len(), 1);
        }

        #[test]
        fn opening_a_row_whose_call_came_trimmed_reads_it_whole_before_drawing_its_detail() {
            let mut rt = runtime(Target::Lead("lead-lint".into()));
            rt.frame(DWELL + 0.05);
            let call = json!({"id": "m1", "role": "assistant", "session_id": "lead-lint", "created_at": 10, "trimmed": true, "parts": [
                {"type": "tool_call", "data": {"id": "c1", "name": "edit", "input": "{}", "finished": true}}]});
            let result = json!({"id": "m2", "role": "tool", "session_id": "lead-lint", "created_at": 11, "parts": [
                {"type": "tool_result", "data": {"tool_call_id": "c1", "name": "edit", "content": "Edited"}}]});
            let mut win = window(vec![call.clone(), result], false).unwrap();
            win.runs = Some(vec![crate::api::Run { call_id: "call-1".into(), ..Default::default() }]);
            feed(&mut rt, vec![Update::Timeline { lead: "lead-lint".into(), before: None, window: Some(win) }]);
            rt.update(|s: &mut State, _: &mut rune::Tx| s.toggle_tool("c1"));
            rt.frame(1.0 / 60.0);
            assert_eq!(reads(&rt, "message.get"), [(CHIEF.to_string(), json!({"id": "m1"}))]);
            let texts = |rt: &rune::Runtime<State>| -> Vec<String> { rt.elements().into_iter().filter_map(|e| e.text).collect() };
            assert!(texts(&rt).contains(&super::super::READING_WHOLE.to_string()));
            assert!(rt.find("tl-tool-c1/part-1").is_none(), "no diff drawn from the trimmed input");
            let mut whole = call;
            whole["trimmed"] = json!(false);
            whole["parts"][0]["data"]["input"] =
                json!(json!({"file_path": "/w/a.go", "old_string": "warn", "new_string": "error"}).to_string());
            feed(
                &mut rt,
                vec![Update::Whole { lead: "lead-lint".into(), id: "m1".into(), message: Some(serde_json::from_value(whole).unwrap()) }],
            );
            assert!(rt.find("tl-tool-c1/part-1").is_some(), "the diff, once whole");
            assert!(!texts(&rt).contains(&super::super::READING_WHOLE.to_string()));
        }

        #[test]
        fn opening_a_trimmed_row_reads_its_message_whole_once() {
            let mut rt = runtime(Target::Lead("lead-lint".into()));
            rt.frame(DWELL + 0.05);
            let call = json!({"id": "m1", "role": "assistant", "session_id": "lead-lint", "created_at": 10, "parts": [
                {"type": "tool_call", "data": {"id": "c1", "name": "bash", "input": "{\"command\":\"go test\"}", "finished": true}}]});
            let result = json!({"id": "m2", "role": "tool", "session_id": "lead-lint", "created_at": 11, "trimmed": true, "parts": [
                {"type": "tool_result", "data": {"tool_call_id": "c1", "name": "bash", "content": "ok (cut)"}}]});
            feed(
                &mut rt,
                vec![Update::Timeline { lead: "lead-lint".into(), before: None, window: window(vec![call, result.clone()], false) }],
            );
            rt.update(|s: &mut State, _: &mut rune::Tx| s.toggle_tool("c1"));
            assert_eq!(reads(&rt, "message.get"), [(CHIEF.to_string(), json!({"id": "m2"}))]);
            let mut whole = result;
            whole["trimmed"] = json!(false);
            whole["parts"][0]["data"]["content"] = json!("ok, every line");
            feed(
                &mut rt,
                vec![Update::Whole { lead: "lead-lint".into(), id: "m2".into(), message: Some(serde_json::from_value(whole).unwrap()) }],
            );
            let held = &rt.state.timeline.as_ref().unwrap().messages[1];
            assert!(!held.trimmed);
            assert!(matches!(&held.parts[0], crate::api::Part::ToolResult(r) if r.content == "ok, every line"));
            rt.update(|s: &mut State, _: &mut rune::Tx| {
                s.toggle_tool("c1");
                s.toggle_tool("c1");
            });
            assert_eq!(reads(&rt, "message.get").len(), 1, "a whole message isn't read again");
        }

        #[test]
        fn opening_a_row_in_a_thinking_turn_whose_reasoning_came_emptied_reads_nothing_whole() {
            let mut rt = runtime(Target::Lead("lead-lint".into()));
            rt.frame(DWELL + 0.05);
            let call = json!({"id": "m1", "role": "assistant", "session_id": "lead-lint", "created_at": 10, "parts": [
                {"type": "reasoning", "data": {"thinking": "", "signature": ""}},
                {"type": "tool_call", "data": {"id": "c1", "name": "bash", "input": "{\"command\":\"go test\"}", "finished": true}}]});
            let result = json!({"id": "m2", "role": "tool", "session_id": "lead-lint", "created_at": 11, "parts": [
                {"type": "tool_result", "data": {"tool_call_id": "c1", "name": "bash", "content": "ok"}}]});
            feed(&mut rt, vec![Update::Timeline { lead: "lead-lint".into(), before: None, window: window(vec![call, result], false) }]);
            rt.update(|s: &mut State, _: &mut rune::Tx| s.toggle_tool("c1"));
            rt.frame(1.0 / 60.0);
            assert!(reads(&rt, "message.get").is_empty());
        }

        #[test]
        fn a_message_read_whole_keeps_the_run_its_window_named() {
            let mut rt = runtime(Target::Lead("lead-lint".into()));
            rt.frame(DWELL + 0.05);
            let result = json!({"id": "m2", "role": "tool", "session_id": "lead-lint", "created_at": 11, "trimmed": true, "call_id": "call-1",
                "parts": [{"type": "tool_result", "data": {"tool_call_id": "c1", "name": "bash", "content": "ok (cut)"}}]});
            let mut win = cut_bash(11).unwrap();
            win.messages[1] = serde_json::from_value(result.clone()).unwrap();
            feed(&mut rt, vec![Update::Timeline { lead: "lead-lint".into(), before: None, window: Some(win) }]);
            rt.update(|s: &mut State, _: &mut rune::Tx| s.toggle_tool("c1"));
            let mut whole = result;
            whole["trimmed"] = json!(false);
            whole.as_object_mut().unwrap().remove("call_id");
            feed(
                &mut rt,
                vec![Update::Whole { lead: "lead-lint".into(), id: "m2".into(), message: Some(serde_json::from_value(whole).unwrap()) }],
            );
            let held = &rt.state.timeline.as_ref().unwrap().messages[1];
            assert!(!held.trimmed);
            assert_eq!(held.call_id, "call-1", "message.get names no run");
        }

        fn cut_bash(updated_at: i64) -> Option<crate::api::BranchWindow> {
            let call = json!({"id": "m1", "role": "assistant", "session_id": "lead-lint", "created_at": 10, "parts": [
                {"type": "tool_call", "data": {"id": "c1", "name": "bash", "input": "{\"command\":\"go test\"}", "finished": true}}]});
            let result = json!({"id": "m2", "role": "tool", "session_id": "lead-lint", "created_at": 11, "updated_at": updated_at, "trimmed": true,
                "parts": [{"type": "tool_result", "data": {"tool_call_id": "c1", "name": "bash", "content": "ok (cut)"}}]});
            let mut win = window(vec![call, result], false)?;
            win.runs = Some(vec![crate::api::Run { call_id: "call-1".into(), ..Default::default() }]);
            Some(win)
        }

        #[test]
        fn a_row_read_whole_stays_whole_when_the_newest_window_is_read_again() {
            let mut rt = runtime(Target::Lead("lead-lint".into()));
            rt.frame(DWELL + 0.05);
            feed(&mut rt, vec![Update::Timeline { lead: "lead-lint".into(), before: None, window: cut_bash(11) }]);
            rt.update(|s: &mut State, _: &mut rune::Tx| s.toggle_tool("c1"));
            let whole = json!({"id": "m2", "role": "tool", "session_id": "lead-lint", "created_at": 11, "updated_at": 11,
                "parts": [{"type": "tool_result", "data": {"tool_call_id": "c1", "name": "bash", "content": "ok, every line"}}]});
            feed(
                &mut rt,
                vec![Update::Whole { lead: "lead-lint".into(), id: "m2".into(), message: Some(serde_json::from_value(whole).unwrap()) }],
            );
            feed(&mut rt, vec![Update::Timeline { lead: "lead-lint".into(), before: None, window: cut_bash(11) }]);
            let texts = |rt: &rune::Runtime<State>| -> Vec<String> { rt.elements().into_iter().filter_map(|e| e.text).collect() };
            assert!(!texts(&rt).contains(&super::super::UNREAD_WHOLE.to_string()), "{:?}", texts(&rt));
            assert!(texts(&rt).contains(&"ok, every line".to_string()));
            assert_eq!(reads(&rt, "message.get").len(), 1);
            feed(&mut rt, vec![Update::Timeline { lead: "lead-lint".into(), before: None, window: cut_bash(12) }]);
            assert_eq!(reads(&rt, "message.get"), [(CHIEF.to_string(), json!({"id": "m2"})), (CHIEF.to_string(), json!({"id": "m2"}))]);
            assert!(texts(&rt).contains(&super::super::READING_WHOLE.to_string()), "changed, so read whole again");
        }

        #[test]
        fn a_shut_row_whose_message_changed_isnt_read_whole_again() {
            let mut rt = runtime(Target::Lead("lead-lint".into()));
            rt.frame(DWELL + 0.05);
            feed(&mut rt, vec![Update::Timeline { lead: "lead-lint".into(), before: None, window: cut_bash(11) }]);
            rt.update(|s: &mut State, _: &mut rune::Tx| s.toggle_tool("c1"));
            let whole = json!({"id": "m2", "role": "tool", "session_id": "lead-lint", "created_at": 11, "updated_at": 11,
                "parts": [{"type": "tool_result", "data": {"tool_call_id": "c1", "name": "bash", "content": "ok, every line"}}]});
            feed(
                &mut rt,
                vec![Update::Whole { lead: "lead-lint".into(), id: "m2".into(), message: Some(serde_json::from_value(whole).unwrap()) }],
            );
            rt.update(|s: &mut State, _: &mut rune::Tx| s.toggle_tool("c1"));
            feed(&mut rt, vec![Update::Timeline { lead: "lead-lint".into(), before: None, window: cut_bash(12) }]);
            assert_eq!(reads(&rt, "message.get").len(), 1);
        }
    }
    mod draws {
        use rune::{App, Env};

        use crate::app::{State, spec};
        use crate::model::Target;

        fn runtime(target: Target) -> rune::Runtime<State> {
            let mut rt = crate::app::hooks(App::new(spec())).headless_runtime((1440.0, 4000.0), Env::new(true, 2.0));
            rt.window_focus(true);
            rt.state.select(Some(target));
            rt.state.timeline = Some(crate::fixture::lint_timeline());
            rt.frame(0.0);
            rt.frame(1.0 / 60.0);
            rt
        }

        fn texts(rt: &rune::Runtime<State>) -> Vec<String> {
            rt.elements().into_iter().filter_map(|e| e.text).collect()
        }

        fn press(rt: &mut rune::Runtime<State>, key: &str) {
            rt.click(key);
            rt.frame(1.0 / 60.0);
        }

        fn lint() -> Target {
            Target::Lead("lead-lint".into())
        }

        #[test]
        fn each_turn_is_keyed_by_its_first_message() {
            let rt = runtime(lint());
            assert!(rt.find("tl-turn-m1").is_some());
            assert!(rt.find("tl-turn-memo-m1").is_none());
        }

        #[test]
        fn a_run_marker_names_its_day_when_the_run_isnt_from_today() {
            let mut rt = runtime(lint());
            let yesterday = crate::time::midnight(crate::fixture::NOW) - 3_600_000;
            rt.update(move |s: &mut State, _: &mut rune::Tx| {
                let t = s.timeline.as_mut().unwrap();
                t.runs[0].opened_at = yesterday / 1000;
                t.changed();
            });
            rt.frame(1.0 / 60.0);
            let want = format!("Run 1 · {} {}", crate::time::day_month(yesterday), crate::time::clock(yesterday));
            assert!(texts(&rt).contains(&want), "{want}: {:?}", texts(&rt));
        }

        #[test]
        fn a_done_sheet_ends_with_the_timeline_and_its_run_markers() {
            let rt = runtime(lint());
            assert!(rt.find("timeline-lead-lint").is_some());
            let all = texts(&rt);
            let time = |minutes: i64| crate::time::clock_on(crate::fixture::NOW - minutes * 60_000, crate::fixture::NOW);
            assert!(all.contains(&format!("Run 1 · {}", time(120))), "{all:?}");
            assert!(all.contains(&format!("Run 2 · resumed by the chief · {}", time(40))), "{all:?}");
            assert!(rt.find("tl-prompt-m15-The chief").is_some(), "what the chief resumed it with");
            assert!(rt.find("tl-run-2/line").is_none(), "the marker doesn't repeat the prompt under it");
            assert!(all.iter().any(|t| t.starts_with("Four gates lack an owner now")), "the latest text shows: {all:?}");
        }

        #[test]
        fn an_answer_its_ask_row_shows_isnt_drawn_again_as_the_message_that_delivered_it() {
            let mut rt = runtime(lint());
            press(&mut rt, "tl-fold-m1");
            assert!(texts(&rt).contains(&"q12 answered: Start it as a warning; promote it on 15 Jan.".to_string()));
            assert!(rt.find("tl-prompt-m6-The chief").is_none(), "the follow-up carrying q12's answer");
            rt.update(|s: &mut State, _: &mut rune::Tx| {
                let t = s.timeline.as_mut().unwrap();
                t.asks.clear();
                t.changed();
            });
            rt.frame(1.0 / 60.0);
            assert!(rt.find("tl-prompt-m6-The chief").is_some(), "with no ask row to show it, the follow-up does");
        }

        #[test]
        fn a_folded_turn_opens_its_rows_in_place_and_a_row_opens_to_its_detail() {
            let mut rt = runtime(lint());
            assert!(rt.find("tl-fold-m1").is_some());
            assert!(rt.find("tl-tool-c-test").is_none(), "folded behind the summary");
            press(&mut rt, "tl-fold-m1");
            assert!(rt.find("tl-tool-c-test").is_some());
            let all = texts(&rt);
            assert!(all.contains(&"q12 answered: Start it as a warning; promote it on 15 Jan.".to_string()), "{all:?}");
            assert!(all.contains(&"You".to_string()), "Brodie's steer is his");
            press(&mut rt, "tl-tool-c-test");
            assert!(rt.find("tl-tool-c-test/detail").is_some());
            assert!(texts(&rt).iter().any(|t| t.contains("rules_test.go:41")));
        }

        #[test]
        fn the_summary_line_sits_under_the_latest_text_and_stays_put_when_opened() {
            let mut rt = crate::app::hooks(App::new(spec())).headless_runtime((1440.0, 900.0), Env::new(true, 2.0));
            rt.window_focus(true);
            rt.state.select(Some(lint()));
            rt.state.timeline = Some(crate::fixture::lint_timeline());
            rt.frame(0.0);
            rt.frame(1.0 / 60.0);
            let rect = |rt: &rune::Runtime<State>, key: &str| {
                rt.elements().into_iter().find(|e| e.key.as_deref() == Some(key)).map(|e| e.rect).expect(key)
            };
            rt.update(|_: &mut State, tx: &mut rune::Tx| tx.scroll_key_to("tl-fold-m1", 300.0));
            for _ in 0..10 {
                rt.frame(1.0 / 60.0);
            }
            assert!(rect(&rt, "tl-fold-m1")[1] > rect(&rt, "tl-reply-m14")[1], "the line is under the reply");
            let before = rect(&rt, "tl-fold-m1");
            let (x, y) = (before[0] + 40.0, before[1] + before[3] / 2.0);
            rt.pointer_down(x, y);
            rt.pointer_up(x, y);
            for _ in 0..30 {
                rt.frame(1.0 / 60.0);
            }
            assert!(rt.state.timeline.as_ref().unwrap().open.contains("turn:m1"));
            assert!(rect(&rt, "tl-tool-c-test")[1] < rect(&rt, "tl-reply-m14")[1], "the rows open in place, above the reply");
            let after = rect(&rt, "tl-fold-m1")[1];
            assert!((after - before[1]).abs() < 1.0, "the line moved from {} to {after}", before[1]);
        }

        #[test]
        fn an_ask_the_window_has_no_entry_for_shows_its_question_alone() {
            let mut rt = runtime(lint());
            let t = rt.state.timeline.as_mut().unwrap();
            t.asks.clear();
            t.version += 1;
            press(&mut rt, "tl-fold-m1");
            let all = texts(&rt);
            assert!(all.contains(&"Asked the chief".to_string()), "{all:?}");
            assert!(!all.iter().any(|t| t.starts_with("q12")), "{all:?}");
        }

        #[test]
        fn an_asks_line_reads_the_windows_asks_not_its_answers_words() {
            let mut rt = runtime(lint());
            let t = rt.state.timeline.as_mut().unwrap();
            let ask = t.asks.get_mut("c-ask").unwrap();
            (ask.answer, ask.by_user) = ("Ten gates\nat most".into(), true);
            t.version += 1;
            press(&mut rt, "tl-fold-m1");
            let all = texts(&rt);
            assert!(all.contains(&"You answered q12: Ten gates".to_string()), "{all:?}");
        }

        #[test]
        fn an_open_ask_shows_its_question_and_number() {
            let mut rt = runtime(lint());
            let t = rt.state.timeline.as_mut().unwrap();
            t.asks.get_mut("c-ask").unwrap().state = "proposed".into();
            t.version += 1;
            press(&mut rt, "tl-fold-m1");
            let all = texts(&rt);
            assert!(all.contains(&"Asked the chief · q12".to_string()), "{all:?}");
        }

        #[test]
        fn a_specialist_row_reads_its_own_session_and_opens_to_its_steps_then_its_result() {
            let mut rt = runtime(lint());
            press(&mut rt, "tl-fold-m1");
            press(&mut rt, "tl-tool-c-review");
            let reads: Vec<_> =
                rt.state.actions.reads().iter().filter(|c| c.method == "message.branch_path").map(|c| c.params.clone()).collect();
            assert_eq!(reads, [serde_json::json!({"session_id": "m12$$c-review", "call_id": "m12$$c-review", "limit": 200})]);
            let child = |value: serde_json::Value| -> crate::api::Message { serde_json::from_value(value).unwrap() };
            let window = crate::api::BranchWindow {
                messages: vec![
                    child(
                        serde_json::json!({"id": "s1", "role": "user", "session_id": "m12$$c-review", "call_id": "m12$$c-review", "created_at": 10,
                        "parts": [{"type": "text", "data": {"text": "Review the rule."}}]}),
                    ),
                    child(
                        serde_json::json!({"id": "s2", "role": "assistant", "session_id": "m12$$c-review", "call_id": "m12$$c-review", "created_at": 11, "parts": [
                        {"type": "tool_call", "data": {"id": "s-read", "name": "view", "input": "{\"file_path\":\"/w/lint/rules.go\"}", "finished": true}},
                        {"type": "finish", "data": {"reason": "tool_use"}}]}),
                    ),
                    child(
                        serde_json::json!({"id": "s3", "role": "tool", "session_id": "m12$$c-review", "call_id": "m12$$c-review", "created_at": 12, "parts": [
                        {"type": "tool_result", "data": {"tool_call_id": "s-read", "name": "view", "content": "package lint"}}]}),
                    ),
                    child(
                        serde_json::json!({"id": "s4", "role": "assistant", "session_id": "m12$$c-review", "call_id": "m12$$c-review", "created_at": 13, "parts": [
                        {"type": "text", "data": {"text": "Looks right; one nit."}}, {"type": "finish", "data": {"reason": "end_turn"}}]}),
                    ),
                ],
                ..Default::default()
            };
            rt.update(move |s: &mut State, _: &mut rune::Tx| {
                s.steps_arrived("lead-lint", "m12$$c-review", None, Some(window));
            });
            rt.frame(1.0 / 60.0);
            for key in ["tl-tool-c-review/steps", "tl-fold-s1", "tl-reply-s4"] {
                assert!(rt.find(key).is_some(), "no {key}");
            }
            assert!(rt.find("tl-tool-s-read").is_none(), "its steps fold as the lead's do");
            let top = |key: &str| rt.elements().into_iter().find(|e| e.key.as_deref() == Some(key)).map(|e| e.rect[1]).expect(key);
            assert!(top("tl-tool-c-review/detail") > top("tl-reply-s4"), "the result comes last");
        }

        #[test]
        fn a_specialists_original_and_resume_rows_read_their_own_call_windows() {
            let mut rt = resumed_reviewer();
            press(&mut rt, "tl-fold-m1");
            press(&mut rt, "tl-tool-c-review");
            press(&mut rt, "tl-fold-m15");
            press(&mut rt, "tl-tool-c-again");
            assert_eq!(
                branch_reads(&rt),
                [
                    serde_json::json!({"session_id": "m12$$c-review", "call_id": "m12$$c-review", "limit": 200}),
                    serde_json::json!({"session_id": "m12$$c-review", "call_id": "m17a$$c-again", "limit": 200}),
                ]
            );
        }

        fn branch_reads(rt: &rune::Runtime<State>) -> Vec<serde_json::Value> {
            rt.state.actions.reads().iter().filter(|c| c.method == "message.branch_path").map(|c| c.params.clone()).collect()
        }

        fn steps_of(call: &str, prefix: &str, reply: &str) -> Vec<crate::api::Message> {
            let m = |n: i64, role: &str, parts: serde_json::Value| -> crate::api::Message {
                serde_json::from_value(serde_json::json!({"id": format!("{prefix}{n}"), "role": role, "session_id": "m12$$c-review",
                    "call_id": call, "created_at": 10 + n, "parts": parts}))
                .unwrap()
            };
            let read = format!("{prefix}-read");
            vec![
                m(1, "user", serde_json::json!([{"type": "text", "data": {"text": "Review the rule."}}])),
                m(
                    2,
                    "assistant",
                    serde_json::json!([{"type": "tool_call", "data": {"id": read, "name": "view", "input": "{}", "finished": true}},
                    {"type": "finish", "data": {"reason": "tool_use"}}]),
                ),
                m(
                    3,
                    "tool",
                    serde_json::json!([{"type": "tool_result", "data": {"tool_call_id": read, "name": "view", "content": "package lint"}}]),
                ),
                m(
                    4,
                    "assistant",
                    serde_json::json!([{"type": "text", "data": {"text": reply}}, {"type": "finish", "data": {"reason": "end_turn"}}]),
                ),
            ]
        }

        fn resumed_reviewer() -> rune::Runtime<State> {
            let mut rt = runtime(lint());
            let resumed = |value: serde_json::Value| -> crate::api::Message { serde_json::from_value(value).unwrap() };
            rt.update(|s: &mut State, _: &mut rune::Tx| {
                let t = s.timeline.as_mut().unwrap();
                let at = t.messages.iter().position(|m| m.id == "m18").unwrap();
                t.messages.splice(at..at, [
                    resumed(serde_json::json!({"id": "m17a", "role": "assistant", "session_id": "lead-lint", "call_id": "call-lint-2", "parts": [
                        {"type": "tool_call", "data": {"id": "c-again", "name": "task", "input": "{\"resume\":\"reviewer-1\",\"prompt\":\"Look again.\"}", "finished": true}},
                        {"type": "finish", "data": {"reason": "tool_use"}}]})),
                    resumed(serde_json::json!({"id": "m17b", "role": "tool", "session_id": "lead-lint", "call_id": "call-lint-2", "parts": [
                        {"type": "tool_result", "data": {"tool_call_id": "c-again", "name": "task", "content": "Still fine."}}]})),
                ]);
                let task = crate::api::BranchTask {
                    tool_call_id: "c-again".into(),
                    call_id: "m17a$$c-again".into(),
                    session_id: "m12$$c-review".into(),
                    state: "completed".into(),
                };
                t.tasks.insert(task.tool_call_id.clone(), task);
                t.changed();
            });
            rt.frame(1.0 / 60.0);
            rt
        }

        #[test]
        fn a_specialists_original_and_resumed_rows_show_their_own_calls_steps() {
            let mut rt = resumed_reviewer();
            press(&mut rt, "tl-fold-m1");
            press(&mut rt, "tl-tool-c-review");
            press(&mut rt, "tl-fold-m15");
            press(&mut rt, "tl-tool-c-again");
            let reads: Vec<_> =
                rt.state.actions.reads().iter().filter(|c| c.method == "message.branch_path").map(|c| c.params.clone()).collect();
            assert_eq!(reads.len(), 2, "one read per row: {reads:?}");
            for (call, prefix, reply) in [("m12$$c-review", "o", "Looks right; one nit."), ("m17a$$c-again", "r", "Still right.")] {
                let window = crate::api::BranchWindow { messages: steps_of(call, prefix, reply), ..Default::default() };
                rt.update(move |s: &mut State, _: &mut rune::Tx| {
                    s.steps_arrived("lead-lint", call, None, Some(window));
                });
            }
            rt.frame(1.0 / 60.0);
            let inside = |outer: &str, inner: &str| {
                let rect = |key: &str| rt.elements().into_iter().find(|e| e.key.as_deref() == Some(key)).map(|e| e.rect);
                let (Some(o), Some(i)) = (rect(outer), rect(inner)) else { return false };
                i[1] >= o[1] && i[1] + i[3] <= o[1] + o[3]
            };
            assert!(inside("tl-tool-c-review/steps", "tl-reply-o4"), "the original's steps");
            assert!(inside("tl-tool-c-again/steps", "tl-reply-r4"), "the resume's steps");
            assert!(!inside("tl-tool-c-review/steps", "tl-reply-r4"), "not the resume's under the original");
        }

        #[test]
        fn a_specialists_cut_window_says_its_earlier_steps_arent_loaded() {
            let mut rt = runtime(lint());
            press(&mut rt, "tl-fold-m1");
            press(&mut rt, "tl-tool-c-review");
            let window = crate::api::BranchWindow {
                messages: steps_of("m12$$c-review", "o", "Looks right.")[1..].to_vec(),
                has_earlier: true,
                ..Default::default()
            };
            rt.update(move |s: &mut State, _: &mut rune::Tx| {
                s.steps_arrived("lead-lint", "m12$$c-review", None, Some(window));
            });
            rt.frame(1.0 / 60.0);
            assert!(rt.find("tl-tool-c-review/steps/earlier").is_some());
        }

        #[test]
        fn show_earlier_in_a_specialists_steps_reads_before_its_oldest_step_and_prepends() {
            let mut rt = runtime(lint());
            press(&mut rt, "tl-fold-m1");
            press(&mut rt, "tl-tool-c-review");
            let all = steps_of("m12$$c-review", "o", "Looks right.");
            let window = crate::api::BranchWindow { messages: all[2..].to_vec(), has_earlier: true, ..Default::default() };
            rt.update(move |s: &mut State, _: &mut rune::Tx| {
                s.steps_arrived("lead-lint", "m12$$c-review", None, Some(window));
            });
            rt.frame(1.0 / 60.0);
            assert!(texts(&rt).contains(&"Earlier steps not loaded · Show earlier".to_string()), "{:?}", texts(&rt));
            press(&mut rt, "tl-tool-c-review/steps/earlier");
            press(&mut rt, "tl-tool-c-review/steps/earlier");
            assert_eq!(
                branch_reads(&rt)[1..],
                [serde_json::json!({"session_id": "m12$$c-review", "call_id": "m12$$c-review", "limit": 200, "before": "o3"})],
                "one earlier read at a time"
            );
            let earlier = crate::api::BranchWindow { messages: all[..2].to_vec(), ..Default::default() };
            rt.update(move |s: &mut State, _: &mut rune::Tx| {
                s.steps_arrived("lead-lint", "m12$$c-review", Some("o3".into()), Some(earlier));
            });
            rt.frame(1.0 / 60.0);
            let steps = &rt.state.timeline.as_ref().unwrap().specialists["m12$$c-review"];
            assert_eq!(steps.messages.iter().map(|m| m.id.as_str()).collect::<Vec<_>>(), ["o1", "o2", "o3", "o4"]);
            assert!(rt.find("tl-tool-c-review/steps/earlier").is_none());
        }

        #[test]
        fn an_earlier_steps_page_for_steps_a_newer_window_replaced_is_dropped() {
            let mut rt = runtime(lint());
            press(&mut rt, "tl-fold-m1");
            press(&mut rt, "tl-tool-c-review");
            let all = steps_of("m12$$c-review", "o", "Looks right.");
            let arrive = |rt: &mut rune::Runtime<State>, before: Option<&str>, messages: Vec<crate::api::Message>| {
                let window = crate::api::BranchWindow { messages, has_earlier: true, ..Default::default() };
                let before = before.map(str::to_string);
                rt.update(move |s: &mut State, _: &mut rune::Tx| {
                    s.steps_arrived("lead-lint", "m12$$c-review", before, Some(window));
                });
            };
            arrive(&mut rt, None, all[2..].to_vec());
            press(&mut rt, "tl-tool-c-review/steps/earlier");
            let newer = steps_of("m12$$c-review", "n", "Looks right now.");
            arrive(&mut rt, None, newer[2..].to_vec());
            arrive(&mut rt, Some("o3"), all[..2].to_vec());
            let steps = &rt.state.timeline.as_ref().unwrap().specialists["m12$$c-review"];
            assert_eq!(steps.messages.iter().map(|m| m.id.as_str()).collect::<Vec<_>>(), ["n3", "n4"]);
            assert!(steps.has_earlier && !steps.reading_earlier);
        }

        #[test]
        fn a_step_read_whole_stays_whole_when_its_steps_are_read_again() {
            let mut rt = runtime(lint());
            press(&mut rt, "tl-fold-m1");
            press(&mut rt, "tl-tool-c-review");
            let cut = |updated_at: i64| {
                let mut steps = steps_of("m12$$c-review", "o", "Looks right.");
                (steps[2].trimmed, steps[2].updated_at) = (true, updated_at);
                crate::api::BranchWindow { messages: steps, ..Default::default() }
            };
            let come = |rt: &mut rune::Runtime<State>, window: crate::api::BranchWindow| {
                rt.update(move |s: &mut State, _: &mut rune::Tx| {
                    s.steps_arrived("lead-lint", "m12$$c-review", None, Some(window));
                });
                rt.frame(1.0 / 60.0);
            };
            come(&mut rt, cut(13));
            press(&mut rt, "tl-fold-o1");
            press(&mut rt, "tl-tool-o-read");
            let gets = |rt: &rune::Runtime<State>| rt.state.actions.reads().iter().filter(|c| c.method == "message.get").count();
            assert_eq!(gets(&rt), 1);
            let whole =
                Some(steps_of("m12$$c-review", "o", "Looks right.")[2].clone()).map(|m| crate::api::Message { updated_at: 13, ..m });
            rt.update(move |s: &mut State, _: &mut rune::Tx| {
                s.whole_arrived("lead-lint", "o3", whole);
            });
            come(&mut rt, cut(13));
            assert!(!texts(&rt).contains(&crate::timeline::UNREAD_WHOLE.to_string()), "{:?}", texts(&rt));
            assert_eq!(gets(&rt), 1);
            come(&mut rt, cut(14));
            assert_eq!(gets(&rt), 2, "changed, so read whole again");
        }

        fn running_reviewer() -> rune::Runtime<State> {
            let mut rt = runtime(lint());
            rt.state.timeline.as_mut().unwrap().tasks.get_mut("c-review").unwrap().state = "running".into();
            press(&mut rt, "tl-fold-m1");
            press(&mut rt, "tl-tool-c-review");
            steps_come(&mut rt);
            rt
        }

        fn steps_come(rt: &mut rune::Runtime<State>) {
            let window = crate::api::BranchWindow { messages: steps_of("m12$$c-review", "o", "Looking."), ..Default::default() };
            rt.update(move |s: &mut State, _: &mut rune::Tx| {
                s.steps_arrived("lead-lint", "m12$$c-review", None, Some(window));
            });
            rt.frame(1.0 / 60.0);
        }

        #[test]
        fn a_running_specialist_reads_its_newest_steps_every_five_seconds_while_its_row_is_open() {
            let mut rt = running_reviewer();
            assert_eq!(branch_reads(&rt).len(), 1);
            rt.frame(super::super::STEPS_EVERY - 0.5);
            assert_eq!(branch_reads(&rt).len(), 1, "not before the tick");
            rt.frame(0.6);
            rt.frame(1.0 / 60.0);
            assert_eq!(branch_reads(&rt).len(), 2, "on the tick");
            assert_eq!(branch_reads(&rt)[1], serde_json::json!({"session_id": "m12$$c-review", "call_id": "m12$$c-review", "limit": 200}));
            rt.frame(super::super::STEPS_EVERY + 0.1);
            rt.frame(1.0 / 60.0);
            assert_eq!(branch_reads(&rt).len(), 2, "never while a read is out");
            steps_come(&mut rt);
            press(&mut rt, "tl-tool-c-review");
            rt.frame(super::super::STEPS_EVERY + 0.1);
            rt.frame(1.0 / 60.0);
            assert_eq!(branch_reads(&rt).len(), 2, "not once its row is shut");
        }

        #[test]
        fn a_specialists_failed_steps_read_is_tried_again_when_its_row_is_reopened() {
            let mut rt = runtime(lint());
            press(&mut rt, "tl-fold-m1");
            press(&mut rt, "tl-tool-c-review");
            assert_eq!(branch_reads(&rt).len(), 1);
            rt.update(|s: &mut State, _: &mut rune::Tx| {
                s.steps_arrived("lead-lint", "m12$$c-review", None, None);
            });
            rt.frame(1.0 / 60.0);
            press(&mut rt, "tl-tool-c-review");
            press(&mut rt, "tl-tool-c-review");
            assert_eq!(branch_reads(&rt).len(), 2, "reopening reads its steps again");
        }

        #[test]
        fn a_specialist_that_ends_is_read_once_more_and_then_not_again() {
            let mut rt = running_reviewer();
            let data = serde_json::json!({"call_id": "m12$$c-review", "session_id": "m12$$c-review", "parent_id": "lead-lint", "state": "completed"});
            let call: crate::api::SubagentCall = serde_json::from_value(data).unwrap();
            rt.update(move |s: &mut State, _: &mut rune::Tx| s.timeline_call(&call));
            rt.frame(super::super::CALL_SETTLE + 0.05);
            rt.frame(1.0 / 60.0);
            assert_eq!(branch_reads(&rt).len(), 2, "its change reads it again");
            steps_come(&mut rt);
            rt.frame(super::super::STEPS_EVERY + 0.1);
            rt.frame(1.0 / 60.0);
            assert_eq!(branch_reads(&rt).len(), 2, "no tick once it ended");
        }

        #[test]
        fn a_specialist_row_whose_task_the_window_doesnt_name_says_its_steps_arent_available() {
            let mut rt = runtime(lint());
            let t = rt.state.timeline.as_mut().unwrap();
            let task = t.tasks.remove("c-review").unwrap();
            t.version += 1;
            press(&mut rt, "tl-fold-m1");
            press(&mut rt, "tl-tool-c-review");
            assert!(texts(&rt).contains(&"Its steps aren't available".to_string()), "{:?}", texts(&rt));
            assert!(!texts(&rt).contains(&"Reading its steps…".to_string()));
            assert!(branch_reads(&rt).is_empty());
            let held = rt.state.timeline.as_ref().unwrap();
            let window = crate::api::BranchWindow {
                messages: held.messages.clone(),
                runs: Some(held.runs.clone()),
                tasks: vec![task],
                ..Default::default()
            };
            rt.update(move |s: &mut State, _: &mut rune::Tx| {
                s.timeline_arrived("lead-lint", None, Some(window));
            });
            rt.frame(1.0 / 60.0);
            assert_eq!(branch_reads(&rt), [serde_json::json!({"session_id": "m12$$c-review", "call_id": "m12$$c-review", "limit": 200})]);
            assert!(texts(&rt).contains(&"Reading its steps…".to_string()));
        }

        #[test]
        fn a_running_specialist_reads_its_steps_again_once_its_call_settles() {
            let mut rt = runtime(lint());
            press(&mut rt, "tl-fold-m1");
            press(&mut rt, "tl-tool-c-review");
            let window = crate::api::BranchWindow { messages: steps_of("m12$$c-review", "o", "Looking."), ..Default::default() };
            rt.update(move |s: &mut State, _: &mut rune::Tx| {
                s.steps_arrived("lead-lint", "m12$$c-review", None, Some(window));
            });
            let count = |rt: &rune::Runtime<State>| rt.state.actions.reads().iter().filter(|c| c.method == "message.branch_path").count();
            assert_eq!(count(&rt), 1);
            let changed = |rt: &mut rune::Runtime<State>| {
                let data = serde_json::json!({"call_id": "m12$$c-review", "session_id": "m12$$c-review", "parent_id": "lead-lint", "state": "running"});
                let call: crate::api::SubagentCall = serde_json::from_value(data).unwrap();
                rt.update(move |s: &mut State, _: &mut rune::Tx| s.timeline_call(&call));
                rt.frame(1.0 / 60.0);
            };
            changed(&mut rt);
            changed(&mut rt);
            assert_eq!(count(&rt), 1, "not mid-burst");
            rt.frame(super::super::CALL_SETTLE + 0.05);
            rt.frame(1.0 / 60.0);
            assert_eq!(count(&rt), 2, "once its call settles");
            assert_eq!(rt.state.timeline.as_ref().unwrap().reread_at, None, "the lead's own window isn't read again");
            rt.frame(1.0);
            assert_eq!(count(&rt), 2, "and only once");
        }

        #[test]
        fn the_summary_line_counts_what_it_folds() {
            let rt = runtime(lint());
            let line = rt.elements().into_iter().find(|e| e.key.as_deref() == Some("tl-fold-m1/parts")).and_then(|e| e.text);
            assert_eq!(
                line.as_deref().map(|l| l.split(" · ").take(3).collect::<Vec<_>>().join(" · ")),
                Some("4 tools · 1 agent · 1 failed".into())
            );
        }

        #[test]
        fn opening_a_trimmed_row_reads_it_whole() {
            let mut rt = runtime(lint());
            press(&mut rt, "tl-fold-m15");
            press(&mut rt, "tl-tool-c-count");
            let reads: Vec<_> = rt.state.actions.reads().iter().filter(|c| c.method == "message.get").map(|c| c.params.clone()).collect();
            assert_eq!(reads, [serde_json::json!({"id": "m17"})]);
            assert!(texts(&rt).contains(&super::super::READING_WHOLE.to_string()));
        }

        #[test]
        fn show_earlier_shows_while_older_messages_exist() {
            let mut rt = runtime(lint());
            assert!(rt.find("timeline-earlier").is_none());
            rt.state.timeline.as_mut().unwrap().has_earlier = true;
            rt.state.timeline.as_mut().unwrap().version += 1;
            rt.frame(1.0 / 60.0);
            press(&mut rt, "timeline-earlier");
            let reads: Vec<_> =
                rt.state.actions.reads().iter().filter(|c| c.method == "message.branch_path").map(|c| c.params.clone()).collect();
            assert_eq!(reads, [serde_json::json!({"session_id": "lead-lint", "limit": 200, "before": "m1"})]);
        }

        fn cut_lint() -> crate::timeline::Timeline {
            let mut t = crate::fixture::lint_timeline();
            let brief = t.messages[0].clone();
            let words = |m: &crate::api::Message| match &m.parts[..] {
                [crate::api::Part::Text(text), ..] => text.clone(),
                _ => String::new(),
            };
            t.runs[0].opener_id = "m1".into();
            t.runs[0].opener_text = words(&brief);
            t.runs[1].opener_id = "m15".into();
            t.runs[1].opener_text = "Brodie wants `gate-owner` to be an error once fewer than five gates lack an owner.".into();
            t.runs[1].source = "orchestrator".into();
            let at = t.messages.iter().position(|m| m.id == "m16").unwrap();
            t.messages.drain(..at);
            t.has_earlier = true;
            t.version += 1;
            t
        }

        #[test]
        fn a_large_resumed_leads_newest_window_shows_every_run_marker_and_the_briefs_first_lines() {
            let mut rt = runtime(lint());
            rt.update(|s: &mut State, _: &mut rune::Tx| s.timeline = Some(cut_lint()));
            rt.frame(1.0 / 60.0);
            let all = texts(&rt);
            let time = |minutes: i64| crate::time::clock_on(crate::fixture::NOW - minutes * 60_000, crate::fixture::NOW);
            assert!(all.contains(&format!("Run 1 · {}", time(120))), "{all:?}");
            assert!(all.iter().any(|t| t.contains("lint rule to tally")), "the brief's first lines: {all:?}");
            assert!(!all.iter().any(|t| t.contains("Report the PR")), "only its first lines: {all:?}");
            assert!(all.contains(&format!("Run 2 · resumed by the chief · {}", time(40))), "{all:?}");
            assert!(!all.iter().any(|t| t.contains("(continued)")), "{all:?}");
            for run in [1, 2] {
                assert!(rt.find(&format!("tl-run-{run}/earlier")).is_none(), "run {run}'s marker reads nothing");
            }
            let top = |key: &str| rt.elements().into_iter().find(|e| e.key.as_deref() == Some(key)).map(|e| e.rect[1]).expect(key);
            assert!(top("timeline-earlier") > top("tl-run-2"), "one Show earlier at the edge of what's held, under the markers");
            press(&mut rt, "timeline-earlier");
            let reads: Vec<_> =
                rt.state.actions.reads().iter().filter(|c| c.method == "message.branch_path").map(|c| c.params.clone()).collect();
            assert_eq!(reads, [serde_json::json!({"session_id": "lead-lint", "limit": 200, "before": "m16"})]);
        }

        #[test]
        fn an_opener_show_earlier_brings_in_takes_its_marker_in_place() {
            let mut rt = runtime(lint());
            let mut t = cut_lint();
            let whole = crate::fixture::lint_timeline();
            let earlier = whole.messages.iter().take_while(|m| m.id != "m16").cloned().collect();
            t.take_earlier("m16", crate::api::BranchWindow { messages: earlier, ..Default::default() });
            rt.update(move |s: &mut State, _: &mut rune::Tx| s.timeline = Some(t));
            rt.frame(1.0 / 60.0);
            assert!(rt.find("tl-run-2/earlier").is_none());
            assert!(rt.find("tl-run-1/earlier").is_none());
            assert_eq!(rt.elements().into_iter().filter(|e| e.key.as_deref() == Some("tl-run-2")).count(), 1);
            assert!(texts(&rt).iter().any(|t| t.starts_with("Four gates lack an owner now")));
        }

        fn asking(target: Target, lead: &'static str, question: i64) -> rune::Runtime<State> {
            let mut rt = runtime(target);
            rt.update(move |s: &mut State, _: &mut rune::Tx| {
                let mut t = crate::fixture::timeline_of(lead);
                let ask = t.asks.get_mut("c-ask").unwrap();
                (ask.question_id, ask.state, ask.answer) = (question, "proposed".into(), String::new());
                t.open.insert("turn:m1".into());
                t.version += 1;
                s.timeline = Some(t);
            });
            rt.frame(1.0 / 60.0);
            rt
        }

        fn hold_ends(rt: &mut rune::Runtime<State>) {
            rt.frame(crate::actions::HOLD + 0.1);
            rt.frame(1.0 / 60.0);
        }

        #[test]
        fn accepting_an_open_ask_in_the_timeline_sends_what_the_docks_accept_does() {
            let mut docked = asking(Target::Question(41), "lead-retry", 41);
            press(&mut docked, "dock-accept");
            hold_ends(&mut docked);
            let mut in_place = asking(Target::Question(41), "lead-retry", 41);
            press(&mut in_place, "tl-ask-c-ask/accept");
            assert!(in_place.state.actions.captured().is_empty(), "held, as the dock's is");
            hold_ends(&mut in_place);
            assert_eq!(in_place.state.actions.captured(), docked.state.actions.captured());
            assert_eq!(in_place.state.actions.captured().len(), 1);
        }

        #[test]
        fn editing_an_open_ask_in_the_timeline_opens_the_answer_field_with_its_proposal() {
            let mut rt = asking(Target::Question(41), "lead-retry", 41);
            press(&mut rt, "tl-ask-c-ask/edit");
            assert_eq!(rt.state.dock.mode, crate::app::Mode::Edit);
            assert!(rt.state.dock.answer.focused);
            assert!(rt.find("answer-field").is_some());
            let mut own = asking(Target::Question(41), "lead-retry", 41);
            press(&mut own, "tl-ask-c-ask/own");
            assert_eq!(own.state.dock.mode, crate::app::Mode::Own);
        }

        #[test]
        fn an_open_ask_on_a_page_it_isnt_selected_on_links_to_its_question() {
            let mut rt = asking(Target::Question(57), "lead-alerts", 58);
            rt.update(|s: &mut State, _: &mut rune::Tx| {
                let event = crate::wire::StreamMsg::Event(crate::fixture::structured_question());
                s.model.apply(crate::model::Update::Stream("chief".into(), event));
            });
            rt.frame(1.0 / 60.0);
            assert!(rt.find("tl-ask-c-ask/accept").is_none());
            press(&mut rt, "tl-ask-c-ask/answer");
            assert_eq!(rt.state.selected, Some(Target::Question(58)));
        }

        #[test]
        fn a_closed_sheet_shows_its_timeline() {
            let mut rt = crate::app::hooks(App::new(spec())).headless_runtime((1440.0, 4000.0), Env::new(true, 2.0));
            rt.window_focus(true);
            rt.state.select(Some(Target::Closed("lead-tidepool".into())));
            let mut timeline = crate::fixture::lint_timeline();
            timeline.lead = "lead-tidepool".into();
            rt.state.timeline = Some(timeline);
            rt.frame(0.0);
            assert!(rt.find("timeline-lead-tidepool").is_some());
        }
    }
}
