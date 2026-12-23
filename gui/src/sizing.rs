//! Text size and the main pane's column width: the window's page zoom (`Cx::zoom`, as a
//! browser's ⌘= and ⌘-) and a multiplier on the reading columns' measure.

use rune::{Key, KeyEvent};

use crate::app::State;

/// The text sizes ⌘= and ⌘- step through.
pub const ZOOMS: [f32; 8] = [0.8, 0.9, 1.0, 1.1, 1.25, 1.5, 1.75, 2.0];

/// The column widths ⌘⌥= and ⌘⌥- step through, as multiples of each column's measure; `None`
/// fills the main pane.
pub const COLUMNS: [Option<f32>; 7] = [Some(0.85), Some(1.0), Some(1.15), Some(1.3), Some(1.5), Some(1.75), None];

/// The level `by` steps from `at` in `levels`, held at either end; from a value off the list,
/// the nearest level counts as the start.
fn step<T: Copy>(levels: &[T], at: T, by: isize, distance: impl Fn(T, T) -> f32) -> T {
    let here = (0..levels.len()).min_by(|a, b| distance(levels[*a], at).total_cmp(&distance(levels[*b], at))).unwrap_or_default();
    levels[here.saturating_add_signed(by).min(levels.len() - 1)]
}

fn zoom_distance(a: f32, b: f32) -> f32 {
    (a - b).abs()
}

fn column_distance(a: Option<f32>, b: Option<f32>) -> f32 {
    match (a, b) {
        (Some(a), Some(b)) => (a - b).abs(),
        (None, None) => 0.0,
        _ => f32::INFINITY,
    }
}

impl State {
    /// ⌘= and ⌘+ (⌘⇧=) step the text size up, ⌘- down, ⌘0 resets it, and with ⌥ held the same
    /// keys step the column width; true when `ev` was one.
    pub fn size_key(&mut self, ev: &KeyEvent) -> bool {
        let Key::Command(c) = ev.key else { return false };
        if !ev.mods.cmd || ev.mods.ctrl {
            return false;
        }
        let by = match c {
            '=' | '+' => Some(1),
            '-' if !ev.mods.shift => Some(-1),
            '0' if !ev.mods.shift => None,
            _ => return false,
        };
        match (ev.mods.alt, by) {
            (false, Some(by)) => self.step_zoom(by),
            (false, None) => self.reset_zoom(),
            (true, Some(by)) => self.step_column(by),
            (true, None) => self.reset_column(),
        }
        true
    }

    pub fn step_zoom(&mut self, by: isize) {
        self.zoom = step(&ZOOMS, self.zoom, by, zoom_distance);
        self.said_zoom();
    }

    pub fn reset_zoom(&mut self) {
        self.zoom = 1.0;
        self.said_zoom();
    }

    fn said_zoom(&mut self) {
        self.actions.say(format!("Text size {}%", percent(self.zoom)), self.clock);
    }

    pub fn step_column(&mut self, by: isize) {
        self.column = step(&COLUMNS, self.column, by, column_distance);
        self.said_column();
    }

    pub fn reset_column(&mut self) {
        self.column = Some(1.0);
        self.said_column();
    }

    fn said_column(&mut self) {
        let words = match self.column {
            Some(k) => format!("Column width {}%", percent(k)),
            None => "Column full width".to_string(),
        };
        self.actions.say(words, self.clock);
    }
}

fn percent(k: f32) -> i32 {
    (k * 100.0).round() as i32
}

#[cfg(test)]
mod tests {
    use rune::{App, Env, Key, KeyEvent, Mods};

    use crate::app::{State, hooks, spec};
    use crate::theme;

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

