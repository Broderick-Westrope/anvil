//! The turn fold: how a lead's messages split into runs and turns, what each turn folds, and
//! how an opened row reads (see `gui/AGENTS.md` § Showing a transcript).

use std::collections::{BTreeMap, BTreeSet};

use super::{BRIEF_LINES, Timeline};
use crate::api::{BranchAsk, Injection, Message, Part, Run, ToolCall, ToolResult};
use crate::readable;

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Who {
    Brief,
    Chief,
    You,
    Anvil,
}

impl Who {
    pub fn word(self) -> &'static str {
        match self {
            Who::Brief => "Brief",
            Who::Chief => "The chief",
            Who::You => "You",
            Who::Anvil => "Anvil",
        }
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub enum Opener {
    Chief,
    You,
    Job,
    Anvil,
}

impl Opener {
    fn words(self) -> &'static str {
        match self {
            Opener::Chief => "resumed by the chief",
            Opener::You => "resumed by you",
            Opener::Job => "woken by a job",
            Opener::Anvil => "restarted by Anvil",
        }
    }

    pub(super) fn of(run: Option<&Run>, inj: Option<&Injection>) -> Option<Opener> {
        match run.map_or("", |run| run.opened_by.as_str()) {
            "chief" => Some(Opener::Chief),
            "you" => Some(Opener::You),
            "job" => Some(Opener::Job),
            "anvil" => Some(Opener::Anvil),
            _ => inj.map(|inj| match who(inj) {
                Who::Brief | Who::Chief => Opener::Chief,
                Who::You => Opener::You,
                Who::Anvil => Opener::Anvil,
            }),
        }
    }
}

pub fn who(inj: &Injection) -> Who {
    match inj.source.as_str() {
        _ if inj.by_user => Who::You,
        "human" => Who::You,
        "orchestrator" => Who::Chief,
        _ => Who::Anvil,
    }
}

#[derive(Clone, Debug, PartialEq)]
pub struct Marker {
    pub run: usize,
    pub by: Option<Opener>,
    pub at: i64,
    pub line: String,
    pub continued: bool,
}

impl Marker {
    pub fn heading(&self, time: &str) -> String {
        match self.by {
            _ if self.continued => format!("Run {} (continued)", self.run),
            Some(by) => format!("Run {} · {} · {time}", self.run, by.words()),
            None => format!("Run {} · {time}", self.run),
        }
    }
}

#[derive(Clone, Debug, PartialEq)]
pub enum Item<'a> {
    /// `answers` is the question whose answer the prompt only delivers to a
    /// running lead, 0 for any other prompt.
    Prompt {
        id: &'a str,
        who: Who,
        text: String,
        answers: i64,
    },
    Notice {
        id: &'a str,
        text: String,
    },
    Text {
        id: &'a str,
        text: String,
    },
    Tool(Tool<'a>),
}

#[derive(Clone, Debug, PartialEq)]
pub struct Tool<'a> {
    pub call: &'a ToolCall,
    pub result: Option<&'a ToolResult>,
    pub holder: Option<&'a Message>,
    pub running: bool,
    pub from: &'a str,
    pub from_trimmed: bool,
}

impl Tool<'_> {
    pub fn trimmed(&self) -> Vec<&str> {
        let call = self.from_trimmed.then_some(self.from);
        let result = self.holder.filter(|m| m.trimmed).map(|m| m.id.as_str());
        call.into_iter().chain(result).collect()
    }
}

impl Tool<'_> {
    pub fn failed(&self) -> bool {
        self.result.is_some_and(|r| r.is_error)
    }

    pub fn agent(&self) -> bool {
        matches!(self.call.name.as_str(), "task" | "agent" | "agentic_fetch")
    }

    pub fn specialist(&self) -> bool {
        matches!(self.call.name.as_str(), "task" | "agent")
    }
}

#[derive(Clone, Debug, Default, PartialEq)]
pub struct Counts {
    pub tools: usize,
    pub agents: usize,
    pub running: usize,
    pub failed: usize,
    pub duration_ms: i64,
    pub unloaded: bool,
}

impl Counts {
    fn of(items: &[Item]) -> Counts {
        let mut counts = Counts::default();
        for item in items {
            let Item::Tool(tool) = item else { continue };
            if tool.agent() {
                counts.agents += 1;
            } else {
                counts.tools += 1;
            }
            if tool.running {
                counts.running += 1;
            } else if tool.failed() {
                counts.failed += 1;
            }
        }
        counts
    }

