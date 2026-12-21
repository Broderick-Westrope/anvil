//! Highlight-to-quote: text selected in one of the chief's replies offers a Quote button over
//! it, which puts the selection in the composer as a `>` blockquote.

use rune::{SelectionChange, TextEdit, Tx};

use crate::app::State;

/// What Quote would insert, and the reply (`Line::id`) it was selected in.
#[derive(Clone, Debug, PartialEq)]
pub struct Offer {
    pub line: String,
    pub text: String,
}

impl State {
    /// The selection changed inside the chief's reply `line`: once it settles it's offered, a
    /// new drag hides the offer, and clearing it (or moving it out of the reply) drops it.
    pub fn selection_in(&mut self, line: &str, change: &SelectionChange) {
        let Some(selection) = change.selection() else {
            if self.quote_offer.as_ref().is_some_and(|offer| offer.line == line) {
                self.quote_offer = None;
            }
            return;
        };
        if change.dragging() {
            self.quote_offer = None;
            return;
        }
        let text = blockquote(selection.texts().iter().filter(|t| t.is_selected()).map(|t| t.text()));
        self.quote_offer = (!text.is_empty()).then(|| Offer { line: line.to_string(), text });
    }

    /// Quote: the offered selection goes into the composer, which takes focus, and the selection
    /// clears.
    pub fn quote_selection(&mut self, tx: &mut Tx) {
        let Some(offer) = self.quote_offer.take() else { return };
        insert(&mut self.composer, &offer.text);
        self.composer.focused = true;
        tx.clear_text_selection();
    }
}

/// The selected texts as one blockquote: a `>` block per text, a `>` line between them so two
/// paragraphs stay two, and nothing for texts with nothing in them. The texts are as drawn, so
/// they're escaped to read back the same.
pub fn blockquote<'a>(texts: impl IntoIterator<Item = &'a str>) -> String {
    let blocks: Vec<String> = texts
        .into_iter()
        .map(str::trim)
        .filter(|text| !text.is_empty())
        .map(|text| {
            let lines: Vec<String> = text
                .lines()
                .map(str::trim_end)
                .map(|line| if line.is_empty() { ">".to_string() } else { format!("> {}", escape(line)) })
                .collect();
            lines.join("\n")
        })
        .collect();
    blocks.join("\n>\n")
}

/// `line` with what Markdown would read as markup backslash-escaped: inline markers anywhere,
/// and a heading, list or ordered-list marker at its start.
fn escape(line: &str) -> String {
    let indent = line.len() - line.trim_start().len();
    let digits = line[indent..].bytes().take_while(u8::is_ascii_digit).count();
    let marker = match &line.as_bytes()[indent..] {
        [b'#' | b'-' | b'+', ..] => Some(indent),
        rest if digits > 0 && matches!(rest.get(digits), Some(b'.' | b')')) => Some(indent + digits),
        _ => None,
    };
    let mut out = String::with_capacity(line.len() + 8);
    for (at, c) in line.char_indices() {
        if Some(at) == marker || matches!(c, '\\' | '`' | '*' | '_' | '[' | ']' | '<' | '>' | '~') {
            out.push('\\');
        }
        out.push(c);
    }
    out
}

