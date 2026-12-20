//! A done lead's sheet, the mock's `viewDone`: the lead's report as Markdown, then its changes,
//! one group each (the mock's `chgHtml`), and the feedback box.

use rune::{Color, Cycle, El, Span, Tx, col, el, icon, rich, row, text, text_input};

use super::change_glyph;
use super::lead::box_keys;
use super::sheet::{kind_line, kvline, markdown, shows_cost, title};
use crate::api::{Lead, LeadChange};
use crate::app::{Mode, State};
use crate::model::{self, ChangeLook};
use crate::review::{self, Checks};
use crate::theme::{self, Palette, mono, sans, serif};

/// The running checks' pulse, as the mock's `@keyframes pulse`.
const PULSE: &[(f32, f32)] = &[(0.0, 1.0), (0.5, 0.3), (1.0, 1.0)];

pub fn done(s: &State, lead: &Lead, p: &Palette) -> El {
    let mut out =
        col().key("focus-lead").w_full().child(kind_line(&theme::DONE, "Ready to review", 0.0, p)).child(title(model::label(lead), p));
    if shows_cost(lead.cost) {
        out = out.child(kvline("Cost", &format!("${:.2}", lead.cost), p));
    }
    if !lead.result.trim().is_empty() {
        out = out.child(col().key("report").w_full().pt(24.0).child(markdown(lead.result.trim(), 17.0, 28.0, p)));
    }
    if !lead.changes.is_empty() {
        out = out.child(changes(s, lead, p));
    }
    if s.dock.mode == Mode::Feedback {
        let who = format!("@{}", lead.handle.trim_start_matches('@'));
        let field = text_input(&s.dock.steer, serif(16.5, 400.0).lh(25.6))
            .key("feedback-field")
            .label(format!("Feedback for {who}"))
            .placeholder("What should change? Comments sent from Revu reach the lead without this box.", p.ink3)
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
            .child(super::sheet::section(&format!("Feedback for {who}"), p))
            .child(col().key("feedback").w_full().pt(16.0).px(20.0).pb(16.0).fill(p.wash).radius(12.0).child(field));
    }
    out
}

/// The mock's Changes section: its label with the lead's totals, then one group per change.
fn changes(s: &State, lead: &Lead, p: &Palette) -> El {
    let (added, deleted) = review::totals(&lead.changes);
    let several = lead.changes.len() > 1;
    let name = if several { format!("Changes · {}", lead.changes.len()) } else { "Change".to_string() };
    let header = row()
        .key("changes-head")
        .w_full()
        .items_center()
        .gap(10.0)
        .pt(40.0)
        .pb(12.0)
        .child(text(name).font(sans(13.0, 600.0).lh(16.0)).color(p.ink2))
        .child(el().grow(1.0))
        .child(text(format!("+{added}")).font(sans(13.0, 500.0)).color(p.ok))
        .child(text(format!("\u{2212}{deleted}")).font(sans(13.0, 500.0)).color(p.bad));
    let selected = s.selected_change(lead);
    let mut list = col().key("changes-list").w_full().gap(4.0);
    for (index, change) in lead.changes.iter().enumerate() {
        list = list.child(change_group(change, index, s.change_open(lead, index), several && index == selected, p));
    }
    col().key("changes").w_full().child(header).child(list)
}

fn state_ink(look: ChangeLook, p: &Palette) -> Color {
    match look {
        ChangeLook::Open => p.ink2,
        ChangeLook::Closed => p.bad,
        _ => p.ink3,
    }
}

