//! Lists and line breaks inside Markdown table cells. GFM can't put a list in a cell, so agents
//! write inline HTML there (`<ul><li>…</li></ul>`), which the renderer draws as literal tags.
//! [`lists_in_cells`] rewrites a small allowlist of tags in table cells, as the renderer's own
//! parser finds them, into what it draws: `ul`, `ol` and `li` become bulleted or numbered lines,
//! `br` a line break, and `code`, `strong` and `em` their Markdown spans. Attributes are dropped;
//! every other tag, comment and anything outside a cell or inside a code span stays as written.

use std::ops::Range;

use rune_markdown::{Event, Options, Parser, Tag as MdTag};

use crate::paths;

/// LINE SEPARATOR: a cell's text breaks on it, and the Markdown parser leaves it alone.
pub(crate) const BREAK: char = '\u{2028}';

/// Splits a delimiter from a neighbour of the same character, which would otherwise merge
/// with it (`*a**b*`, a code fence followed by a backtick).
const JOIN: char = '\u{200b}';

const BULLET: &str = "• ";

/// No-break spaces, which the text doesn't collapse.
const INDENT: &str = "\u{a0}\u{a0}\u{a0}";

/// The renderer's block depth (`rune-kit`'s `PARSER_MAX_BLOCK_DEPTH`), so a deeply quoted table
/// is a table here too.
const MAX_BLOCK_DEPTH: usize = 1024;

const ALLOWED: [&str; 7] = ["ul", "ol", "li", "br", "code", "strong", "em"];

/// Nested lists indent this many levels at most.
const MAX_INDENT: usize = 6;

/// `source` with the allowlisted inline HTML in each table cell rewritten; everything else
/// unchanged.
pub fn lists_in_cells(source: &str) -> String {
    if !source.contains('<') || !source.contains('|') {
        return source.to_string();
    }
    let options = Options::ENABLE_STRIKETHROUGH
        | Options::ENABLE_TABLES
        | Options::ENABLE_TASKLISTS
        | Options::NO_TABLE_CELL_PADDING
        | Options::TABLES_INTERRUPT_PARAGRAPH;
    let mut out = String::with_capacity(source.len());
    let mut from = 0;
    for (event, range) in Parser::new_ext_with_max_block_depth(source, options, MAX_BLOCK_DEPTH).into_offset_iter() {
        if !matches!(event, Event::Start(MdTag::TableCell)) || !source[range.clone()].contains('<') {
            continue;
        }
        out.push_str(&source[from..range.start]);
        out.push_str(&cell(&source[range.clone()]));
        from = range.end;
    }
    out.push_str(&source[from..]);
    out
}

/// An allowlisted HTML tag in a cell: its lowercased name, whether it closes, and where it is.
struct Tag {
    name: &'static str,
    closing: bool,
    range: Range<usize>,
}

enum Token<'a> {
    Text(&'a str),
    Tag(Tag),
}

/// `text` split into allowlisted tags and the text between them. Code spans, backslash escapes,
/// comments and other tags are text, whole.
fn tokens(text: &str) -> Vec<Token<'_>> {
    let bytes = text.as_bytes();
    let mut tokens = Vec::new();
    let (mut plain, mut at) = (0, 0);
    while at < bytes.len() {
        let rest = &text[at..];
        match bytes[at] {
            b'`' => {
                let run = rest.bytes().take_while(|&b| b == b'`').count();
                at = paths::closing_run(text, at + run, run).unwrap_or(at + run);
            }
            b'\\' => at += 1 + rest[1..].chars().next().map_or(0, char::len_utf8),
            b'<' if rest.starts_with("<!--") => at = rest.find("-->").map_or(text.len(), |end| at + end + 3),
            b'<' => match tag_at(rest) {
                Some((name, closing, len)) => {
                    if let Some(name) = ALLOWED.into_iter().find(|allowed| name.eq_ignore_ascii_case(allowed)) {
                        if plain < at {
                            tokens.push(Token::Text(&text[plain..at]));
                        }
                        tokens.push(Token::Tag(Tag { name, closing, range: at..at + len }));
                        plain = at + len;
                    }
                    at += len;
                }
                None => at += 1,
            },
            _ => at += rest.chars().next().map_or(1, char::len_utf8),
        }
    }
    if plain < text.len() {
        tokens.push(Token::Text(&text[plain..]));
    }
    tokens
}

