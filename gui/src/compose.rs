use std::ops::Range;

use rune::{Key, KeyEvent, TextEdit};

/// Handles `ev` for the field holding `edit`, returning true when it took the key.
pub fn key(edit: &mut TextEdit, ev: &KeyEvent) -> bool {
    let mods = ev.mods;
    if mods.alt || mods.ctrl {
        return false;
    }
    if mods.cmd {
        if mods.shift {
            return false;
        }
        return if ev.is_command('b') {
            wrap(edit, "**")
        } else if ev.is_command('i') {
            wrap(edit, "*")
        } else if ev.is_command('e') {
            wrap(edit, "`")
        } else {
            false
        };
    }
    match ev.key {
        Key::Enter => enter(edit),
        Key::Tab => tab(edit, mods.shift),
        _ => false,
    }
}

/// Whether `ev` is ⌘↵ with ⌘ the only modifier (`logo` comes with ⌘ on macOS), the one key
/// that sends a prompt.
pub fn is_send(ev: &KeyEvent) -> bool {
    let mods = ev.mods;
    ev.key == Key::Enter && mods.cmd && !(mods.shift || mods.alt || mods.ctrl)
}

/// The text a send field sends: trimmed, without a last line that is only an empty list or
/// quote marker left by Enter continuing the list.
pub fn sendable(text: &str) -> String {
    let text = text.trim_end_matches(['\n', '\r']);
    let last = line_start(text, text.len());
    let marker = prefix(&text[last..]);
    let left_by_enter = marker.is_block() && marker.content_start == text.len() - last && text.ends_with(' ');
    if last > 0 && left_by_enter && !in_code_block(text, last) {
        return text[..last].trim().to_string();
    }
    text.trim().to_string()
}

/// ⌘K with text selected: makes the selection a link, with the caret where the missing half
/// goes. With nothing selected it declines, and ⌘K opens the palette as everywhere else.
pub fn link(edit: &mut TextEdit) -> bool {
    let (low, high) = edit.range();
    if low == high {
        return false;
    }
    let selected = edit.text[low..high].to_string();
    if selected.starts_with("http://") || selected.starts_with("https://") {
        replace(edit, low..high, &format!("[]({selected})"), low + 1);
    } else {
        let inserted = format!("[{selected}]()");
        replace(edit, low..high, &inserted, low + inserted.len() - 1);
    }
    true
}

#[derive(Debug, Clone, PartialEq, Eq)]
struct Prefix {
    content_start: usize,
    indent: usize,
    quote: bool,
    quote_end: usize,
    list: Option<ListMarker>,
}

const TASK_NESTS_AT: usize = "- ".len();

#[derive(Debug, Clone, PartialEq, Eq)]
enum ListMarker {
    Bullet(char),
    Ordered(u64, char),
    Task(char),
}

impl Prefix {
    fn is_block(&self) -> bool {
        self.quote || self.list.is_some()
    }

    fn marker_width(&self) -> usize {
        match self.list {
            Some(ListMarker::Task(_)) => TASK_NESTS_AT,
            _ => self.content_start - self.indent,
        }
    }

    fn continuation(&self, line: &str) -> String {
        let mut out = line[..self.quote_end].to_string();
        match &self.list {
            Some(ListMarker::Bullet(bullet)) => out.extend([*bullet, ' ']),
            Some(ListMarker::Ordered(n, delim)) => out.push_str(&format!("{}{delim} ", n + 1)),
            Some(ListMarker::Task(bullet)) => out.extend([*bullet, ' ', '[', ' ', ']', ' ']),
            None => {}
        }
        out
    }
}

fn prefix(line: &str) -> Prefix {
    let bytes = line.as_bytes();
    let indent = line.len() - line.trim_start_matches(' ').len();
    let mut at = indent;
    let mut quote = false;
    while bytes.get(at) == Some(&b'>') {
        quote = true;
        at += 1;
        if bytes.get(at) == Some(&b' ') {
            at += 1;
        }
    }
    let quote_end = at;
    let rest = &line[at..];
    let mut list = None;
    if let Some(&bullet) = rest.as_bytes().first()
        && matches!(bullet, b'-' | b'*' | b'+')
        && rest.as_bytes().get(1) == Some(&b' ')
    {
        let after = &rest[2..];
        if after.starts_with("[ ] ") || after.starts_with("[x] ") || after.starts_with("[X] ") {
            list = Some(ListMarker::Task(bullet as char));
            at += 6;
        } else {
            list = Some(ListMarker::Bullet(bullet as char));
            at += 2;
        }
    } else {
        let digits = rest.len() - rest.trim_start_matches(|c: char| c.is_ascii_digit()).len();
        let delim = rest.as_bytes().get(digits).copied();
        if (1..=9).contains(&digits)
            && matches!(delim, Some(b'.' | b')'))
            && rest.as_bytes().get(digits + 1) == Some(&b' ')
            && let Ok(n) = rest[..digits].parse()
        {
            list = Some(ListMarker::Ordered(n, delim.map_or('.', char::from)));
            at += digits + 2;
        }
    }
    Prefix { content_start: at, indent, quote, quote_end, list }
}

