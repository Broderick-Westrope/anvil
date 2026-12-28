//! The Settings panel (⌘,): the text size and the reading column, over a scrim as the keys
//! overlay is.

use rune::{Key, KeyEvent, Tx};

use crate::app::State;
use crate::palette::Overlay;

impl State {
    /// ⌘, (or the palette's Settings): opens the panel, closing any other overlay, or closes it.
    /// Nothing counts as seen while it is open.
    pub fn toggle_settings(&mut self) {
        if self.overlays.is_open(Overlay::Settings) {
            self.close_settings();
            return;
        }
        self.blur_fields();
        self.overlays.open(Overlay::Settings);
    }

    pub fn close_settings(&mut self) {
        self.overlays.close(Overlay::Settings);
    }

    /// The window's keys while the panel is open: `esc` closes it, `z` takes back a held send,
    /// Tab, Return and Space are left to its controls, and the rest do nothing under it.
    pub fn settings_key(&mut self, ev: &KeyEvent, tx: &mut Tx) -> bool {
        match &ev.key {
            Key::Escape => {
                self.close_settings();
                true
            }
            Key::Text(typed) if typed == "z" && self.actions.held_toast().is_some() => {
                self.undo(tx);
                true
            }
            Key::Tab | Key::Enter => false,
            Key::Text(typed) => typed != " ",
            _ => true,
        }
    }
}

#[cfg(test)]
mod tests {
    use rune::{App, Env, Key, KeyEvent, Mods};

    use crate::app::{State, hooks, spec};
    use crate::model::Target;
    use crate::palette::Overlay;
    use crate::sizing::{self, Column};

    fn runtime(window: (f32, f32)) -> rune::Runtime<State> {
        let mut rt = hooks(App::new(spec())).headless_runtime(window, Env::new(true, 2.0));
        rt.window_focus(true);
        rt.state.select(Some(Target::Lead("lead-lint".into())));
        rt.frame(0.0);
        rt
    }

    fn cmd(rt: &mut rune::Runtime<State>, c: char) {
        rt.key(KeyEvent { key: Key::Command(c), mods: Mods { cmd: true, ..Mods::default() } });
        rt.frame(1.0 / 60.0);
    }

    fn press(rt: &mut rune::Runtime<State>, key: Key) {
        rt.key(KeyEvent { key, mods: Mods::default() });
        rt.frame(1.0 / 60.0);
    }

    fn click(rt: &mut rune::Runtime<State>, key: &str) {
        rt.click(key);
        rt.frame(1.0 / 60.0);
    }

    fn disabled(rt: &rune::Runtime<State>, key: &str) -> bool {
        rt.elements().into_iter().find(|e| e.key.as_deref() == Some(key)).unwrap_or_else(|| panic!("no {key}")).disabled
    }

    fn focused(rt: &rune::Runtime<State>) -> Option<String> {
        rt.elements().into_iter().find(|e| e.focused).and_then(|e| e.key)
    }

    fn texts(rt: &rune::Runtime<State>) -> Vec<String> {
        rt.elements().into_iter().filter(|e| e.path.contains("/settings/")).filter_map(|e| e.text).collect()
    }

    #[test]
    fn command_comma_opens_settings_and_esc_command_comma_or_a_click_outside_closes_it() {
        let mut rt = runtime((1440.0, 900.0));
        cmd(&mut rt, ',');
        assert!(rt.state.overlays.is_open(Overlay::Settings) && rt.find("settings").is_some());
        assert!(rt.state.overlays.any_open(), "nothing is seen under it");
        let texts = texts(&rt);
        for want in ["Settings", "Text size", "Reading column", "Normal", "Full width", "100%"] {
            assert!(texts.iter().any(|t| t == want), "missing {want}: {texts:?}");
        }
        press(&mut rt, Key::Text("y".into()));
        assert!(rt.state.actions.pending().is_empty(), "keys under the panel don't act");
        cmd(&mut rt, ',');
        assert!(!rt.state.overlays.is_open(Overlay::Settings) && rt.find("settings").is_none(), "⌘, again closes it");
        cmd(&mut rt, ',');
        press(&mut rt, Key::Escape);
        assert!(!rt.state.overlays.is_open(Overlay::Settings));
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-lint".into())), "esc only closes it");
        cmd(&mut rt, ',');
        rt.pointer_down(40.0, 860.0);
        rt.pointer_up(40.0, 860.0);
        rt.frame(1.0 / 60.0);
        assert!(!rt.state.overlays.is_open(Overlay::Settings), "a click outside closes it");
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-lint".into())), "and lands on nothing under it");
    }

