//! The decision dock at the foot of the focus sheet (the mock's `#fbar`), the proposal card it
//! edits, and the toast above it.

use rune::{Color, El, Key, KeyEvent, Tx, col, el, icon, row, text, text_input};

use crate::actions::{Ink, Toast};
use crate::api::Question;
use crate::app::{Mode, State};
use crate::model::Target;
use crate::theme::{self, Palette, sans, serif};

#[derive(Clone, Copy, PartialEq, Eq)]
enum Look {
    Plain,
    Danger,
    Primary,
}

/// A dock button; its key shows on hover, above it, as the mock's `.k` tooltip does.
fn button(key: &str, label: &str, hint: &str, look: Look, p: &Palette, on: impl Fn(&mut State, &mut Tx) + 'static) -> El {
    let (fill, ink, hover) = match look {
        Look::Primary => (p.ink, p.page, p.ink2),
        Look::Plain => (Color::TRANSPARENT, p.ink, p.ink.alpha(0.055)),
        Look::Danger => (Color::TRANSPARENT, p.ink2, p.bad.alpha(0.11)),
    };
    row()
        .key(key.to_string())
        .label(label.to_string())
        .h(36.0)
        .px(if look == Look::Primary { 18.0 } else { 14.0 })
        .ml(if look == Look::Primary { 4.0 } else { 0.0 })
        .items_center()
        .radius(8.0)
        .fill(fill)
        .hover_fill(hover)
        .child(text(label.to_string()).font(sans(13.5, 550.0)).color(ink))
        .help("Key")
        .help_keys([hint.to_string()])
        .help_above()
        .on_press(on)
}

/// The bar for the selected row: a question waiting for an answer or a pending permission.
pub fn bar(s: &State, p: &Palette) -> Option<El> {
    let content = match &s.selected {
        Some(Target::Question(id)) => s.model.question(*id).filter(|q| q.answer_sent_at == 0).map(|q| question_bar(s, q, p)),
        Some(Target::Permission(id)) => s.model.permission(id).map(|_| permission_bar(s, p)),
        _ => None,
    }?;
    Some(
        col()
            .key("dock")
            .w_full()
            .items_center()
            .child(el().w_full().h(1.0).fill(p.line))
            .child(content.w_full().max_w(720.0).px(56.0).pt(14.0).pb(16.0).min_h(68.0).items_center().gap(4.0)),
    )
}

fn question_bar(s: &State, q: &Question, p: &Palette) -> El {
    let mode = s.question_mode(&q.proposal);
    let mut out = row().child(el().grow(1.0));
    if mode == Mode::Proposal {
        return out
            .child(button("dock-edit", "Edit", "e", Look::Plain, p, |s, _| s.edit()))
            .child(button("dock-own", "Write my own", "a", Look::Plain, p, |s, _| s.write_own()))
            .child(button("dock-accept", "Accept", "y", Look::Primary, p, |s, tx| s.send_answer(tx)));
    }
    if !q.proposal.is_empty() {
        out = out.child(button("dock-back", "Back to proposal", "esc", Look::Plain, p, |s, tx| s.back(tx)));
    }
    if mode == Mode::Edit {
        out = out.child(button("dock-own", "Write my own", "a", Look::Plain, p, |s, _| s.write_own()));
    }
    let send = if mode == Mode::Edit { "Send edited answer" } else { "Send answer" };
    out.child(button("dock-send", send, "⌘↵", Look::Primary, p, |s, tx| s.send_answer(tx)))
}

fn field_keys(s: &mut State, ev: &KeyEvent, tx: &mut Tx) -> bool {
    if ev.key == Key::Escape {
        s.back(tx);
        return true;
    }
    false
}

fn permission_bar(s: &State, p: &Palette) -> El {
    let who = s.selected.as_ref().map(|t| s.handle_of(t)).unwrap_or_default();
    let edit = &s.dock.followup;
    let border = if edit.focused { (1.5, p.ink3) } else { (1.0, p.line) };
    let mut field = row()
        .key("followup")
        .w_full()
        .h(38.0)
        .pl(14.0)
        .pr(4.0)
        .gap(4.0)
        .items_center()
        .radius(8.0)
        .fill(p.wash)
        .border(border.0, border.1)
        .help("Key")
        .help_keys(["f"])
        .help_above()
        .child(
            text_input(edit, sans(14.0, 400.0))
                .key("followup-field")
                .label(format!("Ask {who} a follow-up"))
                .single_line()
                .placeholder(format!("Ask {who}…"), p.ink3)
                .placeholder_font(serif(15.0, 400.0).italic())
                .color(p.ink)
                .caret_color(p.ink)
                .grow(1.0)
                .min_w(0.0)
                .on_edit(|s: &mut State| &mut s.dock.followup)
                .on_submit(|s: &mut State, tx: &mut Tx| s.send_followup(tx))
                .on_input_key(field_keys),
        );
    if !edit.text.trim().is_empty() {
        field = field.child(
            row()
                .key("followup-send")
                .label("Send follow-up")
                .size(30.0, 30.0)
                .items_center()
                .justify_center()
                .radius(6.0)
                .fill(p.ink)
                .hover_fill(p.ink2)
                .child(icon(&theme::SEND, 16.0).color(p.page))
                .on_press(|s: &mut State, tx: &mut Tx| s.send_followup(tx)),
        );
    }
    let followup = col()
        .grow(1.0)
        .min_w(180.0)
        .mr(12.0)
        .gap(4.0)
        .child(field)
        .child(text("Sends as deny with your question; the lead will ask again.").font(sans(12.0, 400.0)).color(p.ink3).truncate());
    row().child(followup).child(button("dock-deny", "Deny", "x", Look::Danger, p, |s, tx| s.deny(tx))).child(button(
        "dock-allow",
        "Allow once",
        "y",
        Look::Primary,
        p,
        |s, tx| s.allow(tx),
    ))
}

