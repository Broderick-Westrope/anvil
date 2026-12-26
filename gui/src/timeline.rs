//! A lead's timeline, across every run of it: its session's branch read in windows with
//! `message.branch_path`, folded into turns as the TUI's turn fold does (`../GLOSSARY.md`
//! § Turn Fold, Go's `internal/ui/chat/turn_fold.go`), each run opened by a marker.

use std::collections::BTreeMap;

use crate::api::{Injection, Message, Part, Question, Run, ToolCall, ToolResult};
use crate::readable;

/// Who wrote a prompt the timeline shows.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Who {
    /// The first message of the lead's session: the chief's brief.
    Brief,
    Chief,
    You,
    Anvil,
}

impl Who {
    /// The label over the prompt.
    pub fn word(self) -> &'static str {
        match self {
            Who::Brief => "Brief",
            Who::Chief => "The chief",
            Who::You => "You",
            Who::Anvil => "Anvil",
        }
    }

    fn by(self) -> &'static str {
        match self {
            Who::Brief | Who::Chief => "the chief",
            Who::You => "you",
            Who::Anvil => "Anvil",
        }
    }
}

/// Who an injection's `source` names: `human` is Brodie, `orchestrator` the chief.
pub fn who(source: &str) -> Who {
    match source {
        "human" => Who::You,
        "orchestrator" => Who::Chief,
        _ => Who::Anvil,
    }
}

/// Where a run starts: its number from 1, who resumed it (none for the first), when (Unix ms) and
/// the first line of what it was started or resumed with.
#[derive(Clone, Debug, PartialEq)]
pub struct Marker {
    pub run: usize,
    pub by: Option<Who>,
    pub at: i64,
    pub line: String,
}

impl Marker {
    /// "Run 2 · resumed by the chief · 14:02", with `time` the marker's time as shown.
    pub fn heading(&self, time: &str) -> String {
        match self.by {
            Some(by) => format!("Run {} · resumed by {} · {time}", self.run, by.by()),
            None => format!("Run {} · {time}", self.run),
        }
    }
}

/// One thing a turn shows.
#[derive(Clone, Debug, PartialEq)]
pub enum Item<'a> {
    /// A message to the lead: its brief, a resume or follow-up, or a steer.
    Prompt {
        id: &'a str,
        who: Who,
        text: String,
    },
    /// A notice the harness put in front of it, or a compaction.
    Notice {
        id: &'a str,
        text: String,
    },
    /// Text the lead wrote.
    Text {
        id: &'a str,
        text: String,
    },
    Tool(Tool<'a>),
}

/// A tool call with its result, the message holding that result (which `message.branch_path` may
/// have trimmed), and whether it still runs.
#[derive(Clone, Debug, PartialEq)]
pub struct Tool<'a> {
    pub call: &'a ToolCall,
    pub result: Option<&'a ToolResult>,
    pub holder: Option<&'a Message>,
    pub running: bool,
}

impl Tool<'_> {
    pub fn failed(&self) -> bool {
        self.result.is_some_and(|r| r.is_error)
    }

    /// A specialist or fetch agent, which the fold counts as an agent.
    pub fn agent(&self) -> bool {
        matches!(self.call.name.as_str(), "task" | "agent" | "agentic_fetch")
    }
}

/// What a fold hides: tool and agent rows, how many still run or failed, and how long the turn
/// ran, ms (0 when unknown).
#[derive(Clone, Debug, Default, PartialEq)]
pub struct Counts {
    pub tools: usize,
    pub agents: usize,
    pub running: usize,
    pub failed: usize,
    pub duration_ms: i64,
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

    /// The summary line's parts, each with whether it shows in the error colour: the counts that
    /// aren't zero, "earlier text" when there are none, then the duration.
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
        let duration = duration_words(self.duration_ms);
        if !duration.is_empty() {
            parts.push((duration, false));
        }
        parts
    }
}

/// A duration as Go's `time.Duration` prints whole seconds: "45s", "2m10s", "1h2m0s"; empty
/// under a second.
pub fn duration_words(ms: i64) -> String {
    let secs = ms / 1000;
    match (secs / 3600, secs % 3600 / 60, secs % 60) {
        (0, 0, 0) => String::new(),
        (0, 0, s) => format!("{s}s"),
        (0, m, s) => format!("{m}m{s}s"),
        (h, m, s) => format!("{h}h{m}m{s}s"),
    }
}

