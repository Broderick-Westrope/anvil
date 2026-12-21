use std::fmt;

use serde_json::{Map, Value};

#[derive(Clone, Debug, Default, PartialEq)]
pub struct Label {
    pub verb: String,
    pub object: String,
    pub detail: String,
}

pub fn is_lookup(name: &str) -> bool {
    matches!(name, "view" | "read" | "ls" | "grep" | "glob")
}

pub fn field(input: &Map<String, Value>, names: &[&str]) -> String {
    names.iter().find_map(|name| input.get(*name).and_then(Value::as_str)).unwrap_or_default().to_string()
}

pub fn first_line(text: &str) -> String {
    text.lines().map(str::trim).find(|line| !line.is_empty()).unwrap_or_default().to_string()
}

pub fn clip(text: &str, max: usize) -> String {
    if text.chars().count() <= max {
        return text.to_string();
    }
    let cut: String = text.chars().take(max.saturating_sub(1)).collect();
    format!("{}…", cut.trim_end())
}

pub fn short_path(path: &str) -> String {
    let parts: Vec<&str> = path.trim_end_matches('/').rsplit('/').take(2).collect();
    parts.into_iter().rev().collect::<Vec<_>>().join("/")
}

fn host(url: &str) -> String {
    let rest = url.split_once("://").map_or(url, |(_, rest)| rest);
    rest.split('/').next().unwrap_or(rest).to_string()
}

fn capitalize(text: &str) -> String {
    let mut chars = text.chars();
    match chars.next() {
        Some(first) => first.to_uppercase().chain(chars).collect(),
        None => String::new(),
    }
}

fn humanize(name: &str) -> String {
    capitalize(name.strip_prefix("mcp_").unwrap_or(name).replace(['_', '-'], " ").trim())
}

pub fn specialist_name(kind: &str) -> String {
    let name = humanize(kind);
    match name.strip_prefix("Devils ") {
        Some(rest) => format!("Devil's {rest}"),
        None => name,
    }
}

pub fn label(name: &str, input: &Map<String, Value>) -> Label {
    let described = first_line(&field(input, &["description"]));
    let plain = |verb: &str, detail: String| Label { verb: verb.to_string(), object: clip(&first_line(&detail), 80), detail };
    let on_path = |verb: &str| {
        let path = field(input, &["file_path", "path"]);
        Label { verb: verb.to_string(), object: short_path(&path), detail: path }
    };
    match name {
        "bash" => {
            let command = field(input, &["command"]);
            if described.is_empty() {
                Label { verb: "Run".to_string(), object: program(&command), detail: command }
            } else {
                Label { verb: described, object: String::new(), detail: command }
            }
        }
        "task" | "agent" => {
            let prompt = field(input, &["prompt"]);
            let verb = if described.is_empty() { clip(&first_line(&prompt), 80) } else { described };
            Label { verb, object: String::new(), detail: prompt }
        }
        "view" | "read" => on_path("Read"),
        "ls" => on_path("List"),
        "edit" | "multiedit" => on_path("Edit"),
        "write" => on_path("Write"),
        "grep" => plain("Search for", field(input, &["pattern"])),
        "glob" => plain("Find", field(input, &["pattern"])),
        "sourcegraph" => plain("Search code for", field(input, &["query"])),
        "web_search" => plain("Search the web for", field(input, &["query"])),
        "call_mcp_tool" => {
            let what = format!("{} {}", field(input, &["server"]), field(input, &["tool"]));
            Label {
                verb: capitalize(what.trim()),
                object: String::new(),
                detail: input.get("arguments").map(Value::to_string).unwrap_or_default(),
            }
        }
        "fetch" | "web_fetch" | "agentic_fetch" | "download" => {
            let url = field(input, &["url"]);
            let verb = if name == "download" { "Download" } else { "Fetch" };
            Label { verb: verb.to_string(), object: host(&url), detail: url }
        }
        "ask_chief" => plain("Ask the chief", field(input, &["question"])),
        "job_output" if described.is_empty() => {
            Label { verb: "Wait for a job".to_string(), object: String::new(), detail: field(input, &["shell_id"]) }
        }
        "todos" => Label { verb: "Update the todo list".to_string(), ..Label::default() },
        _ if !described.is_empty() => Label { verb: described, object: String::new(), detail: humanize(name) },
        _ if input.contains_key("file_path") || input.contains_key("path") => on_path(&humanize(name)),
        _ => {
            let main = ["query", "pattern", "symbol", "url", "name"].iter().find_map(|key| input.get(*key).and_then(Value::as_str));
            let detail = main.or_else(|| input.values().find_map(Value::as_str)).unwrap_or_default().to_string();
            plain(&humanize(name), detail)
        }
    }
}