    pub fn parts(&self) -> Vec<(String, bool)> {
        let mut parts: Vec<(String, bool)> = [
            (self.tools, "tool", "tools", false),
            (self.agents, "agent", "agents", false),
            (self.running, "running", "running", false),
            (self.failed, "failed", "failed", true),
        ]
        .into_iter()
        .filter(|(n, ..)| *n > 0)
        .map(|(n, one, many, bad)| (format!("{n} {}", if n == 1 { one } else { many }), bad))
        .collect();
        if parts.is_empty() {
            parts.push(("earlier text".to_string(), false));
        }
        if self.unloaded {
            parts.push((UNLOADED.to_string(), false));
            return parts;
        }
        let duration = duration_words(self.duration_ms);
        if !duration.is_empty() {
            parts.push((duration, false));
        }
        parts
    }
}

pub const UNLOADED: &str = "earlier steps not loaded";

pub fn duration_words(ms: i64) -> String {
    let secs = ms / 1000;
    match (secs / 3600, secs % 3600 / 60, secs % 60) {
        (0, 0, 0) => String::new(),
        (0, 0, s) => format!("{s}s"),
        (0, m, s) => format!("{m}m{s}s"),
        (h, m, s) => format!("{h}h{m}m{s}s"),
    }
}

#[derive(Clone, Debug, PartialEq)]
pub struct Turn<'a> {
    pub key: &'a str,
    pub span: &'a [Message],
    pub marker: Option<Marker>,
    pub head: Vec<Item<'a>>,
    pub folded: Vec<Item<'a>>,
    pub reply: Option<Item<'a>>,
    pub after: Vec<Item<'a>>,
    pub counts: Option<Counts>,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum Role {
    Human,
    Injected,
    Assistant,
    Tool,
    Compaction,
    Other,
}

fn injections(message: &Message) -> impl Iterator<Item = &Injection> {
    message.parts.iter().filter_map(|part| if let Part::Injection(inj) = part { Some(inj) } else { None })
}

fn role(message: &Message) -> Role {
    match message.role.as_str() {
        "user" if message.message_type == "branch_summary" => Role::Human,
        "user" if matches!(message.message_type.as_str(), "job_event" | "subagent_injection") || injections(message).next().is_some() => {
            Role::Injected
        }
        "user" => Role::Human,
        "assistant" if message.message_type == "compaction" => Role::Compaction,
        "assistant" => Role::Assistant,
        "tool" => Role::Tool,
        _ => Role::Other,
    }
}

fn finish_reason(message: &Message) -> &str {
    message.parts.iter().find_map(|part| if let Part::Finish { reason, .. } = part { Some(reason.as_str()) } else { None }).unwrap_or("")
}

fn continues_run(prev: &Message) -> bool {
    match role(prev) {
        Role::Human | Role::Injected | Role::Tool => true,
        Role::Assistant => prev.parts.iter().any(|part| matches!(part, Part::ToolCall(_))) || finish_reason(prev) == "tool_use",
        Role::Compaction | Role::Other => false,
    }
}

pub(super) fn starts_turn(prev: &Message, message: &Message) -> bool {
    match role(message) {
        Role::Human | Role::Compaction => true,
        Role::Injected => !continues_run(prev),
        _ => false,
    }
}

fn text_of(message: &Message) -> String {
    let texts: Vec<&str> =
        message.parts.iter().filter_map(|part| if let Part::Text(text) = part { Some(text.trim()) } else { None }).collect();
    texts.into_iter().filter(|t| !t.is_empty()).collect::<Vec<_>>().join("\n\n")
}

fn new_run(messages: &[Message], at: usize) -> bool {
    let call = messages[at].call_id.as_str();
    !call.is_empty() && (at == 0 || messages[at - 1].call_id != call)
}

fn marker(messages: &[Message], start: usize, whole: bool, runs: &[Run]) -> Option<Marker> {
    let opener = &messages[start];
    if runs.is_empty() {
        return None;
    }
    if start == 0 && whole && role(opener) == Role::Human {
        let at = runs.first().map(opened_at).filter(|at| *at > 0).unwrap_or(opener.created_at) * 1000;
        return Some(Marker { run: 1, by: None, at, line: String::new(), continued: false });
    }
    if !new_run(messages, start) {
        return None;
    }
    let run = runs.iter().position(|run| run.call_id == opener.call_id)?;
    let at = Some(opened_at(&runs[run])).filter(|at| *at > 0).unwrap_or(opener.created_at) * 1000;
    let marker = Marker { run: run + 1, by: None, at, line: String::new(), continued: false };
    let opened_before = !runs[run].opener_id.is_empty() && runs[run].opener_id != opener.id;
    Some(match injections(opener).find(|inj| inj.kind == "resume") {
        Some(inj) => Marker { by: Opener::of(Some(&runs[run]), Some(inj)), ..marker },
        None if start == 0 && opened_before => return None,
        None if start == 0 => Marker { continued: true, ..marker },
        None => marker,
    })
}