/// One turn: the prompt that started it, the rows folded behind its summary, its latest text and
/// the rows after that text.
#[derive(Clone, Debug, PartialEq)]
pub struct Turn<'a> {
    /// Its first message's ID.
    pub key: &'a str,
    pub marker: Option<Marker>,
    pub head: Vec<Item<'a>>,
    pub folded: Vec<Item<'a>>,
    pub reply: Option<Item<'a>>,
    pub after: Vec<Item<'a>>,
    /// Some when anything is folded.
    pub counts: Option<Counts>,
}

/// How a message takes part in deciding where turns start (Go's `turnRole`).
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
    let ordinary = message.message_type.is_empty() || message.message_type == "message";
    match message.role.as_str() {
        "user" if message.message_type == "subagent_injection" || injections(message).next().is_some() => Role::Injected,
        "user" if message.message_type == "job_event" => Role::Injected,
        "user" if ordinary => Role::Human,
        "assistant" if message.message_type == "compaction" => Role::Compaction,
        "assistant" if ordinary => Role::Assistant,
        "tool" => Role::Tool,
        _ => Role::Other,
    }
}

fn finish_reason(message: &Message) -> &str {
    message.parts.iter().find_map(|part| if let Part::Finish { reason, .. } = part { Some(reason.as_str()) } else { None }).unwrap_or("")
}

/// A run is still going after `prev`, so an injection after it joins it.
fn continues_run(prev: &Message) -> bool {
    match role(prev) {
        Role::Human | Role::Injected | Role::Tool => true,
        Role::Assistant => finish_reason(prev) == "tool_use",
        Role::Compaction | Role::Other => false,
    }
}

fn starts_turn(prev: &Message, message: &Message) -> bool {
    match role(message) {
        Role::Human | Role::Compaction => true,
        Role::Injected => !continues_run(prev),
        _ => false,
    }
}

/// The text parts of a message, joined.
fn text_of(message: &Message) -> String {
    let texts: Vec<&str> =
        message.parts.iter().filter_map(|part| if let Part::Text(text) = part { Some(text.trim()) } else { None }).collect();
    texts.into_iter().filter(|t| !t.is_empty()).collect::<Vec<_>>().join("\n\n")
}

/// The run `message` opens, by its place in `runs` (oldest first), and its injection: a resume
/// whose call is a run after the first.
fn opens_run<'a>(message: &'a Message, runs: &[Run]) -> Option<(usize, &'a Injection)> {
    injections(message)
        .filter(|inj| inj.kind == "resume")
        .find_map(|inj| runs.iter().position(|run| run.call_id == inj.call_id).filter(|at| *at > 0).map(|at| (at, inj)))
}

/// Splits `messages` (oldest first) into turns. `whole` says they start at the session's first
/// message, the brief, which opens run 1; `running` says the lead's run is going, so a call with
/// no result still runs.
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
        if at == 0 || starts_turn(&messages[at - 1], message) || opens_run(message, &runs).is_some() {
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
            turn(&messages[start..end], start == 0 && whole, &runs, &results, last, running)
        })
        .collect()
}

fn turn<'a>(
    messages: &'a [Message],
    first: bool,
    runs: &[Run],
    results: &BTreeMap<&str, (&'a ToolResult, &'a Message)>,
    last: bool,
    running: bool,
) -> Turn<'a> {
    let opener = &messages[0];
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
                items.push(Item::Prompt { id, who, text: text_of(message) });
            }
            Role::Injected if message.message_type == "job_event" => {
                items.push(Item::Notice { id, text: readable::first_line(&text_of(message)) });
            }
            Role::Injected => {
                let held: Vec<&Injection> = injections(message).collect();
                if held.is_empty() {
                    items.push(Item::Prompt { id, who: Who::Chief, text: text_of(message) });
                }
                for inj in held {
                    items.push(Item::Prompt { id, who: who(&inj.source), text: inj.text.trim().to_string() });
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
                            }));
                        }
                        _ => {}
                    }
                }
            }
            Role::Tool | Role::Other => {}
        }
        if at == 0 && matches!(role(message), Role::Human | Role::Injected) {
            head_len = items.len();
        }
    }
    let marker = if first && role(opener) == Role::Human {
        let at = runs.first().filter(|run| run.created_at > 0).map_or(opener.created_at, |run| run.created_at) * 1000;
        Some(Marker { run: 1, by: None, at, line: readable::first_line(&text_of(opener)) })
    } else {
        opens_run(opener, runs).map(|(at, inj)| Marker {
            run: at + 1,
            by: Some(who(&inj.source)),
            at: if runs[at].created_at > 0 { runs[at].created_at } else { opener.created_at } * 1000,
            line: readable::first_line(&inj.text),
        })
    };
    let key = opener.id.as_str();
    let duration_ms = duration(messages);
    if let Some(reply) = reply.filter(|_| head_len > 0) {
        let after = items.split_off(reply + 1);
        let reply_item = items.pop();
        let folded = items.split_off(head_len);
        let counts = (!folded.is_empty()).then(|| Counts { duration_ms, ..Counts::of(&folded) });
        return Turn { key, marker, head: items, folded, reply: reply_item, after, counts };
    }
    if silent_wake(messages) {
        let counts = Some(Counts { duration_ms, ..Counts::of(&items) });
        return Turn { key, marker, head: Vec::new(), folded: items, reply: None, after: Vec::new(), counts };
    }
    let after = items.split_off(head_len);
    Turn { key, marker, head: items, folded: Vec::new(), reply: None, after, counts: None }
}

