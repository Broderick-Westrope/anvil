//! The chief's conversation: full width as home, or slid over a sheet from its rail. It draws
//! the "New since" divider with "Since you last looked" under it, Brodie's prompts on a band in
//! sans and the chief's replies in serif, silent wakes folded into one line, the composer, and
//! the Chief handled fold with its read-only sheet.

use std::f32::consts::FRAC_PI_2;

use rune::{
    Color, Cx, Cycle, El, IntersectionEntry, IntersectionSpec, Key, KeyEvent, ScrollSpec, Span, SurfaceFit, Transition, Tx, col, el, icon,
    memo, rich, row, text, text_input,
};

use super::fit::{clipped, prose};
use super::sheet::{Look, body, kind_line, kvline, markdown, rendered, subtitle, title};
use crate::api::Question;
use crate::app::State;
use crate::attachments;
use crate::chat::{self, Entry, Line};
use crate::chief::handled_answer;
use crate::model::{self, Item, Target};
use crate::quote::Source;
use crate::theme::{self, Palette, sans, serif};
use crate::time::{clock, day_month, midnight};

pub fn rail(s: &State, p: &Palette) -> El {
    let word =
        text("Chief").font(sans(12.5, 500.0).lh(16.0)).color(p.ink3).group_color(p.ink).w(32.0).absolute(-8.0, 9.0).rotate(FRAC_PI_2);
    col()
        .key("chief-rail")
        .label("Chief")
        .w(theme::RAIL_WIDTH / s.sizes.view_zoom())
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

pub fn overlay(s: &State, width: f32, toast_spacer: Option<El>, p: &Palette) -> Option<El> {
    if !s.chief_open {
        return None;
    }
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
                .help("Close chief (\\ or esc)")
                .child(icon(&theme::PANEL, 16.0).color(p.ink3).group_color(p.ink))
                .on_press(super::guard(|s: &mut State, _: &mut Tx| s.toggle_chief())),
        );
    Some(
        col()
            .key("chief-pane")
            .w(width)
            .h_full()
            .pin(None, Some(0.0), Some(0.0), Some(0.0))
            .fill(p.side)
            .border(1.0, p.line)
            .shadow(0.0, 40.0, theme::rgb(0x000000).alpha(0.45))
            .transition(Transition::offset(width, 0.0))
            .raise()
            .on_press(|_: &mut State| {})
            .child(head)
            .child(thread(s, false, p))
            .children(toast_spacer)
            .child(col().key("chief-compose").w_full().px(12.0).pb(12.0).child(composer(s, p))),
    )
}

pub fn home(s: &State, toast_spacer: Option<El>, p: &Palette) -> El {
    col().key("chief-home").w_full().grow(1.0).min_h(0.0).child(thread(s, true, p)).children(toast_spacer).child(
        row()
            .key("chief-compose")
            .w_full()
            .px(gutter(s))
            .pb(16.0)
            .justify_center()
            .child(super::measured(col().w_full(), theme::HOME_MEASURE, 0.0, s).child(composer(s, p))),
    )
}

/// How far a compaction's chevron sits left of its words. A narrow list's entries pad by more;
/// a wide list pads by it on both sides, and its compactions reach into that padding.
const HANG: f32 = 18.0;

fn gutter(s: &State) -> f32 {
    (theme::HOME_GUTTER / s.sizes.view_zoom()).max(HANG)
}