fn line_start(text: &str, at: usize) -> usize {
    text[..at].rfind('\n').map_or(0, |i| i + 1)
}

fn line_end(text: &str, at: usize) -> usize {
    text[at..].find('\n').map_or(text.len(), |i| at + i)
}

/// A fence line, as CommonMark reads one: a backtick fence's info string holds no backtick, so
/// a one-line ```` ```ls``` ```` snippet isn't a fence.
fn is_fence(line: &str) -> bool {
    let trimmed = line.trim_start();
    if trimmed.starts_with("~~~") {
        return true;
    }
    trimmed.starts_with("```") && !trimmed.trim_start_matches('`').contains('`')
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
struct Fence {
    ch: char,
    len: usize,
}

fn fence_of(line: &str) -> Option<Fence> {
    let trimmed = line.trim_start();
    let ch = trimmed.chars().next().filter(|_| is_fence(trimmed))?;
    Some(Fence { ch, len: trimmed.len() - trimmed.trim_start_matches(ch).len() })
}

/// CommonMark closes a fence only with a bare run of its character at least as long.
fn closes(open: Fence, line: &str) -> bool {
    fence_of(line).is_some_and(|f| f.ch == open.ch && f.len >= open.len && line.trim().trim_start_matches(open.ch).is_empty())
}

fn open_fence<'a>(lines: impl Iterator<Item = &'a str>) -> Option<Fence> {
    let mut open = None;
    for line in lines {
        match open {
            None => open = fence_of(line),
            Some(current) if closes(current, line) => open = None,
            Some(_) => {}
        }
    }
    open
}

fn in_code_block(text: &str, start: usize) -> bool {
    open_fence(text[..start].lines()).is_some()
}

fn replace(edit: &mut TextEdit, range: Range<usize>, with: &str, caret: usize) {
    edit.undo_group(|edit| {
        edit.set_selection(range.start, range.end);
        edit.insert(with);
        edit.set_caret(caret);
    });
}

#[derive(Debug, PartialEq, Eq)]
enum Enter {
    Code,
    CloseFence,
    EndList,
    Outdent,
    Newline,
    NextItem,
}

fn plan(text: &str, at: usize) -> Option<Enter> {
    let start = line_start(text, at);
    let end = line_end(text, at);
    let line = &text[start..end];
    match open_fence(text[..start].lines()) {
        Some(open) if closes(open, line) => return (at < end).then_some(Enter::Code),
        Some(_) => return Some(Enter::Code),
        None if fence_of(line).is_some() => {
            let unclosed = open_fence(text[start..].lines()).is_some();
            return Some(if at == end && unclosed { Enter::CloseFence } else { Enter::Code });
        }
        None => {}
    }
    let prefix = prefix(line);
    if !prefix.is_block() {
        return None;
    }
    if at < start + prefix.content_start {
        return Some(Enter::Newline);
    }
    if !line[prefix.content_start..].trim().is_empty() {
        return Some(Enter::NextItem);
    }
    Some(if is_item(&prefix) && prefix.indent > 0 { Enter::Outdent } else { Enter::EndList })
}

/// Whether Enter on `low..high` is this module's: on any line the selection touches.
fn touches_block(text: &str, low: usize, high: usize) -> bool {
    if low == high {
        return plan(text, low).is_some();
    }
    let mut at = line_start(text, low);
    while at <= high {
        let end = line_end(text, at);
        if plan(text, end.max(low).min(high)).is_some() || plan(text, at.max(low)).is_some() {
            return true;
        }
        at = end + 1;
    }
    false
}

fn enter(edit: &mut TextEdit) -> bool {
    let (low, high) = edit.range();
    if low != high {
        if !touches_block(&edit.text, low, high) {
            return false;
        }
        replace(edit, low..high, "\n", low + 1);
        return true;
    }
    let Some(plan) = plan(&edit.text, low) else { return false };
    let text = edit.text.clone();
    let start = line_start(&text, low);
    let end = line_end(&text, low);
    let line = &text[start..end];
    let indent = &line[..line.len() - line.trim_start().len()];
    match plan {
        Enter::Code => {
            let insert = format!("\n{indent}");
            replace(edit, low..low, &insert, low + insert.len());
        }
        Enter::CloseFence => {
            let open = fence_of(line).expect("an opening fence");
            let fence = open.ch.to_string().repeat(open.len);
            let insert = format!("\n{indent}\n{indent}{fence}");
            replace(edit, low..low, &insert, low + 1 + indent.len());
        }
        Enter::EndList => {
            let quote = &line[..prefix(line).quote_end];
            let keep = if prefix(line).list.is_some() { quote } else { "" };
            replace(edit, start..end, keep, start + keep.len());
        }
        Enter::Newline => replace(edit, low..low, "\n", low + 1),
        Enter::Outdent => {
            tab(edit, true);
        }
        Enter::NextItem => {
            let insert = format!("\n{}", prefix(line).continuation(line));
            replace(edit, low..low, &insert, low + insert.len());
        }
    }
    true
}

