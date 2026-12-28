//! Highlight-to-quote: text selected in one of the chief's replies, on a sheet or in Today offers
//! a Quote button over it, which puts the selection in the composer as a `>` blockquote. A
//! sheet's quote is headed `About @handle (kind):` and Today's `About @chief (Today):`, so the
//! chief knows what it's about.

use rune::{SelectionChange, TextEdit, Tx};

use crate::app::State;
use crate::chat;
use crate::model::Target;

/// Where a selection was made: one of the chief's replies (`Line::id`), the sheet of a row, or
/// Today.
#[derive(Clone, Debug, PartialEq)]
pub enum Source {
    Reply(String),
    Sheet(Target),
    Today,
}

#[derive(Clone, Debug, PartialEq)]
pub struct Offer {
    pub source: Source,
    pub text: String,
}

impl State {
    /// The selection changed inside `source`: once it settles it's offered, a new drag hides the
    /// offer, and clearing it (or moving it out of `source`) drops it.
    pub fn selection_in(&mut self, source: Source, change: &SelectionChange) {
        let Some(selection) = change.selection() else {
            if self.quote_offer.as_ref().is_some_and(|offer| offer.source == source) {
                self.quote_offer = None;
            }
            return;
        };
        if change.dragging() {
            self.quote_offer = None;
            return;
        }
        let text = blockquote(selection.text());
        self.quote_offer = (!text.is_empty()).then_some(Offer { source, text });
    }

    /// Drops an offer whose source has gone: a reply while the conversation isn't shown, a sheet
    /// once another row is selected, since a watcher that unmounts never hears `cleared()`.
    pub fn drop_stale_offer(&mut self) {
        let shown = match self.quote_offer.as_ref().map(|offer| &offer.source) {
            None => return,
            Some(Source::Reply(_)) => self.chief_shown(),
            Some(Source::Sheet(target)) => self.selected.as_ref() == Some(target),
            Some(Source::Today) => self.chat.as_ref().is_some_and(|chat| !chat.todos.is_empty()),
        };
        if !shown {
            self.quote_offer = None;
        }
    }

    /// Quote: the offered selection goes into the composer, which takes focus (sliding the chief
    /// in over a sheet), and the selection clears. Nothing happens while an overlay covers it, and
    /// a sheet's quote is refused once its row has gone, since unheaded it wouldn't say whose. A
    /// reply's quote is headed `You wrote:` once the message is about an item (a `c` quote or a
    /// sheet's quote), so the chief's words aren't read as that item's.
    pub fn quote_selection(&mut self, tx: &mut Tx) {
        if self.overlays.any_open() {
            return;
        }
        let Some(offer) = self.quote_offer.take() else { return };
        let quote = match &offer.source {
            Source::Sheet(target) => {
                let Some(heading) = self.quote_heading(target) else {
                    self.actions.say("Quote needs the lead this sheet was about, which has gone", tx.clock());
                    return;
                };
                format!("{heading}\n\n{}", offer.text)
            }
            Source::Today => format!("{}\n\n{}", today_heading(), offer.text),
            Source::Reply(_) if self.attach.is_some() || about_an_item(&self.composer.text) => {
                format!("{CHIEF_WROTE}\n\n{}", offer.text)
            }
            Source::Reply(_) => offer.text,
        };
        self.set_chief_open(true);
        insert(&mut self.composer, &quote);
        self.composer.focused = true;
        tx.clear_text_selection();
    }
}

const CHIEF_WROTE: &str = "You wrote:";

/// Today is the chief's own todo list, so its quote is headed as the chief's, by the name
/// Brodie sees it under: `About @chief (Today):`.
fn today_heading() -> String {
    chat::sheet_heading(&crate::model::at_handle(crate::model::CHIEF_HANDLE), "Today")
}

fn about_an_item(text: &str) -> bool {
    text.lines().any(chat::is_sheet_heading) || chat::split_quote(text).0.is_some()
}

/// The selection as copied (blocks apart by a blank line, list markers, table rows a line each
/// with tabs between cells, a cell's own lines split by `cell_html::BREAK`) as one blockquote:
/// each line quoted with its indentation, a blank line as `>`. The text is as drawn, so it's
/// escaped to read back the same.
pub fn blockquote(text: &str) -> String {
    let text = text.replace(crate::cell_html::BREAK, "\n");
    let lines: Vec<String> = text
        .trim_end()
        .lines()
        .map(str::trim_end)
        .skip_while(|line| line.is_empty())
        .map(|line| if line.is_empty() { ">".to_string() } else { format!("> {}", escape(line)) })
        .collect();
    lines.join("\n")
}

/// `line` with what Markdown would read as markup backslash-escaped: inline markers and `&`
/// anywhere, and a heading marker at its start. List markers stay, since copying adds them.
fn escape(line: &str) -> String {
    let indent = line.len() - line.trim_start().len();
    let heading = line[indent..].starts_with('#').then_some(indent);
    let mut out = String::with_capacity(line.len() + 8);
    for (at, c) in line.char_indices() {
        if Some(at) == heading || matches!(c, '\\' | '`' | '*' | '_' | '[' | ']' | '<' | '>' | '~' | '&') {
            out.push('\\');
        }
        out.push(c);
    }
    out
}

