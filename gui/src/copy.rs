use rune::{El, PointerPress, PopupItem, PopupMenu, Tx};

use crate::app::State;
use crate::links::{Destination, Linking, follow};
use crate::paths::path_of;

const SHOWN: usize = 60;

#[derive(Clone, Debug, PartialEq)]
pub struct CopyItem {
    pub what: &'static str,
    pub value: String,
}

impl CopyItem {
    pub fn new(what: &'static str, value: impl Into<String>) -> CopyItem {
        CopyItem { what, value: value.into() }
    }
}

pub fn of_link(url: &str, linking: &Linking) -> CopyItem {
    match follow(url, &linking.home_dir) {
        Destination::Copy(id) => CopyItem::new("ticket key", id),
        Destination::Lead(id) => match linking.by_handle.iter().find(|(_, lead)| **lead == id) {
            Some((handle, _)) => CopyItem::new("handle", at_handle(handle)),
            None => CopyItem::new("lead ID", id),
        },
        Destination::Question(id) => CopyItem::new("question ID", format!("q{id}")),
        Destination::File(path) => CopyItem::new("path", path.display().to_string()),
        Destination::Refused => match path_of(url) {
            Some(path) => CopyItem::new("path", path),
            None => CopyItem::new("link", url),
        },
        Destination::Web(_) => CopyItem::new("link", url),
    }
}

pub fn at_handle(handle: &str) -> String {
    format!("@{}", handle.trim_start_matches('@'))
}

impl State {
    pub fn copy(&mut self, value: &str, tx: &mut Tx) {
        let shown = shown(value);
        tx.copy_then(value.to_string(), move |s: &mut State, result, tx: &mut Tx| match result {
            Ok(()) => s.actions.say(format!("Copied {shown}"), tx.clock()),
            Err(why) => s.actions.say(format!("Couldn't copy: {why}"), tx.clock()),
        });
    }
}

fn shown(value: &str) -> String {
    match value.lines().count() {
        0 | 1 if value.chars().count() <= SHOWN => value.to_string(),
        0 | 1 => format!("{}…", value.chars().take(SHOWN - 1).collect::<String>()),
        lines => format!("{lines} lines"),
    }
}

pub fn menu(copies: Vec<CopyItem>, open: Option<String>, at: PointerPress, tx: &mut Tx) {
    tx.popup_menu(items(&copies, open.is_some()), at, move |s: &mut State, picked, tx| match picked {
        Some("open") => {
            if let Some(url) = &open {
                s.follow_link(url, tx);
            }
        }
        Some(at) => {
            if let Some(copy) = at.parse::<usize>().ok().and_then(|at| copies.get(at)) {
                s.copy(&copy.value, tx);
            }
        }
        None => {}
    });
}

fn items(copies: &[CopyItem], open: bool) -> PopupMenu {
    let mut menu = PopupMenu::new();
    if open {
        menu = menu.item(PopupItem::new("open", "Open")).separator();
    }
    for (at, copy) in copies.iter().enumerate() {
        menu = menu.item(PopupItem::new(at.to_string(), format!("Copy {}", copy.what)));
    }
    menu
}

pub fn on_right_click(el: El, copies: Vec<CopyItem>) -> El {
    if copies.is_empty() {
        return el;
    }
    el.on_secondary_press(move |s: &mut State, at: PointerPress, tx: &mut Tx| {
        if !s.take_swallowed() {
            menu(copies.clone(), None, at, tx);
        }
    })
}

#[cfg(test)]
mod tests {
    use super::{CopyItem, items, of_link};
    use crate::links::Linking;

    fn titles(menu: &rune::PopupMenu) -> Vec<&str> {
        menu.entries()
            .iter()
            .filter_map(|entry| match entry {
                rune::PopupEntry::Item(item) => Some(item.title()),
                _ => None,
            })
            .collect()
    }

