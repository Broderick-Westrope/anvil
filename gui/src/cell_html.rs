//! Lists and line breaks inside Markdown table cells. GFM can't put a list in a cell, so agents
//! write inline HTML there (`<ul><li>…</li></ul>`), which the renderer draws as literal tags.
//! [`lists_in_cells`] rewrites a small allowlist of tags in table rows into what the renderer
//! draws: `ul`, `ol` and `li` become bulleted or numbered lines, `br` a line break, and `code`,
//! `strong` and `em` their Markdown spans. Line breaks are U+2028, which a cell's text breaks on
//! and the Markdown parser leaves alone. Attributes are dropped; every other tag, and any tag
//! outside a table or inside a code span, stays as written.

use crate::paths;

/// The line break written into a cell, LINE SEPARATOR.
pub const BREAK: char = '\u{2028}';

const BULLET: &str = "• ";

/// The indent per level of a nested list: no-break spaces, which the text doesn't collapse.
const INDENT: &str = "\u{a0}\u{a0}\u{a0}";

/// `source` with each table row's allowlisted inline HTML rewritten; everything else unchanged.
pub fn lists_in_cells(source: &str) -> String {
    if !source.contains('<') || !source.contains('|') {
        return source.to_string();
    }
    let rows = table_rows(source);
    let mut out = String::with_capacity(source.len());
    for (at, line) in source.split_inclusive('\n').enumerate() {
        if rows.get(at).copied().unwrap_or(false) && line.contains('<') {
            let (body, end) = split_line_end(line);
            out.push_str(&row(body));
            out.push_str(end);
        } else {
            out.push_str(line);
        }
    }
    out
}

/// Which lines of `source` are a table's header, delimiter or body rows, outside code.
fn table_rows(source: &str) -> Vec<bool> {
    let code = paths::code_lines(source);
    let lines: Vec<&str> = source.lines().collect();
    let prose = |at: usize| !code.get(at).copied().unwrap_or(false);
    let mut rows = vec![false; lines.len()];
    for at in 1..lines.len() {
        if !(prose(at) && prose(at - 1) && is_delimiter_row(lines[at]) && lines[at - 1].contains('|')) {
            continue;
        }
        rows[at - 1] = true;
        rows[at] = true;
        let mut next = at + 1;
        while next < lines.len() && prose(next) && !lines[next].trim().is_empty() && lines[next].contains('|') {
            rows[next] = true;
            next += 1;
        }
    }
    rows
}

/// Whether `line` is a table's delimiter row: `---` cells, each optionally `:`-aligned, split by
/// pipes.
fn is_delimiter_row(line: &str) -> bool {
    let trimmed = line.trim();
    if !trimmed.contains('|') {
        return false;
    }
    let inner = trimmed.strip_prefix('|').unwrap_or(trimmed);
    let inner = inner.strip_suffix('|').unwrap_or(inner);
    inner.split('|').all(|cell| {
        let cell = cell.trim();
        let cell = cell.strip_prefix(':').unwrap_or(cell);
        let cell = cell.strip_suffix(':').unwrap_or(cell);
        !cell.is_empty() && cell.chars().all(|c| c == '-')
    })
}

fn split_line_end(line: &str) -> (&str, &str) {
    let body = line.trim_end_matches(['\n', '\r']);
    (body, &line[body.len()..])
}

/// A table row with each cell rewritten; cells split at unescaped pipes, as GFM splits them
/// before it reads code spans.
fn row(line: &str) -> String {
    let mut out = String::with_capacity(line.len());
    let bytes = line.as_bytes();
    let (mut start, mut at) = (0, 0);
    while at < bytes.len() {
        match bytes[at] {
            b'\\' => at += 2,
            b'|' => {
                out.push_str(&cell(&line[start..at]));
                out.push('|');
                at += 1;
                start = at;
            }
            _ => at += 1,
        }
    }
    out.push_str(&cell(&line[start.min(line.len())..]));
    out
}