/// Puts `quote` in `edit` as a paragraph of its own, with the caret on the line after the blank
/// line that follows it: after the caret's line when the caret ends a line with text on it (so a
/// reply typed under one quote stays under it), else at the start of the caret's line; before a
/// fenced code block the caret is in.
pub fn insert(edit: &mut TextEdit, quote: &str) {
    let caret = edit.focus.min(edit.text.len());
    let line_start = edit.text[..caret].rfind('\n').map_or(0, |at| at + 1);
    let after = &edit.text[caret..];
    let ends_line = after.is_empty() || after.starts_with('\n');
    let at = if let Some(fence) = fence_around(&edit.text, line_start) {
        fence
    } else if ends_line && !edit.text[line_start..caret].trim().is_empty() {
        caret
    } else {
        line_start
    };
    let at = quote_start(&edit.text, at);
    let at = heading_above(&edit.text, at).unwrap_or(at);
    let before = &edit.text[..at];
    let lead = if before.is_empty() || before.ends_with("\n\n") {
        ""
    } else if before.ends_with('\n') {
        "\n"
    } else {
        "\n\n"
    };
    let rest = &edit.text[at..];
    let follow = if rest.is_empty() || !rest.starts_with('\n') {
        "\n\n"
    } else if rest.starts_with("\n\n") {
        ""
    } else {
        "\n"
    };
    let inserted = format!("{lead}{quote}{follow}");
    let caret = at + lead.len() + quote.len() + 2;
    edit.undo_group(|edit| {
        edit.set_selection(at, at);
        edit.insert(&inserted);
        edit.set_caret(caret);
    });
}

/// Where the `>` block that `at` falls inside starts, so a quote never splits another; `at`
/// itself when it falls between blocks.
fn quote_start(text: &str, at: usize) -> usize {
    let quoted = |line: &str| line.trim_start().starts_with('>');
    let rest = &text[at..];
    let next = rest.strip_prefix('\n').unwrap_or(rest).lines().next().unwrap_or("");
    let mut start = text[..at].trim_end_matches('\n').len();
    if start + 1 < at || !quoted(next) {
        return at;
    }
    loop {
        let line_start = text[..start].rfind('\n').map_or(0, |at| at + 1);
        if !quoted(&text[line_start..start]) {
            return if line_start == 0 && start == 0 { at } else { start + 1 };
        }
        if line_start == 0 {
            return 0;
        }
        start = line_start - 1;
    }
}

/// Where the heading line (`About @handle (kind):` or `You wrote:`) starts when it's the last
/// line with text before `at`, so a quote never lands between a heading and what it heads.
fn heading_above(text: &str, at: usize) -> Option<usize> {
    let before = text[..at].trim_end();
    let start = before.rfind('\n').map_or(0, |at| at + 1);
    let line = &before[start..];
    (chat::is_sheet_heading(line) || line == CHIEF_WROTE).then_some(start)
}

/// Where the fenced code block holding the line at `line_start` opens, when it's in one (its
/// fences included). A fence closes only with its own character, at least as many.
fn fence_around(text: &str, line_start: usize) -> Option<usize> {
    let mut open: Option<(char, usize, usize)> = None;
    let mut start = 0;
    for line in text.split('\n') {
        let fence = line.trim_start();
        let run = |c: char| fence.chars().take_while(|&x| x == c).count();
        let marker = ['`', '~'].into_iter().map(|c| (c, run(c))).find(|&(_, n)| n >= 3);
        match (open, marker) {
            (None, Some((c, n))) => open = Some((c, n, start)),
            (Some((c, n, from)), Some((mc, mn))) if c == mc && mn >= n && fence[mn..].trim().is_empty() => {
                if start == line_start {
                    return Some(from);
                }
                open = None;
            }
            _ => {}
        }
        if start == line_start {
            return open.map(|(_, _, from)| from);
        }
        start += line.len() + 1;
    }
    None
}

#[cfg(test)]
mod tests {
    use rune::TextEdit;

    use super::*;

    #[test]
    fn every_line_is_quoted_and_blank_lines_keep_blocks_apart() {
        assert_eq!(blockquote("Only this."), "> Only this.");
        assert_eq!(blockquote("First.\n\nSecond,\nwith a break."), "> First.\n>\n> Second,\n> with a break.");
        assert_eq!(blockquote("\n padded \n\n  "), ">  padded");
        assert_eq!(blockquote("a\n \nb"), "> a\n>\n> b");
        assert_eq!(blockquote("\n "), "");
    }

    #[test]
    fn a_cell_holding_a_list_quotes_a_line_per_item() {
        assert_eq!(blockquote("1\t• one\u{2028}• two\tdone"), "> 1\t• one\n> • two\tdone");
    }

    #[test]
    fn indentation_is_kept() {
        assert_eq!(blockquote("- outer\n  - inner\n    deeper"), "> - outer\n>   - inner\n>     deeper");
    }

    #[test]
    fn drawn_text_is_escaped_so_the_quote_reads_as_it_was_drawn() {
        assert_eq!(
            blockquote("Run gui/**/*.rs on Vec<String> and <details> now."),
            r"> Run gui/\*\*/\*.rs on Vec\<String\> and \<details\> now."
        );
        assert_eq!(blockquote(r"a \ b `c` _d_ [e] ~f~ & g"), r"> a \\ b \`c\` \_d\_ \[e\] \~f\~ \& g");
        assert_eq!(blockquote("# Not a heading\n  ## nor this\nmid # line"), "> \\# Not a heading\n>   \\## nor this\n> mid # line");
    }

    #[test]
    fn list_markers_and_table_rows_are_kept_as_copied() {
        assert_eq!(
            blockquote("- one\n+ two\n1. first\n12) twelfth\n\na\tb\nc\td"),
            "> - one\n> + two\n> 1. first\n> 12) twelfth\n>\n> a\tb\n> c\td"
        );
    }

    fn drawn(markdown: &str) -> String {
        use rune_markdown::{Event, Parser};
        Parser::new(markdown)
            .filter_map(|event| match event {
                Event::Text(text) | Event::Code(text) => Some(text.to_string()),
                _ => None,
            })
            .collect()
    }