    #[test]
    fn a_links_menu_opens_it_then_copies_its_exact_value() {
        let linking = Linking::new([("@tally-lint".to_string(), "lead-lint".to_string())], "/home/b".into(), 0);
        let web = of_link("https://github.com/o/r/pull/9", &linking);
        assert_eq!(web, CopyItem::new("link", "https://github.com/o/r/pull/9"));
        assert_eq!(titles(&items(&[web], true)), ["Open", "Copy link"]);
        assert_eq!(of_link("lead:lead-lint", &linking), CopyItem::new("handle", "@tally-lint"));
        assert_eq!(of_link("lead:lead-gone", &linking), CopyItem::new("lead ID", "lead-gone"));
        assert_eq!(of_link("file:///tmp/a%25b.md", &linking), CopyItem::new("path", "/tmp/a%b.md"));
        let ticket = of_link("copy:TLY-1432", &linking);
        assert_eq!(ticket, CopyItem::new("ticket key", "TLY-1432"));
        assert_eq!(titles(&items(&[ticket], false)), ["Copy ticket key"]);
        let ids = [CopyItem::new("handle", "@a"), CopyItem::new("question ID", "q3")];
        assert_eq!(titles(&items(&ids, false)), ["Copy handle", "Copy question ID"]);
    }

    #[test]
    fn a_written_home_link_copies_the_resolved_path() {
        let home = tempfile::tempdir().unwrap();
        std::fs::write(home.path().join("plan.md"), "x").unwrap();
        let linking = Linking::new([], home.path().to_path_buf(), 0);
        let item = of_link("~/plan.md", &linking);
        assert_eq!(item, CopyItem::new("path", home.path().join("plan.md").display().to_string()));
    }
}

#[cfg(test)]
mod headless {
    use std::sync::mpsc;

    use rune::{App, Env, Key, KeyEvent, Mods};

    use crate::app::{State, spec};
    use crate::chat::{ChiefNews, Line, Role};
    use crate::model::Update;

    fn runtime() -> (rune::Runtime<State>, rune::clipboard::MemoryClipboard) {
        let mut rt = crate::app::hooks(App::new(spec())).headless_runtime((1440.0, 900.0), Env::new(true, 2.0));
        let board = rune::clipboard::memory();
        rt.use_clipboard(&board);
        rt.window_focus(true);
        rt.frame(0.0);
        (rt, board)
    }

    fn say(rt: &mut rune::Runtime<State>, id: &str, text: &str) {
        let (tx, inbox) = mpsc::channel();
        rt.state.inbox = Some(inbox);
        let line = Line {
            id: id.into(),
            role: Role::Chief,
            parts: vec![(0, text.into())],
            quote: None,
            at: crate::fixture::NOW,
            pending: false,
            finish: "end_turn".into(),
            files: Vec::new(),
            compacted: None,
        };
        tx.send(Update::Chief { chief: "chief-topics".into(), news: ChiefNews::Line(line) }).unwrap();
        rt.frame(1.0 / 60.0);
        let key = format!("chief-line-{id}");
        rt.update(move |_: &mut State, tx: &mut rune::Tx| tx.scroll_into_view(&key));
        for _ in 0..30 {
            rt.frame(1.0 / 60.0);
        }
    }

    fn rect(rt: &rune::Runtime<State>, path_part: &str, text: &str) -> [f32; 4] {
        rt.elements()
            .into_iter()
            .find(|e| e.path.contains(path_part) && e.text.as_deref().is_some_and(|t| t.contains(text)))
            .unwrap_or_else(|| panic!("no text {text:?} under {path_part}"))
            .rect
    }

    fn cmd(rt: &mut rune::Runtime<State>, key: &str) {
        rt.key(KeyEvent { key: Key::Text(key.into()), mods: Mods { cmd: true, ..Mods::default() } });
        rt.frame(1.0 / 60.0);
    }

    fn drag(rt: &mut rune::Runtime<State>, from: (f32, f32), to: (f32, f32)) {
        rt.pointer_move(from.0, from.1);
        rt.frame(1.0 / 60.0);
        rt.pointer_down(from.0, from.1);
        rt.frame(1.0 / 60.0);
        rt.pointer_move(to.0, to.1);
        rt.frame(1.0 / 60.0);
        rt.pointer_up(to.0, to.1);
        rt.frame(1.0 / 60.0);
    }

    #[test]
    fn a_drag_across_paragraphs_of_a_chief_message_copies_their_plain_text() {
        let (mut rt, board) = runtime();
        say(&mut rt, "c1", "First **bold** paragraph.\n\nSecond paragraph with `code`.");
        let first = rect(&rt, "chief-line-c1/", "First");
        let second = rect(&rt, "chief-line-c1/", "Second");
        drag(&mut rt, (first[0] + 1.0, first[1] + first[3] / 2.0), (second[0] + second[2] - 1.0, second[1] + second[3] / 2.0));
        cmd(&mut rt, "c");
        let copied = board.text().map(|t| t.to_string());
        assert_eq!(copied.as_deref(), Some("First bold paragraph.\n\nSecond paragraph with code."));
    }

