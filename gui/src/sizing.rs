//! Text size and the main pane's column width: the window's page zoom (`Cx::zoom`, as a
//! browser's ⌘= and ⌘-) and whether the reading columns keep their measure or fill the pane.

use std::cell::Cell;

use rune::{Key, KeyEvent, Tx};

use crate::app::State;
use crate::palette::Overlay;

pub const ZOOMS: [f32; 8] = [0.8, 0.9, 1.0, 1.1, 1.25, 1.5, 1.75, 2.0];
pub const ZOOM_MIN: f32 = ZOOMS[0];
pub const ZOOM_MAX: f32 = ZOOMS[ZOOMS.len() - 1];

/// The narrowest view the window lays out in, in view points: the narrowest the overflow tests
/// hold at (1280 window points at 2x). A narrower window zooms less than the chosen size.
pub const VIEW_MIN: f32 = 640.0;

/// The zoom the window lays out at: the `chosen` one, less where a `window_width` window would
/// leave the view narrower than `VIEW_MIN`, though never below 1 for that.
pub fn effective_zoom(chosen: f32, window_width: f32) -> f32 {
    chosen.min((window_width / VIEW_MIN).max(1.0))
}

/// The reading columns' width (a sheet and its dock, home's conversation and composer).
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub enum Column {
    /// The mock's measure, centred in the main pane.
    #[default]
    Normal,
    /// The whole main pane, less its gutters.
    Full,
}

/// The text size and column Brodie chose, which the live app saves on each change, and the zoom
/// and window width the view last laid out at.
#[derive(Debug)]
pub struct Sizes {
    zoom: f32,
    column: Column,
    /// The zoom the view last laid out at ([`effective_zoom`]), which Rune doesn't hand back:
    /// chrome that keeps its window size divides by it, and the view's width times it is the
    /// window's.
    view_zoom: Cell<f32>,
    /// The window's width in window points at the last layout; unbounded until the first.
    window_width: Cell<f32>,
    /// Where a change is saved, one pref at a time: only [`Sizes::saved`], which only
    /// `State::launch` reads, sets it (to the prefs), and every scene starts from a fixture, so
    /// a headless scene never writes prefs, even with a data dir.
    save_to: Option<fn(&'static str, String)>,
}

impl Default for Sizes {
    fn default() -> Sizes {
        Sizes { zoom: 1.0, column: Column::Normal, view_zoom: Cell::new(1.0), window_width: Cell::new(f32::INFINITY), save_to: None }
    }
}

impl Sizes {
    /// The sizes the live app saved, the zoom snapped to its nearest level (the defaults when
    /// nothing readable was saved), saving each change.
    pub fn saved() -> Sizes {
        Sizes::from_prefs(&rune::prefs::Prefs::open(crate::unread::APP_ID))
    }

    fn from_prefs(prefs: &rune::prefs::Prefs) -> Sizes {
        let (zoom, column) = read(prefs);
        Sizes { zoom, column, save_to: Some(crate::unread::write_pref), ..Sizes::default() }
    }

    /// The text size Brodie chose, which prefs, toasts and the palette go by; the view may show
    /// less ([`Sizes::shown_zoom`]).
    pub fn zoom(&self) -> f32 {
        self.zoom
    }

    pub fn column(&self) -> Column {
        self.column
    }

    /// Sets the chosen text size, saving it in the live app. Quiet: `State::step_zoom` and
    /// `reset_zoom` toast.
    pub fn choose_zoom(&mut self, zoom: f32) {
        self.zoom = zoom;
        self.save();
    }

    /// Sets the chosen column, saving it in the live app. Quiet: `State::set_column` toasts.
    pub fn choose_column(&mut self, column: Column) {
        self.column = column;
        self.save();
    }

    /// The zoom the view last laid out at.
    pub fn view_zoom(&self) -> f32 {
        self.view_zoom.get()
    }

    /// The window's width in window points at the last layout.
    pub fn window_width(&self) -> f32 {
        self.window_width.get()
    }

    /// Records the zoom the view lays out at and the window's width, from the view, which can
    /// only read `State`.
    pub fn laid_out_at(&self, zoom: f32, window_width: f32) {
        self.view_zoom.set(zoom);
        self.window_width.set(window_width);
    }

    /// The size the window shows: the chosen one, less where the window is too narrow for it.
    pub fn shown_zoom(&self) -> f32 {
        effective_zoom(self.zoom, self.window_width())
    }

