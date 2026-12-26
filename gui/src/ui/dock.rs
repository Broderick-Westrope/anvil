//! The decision dock at the foot of the focus sheet (the mock's `#fbar`), the proposal card it
//! edits, and the toasts that stand on it.

use rune::{Cx, El, Key, KeyEvent, Span, Tx, col, el, icon, memo, rich, row, text, text_input};

use super::fit::{clipped, flowing, prose};
use super::sheet::{self, rendered};
use super::shell::{self, ButtonLook, button, raised};
use crate::actions::{self, Ink, Toast};
use crate::api::{DisplayState, Lead, Question};
use crate::app::{Mode, State};
use crate::leads;
use crate::model::Target;
use crate::theme::{self, Palette, sans, serif};

/// The bar for the selected row: a question waiting for an answer or a pending permission.
/// The dock under the sheet, its buttons ending where the sheet's cards do: short of Touched when
/// it stands `beside` them.
pub fn bar(s: &State, beside: bool, p: &Palette) -> Option<El> {
    let content = match &s.selected {
        Some(Target::Question(id)) => s.model.question(*id).filter(|q| q.answer_sent_at == 0).map(|q| question_bar(s, q, p)),
        Some(Target::Permission(id)) => s.model.permission(id).map(|_| permission_bar(s, p)),
        Some(Target::Lead(id)) => s.model.lead(id).and_then(|lead| lead_bar(s, lead, p)),
        Some(Target::Handled(_) | Target::Closed(_)) | None => None,
    }?;
    Some(
        col().key("dock").instant_changes().w_full().items_center().child(el().w_full().h(1.0).fill(p.line)).child(
            super::measured(
                content.w_full(),
                theme::SHEET_MEASURE + if beside { theme::SIDE_EXTRA } else { 0.0 },
                theme::sheet_gutter(s.sizes.view_zoom()),
                s,
            )
            .pl(theme::sheet_gutter(s.sizes.view_zoom()))
            .pr(theme::sheet_gutter(s.sizes.view_zoom()) + if beside { theme::SIDE_EXTRA } else { 0.0 })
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
            .child(button("dock-dismiss", "Dismiss", "x", ButtonLook::Danger, p, |s, tx| s.dismiss_ask(tx)))
            .child(button("dock-own", "Write my own", "a", ButtonLook::Plain, p, |s, _| s.write_own()))
            .child(button("dock-accept", "Accept", "y", ButtonLook::Primary, p, |s, tx| s.send_answer(tx)));
    }
    let mut out = row().flex_wrap().justify_end();
    if mode == Mode::Proposal {
        return out
            .child(button("dock-edit", "Edit", "e", ButtonLook::Plain, p, |s, _| s.edit()))
            .child(button("dock-own", "Write my own", "a", ButtonLook::Plain, p, |s, _| s.write_own()))
            .child(button("dock-accept", "Accept", "y", ButtonLook::Primary, p, |s, tx| s.send_answer(tx)));
    }
    if !q.proposal.is_empty() {
        out = out.child(button("dock-back", "Back to proposal", "esc", ButtonLook::Plain, p, |s, tx| s.back(tx)));
    }
    if mode == Mode::Edit {
        out = out.child(button("dock-own", "Write my own", "a", ButtonLook::Plain, p, |s, _| s.write_own()));
    }
    let send = if mode == Mode::Edit { "Send edited answer" } else { "Send answer" };
    out.child(button("dock-send", send, "⌘↵", ButtonLook::Primary, p, |s, tx| s.send_answer(tx)))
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
        .child(button("dock-dismiss", "Dismiss", "x", ButtonLook::Danger, p, |s, tx| s.dismiss_ask(tx)))
        .child(button("dock-send", "Send", "⌘↵", ButtonLook::Primary, p, |s, tx| s.send_answer(tx)))
}

/// A lead's bar, as the mock's `barError`, `viewRunning` and `barDone` set it.
fn lead_bar(s: &State, lead: &Lead, p: &Palette) -> Option<El> {
    let out = row().flex_wrap().justify_end();
    Some(match lead.display_state {
        DisplayState::Error => out
            .child(if leads::CLOSE_FAILED {
                button("dock-close", "Close", "x", ButtonLook::Danger, p, |s, tx| s.close_lead(tx))
            } else {
                button("dock-stop", "Stop", "x", ButtonLook::Danger, p, |s, tx| s.stop(tx))
            })
            .child(button("dock-steer", "Steer", "a", ButtonLook::Plain, p, |s, _| s.open_steer()))
            .child(button("dock-retry", "Retry", "y", ButtonLook::Primary, p, |s, tx| s.retry(tx))),
        DisplayState::Working => out.child(button("dock-stop", "Stop the lead", "x", ButtonLook::Danger, p, |s, tx| s.stop(tx))),
        DisplayState::Interrupted => out.child(button("dock-resume", "Resume", "r", ButtonLook::Primary, p, |s, tx| s.resume(tx))),
        DisplayState::Waiting => {
            out.child(button("dock-close", "Close and stop its jobs", "y", ButtonLook::Danger, p, |s, tx| s.close_lead(tx)))
        }
        DisplayState::Done if s.dock.mode == Mode::Feedback => out
            .child(button("dock-cancel", "Cancel", "esc", ButtonLook::Plain, p, |s, tx| s.back(tx)))
            .child(button("dock-feedback", "Send feedback", "⌘↵", ButtonLook::Primary, p, |s, tx| s.send_feedback(tx))),
        DisplayState::Done => {
            let accept = if leads::all_merged(lead) { "Close" } else { "Accept and record" };
            let mut out = out.child(button("dock-request", "Request changes", "r", ButtonLook::Plain, p, |s, _| s.request_changes()));
            if lead.changes.iter().any(|change| !change.worktree.is_empty()) {
                out = out.child(button("dock-revu", "Review in Revu", "D", ButtonLook::Launch, p, |s, tx| s.open_revu(None, tx)));
            }
            out.child(button("dock-close", accept, "y", ButtonLook::Primary, p, |s, tx| s.close_lead(tx)))
        }
        DisplayState::Idle | DisplayState::Closed | DisplayState::Unknown => return None,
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
    let hint = text("⌘Enter sends as deny with your question; the lead will ask again.").font(sans(12.0, 400.0)).color(p.ink3);
    let mut under = row().w_full().gap(6.0).items_center();
    if let Some(lead) = s.selected.as_ref().and_then(|t| s.lead_of(t)).filter(|_| !who.is_empty()) {
        let link = text(who.clone()).key("dock-who").font(sans(12.0, 500.0)).color(p.accent).shrink_by(0.0);
        under = under
            .child(super::sheet::lead_link(link, lead.session_id.clone(), &who))
            .child(text("·").font(sans(12.0, 400.0)).color(p.ink4));
    }
    let followup = col().grow(1.0).min_w(180.0).mr(12.0).gap(4.0).child(field).child(under.child(clipped(hint)));
    row()
        .flex_wrap()
        .justify_end()
        .child(followup)
        .child(button("dock-deny", "Deny", "x", ButtonLook::Danger, p, |s, tx| s.deny(tx)))
        .child(button("dock-allow", "Allow once", "y", ButtonLook::Primary, p, |s, tx| s.allow(tx)))
}

/// The chief's proposal, or the field that replaces it in the dock's edit modes. `live` is false
/// once the answer is sent: the card only shows what was proposed. The proposal and the chief's
/// reason for being unsure render as Markdown, the proposal at the sheet's body size
/// ([`super::sheet::body`]) whatever its length, so a long one reads as the question above it does.
pub fn proposal_card(s: &State, q: &Question, live: bool, p: &Palette) -> El {
    let proposed = !q.proposal.is_empty();
    let heading = if proposed { "The chief proposes" } else { "The chief has no proposal" };
    let mut card = shell::card(col().key("proposal").w_full().mt(40.0).pt(24.0).px(28.0).pb(20.0), p)
        .child(text(heading).font(sans(13.0, 600.0).lh(18.0)).color(p.ink2).pb(12.0));
    if let Some(reason) = q.chief.as_ref().map(|chief| chief.reason.trim()).filter(|reason| proposed && !reason.is_empty()) {
        let source = format!("**Unsure:** {reason}");
        let look = sheet::Look::muted(sans(13.0, 400.0).lh(19.5), p);
        let body = memo("proposal-unsure-md", (source.clone(), s.linking().version), || rendered(s, &source, look, p));
        card = card.child(col().key("proposal-unsure").w_full().pb(12.0).child(body));
    }
    let mode = if live { s.question_mode(&q.proposal) } else { Mode::Proposal };
    if mode == Mode::Proposal {
        let body = memo("proposal-md", (q.proposal.clone(), s.linking().version), || sheet::body(s, &q.proposal, true, p));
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

const TOAST_GAP: f32 = 12.0;

/// The toasts: what was sent and, while the send is held, Undo (live over the Settings panel's
/// modal) and a bar that drains as the hold runs out. They stand just above the bar Brodie acts
/// from next, never at the top where the next item's title is: the focus pane's dock or home's
/// composer, or, while the chief slides over a sheet, the chief's composer, centred on whichever
/// pane that is.
pub struct ToastLayer {
    /// The cards, pinned over the window above the chief's overlay and the palette.
    pub stack: El,
    /// An empty box as tall as the stack and its gaps, for the flow just above the bar, so what
    /// is above ends over the toasts rather than running under them.
    pub spacer: El,
    /// The toasts stand in the chief's overlay rather than the focus pane.
    pub in_overlay: bool,
}

/// The toasts in a window `width` by `height`, whose focus pane starts `queue` from its left
/// edge and ends `rail` from its right.
pub fn toasts(s: &State, cx: &mut Cx<State>, width: f32, height: f32, queue: f32, rail: f32, p: &Palette) -> Option<ToastLayer> {
    let toasts = s.actions.toasts();
    if toasts.is_empty() {
        return None;
    }
    let in_overlay = s.selected.is_some() && s.chief_open;
    let (left, right, bar) = if in_overlay {
        (width - theme::chief_width(width), 0.0, "chief-compose")
    } else {
        (queue, rail, if s.selected.is_some() { "dock" } else { "chief-compose" })
    };
    let top = |rect: [f32; 4]| rect[1];
    let bottom = |rect: [f32; 4]| rect[1] + rect[3];
    let bar = cx.layout_with(bar, top).or_else(|| cx.layout_with("focus", bottom)).unwrap_or(height);
    let tall = cx.layout_size("toasts").map_or(0.0, |size| size[1]) + 2.0 * TOAST_GAP;
    let pad = 24.0;
    let room = width - left - right - 2.0 * pad;
    let line = |toast: &Toast| row().w_full().justify_center().child(toast_card(toast, s.clock, room, p));
    Some(ToastLayer {
        stack: col()
            .key("toasts")
            .pin(Some(left), None, Some(right), Some(height - bar + TOAST_GAP))
            .gap(8.0)
            .px(pad)
            .raise()
            .children(toasts.iter().map(line)),
        spacer: el().key("toasts-spacer").w_full().h(tall),
        in_overlay,
    })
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
        .fill(p.ink);
    body = raised(body);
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