    #[test]
    fn command_comma_opens_settings_from_a_field_and_over_the_palette() {
        let mut rt = runtime((1440.0, 900.0));
        rt.state.select(None);
        rt.frame(1.0 / 60.0);
        click(&mut rt, "composer-field");
        press(&mut rt, Key::Text("h".into()));
        assert_eq!(rt.state.composer.text, "h");
        cmd(&mut rt, ',');
        assert!(rt.state.overlays.is_open(Overlay::Settings), "from the composer");
        press(&mut rt, Key::Text("i".into()));
        assert_eq!(rt.state.composer.text, "h", "and keys go nowhere behind it");
        cmd(&mut rt, 'k');
        assert!(
            rt.state.overlays.is_open(Overlay::Palette) && !rt.state.overlays.is_open(Overlay::Settings),
            "⌘K swaps it for the palette"
        );
        cmd(&mut rt, ',');
        assert!(rt.state.overlays.is_open(Overlay::Settings) && !rt.state.overlays.is_open(Overlay::Palette), "and ⌘, back");
    }

    #[test]
    fn the_panel_steps_resets_and_shows_the_text_size() {
        let mut rt = runtime((1440.0, 900.0));
        cmd(&mut rt, ',');
        assert!(disabled(&rt, "settings-zoom-reset"), "Reset shows disabled at 100%");
        click(&mut rt, "settings-zoom-up");
        assert_eq!(rt.state.sizes.zoom(), 1.1);
        assert!(texts(&rt).iter().any(|t| t == "110%"));
        assert!(!disabled(&rt, "settings-zoom-reset"));
        click(&mut rt, "settings-zoom-reset");
        assert_eq!(rt.state.sizes.zoom(), 1.0);
        assert!(disabled(&rt, "settings-zoom-reset"), "and is disabled again at 100%");
        click(&mut rt, "settings-zoom-down");
        assert_eq!(rt.state.sizes.zoom(), 0.9);
        cmd(&mut rt, '=');
        cmd(&mut rt, '=');
        assert_eq!(rt.state.sizes.zoom(), 1.1, "⌘= works with it open");
        cmd(&mut rt, '-');
        cmd(&mut rt, '0');
        assert_eq!(rt.state.sizes.zoom(), 1.0, "⌘- and ⌘0 too");
        assert!(rt.state.overlays.is_open(Overlay::Settings), "and leave it open");
    }

    #[test]
    fn the_panel_shows_the_size_a_narrow_window_caps_it_at() {
        let mut rt = runtime((1100.0, 800.0));
        rt.state.sizes.choose_zoom(2.0);
        cmd(&mut rt, ',');
        let texts = texts(&rt);
        assert!(texts.iter().any(|t| t == "200% (showing 172% at this width)"), "{texts:?}");
    }

    #[test]
    fn the_panel_switches_the_reading_column() {
        let mut rt = runtime((2560.0, 1440.0));
        cmd(&mut rt, ',');
        let checked = |rt: &rune::Runtime<State>, label: &str| {
            let tree = rt.accessibility_tree();
            let node = tree.nodes.iter().map(|(_, n)| n).find(|n| n.label() == Some(label));
            node.unwrap_or_else(|| panic!("no {label}")).toggled() == Some(rune::a11y::Toggled::True)
        };
        assert!(checked(&rt, "Normal") && !checked(&rt, "Full width"), "the chosen segment reads checked");
        click(&mut rt, "settings-column-full");
        assert_eq!(rt.state.sizes.column(), Column::Full);
        assert!(!checked(&rt, "Normal") && checked(&rt, "Full width"));
        assert!(rt.state.actions.notice().is_none(), "the panel shows it, so nothing toasts");
        click(&mut rt, "settings-column-normal");
        assert_eq!(rt.state.sizes.column(), Column::Normal);
        assert!(rt.state.overlays.is_open(Overlay::Settings));
    }