fn thread(s: &State, wide: bool, p: &Palette) -> El {
    let pad = if wide { 0.0 } else { 20.0 };
    let mut list = col().key("chief-list").w_full().pt(if wide { 40.0 } else { 12.0 }).pb(24.0).gap(if wide { 32.0 } else { 40.0 });
    if wide {
        list = super::measured(list.px(HANG), theme::HOME_MEASURE, HANG, s);
    }
    let held = s.entries();
    let mut since = super::home::since(s, p).map(|block| col().key("home-wrap").w_full().px(pad).child(block));
    let loading = s.data_dir.is_some() && s.chief_pane.sync.listed.is_none() && s.chief_pane.chat.is_some();
    if held.is_empty() && since.is_none() && s.model.scanned && s.model.chief().is_none() {
        list = list.child(
            text("No chief is running")
                .key("chief-none")
                .font(serif(21.0, 450.0).lh(26.0))
                .color(p.ink2)
                .px(if wide { 0.0 } else { 24.0 })
                .py(8.0),
        );
    } else if held.is_empty() && since.is_none() && !loading {
        let tell = "Think a problem through here. Tell it start … and a lead appears in the queue.";
        let start = tell.find("start …").unwrap_or(0);
        list = list.child(
            col()
                .key("chief-empty")
                .px(if wide { 0.0 } else { 24.0 })
                .py(8.0)
                .child(text("No conversation yet").font(serif(21.0, 450.0).lh(26.0)).color(p.ink).pb(8.0))
                .child(prose(
                    rich(tell, vec![Span::new(start, start + "start …".len()).italic()]).font(serif(16.0, 400.0).lh(25.6)).color(p.ink2),
                )),
        );
    }
    let hidden = held.len().saturating_sub(chat::SHOWN);
    if hidden > 0 {
        list = list.child(text("Earlier messages in the TUI").key("chief-earlier").font(sans(12.5, 400.0)).color(p.ink4).px(pad));
    }
    let divider = s.divider();
    let links = s.linking().version;
    for entry in &held[hidden..] {
        let id = entry.id();
        if let Some((_, read_at)) = divider.as_ref().filter(|(at, _)| at == id) {
            list = list.child(new_since(*read_at, s.wall(), p));
            list = list.children(since.take());
        }
        let drawn = match entry {
            Entry::Line(line) => {
                let version = (line.text().len(), line.quote.clone(), line.pending, line.files.len(), links, wide);
                memo(format!("chief-line-{}", line.id), version, || message(s, line, pad, p))
            }
            Entry::Compaction(line) => {
                let size = line.compacted.as_ref().map(|c| (c.summary.len(), c.tokens_before, c.tokens_after));
                let version = (s.chief_pane.compactions_open.contains(&line.id), size, links, wide, midnight(s.wall()));
                memo(format!("chief-compaction-{}", line.id), version, || compaction(s, line, pad, p))
            }
            Entry::Wakes { key, turns, updates, failed, .. } => wakes(key, *turns, *updates, *failed, pad, p),
            Entry::WakeEnded { key, finish, .. } => wake_ended(key, finish, pad, p),
        };
        list = list.child(watched(drawn, id.to_string()));
    }
    list = list.children(since);
    if s.chief_pane.chat.as_ref().is_some_and(|chat| chat.thinking()) {
        let dot = |phase: f32| {
            el().size(5.0, 5.0).radius(2.5).fill(p.ink3).cycle(Cycle {
                period: 1.0,
                phase,
                stops: theme::PULSE,
                still: 1.0,
                fps: Cycle::DISPLAY_RATE,
            })
        };
        list = list.child(
            row()
                .key("chief-think")
                .label("The chief is thinking")
                .px(pad)
                .py(2.0)
                .gap(4.0)
                .child(dot(0.0))
                .child(dot(0.15))
                .child(dot(0.3)),
        );
    }
    list = list.child(el().key("chief-end").h(1.0));
    let scroll = col().key("chief-msgs").w_full().grow(1.0).min_h(0.0).scroll(ScrollSpec::stick_bottom());
    if wide {
        return scroll.items_center().px(gutter(s) - HANG).child(list);
    }
    scroll.child(list)
}

const IN_VIEW: f32 = 60.0;
const THRESHOLDS: [f32; 14] = [0.0, 0.01, 0.02, 0.03, 0.05, 0.08, 0.1, 0.15, 0.2, 0.3, 0.5, 0.7, 0.9, 1.0];