#[derive(Clone, Copy)]
enum List {
    Bullet,
    Numbered(u32),
}

/// One cell's text as it's rewritten.
struct Cell {
    out: String,
    lists: Vec<List>,
    styles: Vec<&'static str>,
    /// At the start of a line, or just after a marker: whitespace here is dropped.
    fresh: bool,
    /// A list just closed: the next text starts a new line.
    after_list: bool,
}

impl Cell {
    fn break_line(&mut self) {
        self.trim_end();
        if !self.out.trim().is_empty() {
            self.out.push(BREAK);
        }
        self.fresh = true;
        self.after_list = false;
    }

    fn trim_end(&mut self) {
        let kept = self.out.trim_end_matches([' ', '\t']).len();
        self.out.truncate(kept);
    }

    fn item(&mut self) {
        if !self.out.trim().is_empty() && !self.out.ends_with(BREAK) {
            self.break_line();
        }
        self.after_list = false;
        for _ in 1..self.lists.len() {
            self.out.push_str(INDENT);
        }
        match self.lists.last_mut() {
            Some(List::Numbered(n)) => {
                *n += 1;
                self.out.push_str(&format!("{n}. "));
            }
            Some(List::Bullet) | None => self.out.push_str(BULLET),
        }
        self.fresh = true;
    }

    fn text(&mut self, text: &str) {
        for c in text.chars() {
            if c.is_whitespace() && (self.fresh || self.after_list) {
                continue;
            }
            if self.after_list {
                self.break_line();
            }
            self.fresh = false;
            self.out.push(c);
        }
    }

    fn open_style(&mut self, marker: &'static str) {
        if self.after_list {
            self.break_line();
        }
        self.out.push_str(marker);
        self.styles.push(marker);
        self.fresh = true;
    }

    fn close_style(&mut self) {
        let Some(marker) = self.styles.pop() else { return };
        let spaces = self.out.len() - self.out.trim_end_matches(' ').len();
        self.trim_end();
        self.out.push_str(marker);
        self.out.push_str(&" ".repeat(spaces));
        self.fresh = false;
    }
}

/// One table cell with its allowlisted tags rewritten; code spans are kept as written.
fn cell(text: &str) -> String {
    if !text.contains('<') {
        return text.to_string();
    }
    let mut cell = Cell { out: String::with_capacity(text.len()), lists: Vec::new(), styles: Vec::new(), fresh: false, after_list: false };
    let bytes = text.as_bytes();
    let mut at = 0;
    while at < bytes.len() {
        let rest = &text[at..];
        if bytes[at] == b'`' {
            let run = rest.bytes().take_while(|&b| b == b'`').count();
            let end = closing_run(text, at + run, run).unwrap_or(at + run);
            cell.text(&text[at..end]);
            at = end;
            continue;
        }
        if bytes[at] == b'\\' {
            let end = text[at + 1..].chars().next().map_or(at + 1, |c| at + 1 + c.len_utf8());
            cell.text(&text[at..end]);
            at = end;
            continue;
        }
        if bytes[at] == b'<'
            && let Some(tag) = Tag::parse(rest)
            && let Some(used) = apply(&mut cell, &tag, &text[at + tag.len..])
        {
            at += tag.len + used;
            continue;
        }
        let c = rest.chars().next().unwrap_or(' ');
        cell.text(&rest[..c.len_utf8()]);
        at += c.len_utf8();
    }
    cell.out
}