    #[test]
    fn command_option_equals_and_minus_step_the_column_width_up_to_full() {
        let mut rt = runtime();
        let alt = Mods { alt: true, ..Mods::default() };
        let notice = |rt: &rune::Runtime<State>| rt.state.actions.notice().map(|t| t.text());
        assert_eq!(rt.state.column, Some(1.0));
        cmd(&mut rt, '=', alt);
        assert_eq!(rt.state.column, Some(1.15));
        assert_eq!(notice(&rt).as_deref(), Some("Column width 115%"));
        assert_eq!(rt.state.zoom, 1.0, "⌘⌥= leaves the text size");
        for _ in 0..10 {
            cmd(&mut rt, '=', alt);
        }
        assert_eq!(rt.state.column, None);
        assert_eq!(notice(&rt).as_deref(), Some("Column full width"));
        cmd(&mut rt, '-', alt);
        assert_eq!(rt.state.column, Some(1.75), "narrower from full");
        for _ in 0..10 {
            cmd(&mut rt, '-', alt);
        }
        assert_eq!(rt.state.column, Some(0.85));
        assert_eq!(notice(&rt).as_deref(), Some("Column width 85%"));
        cmd(&mut rt, '0', alt);
        assert_eq!(rt.state.column, Some(1.0), "⌘⌥0 resets");
        assert_eq!(rt.state.zoom, 1.0);
    }

    #[test]
    fn the_column_width_sets_the_sheet_column_and_its_dock() {
        let alt = Mods { alt: true, ..Mods::default() };
        let mut rt = hooks(App::new(spec())).headless_runtime((1600.0, 900.0), Env::new(true, 2.0));
        rt.window_focus(true);
        rt.state.select(Some(crate::model::Target::Lead("lead-lint".into())));
        rt.frame(0.0);
        cmd(&mut rt, '=', alt);
        cmd(&mut rt, '=', alt);
        let column = rect_of(&rt, "focus-lead");
        assert!((column[2] - theme::SHEET_MEASURE * 1.3).abs() < 0.5, "column is {} wide", column[2]);
        let dock = rect_of(&rt, "dock-close");
        assert!((dock[0] + dock[2] - (column[0] + column[2])).abs() < 0.5, "the dock ends where the column does");
        for _ in 0..3 {
            cmd(&mut rt, '=', alt);
        }
        assert_eq!(rt.state.column, None);
        let pane = rect_of(&rt, "focus");
        let column = rect_of(&rt, "focus-lead");
        assert!((column[2] - (pane[2] - 2.0 * theme::SHEET_GUTTER)).abs() < 1.0, "full: {column:?} fills {pane:?}");
        let dock = rect_of(&rt, "dock-close");
        assert!((dock[0] + dock[2] - (column[0] + column[2])).abs() < 0.5, "the dock ends where the column does");
    }

    #[test]
    fn the_column_width_sets_homes_conversation_and_composer() {
        let alt = Mods { alt: true, ..Mods::default() };
        let mut rt = hooks(App::new(spec())).headless_runtime((1600.0, 900.0), Env::new(true, 2.0));
        rt.window_focus(true);
        rt.frame(0.0);
        let list = rect_of(&rt, "chief-list");
        let composer = rect_of(&rt, "composer-field");
        cmd(&mut rt, '=', alt);
        cmd(&mut rt, '=', alt);
        rt.frame(2.0);
        let wider = rect_of(&rt, "chief-list");
        let pad = list[2] - theme::HOME_MEASURE;
        assert!((wider[2] - pad - theme::HOME_MEASURE * 1.3).abs() < 0.5, "{list:?} to {wider:?}");
        let wider_composer = rect_of(&rt, "composer-field");
        assert!(wider_composer[2] > composer[2] + 100.0, "the composer widens too: {composer:?} to {wider_composer:?}");
        for _ in 0..3 {
            cmd(&mut rt, '=', alt);
        }
        rt.frame(2.0);
        let home = rect_of(&rt, "chief-home");
        let full = rect_of(&rt, "chief-list");
        assert!(full[2] > home[2] - 20.0, "full: {full:?} fills {home:?}");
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