    fn save(&self) {
        let Some(write) = self.save_to else { return };
        for (key, raw) in pref_values(self.zoom, self.column) {
            write(key, raw);
        }
    }
}

/// A zoom as a whole percentage.
pub fn percent(zoom: f32) -> i32 {
    (zoom * 100.0).round() as i32
}

fn step(at: f32, by: isize) -> f32 {
    let here = (0..ZOOMS.len()).min_by(|a, b| (ZOOMS[*a] - at).abs().total_cmp(&(ZOOMS[*b] - at).abs())).unwrap_or_default();
    ZOOMS[here.saturating_add_signed(by).min(ZOOMS.len() - 1)]
}

impl State {
    /// ⌘= and ⌘+ (⌘⇧=) step the text size up, ⌘- down, ⌘0 resets it; true when `ev` was one,
    /// and a repeat of one is taken without changing anything. ⌘⌥= and ⌘⌥- are left to macOS's
    /// Accessibility Zoom, and ⌘[ ⌘] left free, since the GUI has no back or forward.
    pub fn size_key(&mut self, ev: &KeyEvent, tx: &Tx) -> bool {
        let Key::Command(c) = ev.key else { return false };
        if !ev.mods.cmd || ev.mods.ctrl || ev.mods.alt {
            return false;
        }
        let change: fn(&mut State) = match c {
            '=' | '+' => |s| s.step_zoom(1),
            '-' if !ev.mods.shift => |s| s.step_zoom(-1),
            '0' if !ev.mods.shift => State::reset_zoom,
            _ => return false,
        };
        if !tx.key_repeat() {
            change(self);
        }
        true
    }

    pub fn step_zoom(&mut self, by: isize) {
        self.sizes.choose_zoom(step(self.sizes.zoom(), by));
        self.zoom_changed();
    }

    pub fn reset_zoom(&mut self) {
        self.sizes.choose_zoom(1.0);
        self.zoom_changed();
    }

    /// Toasts the new size, and the size shown when the window caps it, unless the Settings
    /// panel is open to show it.
    fn zoom_changed(&mut self) {
        if self.overlays.is_open(Overlay::Settings) {
            return;
        }
        let (chosen, shown) = (percent(self.sizes.zoom()), percent(self.sizes.shown_zoom()));
        let words = if shown == chosen { format!("Text size {chosen}%") } else { format!("Text size {chosen}% (showing {shown}%)") };
        self.actions.say(words, self.clock);
    }

