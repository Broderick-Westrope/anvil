//! The top bar's search button, the ⌘K palette and the keys overlay, as the mock's `.srch`,
//! `openPalette` (`.modal`, `.pal-in`, `.pal-l`, `.pi`, `.pal-f`) and `openHelp` (`.help`, `.hk`).

use rune::{Color, El, Icon, Span, Tx, col, el, icon, rich, row, text, text_input};

use super::fit::{clipped, prose};
use crate::app::State;
use crate::decide::KEYMAP;
use crate::palette::{Entry, Glyph, mode_word};
use crate::theme::{self, Palette, sans, serif};

/// The search button left of cost today: the search glyph and, with room, its `⌘K`.
pub fn search(hint: bool, p: &Palette) -> El {
    let button = row()
        .key("search")
        .label("Search or run a command")
        .help("Search leads or run a command (⌘K)")
        .h(30.0)
        .px(8.0)
        .gap(6.0)
        .items_center()
        .radius(8.0)
        .hover_group()
        .hover_fill(p.sel)
        .child(icon(&theme::SEARCH, 16.0).key("search/glyph").color(p.ink3).group_color(p.ink2))
        .on_press(super::guard(|s: &mut State, _: &mut Tx| s.toggle_palette()));
    if !hint {
        return button;
    }
    button.child(text("⌘K").key("search/keys").font(sans(11.5, 500.0).lh(18.0)).color(p.ink3).group_color(p.ink2).px(4.0))
}

/// The window's room below a modal card or popover, so one that would run past it scrolls instead.
pub(super) const MODAL_FOOT: f32 = 24.0;

/// The mock's `.modal`: a card on the page colour with its light edge and deep shadow, its top at
/// 12% of the window's `height` and no taller than the window leaves it.
pub(super) fn modal(key: &str, label: &str, w: f32, x: f32, height: f32, p: &Palette) -> El {
    let y = height * 0.12;
    col()
        .key(key.to_string())
        .role("dialog")
        .label(label.to_string())
        .w(w)
        .max_h(height - y - MODAL_FOOT)
        .absolute(x, y)
        .fill(p.page)
        .radius(16.0)
        .border(1.0, theme::rgb(0xffffff).alpha(0.07))
        .shadow(16.0, 40.0, theme::rgb(0x000000).alpha(0.55))
}

pub(super) fn scrim(key: &str, p: &Palette, close: fn(&mut State)) -> El {
    el().key(key.to_string()).pin(Some(0.0), Some(0.0), Some(0.0), Some(0.0)).fill(p.scrim).on_press(close)
}

fn glyph(glyph: Glyph, p: &Palette) -> &'static Icon {
    match glyph {
        Glyph::Row(kind, look) => super::kind_glyph(kind, look, p).0,
        Glyph::Steer => &theme::STEER,
        Glyph::Command => &theme::ARROW,
    }
}

/// One `.pi`: glyph, title with the handle bold, subtitle and key hint; the highlighted one on
/// the selection wash.
fn entry(index: usize, e: &Entry, on: bool, p: &Palette) -> El {
    let key = format!("palette-item-{index}");
    let part = |name: &str| format!("{key}/{name}");
    let line = format!("{}{}", e.title, e.handle);
    let handle = Span::new(e.title.len(), line.len()).weight(600.0).color(p.ink);
    let ink = if on { p.ink } else { p.ink2 };
    row()
        .key(key.clone())
        .label(line.clone())
        .w_full()
        .px(12.0)
        .py(9.0)
        .gap(12.0)
        .items_center()
        .radius(8.0)
        .fill(if on { p.sel } else { Color::TRANSPARENT })
        .hover_fill(if on { p.sel } else { p.hover })
        .child(row().key(part("glyph")).w(16.0).child(icon(glyph(e.glyph, p), 16.0).color(p.ink3)))
        .child(clipped(rich(line, vec![handle]).key(part("title")).font(sans(13.5, 400.0).lh(19.5)).color(ink)))
        .child(text(e.subtitle.clone()).key(part("subtitle")).font(sans(12.5, 400.0)).color(p.ink3).truncate().max_w(320.0))
        .child(text(e.hint.clone()).key(part("hint")).font(sans(12.5, 400.0)).color(p.ink3))
        .on_press(super::guard(move |s: &mut State, tx: &mut Tx| s.palette_pick(index, tx)))
}