    #[test]
    fn an_entity_drawn_literally_reads_back_literally() {
        let quote = blockquote("Write &amp; for &, and &lt;b&gt;.");
        assert_eq!(drawn(&quote), "Write &amp; for &, and &lt;b&gt;.");
    }

    fn edit(text: &str, caret: usize) -> TextEdit {
        let mut edit = TextEdit::new(text);
        edit.set_selection(caret, caret);
        edit
    }

    #[test]
    fn an_empty_composer_takes_the_quote_and_a_blank_line_with_the_caret_after() {
        let mut e = edit("", 0);
        insert(&mut e, "> q");
        assert_eq!((e.text.as_str(), e.focus, e.anchor), ("> q\n\n", 5, 5));
    }

    #[test]
    fn a_further_quote_goes_at_the_start_of_the_carets_line_as_its_own_paragraph() {
        let mut e = edit("> a\n\n", 5);
        insert(&mut e, "> b");
        assert_eq!((e.text.as_str(), e.focus), ("> a\n\n> b\n\n", 10));

        let mut e = edit("> a\n\nmy reply", 7);
        insert(&mut e, "> b");
        assert_eq!((e.text.as_str(), e.focus), ("> a\n\n> b\n\nmy reply", 10));

        let mut e = edit("first line\nsecond", 14);
        insert(&mut e, "> q");
        assert_eq!((e.text.as_str(), e.focus), ("first line\n\n> q\n\nsecond", 17));

        let mut e = edit("draft", 2);
        insert(&mut e, "> q");
        assert_eq!((e.text.as_str(), e.focus), ("> q\n\ndraft", 5));
    }

    #[test]
    fn a_quote_with_the_caret_at_the_end_of_a_line_goes_after_it_so_replies_stay_under_their_quote() {
        let text = "> A\n\nreply to alpha";
        let mut e = edit(text, text.len());
        insert(&mut e, "> B");
        assert_eq!((e.text.as_str(), e.focus), ("> A\n\nreply to alpha\n\n> B\n\n", 26));

        let mut e = edit("one\ntwo", 3);
        insert(&mut e, "> q");
        assert_eq!((e.text.as_str(), e.focus), ("one\n\n> q\n\ntwo", 10));

        let mut e = edit("one\n\ntwo", 3);
        insert(&mut e, "> q");
        assert_eq!((e.text.as_str(), e.focus), ("one\n\n> q\n\ntwo", 10));
    }

    /// `internal/agent/lead_asked.go` (`quoteHeading`, `replyHeading`, `withoutQuotes`) parses
    /// these exact forms to keep quotes out of what a lead says Brodie asked.
    #[test]
    fn the_quote_forms_the_server_parses_stay_as_it_reads_them() {
        assert_eq!(chat::sheet_heading("@tally-lint", "report"), "About @tally-lint (report):");
        let attach = crate::app::Attach { handle: "@tally-lint".into(), kind: "done".into(), snippet: "Add lint rules".into() };
        assert_eq!(format!("{}{}", chat::ABOUT, attach.quote()), "About @tally-lint (done): Add lint rules");
        assert_eq!(CHIEF_WROTE, "You wrote:");
        assert_eq!(blockquote("Fixed.\n\nShipped."), "> Fixed.\n>\n> Shipped.");
    }

    #[test]
    fn a_quote_never_lands_between_a_heading_and_what_it_heads() {
        let text = "About @tally-lint (report):\n\n> Fixed.\n\n";
        let mut e = edit(text, "About @tally-lint (report):".len());
        insert(&mut e, "About @ferry-sync (report):\n\n> Synced.");
        assert_eq!(e.text, "About @ferry-sync (report):\n\n> Synced.\n\nAbout @tally-lint (report):\n\n> Fixed.\n\n");
        let text = "You wrote:\n\n> Five.";
        let mut e = edit(text, "You wrote:".len() + 1);
        insert(&mut e, "> q");
        assert_eq!(e.text, "> q\n\nYou wrote:\n\n> Five.");
    }

    #[test]
    fn a_quote_never_splits_another() {
        let text = "About @alpha (report):\n\n> first\n> second\n\nmine";
        let mut e = edit(text, text.find("> second").unwrap() + 3);
        insert(&mut e, "About @beta (report):\n\n> b");
        assert_eq!(e.text, "About @beta (report):\n\n> b\n\nAbout @alpha (report):\n\n> first\n> second\n\nmine");
        let text = "> one\n>\n> two";
        let mut e = edit(text, "> one".len());
        insert(&mut e, "> q");
        assert_eq!(e.text, "> q\n\n> one\n>\n> two");
    }

    #[test]
    fn a_caret_inside_a_fence_puts_the_quote_before_the_fence() {
        let text = "intro\n\n```rust\nlet a = 1;\n```\n";
        let mut e = edit(text, text.find("a =").unwrap());
        insert(&mut e, "> q");
        assert_eq!((e.text.as_str(), e.focus), ("intro\n\n> q\n\n```rust\nlet a = 1;\n```\n", 12));

        let mut e = edit(text, text.find("rust").unwrap() + 4);
        insert(&mut e, "> q");
        assert_eq!(e.text, "intro\n\n> q\n\n```rust\nlet a = 1;\n```\n", "the caret ending the opening line");

        let text = "~~~~\none\n```\ntwo";
        let mut e = edit(text, text.len());
        insert(&mut e, "> q");
        assert_eq!(e.text, "> q\n\n~~~~\none\n```\ntwo", "an unclosed fence, closed only by its own marker");

        let text = "```\ncode\n```\nafter";
        let mut e = edit(text, text.len());
        insert(&mut e, "> q");
        assert_eq!(e.text, "```\ncode\n```\nafter\n\n> q\n\n", "past the fence it doesn't count");
    }