pub fn activity(tool: &str, description: &str) -> String {
    let described = first_line(description);
    if !described.is_empty() {
        return clip(&described, 120);
    }
    let doing = match tool {
        "view" | "read" | "ls" => "Reading",
        "edit" | "multiedit" | "write" => "Editing",
        "grep" | "glob" | "sourcegraph" => "Searching",
        "web_search" => "Searching the web",
        "fetch" | "web_fetch" | "agentic_fetch" | "download" => "Reading the web",
        "bash" => "Running a command",
        "task" | "agent" => "Running a specialist",
        "job_output" => "Waiting for a job",
        "ask_chief" => "Asking the chief",
        "todos" => "Updating the todo list",
        "" => "",
        _ => "Working",
    };
    doing.to_string()
}

/// Splits a command at its first top-level `;`, `&&`, `|` or `||`: the part before, the
/// separator and the rest.
fn split_top(command: &str) -> Option<(&str, &str, &str)> {
    let (mut depth, mut quote) = (0usize, None::<char>);
    let bytes = command.as_bytes();
    for (at, c) in command.char_indices() {
        let split = |width: usize| Some((&command[..at], &command[at..at + width], &command[at + width..]));
        match (quote, c) {
            (Some(open), _) if c == open => quote = None,
            (Some(_), _) => {}
            (None, '"' | '\'') => quote = Some(c),
            (None, '(') => depth += 1,
            (None, ')') => depth = depth.saturating_sub(1),
            (None, ';') if depth == 0 => return split(1),
            (None, '&') if depth == 0 && bytes.get(at + 1) == Some(&b'&') => return split(2),
            (None, '|') if depth == 0 => return split(if bytes.get(at + 1) == Some(&b'|') { 2 } else { 1 }),
            _ => {}
        }
    }
    None
}

fn words(segment: &str) -> Vec<&str> {
    let mut out = Vec::new();
    let (mut start, mut quote) = (None::<usize>, None::<char>);
    for (at, c) in segment.char_indices() {
        match (quote, c) {
            (Some(open), _) if c == open => quote = None,
            (Some(_), _) => {}
            (None, '"' | '\'') => {
                quote = Some(c);
                start.get_or_insert(at);
            }
            (None, c) if c.is_whitespace() => {
                if let Some(from) = start.take() {
                    out.push(&segment[from..at]);
                }
            }
            _ => {
                start.get_or_insert(at);
            }
        }
    }
    out.extend(start.map(|from| &segment[from..]));
    out
}

fn is_assignment(word: &str) -> bool {
    word.split_once('=').is_some_and(|(name, _)| {
        name.starts_with(|c: char| c.is_ascii_alphabetic() || c == '_') && name.chars().all(|c| c.is_ascii_alphanumeric() || c == '_')
    })
}

fn is_setup(segment: &str) -> bool {
    let segment = segment.trim();
    let words = words(segment);
    segment.starts_with("cd ") || segment.starts_with("export ") || (!words.is_empty() && words.into_iter().all(is_assignment))
}

pub fn program(command: &str) -> String {
    let line = first_line(command);
    let mut rest = line.as_str();
    while let Some((head, _, tail)) = split_top(rest) {
        if !is_setup(head) {
            break;
        }
        rest = tail;
    }
    let mut words = words(rest).into_iter().skip_while(|word| is_assignment(word));
    let Some(first) = words.next() else { return clip(&line, 80) };
    let mut out = vec![first.rsplit('/').next().unwrap_or(first)];
    for word in words.take(2) {
        if !word.starts_with(|c: char| c.is_ascii_alphabetic()) || !word.chars().all(|c| c.is_ascii_alphanumeric() || c == '-' || c == '_')
        {
            break;
        }
        out.push(word);
    }
    out.join(" ")
}

pub fn subagent_id(result: &str) -> Option<String> {
    let last = result.trim_end().lines().last()?;
    last.strip_prefix("subagent_id: ").map(|id| id.trim().to_string())
}

pub fn kind_of_handle(handle: &str) -> String {
    match handle.rsplit_once('-') {
        Some((kind, suffix)) if !kind.is_empty() && suffix.chars().all(|c| c.is_ascii_hexdigit()) => kind.to_string(),
        _ if handle.is_empty() => "specialist".to_string(),
        _ => handle.to_string(),
    }
}

