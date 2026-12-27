//! "Since you last looked": a compact block the conversation places under its divider, one
//! line per lead the chief closed itself, newest first; hidden when there are none. Each line
//! has a Mark seen check on hover and the title a Mark all seen, which settle lines (as opening
//! one does) so they leave the list.

use rune::{Color, El, Tx, col, el, icon, row, text};

use crate::api::Lead;
use crate::app::State;
use crate::copy::{self, CopyItem};
use crate::home::closed_time;
use crate::model::{self, Target};
use crate::theme::{self, Palette, sans, serif};

pub fn since(s: &State, p: &Palette) -> Option<El> {
    let lines = s.home.lines();
    if lines.is_empty() {
        return None;
    }
    let mut list = col().key("home-lines").w_full().gap(2.0);
    for lead in lines {
        list = list.child(line(s, lead, p));
    }
    Some(
        col()
            .key("home")
            .w_full()
            .gap(8.0)
            .child(
                row()
                    .key("home-head")
                    .w_full()
                    .items_center()
                    .child(text("Since you last looked").key("home-title").font(sans(14.0, 600.0).lh(20.0)).color(p.ink))
                    .child(el().grow(1.0))
                    .child(
                        row()
                            .key("home-settle-all")
                            .label("Mark all seen")
                            .px(8.0)
                            .radius(6.0)
                            .hover_fill(p.hover)
                            .hover_group()
                            .child(text("Mark all seen").font(sans(12.5, 500.0).lh(20.0)).color(p.ink3).group_color(p.ink))
                            .on_press(super::guard(|s: &mut State, _: &mut Tx| s.settle_all())),
                    ),
            )
            .child(list)
            .child(el().key("home-rule").w_full().h(1.0).mt(4.0).fill(p.line)),
    )
}

/// A line (the mock's `.hl`): the glyph, the handle and what happened, its age, and the brief
/// under them. No dot: every line on home is new.
fn line(s: &State, lead: &Lead, p: &Palette) -> El {
    let key = format!("home-{}", lead.session_id);
    let part = |name: &str| format!("{key}/{name}");
    let target = Target::Closed(lead.session_id.clone());
    let id = lead.session_id.clone();
    let handle = model::at_handle(&lead.handle);
    let copies = if lead.handle.is_empty() { Vec::new() } else { vec![CopyItem::new("handle", handle.clone())] };
    let line = row()
        .key(key.clone())
        .label(handle.clone())
        .help(handle.clone())
        .w_full()
        .px(12.0)
        .py(6.0)
        .gap(12.0)
        .items_start()
        .radius(8.0)
        .hover_fill(p.hover)
        .hover_group()
        .child(row().key(part("glyph")).w(20.0).pt(2.0).justify_center().child(icon(&theme::DONE, 16.0).color(p.ink3)))
        .child(
            col()
                .key(part("body"))
                .grow(1.0)
                .min_w(0.0)
                .gap(2.0)
                .child(
                    row()
                        .key(part("head"))
                        .w_full()
                        .gap(8.0)
                        .items_center()
                        .child(text(handle).key(part("handle")).font(sans(14.0, 600.0).lh(20.0)).color(p.ink).truncate().shrink())
                        .child(
                            text("finished; the chief closed it")
                                .key(part("event"))
                                .font(sans(13.0, 400.0))
                                .color(p.ink2)
                                .truncate()
                                .shrink_by(1000.0),
                        ),
                )
                .child(text(model::label(lead)).key(part("brief")).font(serif(15.0, 400.0).lh(21.0)).color(p.ink2).truncate())
                .children(
                    Some(s.asked_or_brief_line(lead))
                        .filter(|asked| !asked.is_empty())
                        .map(|asked| text(asked).key(part("asked")).font(sans(12.5, 400.0).lh(18.0)).color(p.ink3).truncate()),
                ),
        )
        .child(super::age_cell(model::age(s.now, closed_time(lead)), sans(12.5, 500.0).lh(20.0), p).key(part("age")))
        .child(settle_button(part("settle"), lead.session_id.clone(), p))
        .on_visible(move |s: &mut State, on: bool, _: &mut Tx| {
            if on {
                s.home.visible.insert(id.clone());
            } else {
                s.home.visible.remove(&id);
            }
        })
        .on_press(super::guard(move |s: &mut State, _: &mut Tx| s.open_row(target.clone())));
    copy::on_right_click(line, copies)
}

/// A line's Mark seen: a check that shows while the line is hovered.
fn settle_button(key: String, id: String, p: &Palette) -> El {
    row()
        .key(key)
        .label("Mark seen")
        .help("Mark seen")
        .size(20.0, 20.0)
        .justify_center()
        .items_center()
        .radius(5.0)
        .hover_fill(p.line)
        .child(icon(&theme::CHECK, 14.0).color(Color::TRANSPARENT).group_color(p.ink2))
        .on_press(super::guard(move |s: &mut State, _: &mut Tx| s.settle(&id)))
}
