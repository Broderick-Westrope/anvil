//! The chief pane, after the mock's `#chief`: the header with its collapse button, the
//! conversation (Brodie's prompts on a tinted band, the chief's replies as serif Markdown), the
//! `.think` dots, and the composer with its queued prompts and `c` chip; the rail it collapses
//! to; and the Chief handled fold with its read-only sheet.

use std::f32::consts::FRAC_PI_2;

use rune::time::LocalTime;
use rune::{Color, Cycle, El, Key, KeyEvent, ScrollSpec, Span, Tx, col, el, icon, memo, rich, row, text, text_input};

use super::sheet::{kind_line, kvline, markdown, subtitle, title};
use crate::api::Question;
use crate::app::State;
use crate::chat::{self, Line};
use crate::chief::handled_answer;
use crate::model::{Item, Target};
use crate::theme::{self, Palette, sans, serif};

/// How many messages the pane draws; older ones are in the TUI.
const SHOWN: usize = 40;
/// The `.think` dots' 1s pulse, as the mock's `@keyframes pulse { 50% { opacity: .3 } }`.
const PULSE: &[(f32, f32)] = &[(0.0, 1.0), (0.5, 0.3), (1.0, 1.0)];

fn clock(ms: i64) -> String {
    let at = LocalTime::at(ms);
    format!("{:02}:{:02}", at.hour, at.minute)
}

/// The chief pane, collapsed: a panel glyph over the word "Chief" set vertically. A click or
/// `\` opens it.
pub fn rail(p: &Palette) -> El {
    let word =
        text("Chief").font(sans(12.5, 500.0).lh(16.0)).color(p.ink3).group_color(p.ink).w(32.0).absolute(-8.0, 9.0).rotate(FRAC_PI_2);
    col()
        .key("chief-rail")
        .label("Chief")
        .w(theme::RAIL_WIDTH)
        .h_full()
        .pt(12.0)
        .gap(16.0)
        .items_center()
        .hover_group()
        .help("Open chief (\\)")
        .child(icon(&theme::PANEL, 18.0).color(p.ink3).group_color(p.ink))
        .child(el().w(16.0).h(34.0).child(word))
        .on_press(super::guard(|s: &mut State, _: &mut Tx| s.toggle_chief()))
}

pub fn pane(s: &State, width: f32, p: &Palette) -> El {
    let head = row()
        .key("chief-head")
        .w_full()
        .h(48.0)
        .pl(16.0)
        .pr(8.0)
        .gap(8.0)
        .items_center()
        .child(text("Chief").font(serif(19.0, 600.0).tracking(-0.19)).color(p.ink))
        .child(el().grow(1.0))
        .child(
            row()
                .key("chief-close")
                .label("Close chief")
                .h(28.0)
                .px(8.0)
                .items_center()
                .radius(6.0)
                .hover_fill(p.hover)
                .hover_group()
                .help("Close chief (\\)")
                .child(icon(&theme::PANEL, 16.0).color(p.ink3).group_color(p.ink))
                .on_press(super::guard(|s: &mut State, _: &mut Tx| s.toggle_chief())),
        );
    col().key("chief-pane").w(width).h_full().child(head).child(messages(s, p)).child(composer(s, p))
}