#[derive(Clone, Debug, PartialEq)]
pub struct Report {
    pub handle: String,
    pub state: String,
    pub outcome: Option<Outcome>,
}

/// What a specialist's report concluded: its verdict, if it gave one, and the rest (finding
/// counts or its first sentence).
#[derive(Clone, Debug, Default, PartialEq)]
pub struct Outcome {
    pub verdict: String,
    pub detail: String,
}

impl fmt::Display for Outcome {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match (self.verdict.is_empty(), self.detail.is_empty()) {
            (false, false) => write!(f, "{} · {}", self.verdict, self.detail),
            (false, true) => f.write_str(&self.verdict),
            (true, _) => f.write_str(&self.detail),
        }
    }
}

pub fn reports(notice: &str) -> Vec<Report> {
    let mut out = Vec::new();
    let mut lines = notice.lines().peekable();
    while let Some(line) = lines.next() {
        let Some(header) = line.strip_prefix("- Subagent ").and_then(|rest| rest.strip_suffix(':')) else { continue };
        let handle = header.split_whitespace().next().unwrap_or_default().to_string();
        let state = header.rsplit(' ').next().unwrap_or_default().to_string();
        let mut body = Vec::new();
        while let Some(next) = lines.peek() {
            if !next.is_empty() && !next.starts_with("  ") {
                break;
            }
            body.push(next.strip_prefix("  ").unwrap_or(next));
            lines.next();
        }
        out.push(Report { handle, state, outcome: outcome(&body.join("\n")) });
    }
    out
}

pub fn exit_code(metadata: &str) -> Option<i64> {
    #[derive(serde::Deserialize)]
    struct Exit {
        exit_code: Option<i64>,
    }
    serde_json::from_str::<Exit>(metadata).ok().and_then(|exit| exit.exit_code)
}

/// Whether a bash call failed: a search or comparison that ends the command exits 1 when it
/// found nothing or a difference, unless `||` or an `&&` after something other than setup joins
/// it, where the 1 may be the part before.
pub fn command_failed(command: &str, code: i64) -> bool {
    if code == 0 {
        return false;
    }
    let mut segments = vec![(None, command.lines().last().unwrap_or_default())];
    while let Some((head, separator, tail)) = segments.last().and_then(|(_, rest)| split_top(rest)) {
        let at = segments.len() - 1;
        segments[at].1 = head;
        segments.push((Some(separator), tail));
    }
    let mut at = segments.len() - 1;
    let alone = loop {
        match segments[at].0 {
            None | Some(";" | "|") => break true,
            Some("&&") if is_setup(segments[at - 1].1) => at -= 1,
            _ => break false,
        }
    };
    let program = program(segments[segments.len() - 1].1);
    let search =
        ["rg", "grep", "egrep", "git grep", "diff", "cmp"].iter().any(|name| program == *name || program.starts_with(&format!("{name} ")));
    !(search && code == 1 && alone)
}

pub fn is_receipt(result: &str) -> bool {
    first_line(result).starts_with("Started subagent ")
}

pub fn is_queued(result: &str) -> bool {
    let first = first_line(result);
    first.starts_with("Subagent ") && first.contains(" is still running, so your message was queued")
}

pub fn is_finishing(result: &str) -> bool {
    let first = first_line(result);
    first.starts_with("Subagent ") && first.contains(" is finishing; resume it after its result arrives")
}

fn strip_markdown(line: &str) -> String {
    let line = line.trim().trim_start_matches(['#', '>', ' ']);
    let line = line.strip_prefix("- ").or_else(|| line.strip_prefix("* ")).unwrap_or(line);
    line.replace("**", "").replace("__", "").trim().to_string()
}

fn sentences(text: &str) -> Vec<&str> {
    let mut out = Vec::new();
    let mut rest = text.trim();
    while !rest.is_empty() {
        let sentence = first_sentence(rest);
        rest = rest[sentence.len()..].trim_start();
        out.push(sentence);
    }
    out
}

fn closes_abbreviation(before: &str) -> bool {
    let lower = before.to_lowercase();
    ["e.g", "i.e", "etc", "vs"]
        .iter()
        .any(|short| lower.strip_suffix(short).is_some_and(|rest| !rest.ends_with(|c: char| c.is_alphanumeric() || c == '.')))
}

fn first_sentence(text: &str) -> &str {
    let end = text
        .char_indices()
        .find(|&(at, c)| matches!(c, '.' | '!' | '?') && text[at + 1..].starts_with(' ') && !(c == '.' && closes_abbreviation(&text[..at])))
        .map(|(at, _)| at + 1);
    &text[..end.unwrap_or(text.len())]
}