/// The HTML tag at the start of `text`: its name as written, whether it closes, and its length.
fn tag_at(text: &str) -> Option<(&str, bool, usize)> {
    let rest = text.strip_prefix('<')?;
    let (closing, rest) = match rest.strip_prefix('/') {
        Some(rest) => (true, rest),
        None => (false, rest),
    };
    let name_len = rest.bytes().take_while(|b| b.is_ascii_alphanumeric() || *b == b'-').count();
    if name_len == 0 || !rest.as_bytes()[0].is_ascii_alphabetic() {
        return None;
    }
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
            (None, '>') => return Some((&rest[..name_len], closing, text.len() - tail.len() + at + 1)),
            (None, _) => {}
        }
    }
    None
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
    /// Open `strong` and `em` spans: each one's marker, where its text starts, and the tag as
    /// written, which goes back in if the cell ends with it still open.
    styles: Vec<(&'static str, usize, String)>,
    /// At the start of a line, or just after a marker: whitespace here is dropped.
    fresh: bool,
    /// A list just closed: the next text starts a new line.
    after_list: bool,
    /// The delimiter character `out` ends with, which a same character after it would join.
    delimiter: Option<char>,
}

impl Cell {
    fn content_end(&self) -> usize {
        self.out.trim_end_matches([' ', '\t', BREAK]).len()
    }

    /// Drops trailing spaces, but not one a backslash escapes, which would then escape whatever
    /// comes next.
    fn trim_end(&mut self) {
        let kept = self.out.trim_end_matches([' ', '\t']).len();
        let escaped = self.out[..kept].ends_with('\\') && kept < self.out.len();
        self.out.truncate(if escaped { kept + 1 } else { kept });
    }

    fn break_line(&mut self) {
        self.trim_end();
        if self.content_end() > 0 {
            self.out.push(BREAK);
        }
        self.fresh = true;
        self.after_list = false;
        self.delimiter = None;
    }

    fn item(&mut self) {
        if self.content_end() > 0 && !self.out.ends_with(BREAK) {
            self.break_line();
        }
        self.after_list = false;
        for _ in 1..self.lists.len().min(MAX_INDENT + 1) {
            self.out.push_str(INDENT);
        }
        match self.lists.last_mut() {
            Some(List::Numbered(n)) => {
                *n += 1;
                // Escaped, so a cell that starts its row can't read as a list item.
                self.out.push_str(&format!("{n}\\. "));
            }
            Some(List::Bullet) | None => self.out.push_str(BULLET),
        }
        self.fresh = true;
        self.delimiter = None;
    }

    fn text(&mut self, text: &str) {
        for c in text.chars() {
            if c.is_whitespace() && (self.fresh || self.after_list) {
                continue;
            }
            if c.is_whitespace()
                && let Some((marker, start, _)) = self.styles.last_mut()
                && *start == self.out.len()
            {
                // A space just inside an opener goes before it, where Markdown needs it.
                let at = *start - marker.len();
                if !self.out[..at].ends_with([' ', '\t']) {
                    self.out.insert(at, ' ');
                    *start += 1;
                }
                continue;
            }
            if self.after_list {
                self.break_line();
            }
            if self.delimiter == Some(c) {
                self.out.push(JOIN);
            }
            self.fresh = false;
            self.delimiter = None;
            self.out.push(c);
        }
    }

    fn delimit(&mut self, delimiter: &str) {
        let first = delimiter.chars().next();
        if first.is_some() && self.out.chars().next_back() == first {
            self.out.push(JOIN);
        }
        self.out.push_str(delimiter);
        self.delimiter = delimiter.chars().next_back();
    }

    fn open_style(&mut self, marker: &'static str, written: &str) {
        if self.after_list {
            self.break_line();
        }
        self.delimit(marker);
        self.styles.push((marker, self.out.len(), written.to_string()));
    }

    fn close_style(&mut self) {
        let Some((marker, start, _)) = self.styles.pop() else { return };
        let spaces = self.out.len() - self.out.trim_end_matches(' ').len();
        self.trim_end();
        if self.out.len() == start {
            // An empty span leaves a boundary, so what was either side of it stays apart.
            self.out.truncate(start - marker.len());
            self.out.push(JOIN);
            self.delimiter = None;
            self.fresh = false;
            return;
        }
        self.delimit(marker);
        self.out.push_str(&" ".repeat(spaces));
        self.fresh = false;
    }