/// One change, as the mock's `.chg`: a header that opens and selects it (caret, PR glyph, the PR
/// link or where the work is, the state word, checks and Review in Revu), the meta line, any
/// `gh` error, and the files while open. Every child is keyed from the group's key, since the
/// files and the error come and go.
fn change_group(change: &LeadChange, index: usize, open: bool, selected: bool, p: &Palette) -> El {
    let key = format!("change-{index}");
    let part = |name: &str| format!("{key}/{name}");
    let look = ChangeLook::of_change(change);
    let (glyph, tint) = change_glyph(look, p);
    let caret = if open { &theme::DOWN } else { &theme::RIGHT };
    let mut name = row().key(part("name")).gap(8.0).items_center().child(icon(glyph, 16.0).key(part("glyph")).color(tint));
    let mut head = row()
        .key(part("head"))
        .label(if open { "Hide files" } else { "Show files" })
        .w_full()
        .min_h(32.0)
        .gap(10.0)
        .items_center()
        .child(row().key(part("caret")).w(14.0).child(icon(caret, 14.0).color(p.ink3)));
    if let Some(pr) = &change.pr {
        name = name.child(
            row()
                .key(part("pr"))
                .label(format!("Open PR #{}", pr.number))
                .help("Open PR")
                .help_keys(["o"])
                .gap(5.0)
                .items_center()
                .hover_group()
                .child(text(format!("PR #{}", pr.number)).font(sans(14.5, 600.0)).color(p.ink))
                .child(icon(&theme::EXT, 12.0).color(p.ink3).group_color(p.ink))
                .on_press(super::guard(move |s: &mut State, tx: &mut Tx| s.open_pr(Some(index), tx))),
        );
        head =
            head.child(name).child(text(review::state_word(change)).key(part("state")).font(sans(13.0, 500.0)).color(state_ink(look, p)));
    } else {
        name = name.child(text(review::state_word(change)).key(part("where")).font(sans(14.5, 600.0)).color(p.ink));
        head = head.child(name);
    }
    head = head.child(el().key(part("gap")).grow(1.0));
    if let Some(checks) = Checks::of(change) {
        let (mark, ink) = match checks {
            Checks::Passing => (&theme::CHECK, p.ok),
            Checks::Failing => (&theme::X, p.bad),
            Checks::Running => (&theme::DOT, p.ink3),
        };
        let mut mark = icon(mark, 14.0).color(ink);
        if checks == Checks::Running {
            mark = mark.cycle(Cycle { period: 1.2, phase: 0.0, stops: PULSE, still: 1.0, fps: Cycle::DISPLAY_RATE });
        }
        head = head.child(
            row().key(part("checks")).gap(6.0).items_center().child(mark).child(text(checks.words()).font(sans(13.0, 400.0)).color(p.ink2)),
        );
    }
    head = head.child(revu_button(part("revu"), index, selected, p));
    let head = head.on_press(super::guard(move |s: &mut State, _: &mut Tx| s.toggle_change(index)));

    let (line, code) = review::meta(change);
    let mut spans: Vec<Span> = code.into_iter().map(|(a, b)| Span::new(a, b).mono().size(12.5).color(p.ink2)).collect();
    if let Some(at) = line.find('↑') {
        let end = line[at..].find(' ').map_or(line.len(), |n| at + n);
        spans.push(Span::new(at, end).weight(600.0).color(p.ink2));
    }
    let mut group = col()
        .key(key.clone())
        .w_full()
        .pt(10.0)
        .pb(8.0)
        .child(head)
        .child(rich(line, spans).key(part("meta")).font(sans(13.0, 400.0)).color(p.ink3).wrap().ml(24.0).mt(2.0));
    if !change.pr_error.is_empty() {
        group = group.child(text(change.pr_error.clone()).key(part("error")).font(sans(12.5, 400.0)).color(p.ink3).wrap().ml(24.0).mt(4.0));
    }
    if open && !change.files.is_empty() {
        let mut files = col().key(part("files")).w_full().pl(24.0).mt(8.0).mb(4.0);
        for (at, file) in change.files.iter().enumerate() {
            files = files.child(
                row()
                    .key(part(&format!("file-{at}")))
                    .w_full()
                    .py(4.0)
                    .gap(16.0)
                    .child(text(file.path.clone()).font(mono(12.5).lh(18.75)).color(p.ink2).truncate().grow(1.0).min_w(0.0))
                    .child(
                        row()
                            .gap(8.0)
                            .child(text(format!("+{}", file.added)).font(mono(12.5).lh(18.75)).color(p.ok))
                            .child(text(format!("\u{2212}{}", file.deleted)).font(mono(12.5).lh(18.75)).color(p.bad)),
                    ),
            );
        }
        group = group.child(files);
    }
    group
}

/// The mock's `.btn.rvb`: a ghost button that opens the change in Revu. With several changes the
/// selected one's is tinted, since `D` opens that one.
fn revu_button(key: String, index: usize, selected: bool, p: &Palette) -> El {
    row()
        .key(key)
        .label("Review in Revu")
        .h(30.0)
        .px(10.0)
        .gap(8.0)
        .items_center()
        .radius(8.0)
        .fill(if selected { p.hover } else { Color::TRANSPARENT })
        .hover_fill(p.hover)
        .hover_group()
        .help("Key")
        .help_keys(["D"])
        .child(icon(&theme::CODE, 14.0).color(p.ink2).group_color(p.ink))
        .child(text("Review in Revu").font(sans(13.0, 550.0)).color(p.ink2).group_color(p.ink))
        .on_press(super::guard(move |s: &mut State, tx: &mut Tx| s.open_revu(Some(index), tx)))
}
