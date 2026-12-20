//! Home, the focus pane while nothing is selected (the mock's `viewHome`): "Since you last
//! looked", one line per lead the chief closed itself, newest first.

use rune::{El, Tx, col, icon, row, text};

use crate::api::Lead;
use crate::app::State;
use crate::home::closed_time;
use crate::model::{self, Target};
use crate::theme::{self, Palette, sans, serif};

/// The lines, or none when nothing is new (the pane then reads "Nothing new").
pub fn view(s: &State, p: &Palette) -> Option<El> {
    let lines = s.home.lines();
    if lines.is_empty() {
        return None;
    }
    let mut list = col().key("home-lines").w_full().mt(24.0).mx(-12.0).gap(2.0);
    for lead in lines {
        list = list.child(line(s, lead, p));
    }
    Some(
        col()
            .key("home")
            .w_full()
            .child(text("Since you last looked").key("home-title").font(serif(34.0, 450.0).lh(40.0).tracking(-0.41)).color(p.ink).pb(8.0))
            .child(list),
    )
}

/// A line (the mock's `.hl`): the glyph, the handle and what happened, its age, and the brief
/// under them. No dot: every line on home is new.
fn line(s: &State, lead: &Lead, p: &Palette) -> El {
    let key = format!("home-{}", lead.session_id);
    let part = |name: &str| format!("{key}/{name}");
    let target = Target::Closed(lead.session_id.clone());
    let id = lead.session_id.clone();
    let handle = format!("@{}", lead.handle.trim_start_matches('@'));
    row()
        .key(key.clone())
        .label(handle.clone())
        .w_full()
        .px(12.0)
        .py(10.0)
        .gap(12.0)
        .items_start()
        .radius(8.0)
        .hover_fill(p.hover)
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
                        .child(text(handle).key(part("handle")).font(sans(14.0, 600.0).lh(20.0)).color(p.ink))
                        .child(
                            text("finished; the chief closed it")
                                .key(part("event"))
                                .font(sans(13.0, 400.0))
                                .color(p.ink2)
                                .truncate()
                                .min_w(0.0),
                        ),
                )
                .child(text(model::label(lead)).key(part("brief")).font(serif(15.0, 400.0).lh(21.0)).color(p.ink2).truncate()),
        )
        .child(text(model::age(s.now, closed_time(lead))).key(part("age")).font(sans(12.5, 500.0).lh(20.0)).color(p.ink3))
        .on_visible(move |s: &mut State, on: bool, _: &mut Tx| {
            if on {
                s.home.visible.insert(id.clone());
            } else {
                s.home.visible.remove(&id);
            }
        })
        .on_press(super::guard(move |s: &mut State, _: &mut Tx| s.select(Some(target.clone()))))
}
