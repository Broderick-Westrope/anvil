//! Text size and the main pane's column width: the window's page zoom (`Cx::zoom`, as a
//! browser's ⌘= and ⌘-) and a multiplier on the reading columns' measure.

use rune::{Key, KeyEvent};

use crate::app::State;

/// The text sizes ⌘= and ⌘- step through.
pub const ZOOMS: [f32; 8] = [0.8, 0.9, 1.0, 1.1, 1.25, 1.5, 1.75, 2.0];

/// The level `by` steps from `at` in `levels`, held at either end; from a value off the list,
/// the nearest level counts as the start.
fn step<T: Copy + PartialEq>(levels: &[T], at: T, by: isize, distance: impl Fn(T, T) -> f32) -> T {
    let here = (0..levels.len()).min_by(|a, b| distance(levels[*a], at).total_cmp(&distance(levels[*b], at))).unwrap_or_default();
    levels[here.saturating_add_signed(by).min(levels.len() - 1)]
}

impl State {
    /// ⌘= and ⌘+ (⌘⇧=) step the text size up, ⌘- down, ⌘0 resets it; true when `ev` was one.
    pub fn size_key(&mut self, ev: &KeyEvent) -> bool {
        let Key::Command(c) = ev.key else { return false };
        if !ev.mods.cmd || ev.mods.ctrl || ev.mods.alt {
            return false;
        }
        match c {
            '=' | '+' => self.zoom = step(&ZOOMS, self.zoom, 1, |a, b| (a - b).abs()),
            '-' if !ev.mods.shift => self.zoom = step(&ZOOMS, self.zoom, -1, |a, b| (a - b).abs()),
            '0' if !ev.mods.shift => self.zoom = 1.0,
            _ => return false,
        }
        self.actions.say(format!("Text size {}%", percent(self.zoom)), self.clock);
        true
    }
}

fn percent(k: f32) -> i32 {
    (k * 100.0).round() as i32
}

#[cfg(test)]
mod tests {
    use rune::{App, Env, Key, KeyEvent, Mods};

    use crate::app::{State, hooks, spec};

    fn runtime() -> rune::Runtime<State> {
        let mut rt = hooks(App::new(spec())).headless_runtime((1440.0, 900.0), Env::new(true, 2.0));
        rt.window_focus(true);
        rt.frame(0.0);
        rt
    }

    fn cmd(rt: &mut rune::Runtime<State>, c: char, mods: Mods) {
        rt.key(KeyEvent { key: Key::Command(c), mods: Mods { cmd: true, ..mods } });
        rt.frame(1.0 / 60.0);
    }

    #[test]
    fn command_equals_and_minus_step_the_text_size_and_stop_at_the_ends() {
        let mut rt = runtime();
        assert_eq!(rt.state.zoom, 1.0);
        cmd(&mut rt, '=', Mods::default());
        assert_eq!(rt.state.zoom, 1.1);
        cmd(&mut rt, '+', Mods { shift: true, ..Mods::default() });
        assert_eq!(rt.state.zoom, 1.25, "⌘+ (⌘⇧=) steps up too");
        for _ in 0..10 {
            cmd(&mut rt, '=', Mods::default());
        }
        assert_eq!(rt.state.zoom, 2.0);
        for _ in 0..20 {
            cmd(&mut rt, '-', Mods::default());
        }
        assert_eq!(rt.state.zoom, 0.8);
        cmd(&mut rt, '0', Mods::default());
        assert_eq!(rt.state.zoom, 1.0, "⌘0 resets");
    }

    #[test]
    fn the_text_size_keys_work_while_the_composer_has_focus() {
        let mut rt = runtime();
        rt.click("composer-field");
        rt.frame(1.0 / 60.0);
        rt.key(KeyEvent { key: Key::Text("hi".into()), mods: Mods::default() });
        rt.frame(1.0 / 60.0);
        cmd(&mut rt, '=', Mods::default());
        cmd(&mut rt, '=', Mods::default());
        cmd(&mut rt, '-', Mods::default());
        assert_eq!(rt.state.zoom, 1.1);
        cmd(&mut rt, '0', Mods::default());
        assert_eq!(rt.state.zoom, 1.0);
        assert_eq!(rt.state.composer.text, "hi", "the keys type nothing");
        let focused = rt.elements().into_iter().find(|e| e.focused).and_then(|e| e.key);
        assert_eq!(focused.as_deref(), Some("composer-field"), "and keep the field focused");
    }

    #[test]
    fn each_text_size_change_says_the_new_size() {
        let mut rt = runtime();
        let notice = |rt: &rune::Runtime<State>| rt.state.actions.notice().map(|t| t.text());
        cmd(&mut rt, '=', Mods::default());
        cmd(&mut rt, '=', Mods::default());
        assert_eq!(notice(&rt).as_deref(), Some("Text size 125%"));
        cmd(&mut rt, '0', Mods::default());
        assert_eq!(notice(&rt).as_deref(), Some("Text size 100%"));
        cmd(&mut rt, '-', Mods::default());
        assert_eq!(notice(&rt).as_deref(), Some("Text size 90%"));
        assert!(rt.find("toast-notice").is_some());
    }

    fn rect_of(rt: &rune::Runtime<State>, key: &str) -> [f32; 4] {
        rt.elements().into_iter().find(|e| e.key.as_deref() == Some(key)).map(|e| e.rect).unwrap_or_else(|| panic!("no {key}"))
    }

    #[test]
    fn the_text_size_zooms_the_whole_window() {
        let mut rt = runtime();
        let unzoomed = rect_of(&rt, "focus");
        for _ in 0..3 {
            cmd(&mut rt, '=', Mods::default());
        }
        assert_eq!(rt.zoom(), 1.5);
        let zoomed = rect_of(&rt, "focus");
        let right = |r: [f32; 4]| r[0] + r[2];
        assert!((right(unzoomed) - (1440.0 - 8.0)).abs() < 0.5, "{unzoomed:?}");
        assert!((right(zoomed) - (1440.0 / 1.5 - 8.0)).abs() < 0.5, "the pane lays out in 960 view points: {zoomed:?}");
    }
}
