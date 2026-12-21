//! The focus sheet: what the selected row is, as the mock's focus views show it, with the dock
//! at its foot and the toast over it.

use rune::{El, Icon, ScrollSpec, Span, Tx, col, el, icon, memo, rich, row, text};
use rune_kit::{Markdown, MarkdownStyle};

use super::dock;
use crate::api::{Permission, Question};
use crate::app::State;
use crate::copy;
use crate::links;
use crate::model::{self, Target};
use crate::paths;
use crate::theme::{self, Palette, mono, sans, serif};

/// The content column's widest, as the mock's `.fin` measure.
const MEASURE: f32 = 720.0;
const GUTTER: f32 = 56.0;

pub fn focus_pane(s: &State, p: &Palette) -> El {
    let body = match &s.selected {
        Some(Target::Question(id)) => s.model.question(*id).map(|q| question_view(s, q, p)),
        Some(Target::Permission(id)) => s.model.permission(id).map(|perm| permission_view(s, perm, p)),
        Some(Target::Lead(id)) => s.model.lead(id).map(|lead| super::lead::view(s, lead, p)),
        Some(Target::Handled(id)) => s.handled.iter().find(|q| q.question_id == *id).map(|q| super::chief::handled_view(s, q, p)),
        Some(Target::Closed(id)) => s.home.lead(id).map(|lead| super::lead::closed(s, lead, p)),
        None => None,
    };
    let mut pane = col().key("focus").grow(1.0).min_w(0.0).h_full().my(8.0).fill(p.page).radius(16.0);
    if s.selected.is_none() {
        pane = pane.mr(8.0).child(super::chief::home(s, p));
    }
    pane = match body {
        Some(body) => {
            // A sheet's unkeyed contents would otherwise be matched by position to the last
            // sheet's and spring from their places; a new sheet lands whole, as the mock's does.
            let page = col().w_full().max_w(MEASURE + 2.0 * GUTTER).px(GUTTER).pt(40.0).pb(56.0).instant_changes().child(body);
            let key = s.selected.as_ref().map(super::sheet_scroll_key).unwrap_or_default();
            let (saved, at) = (s.sheet_scroll.clone(), key.clone());
            pane.child(
                col()
                    .key(key)
                    .w_full()
                    .grow(1.0)
                    .min_h(0.0)
                    .items_center()
                    .scroll(ScrollSpec::default())
                    .on_scroll_offset(move |pos: rune::ScrollPos| {
                        saved.borrow_mut().insert(at.clone(), pos.offset[1]);
                    })
                    .child(page),
            )
        }
        None if s.selected.is_some() => pane.child(empty(s, p)),
        None => pane,
    };
    if let Some(bar) = dock::bar(s, p) {
        pane = pane.child(bar);
    }
    let toasts = s.actions.toasts();
    if !toasts.is_empty() {
        let stack = col().pin(Some(0.0), Some(60.0), Some(0.0), None).gap(8.0).px(24.0);
        let line = |toast: &crate::actions::Toast| row().w_full().justify_center().child(dock::toast(toast, s.clock, p));
        pane = pane.child(stack.children(toasts.iter().map(line)));
    }
    pane
}

fn empty(s: &State, p: &Palette) -> El {
    let running = s.model.leads().next().is_some();
    let out = col()
        .key("focus-empty")
        .w_full()
        .grow(1.0)
        .items_center()
        .justify_center()
        .gap(8.0)
        .child(text(if running { "Nothing new" } else { "Nothing running" }).font(serif(26.0, 450.0).lh(31.0)).color(p.ink2));
    if running {
        return out;
    }
    out.child(text("Ask the chief to start a lead.").font(sans(13.0, 400.0)).color(p.ink3))
}

/// The kind line over the title: glyph and word in one colour, and on the right what the lead
/// has cost so far.
pub(super) fn kind_line(glyph: &'static Icon, word: &str, cost: f64, p: &Palette) -> El {
    let mut line = row()
        .key("focus-kind")
        .w_full()
        .items_center()
        .gap(6.0)
        .pb(20.0)
        .child(icon(glyph, 16.0).color(p.ink2))
        .child(text(word.to_string()).font(sans(13.0, 600.0)).color(p.ink2));
    if shows_cost(cost) {
        let amount = format!("{cost:.2}");
        let line_text = format!("${amount}");
        line = line
            .child(el().grow(1.0))
            .child(rich(line_text.clone(), vec![Span::new(1, line_text.len()).color(p.ink).bold()]).font(sans(13.0, 400.0)).color(p.ink3));
    }
    line
}

/// A cost worth showing: one that doesn't round to `$0.00`.
pub(super) fn shows_cost(cost: f64) -> bool {
    cost >= 0.005
}