    #[test]
    fn a_question_sheet_still_names_its_lead_and_says_so_once_it_closes() {
        let mut s = crate::app::State::fixture();
        let target = crate::model::Target::Question(41);
        assert_eq!(s.quote_heading(&target).as_deref(), Some("About @pipeline-retry (question q41):"));
        let q = serde_json::json!({"question_id": 41, "lead_id": "lead-retry", "chief_id": "chief-topics", "state": "proposed",
            "handle": "pipeline-retry", "body": "Cap retries at 5?", "updated_at": crate::fixture::NOW, "answer_sent_at": crate::fixture::NOW});
        let event = crate::api::Event { kind: "lead_question.changed".into(), key: "question:41".into(), data: q, ..Default::default() };
        s.model.apply_event("chief", event);
        assert_ne!(s.model.question(41).map(|q| q.answer_sent_at), Some(0), "the answer was sent");
        assert_eq!(s.quote_heading(&target).as_deref(), Some("About @pipeline-retry (closed question q41):"));
    }

    #[test]
    fn permissions_failures_and_asks_are_headed_by_whose_they_are() {
        use crate::model::Target;
        let mut s = crate::app::State::fixture();
        let heading = |s: &crate::app::State, t: Target| s.quote_heading(&t);
        assert_eq!(heading(&s, Target::Permission("perm-1".into())).as_deref(), Some("About @ferry-flaky (permission):"));
        assert_eq!(heading(&s, Target::Lead("lead-decay".into())).as_deref(), Some("About @tide-decay (error):"));
        let permission = |id: &str, session: &str| crate::api::Event {
            kind: "permission.requested".into(),
            key: format!("permission:{id}"),
            data: serde_json::json!({"id": id, "session_id": session, "tool_call_id": "call-1", "tool_name": "bash",
                "description": "Read the notes", "input": "ls", "created_at": crate::fixture::NOW}),
            ..Default::default()
        };
        s.model.apply_event("chief", permission("perm-chief", "chief-topics"));
        assert_eq!(heading(&s, Target::Permission("perm-chief".into())).as_deref(), Some("About @chief (permission):"));
        assert_eq!(s.attachment().map(|a| a.handle), None, "nothing selected");
        s.model.apply_event("chief", permission("perm-gone", "lead-gone"));
        let mut under = permission("perm-under", "sub-gone");
        under.data["root_session_id"] = serde_json::json!("chief-topics");
        s.model.apply_event("chief", under);
        assert_eq!(heading(&s, Target::Permission("perm-under".into())), None, "a specialist's prompt isn't the chief's own");
        assert_eq!(heading(&s, Target::Permission("perm-gone".into())), None, "a lead that has gone isn't named the chief");
        let ask = crate::api::Event {
            kind: "lead_question.changed".into(),
            key: "question:61".into(),
            data: serde_json::json!({"question_id": 61, "lead_id": "chief-topics", "chief_id": "chief-topics", "state": "open",
                "body": "Point ferry at v0.1.1?", "created_at": crate::fixture::NOW, "updated_at": crate::fixture::NOW}),
            ..Default::default()
        };
        s.model.apply_event("chief", ask);
        assert_eq!(heading(&s, Target::Question(61)).as_deref(), Some("About @chief (ask q61):"));
        s.handled.questions.iter_mut().for_each(|q| q.handle.clear());
        assert_eq!(heading(&s, Target::Handled(33)), None, "a bare @ names nobody");
    }

    mod headless {
        use std::sync::mpsc;

        use rune::{App, Env, Key, KeyEvent, Mods};

        use super::super::Source;
        use crate::app::{State, spec};
        use crate::chat::{ChiefNews, Line, Role};
        use crate::model::{Target, Update};

        fn runtime(selected: Option<Target>) -> rune::Runtime<State> {
            let mut rt = crate::app::hooks(App::new(spec())).headless_runtime((1440.0, 900.0), Env::new(true, 2.0));
            rt.window_focus(true);
            rt.state.select(selected);
            rt.frame(0.0);
            rt
        }

        fn tick(rt: &mut rune::Runtime<State>) {
            rt.frame(1.0 / 60.0);
        }

        fn say(rt: &mut rune::Runtime<State>, id: &str, role: Role, text: &str) {
            let (tx, inbox) = mpsc::channel();
            rt.state.inbox = Some(inbox);
            let line = Line {
                id: id.into(),
                role,
                parts: vec![(0, text.into())],
                quote: None,
                at: crate::fixture::NOW,
                pending: false,
                finish: "end_turn".into(),
                files: Vec::new(),
                compacted: None,
            };
            tx.send(Update::Chief { chief: "chief-topics".into(), news: ChiefNews::Line(line) }).unwrap();
            tick(rt);
            let key = format!("chief-line-{id}");
            rt.update(move |_: &mut State, tx: &mut rune::Tx| tx.scroll_into_view(&key));
            for _ in 0..30 {
                tick(rt);
            }
        }

        fn rect(rt: &rune::Runtime<State>, path_part: &str, text: &str) -> [f32; 4] {
            rt.elements()
                .into_iter()
                .find(|e| e.path.contains(path_part) && e.text.as_deref().is_some_and(|t| t.contains(text)))
                .unwrap_or_else(|| panic!("no text {text:?} under {path_part}"))
                .rect
        }