    fn code(&mut self, content: &str) {
        let content: String = content
            .chars()
            .flat_map(|c| match c {
                '\r' | '\n' => vec![' '],
                '|' => vec!['\\', '|'],
                c => vec![c],
            })
            .collect();
        if content.is_empty() {
            return;
        }
        if self.after_list {
            self.break_line();
        }
        let mut longest = 0;
        let mut run = 0;
        for c in content.chars() {
            run = if c == '`' { run + 1 } else { 0 };
            longest = longest.max(run);
        }
        let fence = "`".repeat(longest + 1);
        let pad = if content.starts_with('`') || content.ends_with('`') { " " } else { "" };
        self.delimit(&fence);
        self.out.push_str(&format!("{pad}{content}{pad}{fence}"));
        self.delimiter = Some('`');
        self.fresh = false;
    }

    /// The cell's text: spans left open get their tags back as written, and text that a removed
    /// tag left at the cell's start can't open a block.
    fn finish(mut self, source: &str) -> String {
        while let Some((marker, start, written)) = self.styles.pop() {
            self.out.replace_range(start - marker.len()..start, &written);
        }
        let end = self.content_end();
        self.out.truncate(end);
        if self.out.ends_with('\\') {
            self.out.push(' ');
        }
        let first = self.out.chars().next();
        if first.is_some_and(|c| "#>-+=".contains(c)) && source.chars().next() != first {
            self.out.insert(0, '\\');
        }
        self.out
    }
}

/// One table cell's source with its allowlisted tags rewritten.
fn cell(text: &str) -> String {
    let tokens = tokens(text);
    let mut next_code_close = vec![None; tokens.len()];
    let mut close = None;
    for (at, token) in tokens.iter().enumerate().rev() {
        next_code_close[at] = close;
        if let Token::Tag(Tag { name: "code", closing: true, .. }) = token {
            close = Some(at);
        }
    }
    let mut cell = Cell {
        out: String::with_capacity(text.len()),
        lists: Vec::new(),
        styles: Vec::new(),
        fresh: false,
        after_list: false,
        delimiter: None,
    };
    let mut at = 0;
    while at < tokens.len() {
        let tag = match &tokens[at] {
            Token::Text(plain) => {
                cell.text(plain);
                at += 1;
                continue;
            }
            Token::Tag(tag) => tag,
        };
        let written = &text[tag.range.clone()];
        let open_marker = cell.styles.last().map(|(marker, _, _)| *marker);
        match (tag.name, tag.closing) {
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
            ("br", _) => cell.break_line(),
            ("strong", false) => cell.open_style("**", written),
            ("em", false) => cell.open_style("*", written),
            ("strong", true) if open_marker == Some("**") => cell.close_style(),
            ("em", true) if open_marker == Some("*") => cell.close_style(),
            ("code", false) if next_code_close[at].is_some() => {
                let close = next_code_close[at].unwrap_or(at);
                if let Token::Tag(end) = &tokens[close] {
                    cell.code(&decode_entities(&text[tag.range.end..end.range.start]));
                }
                at = close + 1;
                continue;
            }
            _ => cell.text(written),
        }
        at += 1;
    }
    let padding = &text[text.trim_end_matches([' ', '\t']).len()..];
    cell.finish(text) + padding
}

/// `text` with its character references decoded: the common named ones and numeric ones.
fn decode_entities(text: &str) -> String {
    if !text.contains('&') {
        return text.to_string();
    }
    let mut out = String::with_capacity(text.len());
    let mut rest = text;
    while let Some(amp) = rest.find('&') {
        out.push_str(&rest[..amp]);
        rest = &rest[amp..];
        match entity(rest) {
            Some((c, len)) => {
                out.push(c);
                rest = &rest[len..];
            }
            None => {
                out.push('&');
                rest = &rest[1..];
            }
        }
    }
    out.push_str(rest);
    out
}

