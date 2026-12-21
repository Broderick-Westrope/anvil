//! The window, after the blend mock and the briefing mock's B+D home: the top bar and the
//! attention queue on the left; the main area is the chief's conversation on home, or the
//! selected row's sheet with the chief's rail beside it, which slides the chief in over it.

mod chief;
mod cost;
mod dock;
mod home;
mod lead;
mod palette;
mod review;
mod sheet;

use rune::{Color, Cx, El, Icon, ScrollSpec, Span, Tx, col, el, icon, rich, row, text};

use crate::app::State;
use crate::copy::{self, Copy};
use crate::model::{self, ChangeLook, Conn, Group, GroupKind, Item, Kind, Target};
use crate::theme::{self, Palette, mono, sans, serif};

pub fn view(s: &State, cx: &mut Cx<State>) -> El {
    let p = theme::palette();
    let (width, height) = cx.window_size();
    let inset = cx.chrome_insets().leading;
    let window = row()
        .w_full()
        .h_full()
        .fill(p.side)
        .on_any_press(|s: &mut State, _, _, tx: &mut Tx| s.pointer_down(tx.clock(), tx.press_activation()))
        .on_paste_content(|s: &mut State, content, tx| s.paste_unfocused(content, tx))
        .on_drop_files(|s: &mut State, files, tx| s.drop_files(files, tx))
        .on_drop_hover(|s: &mut State, over, _| s.drop_over = over)
        .child(
            col()
                .key("queue")
                .w(theme::queue_width(width))
                .h_full()
                .child(top_bar(s, inset, theme::queue_width(width), &p))
                .child(queue_list(s, &p))
                .children(hosts_footer(s, &p)),
        )
        .child(sheet::focus_pane(s, &p))
        .children(s.selected.is_some().then(|| chief::rail(&p)));
    window
        .children(chief::overlay(s, theme::chief_width(width), &p))
        .children(cost::popover(s, &p).into_iter().flatten())
        .children(palette::overlay(s, width, height, &p).into_iter().flatten())
        .children(palette::keys(s, width, height, &p).into_iter().flatten())
}