        fn select(rt: &mut rune::Runtime<State>, path_part: &str, from: &str, to: &str) {
            let (a, b) = (rect(rt, path_part, from), rect(rt, path_part, to));
            let (start, end) = ((a[0] + 1.0, a[1] + 3.0), (b[0] + b[2] - 1.0, b[1] + b[3] - 3.0));
            rt.pointer_move(start.0, start.1);
            tick(rt);
            rt.pointer_down(start.0, start.1);
            tick(rt);
            rt.pointer_move((start.0 + end.0) / 2.0, (start.1 + end.1) / 2.0);
            tick(rt);
            rt.pointer_move(end.0, end.1);
            tick(rt);
            rt.pointer_up(end.0, end.1);
            tick(rt);
            tick(rt);
        }

        fn quote_button(rt: &rune::Runtime<State>) -> Option<[f32; 4]> {
            rt.elements().into_iter().find(|e| e.key.as_deref() == Some("chief-quote")).map(|e| e.rect)
        }

        fn press_quote(rt: &mut rune::Runtime<State>) {
            let r = quote_button(rt).expect("a Quote button over the selection");
            let (x, y) = (r[0] + r[2] / 2.0, r[1] + r[3] / 2.0);
            rt.pointer_move(x, y);
            tick(rt);
            rt.pointer_down(x, y);
            tick(rt);
            rt.pointer_up(x, y);
            tick(rt);
            tick(rt);
        }

        #[test]
        fn quote_puts_a_two_paragraph_selection_in_the_composer_as_two_quoted_paragraphs() {
            let mut rt = runtime(None);
            say(&mut rt, "c1", Role::Chief, "First **bold** paragraph.\n\nSecond paragraph with `code`.");
            assert!(quote_button(&rt).is_none(), "nothing selected");
            select(&mut rt, "chief-line-c1/", "First", "Second");
            let button = quote_button(&rt).expect("a settled selection offers Quote");
            let (first, second) = (rect(&rt, "chief-line-c1/", "First"), rect(&rt, "chief-line-c1/", "Second"));
            let clear = button[1] + button[3] <= first[1] + 0.5 || button[1] >= second[1] + second[3] - 0.5;
            assert!(clear && button[0] < first[0] + first[2], "beside the selection, not over it: {button:?}, {first:?}, {second:?}");

            press_quote(&mut rt);
            assert_eq!(rt.state.composer.text, "> First bold paragraph.\n>\n> Second paragraph with code.\n\n");
            assert_eq!(rt.state.composer.focus, rt.state.composer.text.len(), "the caret after the quote");
            assert!(rt.state.composer.focused);
            assert_eq!(rt.selected_text(), None, "the selection is cleared");
            assert_eq!(rt.state.quote_offer, None);
            for _ in 0..30 {
                tick(&mut rt);
            }
            assert!(quote_button(&rt).is_none(), "and Quote fades with it");
        }

        #[test]
        fn quotes_from_two_messages_under_a_chip_are_two_blockquotes_headed_as_the_chiefs() {
            let mut rt = runtime(Some(Target::Question(41)));
            rt.update(|s: &mut State, _: &mut rune::Tx| s.discuss());
            tick(&mut rt);
            say(&mut rt, "c1", Role::Chief, "Cap retries at five.");
            say(&mut rt, "c2", Role::Chief, "Or time-box the loop.");
            select(&mut rt, "chief-line-c1/", "Cap", "Cap");
            press_quote(&mut rt);
            select(&mut rt, "chief-line-c2/", "Or time", "Or time");
            press_quote(&mut rt);
            assert_eq!(
                rt.state.composer.text, "You wrote:\n\n> Cap retries at five.\n\nYou wrote:\n\n> Or time-box the loop.\n\n",
                "under a `c` quote the chief's words aren't read as the item's"
            );
            rt.update(|s: &mut State, _: &mut rune::Tx| s.composer.insert("Five."));
            rt.update(|s: &mut State, tx: &mut rune::Tx| s.send_chief(tx));
            tick(&mut rt);
            let sent = rt.state.actions.reads().iter().find(|c| c.method == "turn.submit").map(|c| c.params["prompt"].clone());
            assert_eq!(
                sent.and_then(|p| p.as_str().map(str::to_string)).as_deref(),
                Some(
                    "About @pipeline-retry (question): Cap retries at 5, or time-box the retry loop to 10 minutes?\n\nYou wrote:\n\n> Cap retries at five.\n\nYou wrote:\n\n> Or time-box the loop.\n\nFive."
                )
            );
        }

        #[test]
        fn the_quote_scene_shows_quote_over_its_selection() {
            let mut rt = runtime(None);
            let (_, scene) = spec().scenes.iter().find(|(name, _)| *name == "home-quote").copied().expect("the scene");
            rt.update(move |s: &mut State, _: &mut rune::Tx| scene(s));
            for _ in 0..30 {
                tick(&mut rt);
            }
            assert_eq!(rt.selected_text().as_deref(), Some("the retries doc and covers 503."));
            assert!(quote_button(&rt).is_some());
        }

        #[test]
        fn the_lead_quote_scene_shows_quote_over_the_reports_selection() {
            let mut rt = runtime(None);
            let (_, scene) = spec().scenes.iter().find(|(name, _)| *name == "lead-quote").copied().expect("the scene");
            rt.update(move |s: &mut State, _: &mut rune::Tx| scene(s));
            for _ in 0..30 {
                tick(&mut rt);
            }
            assert_eq!(rt.selected_text().as_deref(), Some("Reviewer flagged one nit (a test name) and it was fixed."));
            assert!(quote_button(&rt).is_some());
        }