/// Moves the selected items and their sub-items together by the first item's step, and
/// declines (so focus moves on) when nothing would move.
fn tab(edit: &mut TextEdit, outdent: bool) -> bool {
    let (low, high) = edit.range();
    let text = edit.text.clone();
    let first = line_start(&text, low);
    let lead = prefix(&text[first..line_end(&text, low)]);
    if in_code_block(&text, first) || !is_item(&lead) {
        return false;
    }
    let to = if outdent { outdented(&text, first, lead.indent) } else { indented(&text, first, lead.indent) };
    if to == lead.indent {
        return false;
    }
    let shift = to as isize - lead.indent as isize;
    let high_line = if high > low && high == line_start(&text, high) { high - 1 } else { high };
    let mut last = line_end(&text, high_line);
    while last < text.len() {
        let next = &text[last + 1..line_end(&text, last + 1)];
        if next.trim().is_empty() || prefix(next).indent <= lead.indent {
            break;
        }
        last = line_end(&text, last + 1);
    }
    let mut out = String::with_capacity(last - first + 16);
    let mut lines: Vec<(usize, usize, isize, usize)> = Vec::new();
    let mut start = first;
    for (index, line) in text[first..last].split('\n').enumerate() {
        if index > 0 {
            out.push('\n');
        }
        let new_start = first + out.len();
        let indent = line.len() - line.trim_start_matches(' ').len();
        let (added, cut) = match shift {
            _ if line.trim().is_empty() => (0, 0),
            s if s > 0 => (s, 0),
            s => (0, indent.min((-s) as usize)),
        };
        out.push_str(&" ".repeat(added as usize));
        out.push_str(&line[cut..]);
        lines.push((start, new_start, added, cut));
        start += line.len() + 1;
    }
    let grown = out.len() as isize - (last - first) as isize;
    let map = |at: usize| -> usize {
        if at < first {
            return at;
        }
        if at > last {
            return (at as isize + grown) as usize;
        }
        let &(old, new, added, cut) = lines.iter().rev().find(|(old, ..)| *old <= at).expect("a line");
        new + (added as usize) + (at - old).saturating_sub(cut)
    };
    let (new_low, new_high) = (map(low), map(high));
    edit.undo_group(|edit| {
        edit.set_selection(first, last);
        edit.insert(&out);
        edit.set_selection(new_low, new_high);
    });
    true
}

fn is_item(prefix: &Prefix) -> bool {
    prefix.list.is_some() && !prefix.quote
}

fn items_above(text: &str, start: usize) -> impl Iterator<Item = Prefix> + '_ {
    text[..start].lines().rev().map_while(|line| {
        if line.trim().is_empty() {
            return None;
        }
        Some(prefix(line))
    })
}

fn indented(text: &str, start: usize, indent: usize) -> usize {
    for above in items_above(text, start) {
        if above.list.is_none() || above.indent > indent {
            continue;
        }
        if above.indent == indent {
            return above.indent + above.marker_width();
        }
        return indent;
    }
    indent
}

fn outdented(text: &str, start: usize, indent: usize) -> usize {
    items_above(text, start).find(|above| above.list.is_some() && above.indent < indent).map_or(0, |parent| parent.indent)
}

fn run(text: &str, at: usize, ch: char, forward: bool) -> usize {
    if forward { text[at..].chars().take_while(|&c| c == ch).count() } else { text[..at].chars().rev().take_while(|&c| c == ch).count() }
}

fn inside_emphasis(before: usize, after: usize) -> bool {
    before % 2 == 1 && after % 2 == 1
}

fn surrounded(text: &str, low: usize, high: usize, marker: &str) -> bool {
    let ch = marker.chars().next().unwrap_or('*');
    let (before, after) = (run(text, low, ch, false), run(text, high, ch, true));
    match marker {
        "*" => inside_emphasis(before, after),
        _ => before >= marker.len() && after >= marker.len(),
    }
}

fn wrap(edit: &mut TextEdit, marker: &str) -> bool {
    let (low, high) = edit.range();
    let text = edit.text.clone();
    let m = marker.len();
    if low != high && surrounded(&text, low, high, marker) {
        edit.undo_group(|edit| {
            edit.set_selection(high, high + m);
            edit.insert("");
            edit.set_selection(low - m, low);
            edit.insert("");
            edit.set_selection(low - m, high - m);
        });
        return true;
    }
    let selected = &text[low..high];
    let ch = marker.chars().next().unwrap_or('*');
    let ends_odd = marker != "*" || (run(selected, 0, ch, true) % 2 == 1 && run(selected, selected.len(), ch, false) % 2 == 1);
    let children = selected.strip_prefix(marker).and_then(|rest| rest.strip_suffix(marker));
    if let Some(children) = children.filter(|children| !children.contains(marker))
        && ends_odd
    {
        let children = children.to_string();
        edit.undo_group(|edit| {
            edit.set_selection(low, high);
            edit.insert(&children);
            edit.set_selection(low, low + children.len());
        });
        return true;
    }
    let wrapped = format!("{marker}{selected}{marker}");
    edit.undo_group(|edit| {
        edit.set_selection(low, high);
        edit.insert(&wrapped);
        edit.set_selection(low + m, high + m);
    });
    true
}