fn messages(s: &State, p: &Palette) -> El {
    let mut list = col().w_full().pt(12.0).pb(24.0).gap(40.0);
    let lines: Vec<&Line> = s.chat.iter().flat_map(|chat| chat.lines.iter()).filter(|line| line.you || !line.text().is_empty()).collect();
    if lines.is_empty() {
        let tell = "Think a problem through here. Tell it start … and a lead appears in the queue.";
        let start = tell.find("start …").unwrap_or(0);
        list = list.child(
            col()
                .key("chief-empty")
                .px(24.0)
                .py(8.0)
                .child(text("No conversation yet").font(serif(21.0, 450.0).lh(26.0)).color(p.ink).pb(8.0))
                .child(
                    rich(tell, vec![Span::new(start, start + "start …".len()).italic()])
                        .font(serif(16.0, 400.0).lh(25.6))
                        .color(p.ink2)
                        .wrap(),
                ),
        );
    }
    let shown = lines.len().saturating_sub(SHOWN);
    if shown > 0 {
        list = list.child(text("Earlier messages in the TUI").key("chief-earlier").font(sans(12.5, 400.0)).color(p.ink4).px(20.0));
    }
    for line in &lines[shown..] {
        let version = (line.text().len(), line.quote.clone(), line.pending);
        list = list.child(memo(format!("chief-line-{}", line.id), version, || message(line, p)));
    }
    if s.chat.as_ref().is_some_and(|chat| chat.thinking()) {
        let dot = |phase: f32| {
            el().size(5.0, 5.0).radius(2.5).fill(p.ink3).cycle(Cycle {
                period: 1.0,
                phase,
                stops: PULSE,
                still: 1.0,
                fps: Cycle::DISPLAY_RATE,
            })
        };
        list = list.child(
            row()
                .key("chief-think")
                .label("The chief is thinking")
                .px(20.0)
                .py(2.0)
                .gap(4.0)
                .child(dot(0.0))
                .child(dot(0.15))
                .child(dot(0.3)),
        );
    }
    list = list.child(el().key("chief-end").h(1.0));
    col().key("chief-msgs").w_full().grow(1.0).min_h(0.0).scroll(ScrollSpec::stick_bottom()).child(list)
}

/// A message, keyed by its ID and its parts from that key, so a new or streaming message never
/// takes another's place (Rune matches unkeyed children by position).
fn message(line: &Line, p: &Palette) -> El {
    let line_key = format!("chief-line-{}", line.id);
    let part = |name: &str| format!("{line_key}/{name}");
    let time = text(clock(line.at)).key(part("time")).font(sans(11.5, 400.0)).color(p.ink4).group_opacity(0.0, 1.0);
    if line.you {
        let mut body = col().key(part("body")).w_full().gap(8.0);
        if let Some(quote) = &line.quote {
            let handle = quote.split_whitespace().next().unwrap_or_default().len();
            body = body.child(
                row().key(part("quote")).w_full().pl(12.0).py(2.0).child(el().w(2.0).h_full().fill(p.line).absolute(0.0, 0.0)).child(
                    rich(quote.clone(), vec![Span::new(0, handle).weight(600.0).color(p.ink2)])
                        .font(sans(13.0, 400.0))
                        .color(p.ink3)
                        .truncate()
                        .grow(1.0)
                        .min_w(0.0),
                ),
            );
        }
        body = body.child(text(line.text()).key(part("text")).font(sans(14.5, 400.0).lh(22.5)).color(p.ink).wrap());
        return col()
            .key(line_key.clone())
            .w_full()
            .px(20.0)
            .py(14.0)
            .fill(p.band)
            .hover_group()
            .child(time.pin(None, Some(-20.0), Some(20.0), None))
            .child(body);
    }
    col()
        .key(line_key.clone())
        .w_full()
        .px(20.0)
        .hover_group()
        .child(time.pin(None, Some(-18.0), Some(20.0), None))
        .child(col().key(part("body")).w_full().child(markdown(&line.text(), 16.0, 25.9, p)))
}

fn composer_keys(_: &mut State, ev: &KeyEvent, tx: &mut Tx) -> bool {
    if ev.key == Key::Escape {
        tx.blur();
        return true;
    }
    false
}

