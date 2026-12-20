//! A lead's sheet, after the mock's `viewError`, `viewRunning` and `viewDone`: a failed lead's
//! failure, a running or stopped lead's specialists, trace and steer box with its receipts, and
//! a done lead's changes with the feedback box.

use rune::time::LocalTime;
use rune::{Color, El, Icon, Key, KeyEvent, Span, TextEdit, Tx, col, el, icon, rich, row, text, text_input};

use super::change_glyph;
use super::sheet::{kind_line, kvline, section, shows_cost, subtitle, title};
use crate::api::{Lead, LeadChange};
use crate::app::{Mode, State};
use crate::model::{self, ChangeLook};
use crate::theme::{self, Palette, mono, sans, serif};
use crate::transcript::{self, ReceiptState, SpecState, TRACE_LEN};

fn clock(ms: i64) -> String {
    let at = LocalTime::at(ms);
    format!("{:02}:{:02}", at.hour, at.minute)
}

pub fn view(s: &State, lead: &Lead, p: &Palette) -> El {
    match lead.display_state.as_str() {
        "error" => failed(s, lead, p),
        "done" => done(s, lead, p),
        _ => running(s, lead, p),
    }
}

fn failed(s: &State, lead: &Lead, p: &Palette) -> El {
    let headline = model::headline(lead);
    let mut out = col().key("focus-lead").w_full().child(kind_line(&theme::X_CIRCLE, "Error", 0.0, p)).child(title(headline.clone(), p));
    let label = model::label(lead);
    if label != headline {
        out = out.child(subtitle(label, p));
    }
    if !lead.result.trim().is_empty() {
        out = out.child(section("The failure", p)).child(failure(&lead.result, p));
    }
    if s.dock.mode == Mode::Steer {
        out = out.child(col().w_full().pt(40.0).child(steer_box(s, "Tell the lead what to do instead…", NEXT_BOUNDARY, false, true, p)));
    }
    out
}

/// The mock's `.errblk`: the result in mono, its first line bold in `bad`.
fn failure(result: &str, p: &Palette) -> El {
    let body = result.trim();
    let first = body.lines().next().unwrap_or_default().len();
    rich(body.to_string(), vec![Span::new(0, first).weight(500.0).color(p.bad)])
        .key("failure")
        .font(mono(12.5).lh(21.25))
        .color(p.ink2)
        .wrap()
        .w_full()
        .py(16.0)
        .px(20.0)
        .fill(p.wash)
        .radius(12.0)
}

fn running(s: &State, lead: &Lead, p: &Palette) -> El {
    let (glyph, word): (&'static Icon, &str) = match lead.display_state.as_str() {
        "idle" => (&theme::DASH, "Idle"),
        "interrupted" => (&theme::STOP, "Stopped"),
        _ => (&theme::DOT, "Working"),
    };
    let stopped = lead.display_state == "interrupted";
    let mut out = col().key("focus-lead").w_full().child(kind_line(glyph, word, lead.cost, p)).child(title(model::label(lead), p));
    if lead.created_at > 0 {
        out = out.child(kvline("Started", &clock(lead.created_at), p));
    }
    if stopped {
        out = out.child(
            row()
                .key("stopped-banner")
                .w_full()
                .mt(20.0)
                .py(12.0)
                .px(16.0)
                .gap(12.0)
                .items_center()
                .fill(p.wash)
                .radius(12.0)
                .child(icon(&theme::STOP, 16.0).color(p.ink2))
                .child(text("Stopped. Nothing runs until you resume.").font(sans(14.0, 400.0)).color(p.ink2)),
        );
    }
    if let Some(t) = s.transcript.as_ref().filter(|t| t.lead == lead.session_id) {
        if !t.specialists.is_empty() {
            out = out.child(section("Specialists", p)).child(pills(s, &t.specialists, p));
        }
        if t.total > 0 {
            let note = format!("latest {} of {}", t.trace.len().min(TRACE_LEN), t.total);
            out = out.child(section_with("Trace", &note, p)).child(trace(&t.trace, p));
        }
    }
    let who = format!("@{}", lead.handle.trim_start_matches('@'));
    let placeholder = if stopped { "Resume the lead to steer it".to_string() } else { format!("Tell {who} something…") };
    let idle = lead.display_state == "idle";
    let hint = if idle { format!("Sent to the chief, who resumes {who}") } else { NEXT_BOUNDARY.to_string() };
    out = out.child(section("Steer", p)).child(steer_box(s, &placeholder, &hint, stopped, false, p));
    let receipts = s.receipts_for(&lead.session_id);
    if !receipts.is_empty() && !idle {
        let mut list = col().key("receipts").w_full().mt(16.0).gap(8.0);
        for receipt in receipts {
            list = list.child(receipt_row(&receipt.text, receipt.state, p));
        }
        out = out.child(list);
    }
    out
}