/// The palette over a scrim, its top at 12% of the window as the mock's `#overlay`.
pub fn overlay(s: &State, width: f32, height: f32, p: &Palette) -> Option<[El; 2]> {
    if !s.palette.open {
        return None;
    }
    let w = 640.0f32.min(width * 0.92);
    let (entries, sel) = s.palette_now();
    let lead = match mode_word(&s.palette.query.text) {
        Some(word) => row().key("palette-mode/word").child(text(word).font(sans(13.0, 500.0)).color(p.ink3)),
        None => row().key("palette-mode/search").child(icon(&theme::SEARCH, 16.0).color(p.ink3)),
    };
    let field = text_input(&s.palette.query, serif(18.0, 400.0).lh(24.0))
        .key("palette-field")
        .label("Command palette")
        .placeholder("Search leads and commands…".to_string(), p.ink3)
        .placeholder_font(serif(18.0, 400.0).lh(24.0).italic())
        .color(p.ink)
        .caret_color(p.ink)
        .grow(1.0)
        .min_w(0.0)
        .on_edit(|s: &mut State| &mut s.palette.query)
        .on_input_key(|s: &mut State, ev, tx: &mut Tx| s.palette_key(ev, tx));
    let input = row().key("palette-in").w_full().h(56.0).px(20.0).gap(12.0).items_center().child(lead).child(field);
    let mut list =
        col().key("palette-list").w_full().max_h(340.0).shrink().min_h(0.0).scroll(rune::ScrollSpec::default()).pt(4.0).px(8.0).pb(8.0);
    if entries.is_empty() {
        list = list.child(
            row()
                .key("palette-empty")
                .w_full()
                .px(24.0)
                .py(24.0)
                .justify_center()
                .child(text("No match").font(sans(13.5, 400.0)).color(p.ink3)),
        );
    }
    for (index, e) in entries.iter().enumerate() {
        list = list.child(entry(index, e, index == sel, p));
    }
    let hint = |key: &str, lead: &str, rest: &str| {
        let line = format!("{lead}{rest}");
        rich(line, vec![Span::new(0, lead.len()).weight(600.0).color(p.ink2)]).key(key.to_string()).font(sans(12.0, 400.0)).color(p.ink3)
    };
    let foot = row()
        .key("palette-foot")
        .w_full()
        .h(40.0)
        .px(20.0)
        .gap(20.0)
        .items_center()
        .child(hint("palette-foot/commands", ">", " commands"))
        .child(hint("palette-foot/steer", "@h", " steer a lead"))
        .child(el().grow(1.0))
        .child(hint("palette-foot/run", "↵", " run"));
    let card = modal("palette", "Command palette", w, (width - w) / 2.0, height, p)
        .on_press(|s: &mut State| s.palette.query.focused = true)
        .instant_changes()
        .child(input)
        .child(list.instant_changes())
        .child(foot);
    Some([scrim("palette-scrim", p, State::close_palette), card])
}

/// The mock's `.k`: a key on a faint chip.
pub(super) fn chip(key: String, label: &str, p: &Palette) -> El {
    row()
        .key(key)
        .h(18.0)
        .px(6.0)
        .min_w(18.0)
        .justify_center()
        .items_center()
        .radius(5.0)
        .fill(p.hover)
        .child(text(label.to_string()).font(sans(11.5, 500.0).lh(18.0)).color(p.ink2))
}

fn key_group(title: &str, keys: &[(&str, &str)], p: &Palette) -> El {
    let mut group = col()
        .key(format!("keys-group-{title}"))
        .grow(1.0)
        .w(0.0)
        .child(text(title.to_string()).font(sans(13.0, 600.0).lh(16.0)).color(p.ink2).mb(12.0));
    for (k, what) in keys {
        group = group.child(
            row()
                .key(format!("keys-{k}"))
                .w_full()
                .gap(12.0)
                .py(4.0)
                .items_center()
                .child(row().w(96.0).child(chip(format!("keys-{k}/key"), k, p)))
                .child(prose(text(what.to_string()).font(sans(13.5, 400.0).lh(18.25)).color(p.ink2)).grow(1.0)),
        );
    }
    group
}

/// The keys overlay (`?`): every key the window acts on, in the mock's two columns.
pub fn keys(s: &State, width: f32, height: f32, p: &Palette) -> Option<[El; 2]> {
    if !s.keys_open {
        return None;
    }
    let w = 680.0f32.min(width * 0.94);
    let head = row()
        .w_full()
        .justify_between()
        .items_center()
        .mb(24.0)
        .child(text("Keys").font(serif(24.0, 450.0).lh(24.0)).color(p.ink))
        .child(chip("keys-close".into(), "esc", p));
    let mut body = col().w_full().gap(32.0);
    for pair in KEYMAP.chunks(2) {
        let mut line = row().w_full().gap(40.0).items_start();
        for (title, keys) in pair {
            line = line.child(key_group(title, keys, p));
        }
        body = body.child(line);
    }
    let card = modal("keys", "Keys", w, (width - w) / 2.0, height, p)
        .on_press(|_: &mut State| {})
        .pt(28.0)
        .px(32.0)
        .pb(32.0)
        .child(head)
        .child(col().key("keys-body").w_full().shrink().min_h(0.0).scroll(rune::ScrollSpec::default()).child(body));
    Some([scrim("keys-scrim", p, |s: &mut State| s.keys_open = false), card])
}