fn opened_at(run: &Run) -> i64 {
    if run.opened_at > 0 { run.opened_at } else { run.created_at }
}

pub fn earlier_markers(messages: &[Message], runs: &[Run], has_earlier: bool) -> Vec<Marker> {
    if !has_earlier {
        return Vec::new();
    }
    let held: BTreeSet<&str> = messages.iter().map(|m| m.id.as_str()).collect();
    let first = messages.first().map_or(i64::MAX, |m| m.created_at);
    let mut runs: Vec<&Run> = runs.iter().collect();
    runs.sort_by_key(|run| run.created_at);
    runs.iter()
        .enumerate()
        .filter_map(|(n, run)| {
            let at = opened_at(run);
            if run.opener_id.is_empty() || held.contains(run.opener_id.as_str()) || at > first {
                return None;
            }
            let marker = Marker { run: n + 1, by: None, at: at * 1000, line: String::new(), continued: false };
            if n == 0 {
                let line = run.opener_text.trim().lines().take(BRIEF_LINES).collect::<Vec<_>>().join("\n");
                return Some(Marker { line, ..marker });
            }
            let inj = (run.by_user || !run.source.is_empty()).then(|| Injection {
                source: run.source.clone(),
                by_user: run.by_user,
                ..Injection::default()
            });
            let by = Opener::of(Some(run), inj.as_ref());
            Some(Marker { by, line: readable::first_line(&run.opener_text), ..marker })
        })
        .collect()
}

pub fn turns<'a>(messages: &'a [Message], runs: &[Run], whole: bool, running: bool) -> Vec<Turn<'a>> {
    let mut runs = runs.to_vec();
    runs.sort_by_key(|run| run.created_at);
    let results: BTreeMap<&str, (&ToolResult, &Message)> = messages
        .iter()
        .flat_map(|m| {
            m.parts
                .iter()
                .filter_map(move |part| if let Part::ToolResult(r) = part { Some((r.tool_call_id.as_str(), (r, m))) } else { None })
        })
        .collect();
    let mut bounds: Vec<usize> = Vec::new();
    for (at, message) in messages.iter().enumerate() {
        if at == 0 || starts_turn(&messages[at - 1], message) || new_run(messages, at) {
            bounds.push(at);
        }
    }
    let count = bounds.len();
    bounds
        .iter()
        .enumerate()
        .map(|(n, &start)| {
            let end = bounds.get(n + 1).copied().unwrap_or(messages.len());
            let last = n + 1 == count;
            let marker = marker(messages, start, whole, &runs);
            turn(&messages[start..end], start == 0 && whole, start == 0 && !whole, marker, &results, last, running)
        })
        .collect()
}