/// A section label with a note on its right, as the mock's `.lbl .r`.
fn section_with(name: &str, note: &str, p: &Palette) -> El {
    row()
        .w_full()
        .items_center()
        .pt(40.0)
        .pb(12.0)
        .child(text(name.to_string()).font(sans(13.0, 600.0).lh(16.0)).color(p.ink2))
        .child(el().grow(1.0))
        .child(text(note.to_string()).font(sans(12.5, 400.0)).color(p.ink3))
}

fn pills(s: &State, specialists: &[transcript::Specialist], p: &Palette) -> El {
    let mut line = row().key("specialists").w_full().flex_wrap().gap(4.0).items_center();
    for (index, spec) in specialists.iter().enumerate() {
        let (glyph, run) = match spec.state {
            SpecState::Done => (&theme::CHECK, false),
            SpecState::Running => (&theme::DOT, true),
            SpecState::Idle => (&theme::RING, false),
        };
        line = line.child(
            row()
                .key(format!("pill-{index}"))
                .h(28.0)
                .pl(6.0)
                .pr(10.0)
                .mr(12.0)
                .gap(6.0)
                .items_center()
                .radius(8.0)
                .hover_fill(p.hover)
                .help(spec.step.clone())
                .child(icon(glyph, 14.0).color(if run { p.ink } else { p.ink3 }))
                .child(text(spec.name.clone()).font(sans(13.0, 500.0)).color(if run { p.ink } else { p.ink2 }))
                .on_press(super::guard(|s: &mut State, _: &mut Tx| s.dock.details = !s.dock.details)),
        );
    }
    let toggle = if s.dock.details { "Hide details" } else { "Details" };
    line = line.child(
        row()
            .key("details")
            .h(28.0)
            .px(10.0)
            .items_center()
            .radius(8.0)
            .hover_fill(p.hover)
            .child(text(toggle).font(sans(13.0, 400.0)).color(p.ink3))
            .on_press(super::guard(|s: &mut State, _: &mut Tx| s.dock.details = !s.dock.details)),
    );
    let mut out = col().w_full().child(line);
    if s.dock.details {
        let mut list = col().key("speclist").w_full().mt(12.0).gap(8.0);
        for spec in specialists {
            list = list.child(
                row()
                    .w_full()
                    .gap(12.0)
                    .items_start()
                    .child(text(spec.name.clone()).font(sans(14.0, 600.0)).color(p.ink).w(112.0).truncate())
                    .child(text(spec.step.clone()).font(sans(14.0, 400.0)).color(p.ink2).wrap().grow(1.0).min_w(0.0)),
            );
        }
        out = out.child(list);
    }
    out
}

fn trace(steps: &[transcript::Step], p: &Palette) -> El {
    let mut list = col().key("trace").w_full().mt(8.0).gap(2.0);
    let last = steps.len() - 1;
    for (index, step) in steps.iter().enumerate() {
        let latest = index == last;
        list = list.child(
            row()
                .w_full()
                .gap(12.0)
                .py(5.0)
                .items_start()
                .child(text(clock(step.at)).font(sans(13.0, 400.0)).color(p.ink4).w(44.0))
                .child(text(step.source.clone()).font(sans(13.0, 500.0)).color(if latest { p.ink2 } else { p.ink3 }).w(84.0).truncate())
                .child(
                    text(step.text.clone())
                        .font(sans(14.0, 400.0))
                        .color(if latest { p.ink } else { p.ink2 })
                        .truncate()
                        .grow(1.0)
                        .min_w(0.0),
                ),
        );
    }
    list
}

fn box_keys(s: &mut State, ev: &KeyEvent, tx: &mut Tx) -> bool {
    if ev.key == Key::Escape {
        s.back(tx);
        return true;
    }
    false
}

/// The mock's `.steerbox`: a serif field on the wash, the hint and its buttons under it. On a
/// failed lead it has Cancel; on a running one, Steer now; on a stopped one it is shut.
/// The steer box's hint for a lead that runs: the steer waits for its next tool boundary.
const NEXT_BOUNDARY: &str = "Enter steers at the lead's next tool boundary";

