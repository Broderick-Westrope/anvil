//! The Settings panel (⌘,), after Linear's settings: a left-aligned title, then a row per
//! setting with its label and a muted line on the left and its control on the right, between
//! hairlines.

use rune::{Color, El, ScrollSpec, Tx, col, el, row, text};

use super::fit::prose;
use super::palette::chip;
use super::shell::{modal, scrim};
use crate::app::State;
use crate::palette::Overlay;
use crate::sizing::{self, Column};
use crate::theme::{Palette, sans};

/// The panel over a scrim, its top at 12% of the window as the keys overlay's.
pub fn panel(s: &State, width: f32, height: f32, p: &Palette) -> Option<[El; 2]> {
    if !s.overlays.is_open(Overlay::Settings) {
        return None;
    }
    let w = 520.0f32.min(width * 0.94);
    let head = row()
        .w_full()
        .justify_between()
        .items_center()
        .pb(14.0)
        .child(text("Settings").font(sans(15.0, 600.0).lh(20.0)).color(p.ink))
        .child(chip("settings-close".into(), "esc", p));
    let body = col()
        .key("settings-body")
        .w_full()
        .shrink()
        .min_h(0.0)
        .scroll(ScrollSpec::default())
        .child(hairline(p))
        .child(setting("settings-text-size", "Text size", size_lines(s), size_control(s, p), p))
        .child(hairline(p))
        .child(setting(
            "settings-column",
            "Reading column",
            vec!["Full fills the main pane and shows on wide windows.".into()],
            column_control(s, p),
            p,
        ));
    let card = modal("settings", "Settings", w, (width - w) / 2.0, height, p)
        .modal(true, State::close_settings)
        .on_press(|_: &mut State| {})
        .pt(20.0)
        .px(24.0)
        .pb(10.0)
        .child(head)
        .child(body);
    Some([scrim("settings-scrim", p, State::close_settings), card])
}

fn hairline(p: &Palette) -> El {
    el().w_full().h(1.0).fill(p.line)
}

/// One row: the label and its muted lines on the left, the control on the right.
fn setting(key: &str, label: &str, lines: Vec<String>, control: El, p: &Palette) -> El {
    let mut words = col().grow(1.0).min_w(0.0).gap(2.0).child(text(label.to_string()).font(sans(13.5, 500.0).lh(19.0)).color(p.ink));
    for line in lines {
        words = words.child(prose(text(line).font(sans(12.5, 400.0).lh(17.0)).color(p.ink3)));
    }
    row().key(key.to_string()).w_full().py(14.0).gap(24.0).items_center().child(words).child(control)
}

/// The text size's muted lines: what the keys do, and the size shown when the window caps it.
fn size_lines(s: &State) -> Vec<String> {
    let mut lines = vec!["Every pane, as ⌘= and ⌘- do anywhere.".to_string()];
    let (chosen, shown) = (sizing::percent(s.sizes.zoom()), sizing::percent(s.sizes.shown_zoom()));
    if shown != chosen {
        lines.push(format!("{chosen}% (showing {shown}% at this width)"));
    }
    lines
}

/// Reset, then − / the size / +; each stays in the tab order, disabled where it would do nothing,
/// so focus never jumps and the row never shifts.
fn size_control(s: &State, p: &Palette) -> El {
    let off = s.sizes.zoom() == 1.0;
    let reset = text("Reset").font(sans(12.5, 500.0).lh(17.0)).color(if off { p.ink4 } else { p.ink3 });
    let mut reset = row()
        .key("settings-zoom-reset")
        .label("Reset text size")
        .h(28.0)
        .px(8.0)
        .items_center()
        .radius(7.0)
        .focusable(true)
        .press_on_return()
        .aria_disabled(off)
        .child(if off { reset } else { reset.group_color(p.ink) });
    if !off {
        reset = reset.hover_group().on_press(super::guard(|s: &mut State, _: &mut Tx| s.reset_zoom()));
    }
    let value =
        text(format!("{}%", sizing::percent(s.sizes.zoom()))).key("settings-zoom-value").font(sans(13.0, 500.0).lh(18.0)).color(p.ink);
    row()
        .gap(6.0)
        .items_center()
        .child(reset)
        .child(step("settings-zoom-down", "−", "Decrease text size", s.sizes.zoom() > sizing::ZOOM_MIN, -1, p))
        .child(row().w(48.0).justify_center().child(value))
        .child(step("settings-zoom-up", "+", "Increase text size", s.sizes.zoom() < sizing::ZOOM_MAX, 1, p))
}

fn step(key: &str, glyph: &str, label: &str, enabled: bool, by: isize, p: &Palette) -> El {
    let button = row()
        .key(key.to_string())
        .label(label.to_string())
        .w(28.0)
        .h(28.0)
        .justify_center()
        .items_center()
        .radius(7.0)
        .border(1.0, p.line)
        .focusable(true)
        .press_on_return()
        .aria_disabled(!enabled)
        .child(text(glyph.to_string()).font(sans(15.0, 500.0).lh(18.0)).color(if enabled { p.ink2 } else { p.ink4 }));
    if !enabled {
        return button;
    }
    button.hover_fill(p.hover).on_press(super::guard(move |s: &mut State, _: &mut Tx| s.step_zoom(by)))
}

/// Normal and Full width as one segmented control, the chosen one filled.
fn column_control(s: &State, p: &Palette) -> El {
    let segment = |key: &str, words: &str, column: Column| {
        let on = s.sizes.column() == column;
        row()
            .key(key.to_string())
            .role("radio")
            .label(words.to_string())
            .checked(on)
            .h(24.0)
            .px(10.0)
            .items_center()
            .radius(6.0)
            .fill(if on { p.sel } else { Color::TRANSPARENT })
            .hover_group()
            .focusable(true)
            .press_on_return()
            .child(text(words.to_string()).font(sans(12.5, 500.0).lh(17.0)).color(if on { p.ink } else { p.ink3 }).group_color(p.ink))
            .on_press(super::guard(move |s: &mut State, _: &mut Tx| {
                if s.sizes.column() != column {
                    s.set_column(column);
                }
            }))
    };
    row()
        .key("settings-column-choice")
        .role("radiogroup")
        .label("Reading column")
        .px(2.0)
        .py(2.0)
        .gap(2.0)
        .radius(8.0)
        .border(1.0, p.line)
        .child(segment("settings-column-normal", "Normal", Column::Normal))
        .child(segment("settings-column-full", "Full width", Column::Full))
}
