//! The shapes several views share: the mock's `.btn` buttons, its wash cards, and the raised
//! surfaces (`.modal`, the cost popover, the toast) with the layer that closes them.

use rune::{Color, El, Tx, col, el, row, text};

use crate::app::State;
use crate::theme::{self, Palette, sans};

#[derive(Clone, Copy, PartialEq, Eq)]
pub(super) enum Look {
    Plain,
    /// Opens another app: its text lights on hover, never a fill, since the click hands focus
    /// away and the hover outlives the pointer.
    Launch,
    Danger,
    Primary,
}

/// The dock's `.btn`. It sits at the window's foot, so its key shows above it.
pub(super) fn button(key: &str, label: &str, hint: &str, look: Look, p: &Palette, on: impl Fn(&mut State, &mut Tx) + 'static) -> El {
    let primary = look == Look::Primary;
    shape(key, label, hint, look, p, on)
        .h(36.0)
        .px(if primary { 18.0 } else { 14.0 })
        .ml(if primary { 4.0 } else { 0.0 })
        .help_above()
        .child(text(label.to_string()).font(sans(13.5, 550.0)).color(ink(look, p)).group_color(lit(look, p)))
}

/// The mock's `.btn.sm`, in a box's foot.
pub(super) fn small_button(key: &str, label: &str, hint: &str, look: Look, p: &Palette, on: impl Fn(&mut State, &mut Tx) + 'static) -> El {
    shape(key, label, hint, look, p, on)
        .h(30.0)
        .px(if look == Look::Primary { 14.0 } else { 12.0 })
        .child(text(label.to_string()).font(sans(13.0, 550.0)).color(ink(look, p)).group_color(lit(look, p)))
}

/// What every `.btn` shares: its fill and hover by `look`, and its key `hint` on hover, as the
/// mock's `.k` tooltip does.
fn shape(key: &str, label: &str, hint: &str, look: Look, p: &Palette, on: impl Fn(&mut State, &mut Tx) + 'static) -> El {
    let (fill, hover) = match look {
        Look::Primary => (p.ink, p.ink2),
        Look::Plain => (Color::TRANSPARENT, p.hover),
        Look::Launch => (Color::TRANSPARENT, Color::TRANSPARENT),
        Look::Danger => (Color::TRANSPARENT, p.bad.alpha(0.11)),
    };
    row()
        .key(key.to_string())
        .label(label.to_string())
        .items_center()
        .radius(8.0)
        .fill(fill)
        .hover_fill(hover)
        .hover_group()
        .help("Key")
        .help_keys([hint.to_string()])
        .on_press(super::guard(on))
}

fn ink(look: Look, p: &Palette) -> Color {
    match look {
        Look::Primary => p.page,
        Look::Plain => p.ink,
        Look::Launch | Look::Danger => p.ink2,
    }
}

/// A label's ink while its button is hovered.
fn lit(look: Look, p: &Palette) -> Color {
    match look {
        Look::Danger => p.bad,
        Look::Launch => p.ink,
        _ => ink(look, p),
    }
}

/// The mock's wash card: a block on the wash colour with 12pt corners.
pub(super) fn card(block: El, p: &Palette) -> El {
    block.fill(p.wash).radius(12.0)
}

/// The window's room below a modal card or popover, so one that would run past it scrolls instead.
const FOOT: f32 = 24.0;

/// A dialog on the page colour with its light edge and deep shadow, at `x`, `y`, and no taller
/// than the window's `height` leaves it.
pub(super) fn popover(key: &str, label: &str, w: f32, (x, y): (f32, f32), height: f32, p: &Palette) -> El {
    raised(col().key(key.to_string()).role("dialog").label(label.to_string()).w(w).max_h(height - y - FOOT).absolute(x, y).fill(p.page))
}

/// The mock's `.modal`: a [`popover`] with its top at 12% of the window's `height`.
pub(super) fn modal(key: &str, label: &str, w: f32, x: f32, height: f32, p: &Palette) -> El {
    popover(key, label, w, (x, height * 0.12), height, p).radius(16.0)
}

/// A floating surface's light edge and deep shadow.
pub(super) fn raised(surface: El) -> El {
    surface.border(1.0, theme::rgb(0xffffff).alpha(0.07)).shadow(16.0, 40.0, theme::rgb(0x000000).alpha(0.55))
}

/// The whole window under an overlay, which `close`s it on a click outside.
pub(super) fn cover(key: &str, close: fn(&mut State)) -> El {
    el().key(key.to_string()).pin(Some(0.0), Some(0.0), Some(0.0), Some(0.0)).on_press(close)
}

/// A [`cover`] that dims what's under it.
pub(super) fn scrim(key: &str, p: &Palette, close: fn(&mut State)) -> El {
    cover(key, close).fill(p.scrim)
}