/// The character the reference at the start of `text` (`&…;`) stands for, and its length.
fn entity(text: &str) -> Option<(char, usize)> {
    let end = text[1..].char_indices().take(12).find(|&(_, c)| c == ';')?.0;
    let name = &text[1..1 + end];
    let c = match name {
        "lt" => '<',
        "gt" => '>',
        "amp" => '&',
        "quot" => '"',
        "apos" => '\'',
        "nbsp" => '\u{a0}',
        _ => {
            let number = name.strip_prefix('#')?;
            let code = match number.strip_prefix(['x', 'X']) {
                Some(hex) => u32::from_str_radix(hex, 16).ok()?,
                None => number.parse().ok()?,
            };
            char::from_u32(code).filter(|c| *c != '\0')?
        }
    };
    Some((c, end + 2))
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
        assert_eq!(rewritten("<UL>\t<li> one </li> <li>two</li> </ul>"), format!("• one{B}• two"));
    }

    #[test]
    fn a_numbered_list_counts_its_items_behind_escaped_markers() {
        assert_eq!(rewritten("<ol><li>first</li><li>second</li><li>third</li></ol>"), format!("1\\. first{B}2\\. second{B}3\\. third"));
    }

    #[test]
    fn text_around_a_list_gets_its_own_lines() {
        assert_eq!(rewritten("Covers: <ul><li>a</li></ul> and more"), format!("Covers:{B}• a{B}and more"));
    }

    #[test]
    fn a_nested_list_is_indented() {
        assert_eq!(
            rewritten("<ul><li>a<ol><li>b</li><li>c</li></ol></li><li>d</li></ul>"),
            format!("• a{B}{INDENT}1\\. b{B}{INDENT}2\\. c{B}• d")
        );
    }

    #[test]
    fn br_breaks_the_line_but_not_at_the_cell_edges() {
        assert_eq!(rewritten("one<br>two<br/>three<BR />four"), format!("one{B}two{B}three{B}four"));
        assert_eq!(rewritten("<br>one<br>"), "one");
    }

    #[test]
    fn code_strong_and_em_become_markdown_spans() {
        assert_eq!(
            rewritten("<li><code>wtp add</code> runs <strong>hooks </strong>and <em>more</em></li>"),
            "• `wtp add` runs **hooks** and *more*"
        );
        assert_eq!(rewritten("<code>a`b</code> <code>&lt;br&gt; &#x41;&#66;&copy;</code>"), "``a`b`` `<br> AB&copy;`");
    }

    #[test]
    fn neighbouring_delimiters_are_kept_apart() {
        assert_eq!(rewritten("<em>a</em><em>b</em>"), format!("*a*{JOIN}*b*"));
        assert_eq!(rewritten("<code>&lt;lead:x&gt;</code>`"), format!("`<lead:x>`{JOIN}`"));
        assert_eq!(rewritten("x`<code>y</code>"), format!("x`{JOIN}`y`"));
    }

    #[test]
    fn empty_spans_draw_nothing_but_keep_their_sides_apart() {
        assert_eq!(rewritten("a<strong></strong>b<code></code>c"), format!("a{JOIN}bc"));
        assert_eq!(rewritten("[click]<em></em>(https://tally.test)"), format!("[click]{JOIN}(https://tally.test)"));
    }

    #[test]
    fn a_space_just_inside_a_span_goes_before_it() {
        assert_eq!(rewritten("Hello<strong> world</strong>!"), "Hello **world**!");
    }

    #[test]
    fn an_opener_left_unclosed_stays_as_written() {
        assert_eq!(rewritten("<strong><strong>text</strong>"), format!("<strong>{JOIN}**text**"));
        assert_eq!(rewritten("<em>open <strong>x</strong>"), "<em>open **x**");
    }

    #[test]
    fn code_keeps_its_cell_and_row() {
        assert_eq!(rewritten("<code>a&#124;b&#10;# c</code>"), "`a\\|b # c`");
    }

    #[test]
    fn a_space_a_backslash_escapes_is_kept() {
        assert_eq!(rewritten(r"<li>x\ </li><code>&lt;lead:x&gt;</code>"), r"• x\ `<lead:x>`");
    }

    #[test]
    fn deep_nesting_indents_only_so_far() {
        let deep = format!("{}<li>x</li>", "<ul>".repeat(40));
        assert_eq!(rewritten(&deep), format!("{}• x", INDENT.repeat(MAX_INDENT)));
    }

    #[test]
    fn attributes_are_dropped() {
        assert_eq!(rewritten(r#"<ul class="x"><li id='y>'>one</li></ul>"#), "• one");
    }

    #[test]
    fn other_tags_comments_and_unmatched_spans_stay_as_written() {
        for kept in [
            "<div>a</div>",
            "<script>x</script>",
            "<strong>open only",
            "a < b",
            "<img src=x>",
            r#"<img alt="<li>x</li><br>" src=y>"#,
            "<!-- <br> -->",
            "`<li>code</li>`",
            r"\<li>",
            "<strong>`</strong>`",
            r#"<x-note title="<br>">"#,
        ] {
            assert_eq!(rewritten(kept), kept);
        }
    }

    #[test]
    fn an_inline_code_span_keeps_tags_inside_it() {
        assert_eq!(rewritten("`<br>` then<br>`x`"), format!("`<br>` then{B}`x`"));
    }

    #[test]
    fn a_cell_left_ending_in_a_backslash_keeps_its_pipe() {
        let out = lists_in_cells("| a | b |\n|---|---|\n| <ul><li>x\\ </li></ul> | y |\n");
        assert_eq!(out.lines().nth(2), Some("| • x\\  | y |"));
    }

    #[test]
    fn only_cells_the_parser_finds_are_rewritten() {
        for kept in [
            "<ul><li>outside</li></ul> | x\n",
            "a | b | c\n--|--\nnext <br> | line\n",
            "```\n| <br> | x |\n|---|---|\n| <br> | y |\n```\n",
            "- item\n\n  ```\n  | <br> | x |\n  |---|---|\n  | <br> | y |\n  ```\n",
            "| a | b |\n|---|---|\n| x | y |\n# H <br> | z\n",
            "| a | b |\n|---|---|\n| x | y |\n> quote<br>x | z\n",
        ] {
            assert_eq!(lists_in_cells(kept), kept);
        }
    }

    #[test]
    fn a_table_in_a_quote_and_a_row_without_pipes_are_cells_too() {
        assert_eq!(lists_in_cells("> | a | b |\n> |---|---|\n> | x<br>y | z |\n"), format!("> | a | b |\n> |---|---|\n> | x{B}y | z |\n"));
        assert_eq!(lists_in_cells("a | b\n--|--\nx<br>y | z\n"), format!("a | b\n--|--\nx{B}y | z\n"));
        assert_eq!(lists_in_cells("a | b\n--|--\n<br># not a heading | z\n"), "a | b\n--|--\n\\# not a heading | z\n");
    }

    #[test]
    fn escaped_pipes_split_cells_as_the_parser_does() {
        let out = lists_in_cells("| a | b |\n|---|---|\n| <strong>a\\\\|b</strong> | c |\n");
        assert_eq!(out.lines().nth(2), Some("| **a\\\\|b** | c |"));
    }

    #[test]
    fn a_table_with_other_html_is_unchanged() {
        let source = "| # | **Design doc** |\n|---|---|\n| 1 | plain `code` and <div> | pipes \\| here |\n";
        assert_eq!(lists_in_cells(source), source);
    }

    #[test]
    fn a_row_ends_lists_left_open() {
        let out = lists_in_cells("| a | b |\n|---|---|\n| <ul><li>x | <li>y |\n");
        assert_eq!(out.lines().nth(2), Some("| • x | • y |"));
    }

    #[test]
    fn crlf_and_multibyte_text_survive() {
        let out = lists_in_cells("| a | b |\r\n|---|---|\r\n| é\\é<br>😀 | ü |\r\n");
        assert_eq!(out, format!("| a | b |\r\n|---|---|\r\n| é\\é{B}😀 | ü |\r\n"));
    }

    mod headless {
        use std::sync::mpsc;

        use rune::{App, Env};

        use super::super::BREAK;
        use crate::app::{State, hooks, spec};
        use crate::chat::{ChiefNews, Line, Role};
        use crate::model::Update;

        /// A grill reply's table as agents write it: a `#` column, a bold design doc column, and
        /// lists in the cells, with inline code in their items.
        const REPLY: &str = "Three docs cover it.\n\n\
            | # | Design doc | What it covers |\n\
            |---|---|---|\n\
            | 1 | **Tide tables** | <ul><li>Each port reads its feed via `tide.load`</li><li>The chart stays on demand</li></ul> |\n\
            | 2 | **Ferry fleet** | <ul><li>Runs <code>ferry serve</code> per fleet</li><li><strong>Cap</strong> spend<br>per night</li></ul> |\n";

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
            assert_eq!(cell(&rt, 0, 1).text.as_deref(), Some("Tide tables"));
            for (row, first, second) in [(0, "• Each port reads its feed via", "• The chart stays on demand"), (1, "• Runs", "• Cap spend")]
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
            assert!(second.contains("ferry serve") && second.contains(&format!("spend{BREAK}per night")), "{second:?}");
        }
    }
}
