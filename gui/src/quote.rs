//! Highlight-to-quote: text selected in one of the chief's replies offers a Quote button over
//! it, which puts the selection in the composer as a `>` blockquote.

use rune::TextEdit;

/// The selected texts as one blockquote: a `>` block per text, a `>` line between them so two
/// paragraphs stay two, and nothing for texts with nothing in them.
pub fn blockquote<'a>(texts: impl IntoIterator<Item = &'a str>) -> String {
    let blocks: Vec<String> = texts
        .into_iter()
        .map(str::trim)
        .filter(|text| !text.is_empty())
        .map(|text| {
            let lines: Vec<String> =
                text.lines().map(str::trim_end).map(|line| if line.is_empty() { ">".to_string() } else { format!("> {line}") }).collect();
            lines.join("\n")
        })
        .collect();
    blocks.join("\n>\n")
}

/// Puts `quote` and a blank line at the start of the caret's line, as a paragraph of its own,
/// with the caret after it.
pub fn insert(edit: &mut TextEdit, quote: &str) {
    let caret = edit.focus.min(edit.text.len());
    let start = edit.text[..caret].rfind('\n').map_or(0, |at| at + 1);
    let before = &edit.text[..start];
    let lead = if before.is_empty() || before.ends_with("\n\n") { "" } else { "\n" };
    let inserted = format!("{lead}{quote}\n\n");
    edit.undo_group(|edit| {
        edit.set_selection(start, start);
        edit.insert(&inserted);
        edit.set_caret(start + inserted.len());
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

        let mut e = edit("> a\n\nmy reply", 13);
        insert(&mut e, "> b");
        assert_eq!((e.text.as_str(), e.focus), ("> a\n\n> b\n\nmy reply", 10));

        let mut e = edit("first line\nsecond", 14);
        insert(&mut e, "> q");
        assert_eq!((e.text.as_str(), e.focus), ("first line\n\n> q\n\nsecond", 17));

        let mut e = edit("draft", 2);
        insert(&mut e, "> q");
        assert_eq!((e.text.as_str(), e.focus), ("> q\n\ndraft", 5));
    }
}