/// A press handler that sits out the click a drop to home swallows (`State::take_swallowed`).
pub(crate) fn guard(f: impl Fn(&mut State, &mut Tx) + 'static) -> impl Fn(&mut State, &mut Tx) + 'static {
    move |s: &mut State, tx: &mut Tx| {
        if !s.take_swallowed() {
            f(s, tx);
        }
    }
}

/// Swallows a press so it doesn't fall through to the queue's empty space, as the mock's group
/// headers and notes do.
fn inert(_: &mut State) {}

/// The room right of the wordmark's start that search with its `⌘K`, cost today and the bar's
/// padding take.
const SEARCH_HINT_ROOM: f32 = 248.0;

/// The bar over the queue column, which is also the window's titlebar band: the wordmark clears
/// the macOS traffic lights (`inset`) as a native unified titlebar does. On its right, search
/// (the palette) and cost today, whose search drops its `⌘K` when the traffic lights leave too
/// little room for it.
fn top_bar(s: &State, inset: f32, width: f32, p: &Palette) -> El {
    let left = if inset > 0.0 { inset + 12.0 } else { 20.0 };
    let unread = if s.selected.is_some() { s.unread_count() } else { 0 };
    row()
        .key("topbar")
        .w_full()
        .h(theme::TOP_BAR)
        .pl(left)
        .pr(8.0)
        .items_center()
        .window_drag()
        .child(
            row()
                .key("wordmark")
                .label(if unread > 0 { format!("Home, {unread} unread from the chief") } else { "Home".to_string() })
                .help("Home (esc)")
                .gap(8.0)
                .items_center()
                .child(icon(&theme::ANVIL, 18.0).color(p.ink))
                .child(text("anvil").font(serif(19.0, 600.0).tracking(-0.19)).color(p.ink))
                .children((unread > 0).then(|| text(unread.to_string()).key("wordmark/unread").font(sans(13.0, 600.0)).color(p.accent)))
                .on_press(guard(|s: &mut State, _: &mut Tx| s.go_home())),
        )
        .child(el().grow(1.0).ml(4.0))
        .child(row().gap(2.0).items_center().child(palette::search(width - left >= SEARCH_HINT_ROOM, p)).children(cost::button(s, p)))
}

fn queue_list(s: &State, p: &Palette) -> El {
    let mut list = col().w_full().pb(16.0);
    let groups = s.groups();
    for (index, group) in groups.iter().filter(|g| g.kind != GroupKind::Handled).enumerate() {
        list = list.child(group_header(group, index == 0, p));
        if group.items.is_empty() {
            list = list.child(
                text("Nothing needs you.").font(serif(15.0, 400.0).italic().lh(21.0)).color(p.ink3).px(24.0).py(8.0).on_press(inert),
            );
        }
        for item in &group.items {
            list = list.child(queue_row(s, item, p));
        }
    }
    if let Some(handled) = groups.iter().find(|g| g.kind == GroupKind::Handled) {
        list = list.child(chief::fold_header(s, p));
        if handled.items.is_empty() {
            list = list.child(
                text("Nothing handled yet.").key("handled-empty").font(serif(15.0, 400.0).italic().lh(21.0)).color(p.ink3).px(24.0).py(8.0),
            );
        }
        for item in &handled.items {
            list = list.child(chief::fold_row(s, item, p));
        }
    }
    let scroll = col()
        .key("queue-scroll")
        .w_full()
        .grow(1.0)
        .min_h(0.0)
        .scroll(ScrollSpec::default())
        .on_press(guard(|s: &mut State, _: &mut Tx| s.go_home()))
        .child(list);
    if s.handled_open {
        return scroll;
    }
    col().w_full().grow(1.0).min_h(0.0).child(scroll).child(chief::fold_header(s, p))
}

fn group_header(group: &Group, first: bool, p: &Palette) -> El {
    let need = group.kind == GroupKind::NeedsYou && !group.items.is_empty();
    let (count, weight) = if need { (p.accent, 600.0) } else { (p.ink3, 500.0) };
    row()
        .key(format!("group-{}", group.kind.title()))
        .w_full()
        .items_center()
        .gap(8.0)
        .px(24.0)
        .pt(if first { 16.0 } else { 32.0 })
        .pb(8.0)
        .fill(p.side)
        .sticky_top(0.0)
        .child(text(group.kind.title()).font(sans(13.0, 600.0).lh(16.0)).color(p.ink2))
        .child(text(group.items.len().to_string()).font(sans(13.0, weight).lh(16.0)).color(count))
        .on_press(inert)
}

/// The focus pane's scroll viewport for `target`'s sheet: one per sheet, so each keeps its own
/// place.
pub fn sheet_scroll_key(target: &Target) -> String {
    format!("focus-scroll-{}", target_key(target))
}

/// The key of `target`'s queue row is `row-` and this.
pub fn target_key(target: &Target) -> String {
    match target {
        Target::Question(id) => format!("question-{id}"),
        Target::Permission(id) => format!("permission-{id}"),
        Target::Lead(id) => format!("lead-{id}"),
        Target::Handled(id) => format!("handled-{id}"),
        Target::Closed(id) => format!("closed-{id}"),
    }
}

fn needs_you(kind: Kind) -> bool {
    matches!(kind, Kind::Question | Kind::Permission | Kind::Failed)
}

/// A change's glyph by its PR state, or done for several changes.
fn change_glyph(look: ChangeLook, p: &Palette) -> (&'static Icon, Color) {
    match look {
        ChangeLook::Open => (&theme::PR, p.ok),
        ChangeLook::Draft => (&theme::PR_DRAFT, p.ink3),
        ChangeLook::Merged => (&theme::PR_MERGED, p.merged),
        ChangeLook::Closed => (&theme::PR_CLOSED, p.bad),
        ChangeLook::Local => (&theme::BRANCH, p.ink3),
        ChangeLook::Several => (&theme::DONE, p.ink3),
    }
}

fn row_glyph(item: &Item, p: &Palette) -> (&'static Icon, Color) {
    kind_glyph(item.kind, item.look, p)
}

/// A row's glyph by its kind (and its change look, for a review).
fn kind_glyph(kind: Kind, look: ChangeLook, p: &Palette) -> (&'static Icon, Color) {
    match kind {
        Kind::Question => (&theme::HELP, p.accent),
        Kind::Permission => (&theme::SHIELD, p.accent),
        Kind::Failed => (&theme::X_CIRCLE, p.accent),
        Kind::Review => change_glyph(look, p),
        Kind::Working => (&theme::DOT, p.ink4),
        Kind::Idle => (&theme::DASH, p.ink4),
        Kind::Stopped => (&theme::STOP, p.ink4),
        Kind::Handled => (&theme::ARROW, p.ink4),
    }
}

/// A single-change review row's glyph tooltip, as the mock's `rowGlyph` title: `Open #412`.
fn review_help(s: &State, target: &Target) -> Option<String> {
    let Target::Lead(id) = target else { return None };
    let [change] = s.model.lead(id)?.changes.as_slice() else { return None };
    let word = crate::review::state_word(change);
    Some(change.pr.as_ref().map_or_else(|| word.to_string(), |pr| format!("{word} #{}", pr.number)))
}

/// What a queue row's right-click menu copies: the lead's handle, then a question's ID, a
/// permission's command or a single change's PR link.
pub(crate) fn row_copies(s: &State, item: &Item) -> Vec<Copy> {
    let mut copies = Vec::new();
    if !item.handle.is_empty() {
        copies.push(Copy::new("handle", copy::handle(&item.handle)));
    }
    match &item.target {
        Target::Question(id) | Target::Handled(id) => copies.push(Copy::new("question ID", format!("q{id}"))),
        Target::Permission(id) => {
            if let Some(perm) = s.model.permission(id).filter(|perm| !perm.input.trim().is_empty()) {
                copies.push(Copy::new(if perm.tool_name == "bash" { "command" } else { "input" }, perm.input.clone()));
            }
        }
        Target::Lead(id) => {
            if let Some([change]) = s.model.lead(id).map(|lead| lead.changes.as_slice())
                && let Some(pr) = &change.pr
            {
                copies.push(Copy::new("PR link", pr.url.clone()));
            }
        }
        _ => {}
    }
    copies
}

/// A queue row. The selected one takes the sheet's colour, with inverted corners above and below
/// where it meets the sheet, so row and sheet read as one shape.
fn queue_row(s: &State, item: &Item, p: &Palette) -> El {
    let selected = s.selected.as_ref() == Some(&item.target);
    let target = item.target.clone();
    let need = needs_you(item.kind);
    let compact = matches!(item.kind, Kind::Working | Kind::Idle | Kind::Stopped);
    let (glyph, tint) = row_glyph(item, p);
    let lit = if need { p.accent } else { p.ink };
    let age = model::age(s.now, item.since);
    // Rune matches an unkeyed child by its place among its parent's children and animates it
    // from the rect of whatever held that place last frame. Every child here is keyed from the
    // row's key, and selected and unselected rows have the same children (the join corners are
    // always there, clear when unselected), so a selection change moves nothing but colour.
    let row_key = format!("row-{}", target_key(&item.target));
    let part = |name: &str| format!("{row_key}/{name}");
    let join = if selected { p.page } else { Color::TRANSPARENT };
    let mut shape = row()
        .key(row_key.clone())
        .ml(8.0)
        .pl(16.0)
        .pr(24.0)
        .gap(12.0)
        .hover_group()
        .corners([12.0, 0.0, 0.0, 12.0])
        .fill(if selected { p.page } else { Color::TRANSPARENT })
        .child(icon(&theme::JOIN_TOP, 12.0).key(part("join-top")).color(join).pin(None, Some(-12.0), Some(0.0), None).raise())
        .child(icon(&theme::JOIN_BOTTOM, 12.0).key(part("join-bottom")).color(join).pin(None, None, Some(0.0), Some(-12.0)).raise());
    if s.shows_dot(&item.target, item.unseen) {
        let top = if compact {
            11.0
        } else if item.kind == Kind::Review {
            26.0
        } else {
            18.0
        };
        shape = shape.child(el().key(part("new")).size(6.0, 6.0).radius(3.0).fill(lit).absolute(2.0, top));
    }
    let shape = shape.on_press(guard(move |s: &mut State, _: &mut Tx| s.open_row(target.clone())));
    let shape = copy::on_right_click(shape, row_copies(s, item));
    let pr = item.kind == Kind::Review && item.look != ChangeLook::Several;
    let glyph = icon(glyph, 16.0).color(tint);
    let mut glyph = row().key(part("glyph")).w(20.0).justify_center().child(if pr { glyph } else { glyph.group_color(lit) });
    if let Some(help) = pr.then(|| review_help(s, &item.target)).flatten() {
        glyph = glyph.help(help);
    }

    if compact {
        let status = item.status.as_str();
        let line = if status.is_empty() { item.text.clone() } else { format!("{status} {}", item.text) };
        let spans = if status.is_empty() { Vec::new() } else { vec![Span::new(0, status.len()).color(p.ink4)] };
        let handle_ink = if item.kind == Kind::Stopped { p.ink3 } else { p.ink2 };
        return shape
            .h(28.0)
            .items_center()
            .child(glyph)
            .child(text(item.handle.clone()).key(part("handle")).font(sans(13.0, 500.0)).color(handle_ink))
            .child(rich(line, spans).key(part("line")).font(sans(12.5, 400.0)).color(p.ink3).truncate().grow(1.0).min_w(0.0))
            .child(text(age).key(part("age")).font(sans(12.0, 400.0)).color(p.ink3).group_color(p.ink2));
    }

    let mut head = row().w_full().items_center().gap(8.0).child(text(item.handle.clone()).font(sans(14.0, 600.0).lh(20.0)).color(p.ink));
    if item.changes > 1 {
        head = head.child(text(format!("{} changes", item.changes)).font(sans(12.5, 400.0)).color(p.ink3).group_color(p.ink2));
    }
    head = head.child(el().grow(1.0)).child(text(age).font(sans(12.5, 500.0)).color(p.ink3).group_color(p.ink2));
    let ink = if selected { p.ink } else { p.ink2 };
    let body = if item.kind == Kind::Permission && !item.command.is_empty() {
        let lead_in = "Wants to run ";
        let line = format!("{lead_in}{}", item.command);
        let command = Span::new(lead_in.len(), line.len()).mono().size(12.5).color(p.ink2);
        rich(line, vec![command]).font(serif(14.0, 400.0).lh(20.0)).color(ink).group_color(p.ink).truncate()
    } else {
        let body = text(item.text.clone()).font(serif(15.0, 400.0).lh(20.25)).color(ink).group_color(p.ink);
        if item.kind == Kind::Review { body.truncate() } else { body.wrap().max_lines(2) }
    };
    let vertical = if item.kind == Kind::Review { 8.0 } else { 12.0 };
    shape
        .items_start()
        .py(vertical)
        .child(glyph.pt(2.0))
        .child(col().key(part("body")).grow(1.0).min_w(0.0).child(head).child(body.mt(2.0)))
}

/// A line at the foot of the queue, only when something is wrong: no hosts running, or a host
/// whose stream is lost or refused.
fn hosts_footer(s: &State, p: &Palette) -> Option<El> {
    if !s.model.scanned {
        return None;
    }
    let mut footer = col().key("hosts").w_full().px(24.0).py(12.0).gap(4.0);
    if s.model.hosts.is_empty() {
        footer = footer.child(text("No Anvil hosts running").font(sans(12.5, 500.0)).color(p.ink3));
        if let Some(dir) = &s.data_dir {
            footer = footer.child(text(dir.display().to_string()).font(mono(11.5)).color(p.ink4).truncate());
        }
        return Some(footer);
    }
    let mut wrong = false;
    for (id, host) in &s.model.hosts {
        let trouble = match &host.conn {
            Conn::Lost(why) => format!(" reconnecting: {why}"),
            Conn::Refused(why) => format!(": {why}"),
            Conn::Connecting | Conn::Live => continue,
        };
        let dir = host.endpoint.working_dir.rsplit('/').find(|part| !part.is_empty()).unwrap_or(id).to_string();
        let line = format!("{dir}{trouble}");
        let name = Span::new(0, dir.len()).weight(500.0).color(p.ink2);
        footer = footer.child(
            rich(line, vec![name])
                .key(format!("host-{id}"))
                .label(host.endpoint.working_dir.clone())
                .font(sans(12.5, 400.0))
                .color(p.ink3)
                .truncate(),
        );
        wrong = true;
    }
    wrong.then_some(footer)
}