    fn right_click(rt: &mut rune::Runtime<State>, key: &str, id: &str) {
        let (x, y) = rt.find(key).unwrap_or_else(|| panic!("no element {key}"));
        rt.pointer_move(x, y);
        rt.frame(1.0 / 60.0);
        rt.secondary_down(x, y);
        rt.secondary_up(x, y);
        rt.frame(1.0 / 60.0);
        rt.resolve_popup(Some(id)).unwrap_or_else(|why| panic!("no menu on {key}: {why:?}"));
        rt.frame(1.0 / 60.0);
    }

    fn copied(board: &rune::clipboard::MemoryClipboard) -> Option<String> {
        board.text().map(|t| t.to_string())
    }

    #[test]
    fn a_links_menu_copies_its_url_a_leads_handle_and_a_files_path() {
        let dir = tempfile::tempdir().unwrap();
        let doc = dir.path().join("plan.md");
        std::fs::write(&doc, "# Plan").unwrap();
        let (mut rt, board) = runtime();
        say(&mut rt, "c2", &format!("See https://github.com/o/r/pull/9, @tally-lint and {}.", doc.display()));

        right_click(&mut rt, "https://github.com/o/r/pull/9", "0");
        assert_eq!(copied(&board).as_deref(), Some("https://github.com/o/r/pull/9"));
        assert_eq!(rt.state.actions.notice().map(|t| t.text()).as_deref(), Some("Copied https://github.com/o/r/pull/9"));

        right_click(&mut rt, "lead:lead-lint", "0");
        assert_eq!(copied(&board).as_deref(), Some("@tally-lint"));

        let file = format!("{}{}", crate::paths::FILE, doc.display());
        right_click(&mut rt, &file, "0");
        assert_eq!(copied(&board).as_deref(), Some(doc.display().to_string().as_str()));

        right_click(&mut rt, "lead:lead-lint", "open");
        assert_eq!(rt.state.selected, Some(crate::model::Target::Lead("lead-lint".into())));
    }

    #[test]
    fn queue_rows_copy_a_handle_and_a_question_id_or_pr_link() {
        let (mut rt, board) = runtime();
        right_click(&mut rt, "row-question-41", "0");
        assert_eq!(copied(&board).as_deref(), Some("@pipeline-retry"));
        right_click(&mut rt, "row-question-41", "1");
        assert_eq!(copied(&board).as_deref(), Some("q41"));
        right_click(&mut rt, "row-lead-lead-lint", "1");
        assert_eq!(copied(&board).as_deref(), Some("https://github.com/example/tally/pull/412"));
        assert_eq!(rt.state.selected, None, "a right-click doesn't open the row");
    }

    #[test]
    fn a_review_cards_pr_and_commits_copy_the_full_link_and_hash() {
        let (mut rt, board) = runtime();
        rt.state.select(Some(crate::model::Target::Lead("lead-lint".into())));
        rt.frame(1.0);
        let group = "change-Users:brodie:wt:tally-lint";
        right_click(&mut rt, &format!("{group}/pr"), "0");
        assert_eq!(copied(&board).as_deref(), Some("https://github.com/example/tally/pull/412"));
        if rt.find(&format!("{group}/commit-0/sha")).is_none() {
            rt.click(&format!("{group}/head"));
            rt.frame(1.0);
        }
        right_click(&mut rt, &format!("{group}/commit-0/sha"), "0");
        assert_eq!(copied(&board).as_deref(), Some("4be1c0d9a2f37e6b8c5d0a1f2e3b4c5d6e7f8091"));
    }

    #[test]
    fn handled_rows_home_lines_and_read_chips_copy_their_values() {
        let (mut rt, board) = runtime();
        rt.update(|s: &mut State, _: &mut rune::Tx| s.toggle_handled());
        rt.frame(1.0);
        rt.update(|_: &mut State, tx: &mut rune::Tx| tx.scroll_into_view("row-handled-31"));
        for _ in 0..30 {
            rt.frame(1.0 / 60.0);
        }
        right_click(&mut rt, "row-handled-31", "1");
        assert_eq!(copied(&board).as_deref(), Some("q31"));
        right_click(&mut rt, "home-lead-muninn", "0");
        assert_eq!(copied(&board).as_deref(), Some("@muninn-sync"));
        rt.update(|s: &mut State, _: &mut rune::Tx| {
            s.model.apply(crate::model::Update::Stream("chief".into(), crate::wire::StreamMsg::Event(crate::fixture::read_report())));
            s.select(Some(crate::model::Target::Lead("lead-lint".into())));
        });
        rt.frame(1.0);
        let mut values = Vec::new();
        for at in 0.. {
            let key = format!("read-{at}");
            if rt.find(&key).is_none() {
                break;
            }
            right_click(&mut rt, &key, "0");
            values.extend(copied(&board));
        }
        assert!(values.iter().any(|v| v == "https://github.com/example/tally/pull/412"), "{values:?}");
        assert!(values.iter().any(|v| v.ends_with("anvil-fixture-read/days/2026-12-21.md")), "{values:?}");
    }

