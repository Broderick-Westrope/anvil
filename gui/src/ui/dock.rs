//! The decision dock at the foot of the focus sheet (the mock's `#fbar`), the proposal card it
//! edits, and the toast above it.

use rune::{Color, El, Key, KeyEvent, Span, Tx, col, el, icon, memo, rich, row, text, text_input};

use super::fit::{flowing, prose};
use super::sheet::{self, rendered};
use crate::actions::{self, Ink, Toast};
use crate::api::{Lead, Question};
use crate::app::{Mode, State};
use crate::leads;
use crate::model::Target;
use crate::theme::{self, Palette, sans, serif};

#[derive(Clone, Copy, PartialEq, Eq)]
enum Look {
    Plain,
    /// Opens another app: its text lights on hover, never a fill, since the click hands focus
    /// away and the hover outlives the pointer.
    Launch,
    Danger,
    Primary,
}

/// A dock button; its key shows on hover, above it, as the mock's `.k` tooltip does.
fn button(key: &str, label: &str, hint: &str, look: Look, p: &Palette, on: impl Fn(&mut State, &mut Tx) + 'static) -> El {
    let (fill, ink, hover) = match look {
        Look::Primary => (p.ink, p.page, p.ink2),
        Look::Plain => (Color::TRANSPARENT, p.ink, p.hover),
        Look::Launch => (Color::TRANSPARENT, p.ink2, Color::TRANSPARENT),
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
        .hover_group()
        .child(text(label.to_string()).font(sans(13.5, 550.0)).color(ink).group_color(match look {
            Look::Danger => p.bad,
            Look::Launch => p.ink,
            _ => ink,
        }))
        .help("Key")
        .help_keys([hint.to_string()])
        .help_above()
        .on_press(super::guard(on))
}

/// The bar for the selected row: a question waiting for an answer or a pending permission.
pub fn bar(s: &State, p: &Palette) -> Option<El> {
    let content = match &s.selected {
        Some(Target::Question(id)) => s.model.question(*id).filter(|q| q.answer_sent_at == 0).map(|q| question_bar(s, q, p)),
        Some(Target::Permission(id)) => s.model.permission(id).map(|_| permission_bar(s, p)),
        Some(Target::Lead(id)) => s.model.lead(id).and_then(|lead| lead_bar(s, lead, p)),
        Some(Target::Handled(_) | Target::Closed(_)) | None => None,
    }?;
    Some(
        col().key("dock").instant_changes().w_full().items_center().child(el().w_full().h(1.0).fill(p.line)).child(
            super::measured(content.w_full(), theme::SHEET_MEASURE, theme::sheet_gutter(s.view_zoom()), s)
                .px(theme::sheet_gutter(s.view_zoom()))
                .pt(14.0)
                .pb(16.0)
                .min_h(68.0)
                .items_center()
                .gap(4.0),
        ),
    )
}

fn question_bar(s: &State, q: &Question, p: &Palette) -> El {
    let mode = s.question_mode(&q.proposal);
    if q.is_ask() && q.proposal.is_empty() {
        return reply_bar(s, p);
    }
    if q.is_ask() && mode == Mode::Proposal {
        return row()
            .flex_wrap()
            .justify_end()
            .child(flowing(text("Your answer goes to the chief").key("dock-cue").font(sans(13.0, 400.0)).color(p.ink3)).grow(1.0).pr(16.0))
            .child(button("dock-dismiss", "Dismiss", "x", Look::Danger, p, |s, tx| s.dismiss_ask(tx)))
            .child(button("dock-own", "Write my own", "a", Look::Plain, p, |s, _| s.write_own()))
            .child(button("dock-accept", "Accept", "y", Look::Primary, p, |s, tx| s.send_answer(tx)));
    }
    let mut out = row().flex_wrap().justify_end();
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

fn reply_bar(s: &State, p: &Palette) -> El {
    let edit = &s.dock.answer;
    let border = if edit.focused { (1.5, p.ink3) } else { (1.0, p.line) };
    let field = col()
        .key("reply")
        .grow(1.0)
        .min_w(180.0)
        .min_h(40.0)
        .py(9.0)
        .px(14.0 - super::field::OUTSET)
        .radius(8.0)
        .fill(p.wash)
        .border(border.0, border.1)
        .child(super::field::markdown_field(
            text_input(edit, serif(15.0, 400.0).lh(21.75))
                .key("answer-field")
                .label("Reply to the chief")
                .placeholder("Reply to the chief about this…", p.ink3)
                .placeholder_font(serif(15.0, 400.0).italic())
                .color(p.ink)
                .caret_color(p.ink)
                .w_full()
                .return_inserts_newline(true)
                .on_edit(|s: &mut State| &mut s.dock.answer)
                .on_submit(|s: &mut State, tx: &mut Tx| s.send_answer(tx))
                .on_input_key(field_keys),
            edit,
            |s| &mut s.dock.answer,
            13.0,
            (1, 6),
            p,
        ));
    row()
        .flex_wrap()
        .justify_end()
        .items_end()
        .gap(6.0)
        .child(field)
        .child(button("dock-dismiss", "Dismiss", "x", Look::Danger, p, |s, tx| s.dismiss_ask(tx)))
        .child(button("dock-send", "Send", "⌘↵", Look::Primary, p, |s, tx| s.send_answer(tx)))
}

/// A lead's bar, as the mock's `barError`, `viewRunning` and `barDone` set it.
fn lead_bar(s: &State, lead: &Lead, p: &Palette) -> Option<El> {
    let out = row().flex_wrap().justify_end();
    Some(match lead.display_state.as_str() {
        "error" => out
            .child(if leads::CLOSE_FAILED {
                button("dock-close", "Close", "x", Look::Danger, p, |s, tx| s.close_lead(tx))
            } else {
                button("dock-stop", "Stop", "x", Look::Danger, p, |s, tx| s.stop(tx))
            })
            .child(button("dock-steer", "Steer", "a", Look::Plain, p, |s, _| s.open_steer()))
            .child(button("dock-retry", "Retry", "y", Look::Primary, p, |s, tx| s.retry(tx))),
        "working" => out.child(button("dock-stop", "Stop the lead", "x", Look::Danger, p, |s, tx| s.stop(tx))),
        "interrupted" => out.child(button("dock-resume", "Resume", "r", Look::Primary, p, |s, tx| s.resume(tx))),
        "waiting" => out.child(button("dock-close", "Close and stop its jobs", "y", Look::Danger, p, |s, tx| s.close_lead(tx))),
        "done" if s.dock.mode == Mode::Feedback => out
            .child(button("dock-cancel", "Cancel", "esc", Look::Plain, p, |s, tx| s.back(tx)))
            .child(button("dock-feedback", "Send feedback", "⌘↵", Look::Primary, p, |s, tx| s.send_feedback(tx))),
        "done" => {
            let accept = if leads::all_merged(lead) { "Close" } else { "Accept and record" };
            let mut out = out.child(button("dock-request", "Request changes", "r", Look::Plain, p, |s, _| s.request_changes()));
            if lead.changes.iter().any(|change| !change.worktree.is_empty()) {
                out = out.child(button("dock-revu", "Review in Revu", "D", Look::Launch, p, |s, tx| s.open_revu(None, tx)));
            }
            out.child(button("dock-close", accept, "y", Look::Primary, p, |s, tx| s.close_lead(tx)))
        }
        _ => return None,
    })
}

fn field_keys(s: &mut State, ev: &KeyEvent, tx: &mut Tx) -> bool {
    if ev.key == Key::Escape {
        s.back(tx);
        return true;
    }
    false
}

/// A single-line field submits on any Return, so every Return but ⌘↵ is swallowed here.
fn followup_keys(s: &mut State, ev: &KeyEvent, tx: &mut Tx) -> bool {
    if ev.key == Key::Enter && !crate::compose::is_send(ev) {
        return true;
    }
    field_keys(s, ev, tx)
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
                .on_input_key(followup_keys),
        );
    if !edit.text.trim().is_empty() {
        field = field.child(
            row()
                .key("followup-send")
                .label("Send follow-up")
                .help("Send")
                .help_keys(["⌘↵"])
                .help_above()
                .size(30.0, 30.0)
                .items_center()
                .justify_center()
                .radius(6.0)
                .fill(p.ink)
                .hover_fill(p.ink2)
                .child(icon(&theme::SEND, 16.0).color(p.page))
                .on_press(super::guard(|s: &mut State, tx: &mut Tx| s.send_followup(tx))),
        );
    }
    let followup =
        col().grow(1.0).min_w(180.0).mr(12.0).gap(4.0).child(field).child(
            text("⌘Enter sends as deny with your question; the lead will ask again.").font(sans(12.0, 400.0)).color(p.ink3).truncate(),
        );
    row()
        .flex_wrap()
        .justify_end()
        .child(followup)
        .child(button("dock-deny", "Deny", "x", Look::Danger, p, |s, tx| s.deny(tx)))
        .child(button("dock-allow", "Allow once", "y", Look::Primary, p, |s, tx| s.allow(tx)))
}

/// The chief's proposal, or the field that replaces it in the dock's edit modes. `live` is false
/// once the answer is sent: the card only shows what was proposed. The proposal and the chief's
/// reason for being unsure render as Markdown, the proposal at the sheet's body size
/// ([`super::sheet::BODY`]) whatever its length, so a long one reads as the question above it does.
pub fn proposal_card(s: &State, q: &Question, live: bool, p: &Palette) -> El {
    let heading = if q.proposal.is_empty() { "The chief has no proposal" } else { "The chief proposes" };
    let mut card = col()
        .key("proposal")
        .w_full()
        .mt(40.0)
        .pt(24.0)
        .px(28.0)
        .pb(20.0)
        .fill(p.wash)
        .radius(12.0)
        .child(text(heading).font(sans(13.0, 600.0).lh(18.0)).color(p.ink2).pb(12.0));
    if let Some(reason) = q.chief.as_ref().map(|chief| chief.reason.trim()).filter(|reason| !q.proposal.is_empty() && !reason.is_empty()) {
        let source = format!("**Unsure:** {reason}");
        let look = sheet::Look::muted(sans(13.0, 400.0).lh(19.5), p);
        let body = memo("proposal-unsure-md", (source.clone(), s.linking().version), || rendered(s, &source, look, p));
        card = card.child(col().key("proposal-unsure").w_full().pb(12.0).child(body));
    }
    let mode = if live { s.question_mode(&q.proposal) } else { Mode::Proposal };
    if mode == Mode::Proposal {
        let (size, line) = sheet::BODY;
        let look = sheet::Look::page(serif(size, 400.0).lh(line), true, p);
        let body = memo("proposal-md", (q.proposal.clone(), s.linking().version), || rendered(s, &q.proposal, look, p));
        return card.child(col().key("proposal-text").w_full().child(body));
    }
    let edit = &s.dock.answer;
    let (label, placeholder) = match mode {
        Mode::Edit => ("Edit the proposed answer", ""),
        _ if q.is_ask() => ("Your answer", "Write your answer to the chief…"),
        _ => ("Your answer", "Write the answer the lead should act on…"),
    };
    let border = if edit.focused { (1.5, p.accent) } else { (1.0, p.line) };
    card.child(
        col().w_full().min_h(96.0).py(12.0).px(14.0 - super::field::OUTSET).radius(8.0).fill(p.page).border(border.0, border.1).child(
            super::field::markdown_field(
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
                edit,
                |s| &mut s.dock.answer,
                14.0,
                (2, 7),
                p,
            ),
        ),
    )
}

const TOAST_TOP: f32 = 60.0;

/// The toasts, over the top of the focus pane, which is inset `left` from the left edge of the
/// window's `width` and `right` from its right edge, and above the chief's overlay and the
/// palette's: what was sent and, while the send is held, Undo (live over the Settings panel's
/// modal) and a bar that drains as the hold runs out.
pub fn toasts(s: &State, width: f32, left: f32, right: f32, p: &Palette) -> Option<El> {
    let toasts = s.actions.toasts();
    if toasts.is_empty() {
        return None;
    }
    let pad = 24.0;
    let room = width - left - right - 2.0 * pad;
    let line = |toast: &Toast| row().w_full().justify_center().child(toast_card(toast, s.clock, room, p));
    Some(
        col()
            .pin(Some(left), Some(theme::PANE_INSET + TOAST_TOP), Some(right), None)
            .gap(8.0)
            .px(pad)
            .raise()
            .children(toasts.iter().map(line)),
    )
}

fn toast_card(toast: &Toast, clock: f64, room: f32, p: &Palette) -> El {
    let mut line = String::new();
    let mut spans = Vec::new();
    for (part, ink) in &toast.parts {
        let start = line.len();
        line.push_str(part);
        match ink {
            Ink::Plain => {}
            Ink::Strong => spans.push(Span::new(start, line.len()).bold()),
            Ink::Quiet => spans.push(Span::new(start, line.len()).color(p.page.alpha(0.62))),
        }
    }
    let words = rich(line, spans).font(sans(13.5, 400.0)).color(p.page);
    let held = toast.undo.is_some();
    let mut body = row()
        .key(if held { "toast" } else { "toast-notice" })
        .label(toast.text())
        .min_h(44.0)
        .child(prose(words).grow(1.0).min_w(0.0).py(12.0))
        .min_w(280.0f32.min(room))
        .max_w(720.0f32.min(room))
        .pl(18.0)
        .pr(8.0)
        .gap(12.0)
        .items_center()
        .radius(12.0)
        .fill(p.ink)
        .border(1.0, theme::rgb(0xffffff).alpha(0.07))
        .shadow(16.0, 40.0, theme::rgb(0x000000).alpha(0.55));
    if held {
        let left = ((toast.until - clock) / actions::HOLD).clamp(0.0, 1.0) as f32;
        body = body
            .child(
                row()
                    .key("toast-undo")
                    .label("Undo")
                    .modal_exempt(true)
                    .h(30.0)
                    .px(12.0)
                    .gap(8.0)
                    .items_center()
                    .radius(8.0)
                    .hover_fill(theme::rgb(0x808080).alpha(0.28))
                    .child(text("Undo").font(sans(13.5, 600.0)).color(p.page))
                    .child(text("z").font(sans(13.5, 400.0)).color(p.page.alpha(0.6)))
                    .on_press(super::guard(|s: &mut State, tx: &mut Tx| s.undo(tx))),
            )
            .child(
                el().key("toast-drain")
                    .h(2.0)
                    .pin(Some(12.0), None, Some(12.0), Some(0.0))
                    .fill(p.page.alpha(0.45))
                    .origin(0.0, 0.5)
                    .scale_xy(left, 1.0),
            );
    }
    body
}