fn watched(entry: El, id: String) -> El {
    let spec = IntersectionSpec::new().thresholds(&THRESHOLDS);
    entry.on_intersection(spec, move |s: &mut State, seen: IntersectionEntry, _: &mut Tx| {
        let shown = seen.intersection_rect[3];
        if seen.is_intersecting && shown >= IN_VIEW.min(seen.target_rect[3] - 1.0) {
            s.unread.visible.insert(id.clone());
        } else {
            s.unread.visible.remove(&id);
        }
    })
}

fn since_words(read_at: i64, now: i64) -> String {
    if midnight(read_at) >= midnight(now) {
        return clock(read_at);
    }
    let days = (midnight(now) - midnight(read_at) + 43_200_000) / 86_400_000;
    let day = if days == 1 { "yesterday".to_string() } else { format!("{days} days ago") };
    format!("{day} {}", clock(read_at))
}

fn new_since(read_at: i64, now: i64, p: &Palette) -> El {
    let rule = || el().h(1.0).grow(1.0).fill(p.accent).opacity(0.5);
    row()
        .key("chief-divider")
        .w_full()
        .gap(12.0)
        .items_center()
        .child(rule())
        .child(text(format!("New since {}", since_words(read_at, now))).font(sans(12.5, 600.0)).color(p.accent))
        .child(rule())
}

fn wakes(key: &str, turns: usize, updates: usize, failed: usize, pad: f32, p: &Palette) -> El {
    let noun = if turns == 1 { "wake turn" } else { "wake turns" };
    let mut help = match updates {
        0 => "The chief acted without writing".to_string(),
        1 => "Handled 1 lead update".to_string(),
        n => format!("Handled {n} lead updates"),
    };
    let head = format!("{turns} {noun}, nothing written here");
    let mut spans = Vec::new();
    let mut line = head.clone();
    if failed > 0 {
        let part = if failed == 1 { " · 1 tool call failed".to_string() } else { format!(" · {failed} tool calls failed") };
        spans.push(Span::new(line.len() + 3, line.len() + part.len()).color(p.bad));
        line.push_str(&part);
        help.push_str(&part);
    }
    rich(line, spans).key(format!("chief-wakes-{key}")).label(help.clone()).help(help).font(sans(13.0, 400.0)).color(p.ink3).px(pad)
}

fn wake_ended(key: &str, finish: &str, pad: f32, p: &Palette) -> El {
    let (words, ink) = match finish {
        "error" => ("A wake turn failed".to_string(), p.bad),
        "canceled" => ("A wake turn was cancelled".to_string(), p.ink3),
        "max_tokens" => ("A wake turn hit its token limit".to_string(), p.bad),
        "content_filter" => ("A wake turn was refused".to_string(), p.bad),
        other => (format!("A wake turn ended: {other}"), p.ink3),
    };
    prose(text(words).key(format!("chief-wake-ended-{key}")).font(sans(13.0, 400.0)).color(ink)).px(pad)
}

fn compact_tokens(n: u64) -> String {
    match n {
        1_000_000.. => format!("{:.1}M", n as f64 / 1_000_000.0),
        1000.. => format!("{}k", (n + 500) / 1000),
        _ => n.to_string(),
    }
}

const FAILED_COMPACTION: &str = "Summary failed, so nothing was compacted";

fn compaction_words(before: u64, after: u64, at: i64, now: i64) -> String {
    let size = if after > 0 { format!("{} → {}", compact_tokens(before), compact_tokens(after)) } else { compact_tokens(before) };
    let when = if midnight(at) >= midnight(now) { clock(at) } else { format!("{} {}", day_month(at), clock(at)) };
    format!("Context compacted: {size}, {when}")
}

