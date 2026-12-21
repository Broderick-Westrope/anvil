//! A lead's sheet, after the mock's `viewError` and `viewRunning`: a failed lead's failure, a
//! running or stopped lead's specialists, trace and steer box with its receipts. A done lead's
//! is `ui::review`.

use rune::time::LocalTime;
use rune::{Color, Cycle, El, Icon, Key, KeyEvent, Span, Tx, col, el, icon, rich, row, text, text_input};

use super::sheet::{kind_line, kvline, section, subtitle, title};
use crate::api::Lead;
use crate::app::{Mode, State};
use crate::model;
use crate::theme::{self, Palette, mono, sans, serif};
use crate::transcript::{self, ReceiptState, SpecState, Specialist, Summary, TRACE_LEN};

fn clock(ms: i64) -> String {
    let at = LocalTime::at(ms);
    format!("{:02}:{:02}", at.hour, at.minute)
}

pub fn view(s: &State, lead: &Lead, p: &Palette) -> El {
    match lead.display_state.as_str() {
        "error" => failed(s, lead, p),
        "done" => super::review::done(s, lead, p),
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
        out = out.child(col().w_full().pt(40.0).child(steer_box(s, "Tell the lead what to do instead…", NEXT_BOUNDARY, true, p)));
    }
    out
}

/// The mock's `.errblk`: the result in mono, its first line bold in `bad`.
fn failure(result: &str, p: &Palette) -> El {
    let body = result.trim();
    let first = body.lines().next().unwrap_or_default().len();
    rich(body.to_string(), vec![Span::new(0, first).weight(500.0).color(p.bad)])
        .key("failure")
        .selectable(true)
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
        "waiting" => (&theme::CLOCK, "Waiting"),
        "interrupted" => (&theme::STOP, "Stopped"),
        _ => (&theme::DOT, "Working"),
    };
    let stopped = lead.display_state == "interrupted";
    let mut out = col().key("focus-lead").w_full().child(kind_line(glyph, word, lead.cost, p)).child(title(model::label(lead), p));
    if lead.created_at > 0 {
        out = out.child(kvline("Started", &clock(lead.created_at), p));
    }
    if stopped {
        out = out.child(banner("stopped-banner", &theme::STOP, "Stopped. Nothing runs until you resume.".into(), p));
    }
    let waiting = lead.display_state == "waiting";
    if waiting {
        let what = if lead.waiting_on.is_empty() { "its background jobs" } else { lead.waiting_on.as_str() };
        let line = format!("Waiting on {what}. Anvil wakes the lead when it ends.");
        out = out.child(banner("waiting-banner", &theme::CLOCK, line, p));
    }
    if let Some(t) = s.transcript.as_ref().filter(|t| t.lead == lead.session_id) {
        if !t.specialists.is_empty() {
            out = out.child(section("Specialists", p)).child(specialists(s, &t.specialists, p));
        }
        if !t.steps.is_empty() {
            let latest = if lead.display_state == "working" { TRACE_LEN } else { HISTORY_LEN };
            out = out.child(trace_head(s, t.steps.len(), latest, p)).child(trace(s, &t.steps, latest, p));
        }
    }
    let idle = lead.display_state == "idle" || waiting;
    if !stopped {
        let who = format!("@{}", lead.handle.trim_start_matches('@'));
        let hint = if idle { format!("Sent to the chief, who resumes {who}") } else { NEXT_BOUNDARY.to_string() };
        out = out.child(section("Steer", p)).child(steer_box(s, &format!("Tell {who} something…"), &hint, false, p));
    }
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

/// The banner under a sheet's title that says why the lead isn't working.
fn banner(key: &str, glyph: &'static Icon, line: String, p: &Palette) -> El {
    row()
        .key(key)
        .w_full()
        .mt(20.0)
        .py(12.0)
        .px(16.0)
        .gap(12.0)
        .items_center()
        .fill(p.wash)
        .radius(12.0)
        .child(icon(glyph, 16.0).color(p.ink2))
        .child(text(line).font(sans(14.0, 400.0)).color(p.ink2).wrap().grow(1.0))
}

const HISTORY_LEN: usize = 3;

fn trace_head(s: &State, steps: usize, latest: usize, p: &Palette) -> El {
    let mut head = row()
        .w_full()
        .items_center()
        .pt(40.0)
        .pb(12.0)
        .child(text("Trace").font(sans(13.0, 600.0).lh(16.0)).color(p.ink2))
        .child(el().grow(1.0));
    if steps > latest {
        let toggle = if s.dock.trace_all { "Show latest".to_string() } else { format!("Show all {steps}") };
        head = head.child(
            row()
                .key("trace-all")
                .hover_group()
                .child(text(toggle).font(sans(12.5, 400.0)).color(p.ink3).group_color(p.ink))
                .on_press(super::guard(|s: &mut State, _: &mut Tx| s.dock.trace_all = !s.dock.trace_all)),
        );
    }
    head
}