/// How one run of the text is drawn: everything that covers it, flattened so a bold word inside
/// a heading or a marker inside a link land on one span.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub struct Style {
    /// Syntax: `**`, `` ` ``, `#`, `- `, `> `, `[`, `](url)`. Drawn dim and plain over the rest.
    pub marker: bool,
    pub strong: bool,
    pub emphasis: bool,
    pub link: bool,
    /// An inline code span, ticks included.
    pub code: bool,
    /// A fenced block's fence lines.
    pub fence: bool,
    /// A code block's body.
    pub block: bool,
    pub quote: bool,
    /// The heading level, 0 off a heading.
    pub heading: u8,
}

/// What a Markdown field draws over its text: styled runs, the inline code chips, and the
/// full-width code blocks and quotes. Byte ranges into the text, which is never changed.
#[derive(Clone, Debug, Default, PartialEq)]
pub struct Looks {
    pub runs: Vec<(Range<usize>, Style)>,
    pub chips: Vec<Range<usize>>,
    pub blocks: Vec<Range<usize>>,
    pub quotes: Vec<Range<usize>>,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum Part {
    Marker,
    Strong,
    Emphasis,
    Link,
    Code,
    Fence,
    Block,
    Quote,
    Heading(u8),
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum Kind {
    Heading(u8),
    Strong,
    Emphasis,
    Link,
    Fenced,
    Indented,
    Quote,
    Item,
    Other,
}

struct Open {
    kind: Kind,
    range: Range<usize>,
    children: Option<Range<usize>>,
}

/// Parses `text` as CommonMark with GFM's task lists and bare URLs and says how to draw it.
pub fn looks(text: &str) -> Looks {
    use rune_markdown::{CodeBlockKind, Event, Options, Parser, Tag};
    let mut cx = Analysis { text, parts: Vec::new(), out: Looks::default() };
    let mut stack: Vec<Open> = Vec::new();
    let options = Options::ENABLE_TASKLISTS | Options::ENABLE_AUTOLINKS;
    for (event, range) in Parser::new_ext(text, options).into_offset_iter() {
        match event {
            Event::Start(tag) => {
                note_child(&mut stack, &range);
                let kind = match tag {
                    Tag::Heading { level, .. } => Kind::Heading(level as u8),
                    Tag::Strong => Kind::Strong,
                    Tag::Emphasis => Kind::Emphasis,
                    Tag::Link { .. } => Kind::Link,
                    Tag::CodeBlock(CodeBlockKind::Fenced(_)) => Kind::Fenced,
                    Tag::CodeBlock(CodeBlockKind::Indented) => Kind::Indented,
                    Tag::BlockQuote(_) => Kind::Quote,
                    Tag::Item => Kind::Item,
                    _ => Kind::Other,
                };
                stack.push(Open { kind, range, children: None });
            }
            Event::End(_) => {
                if let Some(open) = stack.pop() {
                    cx.close(open);
                }
            }
            Event::Code(_) => {
                note_child(&mut stack, &range);
                cx.inline_code(range);
            }
            Event::TaskListMarker(_) => cx.part(range, Part::Marker),
            _ => note_child(&mut stack, &range),
        }
    }
    cx.out.runs = flatten(&cx.parts);
    cx.out
}

fn note_child(stack: &mut [Open], range: &Range<usize>) {
    if let Some(parent) = stack.last_mut() {
        parent.children = Some(match &parent.children {
            None => range.clone(),
            Some(children) => children.start.min(range.start)..children.end.max(range.end),
        });
    }
}

struct Analysis<'a> {
    text: &'a str,
    parts: Vec<(Range<usize>, Part)>,
    out: Looks,
}

impl Analysis<'_> {
    fn part(&mut self, range: Range<usize>, part: Part) {
        if range.start < range.end {
            self.parts.push((range, part));
        }
    }

    fn trimmed(&self, range: &Range<usize>) -> Range<usize> {
        let end = range.start + self.text[range.clone()].trim_end_matches(['\n', '\r']).len();
        range.start..end
    }

    fn markers(&mut self, outer: Range<usize>, children: &Option<Range<usize>>) {
        match children {
            Some(children) => {
                self.part(outer.start..children.start.max(outer.start), Part::Marker);
                self.part(children.end.min(outer.end)..outer.end, Part::Marker);
            }
            None => self.part(outer, Part::Marker),
        }
    }