/// Applies `tag` to `cell` when it's allowlisted, returning how many bytes of `after` (the text
/// past the tag) it also took: a `<code>` span takes its content and closing tag. `None` leaves
/// the tag as written.
fn apply(cell: &mut Cell, tag: &Tag, after: &str) -> Option<usize> {
    match (tag.name.as_str(), tag.closing) {
        ("ul", false) => {
            cell.lists.push(List::Bullet);
            cell.fresh = true;
        }
        ("ol", false) => {
            cell.lists.push(List::Numbered(0));
            cell.fresh = true;
        }
        ("ul" | "ol", true) => {
            cell.lists.pop();
            cell.trim_end();
            cell.after_list = true;
        }
        ("li", false) => cell.item(),
        ("li", true) => cell.trim_end(),
        ("br", false) => {
            cell.after_list = false;
            cell.trim_end();
            cell.out.push(BREAK);
            cell.fresh = true;
        }
        ("strong", false) if closes(after, "strong") => cell.open_style("**"),
        ("em", false) if closes(after, "em") => cell.open_style("*"),
        ("strong", true) if cell.styles.last() == Some(&"**") => cell.close_style(),
        ("em", true) if cell.styles.last() == Some(&"*") => cell.close_style(),
        ("code", false) => {
            let (content, used) = code_content(after)?;
            if cell.after_list {
                cell.break_line();
            }
            cell.out.push_str(&code_span(&decode_entities(content)));
            cell.fresh = false;
            return Some(used);
        }
        _ => return None,
    }
    Some(0)
}

/// An HTML tag at the start of `text`: its lowercased name, whether it closes, and its length.
struct Tag {
    name: String,
    closing: bool,
    len: usize,
}

impl Tag {
    fn parse(text: &str) -> Option<Tag> {
        let rest = text.strip_prefix('<')?;
        let (closing, rest) = match rest.strip_prefix('/') {
            Some(rest) => (true, rest),
            None => (false, rest),
        };
        let name_len = rest.bytes().take_while(u8::is_ascii_alphanumeric).count();
        if name_len == 0 || !rest.as_bytes()[0].is_ascii_alphabetic() {
            return None;
        }
        let name = rest[..name_len].to_ascii_lowercase();
        let tail = &rest[name_len..];
        if !tail.starts_with(['>', '/', ' ', '\t']) {
            return None;
        }
        let mut quote = None;
        for (at, c) in tail.char_indices() {
            match (quote, c) {
                (Some(q), _) if c == q => quote = None,
                (Some(_), _) => {}
                (None, '"' | '\'') => quote = Some(c),
                (None, '<') => return None,
                (None, '>') => {
                    let len = text.len() - rest.len() + name_len + at + 1;
                    return Some(Tag { name, closing, len });
                }
                (None, _) => {}
            }
        }
        None
    }
}

/// Whether a closing tag named `name` follows in `text`.
fn closes(text: &str, name: &str) -> bool {
    find_close(text, name).is_some()
}

/// Where the first `</name>` in `text` starts and how long it is.
fn find_close(text: &str, name: &str) -> Option<(usize, usize)> {
    let mut from = 0;
    while let Some(rel) = text[from..].find("</") {
        let at = from + rel;
        if let Some(tag) = Tag::parse(&text[at..])
            && tag.closing
            && tag.name == name
        {
            return Some((at, tag.len));
        }
        from = at + 2;
    }
    None
}

/// A `<code>` element's content and the bytes it and its closing tag take.
fn code_content(after: &str) -> Option<(&str, usize)> {
    let (at, len) = find_close(after, "code")?;
    Some((&after[..at], at + len))
}

/// `content` as a Markdown code span, fenced by one more backtick than its longest run.
fn code_span(content: &str) -> String {
    let mut longest = 0;
    let mut run = 0;
    for c in content.chars() {
        run = if c == '`' { run + 1 } else { 0 };
        longest = longest.max(run);
    }
    let fence = "`".repeat(longest + 1);
    let pad = if content.starts_with('`') || content.ends_with('`') { " " } else { "" };
    format!("{fence}{pad}{content}{pad}{fence}")
}

fn decode_entities(text: &str) -> String {
    if !text.contains('&') {
        return text.to_string();
    }
    text.replace("&lt;", "<").replace("&gt;", ">").replace("&quot;", "\"").replace("&#39;", "'").replace("&amp;", "&")
}