fn spec_glyph(state: SpecState, size: f32, p: &Palette) -> El {
    let (glyph, ink): (&'static Icon, Color) = match state {
        SpecState::Done => (&theme::CHECK, p.ink3),
        SpecState::Running => (&theme::DOT, p.ink),
        SpecState::Idle => (&theme::RING, p.ink3),
        SpecState::Failed => (&theme::X_CIRCLE, p.bad),
    };
    let mark = icon(glyph, size).color(ink);
    if state == SpecState::Running {
        mark.cycle(Cycle { period: 1.4, phase: 0.0, stops: theme::PULSE, still: 1.0, fps: Cycle::DISPLAY_RATE })
    } else {
        mark
    }
}

fn outcome_text(summary: Summary, size: f32, p: &Palette) -> El {
    let mut line = summary.prefix.to_string();
    let mut spans = Vec::new();
    if !line.is_empty() {
        spans.push(Span::new(0, line.len()).color(p.ink3));
    }
    if summary.verdict.is_empty() {
        line.push_str(&summary.detail);
    } else {
        let start = line.len();
        line.push_str(&summary.verdict);
        spans.push(Span::new(start, line.len()).weight(500.0).color(p.ink));
        if !summary.detail.is_empty() {
            let start = line.len();
            line.push_str(&format!(" · {}", summary.detail));
            spans.push(Span::new(start, line.len()).color(p.ink3));
        }
    }
    rich(line, spans).selectable(true).font(sans(size, 400.0).lh(20.0)).color(p.ink2).wrap().w_full()
}

fn specialists(s: &State, all: &[Specialist], p: &Palette) -> El {
    let mut list = col().key("specialists").w_full();
    for specialist in all {
        let key = format!("spec-{}", specialist.kind);
        let many = specialist.calls.len() > 1;
        let open = many && s.dock.open_specialists.contains(&specialist.kind);
        let running = specialist.running();
        let mut name = row().h(20.0).gap(8.0).items_center().child(text(specialist.name()).font(sans(14.0, 600.0)).color(p.ink));
        if many {
            name =
                name.child(text(format!("×{}", specialist.calls.len())).key(format!("{key}/count")).font(sans(13.0, 400.0)).color(p.ink3));
            if running > 0 {
                name = name.child(text(format!("{running} running")).key(format!("{key}/running")).font(sans(13.0, 400.0)).color(p.ink2));
            }
            let chevron = icon(if open { &theme::DOWN } else { &theme::RIGHT }, 14.0).key(format!("{key}/chevron"));
            name = name.child(chevron.color(p.ink4).group_color(p.ink2));
        }
        let mut body = col().grow(1.0).min_w(0.0).gap(4.0).child(name);
        if !open {
            body = body.child(outcome_text(specialist.summary(), 14.0, p));
        }
        let mut head = row()
            .key(key.clone())
            .label(format!("{}: {}", specialist.name(), specialist.summary()))
            .w_full()
            .py(8.0)
            .gap(12.0)
            .items_start()
            .child(col().h(20.0).justify_center().child(spec_glyph(specialist.state(), 14.0, p)))
            .child(body);
        if many {
            let kind = specialist.kind.clone();
            head = head.hover_group().on_press(super::guard(move |s: &mut State, _: &mut Tx| {
                let open = &mut s.dock.open_specialists;
                match open.iter().position(|held| *held == kind) {
                    Some(at) => {
                        open.remove(at);
                    }
                    None => open.push(kind.clone()),
                }
            }));
        } else if let Some(asked) = specialist.calls.first().map(|call| call.description.clone()).filter(|d| !d.is_empty()) {
            head = head.help(asked);
        }
        list = list.child(head);
        if open {
            let mut calls = col().key(format!("{key}/calls")).w_full().pl(26.0).pb(8.0).gap(12.0);
            for call in &specialist.calls {
                let what = if call.description.is_empty() { specialist.name() } else { call.description.clone() };
                calls = calls.child(
                    row()
                        .w_full()
                        .gap(12.0)
                        .items_start()
                        .child(text(clock(call.at)).font(sans(13.0, 400.0).lh(20.0)).color(p.ink4).w(44.0))
                        .child(col().h(20.0).justify_center().child(spec_glyph(call.state, 12.0, p)))
                        .child(
                            col()
                                .grow(1.0)
                                .min_w(0.0)
                                .child(text(what).selectable(true).font(sans(14.0, 400.0).lh(20.0)).color(p.ink2).wrap().w_full())
                                .child(outcome_text(call.summary(), 13.0, p)),
                        ),
                );
            }
            list = list.child(calls);
        }
    }
    list
}