/// An idle lead's steer goes to its chief, which resumes the lead with it, so its hint says so
/// and it gets no receipt (the toast covers it).
fn steer_box(s: &State, placeholder: &str, hint: &str, shut: bool, cancel: bool, p: &Palette) -> El {
    let edit = if shut { &TextEdit::default() } else { &s.dock.steer };
    let mut field = text_input(edit, serif(16.5, 400.0).lh(25.6))
        .key("steer-field")
        .label("Steer the lead")
        .placeholder(placeholder.to_string(), p.ink3)
        .placeholder_font(serif(16.5, 400.0).lh(25.6).italic())
        .color(p.ink)
        .caret_color(p.ink)
        .w_full()
        .min_h(48.0);
    if shut {
        field = field.disabled(true);
    } else {
        field = field
            .on_edit(|s: &mut State| &mut s.dock.steer)
            .on_submit(|s: &mut State, tx: &mut Tx| s.send_steer(tx))
            .on_input_key(box_keys);
    }
    let mut foot = row()
        .w_full()
        .items_center()
        .gap(4.0)
        .pt(8.0)
        .pr(12.0)
        .pb(12.0)
        .pl(20.0)
        .child(text(hint.to_string()).key("steer-hint").font(sans(12.5, 400.0)).color(p.ink3))
        .child(el().grow(1.0));
    if cancel {
        foot = foot.child(small("steer-cancel", "Cancel", "esc", false, false, p, |s, tx| s.back(tx)));
    } else {
        foot = foot.child(small("steer-now", "Steer now", "↵", true, shut, p, |s, tx| s.send_steer(tx)));
    }
    col().key("steerbox").w_full().fill(p.wash).radius(12.0).child(col().w_full().pt(16.0).px(20.0).pb(8.0).child(field)).child(foot)
}

/// The mock's small button, `.btn.sm`, with its key on hover.
fn small(key: &str, label: &str, hint: &str, primary: bool, off: bool, p: &Palette, on: impl Fn(&mut State, &mut Tx) + 'static) -> El {
    let (fill, ink, hover) = if primary { (p.ink, p.page, p.ink2) } else { (Color::TRANSPARENT, p.ink, p.hover) };
    let mut out = row()
        .key(key.to_string())
        .label(label.to_string())
        .h(30.0)
        .px(if primary { 14.0 } else { 12.0 })
        .items_center()
        .radius(8.0)
        .fill(fill)
        .child(text(label.to_string()).font(sans(13.0, 550.0)).color(ink))
        .help("Key")
        .help_keys([hint.to_string()]);
    if off {
        out = out.opacity(0.4);
    } else {
        out = out.hover_fill(hover).on_press(super::guard(on));
    }
    out
}

/// The mock's `.rcpt`: the steer's first line, then its steps.
fn receipt_row(text_: &str, state: ReceiptState, p: &Palette) -> El {
    let first = text_.lines().next().unwrap_or_default();
    let line = format!("Steer {first}");
    let step = |label: &str, on: bool| {
        let dot = if on { el().size(6.0, 6.0).radius(3.0).fill(p.ink) } else { el().size(6.0, 6.0).radius(3.0).border(1.5, p.ink4) };
        row().gap(6.0).items_center().child(dot).child(text(label.to_string()).font(sans(12.5, 400.0)).color(if on {
            p.ink2
        } else {
            p.ink4
        }))
    };
    row()
        .w_full()
        .gap(20.0)
        .items_center()
        .child(
            rich(line, vec![Span::new(0, "Steer".len()).bold().color(p.ink)])
                .font(sans(13.5, 400.0))
                .color(p.ink2)
                .truncate()
                .grow(1.0)
                .min_w(0.0),
        )
        .child(row().gap(14.0).items_center().child(step("queued", true)).child(match state {
            ReceiptState::Queued => step("delivered", false),
            ReceiptState::Delivered => step("delivered at next tool boundary", true),
            ReceiptState::Returned => step("returned to the chief", true),
        }))
}

fn done(s: &State, lead: &Lead, p: &Palette) -> El {
    let mut out =
        col().key("focus-lead").w_full().child(kind_line(&theme::DONE, "Ready to review", 0.0, p)).child(title(model::label(lead), p));
    if shows_cost(lead.cost) {
        out = out.child(kvline("Cost", &format!("${:.2}", lead.cost), p));
    }
    if !lead.changes.is_empty() {
        out = out.child(changes(&lead.changes, p));
    }
    if s.dock.mode == Mode::Feedback {
        let who = format!("@{}", lead.handle.trim_start_matches('@'));
        let field = text_input(&s.dock.steer, serif(16.5, 400.0).lh(25.6))
            .key("feedback-field")
            .label(format!("Feedback for {who}"))
            .placeholder("What should change?", p.ink3)
            .placeholder_font(serif(16.5, 400.0).lh(25.6).italic())
            .color(p.ink)
            .caret_color(p.ink)
            .w_full()
            .min_h(72.0)
            .return_inserts_newline(true)
            .on_edit(|s: &mut State| &mut s.dock.steer)
            .on_submit(|s: &mut State, tx: &mut Tx| s.send_feedback(tx))
            .on_input_key(box_keys);
        out = out
            .child(section(&format!("Feedback for {who}"), p))
            .child(col().key("feedback").w_full().pt(16.0).px(20.0).pb(16.0).fill(p.wash).radius(12.0).child(field));
    }
    out
}