/// Puts `quote` in `edit` as a paragraph of its own, with the caret on the line after the blank
/// line that follows it: after the caret's line when the caret ends a line with text on it (so a
/// reply typed under one quote stays under it), else at the start of the caret's line.
pub fn insert(edit: &mut TextEdit, quote: &str) {
    let caret = edit.focus.min(edit.text.len());
    let line_start = edit.text[..caret].rfind('\n').map_or(0, |at| at + 1);
    let after = &edit.text[caret..];
    let ends_line = after.is_empty() || after.starts_with('\n');
    let at = if ends_line && !edit.text[line_start..caret].trim().is_empty() { caret } else { line_start };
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

#[cfg(test)]
mod tests {
    use rune::TextEdit;

    use super::*;

    #[test]
    fn each_text_is_its_own_block_and_lines_inside_one_keep_their_marker() {
        assert_eq!(blockquote(["Only this."]), "> Only this.");
        assert_eq!(blockquote(["First.", "Second,\nwith a break."]), "> First.\n>\n> Second,\n> with a break.");
        assert_eq!(blockquote([" padded \n", "", "  "]), "> padded");
        assert_eq!(blockquote(["a\n\nb"]), "> a\n>\n> b");
        assert_eq!(blockquote(["", " "]), "");
    }

    #[test]
    fn drawn_text_is_escaped_so_the_quote_reads_as_it_was_drawn() {
        assert_eq!(
            blockquote(["Run gui/**/*.rs on Vec<String> and <details> now."]),
            r"> Run gui/\*\*/\*.rs on Vec\<String\> and \<details\> now."
        );
        assert_eq!(blockquote([r"a \ b `c` _d_ [e] ~f~"]), r"> a \\ b \`c\` \_d\_ \[e\] \~f\~");
        assert_eq!(
            blockquote(["1986. A year.\n# Not a heading\n- not a list\n+ nor this\n12) fine\nmid 3. line"]),
            "> 1986\\. A year.\n> \\# Not a heading\n> \\- not a list\n> \\+ nor this\n> 12\\) fine\n> mid 3. line"
        );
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

    mod headless {
        use std::sync::mpsc;

        use rune::{App, Env, Key, KeyEvent, Mods};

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

        /// Drags from the start of the text holding `from` to the end of the one holding `to`,
        /// both under `path_part`.
        fn select(rt: &mut rune::Runtime<State>, path_part: &str, from: &str, to: &str) {
            let (a, b) = (rect(rt, path_part, from), rect(rt, path_part, to));
            let (start, end) = ((a[0] + 1.0, a[1] + a[3] / 2.0), (b[0] + b[2] - 1.0, b[1] + b[3] / 2.0));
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
        fn quotes_from_two_messages_are_two_blockquotes_and_the_chip_stays_its_own_line() {
            let mut rt = runtime(Some(Target::Question(41)));
            rt.update(|s: &mut State, _: &mut rune::Tx| s.discuss());
            tick(&mut rt);
            say(&mut rt, "c1", Role::Chief, "Cap retries at five.");
            say(&mut rt, "c2", Role::Chief, "Or time-box the loop.");
            select(&mut rt, "chief-line-c1/", "Cap", "Cap");
            press_quote(&mut rt);
            select(&mut rt, "chief-line-c2/", "Or time", "Or time");
            press_quote(&mut rt);
            assert_eq!(rt.state.composer.text, "> Cap retries at five.\n\n> Or time-box the loop.\n\n");
            rt.update(|s: &mut State, _: &mut rune::Tx| s.composer.insert("Five."));
            rt.update(|s: &mut State, tx: &mut rune::Tx| s.send_chief(tx));
            tick(&mut rt);
            let sent = rt.state.actions.reads().iter().find(|c| c.method == "turn.submit").map(|c| c.params["prompt"].clone());
            assert_eq!(
                sent.and_then(|p| p.as_str().map(str::to_string)).as_deref(),
                Some(
                    "About @pipeline-retry (question): Cap retries at 5, or time-box the retry loop to 10 minutes?\n\n> Cap retries at five.\n\n> Or time-box the loop.\n\nFive."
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
        fn an_offer_from_a_closed_overlay_never_shows_over_a_sheet_selection() {
            let mut rt = runtime(Some(Target::Question(41)));
            backslash(&mut rt);
            say(&mut rt, "c1", Role::Chief, "Cap retries at five.");
            select(&mut rt, "chief-line-c1/", "Cap", "Cap");
            assert!(quote_button(&rt).is_some());
            backslash(&mut rt);
            assert!(!rt.state.chief_open);
            select(&mut rt, "focus-title", "Cap retries", "Cap retries");
            assert!(rt.selected_text().is_some(), "the sheet's title is selected");
            backslash(&mut rt);
            assert!(rt.state.chief_open);
            assert!(quote_button(&rt).is_none(), "no Quote over the sheet's selection");
            assert_eq!(rt.state.quote_offer, None, "the offer went with the overlay");
            assert_eq!(rt.state.composer.text, "");
        }

        #[test]
        fn a_selection_outside_the_chiefs_replies_offers_no_quote() {
            let mut rt = runtime(None);
            say(&mut rt, "y1", Role::You, "My own words here.");
            select(&mut rt, "chief-line-y1/", "My own", "My own");
            assert!(rt.selected_text().is_some_and(|t| t.contains("My own")));
            assert!(quote_button(&rt).is_none(), "Brodie's own prompt");

            let mut rt = runtime(Some(Target::Question(41)));
            select(&mut rt, "focus-title", "Cap retries", "Cap retries");
            assert!(rt.selected_text().is_some(), "the sheet's title is selected");
            assert!(quote_button(&rt).is_none(), "a sheet");
        }
    }
}