fn composer(s: &State, p: &Palette) -> El {
    let mut out = col().key("composer").w_full().px(12.0).pb(12.0);
    if let Some(chat) = &s.chat
        && !chat.queued.is_empty()
    {
        let mut queued = col().key("chief-queued").w_full().px(4.0).pb(8.0).gap(4.0);
        for item in &chat.queued {
            let (_, body) = chat::split_quote(&item.text);
            let line = format!("Queued {}", body.lines().next().unwrap_or_default());
            queued = queued.child(
                rich(line, vec![Span::new(0, "Queued".len()).weight(600.0).color(p.ink2)])
                    .key(format!("chief-queued/{}", item.text))
                    .font(sans(13.0, 400.0))
                    .color(p.ink3)
                    .truncate(),
            );
        }
        out = out.child(queued);
    }
    let focused = s.composer.focused;
    let mut card = col()
        .key("chief-box")
        .w_full()
        .radius(12.0)
        .fill(p.field)
        .border(if focused { 1.5 } else { 1.0 }, if focused { p.ink3 } else { p.line })
        .child(text("To the chief").key("chief-box/to").font(sans(12.5, 400.0)).color(p.ink3).pt(12.0).px(16.0).pb(4.0));
    if let Some(attach) = &s.attach {
        card = card.child(
            row()
                .key("chief-chip")
                .mx(12.0)
                .my(4.0)
                .py(6.0)
                .pl(12.0)
                .pr(6.0)
                .gap(8.0)
                .items_center()
                .radius(8.0)
                .fill(p.wash)
                .child(text(attach.handle.clone()).key("chief-chip/handle").font(sans(12.5, 600.0)).color(p.ink))
                .child(text(attach.kind.clone()).key("chief-chip/kind").font(sans(12.5, 400.0)).color(p.ink3))
                .child(
                    text(attach.snippet.clone())
                        .key("chief-chip/snippet")
                        .font(serif(14.0, 400.0).italic())
                        .color(p.ink2)
                        .truncate()
                        .grow(1.0)
                        .min_w(0.0),
                )
                .child(
                    row()
                        .key("chief-chip-remove")
                        .label("Remove attachment")
                        .padding(4.0)
                        .radius(6.0)
                        .hover_fill(p.hover)
                        .hover_group()
                        .child(icon(&theme::X, 14.0).color(p.ink3).group_color(p.ink))
                        .on_press(super::guard(|s: &mut State, _: &mut Tx| s.attach = None)),
                ),
        );
    }
    card = card
        .child(
            col().key("chief-box/field").w_full().pt(4.0).px(16.0).pb(8.0).child(
                text_input(&s.composer, serif(16.0, 400.0).lh(24.8))
                    .key("composer-field")
                    .label("Message the chief")
                    .placeholder("Think it through with the chief…", p.ink3)
                    .placeholder_font(serif(16.0, 400.0).lh(24.8).italic())
                    .color(p.ink)
                    .caret_color(p.ink)
                    .w_full()
                    .min_h(48.0)
                    .max_h(180.0)
                    .on_edit(|s: &mut State| &mut s.composer)
                    .on_submit(|s: &mut State, tx: &mut Tx| s.send_chief(tx))
                    .on_input_key(composer_keys),
            ),
        )
        .child(
            row()
                .key("chief-box/hint")
                .w_full()
                .h(36.0)
                .pl(16.0)
                .pr(8.0)
                .pb(8.0)
                .items_center()
                .child(text("Enter sends · queues while the chief works").font(sans(11.5, 400.0)).color(p.ink4).truncate()),
        );
    out.child(card)
}

/// The fold's header, `› Chief handled N`: at the foot of the queue while closed, under the
/// groups while open.
pub fn fold_header(s: &State, p: &Palette) -> El {
    let chevron = if s.handled_open { &theme::DOWN } else { &theme::RIGHT };
    row()
        .key("handled-fold")
        .label("Chief handled")
        .help("Chief-handled questions")
        .w_full()
        .items_center()
        .gap(8.0)
        .px(24.0)
        .pt(32.0)
        .pb(8.0)
        .hover_group()
        .child(icon(chevron, 14.0).color(p.ink3).group_color(p.ink))
        .child(text("Chief handled").font(sans(13.0, 500.0).lh(16.0)).color(p.ink3).group_color(p.ink))
        .child(text(s.handled.len().to_string()).font(sans(13.0, 500.0).lh(16.0)).color(p.ink3))
        .on_press(super::guard(|s: &mut State, tx: &mut Tx| {
            s.toggle_handled();
            if s.handled_open {
                let last = s.handled.last().map_or("handled-fold".to_string(), |q| format!("row-handled-{}", q.question_id));
                tx.scroll_into_view(last);
            }
        }))
}