fn compaction(s: &State, line: &Line, pad: f32, p: &Palette) -> El {
    let key = format!("chief-compaction-{}", line.id);
    let part = |name: &str| format!("{key}/{name}");
    let Some(done) = &line.compacted else {
        let mut failed = col()
            .key(key.clone())
            .w_full()
            .px(pad)
            .gap(4.0)
            .child(prose(text(FAILED_COMPACTION).key(part("failed")).font(sans(13.0, 400.0)).color(p.bad)));
        let details = line.text();
        if !details.is_empty() {
            failed = failed.child(prose(text(details).key(part("details")).font(sans(12.5, 400.0)).color(p.ink3)));
        }
        return failed;
    };
    let open = s.chief_pane.compactions_open.contains(&line.id);
    let id = line.id.clone();
    let head = row()
        .key(part("head"))
        .label("Context compacted")
        .help(if open { "Hide the summary" } else { "Show the summary" })
        .items_center()
        .pl(HANG)
        .hover_group()
        .child(
            icon(if open { &theme::DOWN } else { &theme::RIGHT }, 12.0)
                .key(part("chevron"))
                .color(p.ink3)
                .group_color(p.ink)
                .absolute(0.0, 3.0),
        )
        .child(
            text(compaction_words(done.tokens_before, done.tokens_after, line.at, s.wall()))
                .key(part("words"))
                .font(sans(13.0, 400.0))
                .color(p.ink3)
                .group_color(p.ink)
                .truncate(),
        )
        .on_press(super::guard(move |s: &mut State, _: &mut Tx| {
            if !s.chief_pane.compactions_open.remove(&id) {
                s.chief_pane.compactions_open.insert(id.clone());
            }
        }));
    let reach = if pad == 0.0 { HANG } else { 0.0 };
    let mut out = col().key(key.clone()).mx(-reach).pl(pad + reach - HANG).pr(pad + reach).gap(12.0).child(head);
    if open {
        out = out.child(
            col()
                .key(part("summary"))
                .w_full()
                .pl(HANG + 12.0)
                .child(el().key(part("rule")).w(2.0).h_full().fill(p.line).absolute(HANG, 0.0))
                .child(markdown(s, &done.summary, 16.0, 25.9, p)),
        );
    }
    out
}

/// A message, keyed by its ID and its parts from that key, so a new or streaming message never
/// takes another's place (Rune matches unkeyed children by position).
fn message(s: &State, line: &Line, pad: f32, p: &Palette) -> El {
    let line_key = format!("chief-line-{}", line.id);
    let part = |name: &str| format!("{line_key}/{name}");
    let time = text(clock(line.at)).key(part("time")).font(sans(11.5, 400.0)).color(p.ink4).group_opacity(0.0, 1.0);
    if line.you() {
        let mut body = col().key(part("body")).w_full().gap(8.0);
        if let Some(quote) = &line.quote {
            let quote = quote.strip_suffix(':').unwrap_or(quote);
            let handle = quote.split_whitespace().next().unwrap_or_default().len();
            body = body.child(
                row().key(part("quote")).w_full().pl(12.0).py(2.0).child(el().w(2.0).h_full().fill(p.line).absolute(0.0, 0.0)).child(
                    clipped(
                        rich(quote.to_string(), vec![Span::new(0, handle).weight(600.0).color(p.ink2)])
                            .selectable(true)
                            .font(sans(13.0, 400.0))
                            .color(p.ink3),
                    ),
                ),
            );
        }
        body = body.child(col().key(part("text")).w_full().child(rendered(
            s,
            &line.text(),
            Look::page(sans(14.5, 400.0).lh(22.5), true, p),
            p,
        )));
        if !line.files.is_empty() {
            let files = format!("Attached {}", line.files.join(", "));
            body = body.child(
                rich(files, vec![Span::new(0, "Attached".len()).weight(600.0).color(p.ink2)])
                    .key(part("files"))
                    .selectable(true)
                    .font(sans(13.0, 400.0))
                    .color(p.ink3)
                    .truncate(),
            );
        }
        let band = col().key(line_key.clone()).w_full().px(20.0).py(14.0).fill(p.band).hover_group();
        let band = if pad == 0.0 { band.radius(12.0) } else { band };
        return band.child(time.pin(None, Some(-20.0), Some(20.0), None)).child(body);
    }
    let id = line.id.clone();
    col()
        .key(line_key.clone())
        .w_full()
        .px(pad)
        .hover_group()
        .on_selection_change(move |s: &mut State, change, _: &mut Tx| s.selection_in(Source::Reply(id.clone()), change))
        .child(time.pin(None, Some(-18.0), Some(pad.max(8.0)), None))
        .child(col().key(part("body")).w_full().child(markdown(s, &line.text(), 16.0, 25.9, p)))
}