/// A lead the chief closed itself, opened from home, read-only (the mock's `viewDone` on a
/// closed lead): its brief, cost, what it reported and its changes.
pub fn closed(lead: &Lead, p: &Palette) -> El {
    let word = if lead.closed_by == "chief" { "Closed by the chief" } else { "Closed" };
    let mut out = col().key("focus-closed").w_full().child(kind_line(&theme::DONE, word, 0.0, p)).child(title(model::label(lead), p));
    if shows_cost(lead.cost) {
        out = out.child(kvline("Cost", &format!("${:.2}", lead.cost), p));
    }
    if !lead.result.trim().is_empty() {
        out = out.child(col().key("closed-result").w_full().pt(24.0).child(super::sheet::markdown(lead.result.trim(), 17.0, 28.0, p)));
    }
    if !lead.changes.is_empty() {
        out = out.child(changes(&lead.changes, p));
    }
    out
}

fn changes(changes: &[LeadChange], p: &Palette) -> El {
    let added: i64 = changes.iter().flat_map(|c| &c.files).map(|f| f.added).sum();
    let deleted: i64 = changes.iter().flat_map(|c| &c.files).map(|f| f.deleted).sum();
    let name = if changes.len() > 1 { format!("Changes · {}", changes.len()) } else { "Change".to_string() };
    let header = row()
        .w_full()
        .items_center()
        .gap(10.0)
        .pt(40.0)
        .pb(12.0)
        .child(text(name).font(sans(13.0, 600.0).lh(16.0)).color(p.ink2))
        .child(el().grow(1.0))
        .child(text(format!("+{added}")).font(sans(13.0, 500.0)).color(p.ok))
        .child(text(format!("\u{2212}{deleted}")).font(sans(13.0, 500.0)).color(p.bad));
    let mut out = col().key("changes").w_full().child(header);
    for (index, change) in changes.iter().enumerate() {
        out = out.child(change_card(change, index, p));
    }
    out
}

fn pr_state(change: &LeadChange) -> String {
    match &change.pr {
        Some(pr) if pr.state == "merged" => format!("#{} merged", pr.number),
        Some(pr) if pr.state == "closed" => format!("#{} closed", pr.number),
        Some(pr) if pr.draft => format!("#{} draft", pr.number),
        Some(pr) => format!("#{} open", pr.number),
        None if change.unpushed.is_some_and(|n| n > 0) || change.ahead.is_none() => "Local only".into(),
        None => "Pushed, no PR".into(),
    }
}

fn change_card(change: &LeadChange, index: usize, p: &Palette) -> El {
    let (glyph, tint) = change_glyph(ChangeLook::of(std::slice::from_ref(change)), p);
    let mut head = row()
        .w_full()
        .items_center()
        .gap(8.0)
        .child(icon(glyph, 16.0).color(tint))
        .child(text(pr_state(change)).font(sans(14.5, 600.0)).color(p.ink));
    if let Some(checks) = change.pr.as_ref().map(|pr| pr.checks.as_str()).filter(|c| !c.is_empty()) {
        let look = match checks {
            "success" => p.ok,
            "failure" => p.bad,
            _ => p.ink3,
        };
        head = head.child(el().grow(1.0)).child(text(format!("checks {checks}")).font(sans(13.0, 400.0)).color(look));
    }
    let mut card = col()
        .key(format!("change-{index}"))
        .w_full()
        .py(10.0)
        .gap(4.0)
        .child(head)
        .child(text(model::change_summary(change)).font(sans(13.0, 400.0)).color(p.ink3).wrap().pl(24.0));
    if !change.pr_error.is_empty() {
        card = card.child(text(format!("gh: {}", change.pr_error)).font(sans(12.0, 400.0)).color(p.bad).wrap().pl(24.0));
    }
    for file in &change.files {
        card = card.child(
            row()
                .w_full()
                .pl(24.0)
                .gap(8.0)
                .child(text(file.path.clone()).font(mono(12.5).lh(19.0)).color(p.ink2).truncate().grow(1.0).min_w(0.0))
                .child(text(format!("+{}", file.added)).font(mono(12.5)).color(p.ok))
                .child(text(format!("\u{2212}{}", file.deleted)).font(mono(12.5)).color(p.bad)),
        );
    }
    card
}