/// A fold row (the mock's `.lrow`): the question, then `→` the chief's answer.
pub fn fold_row(s: &State, item: &Item, p: &Palette) -> El {
    let selected = s.selected.as_ref() == Some(&item.target);
    let target = item.target.clone();
    let Target::Handled(id) = item.target else { return el() };
    let reason =
        s.handled.iter().find(|q| q.question_id == id).and_then(|q| q.chief.as_ref()).map(|c| c.reason.clone()).unwrap_or_default();
    // Keyed children and one shape for selected and unselected rows, as queue rows have: Rune
    // matches unkeyed children by position, so a changing set of siblings makes them fly.
    let row_key = format!("row-handled-{id}");
    let part = |name: &str| format!("{row_key}/{name}");
    let join = if selected { p.page } else { Color::TRANSPARENT };
    row()
        .key(row_key.clone())
        .ml(8.0)
        .pl(48.0)
        .pr(24.0)
        .py(8.0)
        .items_center()
        .hover_group()
        .help(reason)
        .corners([12.0, 0.0, 0.0, 12.0])
        .fill(if selected { p.page } else { Color::TRANSPARENT })
        .child(icon(&theme::JOIN_TOP, 12.0).key(part("join-top")).color(join).pin(None, Some(-12.0), Some(0.0), None).raise())
        .child(icon(&theme::JOIN_BOTTOM, 12.0).key(part("join-bottom")).color(join).pin(None, None, Some(0.0), Some(-12.0)).raise())
        .child(
            col()
                .key(part("body"))
                .grow(1.0)
                .min_w(0.0)
                .gap(2.0)
                .child(
                    text(item.text.clone())
                        .key(part("question"))
                        .font(sans(13.0, 400.0).lh(17.5))
                        .color(p.ink3)
                        .group_color(p.ink2)
                        .truncate(),
                )
                .child(
                    row()
                        .key(part("answer"))
                        .gap(6.0)
                        .items_center()
                        .child(icon(&theme::ARROW, 12.0).color(p.ink4))
                        .child(text(item.status.clone()).font(sans(13.0, 400.0).lh(17.5)).color(p.ink).truncate().grow(1.0).min_w(0.0)),
                ),
        )
        .on_press(super::guard(move |s: &mut State, _: &mut Tx| s.select(Some(target.clone()))))
}

/// The read-only sheet for a question the chief handled (the mock's `viewLedger`).
pub fn handled_view(s: &State, q: &Question, p: &Palette) -> El {
    let handle = format!("@{}", q.handle.trim_start_matches('@'));
    let label = s.model.lead(&q.lead_id).map(crate::model::label).filter(|l| !l.is_empty()).unwrap_or_else(|| q.lead_title.clone());
    let about = if label.is_empty() { handle } else { format!("{handle} · {label}") };
    let dismissed = handled_answer(q) == "dismissed";
    let reason = q.chief.as_ref().map(|c| c.reason.clone()).unwrap_or_default();
    let mut head = row().w_full().flex_wrap().gap(12.0).items_start().pb(12.0).child(
        text(if dismissed { "The chief dismissed it" } else { "The chief answered" }).font(sans(13.0, 600.0).lh(18.0)).color(p.ink2),
    );
    if !reason.is_empty() {
        head = head.child(text(format!("because {reason}")).font(sans(13.0, 400.0).lh(18.2)).color(p.ink3).wrap().min_w(0.0));
    }
    let mut card = col().key("handled-answer").w_full().mt(40.0).pt(24.0).px(28.0).pb(20.0).fill(p.wash).radius(12.0).child(head);
    if !dismissed {
        card = card.child(text(q.answer.clone()).font(serif(20.0, 400.0).lh(30.0)).color(p.ink).wrap());
    }
    let mut out = col()
        .key("focus-handled")
        .w_full()
        .child(kind_line(&theme::DONE, "Handled by the chief", 0.0, p))
        .child(title(q.body.lines().next().unwrap_or_default().trim().to_string(), p))
        .child(subtitle(about, p));
    if q.resolved_at > 0 {
        out = out.child(kvline(if dismissed { "Dismissed" } else { "Answered" }, &clock(q.resolved_at), p));
    }
    out.child(card)
}