const QUOTE_H: f32 = 28.0;
const QUOTE_W: f32 = 64.0;
const QUOTE_GAP: f32 = 6.0;

/// The Quote button over a settled selection in one of the chief's replies, on a sheet or in
/// Today, at its first line still in view, under its last when there's no room above, and pinned
/// to the top of the scrolled area when there's no room below either, so it never covers the
/// composer or the dock. It shows only over boxes inside the reply, sheet or Today group the
/// offer came from, so a selection made elsewhere never shows it, and on a sheet only over boxes
/// the chief's overlay leaves uncovered. It reads them only while an offer waits, since a view
/// reading them re-runs on every drag move. It hides while an overlay is open, keeping the offer
/// for when it closes.
pub fn quote_button(s: &State, cx: &mut Cx<State>, width: f32, p: &Palette) -> Option<El> {
    let offer = s.quote_offer.as_ref().filter(|_| !s.overlays.any_open())?;
    let (view, within, right) = match &offer.source {
        Source::Reply(line) => (cx.layout("chief-msgs")?, Some(cx.window_layout(&format!("chief-line-{line}"))?), width),
        Source::Sheet(target) => {
            let right = if s.chief_open { width - theme::chief_width(width) } else { width };
            (cx.layout(&super::sheet_scroll_key(target))?, None, right)
        }
        Source::Today => (cx.layout("queue-scroll")?, Some(cx.window_layout("today")?), width),
    };
    let (top, bottom) = (view[1], view[1] + view[3]);
    let rects = cx.selection_rects();
    let in_box = |r: &[f32; 4], a: [f32; 4]| {
        r[0] >= a[0] - 0.5 && r[0] + r[2] <= a[0] + a[2] + 0.5 && r[1] >= a[1] - 0.5 && r[1] + r[3] <= a[1] + a[3] + 0.5
    };
    let inside = |r: &&[f32; 4]| within.is_none_or(|a| in_box(r, a)) && r[0] < right;
    let shown: Vec<_> = rects.iter().filter(inside).filter(|r| r[1] + r[3] > top && r[1] < bottom).collect();
    let (first, last) = (shown.first()?, shown.last()?);
    let above = first[1] - QUOTE_GAP - QUOTE_H;
    let below = (last[1] + last[3] + QUOTE_GAP).min(bottom - QUOTE_H - QUOTE_GAP);
    let y = if above >= top {
        above
    } else if below > last[1] + last[3] {
        below
    } else {
        top + QUOTE_GAP
    };
    let x = first[0].clamp(8.0, (right - QUOTE_W - 8.0).max(8.0));
    let label = match &offer.source {
        Source::Reply(_) => "Quote in your reply",
        Source::Sheet(_) | Source::Today => "Quote to the chief",
    };
    Some(
        row()
            .key("chief-quote")
            .role("button")
            .label(label)
            .help(label)
            .absolute(x, y)
            .w(QUOTE_W)
            .h(QUOTE_H)
            .justify_center()
            .items_center()
            .fill(p.wash)
            .radius(8.0)
            .border(1.0, theme::rgb(0xffffff).alpha(0.07))
            .shadow(4.0, 16.0, theme::rgb(0x000000).alpha(0.45))
            .hover_group()
            .raise()
            .keeps_text_selection()
            .child(text("Quote").font(sans(12.5, 500.0)).color(p.ink2).group_color(p.ink))
            .on_press(super::guard(|s: &mut State, tx: &mut Tx| s.quote_selection(tx))),
    )
}