fn trace(s: &State, steps: &[transcript::Step], latest: usize, p: &Palette) -> El {
    let shown = if s.dock.trace_all { steps } else { &steps[steps.len().saturating_sub(latest)..] };
    let mut list = col().key("trace").w_full().mt(8.0).gap(2.0);
    let last = shown.len() - 1;
    for (index, step) in shown.iter().enumerate() {
        let newest = index == last;
        let ink = if step.failed {
            p.bad
        } else if newest {
            p.ink
        } else {
            p.ink2
        };
        let mark = if step.failed { icon(&theme::X_CIRCLE, 13.0).color(p.bad) } else { el() };
        let mut what = row()
            .grow(1.0)
            .min_w(0.0)
            .gap(6.0)
            .items_center()
            .child(text(step.text()).selectable(true).font(sans(14.0, 400.0)).color(ink).truncate().min_w(0.0));
        if step.count() > 1 && step.repeats() {
            what = what.child(text(format!("×{}", step.count())).font(sans(13.0, 400.0)).color(p.ink3));
        }
        let lead = step.source == "lead";
        let source = if lead { "Lead".to_string() } else { step.source.clone() };
        let mut line = row()
            .key(format!("step-{}", steps.len() - shown.len() + index))
            .w_full()
            .gap(12.0)
            .py(5.0)
            .items_center()
            .child(text(clock(step.at)).font(sans(13.0, 400.0)).color(p.ink4).w(44.0))
            .child(text(source.clone()).font(sans(13.0, 500.0)).color(if lead { p.ink4 } else { p.ink2 }).w(96.0).truncate().help(source))
            .child(row().w(16.0).h(16.0).items_center().child(mark))
            .child(what);
        let detail = step.detail();
        if !detail.is_empty() {
            line = line.help(detail);
        }
        list = list.child(line);
    }
    list
}

pub(super) fn box_keys(s: &mut State, ev: &KeyEvent, tx: &mut Tx) -> bool {
    if ev.key == Key::Escape {
        s.back(tx);
        return true;
    }
    false
}

/// The mock's `.steerbox`: a serif field on the wash, the hint and its buttons under it. On a
/// failed lead it has Cancel; on a running one, Steer now.
/// The steer box's hint for a lead that runs: the steer waits for its next tool boundary.
const NEXT_BOUNDARY: &str = "Enter steers at the lead's next tool boundary";

/// An idle lead's steer goes to its chief, which resumes the lead with it, so its hint says so
/// and it gets no receipt (the toast covers it).
fn steer_box(s: &State, placeholder: &str, hint: &str, cancel: bool, p: &Palette) -> El {
    let edit = &s.dock.steer;
    let field = text_input(edit, serif(16.5, 400.0).lh(25.6))
        .key("steer-field")
        .label("Steer the lead")
        .placeholder(placeholder.to_string(), p.ink3)
        .placeholder_font(serif(16.5, 400.0).lh(25.6).italic())
        .color(p.ink)
        .caret_color(p.ink)
        .w_full()
        .on_edit(|s: &mut State| &mut s.dock.steer)
        .on_submit(|s: &mut State, tx: &mut Tx| s.send_steer(tx))
        .on_input_key(box_keys);
    let field = super::field::markdown_field(field, edit, |s| &mut s.dock.steer, 13.0, (2, 6), p);
    let adds_line = crate::compose::enter_adds_line(edit);
    let mut foot = row()
        .w_full()
        .items_center()
        .gap(4.0)
        .pt(8.0)
        .pr(12.0)
        .pb(12.0)
        .pl(20.0)
        .child(
            text(if adds_line { "Enter adds a line · ⌘Enter steers" } else { hint }.to_string())
                .key("steer-hint")
                .font(sans(12.5, 400.0))
                .color(p.ink3),
        )
        .child(el().grow(1.0));
    if cancel {
        foot = foot.child(small("steer-cancel", "Cancel", "esc", false, p, |s, tx| s.back(tx)));
    } else {
        foot = foot.child(small("steer-now", "Steer now", if adds_line { "⌘↵" } else { "↵" }, true, p, |s, tx| s.send_steer(tx)));
    }
    col()
        .key("steerbox")
        .w_full()
        .fill(p.wash)
        .radius(12.0)
        .child(col().w_full().pt(16.0).px(20.0 - super::field::OUTSET).pb(8.0).child(field))
        .child(foot)
}

/// The mock's small button, `.btn.sm`, with its key on hover.
fn small(key: &str, label: &str, hint: &str, primary: bool, p: &Palette, on: impl Fn(&mut State, &mut Tx) + 'static) -> El {
    let (fill, ink, hover) = if primary { (p.ink, p.page, p.ink2) } else { (Color::TRANSPARENT, p.ink, p.hover) };
    row()
        .key(key.to_string())
        .label(label.to_string())
        .h(30.0)
        .px(if primary { 14.0 } else { 12.0 })
        .items_center()
        .radius(8.0)
        .fill(fill)
        .child(text(label.to_string()).font(sans(13.0, 550.0)).color(ink))
        .help("Key")
        .help_keys([hint.to_string()])
        .hover_fill(hover)
        .on_press(super::guard(on))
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

/// A lead the chief closed itself, opened from home, read-only (the mock's `viewDone` on a
/// closed lead): its brief, cost and what it reported. The server drops a closed lead's
/// changes, so none show.
pub fn closed(s: &State, lead: &Lead, p: &Palette) -> El {
    let word = if lead.closed_by == "chief" { "Closed by the chief" } else { "Closed" };
    col().key("focus-closed").w_full().child(super::review::reported(s, lead, "closed-result", word, word, p))
}