/// A wake that wrote nothing: it starts with a notice, holds no message from a person, no text and
/// no compaction, and ends on `end_turn`.
fn silent_wake(messages: &[Message]) -> bool {
    messages[0].message_type == "job_event"
        && messages.iter().rev().find(|m| role(m) == Role::Assistant).is_some_and(|m| finish_reason(m) == "end_turn")
        && messages
            .iter()
            .skip(1)
            .all(|m| matches!(role(m), Role::Assistant | Role::Tool) && (role(m) == Role::Tool || text_of(m).is_empty()))
}

/// How long a turn ran, ms: from its first message to the latest result or message in it.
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

/// How a lead question ended, as the timeline shows its `ask_chief` call.
#[derive(Clone, Debug, PartialEq)]
pub enum Settled {
    Answered(String),
    Dismissed,
}

/// The question an `ask_chief` result filed: "Asked the chief: question q12. …" or "Filed ask
/// q61 …".
pub fn question_id(result: &str) -> Option<i64> {
    ["question q", "ask q"].iter().find_map(|lead_in| {
        let rest = &result[result.find(lead_in)? + lead_in.len()..];
        let digits: String = rest.chars().take_while(char::is_ascii_digit).collect();
        digits.parse().ok()
    })
}

/// The questions that ended, by ID: from the answers and dismissals injected into the session,
/// which a closed lead still holds, then from `questions` (the lead's, as the host lists them).
pub fn settled(messages: &[Message], questions: &[Question]) -> BTreeMap<i64, Settled> {
    let mut out = BTreeMap::new();
    for inj in messages.iter().flat_map(injections).filter(|inj| inj.question_id > 0) {
        let ended = if inj.text.contains("dismissed your question") {
            Settled::Dismissed
        } else {
            Settled::Answered(inj.text.split_once("\n\n").map_or(inj.text.as_str(), |(_, body)| body).trim().to_string())
        };
        out.insert(inj.question_id, ended);
    }
    for q in questions {
        match q.state.as_str() {
            "dismissed" => {
                out.insert(q.question_id, Settled::Dismissed);
            }
            "answered" if !q.answer.trim().is_empty() => {
                out.insert(q.question_id, Settled::Answered(q.answer.trim().to_string()));
            }
            _ => {}
        }
    }
    out
}

/// An answered ask's one line: "q12 answered: Yes", or "q12 dismissed".
pub fn ask_line(id: i64, settled: &Settled) -> String {
    match settled {
        Settled::Answered(answer) => format!("q{id} answered: {}", readable::first_line(answer)),
        Settled::Dismissed => format!("q{id} dismissed"),
    }
}

/// How many lines of a tool's output an opened row shows.
pub const OUTPUT_LINES: usize = 200;

/// One part of an opened tool row.
#[derive(Clone, Debug, PartialEq)]
pub enum Section {
    /// A command, path or output, in mono.
    Code(String),
    /// An edit: removed lines (`-`) then added ones (`+`).
    Diff(Vec<(char, String)>),
    /// A specialist's prompt or report.
    Markdown(String),
    Note(String),
}

/// What an opened tool row shows, each part under its label: its input, then its output.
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

/// `text` cut to [`OUTPUT_LINES`], saying how many lines it left out.
fn clip_lines(text: &str) -> String {
    let lines = text.lines().count();
    if lines <= OUTPUT_LINES {
        return text.to_string();
    }
    let kept: Vec<&str> = text.lines().take(OUTPUT_LINES).collect();
    format!("{}\n… {} more lines", kept.join("\n"), lines - OUTPUT_LINES)
}

#[cfg(test)]
mod tests {
    use serde_json::{Value, json};