fn composer_keys(_: &mut State, ev: &KeyEvent, tx: &mut Tx) -> bool {
    if ev.key == Key::Escape {
        tx.blur();
        return true;
    }
    false
}

fn composer(s: &State, p: &Palette) -> El {
    let mut out = col().key("composer").w_full();
    if let Some(chat) = &s.chief_pane.chat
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
    let focused = s.composer.focused || s.drop_over;
    let mut card = col()
        .key("chief-box")
        .w_full()
        .radius(12.0)
        .fill(p.field)
        .border(if focused { 1.5 } else { 1.0 }, if focused { p.ink3 } else { p.line })
        .pt(8.0);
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
                .child(text(attach.handle.clone()).key("chief-chip/handle").font(sans(12.5, 600.0)).color(p.ink).truncate())
                .child(text(attach.kind.clone()).key("chief-chip/kind").font(sans(12.5, 400.0)).color(p.ink3).truncate())
                .child(clipped(text(attach.snippet.clone()).key("chief-chip/snippet").font(serif(14.0, 400.0).italic()).color(p.ink2)))
                .child(
                    row()
                        .key("chief-chip-remove")
                        .label("Remove quote")
                        .padding(4.0)
                        .radius(6.0)
                        .hover_fill(p.hover)
                        .hover_group()
                        .child(icon(&theme::X, 14.0).color(p.ink3).group_color(p.ink))
                        .on_press(super::guard(|s: &mut State, _: &mut Tx| s.attach = None)),
                ),
        );
    }
    if !s.tray.items.is_empty() {
        card = card.child(tray(s, p));
    }
    card = card
        .child(
            col().key("chief-box/field").w_full().pt(4.0).px(16.0 - super::field::OUTSET).pb(8.0).child(super::field::markdown_field(
                text_input(&s.composer, serif(16.0, 400.0).lh(24.8))
                    .key("composer-field")
                    .label("Message the chief")
                    .placeholder("Message the chief…", p.ink3)
                    .placeholder_font(serif(16.0, 400.0).lh(24.8).italic())
                    .color(p.ink)
                    .caret_color(p.ink)
                    .w_full()
                    .return_inserts_newline(true)
                    .on_edit(|s: &mut State| &mut s.composer)
                    .on_submit(|s: &mut State, tx: &mut Tx| s.send_chief(tx))
                    .on_input_paste(|s: &mut State, content, tx| s.paste_composer(content, tx))
                    .on_input_key(composer_keys),
                &s.composer,
                |s| &mut s.composer,
                13.0,
                (2, 7),
                p,
            )),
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
                .child(text(COMPOSER_HINT).font(sans(11.5, 400.0)).color(p.ink4).truncate()),
        );
    out.child(card)
}

const COMPOSER_HINT: &str = "⌘Enter sends · queues while the chief works";