/// The end of the run of exactly `run` backticks that closes a code span opened before `from`.
fn closing_run(text: &str, from: usize, run: usize) -> Option<usize> {
    let bytes = text.as_bytes();
    let mut at = from;
    while at < bytes.len() {
        if bytes[at] != b'`' {
            at += 1;
            continue;
        }
        let start = at;
        while at < bytes.len() && bytes[at] == b'`' {
            at += 1;
        }
        if at - start == run {
            return Some(at);
        }
    }
    None
}

#[cfg(test)]
mod tests {
    use super::*;

    const B: char = BREAK;

    fn table(cell: &str) -> String {
        format!("| # | What it covers |\n|---|---|\n| 1 | {cell} |\n")
    }

    fn rewritten(cell: &str) -> String {
        let out = lists_in_cells(&table(cell));
        let row = out.lines().nth(2).expect("the body row");
        let inner = row.strip_prefix("| 1 |").and_then(|r| r.strip_suffix('|')).expect("two cells");
        inner.trim_matches(' ').to_string()
    }

    #[test]
    fn a_bulleted_list_becomes_lines_with_bullets() {
        assert_eq!(rewritten("<ul><li>one</li><li>two</li></ul>"), format!("• one{B}• two"));
        assert_eq!(rewritten("<ul>\t<li> one </li> <li>two</li> </ul>"), format!("• one{B}• two"));
    }

    #[test]
    fn a_numbered_list_counts_its_items() {
        assert_eq!(rewritten("<ol><li>first</li><li>second</li><li>third</li></ol>"), format!("1. first{B}2. second{B}3. third"));
    }

    #[test]
    fn text_around_a_list_gets_its_own_lines() {
        assert_eq!(rewritten("Covers: <ul><li>a</li></ul> and more"), format!("Covers:{B}• a{B}and more"));
    }

    #[test]
    fn a_nested_list_is_indented() {
        assert_eq!(rewritten("<ul><li>a<ul><li>b</li></ul></li><li>c</li></ul>"), format!("• a{B}{INDENT}• b{B}• c"),);
    }

    #[test]
    fn br_breaks_the_line() {
        assert_eq!(rewritten("one<br>two<br/>three<BR />four"), format!("one{B}two{B}three{B}four"));
    }

    #[test]
    fn code_strong_and_em_become_markdown_spans() {
        assert_eq!(
            rewritten("<li><code>wtp add</code> runs <strong>hooks </strong>and <em>more</em></li>"),
            "• `wtp add` runs **hooks** and *more*"
        );
        assert_eq!(rewritten("<code>a`b</code> <code>&lt;br&gt;</code>"), "``a`b`` `<br>`");
    }