    use super::*;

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
        msg(
            &format!("inj-{call_id}-{kind}"),
            "user",
            "subagent_injection",
            2_000,
            vec![
                text(&format!("<injected_message source=\"{source}\">{t}</injected_message>")),
                json!({"type": "injection", "data": {"source": source, "kind": kind, "text": t, "call_id": call_id}}),
            ],
        )
    }

    fn brief() -> Message {
        msg("m1", "user", "message", 1_000, vec![text("Add a lint rule for tally's gates\n\nKeep it a warning.")])
    }

    fn run(call_id: &str, at: i64) -> Run {
        Run { call_id: call_id.into(), kind: "new".into(), state: "completed".into(), created_at: at, finished_at: 0, cost: 0.0 }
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

    /// A finished run: the brief, a lookup, a failed command and the reply.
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
    fn a_turn_with_nothing_before_its_text_folds_nothing() {
        let messages = vec![brief(), msg("m2", "assistant", "message", 1_010, vec![text("Done already."), finish("end_turn")])];
        let turn = &turns(&messages, &[], true, false)[0];
        assert!(turn.folded.is_empty());
        assert_eq!(turn.counts, None);
    }

    #[test]
    fn a_steer_mid_run_stays_in_its_turn_and_is_labelled_brodies() {
        let mut messages = finished_run();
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
        let mut messages = finished_run();
        messages.push(injection("orchestrator", "resume", "Promote the rule to an error\nonce the backlog is under five", "call-2"));
        messages.push(msg("m7", "assistant", "message", 2_010, vec![text("Promoted."), finish("end_turn")]));
        let runs = [run("call-1", 1_000), run("call-2", 2_005)];
        let turns = turns(&messages, &runs, true, false);
        assert_eq!(turns.len(), 2);
        assert_eq!(turns[0].marker, Some(Marker { run: 1, by: None, at: 1_000_000, line: "Add a lint rule for tally's gates".into() }));
        assert_eq!(
            turns[1].marker,
            Some(Marker { run: 2, by: Some(Who::Chief), at: 2_005_000, line: "Promote the rule to an error".into() })
        );
        assert_eq!(texts(&turns[1].head), ["The chief: Promote the rule to an error\nonce the backlog is under five"]);
    }

    #[test]
    fn a_marker_reads_who_resumed_the_run() {
        let resumed = Marker { run: 2, by: Some(Who::Chief), at: 0, line: String::new() };
        assert_eq!(resumed.heading("14:02"), "Run 2 · resumed by the chief · 14:02");
        assert_eq!(Marker { by: Some(who("human")), ..resumed.clone() }.heading("14:02"), "Run 2 · resumed by you · 14:02");
        assert_eq!(Marker { run: 1, by: None, ..resumed }.heading("09:10"), "Run 1 · 09:10");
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
        let counts = Counts { tools: 2, agents: 1, running: 1, failed: 1, duration_ms: 130_400 };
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

    #[test]
    fn an_ask_reads_its_question_id_and_how_it_ended() {
        assert_eq!(question_id("Asked the chief: question q12. Its answer arrives as a message at a later step."), Some(12));
        assert_eq!(question_id("Filed ask q61 in his queue."), Some(61));
        assert_eq!(question_id("no question here"), None);
        let answer = msg(
            "a1",
            "user",
            "subagent_injection",
            5,
            vec![json!({"type": "injection", "data": {"source": "orchestrator", "kind": "follow_up", "call_id": "call-1",
                "text": "The chief answered your question q12:\n\nYes, as a warning.", "question_id": 12}})],
        );
        let dismissed: Question = serde_json::from_value(json!({"question_id": 13, "state": "dismissed", "dismissal": true})).unwrap();
        let answered: Question =
            serde_json::from_value(json!({"question_id": 14, "state": "answered", "answer": "Use ferry's\nowners"})).unwrap();
        let open: Question = serde_json::from_value(json!({"question_id": 15, "state": "open"})).unwrap();
        let settled = settled(&[answer], &[dismissed, answered, open]);
        assert_eq!(settled.get(&12), Some(&Settled::Answered("Yes, as a warning.".into())));
        assert_eq!(settled.get(&13), Some(&Settled::Dismissed));
        assert_eq!(settled.get(&14), Some(&Settled::Answered("Use ferry's\nowners".into())));
        assert_eq!(settled.get(&15), None);
        assert_eq!(ask_line(14, &settled[&14]), "q14 answered: Use ferry's");
        assert_eq!(ask_line(13, &settled[&13]), "q13 dismissed");
    }
    fn tool_of<'a>(call: &'a ToolCall, result: Option<&'a ToolResult>) -> Tool<'a> {
        Tool { call, result, holder: None, running: false }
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
}