fn tray(s: &State, p: &Palette) -> El {
    let mut chips = row().key("chief-tray/chips").w_full().gap(8.0).flex_wrap();
    for held in &s.tray.items {
        let key = format!("chief-tray/{}", held.id);
        let mut chip = row()
            .key(key.clone())
            .label(held.file.name.clone())
            .help(held.file.path.clone())
            .h(attachments::THUMB + 8.0)
            .padding(4.0)
            .pr(6.0)
            .gap(8.0)
            .items_center()
            .radius(8.0)
            .fill(p.wash);
        chip = match held.thumb.as_ref().filter(|thumb| thumb.error().is_none()) {
            Some(thumb) => chip.child(
                el().key(format!("{key}/thumb"))
                    .size(attachments::THUMB, attachments::THUMB)
                    .radius(5.0)
                    .pixels_fit(thumb.pixels(), SurfaceFit::Fill),
            ),
            None => chip.child(
                text(held.file.name.clone())
                    .key(format!("{key}/name"))
                    .font(sans(12.5, 500.0))
                    .color(p.ink)
                    .pl(6.0)
                    .max_w(220.0)
                    .truncate(),
            ),
        };
        let id = held.id;
        chip = chip.child(
            row()
                .key(format!("{key}/remove"))
                .label(format!("Remove {}", held.file.name))
                .padding(4.0)
                .radius(6.0)
                .hover_fill(p.hover)
                .hover_group()
                .child(icon(&theme::X, 14.0).color(p.ink3).group_color(p.ink))
                .on_press(super::guard(move |s: &mut State, _: &mut Tx| s.tray.remove(id))),
        );
        chips = chips.child(chip);
    }
    col().key("chief-tray").w_full().max_h(112.0).scroll(ScrollSpec::default()).px(12.0).pt(4.0).child(chips)
}

/// The fold's header, `› Chief handled N`: at the foot of the queue while closed, under the
/// groups while open.
pub fn fold_header(s: &State, p: &Palette) -> El {
    let chevron = if s.handled.open { &theme::DOWN } else { &theme::RIGHT };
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
        .child(text(s.handled.questions.len().to_string()).font(sans(13.0, 500.0).lh(16.0)).color(p.ink3))
        .on_press(super::guard(|s: &mut State, tx: &mut Tx| {
            s.handled.toggle();
            if s.handled.open {
                let last = s.handled.questions.last().map_or("handled-fold".to_string(), |q| format!("row-handled-{}", q.question_id));
                tx.scroll_into_view(last);
            }
        }))
}

/// A fold row (the mock's `.lrow`): the question, then `→` the chief's answer.
pub fn fold_row(s: &State, item: &Item, p: &Palette) -> El {
    let selected = s.selected.as_ref() == Some(&item.target);
    let target = item.target.clone();
    let Target::Handled(id) = item.target else { return el() };
    let reason = s.handled.question(id).and_then(|q| q.chief.as_ref()).map(|c| c.reason.clone()).unwrap_or_default();
    // Keyed children and one shape for selected and unselected rows, as queue rows have: Rune
    // matches unkeyed children by position, so a changing set of siblings makes them fly.
    let row_key = format!("row-handled-{id}");
    let part = |name: &str| format!("{row_key}/{name}");
    let join = if selected { p.page } else { Color::TRANSPARENT };
    let copies = super::row_copies(s, item);
    let shape = row()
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
                        .child(clipped(text(item.status.clone()).font(sans(13.0, 400.0).lh(17.5)).color(p.ink))),
                ),
        )
        .on_press(super::guard(move |s: &mut State, _: &mut Tx| s.open_row(target.clone())));
    crate::copy::on_right_click(shape, copies)
}