pub(super) fn title(content: String, p: &Palette) -> El {
    text(content).key("focus-title").selectable(true).font(serif(34.0, 450.0).lh(40.0).tracking(-0.41)).color(p.ink).wrap().pb(8.0)
}

pub(super) fn subtitle(content: String, p: &Palette) -> El {
    text(content).key("focus-subtitle").selectable(true).font(sans(13.0, 400.0)).color(p.ink3).wrap().pb(8.0)
}

/// The mock's kvline: `name <b>value</b>` pairs under the title.
pub(super) fn kvline(name: &str, value: &str, p: &Palette) -> El {
    let line = format!("{name} {value}");
    let value = Span::new(name.len() + 1, line.len()).bold().color(p.ink2);
    rich(line, vec![value]).key("focus-kvline").selectable(true).font(sans(13.0, 400.0)).color(p.ink3).mt(4.0)
}

pub(super) fn section(name: &str, p: &Palette) -> El {
    text(name.to_string()).font(sans(13.0, 600.0).lh(16.0)).color(p.ink2).pt(40.0).pb(12.0)
}

fn lead_label(s: &State, session_id: &str) -> Option<String> {
    s.model.lead(session_id).map(model::label)
}

fn question_view(s: &State, q: &Question, p: &Palette) -> El {
    let (head, rest) = model::question_title(&q.body);
    let mut out = col().key("focus-question").w_full().child(kind_line(&theme::HELP, "Question", 0.0, p)).child(title(head, p));
    if let Some(label) = lead_label(s, &q.lead_id) {
        out = out.child(subtitle(label, p));
    }
    if !rest.is_empty() {
        out = out.child(message(s, &rest, p).mt(28.0));
    }
    out.child(dock::proposal_card(s, q, q.answer_sent_at == 0, p))
}

/// The lead's message, rendered as the Markdown it wrote.
fn message(s: &State, source: &str, p: &Palette) -> El {
    let body = memo("focus-message-body", (source.to_string(), s.linking().version), || markdown(s, source, 17.0, 28.0, p));
    col().key("focus-message").w_full().child(body)
}

/// Markdown in the mock's `.md`: serif at `size` on `line` leading, ink text, faint inline code.
pub(super) fn markdown(s: &State, source: &str, size: f32, line: f32, p: &Palette) -> El {
    rendered(s, source, serif(size, 400.0).lh(line), false, p)
}

pub(super) fn rendered(s: &State, source: &str, body: rune::TextStyle, typed: bool, p: &Palette) -> El {
    let style = MarkdownStyle::neutral(true)
        .text(p.ink)
        .muted(p.ink2)
        .link(p.ink)
        .link_underline(p.ink4)
        .rule(p.line)
        .quote_rule(p.line)
        .inline_code_bg(p.hover)
        .inline_code_text(p.ink)
        .code_block(p.wash, p.wash)
        .code_block_font(mono(12.5).lh(20.0))
        .body_font(body)
        .paragraph_margin(0.0, 12.0)
        .strong_weight(600.0)
        .diagram(p.page, p.line, p.ink3)
        .diagram_surface(p.wash, p.wash, p.hover)
        .diagram_font(sans(11.5, 500.0).lh(15.0));
    let look = CopyLook { rest: p.ink3, lit: p.ink, fill: p.wash };
    let linking = s.linking();
    let (mention, code, targets) = (linking.clone(), linking.clone(), linking.clone());
    Markdown::new(paths::escape_home_tildes(source))
        .wrap_anywhere(true)
        .selectable(true)
        .html_as_text(true)
        .hard_breaks(typed)
        .text_links(linking.version, move |run: &str| {
            let mut found = links::mentions(run, &mention);
            let paths = paths::find_paths(run, &mention.home_dir);
            let taken: Vec<_> = paths.iter().map(|(range, _)| range.clone()).collect();
            found.extend(paths.into_iter().map(|(range, path)| rune_kit::TextLink::new(range, paths::path_target(&path))));
            found.extend(links::ids(run, &taken));
            found
        })
        .code_link(p.ink, move |text: &str| {
            links::code(text, &code).or_else(|| paths::code_path(text, &code.home_dir)).or_else(|| links::code_id(text))
        })
        .link_targets(move |url| !matches!(links::follow(url, &targets.home_dir), links::Destination::Refused))
        .link_help(|url| {
            Some(if url.starts_with(links::LEAD) {
                "Open this lead".to_string()
            } else if let Some(path) = paths::path_of(url) {
                format!("Open {path}")
            } else if let Some(id) = url.strip_prefix(links::COPY) {
                format!("Right-click to copy {id}")
            } else {
                url.to_string()
            })
        })
        .on_link_tx(|s: &mut State, url: &str, tx: &mut Tx| {
            if !s.take_swallowed() {
                s.follow_link(url, tx);
            }
        })
        .on_link_secondary(move |s: &mut State, url: &str, at, tx: &mut Tx| {
            let mut copies: Vec<_> = tx.text_selection().map(|sel| copy::Copy::new("selection", sel.text())).into_iter().collect();
            copies.push(copy::of_link(url, &s.linking()));
            let open = (!url.starts_with(links::COPY)).then(|| url.to_string());
            copy::menu(copies, open, at, tx);
        })
        .code_frame_key(format!("{look:?}"))
        .code_frame(move |card, code| copy_frame(card, format!("copy-code-{}", code.index), code.source, code.open, look))
        .diff_frame(move |card, diff| copy_frame(card, format!("copy-diff-{}", diff.index), diff.source, diff.open, look))
        .render(&style)
}