fn turn<'a>(
    messages: &'a [Message],
    first: bool,
    edge: bool,
    marker: Option<Marker>,
    results: &BTreeMap<&str, (&'a ToolResult, &'a Message)>,
    last: bool,
    running: bool,
) -> Turn<'a> {
    let opener = &messages[0];
    let mid_run = edge && role(opener) == Role::Injected && !injections(opener).any(|inj| inj.kind == "resume");
    let ended =
        !last || messages.iter().rev().find(|m| role(m) == Role::Assistant).is_some_and(|m| !matches!(finish_reason(m), "" | "tool_use"));
    let mut items: Vec<Item<'a>> = Vec::new();
    let mut head_len = 0;
    let mut reply: Option<usize> = None;
    for (at, message) in messages.iter().enumerate() {
        let id = message.id.as_str();
        match role(message) {
            Role::Human => {
                let who = if first && at == 0 { Who::Brief } else { Who::Chief };
                items.push(Item::Prompt { id, who, text: text_of(message), answers: 0 });
            }
            Role::Injected if message.message_type == "job_event" => {
                items.push(Item::Notice { id, text: readable::first_line(&text_of(message)) });
            }
            Role::Injected => {
                let held: Vec<&Injection> = injections(message).collect();
                if held.is_empty() {
                    items.push(Item::Prompt { id, who: Who::Chief, text: text_of(message), answers: 0 });
                }
                for inj in held {
                    let answers = if inj.kind == "resume" { 0 } else { inj.question_id };
                    items.push(Item::Prompt { id, who: who(inj), text: inj.text.trim().to_string(), answers });
                }
            }
            Role::Compaction => items.push(Item::Notice { id, text: "Context compacted".to_string() }),
            Role::Assistant => {
                for part in &message.parts {
                    match part {
                        Part::Text(text) if !text.trim().is_empty() => {
                            reply = Some(items.len());
                            items.push(Item::Text { id, text: text.trim().to_string() });
                        }
                        Part::ToolCall(call) => {
                            let found = results.get(call.id.as_str());
                            items.push(Item::Tool(Tool {
                                call,
                                result: found.map(|(r, _)| *r),
                                holder: found.map(|(_, m)| *m),
                                running: found.is_none() && !ended && running,
                                from: id,
                                from_trimmed: message.trimmed,
                            }));
                        }
                        _ => {}
                    }
                }
            }
            Role::Tool | Role::Other => {}
        }
        if at == 0 && !mid_run && matches!(role(message), Role::Human | Role::Injected) {
            head_len = items.len();
        }
    }
    let key = opener.id.as_str();
    let duration_ms = duration(messages);
    let unloaded = mid_run || matches!(role(opener), Role::Assistant | Role::Tool | Role::Other);
    if let Some(reply) = reply.filter(|_| head_len > 0 || unloaded) {
        let after = items.split_off(reply + 1);
        let reply_item = items.pop();
        let folded = items.split_off(head_len);
        let counts = (!folded.is_empty()).then(|| Counts { duration_ms, unloaded, ..Counts::of(&folded) });
        return Turn { key, span: messages, marker, head: items, folded, reply: reply_item, after, counts };
    }
    if silent_wake(messages) {
        let counts = Some(Counts { duration_ms, ..Counts::of(&items) });
        return Turn { key, span: messages, marker, head: Vec::new(), folded: items, reply: None, after: Vec::new(), counts };
    }
    let after = items.split_off(head_len);
    Turn { key, span: messages, marker, head: items, folded: Vec::new(), reply: None, after, counts: None }
}

pub fn turn_version(turn: &Turn, t: &Timeline) -> u64 {
    use std::hash::{Hash, Hasher};
    let mut hasher = std::collections::hash_map::DefaultHasher::new();
    let mut ids: BTreeSet<&str> = BTreeSet::new();
    shape(turn.span, &mut ids, &mut hasher);
    turn.marker.as_ref().map(|m| (m.run, m.by, m.at, &m.line, m.continued)).hash(&mut hasher);
    for item in turn.head.iter().chain(&turn.folded).chain(&turn.after) {
        if let Item::Tool(tool) = item
            && let Some(ask) = t.asks.get(&tool.call.id)
        {
            (ask.question_id, &ask.state, &ask.answer, ask.by_user).hash(&mut hasher);
        }
        if let Item::Tool(tool) = item
            && tool.specialist()
        {
            let task = t.tasks.get(&tool.call.id);
            task.map(|task| &task.call_id).hash(&mut hasher);
            let steps = task.and_then(|task| t.specialists.get(&task.call_id));
            steps.map(|steps| (steps.reading, steps.reading_earlier, steps.failed, steps.has_earlier)).hash(&mut hasher);
            if let Some(steps) = steps {
                shape(&steps.messages, &mut ids, &mut hasher);
            }
        }
    }
    for key in &t.open {
        if key.split_once(':').is_some_and(|(_, id)| ids.contains(id)) {
            key.hash(&mut hasher);
        }
    }
    for id in t.fetching.keys().filter(|id| ids.contains(id.as_str())) {
        id.hash(&mut hasher);
    }
    hasher.finish()
}

fn shape<'a>(messages: &'a [Message], ids: &mut BTreeSet<&'a str>, hasher: &mut impl std::hash::Hasher) {
    use std::hash::Hash;
    for m in messages {
        (&m.id, m.updated_at, m.trimmed, m.parts.len()).hash(hasher);
        ids.insert(m.id.as_str());
        for part in &m.parts {
            std::mem::discriminant(part).hash(hasher);
            part_size(part).hash(hasher);
            if let Part::ToolCall(call) = part {
                ids.insert(call.id.as_str());
            }
        }
    }
}

fn part_size(part: &Part) -> (usize, bool) {
    match part {
        Part::Text(text) => (text.len(), false),
        Part::ToolCall(call) => (call.input.len(), call.finished),
        Part::ToolResult(result) => (result.content.len() + result.metadata.len(), result.is_error),
        Part::Finish { reason, details } => (reason.len() + details.len(), false),
        Part::Binary(name) => (name.len(), false),
        Part::Compaction(compaction) => (compaction.summary.len(), false),
        Part::Injection(inj) => (inj.text.len(), inj.by_user),
        Part::Other => (0, false),
    }
}

