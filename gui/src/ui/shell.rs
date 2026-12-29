//! The shapes several views share: the mock's `.btn` buttons and quiet buttons, its wash
//! cards, small and large, a field's edge, and the raised surfaces (`.modal`, the cost popover, the
//! toast) with the layer that closes them.

use rune::{Color, El, Icon, Tx, col, el, icon, row, text};

use crate::app::State;
use crate::theme::{self, Palette, sans};

#[derive(Clone, Copy, PartialEq, Eq)]
pub(super) enum ButtonLook {
    Plain,
    /// Opens another app: its text lights on hover, never a fill, since the click hands focus
    /// away and the hover outlives the pointer.
    Launch,
    Danger,
    Primary,
}

/// The dock's `.btn`. It sits at the window's foot, so its key shows above it.
pub(super) fn button(key: &str, label: &str, hint: &str, look: ButtonLook, p: &Palette, on: impl Fn(&mut State, &mut Tx) + 'static) -> El {
    let primary = look == ButtonLook::Primary;
    shape(key, label, hint, look, p, on)
        .h(36.0)
        .px(if primary { 18.0 } else { 14.0 })
        .ml(if primary { 4.0 } else { 0.0 })
        .help_above()
        .child(text(label.to_string()).font(sans(13.5, 550.0)).color(ink(look, p)).group_color(lit(look, p)))
}

/// The mock's `.btn.sm`, in a box's foot.
pub(super) fn small_button(
    key: &str,
    label: &str,
    hint: &str,
    look: ButtonLook,
    p: &Palette,
    on: impl Fn(&mut State, &mut Tx) + 'static,
) -> El {
    shape(key, label, hint, look, p, on)
        .h(30.0)
        .px(if look == ButtonLook::Primary { 14.0 } else { 12.0 })
        .child(text(label.to_string()).font(sans(13.0, 550.0)).color(ink(look, p)).group_color(lit(look, p)))
}

fn shape(key: &str, label: &str, hint: &str, look: ButtonLook, p: &Palette, on: impl Fn(&mut State, &mut Tx) + 'static) -> El {
    let (fill, hover) = match look {
        ButtonLook::Primary => (p.ink, p.ink2),
        ButtonLook::Plain => (Color::TRANSPARENT, p.hover),
        ButtonLook::Launch => (Color::TRANSPARENT, Color::TRANSPARENT),
        ButtonLook::Danger => (Color::TRANSPARENT, p.bad.alpha(0.11)),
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

fn ink(look: ButtonLook, p: &Palette) -> Color {
    match look {
        ButtonLook::Primary => p.page,
        ButtonLook::Plain => p.ink,
        ButtonLook::Launch | ButtonLook::Danger => p.ink2,
    }
}

/// A label's ink while its button is hovered.
fn lit(look: ButtonLook, p: &Palette) -> Color {
    match look {
        ButtonLook::Danger => p.bad,
        ButtonLook::Launch => p.ink,
        _ => ink(look, p),
    }
}

/// A quiet button: `content` (a glyph or a few words) in `ink3`, lit to `ink` over the hover
/// fill. Callers size it and say what a press does. Not for one that opens another app, whose
/// hover would outlive the pointer (`ButtonLook::Launch`).
pub(super) fn quiet_button(key: &str, label: &str, content: El, p: &Palette) -> El {
    row()
        .key(key.to_string())
        .label(label.to_string())
        .radius(6.0)
        .hover_fill(p.hover)
        .hover_group()
        .child(content.color(p.ink3).group_color(p.ink))
}

/// A [`quiet_button`] that is only a glyph.
pub(super) fn icon_button(key: &str, label: &str, glyph: &'static Icon, size: f32, p: &Palette) -> El {
    quiet_button(key, label, icon(glyph, size), p)
}

pub(super) fn card(block: El, p: &Palette) -> El {
    block.fill(p.wash).radius(12.0)
}

/// A wash card at 8pt corners, for small surfaces a 12pt [`card`] would look too round on.
pub(super) fn small_card(block: El, p: &Palette) -> El {
    block.radius(8.0).fill(p.wash)
}

/// A text field's edge: the line at rest, heavier in `focus` while the field has focus.
pub(super) fn field_edge(block: El, focused: bool, focus: Color, p: &Palette) -> El {
    if focused { block.border(1.5, focus) } else { block.border(1.0, p.line) }
}

/// The window's room below a modal card or popover, so one that would run past it scrolls instead.
const FOOT: f32 = 24.0;

pub(super) fn popover(key: &str, label: &str, w: f32, (x, y): (f32, f32), height: f32, p: &Palette) -> El {
    raised(col().key(key.to_string()).role("dialog").label(label.to_string()).w(w).max_h(height - y - FOOT).absolute(x, y).fill(p.page))
}

pub(super) fn modal(key: &str, label: &str, w: f32, x: f32, height: f32, p: &Palette) -> El {
    popover(key, label, w, (x, height * 0.12), height, p).radius(16.0)
}

pub(super) fn raised(surface: El) -> El {
    surface.border(1.0, theme::rgb(0xffffff).alpha(0.07)).shadow(16.0, 40.0, theme::rgb(0x000000).alpha(0.55))
}

/// The whole window under an overlay, which `close`s it on a click outside.
pub(super) fn cover(key: &str, close: fn(&mut State)) -> El {
    el().key(key.to_string()).pin(Some(0.0), Some(0.0), Some(0.0), Some(0.0)).on_press(close)
}

pub(super) fn scrim(key: &str, p: &Palette, close: fn(&mut State)) -> El {
    cover(key, close).fill(p.scrim)
}