    #[test]
    fn the_copied_toast_shortens_long_and_many_line_values() {
        let (mut rt, _) = runtime();
        let toast = |rt: &mut rune::Runtime<State>, value: String| {
            rt.update(move |s: &mut State, tx: &mut rune::Tx| s.copy(&value, tx));
            rt.frame(1.0 / 60.0);
            rt.frame(1.0 / 60.0);
            rt.state.actions.notice().map(|t| t.text()).unwrap_or_default()
        };
        assert_eq!(toast(&mut rt, "q41".into()), "Copied q41");
        assert_eq!(toast(&mut rt, "a".repeat(80)), format!("Copied {}…", "a".repeat(59)));
        assert_eq!(toast(&mut rt, "one\ntwo\nthree".into()), "Copied 3 lines");
    }

    #[test]
    fn a_path_with_a_ticket_key_in_it_stays_one_link() {
        let dir = tempfile::tempdir().unwrap();
        let doc = dir.path().join("My Docs/TLY-1432 notes.md");
        std::fs::create_dir_all(doc.parent().unwrap()).unwrap();
        std::fs::write(&doc, "x").unwrap();
        let (mut rt, _) = runtime();
        say(&mut rt, "c7", &format!("See {} today.", doc.display()));
        let keys: Vec<String> =
            rt.elements().into_iter().filter(|e| e.role == "link" && e.path.contains("chief-line-c7/")).filter_map(|e| e.key).collect();
        assert_eq!(keys, [format!("{}{}", crate::paths::FILE, doc.display())]);
    }

    #[test]
    fn a_permissions_command_copies_without_its_prompt() {
        let (mut rt, board) = runtime();
        right_click(&mut rt, "row-permission-perm-1", "1");
        assert_eq!(copied(&board).as_deref(), Some("npm run e2e -- --project=staging --repeat-each=5"));
        rt.update(|s: &mut State, _: &mut rune::Tx| s.select(Some(crate::model::Target::Permission("perm-1".into()))));
        rt.frame(1.0);
        let input = rt.elements().into_iter().find(|e| e.key.as_deref() == Some("permission-input")).expect("the command").rect;
        drag(&mut rt, (input[0] + 30.0, input[1] + input[3] / 2.0), (input[0] + 90.0, input[1] + input[3] / 2.0));
        cmd(&mut rt, "a");
        cmd(&mut rt, "c");
        assert_eq!(copied(&board).as_deref(), Some("npm run e2e -- --project=staging --repeat-each=5"));
    }