    /// Switches the column and toasts it, unless the Settings panel is open to show it.
    pub fn set_column(&mut self, column: Column) {
        self.sizes.choose_column(column);
        if self.overlays.is_open(Overlay::Settings) {
            return;
        }
        let words = match column {
            Column::Normal => "Normal column",
            Column::Full => "Full-width column",
        };
        self.actions.say(words, self.clock);
    }
}

const ZOOM_KEY: &str = "text_zoom";
const COLUMN_KEY: &str = "column_width";
const FULL: &str = "full";
const NORMAL: &str = "normal";

fn read(prefs: &rune::prefs::Prefs) -> (f32, Column) {
    let zoom = prefs.get::<String>(ZOOM_KEY).and_then(|raw| raw.parse::<f32>().ok()).filter(|k| k.is_finite());
    let column = match prefs.get::<String>(COLUMN_KEY) {
        Some(raw) if raw == FULL => Column::Full,
        _ => Column::Normal,
    };
    (zoom.map_or(1.0, |k| step(k, 0)), column)
}

fn pref_values(zoom: f32, column: Column) -> [(&'static str, String); 2] {
    let column = match column {
        Column::Normal => NORMAL,
        Column::Full => FULL,
    };
    [(ZOOM_KEY, zoom.to_string()), (COLUMN_KEY, column.to_string())]
}

#[cfg(test)]
mod tests {
    use rune::prefs::Prefs;
    use rune::{App, Env, Key, KeyEvent, Mods};

    use super::Column;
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
        assert_eq!(rt.state.sizes.zoom(), 1.0);
        cmd(&mut rt, '=', Mods::default());
        assert_eq!(rt.state.sizes.zoom(), 1.1);
        cmd(&mut rt, '+', Mods { shift: true, ..Mods::default() });
        assert_eq!(rt.state.sizes.zoom(), 1.25, "⌘+ (⌘⇧=) steps up too");
        for _ in 0..10 {
            cmd(&mut rt, '=', Mods::default());
        }
        assert_eq!(rt.state.sizes.zoom(), super::ZOOM_MAX);
        for _ in 0..20 {
            cmd(&mut rt, '-', Mods::default());
        }
        assert_eq!(rt.state.sizes.zoom(), super::ZOOM_MIN);
        cmd(&mut rt, '0', Mods::default());
        assert_eq!(rt.state.sizes.zoom(), 1.0, "⌘0 resets");
    }

    #[test]
    fn a_held_size_key_changes_the_size_once() {
        let mut rt = runtime();
        let cmd = |c: char| KeyEvent { key: Key::Command(c), mods: Mods { cmd: true, ..Mods::default() } };
        for (c, want) in [('=', 1.1), ('-', 1.0)] {
            rt.key(cmd(c));
            rt.frame(1.0 / 60.0);
            for _ in 0..3 {
                rt.repeat_key(cmd(c));
                rt.frame(1.0 / 60.0);
            }
            assert_eq!(rt.state.sizes.zoom(), want, "⌘{c} held");
        }
        rt.key(cmd('='));
        rt.frame(1.0 / 60.0);
        rt.key(cmd('0'));
        rt.frame(1.0 / 60.0);
        rt.update(|s: &mut State, _: &mut rune::Tx| s.sizes.choose_zoom(1.5));
        rt.repeat_key(cmd('0'));
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.sizes.zoom(), 1.5, "a repeated ⌘0 changes nothing");
        rt.click("composer-field");
        rt.frame(1.0 / 60.0);
        rt.repeat_key(cmd('='));
        rt.frame(1.0 / 60.0);
        assert_eq!((rt.state.sizes.zoom(), rt.state.composer.text.as_str()), (1.5, ""), "a repeat is consumed, not typed");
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
        assert_eq!(rt.state.sizes.zoom(), 1.1);
        cmd(&mut rt, '0', Mods::default());
        assert_eq!(rt.state.sizes.zoom(), 1.0);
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
    fn a_capped_size_says_the_size_shown_and_the_settings_panel_says_it_instead() {
        let mut rt = hooks(App::new(spec())).headless_runtime((1100.0, 800.0), Env::new(true, 2.0));
        rt.window_focus(true);
        rt.update(|s: &mut State, _: &mut rune::Tx| s.sizes.choose_zoom(1.75));
        rt.frame(0.0);
        let notice = |rt: &rune::Runtime<State>| rt.state.actions.notice().map(|t| t.text());
        cmd(&mut rt, '=', Mods::default());
        assert_eq!(notice(&rt).as_deref(), Some("Text size 200% (showing 172%)"));
        cmd(&mut rt, '0', Mods::default());
        assert_eq!(notice(&rt).as_deref(), Some("Text size 100%"));
        rt.frame(10.0);
        assert_eq!(notice(&rt), None);
        cmd(&mut rt, ',', Mods::default());
        cmd(&mut rt, '=', Mods::default());
        cmd(&mut rt, '-', Mods::default());
        cmd(&mut rt, '0', Mods::default());
        rt.click("settings-zoom-up");
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.sizes.zoom(), 1.1);
        assert_eq!(notice(&rt), None, "no toast while the panel shows the size");
    }

    #[test]
    fn command_brackets_and_option_keys_leave_the_sizes_alone() {
        let mut rt = runtime();
        let alt = Mods { alt: true, ..Mods::default() };
        for (c, mods) in [(']', Mods::default()), ('[', Mods::default()), ('=', alt), ('-', alt), (']', alt)] {
            cmd(&mut rt, c, mods);
            assert_eq!((rt.state.sizes.column(), rt.state.sizes.zoom()), (Column::Normal, 1.0), "⌘{c} with {mods:?}");
            assert!(rt.state.actions.notice().is_none(), "⌘{c} with {mods:?} says nothing");
        }
    }

