//! Copying from the window: rendered Markdown is selectable text, and IDs and links copy their
//! exact value from a right-click menu.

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
}