#[derive(Clone, Copy, Debug)]
struct CopyLook {
    rest: rune::Color,
    lit: rune::Color,
    fill: rune::Color,
}

/// A code or diff block with a Copy button in its top-right corner, once the block has all
/// arrived. The button is filled so long first lines don't show through it.
fn copy_frame(card: El, key: String, source: &str, open: bool, look: CopyLook) -> El {
    let frame = col().key(format!("{key}/frame")).w_full().hover_group().child(card);
    if open {
        return frame;
    }
    let source = source.trim_end_matches('\n').to_string();
    let button = text("Copy")
        .key(key)
        .label("Copy code")
        .font(sans(12.0, 500.0))
        .color(look.rest)
        .group_color(look.lit)
        .fill(look.fill)
        .radius(6.0)
        .px(10.0)
        .py(6.0)
        .pin(None, Some(4.0), Some(4.0), None)
        .on_press(super::guard(move |s: &mut State, tx: &mut Tx| s.copy(&source, tx)));
    frame.child(button)
}

fn permission_view(s: &State, perm: &Permission, p: &Palette) -> El {
    let lead = s.model.lead(&perm.session_id).or_else(|| s.model.lead(&perm.root_session_id));
    let who = s.handle_of(&Target::Permission(perm.id.clone()));
    let command = perm.tool_name == "bash";
    let headline = match (lead, command) {
        (Some(_), true) => format!("{who} wants to run a command"),
        _ if !perm.description.is_empty() => perm.description.clone(),
        _ => format!("{} wants permission", perm.tool_name),
    };
    let mut out =
        col().key("focus-permission").w_full().child(kind_line(&theme::SHIELD, "Permission request", 0.0, p)).child(title(headline, p));
    if let Some(lead) = lead {
        out = out.child(subtitle(model::label(lead), p));
    }
    if !perm.input.is_empty() {
        let prompt = if command { "$ " } else { "" };
        let line = format!("{prompt}{}", perm.input);
        let spans = if command { vec![Span::new(0, prompt.len()).color(p.ink4)] } else { Vec::new() };
        out = out.child(section(if command { "The exact command" } else { "Input" }, p)).child(
            rich(line, spans)
                .key("permission-input")
                .selectable(true)
                .uncopied(0..prompt.len())
                .font(mono(13.5).lh(21.6))
                .color(p.ink)
                .wrap()
                .w_full()
                .py(16.0)
                .px(20.0)
                .fill(p.wash)
                .radius(12.0),
        );
    }
    let mut facts = col().w_full().pt(20.0).gap(12.0).child(fact("Tool", &perm.tool_name, true, p));
    if !perm.path.is_empty() {
        facts = facts.child(fact("Working directory", &perm.path, true, p));
    }
    facts = facts.child(fact("Scope", "this command, once", false, p));
    if command && lead.is_some() && !perm.description.is_empty() {
        facts = facts.child(fact("The lead says", &perm.description, false, p));
    }
    out.child(facts)
}

/// One row of the mock's `.kv` grid: a 112pt label, then the value in mono or serif.
fn fact(name: &str, value: &str, code: bool, p: &Palette) -> El {
    let value = if code {
        text(value.to_string()).font(mono(12.5).lh(22.0)).color(p.ink)
    } else {
        text(value.to_string()).font(serif(15.5, 400.0).lh(24.0)).color(p.ink2)
    };
    row()
        .w_full()
        .gap(16.0)
        .items_start()
        .child(text(name.to_string()).font(sans(13.0, 400.0).lh(22.0)).color(p.ink3).w(112.0))
        .child(value.selectable(true).wrap().grow(1.0).min_w(0.0))
}