    #[test]
    fn the_panels_controls_take_the_keyboard() {
        let mut rt = runtime((1440.0, 900.0));
        cmd(&mut rt, ',');
        let mut seen = Vec::new();
        for _ in 0..6 {
            if let Some(key) = focused(&rt) {
                seen.push(key);
            }
            if focused(&rt).as_deref() == Some("settings-zoom-up") {
                break;
            }
            press(&mut rt, Key::Tab);
        }
        assert_eq!(focused(&rt).as_deref(), Some("settings-zoom-up"), "Tab reaches +: {seen:?}");
        press(&mut rt, Key::Enter);
        assert_eq!(rt.state.sizes.zoom(), 1.1, "Return presses it");
        press(&mut rt, Key::Text(" ".into()));
        assert_eq!(rt.state.sizes.zoom(), 1.25, "and Space");
        for _ in 0..6 {
            if focused(&rt).as_deref() == Some("settings-column-full") {
                break;
            }
            press(&mut rt, Key::Tab);
        }
        press(&mut rt, Key::Enter);
        assert_eq!(rt.state.sizes.column(), Column::Full, "Tab reaches the column");
        assert!(rt.state.overlays.is_open(Overlay::Settings));
    }

    #[test]
    fn the_size_steppers_stay_in_the_tab_order_at_the_ends() {
        let mut rt = runtime((1440.0, 900.0));
        cmd(&mut rt, ',');
        for _ in 0..6 {
            if focused(&rt).as_deref() == Some("settings-zoom-up") {
                break;
            }
            press(&mut rt, Key::Tab);
        }
        for _ in 0..5 {
            press(&mut rt, Key::Enter);
        }
        assert_eq!(rt.state.sizes.zoom(), 2.0);
        assert_eq!(focused(&rt).as_deref(), Some("settings-zoom-up"), "focus stays on +");
        assert!(disabled(&rt, "settings-zoom-up") && !disabled(&rt, "settings-zoom-reset"));
        press(&mut rt, Key::Enter);
        assert_eq!(rt.state.sizes.zoom(), 2.0, "a sixth Return does nothing");
        assert_eq!(focused(&rt).as_deref(), Some("settings-zoom-up"));
        rt.update(|s: &mut State, _: &mut rune::Tx| s.sizes.choose_zoom(sizing::ZOOM_MIN));
        rt.frame(1.0 / 60.0);
        assert!(disabled(&rt, "settings-zoom-down"));
        let down = rt.elements().into_iter().find(|e| e.key.as_deref() == Some("settings-zoom-down")).map(|e| e.focusable);
        assert_eq!(down, Some(true), "− stays in the tab order at the smallest size");
    }

    fn held_answer_under_the_panel() -> rune::Runtime<State> {
        let mut rt = runtime((1440.0, 900.0));
        rt.state.select(Some(Target::Question(41)));
        rt.frame(1.0 / 60.0);
        press(&mut rt, Key::Text("y".into()));
        assert_eq!(rt.state.actions.pending().len(), 1);
        cmd(&mut rt, ',');
        assert!(rt.state.overlays.is_open(Overlay::Settings) && rt.find("toast-undo").is_some());
        rt
    }

    #[test]
    fn z_takes_back_a_held_send_under_the_panel() {
        let mut rt = held_answer_under_the_panel();
        press(&mut rt, Key::Text("z".into()));
        assert!(rt.state.actions.pending().is_empty(), "z undid it");
        assert_eq!(rt.state.selected, Some(Target::Question(41)));
        assert!(rt.state.overlays.is_open(Overlay::Settings), "and left the panel open");
        rt.frame(6.0);
        assert!(rt.state.actions.captured().is_empty());
        press(&mut rt, Key::Text("z".into()));
        assert_ne!(rt.state.actions.notice().map(|t| t.text()).as_deref(), Some("Nothing to undo"), "with nothing held, z does nothing");
    }

    #[test]
    fn the_toasts_undo_works_over_the_panel() {
        let mut rt = held_answer_under_the_panel();
        click(&mut rt, "toast-undo");
        assert!(rt.state.actions.pending().is_empty(), "Undo undid it");
        assert_eq!(rt.state.selected, Some(Target::Question(41)));
        assert!(rt.state.overlays.is_open(Overlay::Settings), "and left the panel open");
        rt.frame(6.0);
        assert!(rt.state.actions.captured().is_empty());
    }

    #[test]
    fn the_palette_opens_settings() {
        let mut rt = runtime((1440.0, 900.0));
        let entries: Vec<(String, String)> = rt.state.palette_entries(">settings").into_iter().map(|e| (e.title, e.hint)).collect();
        assert_eq!(entries, [("Settings".to_string(), "⌘,".to_string())]);
        rt.update(|s: &mut State, tx: &mut rune::Tx| s.run_command(crate::palette::Command::Settings, tx));
        rt.frame(1.0 / 60.0);
        assert!(rt.state.overlays.is_open(Overlay::Settings) && rt.find("settings").is_some());
    }
}