fn silent_wake(messages: &[Message]) -> bool {
    messages[0].message_type == "job_event"
        && messages.iter().rev().find(|m| role(m) == Role::Assistant).is_some_and(|m| finish_reason(m) == "end_turn")
        && messages
            .iter()
            .skip(1)
            .all(|m| matches!(role(m), Role::Assistant | Role::Tool) && (role(m) == Role::Tool || text_of(m).is_empty()))
}

fn duration(messages: &[Message]) -> i64 {
    let start = messages[0].created_at * 1000;
    let end = messages
        .iter()
        .flat_map(|m| {
            let results = m.parts.iter().filter_map(|part| if let Part::ToolResult(r) = part { Some(r.finished_at) } else { None });
            results.chain([m.updated_at.max(m.created_at) * 1000])
        })
        .max()
        .unwrap_or(0);
    if start > 0 && end > start { end - start } else { 0 }
}

pub fn ask_line(ask: &BranchAsk) -> Option<String> {
    let id = ask.question_id;
    match ask.state.as_str() {
        "answered" if ask.by_user => Some(format!("You answered q{id}: {}", readable::first_line(&ask.answer))),
        "answered" => Some(format!("q{id} answered: {}", readable::first_line(&ask.answer))),
        "dismissed" => Some(format!("q{id} dismissed")),
        _ => None,
    }
}

pub const OUTPUT_LINES: usize = 200;

#[derive(Clone, Debug, PartialEq)]
pub enum Section {
    Code(String),
    Diff(Vec<(char, String)>),
    Markdown(String),
    Note(String),
}

pub fn detail(tool: &Tool) -> Vec<(&'static str, Section)> {
    let input: serde_json::Map<String, serde_json::Value> =
        serde_json::from_str::<serde_json::Value>(&tool.call.input).ok().and_then(|v| v.as_object().cloned()).unwrap_or_default();
    let field = |names: &[&str]| readable::field(&input, names);
    let code = |text: String| Section::Code(text);
    let path = || ("File", code(field(&["file_path", "path"])));
    let (mut parts, output): (Vec<(&'static str, Section)>, &'static str) = match tool.call.name.as_str() {
        "bash" => (vec![("Command", code(field(&["command"])))], "Output"),
        "view" | "read" => (vec![path()], "Content"),
        "edit" | "multiedit" => {
            let edits: Vec<(String, String)> = match input.get("edits").and_then(serde_json::Value::as_array) {
                Some(edits) => edits
                    .iter()
                    .filter_map(serde_json::Value::as_object)
                    .map(|edit| (readable::field(edit, &["old_string"]), readable::field(edit, &["new_string"])))
                    .collect(),
                None => vec![(field(&["old_string"]), field(&["new_string"]))],
            };
            let mut diff = Vec::new();
            for (old, new) in edits {
                diff.extend(old.lines().map(|line| ('-', line.to_string())));
                diff.extend(new.lines().map(|line| ('+', line.to_string())));
            }
            return vec![path(), ("Change", Section::Diff(diff))];
        }
        "write" => return vec![path(), ("Content", code(clip_lines(&field(&["content"]))))],
        "task" | "agent" => {
            let report = tool.result.map(|r| r.content.trim().to_string()).unwrap_or_default();
            let shown = if report.is_empty() { outcome_note(tool) } else { Section::Markdown(report) };
            return vec![("Result", shown)];
        }
        _ => {
            let pretty = serde_json::to_string_pretty(&serde_json::Value::Object(input.clone())).unwrap_or_default();
            (vec![("Input", code(pretty))], "Output")
        }
    };
    let shown = match tool.result {
        Some(result) if result.mime_type.starts_with("image/") => {
            (output, Section::Note("An image, which this view doesn't show; the TUI does".to_string()))
        }
        Some(result) if result.is_error => ("Error", code(clip_lines(result.content.trim_end()))),
        Some(result) => (output, code(clip_lines(result.content.trim_end()))),
        None => ("Output", outcome_note(tool)),
    };
    parts.push(shown);
    parts
}

fn outcome_note(tool: &Tool) -> Section {
    Section::Note(if tool.running { "Running…" } else { "No result" }.to_string())
}

fn clip_lines(text: &str) -> String {
    let lines = text.lines().count();
    if lines <= OUTPUT_LINES {
        return text.to_string();
    }
    let kept: Vec<&str> = text.lines().take(OUTPUT_LINES).collect();
    format!("{}\n… {} more lines", kept.join("\n"), lines - OUTPUT_LINES)
}
