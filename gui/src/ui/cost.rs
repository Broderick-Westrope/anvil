//! Cost today: the top bar's button and the popover it opens, as the mock's `.cost` and
//! `#costPop`.

use rune::time::LocalTime;
use rune::{El, ScrollSpec, Span, col, el, rich, row, text};

use super::fit::clipped;
use crate::app::State;
use crate::model::{self, CostRow};
use crate::theme::{self, Palette, sans};

pub(super) const MONTHS: [&str; 12] = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];
const DAYS: [&str; 7] = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"];

/// An amount to two places, never `-0.00`: anything that rounds to zero is `0.00`.
pub(super) fn amount(cost: f64) -> String {
    let cost = if cost.abs() < 0.005 { 0.0 } else { cost };
    format!("{cost:.2}")
}

fn usd(cost: f64) -> String {
    format!("${}", amount(cost))
}

/// `$14.12 today`, or `$14.12` without `word`: `amount` is today's total as `amount` writes it,
/// none until a summary has come back, when the button hides.
pub fn button(s: &State, amount: Option<String>, word: bool, p: &Palette) -> Option<El> {
    let amount = amount?;
    let line = if word { format!("${amount} today") } else { format!("${amount}") };
    let number = Span::new(1, 1 + amount.len()).bold().color(p.ink);
    let mut out = row()
        .key("cost")
        .label("Cost today")
        .h(32.0)
        .px(10.0)
        .mr(4.0)
        .items_center()
        .radius(8.0)
        .hover_fill(p.hover)
        .help("Cost today, by chief and lead")
        .child(rich(line, vec![number]).font(sans(13.0, 400.0)).color(p.ink3))
        .on_press(super::guard(|s: &mut State, _: &mut rune::Tx| s.toggle_cost()));
    if s.cost_open {
        out = out.fill(p.hover);
    }
    Some(out)
}

/// When the day the popover counts from began, as the mock writes it: `Sun 20 Dec`.
fn day(now: i64) -> String {
    let at = LocalTime::at(now);
    let local_days = (now + i64::from(at.offset) * 1000).div_euclid(86_400_000);
    let weekday = DAYS[(local_days + 4).rem_euclid(7) as usize];
    format!("{weekday} {} {}", at.day, MONTHS[(at.month as usize).saturating_sub(1).min(11)])
}

/// A popover row: name, label, cost. A lead that has closed has its name lighter, as the mock's
/// `.cr.closed`; one nothing names lighter still.
fn cost_row(name: &str, label: &str, cost: f64, look: (bool, bool), p: &Palette) -> El {
    let (weight, ink) = match look {
        (_, true) => (500.0, p.ink3),
        (true, false) => (500.0, p.ink2),
        (false, false) => (600.0, p.ink),
    };
    row()
        .w_full()
        .gap(12.0)
        .px(12.0)
        .py(6.0)
        .items_center()
        .radius(6.0)
        .hover_fill(p.hover)
        .child(text(name.to_string()).font(sans(13.0, weight)).color(ink).truncate().min_w(0.0))
        .child(clipped(text(label.to_string()).font(sans(12.5, 400.0)).color(p.ink3)))
        .child(text(usd(cost)).font(sans(13.0, 400.0)).color(p.ink).min_w(48.0))
}

/// The popover's top, just under the button.
const TOP: f32 = 44.0;

/// The popover under the button, over a scrim that closes it on a click outside, no taller than
/// the window's `height` leaves it: its list scrolls instead.
pub fn popover(s: &State, height: f32, p: &Palette) -> Option<[El; 2]> {
    if !s.cost_open {
        return None;
    }
    let today = model::cost_today(&s.model)?;
    let head = row()
        .w_full()
        .items_center()
        .justify_between()
        .px(12.0)
        .pb(12.0)
        .child(text("Cost today").font(sans(14.0, 600.0)).color(p.ink))
        .child(text(format!("{}, from 00:00 local", day(s.now))).font(sans(12.5, 400.0)).color(p.ink3));
    let mut rows = col().w_full().child(cost_row("Chief", "", today.chief, (false, false), p));
    for CostRow { name, label, cost, closed, unknown } in &today.leads {
        rows = rows.child(cost_row(name, label, *cost, (*closed, *unknown), p));
    }
    let total = row()
        .justify_between()
        .mx(4.0)
        .pt(12.0)
        .px(8.0)
        .pb(6.0)
        .child(text("Total").font(sans(13.5, 600.0)).color(p.ink))
        .child(text(usd(today.total)).font(sans(13.5, 600.0)).color(p.ink));
    let card = col()
        .key("cost-popover")
        .role("dialog")
        .label("Cost today")
        .w(340.0)
        .max_h(height - TOP - super::palette::MODAL_FOOT)
        .absolute(8.0, TOP)
        .pt(16.0)
        .px(8.0)
        .pb(8.0)
        .fill(p.page)
        .radius(12.0)
        .border(1.0, theme::rgb(0xffffff).alpha(0.07))
        .shadow(16.0, 40.0, theme::rgb(0x000000).alpha(0.55))
        .on_press(|_: &mut State| {})
        .child(head)
        .child(col().key("cost-list").w_full().max_h(320.0).shrink().min_h(0.0).scroll(ScrollSpec::default()).child(rows))
        .child(el().h(1.0).mx(4.0).mt(8.0).fill(p.line))
        .child(total);
    let scrim = el().key("cost-scrim").pin(Some(0.0), Some(0.0), Some(0.0), Some(0.0)).on_press(|s: &mut State| s.cost_open = false);
    Some([scrim, card])
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn zero_never_reads_negative() {
        assert_eq!(usd(-0.0), "$0.00");
        assert_eq!(usd(-0.004), "$0.00");
        assert_eq!(usd(0.004), "$0.00");
        assert_eq!(usd(14.12), "$14.12");
        assert_eq!(usd(-1.5), "$-1.50");
    }
}