    fn close(&mut self, open: Open) {
        let range = self.trimmed(&open.range);
        match open.kind {
            Kind::Heading(_) if !self.text[range.clone()].trim_start().starts_with('#') => {}
            Kind::Heading(level) => {
                self.part(range.clone(), Part::Heading(level));
                self.markers(range, &open.children);
            }
            Kind::Strong | Kind::Emphasis | Kind::Link => {
                let part = match open.kind {
                    Kind::Strong => Part::Strong,
                    Kind::Emphasis => Part::Emphasis,
                    _ => Part::Link,
                };
                self.part(range.clone(), part);
                self.markers(range, &open.children);
            }
            Kind::Fenced => {
                self.out.blocks.push(range.clone());
                match &open.children {
                    Some(children) => {
                        self.part(children.clone(), Part::Block);
                        self.part(range.start..children.start, Part::Fence);
                        self.part(children.end.min(range.end)..range.end, Part::Fence);
                    }
                    None => self.part(range, Part::Fence),
                }
            }
            Kind::Indented => {
                self.out.blocks.push(range.clone());
                self.part(range, Part::Block);
            }
            Kind::Quote => {
                self.out.quotes.push(range.clone());
                self.part(range.clone(), Part::Quote);
                self.quote_markers(range);
            }
            Kind::Item => {
                let end = open.children.as_ref().map_or(range.end, |children| children.start);
                self.part(range.start..end, Part::Marker);
            }
            Kind::Other => {}
        }
    }

    fn inline_code(&mut self, range: Range<usize>) {
        let body = &self.text[range.clone()];
        let ticks = body.len() - body.trim_start_matches('`').len();
        self.out.chips.push(range.clone());
        self.part(range.clone(), Part::Code);
        self.part(range.start..range.start + ticks, Part::Marker);
        self.part(range.end.saturating_sub(ticks).max(range.start + ticks)..range.end, Part::Marker);
    }

    fn quote_markers(&mut self, range: Range<usize>) {
        let mut at = range.start;
        for line in self.text[range.clone()].split_inclusive('\n') {
            let trimmed = line.trim_start_matches(' ');
            let indent = line.len() - trimmed.len();
            let markers = trimmed.len() - trimmed.trim_start_matches(['>', ' ']).len();
            if trimmed.starts_with('>') {
                self.part(at + indent..at + indent + markers, Part::Marker);
            }
            at += line.len();
        }
    }
}

fn flatten(parts: &[(Range<usize>, Part)]) -> Vec<(Range<usize>, Style)> {
    let mut ends: Vec<(usize, bool, usize)> = Vec::with_capacity(parts.len() * 2);
    for (index, (range, _)) in parts.iter().enumerate() {
        ends.push((range.start, true, index));
        ends.push((range.end, false, index));
    }
    ends.sort_unstable_by_key(|&(at, _, _)| at);
    let mut counts = [0usize; 15];
    let mut runs: Vec<(Range<usize>, Style)> = Vec::new();
    let mut index = 0;
    while index < ends.len() {
        let at = ends[index].0;
        while index < ends.len() && ends[index].0 == at {
            let (_, opens, part) = ends[index];
            let slot = slot(parts[part].1);
            if opens {
                counts[slot] += 1;
            } else {
                counts[slot] -= 1;
            }
            index += 1;
        }
        let Some(&(next, _, _)) = ends.get(index) else { break };
        let style = Style {
            marker: counts[0] > 0,
            strong: counts[1] > 0,
            emphasis: counts[2] > 0,
            link: counts[3] > 0,
            code: counts[4] > 0,
            fence: counts[5] > 0,
            block: counts[6] > 0,
            quote: counts[7] > 0,
            heading: (1..=6u8).find(|&level| counts[8 + usize::from(level) - 1] > 0).unwrap_or(0),
        };
        if style == Style::default() || next == at {
            continue;
        }
        match runs.last_mut() {
            Some((last, prev)) if last.end == at && *prev == style => last.end = next,
            _ => runs.push((at..next, style)),
        }
    }
    runs
}