/// The read-only sheet for a question the chief handled (the mock's `viewLedger`).
pub fn handled_view(s: &State, q: &Question, p: &Palette) -> El {
    let handle = model::at_handle(&q.handle);
    let handle_len = handle.len();
    let label = s.model.lead(&q.lead_id).map(crate::model::label).filter(|l| !l.is_empty()).unwrap_or_else(|| q.lead_title.clone());
    let about = if label.is_empty() { handle } else { format!("{handle} · {label}") };
    let dismissed = handled_answer(q) == "dismissed";
    let reason = q.chief.as_ref().map(|c| c.reason.trim().to_string()).unwrap_or_default();
    let (head, rest) = crate::model::question_title(&q.body);
    let word = if dismissed { "The chief dismissed it" } else { "The chief answered" };
    let mut card = super::shell::card(col().key("handled-answer").w_full().mt(40.0).pt(24.0).px(28.0).pb(20.0).gap(12.0), p)
        .child(text(word).key("handled-answer/word").font(sans(13.0, 600.0).lh(18.0)).color(p.ink2));
    if !dismissed {
        let answer = memo("handled-answer-md", (q.answer.clone(), s.linking().version), || body(s, &q.answer, false, p));
        card = card.child(col().key("handled-answer/text").w_full().child(answer));
    }
    if !reason.is_empty() {
        card = card.child(
            col()
                .key("handled-why")
                .w_full()
                .pt(4.0)
                .gap(4.0)
                .child(text("Why the chief settled it").font(sans(12.5, 600.0).lh(17.0)).color(p.ink3))
                .child(col().key("handled-why/text").w_full().child(memo("handled-why-md", (reason.clone(), s.linking().version), || {
                    rendered(s, &reason, Look::page(sans(13.5, 400.0).lh(20.0), false, p), p)
                }))),
        );
    }
    let lead = s.model.lead(&q.lead_id).or_else(|| s.home.lead(&q.lead_id));
    let about = match lead {
        Some(lead) => super::sheet::lead_link(
            prose(
                rich(about.clone(), vec![Span::new(0, handle_len.min(about.len())).color(p.accent)])
                    .key("focus-subtitle")
                    .font(sans(13.0, 400.0))
                    .color(p.ink3),
            )
            .pb(8.0),
            lead.session_id.clone(),
            &model::at_handle(&q.handle),
        ),
        None => subtitle(about, p),
    };
    let mut out = col()
        .key("focus-handled")
        .w_full()
        .child(kind_line(&theme::DONE, "Handled by the chief", "", None, p))
        .child(title(head, p))
        .child(about)
        .children(lead.and_then(|lead| super::sheet::asked(s.asked_or_brief_line(lead), p)));
    if q.resolved_at > 0 {
        out = out.child(kvline(if dismissed { "Dismissed" } else { "Answered" }, &clock(q.resolved_at), p));
    }
    if !rest.trim().is_empty() {
        let question = memo("handled-question-md", (rest.clone(), s.linking().version), || body(s, &rest, false, p));
        out = out.child(col().key("handled-question").w_full().mt(28.0).child(question));
    }
    out.child(card)
}

#[cfg(test)]
mod tests {
    use rune::time::LocalTime;

    use super::{compaction_words, since_words};

    #[test]
    fn the_divider_names_the_day_when_it_isnt_today() {
        let now = crate::fixture::NOW;
        let midnight = crate::time::midnight(now);
        assert!(!since_words(midnight + 60_000, now).contains("yesterday"));
        assert!(since_words(midnight - 3_600_000, now).starts_with("yesterday "));
        assert!(since_words(midnight - 3 * 86_400_000 + 1, now).starts_with("3 days ago "));
    }

    #[test]
    fn a_compaction_line_rounds_its_sizes_and_names_the_day_when_it_isnt_today() {
        let now = crate::fixture::NOW;
        let midnight = crate::time::midnight(now);
        let today = midnight + 14 * 3_600_000 + 32 * 60_000;
        assert_eq!(compaction_words(631_226, 58_400, today, now), "Context compacted: 631k → 58k, 14:32");
        assert_eq!(compaction_words(999, 0, today, now), "Context compacted: 999, 14:32", "no size after on an older compaction");
        assert_eq!(compaction_words(1_049_000, 58_400, today, now), "Context compacted: 1.0M → 58k, 14:32");
        let earlier = LocalTime::at(midnight - 3_600_000);
        let words = compaction_words(1_500, 600, midnight - 3_600_000, now);
        assert!(words.starts_with(&format!("Context compacted: 2k → 600, {} ", earlier.day)), "{words}");
        assert!(words.ends_with(" 23:00"), "{words}");
    }
}