        #[test]
        fn lists_and_tables_keep_their_markers_and_rows() {
            let mut rt = runtime(None);
            say(
                &mut rt,
                "c1",
                Role::Chief,
                "Start here.\n\n- alpha\n- beta\n\n1. first\n2. second\n\n| Name | Count |\n|---|---|\n| apples | 3 |\n| pears | 5 |\n\nEnd here.",
            );
            select(&mut rt, "chief-line-c1/", "Start", "End here");
            press_quote(&mut rt);
            let text = rt.state.composer.text.clone();
            let lines: Vec<&str> = text.lines().collect();
            for want in [
                "> Start here.",
                "> - alpha",
                "> - beta",
                "> 1. first",
                "> 2. second",
                "> Name\tCount",
                "> apples\t3",
                "> pears\t5",
                "> End here.",
            ] {
                assert!(lines.contains(&want), "{want:?} in {text:?}");
            }
            assert!(!lines.contains(&"> alpha"), "no bare item in {text:?}");
        }

        #[test]
        fn quote_stays_inside_the_messages_when_the_selection_fills_them() {
            let mut rt = runtime(None);
            let long: Vec<String> = (1..=60).map(|n| format!("Paragraph number {n} of a long reply.")).collect();
            say(&mut rt, "c1", Role::Chief, &long.join("\n\n"));
            let key =
                |rt: &rune::Runtime<State>, key: &str| rt.elements().into_iter().find(|e| e.key.as_deref() == Some(key)).unwrap().rect;
            let (view, reply) = (key(&rt, "chief-msgs"), key(&rt, "chief-line-c1"));
            let (top, bottom) = (view[1], view[1] + view[3]);
            let (from, to) = ((reply[0] + 2.0, top + 3.0), (reply[0] + 200.0, bottom - 3.0));
            rt.pointer_move(from.0, from.1);
            tick(&mut rt);
            rt.pointer_down(from.0, from.1);
            tick(&mut rt);
            rt.pointer_move(to.0, (from.1 + to.1) / 2.0);
            tick(&mut rt);
            rt.pointer_move(to.0, to.1);
            tick(&mut rt);
            rt.pointer_up(to.0, to.1);
            tick(&mut rt);
            tick(&mut rt);
            assert!(rt.selected_text().is_some_and(|t| t.contains("Paragraph")));
            let button = quote_button(&rt).expect("Quote over the selection");
            assert!(button[1] >= top && button[1] + button[3] <= bottom, "inside the messages {view:?}: {button:?}");
            assert!(button[1] - top < 10.0, "pinned at the top when it fits neither above nor below: {button:?}");
        }

        fn backslash(rt: &mut rune::Runtime<State>) {
            rt.key(KeyEvent { key: Key::Text("\\".into()), mods: Mods::default() });
            for _ in 0..30 {
                tick(rt);
            }
        }

        #[test]
        fn quote_works_in_the_overlay_over_a_sheet() {
            let mut rt = runtime(Some(Target::Question(41)));
            backslash(&mut rt);
            assert!(rt.state.chief_open);
            say(&mut rt, "c1", Role::Chief, "Cap retries at five.");
            select(&mut rt, "chief-line-c1/", "Cap", "Cap");
            press_quote(&mut rt);
            assert_eq!(rt.state.composer.text, "> Cap retries at five.\n\n");
        }

        #[test]
        fn an_offer_from_a_closed_overlay_goes_with_it_and_a_sheet_selection_makes_its_own() {
            let mut rt = runtime(Some(Target::Question(41)));
            backslash(&mut rt);
            say(&mut rt, "c1", Role::Chief, "Cap retries at five.");
            select(&mut rt, "chief-line-c1/", "Cap", "Cap");
            assert!(quote_button(&rt).is_some());
            backslash(&mut rt);
            assert!(!rt.state.chief_open);
            assert_eq!(rt.state.quote_offer, None, "the offer went with the overlay");
            select(&mut rt, "focus-title", "Cap retries", "Cap retries");
            assert!(rt.selected_text().is_some(), "the sheet's title is selected");
            press_quote(&mut rt);
            assert!(
                rt.state.composer.text.starts_with("About @pipeline-retry (question q41):\n\n> Cap retries"),
                "{:?}",
                rt.state.composer.text
            );
        }

        fn covered(rt: &mut rune::Runtime<State>, open: impl FnOnce(&mut State) + 'static) {
            rt.update(move |s: &mut State, _: &mut rune::Tx| open(s));
            for _ in 0..30 {
                tick(rt);
            }
            assert!(rt.state.overlays.any_open());
            assert!(quote_button(rt).is_none(), "no Quote over an overlay");
            assert!(rt.state.quote_offer.is_some(), "the offer waits");
            rt.update(|s: &mut State, tx: &mut rune::Tx| s.quote_selection(tx));
            assert_eq!(rt.state.composer.text, "", "nothing goes in behind it");
        }

        fn escape(rt: &mut rune::Runtime<State>) {
            rt.key(KeyEvent { key: Key::Escape, mods: Mods::default() });
            for _ in 0..3 {
                tick(rt);
            }
            assert!(!rt.state.overlays.any_open());
        }

        #[test]
        fn quote_hides_under_an_overlay_and_comes_back_after() {
            let mut rt = runtime(None);
            say(&mut rt, "c1", Role::Chief, "Cap retries at five.");
            select(&mut rt, "chief-line-c1/", "Cap", "Cap");
            assert!(quote_button(&rt).is_some());
            let opens: [fn(&mut State); 2] = [|s| s.overlays.keys_open = true, |s| s.overlays.cost_open = true];
            for open in opens {
                covered(&mut rt, open);
                escape(&mut rt);
                assert!(quote_button(&rt).is_some(), "back once it closes");
            }
            covered(&mut rt, State::toggle_settings);
            escape(&mut rt);
            covered(&mut rt, State::toggle_palette);
        }