fn slot(part: Part) -> usize {
    match part {
        Part::Marker => 0,
        Part::Strong => 1,
        Part::Emphasis => 2,
        Part::Link => 3,
        Part::Code => 4,
        Part::Fence => 5,
        Part::Block => 6,
        Part::Quote => 7,
        Part::Heading(level) => 8 + usize::from(level.clamp(1, 6)) - 1,
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use rune::Mods;

    fn field(marked: &str) -> TextEdit {
        let mut edit = TextEdit::new(marked.replace(['|', '«', '»'], ""));
        if let (Some(open), Some(close)) = (marked.find('«'), marked.find('»')) {
            edit.set_selection(open, close - '«'.len_utf8());
        } else {
            edit.set_caret(marked.find('|').expect("a | marks the caret"));
        }
        edit
    }

    fn shown(edit: &TextEdit) -> String {
        let (low, high) = edit.range();
        if low == high {
            format!("{}|{}", &edit.text[..low], &edit.text[low..])
        } else {
            format!("{}«{}»{}", &edit.text[..low], &edit.text[low..high], &edit.text[high..])
        }
    }

    fn press(edit: &mut TextEdit, key: Key, mods: Mods) -> bool {
        super::key(edit, &KeyEvent { key, mods })
    }

    fn cmd(c: char) -> (Key, Mods) {
        (Key::Command(c), Mods { cmd: true, ..Mods::default() })
    }

    fn shift() -> Mods {
        Mods { shift: true, ..Mods::default() }
    }

    #[test]
    fn enter_continues_lists_tasks_and_quotes() {
        for (before, after) in [
            ("- one|", "- one\n- |"),
            ("  * one|", "  * one\n  * |"),
            ("9. one|", "9. one\n10. |"),
            ("- [x] done|", "- [x] done\n- [ ] |"),
            ("> said|", "> said\n> |"),
            ("> - quoted item|", "> - quoted item\n> - |"),
            ("- spl|it", "- spl\n- |it"),
        ] {
            let mut edit = field(before);
            assert!(press(&mut edit, Key::Enter, Mods::default()));
            assert_eq!(shown(&edit), after, "from {before:?}");
        }
    }

    #[test]
    fn shift_enter_continues_a_list_too() {
        let mut edit = field("- one|");
        assert!(press(&mut edit, Key::Enter, shift()));
        assert_eq!(shown(&edit), "- one\n- |");
    }

    #[test]
    fn enter_on_an_empty_item_ends_the_list() {
        let mut edit = field("- one\n- |");
        assert!(press(&mut edit, Key::Enter, Mods::default()));
        assert_eq!(shown(&edit), "- one\n|");
    }

    #[test]
    fn enter_on_an_empty_nested_item_moves_it_out_a_level() {
        let mut edit = field("- a\n  - |");
        assert!(press(&mut edit, Key::Enter, Mods::default()));
        assert_eq!(shown(&edit), "- a\n- |");
        assert!(press(&mut edit, Key::Enter, Mods::default()));
        assert_eq!(shown(&edit), "- a\n|");
    }

    #[test]
    fn enter_before_an_items_text_opens_a_line() {
        for (before, after) in [("|- two", "\n|- two"), ("-| two", "-\n| two")] {
            let mut edit = field(before);
            assert!(press(&mut edit, Key::Enter, Mods::default()), "{before:?}");
            assert_eq!(shown(&edit), after);
        }
    }

    #[test]
    fn enter_outside_a_list_is_left_to_the_field() {
        for before in ["Hello|", "- one\n\n|", "```ls -la```|"] {
            let mut edit = field(before);
            assert!(!press(&mut edit, Key::Enter, Mods::default()), "{before:?}");
            assert_eq!(shown(&edit), before);
        }
        let mut sent = field("- one|");
        assert!(!press(&mut sent, Key::Enter, Mods { cmd: true, ..Mods::default() }), "⌘Enter goes to the field, which sends");
    }

    #[test]
    fn enter_after_an_opening_fence_closes_it_and_inside_keeps_code_indent() {
        let mut edit = field("```rust|");
        assert!(press(&mut edit, Key::Enter, Mods::default()));
        assert_eq!(shown(&edit), "```rust\n|\n```");
        let mut inside = field("```\n    let x = 1;|\n```");
        assert!(press(&mut inside, Key::Enter, Mods::default()));
        assert_eq!(shown(&inside), "```\n    let x = 1;\n    |\n```");
        let mut tilde_in_code = field("```\n~~~\nx|\n```");
        assert!(press(&mut tilde_in_code, Key::Enter, Mods::default()));
        assert_eq!(shown(&tilde_in_code), "```\n~~~\nx\n|\n```", "a tilde fence inside a backtick block is code");
        let mut after_unclosed = field("```\nx\n```|\n\n```\nopen");
        assert!(!press(&mut after_unclosed, Key::Enter, Mods::default()), "a closing fence never opens another");
        let mut closed = field("```\nx\n```|");
        assert!(!press(&mut closed, Key::Enter, Mods::default()), "after a closing fence Enter goes to the field");
    }

    #[test]
    fn tab_nests_an_item_under_the_one_above_and_shift_tab_brings_it_back() {
        let mut edit = field("- a\n- b|");
        assert!(press(&mut edit, Key::Tab, Mods::default()));
        assert_eq!(shown(&edit), "- a\n  - b|");
        assert!(!press(&mut edit, Key::Tab, Mods::default()), "a deeper nest has no sibling above, so focus moves on");
        assert_eq!(shown(&edit), "- a\n  - b|");
        assert!(press(&mut edit, Key::Tab, shift()));
        assert_eq!(shown(&edit), "- a\n- b|");
        assert!(!press(&mut edit, Key::Tab, shift()), "top level stays put and focus moves on");
        assert_eq!(shown(&edit), "- a\n- b|");

        let mut ordered = field("1. a\n2. |b");
        press(&mut ordered, Key::Tab, Mods::default());
        assert_eq!(shown(&ordered), "1. a\n   2. |b", "lines up with the parent's text");

        let mut task = field("- [ ] a\n- [ ] |b");
        press(&mut task, Key::Tab, Mods::default());
        assert_eq!(shown(&task), "- [ ] a\n  - [ ] |b", "a task nests at its bullet, where CommonMark reads a sub-list");

        let mut first = field("- |a");
        assert!(!press(&mut first, Key::Tab, Mods::default()), "the first item has nothing to nest under");
    }

    #[test]
    fn tab_moves_every_selected_item() {
        let mut edit = field("- a\n- «b\n- c»");
        press(&mut edit, Key::Tab, Mods::default());
        assert_eq!(shown(&edit), "- a\n  - «b\n  - c»");
        press(&mut edit, Key::Tab, shift());
        assert_eq!(shown(&edit), "- a\n- «b\n- c»");
    }

    #[test]
    fn tab_off_a_list_is_left_to_the_field() {
        for before in ["plain|", "> - quoted|", "```\n- code|\n```"] {
            let mut edit = field(before);
            assert!(!press(&mut edit, Key::Tab, Mods::default()), "{before:?}");
        }
    }

    #[test]
    fn format_shortcuts_wrap_and_unwrap() {
        let (b, mods) = cmd('b');
        let mut edit = field("make «bold»");
        assert!(press(&mut edit, b.clone(), mods));
        assert_eq!(shown(&edit), "make **«bold»**");
        press(&mut edit, b.clone(), mods);
        assert_eq!(shown(&edit), "make «bold»");

        let (i, mods) = cmd('i');
        let mut empty = field("x |");
        press(&mut empty, i.clone(), mods);
        assert_eq!(shown(&empty), "x *|*");

        let mut bold_selected = field("«**word**»");
        press(&mut bold_selected, Key::Command('i'), Mods { cmd: true, ..Mods::default() });
        assert_eq!(shown(&bold_selected), "*«**word**»*", "selected bold markers aren't half stripped");

        let mut inside_bold = field("**«word»**");
        press(&mut inside_bold, i, mods);
        assert_eq!(shown(&inside_bold), "***«word»***", "italic adds to bold rather than undoing half of it");
        press(&mut inside_bold, b, mods);
        assert_eq!(shown(&inside_bold), "*«word»*");

        let (e, mods) = cmd('e');
        let mut code = field("run «go test»");
        press(&mut code, e, mods);
        assert_eq!(shown(&code), "run `«go test»`");
    }

    #[test]
    fn wrap_unwraps_only_a_single_span() {
        let mut two = field("«**a** and **b**»");
        press(&mut two, Key::Command('b'), Mods { cmd: true, ..Mods::default() });
        assert_eq!(shown(&two), "**«**a** and **b**»**");
    }

    #[test]
    fn a_sent_list_drops_only_the_empty_item_enter_left() {
        assert_eq!(sendable("Two:\n- one\n- two\n- "), "Two:\n- one\n- two");
        assert_eq!(sendable("- one\n- [ ] "), "- one");
        assert_eq!(sendable("> said\n> "), "> said");
        assert_eq!(sendable("  - only "), "- only");
        assert_eq!(sendable("Steps:\n3."), "Steps:\n3.", "a marker typed without its space stays");
        assert_eq!(sendable("```\nx\n- "), "```\nx\n-", "inside a fence it's code");
    }

    #[test]
    fn wrap_keys_handle_non_ascii_selections() {
        for (marker, key) in [("**", 'b'), ("*", 'i'), ("`", 'e')] {
            for word in ["café", "日本語", "🙂", "“quoted”"] {
                let mut edit = field(&format!("«{word}»"));
                press(&mut edit, Key::Command(key), Mods { cmd: true, ..Mods::default() });
                assert_eq!(edit.text, format!("{marker}{word}{marker}"));
            }
        }
    }

    #[test]
    fn enter_keeps_quote_depth_and_replaces_a_selection_in_a_list() {
        let mut deep = field("> > deep|");
        press(&mut deep, Key::Enter, Mods::default());
        assert_eq!(shown(&deep), "> > deep\n> > |");
        let mut spanning = field("Hea«der\n- it»em");
        assert!(press(&mut spanning, Key::Enter, Mods::default()), "a selection ending in a list is ours");
        let mut middle = field("Be«fore\n- first\nAft»er");
        assert!(press(&mut middle, Key::Enter, Mods::default()), "a selection over a list line is ours");
        let mut quoted = field("> - a\n> - |");
        press(&mut quoted, Key::Enter, Mods::default());
        assert_eq!(shown(&quoted), "> - a\n> |", "ending a quoted list keeps the quote");
        let mut selected = field("- on«e tw»o");
        assert!(press(&mut selected, Key::Enter, Mods::default()), "a selection in a list is ours");
        assert_eq!(shown(&selected), "- on\n|o");
    }

    #[test]
    fn fences_match_their_length_and_a_closed_blocks_opener_adds_a_line() {
        let mut long = field("````|");
        press(&mut long, Key::Enter, Mods::default());
        assert_eq!(shown(&long), "````\n|\n````");
        let mut opener = field("```go|\nx\n```");
        assert!(press(&mut opener, Key::Enter, Mods::default()));
        assert_eq!(shown(&opener), "```go\n|\nx\n```");
        let mut before_close = field("```\nx\n|```");
        assert!(press(&mut before_close, Key::Enter, Mods::default()), "only the end of a closing fence goes to the field");
        let mut short_close = field("````\n```\nx|\n````");
        assert!(press(&mut short_close, Key::Enter, Mods::default()), "a shorter run doesn't close the fence");
    }

    #[test]
    fn tab_carries_sub_items_and_skips_a_line_the_selection_only_touches() {
        let mut parent = field("- a\n- |b\n  - c\n- d");
        press(&mut parent, Key::Tab, Mods::default());
        assert_eq!(shown(&parent), "- a\n  - |b\n    - c\n- d");
        press(&mut parent, Key::Tab, shift());
        assert_eq!(shown(&parent), "- a\n- |b\n  - c\n- d");
        let mut lines = field("- a\n- «b\n»- c");
        press(&mut lines, Key::Tab, Mods::default());
        assert_eq!(shown(&lines), "- a\n  - «b\n»- c");
    }

    #[test]
    fn link_wraps_a_selection_and_leaves_an_empty_one_to_the_palette() {
        let mut text = field("«site»");
        assert!(link(&mut text));
        assert_eq!(shown(&text), "[site](|)");
        let mut url = field("«https://example.com»");
        assert!(link(&mut url));
        assert_eq!(shown(&url), "[|](https://example.com)");
        let mut none = field("site|");
        assert!(!link(&mut none));
    }

    fn styled(text: &str, style: impl Fn(&Style) -> bool) -> Vec<&str> {
        looks(text).runs.iter().filter(|(_, s)| style(s)).map(|(range, _)| &text[range.clone()]).collect()
    }

    #[test]
    fn inline_markup_is_styled_with_its_markers_dim() {
        let text = "a **bold** and *it* and `code` and [site](https://x.dev) at https://y.dev";
        assert_eq!(styled(text, |s| s.strong && !s.marker), ["bold"]);
        assert_eq!(styled(text, |s| s.emphasis && !s.marker), ["it"]);
        assert_eq!(styled(text, |s| s.link && !s.marker), ["site", "https://y.dev"]);
        assert_eq!(styled(text, |s| s.code && !s.marker), ["code"]);
        assert_eq!(styled(text, |s| s.marker), ["**", "**", "*", "*", "`", "`", "[", "](https://x.dev)"]);
        assert_eq!(looks(text).chips.iter().map(|r| &text[r.clone()]).collect::<Vec<_>>(), ["`code`"]);
    }

    #[test]
    fn identifiers_and_unclosed_markers_stay_plain() {
        for text in ["snake_case_name", "2 * 3 * 4", "a **draft in progress", "an `unclosed tick"] {
            assert!(looks(text).runs.is_empty(), "{text:?}: {:?}", looks(text).runs);
        }
    }

    #[test]
    fn blocks_get_their_markers_and_fills() {
        let text = "# Title **b**\n\n- one\n- [ ] task\n\n> said\n\n```go\nx := 1\n```\nafter";
        let found = looks(text);
        assert_eq!(styled(text, |s| s.heading == 1 && !s.marker && !s.strong), ["Title "]);
        assert_eq!(styled(text, |s| s.heading == 1 && s.strong && !s.marker), ["b"]);
        assert_eq!(styled(text, |s| s.marker && s.heading == 0 && !s.quote && !s.fence), ["- ", "- [ ] "]);
        assert_eq!(styled(text, |s| s.quote && s.marker), ["> "]);
        assert_eq!(styled(text, |s| s.fence), ["```go\n", "```"]);
        assert_eq!(styled(text, |s| s.block), ["x := 1\n"]);
        assert_eq!(found.blocks.iter().map(|r| &text[r.clone()]).collect::<Vec<_>>(), ["```go\nx := 1\n```"]);
        assert_eq!(found.quotes.iter().map(|r| &text[r.clone()]).collect::<Vec<_>>(), ["> said"]);
    }

    #[test]
    fn a_list_started_under_a_line_doesnt_make_it_a_heading() {
        assert!(styled("Two things:\n- ", |s| s.heading > 0).is_empty());
        assert!(styled("Two things:\n-", |s| s.heading > 0).is_empty());
    }

    #[test]
    fn an_unclosed_fence_runs_to_the_end() {
        let text = "```\nstill typing";
        assert_eq!(styled(text, |s| s.block), ["still typing"]);
        assert_eq!(looks(text).blocks.iter().map(|r| &text[r.clone()]).collect::<Vec<_>>(), [text]);
    }
}