    #[test]
    fn at_one_and_a_half_times_a_full_column_fills_the_pane_and_a_normal_one_keeps_its_measure_where_it_fits() {
        let mut rt = sheet_at((2560.0, 1440.0), 1.5, false);
        let column = rect_of(&rt, "focus-lead");
        assert!((column[2] - theme::SHEET_MEASURE).abs() < 0.5, "normal: column is {} wide", column[2]);
        let dock = rect_of(&rt, "dock-close");
        assert!((dock[0] + dock[2] - (column[0] + column[2])).abs() < 0.5, "the dock ends where the column does");
        set_column(&mut rt, Column::Full);
        let pane = rect_of(&rt, "focus");
        let column = rect_of(&rt, "focus-lead");
        let gutter = theme::SHEET_GUTTER / 1.5;
        assert!((column[2] - (pane[2] - 2.0 * gutter - theme::SIDE_EXTRA)).abs() < 0.5, "full: {column:?} fills {pane:?} beside Touched");
        assert!(column[2] > theme::SHEET_MEASURE + 300.0, "full: {column:?}");
        let dock = rect_of(&rt, "dock-close");
        assert!((dock[0] + dock[2] - (column[0] + column[2])).abs() < 0.5, "the dock ends where the column does");
        set_column(&mut rt, Column::Normal);
        assert!((rect_of(&rt, "focus-lead")[2] - theme::SHEET_MEASURE).abs() < 0.5, "back to normal");
        let rt = sheet_at((1440.0, 900.0), 1.5, false);
        let (pane, column) = (rect_of(&rt, "focus"), rect_of(&rt, "focus-lead"));
        let want = pane[2] - 2.0 * gutter;
        assert!((column[2] - want).abs() < 0.5, "normal in a narrow pane: {} view points in {pane:?}, want {want}", column[2]);
    }

    #[test]
    fn a_full_column_widens_homes_conversation_and_composer() {
        let mut rt = hooks(App::new(spec())).headless_runtime((1600.0, 900.0), Env::new(true, 2.0));
        rt.window_focus(true);
        rt.frame(0.0);
        let list = rect_of(&rt, "chief-list");
        let composer = rect_of(&rt, "composer-field");
        set_column(&mut rt, Column::Full);
        rt.frame(2.0);
        let home = rect_of(&rt, "chief-home");
        let full = rect_of(&rt, "chief-list");
        assert!(full[2] > list[2] + 100.0 && full[2] > home[2] - 20.0, "full: {list:?} to {full:?} fills {home:?}");
        let wider_composer = rect_of(&rt, "composer-field");
        assert!(wider_composer[2] > composer[2] + 100.0, "the composer widens too: {composer:?} to {wider_composer:?}");
    }

    #[test]
    fn homes_gutters_keep_their_window_size_under_zoom_down_to_the_compactions_hang() {
        let hang = 18.0;
        for (zoom, want) in [(1.0, 24.0), (1.25, 24.0 / 1.25), (1.5, hang), (2.0, hang)] {
            let mut rt = hooks(App::new(spec())).headless_runtime((1600.0, 900.0), Env::new(true, 2.0));
            rt.window_focus(true);
            rt.update(|s: &mut State, _: &mut rune::Tx| {
                s.sizes.choose_zoom(zoom);
                s.sizes.choose_column(Column::Full);
            });
            rt.frame(0.0);
            rt.frame(2.0);
            let home = rect_of(&rt, "chief-home");
            let text = rect_of(&rt, "chief-list")[0] + hang - home[0];
            let composer = rect_of(&rt, "composer")[0] - home[0];
            assert!((text - want).abs() < 0.01, "the conversation's gutter is {text} view points at {zoom}x, want {want}");
            assert!((composer - want).abs() < 0.01, "the composer's gutter is {composer} view points at {zoom}x, want {want}");
        }
    }

    #[test]
    fn saved_sizes_read_back_as_they_were_written() {
        for zoom in super::ZOOMS {
            for column in [Column::Normal, Column::Full] {
                let mut prefs = Prefs::memory();
                for (key, raw) in super::pref_values(zoom, column) {
                    prefs.set(key, &raw).unwrap();
                }
                assert_eq!(super::read(&prefs), (zoom, column));
            }
        }
        assert_eq!(super::pref_values(1.0, Column::Normal)[1].1, "normal");
        assert_eq!(super::pref_values(1.0, Column::Full)[1].1, "full");
    }

    #[test]
    fn saved_sizes_off_the_levels_snap_to_the_nearest_and_garbage_columns_read_as_normal() {
        assert_eq!(super::read(&Prefs::memory()), (1.0, Column::Normal), "nothing saved");
        let mut prefs = Prefs::memory();
        prefs.set(super::ZOOM_KEY, "1.3").unwrap();
        prefs.set(super::COLUMN_KEY, "full").unwrap();
        assert_eq!(super::read(&prefs), (1.25, Column::Full));
        prefs.set(super::ZOOM_KEY, "big").unwrap();
        prefs.set(super::COLUMN_KEY, "NaN").unwrap();
        assert_eq!(super::read(&prefs), (1.0, Column::Normal));
    }