        #[test]
        fn a_selection_in_brodies_own_prompt_offers_no_quote() {
            let mut rt = runtime(None);
            say(&mut rt, "y1", Role::You, "My own words here.");
            select(&mut rt, "chief-line-y1/", "My own", "My own");
            assert!(rt.selected_text().is_some_and(|t| t.contains("My own")));
            assert!(quote_button(&rt).is_none(), "Brodie's own prompt");
        }

        fn settle(rt: &mut rune::Runtime<State>) {
            for _ in 0..30 {
                tick(rt);
            }
        }

        fn quote_from_sheet(target: Target, text: &str) -> rune::Runtime<State> {
            let mut rt = runtime(None);
            let selected = target.clone();
            rt.update(move |s: &mut State, _: &mut rune::Tx| {
                s.handled.open = true;
                s.select(Some(selected));
            });
            settle(&mut rt);
            let scroll = format!("{}/", crate::ui::sheet_scroll_key(&target));
            select(&mut rt, &scroll, text, text);
            press_quote(&mut rt);
            rt
        }

        #[test]
        fn quote_on_a_lead_report_opens_the_chief_with_the_quote_headed_by_the_lead() {
            let rt = quote_from_sheet(Target::Lead("lead-lint".into()), "Reviewer flagged");
            assert!(rt.state.chief_open, "the chief slides in, holding the composer");
            assert_eq!(
                rt.state.composer.text,
                "About @tally-lint (report):\n\n> Reviewer flagged one nit (a test name) and it was fixed. No open concerns.\n\n"
            );
            assert!(rt.state.composer.focused);
            assert_eq!(rt.state.composer.focus, rt.state.composer.text.len());
            assert_eq!(rt.selected_text(), None);
        }

        #[test]
        fn each_sheet_heads_its_quote_with_its_lead_and_what_was_quoted() {
            let rt = quote_from_sheet(Target::Question(41), "Cap retries");
            assert_eq!(
                rt.state.composer.text,
                "About @pipeline-retry (question q41):\n\n> Cap retries at 5, or time-box the retry loop to 10 minutes?\n\n"
            );
            let rt = quote_from_sheet(Target::Handled(33), "Warn until");
            assert_eq!(rt.state.composer.text, "About @tally-lint (chief handled q33):\n\n> Warn until 15 Jan, then error.\n\n");
            let rt = quote_from_sheet(Target::Closed("lead-tidepool".into()), "Everything in");
            assert_eq!(rt.state.composer.text, "About @tidepool-sync (report):\n\n> Everything in the brief is covered.\n\n");
        }

        #[test]
        fn quote_takes_words_from_the_chiefs_proposal() {
            let rt = quote_from_sheet(Target::Question(41), "Cap at 5 attempts");
            assert_eq!(
                rt.state.composer.text,
                "About @pipeline-retry (question q41):\n\n> Cap at 5 attempts with exponential backoff from 2s, and treat 503 like 429. Fail the gate with the last error attached.\n\n"
            );
        }

        #[test]
        fn a_sheet_quote_sent_first_shows_its_heading_as_the_quote_chip() {
            let mut rt = quote_from_sheet(Target::Lead("lead-lint".into()), "Reviewer flagged");
            rt.update(|s: &mut State, _: &mut rune::Tx| s.composer.insert("Which nit?"));
            rt.update(|s: &mut State, tx: &mut rune::Tx| s.send_chief(tx));
            tick(&mut rt);
            let sent = rt.state.actions.reads().iter().find(|c| c.method == "turn.submit").map(|c| c.params["prompt"].clone());
            let prompt = sent.and_then(|p| p.as_str().map(str::to_string)).expect("a prompt");
            assert_eq!(
                crate::chat::split_quote(&prompt),
                (
                    Some("@tally-lint (report):".to_string()),
                    "> Reviewer flagged one nit (a test name) and it was fixed. No open concerns.\n\nWhich nit?".to_string()
                )
            );
            let (quote, body) = crate::chat::split_quote(&prompt);
            let (tx, inbox) = mpsc::channel();
            rt.state.inbox = Some(inbox);
            let stored = Line {
                id: "m1".into(),
                role: Role::You,
                parts: vec![(0, body)],
                quote,
                at: crate::fixture::NOW,
                pending: false,
                finish: String::new(),
                files: Vec::new(),
                compacted: None,
            };
            tx.send(Update::Chief { chief: "chief-topics".into(), news: ChiefNews::Line(stored) }).unwrap();
            tick(&mut rt);
            let chat = rt.state.chat.as_ref().expect("the chat");
            assert!(chat.lines.iter().all(|line| !line.pending), "the stored prompt replaced the pending one");
            assert_eq!(chat.lines.iter().filter(|line| line.text().contains("Which nit?")).count(), 1);
        }

        #[test]
        fn a_selection_in_the_steer_box_offers_no_quote() {
            let mut rt = runtime(None);
            rt.update(|s: &mut State, _: &mut rune::Tx| {
                s.select(Some(Target::Lead("lead-gate".into())));
                s.dock.steer = rune::TextEdit::new("Skip the flaky gate for now");
                s.dock.steer.focused = true;
            });
            settle(&mut rt);
            let field = rt.elements().into_iter().find(|e| e.key.as_deref() == Some("steer-field")).expect("the steer box").rect;
            let (y, from, to) = (field[1] + 14.0, field[0] + 16.0, field[0] + 160.0);
            rt.pointer_move(from, y);
            tick(&mut rt);
            rt.pointer_down(from, y);
            tick(&mut rt);
            rt.pointer_move(to, y);
            tick(&mut rt);
            rt.pointer_up(to, y);
            tick(&mut rt);
            tick(&mut rt);
            assert_ne!(rt.state.dock.steer.anchor, rt.state.dock.steer.focus, "the draft is selected");
            assert_eq!(rt.state.quote_offer, None);
            assert!(quote_button(&rt).is_none());
        }