    #[test]
    fn esc_clears_a_selection_before_it_leaves_the_sheet() {
        let (mut rt, _) = runtime();
        let lint = crate::model::Target::Lead("lead-lint".into());
        rt.state.select(Some(lint.clone()));
        rt.frame(1.0);
        let title = rt.elements().into_iter().find(|e| e.key.as_deref() == Some("focus-title")).expect("a title").rect;
        drag(&mut rt, (title[0] + 1.0, title[1] + title[3] / 2.0), (title[0] + 120.0, title[1] + title[3] / 2.0));
        assert!(rt.selected_text().is_some_and(|t| !t.is_empty()));
        rt.key(KeyEvent { key: Key::Escape, mods: Mods::default() });
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.selected_text().filter(|t| !t.is_empty()), None);
        assert_eq!(rt.state.selected, Some(lint));
        rt.key(KeyEvent { key: Key::Escape, mods: Mods::default() });
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.selected, None);
    }

    #[test]
    fn esc_closes_the_chief_overlay_before_it_drops_a_selection() {
        let (mut rt, _) = runtime();
        let lint = crate::model::Target::Lead("lead-lint".into());
        rt.update(move |s: &mut State, _: &mut rune::Tx| s.select(Some(lint)));
        rt.frame(1.0);
        let title = rt.elements().into_iter().find(|e| e.key.as_deref() == Some("focus-title")).expect("a title").rect;
        drag(&mut rt, (title[0] + 1.0, title[1] + title[3] / 2.0), (title[0] + 120.0, title[1] + title[3] / 2.0));
        rt.update(|s: &mut State, _: &mut rune::Tx| s.set_chief_open(true));
        rt.frame(1.0);
        rt.key(KeyEvent { key: Key::Escape, mods: Mods::default() });
        rt.frame(1.0 / 60.0);
        assert!(!rt.state.chief_open);
        assert!(rt.selected_text().is_some_and(|t| !t.is_empty()), "the selection outlives closing the overlay");
        rt.key(KeyEvent { key: Key::Escape, mods: Mods::default() });
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.selected_text().filter(|t| !t.is_empty()), None);
        assert!(rt.state.selected.is_some());
    }

    #[test]
    fn ticket_keys_in_prose_copy_from_their_menu_and_a_click_leaves_the_clipboard() {
        let (mut rt, board) = runtime();
        say(&mut rt, "c4", "Filed TLY-1432 for it; the next is `TLY-1433`.");
        let (x, y) = rt.find("copy:TLY-1432").expect("the ticket key links");
        rt.pointer_move(x, y);
        rt.frame(1.0 / 60.0);
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(1.0 / 60.0);
        assert_eq!(copied(&board), None, "a click doesn't overwrite the clipboard");
        assert!(rt.take_url_requests().is_empty());
        right_click(&mut rt, "copy:TLY-1432", "0");
        assert_eq!(copied(&board).as_deref(), Some("TLY-1432"));
        board.set_text("");
        rt.update(|_: &mut State, tx: &mut rune::Tx| tx.focus("copy:TLY-1433", true));
        rt.frame(1.0 / 60.0);
        rt.key(KeyEvent { key: Key::Enter, mods: Mods::default() });
        rt.frame(1.0 / 60.0);
        assert_eq!(copied(&board).as_deref(), Some("TLY-1433"), "Return on a focused key copies it");
        right_click(&mut rt, "copy:TLY-1433", "0");
        assert_eq!(copied(&board).as_deref(), Some("TLY-1433"));
    }

    #[test]
    fn a_links_menu_also_copies_a_selection_held_around_it() {
        let (mut rt, board) = runtime();
        say(&mut rt, "c6", "Read https://github.com/o/r/pull/9 today.");
        let line = rect(&rt, "chief-line-c6/", "Read");
        drag(&mut rt, (line[0] + 1.0, line[1] + line[3] / 2.0), (line[0] + line[2] - 1.0, line[1] + line[3] / 2.0));
        right_click(&mut rt, "https://github.com/o/r/pull/9", "1");
        assert_eq!(copied(&board).as_deref(), Some("Read https://github.com/o/r/pull/9 today."));
    }

    #[test]
    fn a_diff_block_has_a_copy_button_too() {
        let (mut rt, board) = runtime();
        say(&mut rt, "c5", "```diff\n-old\n+new\n```\n");
        let button = rt.elements().into_iter().find(|e| e.path.contains("chief-line-c5/") && e.key.as_deref() == Some("copy-diff-0"));
        let button = button.expect("a copy button on the diff");
        let (x, y) = (button.rect[0] + button.rect[2] / 2.0, button.rect[1] + button.rect[3] / 2.0);
        rt.pointer_move(x, y);
        rt.frame(1.0 / 60.0);
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(1.0 / 60.0);
        assert_eq!(copied(&board).as_deref(), Some("-old\n+new\n"), "a copied patch keeps its final newline for git apply");
    }

    #[test]
    fn a_code_block_has_a_copy_button_that_copies_its_source() {
        let (mut rt, board) = runtime();
        say(&mut rt, "c3", "Run this:\n\n```sh\ngo test ./...\ntask install-gui\n```\n");
        let button = rt.elements().into_iter().find(|e| e.path.contains("chief-line-c3/") && e.key.as_deref() == Some("copy-code-0"));
        let button = button.expect("a copy button on the code block");
        let (x, y) = (button.rect[0] + button.rect[2] / 2.0, button.rect[1] + button.rect[3] / 2.0);
        rt.pointer_move(x, y);
        rt.frame(1.0 / 60.0);
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(1.0 / 60.0);
        assert_eq!(copied(&board).as_deref(), Some("go test ./...\ntask install-gui"));
    }
}