fn says_nothing(line: &str) -> bool {
    let plain = strip_markdown(line);
    let numbered = plain.split_once(". ").filter(|(n, _)| !n.is_empty() && n.chars().all(|c| c.is_ascii_digit()));
    let text = numbered.map_or(plain.as_str(), |(_, rest)| rest);
    let word = text.trim_matches(|c: char| !c.is_alphanumeric()).to_lowercase();
    matches!(word.as_str(), "none" | "n/a" | "nothing" | "none found")
}

fn severity(heading: &str) -> Option<&'static str> {
    let heading = strip_markdown(heading).to_lowercase();
    let heading = heading.trim_end_matches(':');
    let word = [" issues", " findings", " items"].iter().find_map(|tail| heading.strip_suffix(tail)).unwrap_or(heading);
    let word = word.strip_suffix('s').unwrap_or(word);
    match word {
        "critical" => Some("critical"),
        "important" => Some("important"),
        "minor" => Some("minor"),
        "suggestion" => Some("suggestions"),
        "concern" => Some("concerns"),
        "nit" => Some("nits"),
        _ => None,
    }
}

fn findings(lines: &[&str]) -> Vec<(String, usize, bool)> {
    let mut sections: Vec<(String, usize, usize)> = Vec::new();
    let mut current: Option<usize> = None;
    let mut fenced = false;
    for line in lines {
        let trimmed = line.trim();
        if trimmed.starts_with("```") {
            fenced = !fenced;
            continue;
        }
        if fenced {
            continue;
        }
        if trimmed.starts_with("###") {
            if let Some(at) = current.filter(|_| !says_nothing(trimmed)) {
                sections[at].1 += 1;
            }
            continue;
        }
        if trimmed.starts_with('#') {
            current = severity(trimmed).map(|name| {
                sections.iter().position(|(held, ..)| held == name).unwrap_or_else(|| {
                    sections.push((name.to_string(), 0, 0));
                    sections.len() - 1
                })
            });
            continue;
        }
        let item = line.starts_with("- ")
            || line.starts_with("* ")
            || line.split_once(". ").is_some_and(|(n, _)| !n.is_empty() && n.chars().all(|c| c.is_ascii_digit()));
        if let (Some(at), true) = (current, item && !says_nothing(line)) {
            sections[at].2 += 1;
        }
    }
    sections
        .into_iter()
        .map(|(name, headings, bullets)| if headings > 0 { (name, headings, true) } else { (name, bullets, false) })
        .collect()
}

fn verdict(lines: &[&str]) -> Option<(String, String)> {
    let under_heading = lines
        .iter()
        .position(|line| line.trim_start().starts_with('#') && strip_markdown(line).eq_ignore_ascii_case("verdict"))
        .and_then(|at| lines[at + 1..].iter().map(|line| strip_markdown(line)).find(|line| !line.is_empty()));
    let inline = || {
        lines.iter().enumerate().find_map(|(at, line)| {
            let plain = strip_markdown(line);
            let lower = plain.to_lowercase();
            let words: &[&str] = if at < 12 { &["verdict:", "outcome:", "recommendation:"] } else { &["verdict:"] };
            let word = words.iter().find(|word| lower.starts_with(*word))?;
            Some(plain[word.len()..].trim().to_string())
        })
    };
    let rest = under_heading.filter(|line| !line.starts_with("```")).or_else(inline)?;
    Some((verdict_words(&rest), rest))
}

fn verdict_words(rest: &str) -> String {
    let mut shouted = Vec::new();
    for raw in rest.split_whitespace() {
        let word = raw.trim_matches(|c: char| !c.is_alphabetic());
        if word.chars().count() < 2 || !word.chars().all(char::is_uppercase) {
            break;
        }
        shouted.push(word.to_lowercase());
        if raw.ends_with(['.', ':']) {
            break;
        }
    }
    let text = if shouted.is_empty() {
        let sentence = clip(first_sentence(rest), 140);
        sentence.split([':', '—']).next().unwrap_or_default().trim().trim_end_matches('.').to_string()
    } else {
        shouted.join(" ")
    };
    capitalize(&text)
}

fn is_pass(verdict: &str) -> bool {
    let lower = verdict.to_lowercase();
    let conditional = ["with fixes", " but", "not ", " once", " after", " if ", " until", "pending", "unless", "fix"]
        .iter()
        .any(|word| lower.contains(word));
    !conditional && ["approve", "looks solid", "lgtm", "ready", "holds", "ship"].iter().any(|word| lower.starts_with(word))
}