        #[test]
        fn after_quote_typing_goes_to_the_composer_not_the_dock() {
            let mut rt = runtime(None);
            rt.update(|s: &mut State, _: &mut rune::Tx| {
                s.select(Some(Target::Question(41)));
                s.dock.answer.focused = true;
            });
            settle(&mut rt);
            select(&mut rt, "focus-scroll-question-41/", "Cap retries", "Cap retries");
            press_quote(&mut rt);
            settle(&mut rt);
            rt.key(KeyEvent { key: Key::Text("x".into()), mods: Mods::default() });
            tick(&mut rt);
            assert!(rt.state.composer.text.ends_with('x'), "{:?}", rt.state.composer.text);
            assert!(!rt.state.dock.answer.text.contains('x'), "{:?}", rt.state.dock.answer.text);
        }

        #[test]
        fn a_sheet_quote_without_its_lead_is_refused_rather_than_sent_unheaded() {
            let mut rt = runtime(Some(Target::Lead("lead-lint".into())));
            settle(&mut rt);
            select(&mut rt, "focus-scroll-lead-lead-lint/", "Reviewer flagged", "Reviewer flagged");
            rt.update(|s: &mut State, tx: &mut rune::Tx| {
                s.quote_offer.as_mut().expect("an offer").source = Source::Sheet(Target::Lead("gone".into()));
                s.quote_selection(tx);
            });
            assert_eq!(rt.state.composer.text, "");
            assert!(rt.state.actions.notice().is_some_and(|t| t.text().contains("Quote")), "it says why");
        }

        #[test]
        fn a_refused_sheet_quote_comes_back_with_its_heading() {
            let mut rt = quote_from_sheet(Target::Lead("lead-lint".into()), "Reviewer flagged");
            rt.update(|s: &mut State, _: &mut rune::Tx| s.composer.insert("Which nit?"));
            let typed = rt.state.composer.text.trim().to_string();
            refuse(&mut rt);
            assert_eq!(rt.state.composer.text, typed);
        }

        #[test]
        fn a_refused_c_quote_comes_back_as_its_text() {
            let mut rt = runtime(Some(Target::Question(41)));
            rt.update(|s: &mut State, _: &mut rune::Tx| {
                s.discuss();
                s.composer.insert("Five?");
            });
            refuse(&mut rt);
            assert_eq!(
                rt.state.composer.text,
                "About @pipeline-retry (question): Cap retries at 5, or time-box the retry loop to 10 minutes?\n\nFive?"
            );
            assert_eq!(rt.state.attach, None);
            say(&mut rt, "c1", Role::Chief, "Cap retries at five.");
            select(&mut rt, "chief-line-c1/", "Cap", "Cap");
            press_quote(&mut rt);
            assert!(rt.state.composer.text.contains("You wrote:\n\n> Cap retries at five."), "{:?}", rt.state.composer.text);
        }

        fn refuse(rt: &mut rune::Runtime<State>) {
            rt.update(|s: &mut State, tx: &mut rune::Tx| s.send_chief(tx));
            tick(rt);
            let prompt = rt
                .state
                .actions
                .reads()
                .iter()
                .find(|c| c.method == "turn.submit")
                .and_then(|c| c.params["prompt"].as_str().map(str::to_string))
                .expect("a prompt");
            let local = rt.state.chat.as_ref().and_then(|chat| chat.lines.back()).map(|line| line.id.clone()).expect("pending");
            rt.update(move |s: &mut State, _: &mut rune::Tx| {
                s.turned(&local, &prompt, Vec::new(), Err("busy".into()));
            });
        }

        #[test]
        fn quotes_from_a_sheet_and_the_chief_go_in_one_message() {
            let mut rt = quote_from_sheet(Target::Lead("lead-lint".into()), "Reviewer flagged");
            say(&mut rt, "c1", Role::Chief, "Cap retries at five.");
            select(&mut rt, "chief-line-c1/", "Cap", "Cap");
            press_quote(&mut rt);
            assert_eq!(
                rt.state.composer.text,
                "About @tally-lint (report):\n\n> Reviewer flagged one nit (a test name) and it was fixed. No open concerns.\n\nYou wrote:\n\n> Cap retries at five.\n\n",
                "the chief's words aren't left under the lead's heading"
            );
        }

        #[test]
        fn with_the_chief_over_a_sheet_quote_shows_only_beside_it() {
            let mut rt = runtime(Some(Target::Lead("lead-lint".into())));
            settle(&mut rt);
            backslash(&mut rt);
            select(&mut rt, "focus-scroll-lead-lead-lint/", "Reviewer flagged", "Reviewer flagged");
            let button = quote_button(&rt).expect("Quote beside the chief");
            let pane = rt.elements().into_iter().find(|e| e.key.as_deref() == Some("chief-pane")).expect("the chief").rect;
            assert!(button[0] + button[2] <= pane[0], "left of the chief {pane:?}: {button:?}");
            press_quote(&mut rt);
            assert!(rt.state.composer.text.starts_with("About @tally-lint (report):\n\n> Reviewer flagged"));
        }

        #[test]
        fn a_sheet_offer_goes_when_another_row_is_selected() {
            let mut rt = runtime(Some(Target::Lead("lead-lint".into())));
            settle(&mut rt);
            select(&mut rt, "focus-scroll-lead-lead-lint/", "Reviewer flagged", "Reviewer flagged");
            assert!(quote_button(&rt).is_some());
            rt.update(|s: &mut State, _: &mut rune::Tx| s.select(Some(Target::Question(41))));
            settle(&mut rt);
            assert_eq!(rt.state.quote_offer, None);
            assert!(quote_button(&rt).is_none());
        }
    }
}