    #[test]
    fn attributes_are_dropped() {
        assert_eq!(rewritten(r#"<ul class="x"><li id='y>'>one</li></ul>"#), "• one");
    }

    #[test]
    fn other_tags_and_unmatched_spans_stay_as_written() {
        for kept in ["<div>a</div>", "<script>x</script>", "<strong>open only", "a < b", "<img src=x>", "`<li>code</li>`", r"\<li>"] {
            assert_eq!(rewritten(kept), kept);
        }
    }

    #[test]
    fn an_inline_code_span_keeps_tags_inside_it_and_splits_nothing() {
        assert_eq!(rewritten("`<br>` then<br>`x`"), format!("`<br>` then{B}`x`"));
    }

    #[test]
    fn only_table_rows_are_rewritten() {
        let source = "<ul><li>outside</li></ul>\n\n| a | b |\n|:--|--:|\n| <br> | x |\n\n```\n| <br> | x |\n|---|---|\n| <br> | y |\n```\n";
        let out = lists_in_cells(source);
        let want =
            format!("<ul><li>outside</li></ul>\n\n| a | b |\n|:--|--:|\n|{B}| x |\n\n```\n| <br> | x |\n|---|---|\n| <br> | y |\n```\n");
        assert_eq!(out, want);
    }

    #[test]
    fn a_table_without_tags_is_unchanged() {
        let source = "| # | **Design doc** |\n|---|---|\n| 1 | plain `code` and | pipes \\| here |\n";
        assert_eq!(lists_in_cells(source), source);
    }

    mod headless {
        use std::sync::mpsc;

        use rune::{App, Env};

        use crate::app::{State, hooks, spec};
        use crate::chat::{ChiefNews, Line, Role};
        use crate::model::Update;

        use super::super::BREAK;

        /// A grill reply's table as agents write it: a `#` column, a bold design doc column, and
        /// lists in the cells, with inline code in their items.
        const REPLY: &str = "Three docs cover it.\n\n\
            | # | Design doc | What it covers |\n\
            |---|---|---|\n\
            | 1 | **Leads as tabs** | <ul><li>Each lead opens as a tab via `lead.open`</li><li>The chief stays on demand</li></ul> |\n\
            | 2 | **Hosted leads** | <ul><li>Runs <code>freki serve</code> per fleet</li><li><strong>Cap</strong> spend<br>per night</li></ul> |\n";

        fn runtime() -> rune::Runtime<State> {
            let mut rt = hooks(App::new(spec())).headless_runtime((1440.0, 900.0), Env::new(true, 2.0));
            rt.window_focus(true);
            rt.state.select(None);
            rt.frame(0.0);
            let (tx, inbox) = mpsc::channel();
            rt.state.inbox = Some(inbox);
            let line = Line {
                id: "c1".into(),
                role: Role::Chief,
                parts: vec![(0, REPLY.into())],
                quote: None,
                at: crate::fixture::NOW,
                pending: false,
                finish: "end_turn".into(),
                files: Vec::new(),
                compacted: None,
            };
            tx.send(Update::Chief { chief: "chief-topics".into(), news: ChiefNews::Line(line) }).unwrap();
            for _ in 0..30 {
                rt.frame(1.0 / 60.0);
            }
            rt
        }

        fn cell(rt: &rune::Runtime<State>, row: usize, col: usize) -> rune::ElementInfo {
            let part = format!("/r{row}/c{col}/");
            rt.elements()
                .into_iter()
                .find(|e| e.path.contains("chief-line-c1") && e.path.contains(&part) && e.text.is_some())
                .unwrap_or_else(|| panic!("no cell r{row} c{col}"))
        }

        #[test]
        fn lists_in_a_table_cell_draw_as_lines_not_tags() {
            let rt = runtime();
            let number = cell(&rt, 0, 0);
            assert_eq!(number.text.as_deref(), Some("1"));
            assert_eq!(cell(&rt, 0, 1).text.as_deref(), Some("Leads as tabs"));
            for (row, first, second) in [(0, "• Each lead opens as a tab via", "• The chief stays on demand"), (1, "• Runs", "• Cap spend")]
            {
                let covers = cell(&rt, row, 2);
                let text = covers.text.clone().unwrap_or_default();
                for tag in ["<ul", "<li", "</li", "<code", "<strong", "<br", "`", "**"] {
                    assert!(!text.contains(tag), "{tag:?} left in {text:?}");
                }
                assert!(text.starts_with(first), "{first:?} opens {text:?}");
                assert!(text.contains(&format!("{BREAK}{second}")), "{second:?} on its own line in {text:?}");
                assert!(covers.rect[3] >= 2.0 * number.rect[3], "the items stack: {:?} against {:?}", covers.rect, number.rect);
            }
            let second = cell(&rt, 1, 2).text.unwrap_or_default();
            assert!(second.contains("freki serve") && second.contains("spend\u{2028}per night"), "{second:?}");
        }
    }

    #[test]
    fn a_row_ends_lists_left_open() {
        let out = lists_in_cells("| a | b |\n|---|---|\n| <ul><li>x | <li>y |\n");
        assert_eq!(out.lines().nth(2), Some("| • x | • y |"));
    }
}