    thread_local! {
        static WRITTEN: std::cell::RefCell<Vec<(&'static str, String)>> = const { std::cell::RefCell::new(Vec::new()) };
    }

    fn record(key: &'static str, raw: String) {
        WRITTEN.with(|written| written.borrow_mut().push((key, raw)));
    }

    fn written() -> Vec<(&'static str, String)> {
        WRITTEN.with(|written| written.take())
    }

    #[test]
    fn the_fixture_starts_at_the_default_sizes_with_nowhere_to_save_and_the_live_app_saves() {
        let s = State::fixture();
        assert_eq!((s.sizes.zoom(), s.sizes.column()), (1.0, Column::Normal));
        assert!(s.sizes.save_to.is_none(), "a fixture writes no prefs");
        assert!(super::Sizes::from_prefs(&Prefs::memory()).save_to.is_some(), "the sizes the live app read save their changes");
    }

    #[test]
    fn every_size_change_saves_both_sizes_in_the_live_app() {
        let mut s = State::fixture();
        s.sizes.save_to = Some(record);
        type Change = (fn(&mut State), [(&'static str, &'static str); 2]);
        let changes: [Change; 4] = [
            (|s| s.step_zoom(1), [("text_zoom", "1.1"), ("column_width", "normal")]),
            (|s| s.set_column(Column::Full), [("text_zoom", "1.1"), ("column_width", "full")]),
            (State::reset_zoom, [("text_zoom", "1"), ("column_width", "full")]),
            (|s| s.sizes.choose_zoom(1.5), [("text_zoom", "1.5"), ("column_width", "full")]),
        ];
        for (change, want) in changes {
            change(&mut s);
            let want: Vec<(&str, String)> = want.iter().map(|(key, raw)| (*key, raw.to_string())).collect();
            assert_eq!(written(), want);
        }
    }

    #[test]
    fn no_scene_saves_a_size_change_even_with_a_data_dir() {
        let (_, empty) = *spec().scenes.iter().find(|(name, _)| *name == "empty").expect("an empty scene");
        let mut s = State::fixture();
        empty(&mut s);
        assert!(s.data_dir.is_some(), "the empty scene has a data dir");
        for (name, setup) in spec().scenes {
            let mut s = State::fixture();
            s.sizes.save_to = Some(record);
            setup(&mut s);
            s.step_zoom(1);
            s.set_column(Column::Full);
            assert!(written().is_empty(), "the {name} scene writes no prefs");
        }
    }

    fn set_column(rt: &mut rune::Runtime<State>, column: Column) {
        rt.update(move |s: &mut State, _: &mut rune::Tx| s.set_column(column));
        rt.frame(1.0 / 60.0);
    }

    fn rect_of(rt: &rune::Runtime<State>, key: &str) -> [f32; 4] {
        rt.elements().into_iter().find(|e| e.key.as_deref() == Some(key)).map(|e| e.rect).unwrap_or_else(|| panic!("no {key}"))
    }

    fn sheet_at(size: (f32, f32), zoom: f32, chief: bool) -> rune::Runtime<State> {
        let mut rt = hooks(App::new(spec())).headless_runtime(size, Env::new(true, 2.0));
        rt.window_focus(true);
        rt.update(|s: &mut State, _: &mut rune::Tx| {
            s.select(Some(crate::model::Target::Lead("lead-lint".into())));
            s.sizes.choose_zoom(zoom);
            s.chief_open = chief;
        });
        rt.frame(0.0);
        rt.frame(5.0);
        rt
    }

    #[test]
    fn the_text_size_zooms_the_whole_window_but_only_down_to_a_640_point_view() {
        for (window, chosen, want) in [
            (1440.0, 1.5, 1.5),
            (1100.0, 2.0, 1100.0 / 640.0),
            (1100.0, 1.5, 1.5),
            (1280.0, 2.0, 2.0),
            (1440.0, 2.0, 2.0),
            (600.0, 1.5, 1.0),
            (600.0, 0.8, 0.8),
        ] {
            let mut rt = hooks(App::new(spec())).headless_runtime((window, 800.0), Env::new(true, 2.0));
            rt.window_focus(true);
            rt.update(|s: &mut State, _: &mut rune::Tx| s.sizes.choose_zoom(chosen));
            rt.frame(0.0);
            assert_eq!(rt.zoom(), want, "a {window}pt window at {chosen}x");
            assert_eq!(rt.state.sizes.zoom(), chosen, "the chosen size stays");
            let pane = rect_of(&rt, "focus");
            let right = window / want - theme::PANE_INSET;
            assert!((pane[0] + pane[2] - right).abs() < 0.5, "the pane lays out in {} view points: {pane:?}", window / want);
        }
    }

    #[test]
    fn the_window_width_worked_back_from_a_capped_zoom_gives_that_zoom_again() {
        for tenth in 6400..=12800 {
            let window = tenth as f32 / 10.0;
            let zoom = super::effective_zoom(2.0, window);
            let again = super::effective_zoom(2.0, window / zoom * zoom);
            assert_eq!(again, zoom, "a {window}pt window");
        }
    }

    #[test]
    fn the_queue_rail_and_gutters_keep_their_window_size_under_zoom() {
        let close = |a: f32, b: f32| (a - b).abs() < 0.5;
        for zoom in [1.0, 1.1, 1.25] {
            let rt = sheet_at((1440.0, 900.0), zoom, true);
            let window = |key: &str| rect_of(&rt, key)[2] * zoom;
            let queue = 316.0f32.max(theme::QUEUE_MIN * zoom);
            assert!(close(window("queue"), queue), "queue {} window points at {zoom}x, want {queue}", window("queue"));
            assert!(close(window("chief-rail"), theme::RAIL_WIDTH), "rail {} at {zoom}x", window("chief-rail"));
        }
        for zoom in [1.0, 1.1] {
            let rt = sheet_at((1100.0, 900.0), zoom, false);
            let gutter = (rect_of(&rt, "focus-lead")[0] - rect_of(&rt, "focus")[0]) * zoom;
            assert!(close(gutter, theme::SHEET_GUTTER), "gutter {gutter} at {zoom}x, where the column fills the pane");
        }
        let rt = sheet_at((2560.0, 1440.0), 0.8, true);
        assert!(close(rect_of(&rt, "queue")[2] * 0.8, 336.0), "zoomed out, the queue keeps its window size too");
    }

    #[test]
    fn under_large_text_the_queue_stops_at_its_floor() {
        for zoom in [1.5, 1.75, 2.0] {
            let rt = sheet_at((1440.0, 900.0), zoom, true);
            let queue = rect_of(&rt, "queue")[2];
            assert!((queue - theme::QUEUE_MIN).abs() < 0.01, "queue {queue} at {zoom}x");
        }
    }

    #[test]
    fn the_chiefs_overlay_reads_as_main_set_it_for_the_view_width() {
        for (window, zoom, want) in [
            (1440.0, 1.0, 380.0),
            (1440.0, 1.25, 340.0),
            (1440.0, 1.5, 340.0),
            (1440.0, 2.0, 340.0),
            (2560.0, 1.0, 420.0),
            (2560.0, 1.25, 420.0),
            (2560.0, 1.5, 380.0),
            (2560.0, 2.0, 340.0),
        ] {
            let rt = sheet_at((window, 900.0), zoom, true);
            let chief = rect_of(&rt, "chief-pane")[2];
            assert!((chief - want).abs() < 0.01, "chief {chief} view points in a {window}pt window at {zoom}x, want {want}");
        }
    }

    #[test]
    fn at_twice_the_text_size_the_docks_buttons_stay_inside_the_column() {
        let rt = sheet_at((1440.0, 900.0), 2.0, false);
        let column = rect_of(&rt, "focus-lead");
        for key in ["dock-request", "dock-revu", "dock-close"] {
            let button = rect_of(&rt, key);
            assert!(
                button[0] >= column[0] - 0.5 && button[0] + button[2] <= column[0] + column[2] + 0.5,
                "{key} {button:?} leaves {column:?}"
            );
        }
        let close = rect_of(&rt, "dock-close");
        assert!((close[0] + close[2] - (column[0] + column[2])).abs() < 0.5, "the primary still ends where the column does");
    }

    #[test]
    fn under_large_text_every_scenes_dock_stays_inside_its_gutters() {
        let mut outside = Vec::new();
        for (window, zoom) in [(1440.0, 1.75), (1440.0, 2.0), (1280.0, 2.0), (1200.0, 2.0), (1100.0, 2.0)] {
            for (name, setup) in spec().scenes {
                let mut rt = hooks(App::new(spec())).headless_runtime((window, 800.0), Env::new(true, 2.0));
                rt.update(|s: &mut State, _: &mut rune::Tx| {
                    setup(s);
                    s.sizes.choose_zoom(zoom);
                });
                rt.window_focus(true);
                rt.frame(0.0);
                rt.frame(5.0);
                let elements = rt.elements();
                let Some(dock) = elements.iter().find(|e| e.key.as_deref() == Some("dock")).map(|e| e.rect) else { continue };
                let gutter = theme::sheet_gutter(super::effective_zoom(zoom, window));
                let (left, right) = (dock[0] + gutter - 0.5, dock[0] + dock[2] - gutter + 0.5);
                for e in &elements {
                    let key = e.key.as_deref().unwrap_or_default();
                    if key.starts_with("dock-") && (e.rect[0] < left || e.rect[0] + e.rect[2] > right) {
                        outside.push(format!("{name} at {window} x{zoom}: {key} {:?}", e.rect));
                    }
                }
            }
        }
        assert!(outside.is_empty(), "{outside:#?}");
    }

    #[test]
    fn under_large_text_the_asks_cue_wraps_rather_than_cuts() {
        let (_, setup) = *spec().scenes.iter().find(|(name, _)| *name == "ask").expect("an ask scene");
        for window in [1100.0, 1280.0, 1440.0] {
            let mut rt = hooks(App::new(spec())).headless_runtime((window, 800.0), Env::new(true, 2.0));
            rt.window_focus(true);
            rt.update(|s: &mut State, _: &mut rune::Tx| {
                setup(s);
                s.sizes.choose_zoom(2.0);
            });
            rt.frame(0.0);
            rt.frame(5.0);
            let elements = rt.elements();
            let cue = elements.iter().find(|e| e.key.as_deref() == Some("dock-cue")).expect("the cue");
            assert!(!cue.text_cut, "the cue {:?} is cut at {window}pt", cue.text);
        }
    }

    fn held_answer_and_notice(size: (f32, f32), zoom: f32, chief: bool, notice: &'static str) -> rune::Runtime<State> {
        let (_, setup) = *spec().scenes.iter().find(|(name, _)| *name == "answer-held").expect("an answer-held scene");
        let mut rt = hooks(App::new(spec())).headless_runtime(size, Env::new(true, 2.0));
        rt.window_focus(true);
        rt.update(|s: &mut State, _: &mut rune::Tx| {
            setup(s);
            s.sizes.choose_zoom(zoom);
            s.chief_open = chief;
            s.actions.say(notice, s.clock);
        });
        rt.frame(0.0);
        rt.frame(1.0);
        rt
    }

    #[test]
    fn under_large_text_the_toasts_stay_inside_the_pane() {
        let long = "Copied https://github.com/broderick-westrope/anvil/pull/1234#discussion_r1234567890";
        for (window, notice) in [1100.0, 1200.0, 1280.0].into_iter().flat_map(|w| [(w, "Text size 200% (showing 172%)"), (w, long)]) {
            let rt = held_answer_and_notice((window, 800.0), 2.0, false, notice);
            let pane = rect_of(&rt, "focus");
            for key in ["toast", "toast-undo", "toast-notice"] {
                let r = rect_of(&rt, key);
                assert!(r[0] >= pane[0] - 0.5 && r[0] + r[2] <= pane[0] + pane[2] + 0.5, "{key} {r:?} leaves {pane:?} at {window}pt");
            }
            let elements = rt.elements();
            for card in ["toast", "toast-notice"] {
                let texts: Vec<_> = elements.iter().filter(|e| e.path.contains(&format!("/{card}/")) && e.text_size.is_some()).collect();
                assert!(!texts.is_empty(), "the {card} has its text");
                for e in texts {
                    assert!(!e.text_cut, "the {card}'s {:?} is cut at {window}pt", e.text);
                }
            }
        }
    }

    #[test]
    fn over_a_sheet_the_toast_stands_in_the_chiefs_overlay() {
        let mut rt = held_answer_and_notice((1440.0, 900.0), 1.0, true, "Text size 100%");
        let (undo, chief) = (rect_of(&rt, "toast-undo"), rect_of(&rt, "chief-pane"));
        assert!(undo[0] > chief[0] && undo[0] + undo[2] < chief[0] + chief[2], "Undo {undo:?} stands in the chief {chief:?}");
        let (x, y) = (undo[0] + undo[2] / 2.0, undo[1] + undo[3] / 2.0);
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(1.1);
        assert!(rt.state.actions.held_toast().is_none(), "Undo takes the press");
    }

    #[test]
    fn in_a_short_window_a_tall_chief_draft_never_pushes_undo_out() {
        let mut rt = hooks(App::new(spec())).headless_runtime((1280.0, 600.0), Env::new(true, 2.0));
        rt.window_focus(true);
        let (_, setup) = *spec().scenes.iter().find(|(name, _)| *name == "answer-held").expect("an answer-held scene");
        rt.update(|s: &mut State, _: &mut rune::Tx| {
            setup(s);
            s.sizes.choose_zoom(2.0);
            s.chief_open = true;
            s.composer = rune::TextEdit::new("one\ntwo\nthree\nfour\nfive\nsix\nseven\neight");
            s.actions.say("Text size 200% (showing 172%)", s.clock);
        });
        rt.frame(0.0);
        rt.frame(1.0);
        let undo = rect_of(&rt, "toast-undo");
        assert!(undo[1] > 0.0, "Undo {undo:?} stays in the window");
        let (x, y) = (undo[0] + undo[2] / 2.0, undo[1] + undo[3] / 2.0);
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(1.1);
        assert!(rt.state.actions.held_toast().is_none(), "Undo takes the press");
    }

    #[test]
    fn at_every_text_size_the_keys_the_palette_and_settings_fit_the_window() {
        let mut outside = Vec::new();
        for zoom in super::ZOOMS {
            for size in [(1440.0, 900.0), (1280.0, 800.0)] {
                for card in ["keys", "palette", "settings"] {
                    let mut rt = hooks(App::new(spec())).headless_runtime(size, Env::new(true, 2.0));
                    rt.window_focus(true);
                    rt.update(|s: &mut State, _: &mut rune::Tx| {
                        s.select(Some(crate::model::Target::Lead("lead-lint".into())));
                        s.sizes.choose_zoom(zoom);
                        if card == "keys" {
                            s.open_keys();
                        } else if card == "settings" {
                            s.toggle_settings();
                        } else {
                            s.toggle_palette();
                            s.overlays.palette.query = rune::TextEdit::new(">");
                        }
                    });
                    rt.frame(0.0);
                    rt.frame(1.0);
                    let r = rect_of(&rt, card);
                    let bottom = size.1 / zoom;
                    if r[1] + r[3] > bottom + 0.5 {
                        outside.push(format!("{card} in {size:?} at {zoom}x ends at {}, the window at {bottom}", r[1] + r[3]));
                    }
                    let foot = match card {
                        "palette" => "palette-foot",
                        _ => &format!("{card}-body"),
                    };
                    let f = rect_of(&rt, foot);
                    if f[1] + f[3] > r[1] + r[3] + 0.5 {
                        outside.push(format!("{foot} in {size:?} at {zoom}x ends at {}, its card at {}", f[1] + f[3], r[1] + r[3]));
                    }
                }
            }
        }
        assert!(outside.is_empty(), "{outside:#?}");
    }

    #[test]
    fn at_twice_the_text_size_a_long_cost_popover_stops_at_the_windows_foot_and_scrolls() {
        use crate::api::{ChiefUsage, LeadUsage, UsageSummary};
        let (_, setup) = *spec().scenes.iter().find(|(name, _)| *name == "cost").expect("a cost scene");
        let mut rt = hooks(App::new(spec())).headless_runtime((1280.0, 800.0), Env::new(true, 2.0));
        rt.window_focus(true);
        rt.update(|s: &mut State, _: &mut rune::Tx| {
            setup(s);
            let leads = (0..30)
                .map(|i| LeadUsage { session_id: format!("lead-{i}"), cost: 1.0, handle: format!("lead-{i}"), label: "A lead".into() })
                .collect();
            let chief = ChiefUsage { chief_session_id: "chief-topics".into(), cost: 30.0, own_cost: 0.0, leads };
            s.model.apply(crate::model::Update::Usage(UsageSummary { from: 0, to: 0, chiefs: vec![chief] }));
            s.sizes.choose_zoom(2.0);
        });
        rt.frame(0.0);
        rt.frame(1.0);
        let (card, list) = (rect_of(&rt, "cost-popover"), rect_of(&rt, "cost-list"));
        let foot = 800.0 / rt.zoom();
        assert!(card[1] + card[3] <= foot + 0.5, "the popover {card:?} runs past the window's foot at {foot}");
        assert!(list[1] + list[3] <= card[1] + card[3] + 0.5, "the list {list:?} runs past its card {card:?}");
        assert!(list[3] > 40.0, "the list keeps some rows: {list:?}");
    }

    #[test]
    fn the_titlebar_band_zooms_with_the_top_bar_so_the_traffic_lights_stay_centred() {
        for zoom in [0.8, 1.0, 1.5, 2.0] {
            let rt = sheet_at((1440.0, 900.0), zoom, false);
            let bar = rect_of(&rt, "topbar");
            assert!((bar[3] - theme::TOP_BAR).abs() < 0.01, "the bar is {} view points tall at {zoom}x", bar[3]);
            assert_eq!(rt.titlebar_set().height, Some(theme::TOP_BAR * zoom), "the band is the bar's window height at {zoom}x");
        }
    }
}
