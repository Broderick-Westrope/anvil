//! Today, the day-and-asks mock's group at the top of the queue column: the chief's todo list,
//! open items numbered with their next step muted beneath, the current one's number in the
//! accent, completed ones struck through at the foot with a check. Not a queue group: nothing in
//! it is a row, so it has no hover fill, no selection and no place in `j`/`k`.

use std::hash::{Hash, Hasher};
use std::rc::Rc;

use rune::{El, LinkPaint, Span, Tx, col, icon, memo, row, text};
use rune_kit::{Markdown, MarkdownStyle};

use super::text::prose;
use crate::app::State;
use crate::copy;
use crate::links;
use crate::model::Group;
use crate::theme::{self, Palette, sans, serif};
use crate::today::{self, Line, Targets};

pub fn group(s: &State, groups: &[Group], p: &Palette) -> Option<El> {
    let todos = &s.chat.as_ref()?.todos;
    if todos.is_empty() {
        return None;
    }
    let targets = Rc::new(Targets::new(groups, &s.model));
    let mut hasher = std::collections::hash_map::DefaultHasher::new();
    (&*targets, s.linking().version).hash(&mut hasher);
    let version = hasher.finish();
    let mut list = col().key("today-lines").w_full().gap(12.0);
    for (index, line) in today::lines(todos).into_iter().enumerate() {
        list = list.child(item(s, index, &line, &targets, version, p));
    }
    let header = row()
        .key("today-header")
        .w_full()
        .items_center()
        .px(24.0)
        .pt(16.0)
        .pb(8.0)
        .child(text("Today").font(sans(13.0, 600.0).lh(16.0)).color(p.ink2));
    Some(col().key("today").label("Today's focus").w_full().child(header).child(list).on_press(super::inert))
}

fn item(s: &State, index: usize, line: &Line, targets: &Rc<Targets>, version: u64, p: &Palette) -> El {
    let part = |name: &str| format!("today-line-{index}/{name}");
    let marker = match line.number {
        Some(number) => {
            let ink = if line.current { p.accent } else { p.ink3 };
            let label = if line.current { format!("{number}, the current focus") } else { number.to_string() };
            text(number.to_string()).key(part("number")).label(label).font(sans(13.0, 600.0).lh(20.0)).color(ink)
        }
        None => row().key(part("check")).label("Done").h(20.0).items_center().child(icon(&theme::CHECK, 14.0).color(p.ink4)),
    };
    let mut body = col().key(part("body")).grow(1.0).min_w(0.0);
    if line.done() {
        let title = line.todo.content.clone();
        let len = title.len();
        body =
            body.child(prose(text(title).key(part("title")).font(serif(15.0, 400.0).lh(20.25)).color(p.ink3).strike(0, len, Some(p.ink4))));
    } else {
        let content = line.todo.content.clone();
        let title = memo(part("title-md"), (content.clone(), version), || {
            linked(s, &content, serif(15.0, 400.0).lh(20.25), p.ink, targets.clone(), version, p)
        });
        body = body.child(col().key(part("title")).w_full().child(title));
        if !line.todo.active_form.is_empty() {
            let next = line.todo.active_form.clone();
            let next_md = memo(part("next-md"), (next.clone(), version), || {
                linked(s, &next, sans(12.5, 400.0).lh(17.5), p.ink3, targets.clone(), version, p)
            });
            body = body.child(col().key(part("next")).w_full().mt(2.0).child(next_md));
        }
    }
    let mut out = row().key(format!("today-line-{index}")).w_full().px(24.0).gap(12.0).items_start();
    if line.current {
        out = out.child(col().key(part("current")).w(20.0).child(marker));
    } else {
        out = out.child(col().key(part("mark")).w(20.0).child(marker));
    }
    out.child(body)
}

/// A Today item's text as Markdown, linking `@handle`s to their leads, q-refs to their rows,
/// bare `#N` to an open lead's PR, and full URLs, nothing else; inline code that is only a
/// handle, a q-ref or a bare `#N` links the same way.
fn linked(s: &State, source: &str, body: rune::TextStyle, ink: rune::Color, targets: Rc<Targets>, version: u64, p: &Palette) -> El {
    let style = MarkdownStyle::neutral(true)
        .text(ink)
        .muted(p.ink3)
        .link(ink)
        .inline_code_bg(p.hover)
        .inline_code_text(ink)
        .body_font(body)
        .paragraph_margin(0.0, 0.0)
        .strong_weight(600.0);
    let linking = s.linking();
    let (mention, code, help) = (linking.clone(), linking.clone(), linking.clone());
    let code_targets = targets.clone();
    let (accent, handle_ink, rule) = (p.accent, p.ink2, p.ink4);
    Markdown::new(source)
        .wrap_anywhere(true)
        .html_as_text(true)
        .text_links(version, move |run: &str| {
            let mut found = links::mentions(run, &mention);
            found.extend(today::links(run, &targets));
            found
        })
        .code_link(accent, move |text: &str| links::code(text, &code).or_else(|| today::code_link(text, &code_targets)))
        .link_style(move |url| Some(look(url, accent, handle_ink, rule)))
        .link_targets(move |url| !matches!(links::follow(url, &linking.home_dir), links::Destination::Refused))
        .link_help(move |url| {
            Some(if url.starts_with(links::LEAD) {
                "Open this lead".to_string()
            } else if let Some(id) = url.strip_prefix(today::QUESTION) {
                format!("Open q{id}")
            } else {
                help.help(url)
            })
        })
        .on_link_tx(|s: &mut State, url: &str, tx: &mut Tx| {
            if !s.take_swallowed() {
                s.follow_link(url, tx);
            }
        })
        .on_link_secondary(|s: &mut State, url: &str, at, tx: &mut Tx| {
            if !s.take_swallowed() {
                copy::menu(vec![copy::of_link(url, &s.linking())], Some(url.to_string()), at, tx);
            }
        })
        .render(&style)
}

/// The mock's Today links: the text's own colour with a faint underline, a handle at 600 in
/// ink2, a q-ref at 600 in the accent; the underline solid on hover.
fn look(url: &str, accent: rune::Color, handle_ink: rune::Color, rule: rune::Color) -> (Span, LinkPaint) {
    if url.starts_with(today::QUESTION) {
        return (Span::new(0, 0).color(accent).weight(600.0).underline(accent.alpha(0.4)), LinkPaint::new().underline(accent));
    }
    let resting = Span::new(0, 0).underline(rule);
    if url.starts_with(links::LEAD) {
        return (resting.color(handle_ink).weight(600.0), LinkPaint::new().underline(handle_ink).bg(accent.alpha(0.12)));
    }
    (resting, LinkPaint::new().underline(handle_ink))
}

/// The priority cue on a row: the number of the first open Today item that mentions it, a muted
/// outlined numeral before the age.
pub fn badge(key: String, number: usize, p: &Palette) -> El {
    text(number.to_string())
        .key(key)
        .label(format!("Today item {number}"))
        .help(format!("Today item {number}"))
        .font(sans(11.0, 600.0).lh(18.0))
        .color(p.ink3)
        .group_color(p.ink2)
        .align(rune::Align::Center)
        .w(18.0)
        .min_w(18.0)
        .h(18.0)
        .radius(9.0)
        .border(1.0, p.ink4)
}