/// The chief's proposal, or the field that replaces it in the dock's edit modes. `live` is false
/// once the answer is sent: the card only shows what was proposed.
pub fn proposal_card(s: &State, q: &Question, live: bool, p: &Palette) -> El {
    let mut head = row().w_full().gap(12.0).items_start().pb(4.0);
    if q.proposal.is_empty() {
        head = head.child(text("The chief has no proposal").font(sans(13.0, 600.0)).color(p.ink2));
    } else {
        head = head.child(text("The chief proposes").font(sans(13.0, 600.0)).color(p.ink2));
        if let Some(chief) = q.chief.as_ref().filter(|chief| !chief.reason.is_empty()) {
            head = head.child(
                row()
                    .grow(1.0)
                    .min_w(0.0)
                    .gap(4.0)
                    .child(text("Unsure:").font(sans(13.0, 600.0)).color(p.ink2))
                    .child(text(chief.reason.clone()).font(sans(13.0, 400.0)).color(p.ink3).wrap().grow(1.0).min_w(0.0)),
            );
        }
    }
    let card = col().key("proposal").w_full().mt(32.0).pt(24.0).px(28.0).pb(20.0).gap(8.0).fill(p.wash).radius(12.0).child(head);
    let mode = if live { s.question_mode(&q.proposal) } else { Mode::Proposal };
    if mode == Mode::Proposal {
        return card.child(text(q.proposal.clone()).font(serif(20.0, 400.0).lh(30.0)).color(p.ink).wrap());
    }
    let edit = &s.dock.answer;
    let (label, placeholder) = match mode {
        Mode::Edit => ("Edit the proposed answer", ""),
        _ => ("Your answer", "Write the answer the lead should act on…"),
    };
    let border = if edit.focused { (1.5, p.accent) } else { (1.0, p.line) };
    card.child(
        col().w_full().min_h(96.0).py(12.0).px(14.0).radius(8.0).fill(p.page).border(border.0, border.1).child(
            text_input(edit, serif(18.0, 400.0).lh(27.0))
                .key("answer-field")
                .label(label)
                .placeholder(placeholder, p.ink3)
                .color(p.ink)
                .caret_color(p.ink)
                .w_full()
                .return_inserts_newline(true)
                .on_edit(|s: &mut State| &mut s.dock.answer)
                .on_submit(|s: &mut State, tx: &mut Tx| s.send_answer(tx))
                .on_input_key(field_keys),
        ),
    )
}

/// The toast: what was sent and, while the send is held, Undo.
pub fn toast(toast: &Toast, p: &Palette) -> El {
    let mut message = row().grow(1.0).min_w(0.0).items_center();
    for (part, ink) in &toast.parts {
        let (weight, color) = match ink {
            Ink::Plain => (400.0, p.page),
            Ink::Strong => (600.0, p.page),
            Ink::Quiet => (400.0, p.page.alpha(0.62)),
        };
        message = message.child(text(part.clone()).font(sans(13.5, weight)).color(color).truncate().min_w(0.0));
    }
    let mut body = row()
        .key("toast")
        .label(toast.text())
        .h(44.0)
        .min_w(280.0)
        .max_w(720.0)
        .pl(18.0)
        .pr(8.0)
        .gap(12.0)
        .items_center()
        .radius(12.0)
        .fill(p.ink)
        .child(message);
    if toast.undo.is_some() {
        body = body.child(
            row()
                .key("toast-undo")
                .label("Undo")
                .h(30.0)
                .px(12.0)
                .gap(8.0)
                .items_center()
                .radius(8.0)
                .hover_fill(theme::rgb(0x808080).alpha(0.28))
                .child(text("Undo").font(sans(13.5, 600.0)).color(p.page))
                .child(text("z").font(sans(13.5, 400.0)).color(p.page.alpha(0.6)))
                .on_press(|s: &mut State, tx: &mut Tx| s.undo(tx)),
        );
    }
    row().w_full().justify_center().px(24.0).pb(12.0).child(body)
}