pub fn outcome(result: &str) -> Option<Outcome> {
    if is_receipt(result) || is_queued(result) || is_finishing(result) {
        return None;
    }
    let lines: Vec<&str> = result.lines().filter(|line| !line.starts_with("subagent_id: ")).collect();
    let counts = findings(&lines);
    let (verdict, verdict_line) = verdict(&lines).unzip();
    if !counts.is_empty() {
        let passed = verdict_line.as_deref().is_some_and(is_pass);
        let shown: Vec<String> = counts
            .iter()
            .filter(|(name, n, headings)| *n > 0 && !(passed && !headings && (name == "critical" || name == "important")))
            .map(|(name, n, _)| format!("{n} {}", if *n == 1 { name.trim_end_matches('s') } else { name }))
            .collect();
        let tally = if shown.is_empty() { "no findings".to_string() } else { shown.join(", ") };
        return Some(match verdict {
            Some(verdict) => Outcome { verdict, detail: tally },
            None => Outcome { verdict: String::new(), detail: capitalize(&tally) },
        });
    }
    if let Some(verdict) = verdict {
        return Some(Outcome { verdict, detail: String::new() });
    }
    prose(&lines).map(|detail| Outcome { verdict: String::new(), detail })
}

fn prose(lines: &[&str]) -> Option<String> {
    let mut fenced = false;
    let mut short: Option<String> = None;
    for line in lines {
        let trimmed = line.trim();
        if trimmed.starts_with("```") {
            fenced = !fenced;
            continue;
        }
        if fenced || trimmed.is_empty() || trimmed.starts_with('#') || trimmed.starts_with('|') {
            continue;
        }
        let plain = strip_markdown(trimmed);
        let found = sentences(&plain);
        let real = |s: &&str| !s.ends_with("...") && !s.ends_with(['!', '…']) && s.split_whitespace().count() >= 2;
        if let Some(sentence) = found.iter().copied().find(real) {
            return Some(clip(sentence, 140));
        }
        if short.is_none() {
            short = found.first().map(|s| clip(s, 140));
        }
    }
    short
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn of(name: &str, input: Value) -> Label {
        label(name, input.as_object().unwrap())
    }

    fn said(report: &str) -> Option<String> {
        outcome(report).map(|outcome| outcome.to_string())
    }

    #[test]
    fn a_bash_call_reads_as_its_description_with_the_command_behind_it() {
        let call = of("bash", json!({"command": "cd \"$(wtp cd feat/x)/gui\" && cargo build", "description": "Build GUI binary"}));
        assert_eq!((call.verb.as_str(), call.object.as_str()), ("Build GUI binary", ""));
        assert_eq!(call.detail, "cd \"$(wtp cd feat/x)/gui\" && cargo build");
        let bare = of("bash", json!({"command": "ls -la\nmore"}));
        assert_eq!((bare.verb.as_str(), bare.object.as_str(), bare.detail.as_str()), ("Run", "ls", "ls -la\nmore"));
    }

    #[test]
    fn files_show_their_last_two_parts_and_keep_the_full_path() {
        let path = "/Users/b/Library/Application Support/wtp/worktrees/anvil/feat/x/gui/src/ui/lead.rs";
        let call = of("view", json!({"file_path": path}));
        assert_eq!((call.verb.as_str(), call.object.as_str(), call.detail.as_str()), ("Read", "ui/lead.rs", path));
        assert_eq!(of("edit", json!({"file_path": "main.rs"})).object, "main.rs");
    }

    #[test]
    fn other_tools_read_as_a_verb_and_their_main_input() {
        assert_eq!(of("grep", json!({"pattern": "fn label"})).verb, "Search for");
        assert_eq!(of("fetch", json!({"url": "https://docs.rs/serde/latest"})).object, "docs.rs");
        assert_eq!(of("task", json!({"subagent_type": "reviewer", "description": "Review the branch"})).verb, "Review the branch");
        assert_eq!(of("job_output", json!({"shell_id": "7", "description": "Wait for tests"})).verb, "Wait for tests");
        let mcp = of("mcp_Muninn_grep", json!({"pattern": "LeadActivity"}));
        assert_eq!((mcp.verb.as_str(), mcp.object.as_str()), ("Muninn grep", "LeadActivity"));
    }

    #[test]
    fn a_working_lead_reads_as_its_calls_description_or_a_verb_for_its_tool() {
        assert_eq!(activity("bash", "Build GUI binary\nmore"), "Build GUI binary");
        assert_eq!(activity("bash", &"x".repeat(200)).chars().count(), 120);
        assert_eq!(activity("bash", ""), "Running a command");
        assert_eq!(activity("sourcegraph", ""), "Searching");
        assert_eq!(activity("download", ""), "Reading the web");
        assert_eq!(activity("web_search", ""), "Searching the web");
        assert_eq!(activity("task", ""), "Running a specialist");
        assert_eq!(activity("job_output", ""), "Waiting for a job");
        assert_eq!(activity("mcp_Muninn_grep", ""), "Working");
        assert_eq!(activity("", ""), "");
        assert_eq!(of("sourcegraph", json!({"query": "repo:rune flex_wrap"})).verb, "Search code for");
    }

    #[test]
    fn specialists_read_as_people_write_them() {
        assert_eq!(specialist_name("devils-advocate"), "Devil's advocate");
        assert_eq!(specialist_name("convention-reviewer"), "Convention reviewer");
        assert_eq!(specialist_name("reviewer"), "Reviewer");
    }

    #[test]
    fn a_review_reads_as_its_verdict_and_finding_counts() {
        let review = "# Code Review\n\n**Verdict: REQUEST CHANGES** — copy fidelity needs fixes.\n\n## Critical\n\n- `a.rs:29` — links open wrong\n\n## Important\n\nNone.\n\n## Suggestions\n\n1. rename x\n2. trim y\n\nsubagent_id: r1";
        assert_eq!(said(review).as_deref(), Some("Request changes · 1 critical, 2 suggestions"));
        let long = format!("# Code Review\n\n{}\n**Verdict: REQUEST CHANGES**\n\n## Important\n\n- a", "Context line.\n".repeat(15));
        assert_eq!(said(&long).as_deref(), Some("Request changes · 1 important"));
        let late_outcome = format!("{}Outcome: APPROVE", "Context line.\n".repeat(15));
        assert_eq!(said(&late_outcome).as_deref(), Some("Context line."), "only a verdict counts past the opening lines");
        let parts = outcome(review).unwrap();
        assert_eq!((parts.verdict.as_str(), parts.detail.as_str()), ("Request changes", "1 critical, 2 suggestions"));
        let clean = "# Code Review\n\nOutcome: **APPROVE**. I found no Critical or Important issues.\n\n## Critical\n\nNone.\n\n## Important\n\nNone.";
        assert_eq!(said(clean).as_deref(), Some("Approve · no findings"));
        let bare = "## Critical\n\n- one\n- two\n\n## Important\n\n- three";
        assert_eq!(said(bare).as_deref(), Some("2 critical, 1 important"));
        assert_eq!(said("## Critical Issues\n\n- None\n\n## Important\n\n- a").as_deref(), Some("1 important"));
        assert_eq!(said("## Nits\n\n- a\n\n## Minor issues\n\n- b\n- c").as_deref(), Some("1 nit, 2 minor"));
        let explorer = "## Critical files\n\n- a.rs\n- b.rs\n\n## Important context\n\n- the cache is per window";
        assert_eq!(said(explorer).as_deref(), Some("the cache is per window"), "a heading that only starts with a severity word");
        assert_eq!(said("## Critical\n\n### N/A.\n\n## Minor\n\n1. **Nothing**\n- none found\n- b").as_deref(), Some("1 minor"));
    }

    #[test]
    fn a_critique_reads_as_its_closing_verdict_and_its_issues() {
        let critique = "## Summary\nThe approach is right. Refine it.\n\n## Critical Issues\n\n### 1. Reports read wrong\nbody\n\n### 2. Failures never fire\nbody\n\n## Concerns\n- **one:** x\n- **two:** y\n\n## Verdict\nCONCERNS FOUND: refine it. Fix the parsing.\n\nsubagent_id: devils-advocate-5e66";
        assert_eq!(said(critique).as_deref(), Some("Concerns found · 2 critical, 2 concerns"));
        let bulleted =
            "## Critical Issues\n\n### 1. One\n- evidence a\n- evidence b\n\n### 2. Two\n- x\n\n## Minor\n\n- n1\n\n## Minor\n\n- n2";
        assert_eq!(said(bulleted).as_deref(), Some("2 critical, 2 minor"), "issues count once however many bullets they hold");
        let solid = "## Summary\nIt holds.\n\n## Verdict\n\nLOOKS SOLID";
        assert_eq!(said(solid).as_deref(), Some("Looks solid"));
    }

    #[test]
    fn a_persona_opener_gives_way_to_the_first_real_sentence() {
        let sicko = "Yes... Ha ha ha... Yes!\n\n**Touched, uncommitted:** 25 files under `internal/`. I removed 217 comment lines.";
        assert_eq!(said(sicko).as_deref(), Some("Touched, uncommitted: 25 files under `internal/`."));
        assert_eq!(said("Ate them all!\n\nDeleted 40 comments in three files.").as_deref(), Some("Deleted 40 comments in three files."));
        assert_eq!(said("Tests failed. No changes were made.").as_deref(), Some("Tests failed."));
        assert_eq!(said("Done.\n\nWrote it.").as_deref(), Some("Wrote it."));
        assert_eq!(
            said("Kept the cache, e.g. for reads, i.e. the hot path, logs etc. and tests vs. mocks. Then stopped.").as_deref(),
            Some("Kept the cache, e.g. for reads, i.e. the hot path, logs etc. and tests vs. mocks.")
        );
        assert_eq!(said("Asked the devs. They agreed.").as_deref(), Some("Asked the devs."), "a word that only ends in vs still ends one");
        assert_eq!(said("Yes!").as_deref(), Some("Yes!"), "with nothing better the first sentence stands");
    }

    #[test]
    fn fenced_lines_and_conditional_approvals_keep_counts_honest() {
        let diff = "## Critical\n\n- one\n\n```diff\n- old\n+ new\n```\n\n```sh\n# run it\n```\n- two";
        assert_eq!(outcome(diff).map(|o| o.to_string()), Some("2 critical".to_string()));
        let shout = "**Verdict: APPROVE with fixes**\n\n## Critical\n\n- null deref";
        assert!(outcome(shout).unwrap().to_string().ends_with("1 critical"));
        let once = "Outcome: Ready once the two critical issues are fixed.\n\n## Critical\n\n- a\n- b";
        assert!(outcome(once).unwrap().to_string().ends_with("2 critical"));
    }

    #[test]
    fn a_conditional_pass_keeps_its_issue_counts() {
        let critique =
            "## Critical Issues\n\n### 1. Divider sticks\n- a\n\n## Verdict\nReady with fixes: fix Issue 1 (the sticking divider) first.";
        assert_eq!(said(critique).as_deref(), Some("Ready with fixes · 1 critical"));
    }

    #[test]
    fn a_passing_review_shows_no_critical_or_important_counts() {
        let pass = "Outcome: **APPROVE**.\n\n## Critical\n\n- A create with P0 is unchanged.\n\n## Important\n\n- checked x\n\n## Suggestions\n\n- rename y";
        assert_eq!(said(pass).as_deref(), Some("Approve · 1 suggestion"));
        assert_eq!(said("## Verdict\nNot ready. Two gaps.").as_deref(), Some("Not ready"));
    }

    #[test]
    fn a_search_that_found_nothing_last_is_no_failure() {
        assert!(!command_failed("cd x && git status; grep -n \"foo\" notes.md", 1));
        assert!(!command_failed("cargo test 2>&1 | rg FAIL", 1));
        assert!(command_failed("rg foo | wc -l; false", 1));
        assert!(command_failed("cargo test && grep PASS log", 1), "the 1 may be cargo's");
        assert!(command_failed("make || grep -q x log", 1));
        assert!(!command_failed("make; diff -u want got", 1));
        assert!(!command_failed("cmp a b", 1));
        assert!(!command_failed("cargo test && grep PASS log", 0));
        let quoted = of("bash", json!({"command": "W=\"/Users/b/Library/Application Support/wtp\"; cd \"$W\" && git log --oneline"}));
        assert_eq!(quoted.object, "git log");
    }

    #[test]
    fn a_command_with_no_description_reads_as_the_program_it_runs() {
        let call = of("bash", json!({"command": "cd \"$(cd ~/dev/helse/anvil && wtp cd feat/x)/gui\" && python3 -c 'print(1)'"}));
        assert_eq!((call.verb.as_str(), call.object.as_str()), ("Run", "python3"));
        assert_eq!(of("bash", json!({"command": "FOO=1 cargo test -q --lib"})).object, "cargo test");
        assert_eq!(of("bash", json!({"command": "gh pr checks 276 --watch"})).object, "gh pr checks");
        assert_eq!(of("bash", json!({"command": "/bin/kill 4242"})).object, "kill");
    }

    #[test]
    fn web_and_mcp_tools_read_by_their_main_input() {
        assert_eq!(of("web_fetch", json!({"url": "https://example.com/a", "prompt": "summarise"})).object, "example.com");
        assert_eq!(of("web_search", json!({"query": "rune flex"})).verb, "Search the web for");
        assert_eq!(of("call_mcp_tool", json!({"server": "linear", "tool": "get_issue", "arguments": {}})).verb, "Linear get_issue");
        assert_eq!(of("mcp_Muninn_read_file", json!({"path": "a/b/c/d.go", "repo": "x/y"})).object, "c/d.go");
    }

    #[test]
    fn other_reports_read_as_their_first_sentence_of_prose() {
        let critique = "## Summary\nThe premise and approach fit the request. I found no blocker.\n\nsubagent_id: d1";
        assert_eq!(said(critique).as_deref(), Some("The premise and approach fit the request."));
        let bold = "**Recommendation: all links use the accent colour, mentions get a bolder weight.** I didn't edit code.";
        assert_eq!(said(bold).as_deref(), Some("All links use the accent colour, mentions get a bolder weight"));
        assert_eq!(outcome("Started subagent x in the background. Its result will arrive.\n\nsubagent_id: x"), None);
        let queued =
            "Subagent x is still running, so your message was queued for it. It reads the message at its next step.\n\nsubagent_id: x";
        assert!(is_queued(queued) && !is_receipt(queued));
        assert_eq!(outcome(queued), None);
        assert_eq!(outcome("Subagent x is finishing; resume it after its result arrives.\n\nsubagent_id: x"), None);
        assert_eq!(subagent_id("Done.\n\nsubagent_id: fixer-3\n").as_deref(), Some("fixer-3"));
    }

    #[test]
    fn the_go_sources_still_write_what_reports_are_read_by() {
        let sources = [
            (concat!(env!("CARGO_MANIFEST_DIR"), "/../internal/jobevents/format.go"), vec![r#""- Subagent %s%s %s:""#]),
            (
                concat!(env!("CARGO_MANIFEST_DIR"), "/../internal/agent/subagent_background.go"),
                vec![r#""Started subagent %s in the background."#],
            ),
            (
                concat!(env!("CARGO_MANIFEST_DIR"), "/../internal/agent/subagent_call.go"),
                vec![
                    "is still running, so your message was queued",
                    "is finishing; resume it after its result arrives.",
                    r#""\n\nsubagent_id: ""#,
                ],
            ),
            (
                concat!(env!("CARGO_MANIFEST_DIR"), "/../internal/message/content.go"),
                vec![r#"MessageTypeJobEvent MessageType = "job_event""#],
            ),
        ];
        for (path, wants) in sources {
            let go = std::fs::read_to_string(path).unwrap();
            for want in wants {
                assert!(go.contains(want), "{path} no longer writes {want}; update readable.rs to match");
            }
        }
    }

    #[test]
    fn a_notice_carries_background_reports_and_metadata_an_exit_code() {
        let notice = "<system_reminder>\nBackground subagent results (data):\n- Subagent fixer-3 (fixer, \"Write owners\") completed:\n  Wrote owners.yaml. Tests pass.\n\n  More detail.\n- Subagent rev-1 (reviewer) failed:\n  provider error\n</system_reminder>";
        let got = reports(notice);
        assert_eq!(got.len(), 2);
        assert_eq!(
            (got[0].handle.as_str(), got[0].state.as_str(), got[0].outcome.as_ref().map(ToString::to_string).as_deref()),
            ("fixer-3", "completed", Some("Wrote owners.yaml."))
        );
        assert_eq!((got[1].handle.as_str(), got[1].state.as_str()), ("rev-1", "failed"));
        assert_eq!(exit_code(r#"{"exit_code":1,"output":"x"}"#), Some(1));
        assert_eq!(exit_code(""), None);
        assert!(command_failed("cargo test", 101));
        assert!(!command_failed("rg -n foo src", 1), "a search that found nothing");
        assert!(!command_failed("cd x && rg -n foo src", 1), "setup before it can't exit 1");
        assert!(!command_failed("cd \"$W\" && export A=1 && B=2 && rg foo", 1));
        assert!(command_failed("cd x && cargo test && grep PASS log", 1), "the 1 may be cargo's");
        assert!(command_failed("rg -n foo src", 2));
        assert!(command_failed("FOO=1 go test ./... && rg x", 1), "an assignment before a command is no setup");
        assert_eq!(program("FOO=1 go test ; go vet"), "go test");
        assert_eq!(program("W=\"a b\" X=1; rg x"), "rg x");
    }
}
