//! Today, the day-and-asks mock's group at the top of the queue column: the chief's todo list,
//! open items numbered with their next step muted beneath, the current one's number in the
//! accent, completed ones struck through at the foot with a check. Not a queue group: nothing in
//! it is a row, so it has no hover fill, can't be the selected row and has no place in `j`/`k`.
//! Its text is one text selection across the items, which Quote offers to the chief.

use rune::{El, Tx, col, icon, memo, row, text};

use super::fit::prose;
use super::sheet::{Look, rendered};
use crate::app::State;
use crate::quote::Source;
use crate::theme::{self, Palette, sans, serif};
use crate::today::{self, Line};

pub fn group(s: &State, p: &Palette) -> Option<El> {
    let todos = &s.chief_pane.chat.as_ref()?.todos;
    if todos.is_empty() {
        return None;
    }
    let version = s.linking().version;
    let mut list = col().key("today-lines").w_full().gap(12.0);
    for (index, line) in today::lines(todos).into_iter().enumerate() {
        list = list.child(item(s, index, &line, version, p));
    }
    let header = row()
        .key("today-header")
        .w_full()
        .items_center()
        .px(24.0)
        .pt(16.0)
        .pb(8.0)
        .child(text("Today").font(sans(13.0, 600.0).lh(16.0)).color(p.ink2));
    Some(
        col()
            .key("today")
            .label("Today's focus")
            .w_full()
            .child(header)
            .child(list.selection_group(true))
            .on_press(super::inert)
            .on_selection_change(|s: &mut State, change, _: &mut Tx| s.selection_in(Source::Today, change)),
    )
}

fn item(s: &State, index: usize, line: &Line, version: u64, p: &Palette) -> El {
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
        body = body.child(prose(text(title).key(part("title")).selectable(true).font(serif(15.0, 400.0).lh(20.25)).color(p.ink3).strike(
            0,
            len,
            Some(p.ink4),
        )));
    } else {
        let content = line.todo.content.clone();
        let title = memo(part("title-md"), (content.clone(), version), || {
            rendered(s, &content, Look::today(serif(15.0, 400.0).lh(20.25), p.ink, p), p)
        });
        body = body.child(col().key(part("title")).w_full().child(title));
        if !line.todo.active_form.is_empty() {
            let next = line.todo.active_form.clone();
            let next_md = memo(part("next-md"), (next.clone(), version), || {
                rendered(s, &next, Look::today(sans(12.5, 400.0).lh(17.5), p.ink3, p), p)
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
