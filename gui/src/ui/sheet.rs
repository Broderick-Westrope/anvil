//! The focus sheet: what the selected row is, as the mock's focus views show it, with the dock
//! at its foot.

use rune::{El, Icon, LinkPaint, ScrollSpec, Span, Tx, col, icon, memo, rich, row, text};
use rune_kit::{Markdown, MarkdownStyle};

use super::dock;
use super::fit::prose;
use crate::api::{Permission, Question};
use crate::app::State;
use crate::copy;
use crate::links;
use crate::model::{self, Target};
use crate::paths;
use crate::quote::Source;
use crate::theme::{self, Palette, mono, sans, serif};
use crate::today;

/// The focus pane, `width` view points wide: the selected row's sheet and its dock, or home.
pub fn focus_pane(s: &State, toast_spacer: Option<El>, width: f32, p: &Palette) -> El {
    let side = s.page_lead().is_some() && width >= theme::SIDE_COLUMN_PANE;
    let body = match &s.selected {
        Some(Target::Question(id)) => s.model.question(*id).map(|q| match s.page_lead() {
            Some(lead) => super::page::around(s, lead, question_view(s, q, p), side, p),
            None => question_view(s, q, p),
        }),
        Some(Target::Permission(id)) => s.model.permission(id).map(|perm| permission_view(s, perm, p)),
        Some(Target::Lead(id)) => s.model.lead(id).map(|lead| super::page::page(s, lead, false, side, p)),
        Some(Target::Handled(id)) => s.handled.question(*id).map(|q| super::chief::handled_view(s, q, p)),
        Some(Target::Closed(id)) => s.home.lead(id).map(|lead| super::page::page(s, lead, true, side, p)),
        None => None,
    };
    let mut pane = col().key("focus").grow(1.0).min_w(0.0).h_full().my(theme::PANE_INSET).fill(p.page).radius(16.0);
    if s.selected.is_none() {
        return pane.mr(theme::PANE_INSET).child(super::chief::home(s, toast_spacer, p));
    }
    pane = match body {
        Some(body) => {
            // A sheet's unkeyed contents would otherwise be matched by position to the last
            // sheet's and spring from their places; a new sheet lands whole, as the mock's does.
            let measure = theme::SHEET_MEASURE + if side { theme::SIDE_EXTRA } else { 0.0 };
            let page = super::measured(col().w_full(), measure, theme::sheet_gutter(s.sizes.view_zoom()), s)
                .px(theme::sheet_gutter(s.sizes.view_zoom()))
                .pt(40.0)
                .pb(56.0)
                .instant_changes()
                .child(body);
            let key = s.selected.as_ref().map(super::sheet_scroll_key).unwrap_or_default();
            let (saved, at) = (s.sheet_scroll.clone(), key.clone());
            let mut scroll = col().key(key).w_full().grow(1.0).min_h(0.0).items_center().scroll(ScrollSpec::default()).on_scroll_offset(
                move |pos: rune::ScrollPos| {
                    saved.borrow_mut().insert(at.clone(), pos.offset[1]);
                },
            );
            if let Some(target) = s.selected.clone() {
                scroll = scroll
                    .on_selection_change(move |s: &mut State, change, _: &mut Tx| s.selection_in(Source::Sheet(target.clone()), change));
            }
            pane.child(scroll.child(page))
        }
        None if s.selected.is_some() => pane.child(empty(s, p)),
        None => pane,
    };
    pane = pane.children(toast_spacer);
    if let Some(bar) = dock::bar(s, side, p) {
        pane = pane.child(bar);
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

/// The kind line over the title: glyph and word in one colour, then the lead's handle, a link to
/// its page when `link` names the lead.
pub(super) fn kind_line(glyph: &'static Icon, word: &str, handle: &str, link: Option<String>, p: &Palette) -> El {
    let mut line = row()
        .key("focus-kind")
        .w_full()
        .items_center()
        .gap(6.0)
        .pb(20.0)
        .child(icon(glyph, 16.0).color(p.ink2))
        .child(text(word.to_string()).font(sans(13.0, 600.0)).color(p.ink2));
    if !handle.is_empty() {
        let named = format!("· {handle}");
        let dot = Span::new(0, "·".len()).color(p.ink4);
        let handle_el = match link {
            Some(lead) => lead_link(
                rich(named.clone(), vec![dot, Span::new("· ".len(), named.len()).color(p.accent)])
                    .key("focus-handle")
                    .font(sans(13.0, 500.0))
                    .color(p.ink3)
                    .truncate(),
                lead,
                handle,
            ),
            None => rich(named, vec![dot]).key("focus-handle").selectable(true).font(sans(13.0, 500.0)).color(p.ink3).truncate(),
        };
        line = line.child(handle_el);
    }
    line
}

/// `el`, which names a lead by `handle`, as a link to the lead's page: a Tab stop that Return
/// presses.
pub(super) fn lead_link(el: El, lead: String, handle: &str) -> El {
    el.label(format!("Open {handle}"))
        .help("Open this lead")
        .focusable(true)
        .press_on_return()
        .on_press(super::guard(move |s: &mut State, _: &mut Tx| s.open_lead(&lead)))
}

/// A cost worth showing: one that doesn't round to `$0.00`.
pub(super) fn shows_cost(cost: f64) -> bool {
    cost >= 0.005
}

pub(super) fn title(content: String, p: &Palette) -> El {
    keyed_title(content, "focus-title".to_string(), p)
}

pub(super) fn keyed_title(content: String, key: String, p: &Palette) -> El {
    prose(text(content).key(key).selectable(true).font(serif(34.0, 450.0).lh(40.0).tracking(-0.41)).color(p.ink)).pb(8.0)
}

pub(super) fn subtitle(content: String, p: &Palette) -> El {
    prose(text(content).key("focus-subtitle").selectable(true).font(sans(13.0, 400.0)).color(p.ink3)).pb(8.0)
}

/// What Brodie asked that started a lead, or its brief ([`State::asked_or_brief_line`]), under its
/// label; none when neither is known.
pub(super) fn asked(line: String, p: &Palette) -> Option<El> {
    (!line.is_empty()).then(|| prose(text(line).key("focus-asked").selectable(true).font(sans(13.0, 400.0)).color(p.ink3)).pb(8.0))
}

/// The mock's kvline: `name <b>value</b>` pairs under the title.
pub(super) fn kvline(name: &str, value: &str, p: &Palette) -> El {
    let line = format!("{name} {value}");
    let value = Span::new(name.len() + 1, line.len()).bold().color(p.ink2);
    prose(rich(line, vec![value]).key("focus-kvline").selectable(true).font(sans(13.0, 400.0)).color(p.ink3)).mt(4.0)
}

pub(super) fn section(name: &str, p: &Palette) -> El {
    text(name.to_string()).font(sans(13.0, 600.0).lh(16.0)).color(p.ink2).pt(40.0).pb(12.0)
}

fn lead_label(s: &State, session_id: &str) -> Option<String> {
    s.model.lead(session_id).map(model::label)
}

fn question_view(s: &State, q: &Question, p: &Palette) -> El {
    if q.is_ask() {
        return ask_view(s, q, p);
    }
    let (head, rest) = model::question_title(&q.body);
    let mut out = col()
        .key("focus-question")
        .w_full()
        .child(kind_line(
            &theme::HELP,
            "Question",
            &s.handle_of(&Target::Question(q.question_id)),
            s.model.lead(&q.lead_id).map(|lead| lead.session_id.clone()),
            p,
        ))
        .child(title(head, p));
    if let Some(label) = lead_label(s, &q.lead_id) {
        out = out.child(subtitle(label, p));
    }
    out = out.children(s.model.lead(&q.lead_id).and_then(|lead| asked(s.asked_or_brief_line(lead), p)));
    if !rest.is_empty() {
        out = out.child(message(s, &rest, p).mt(28.0));
    }
    out.child(dock::proposal_card(s, q, q.answer_sent_at == 0, p))
}

fn ask_view(s: &State, q: &Question, p: &Palette) -> El {
    let (head, rest) = model::question_title(&q.body);
    let meta = format!(" · q{}", q.question_id);
    let kind = row()
        .key("focus-kind")
        .w_full()
        .items_center()
        .gap(6.0)
        .pb(20.0)
        .child(icon(&theme::CHAT, 16.0).color(p.ink2))
        .child(text("Chief asks").font(sans(13.0, 600.0)).color(p.ink2))
        .child(rich(meta.clone(), vec![Span::new(0, " ·".len()).color(p.ink4)]).font(sans(13.0, 500.0)).color(p.ink3));
    let mut out = col().key("focus-ask").w_full().child(kind).child(title(head, p));
    if !rest.is_empty() {
        out = out.child(message(s, &rest, p).mt(20.0));
    }
    if !q.proposal.is_empty() {
        out = out.child(dock::proposal_card(s, q, true, p));
    }
    out
}

/// A sheet's body Markdown in serif at 17 on 28: a question's detail, the chief's proposal and
/// answer, a lead's report. `typed` keeps its single line breaks, as plain text did.
pub(super) fn body(s: &State, source: &str, typed: bool, p: &Palette) -> El {
    rendered(s, source, Look::page(serif(17.0, 400.0).lh(28.0), typed, p), p)
}

/// The lead's message, rendered as the Markdown it wrote.
fn message(s: &State, source: &str, p: &Palette) -> El {
    let body = memo("focus-message-body", (source.to_string(), s.linking().version), || body(s, source, false, p));
    col().key("focus-message").w_full().child(body)
}

/// Markdown in the mock's `.md`: serif at `size` on `line` leading, ink text, faint inline code.
pub(super) fn markdown(s: &State, source: &str, size: f32, line: f32, p: &Palette) -> El {
    rendered(s, source, Look::page(serif(size, 400.0).lh(line), false, p), p)
}

/// How `rendered` draws a body: its font, whether its line breaks are kept (typed text), its
/// text, muted, strong (the text's when `None`) and link inks, the gap after a paragraph, how a link looks, whether a bare `#N`
/// links, and whether the body is a selection of its own or left to a parent's group.
#[derive(Clone, Copy)]
pub(super) struct Look {
    body: rune::TextStyle,
    typed: bool,
    ink: rune::Color,
    muted: rune::Color,
    strong: Option<rune::Color>,
    link: rune::Color,
    gap: f32,
    link_look: fn(&str, &Palette) -> (Span, LinkPaint),
    bare_prs: bool,
    own_selection: bool,
}

impl Look {
    pub(super) fn page(body: rune::TextStyle, typed: bool, p: &Palette) -> Look {
        Look {
            body,
            typed,
            ink: p.ink,
            muted: p.ink2,
            strong: None,
            link: p.accent,
            gap: 12.0,
            link_look,
            bare_prs: false,
            own_selection: true,
        }
    }

    /// Typed [`Look::page`] in the quiet ink of a note beside the main text, its strong words
    /// (a lead-in such as `**Unsure:**`) a step brighter, paragraphs closer.
    pub(super) fn muted(body: rune::TextStyle, p: &Palette) -> Look {
        Look { ink: p.ink3, muted: p.ink3, strong: Some(p.ink2), gap: 8.0, ..Look::page(body, true, p) }
    }

    /// A Today item's: the item's own ink for text and links, paragraphs flush, bare `#N`
    /// linked, and its text left to the Today group's one selection.
    pub(super) fn today(body: rune::TextStyle, ink: rune::Color, p: &Palette) -> Look {
        Look {
            body,
            typed: false,
            ink,
            muted: p.ink3,
            strong: None,
            link: ink,
            gap: 0.0,
            link_look: today_link_look,
            bare_prs: true,
            own_selection: false,
        }
    }
}

pub(super) fn rendered(s: &State, source: &str, look: Look, p: &Palette) -> El {
    let style = MarkdownStyle::neutral(true)
        .text(look.ink)
        .muted(look.muted)
        .link(look.link)
        .rule(p.line)
        .quote_rule(p.line)
        .inline_code_bg(p.hover)
        .inline_code_text(look.ink)
        .code_block(p.wash, p.wash)
        .code_block_font(mono(12.5).lh(20.0))
        .body_font(look.body)
        .paragraph_margin(0.0, look.gap)
        .strong_weight(600.0)
        .diagram(p.page, p.line, p.ink3)
        .diagram_surface(p.wash, p.wash, p.hover)
        .diagram_font(sans(11.5, 500.0).lh(15.0));
    let style = match look.strong {
        Some(strong) => style.strong_color(strong),
        None => style,
    };
    let copy_look = CopyLook { rest: p.ink3, lit: p.ink, fill: p.wash };
    let (palette, bare_prs) = (*p, look.bare_prs);
    let linking = s.linking();
    let (mention, code, targets) = (linking.clone(), linking.clone(), linking.clone());
    let markdown = Markdown::new(paths::escape_home_tildes(source))
        .wrap_anywhere(true)
        .selectable(true)
        .html_as_text(true)
        .hard_breaks(look.typed)
        .text_links(linking.version, move |run: &str| {
            let mut found = links::mentions(run, &mention);
            found.extend(paths::paths(run, &mention.home_dir));
            found.extend(mention.refs.find(run));
            found.extend(links::ticket_keys(run));
            found.extend(today::links(run, &mention.targets, bare_prs));
            found
        })
        .code_link(p.accent, move |text: &str| {
            links::code(text, &code)
                .or_else(|| paths::code_path(text, &code.home_dir))
                .or_else(|| links::code_ticket_key(text))
                .or_else(|| today::code_link(text, &code.targets, bare_prs))
        })
        .link_style(move |url| Some((look.link_look)(url, &palette)))
        .link_targets(move |url| !matches!(links::follow(url, &targets.home_dir), links::Destination::Refused))
        .link_help(move |url| {
            Some(if url.starts_with(links::LEAD) {
                "Open this lead".to_string()
            } else if let Some(path) = paths::path_of(url) {
                format!("Open {path}")
            } else if let Some(id) = url.strip_prefix(today::QUESTION) {
                format!("Open q{id}")
            } else if let Some(id) = url.strip_prefix(links::COPY_ONLY) {
                format!("Right-click or press Return to copy {id}")
            } else {
                linking.help(url)
            })
        })
        .on_link_tx(|s: &mut State, url: &str, tx: &mut Tx| {
            if !s.take_swallowed() {
                s.follow_link(url, tx);
            }
        })
        .on_link_secondary(move |s: &mut State, url: &str, at, tx: &mut Tx| {
            if s.take_swallowed() {
                return;
            }
            let mut copies = vec![copy::of_link(url, &s.linking())];
            copies.extend(tx.text_selection().map(|sel| copy::CopyItem::new("selection", sel.text())));
            let open = (!url.starts_with(links::COPY_ONLY)).then(|| url.to_string());
            copy::menu(copies, open, at, tx);
        })
        .code_frame_key(format!("{copy_look:?}"))
        .code_frame(move |card, code| {
            copy_frame(card, format!("copy-code-{}", code.index), "Copy code", code.source.to_string(), code.open, copy_look)
        })
        .diff_frame(move |card, diff| {
            copy_frame(card, format!("copy-diff-{}", diff.index), "Copy diff", with_final_newline(diff.source), diff.open, copy_look)
        })
        .render(&style);
    if look.own_selection { markdown } else { markdown.selection_group(false) }
}

#[derive(Clone, Copy, Debug)]
struct CopyLook {
    rest: rune::Color,
    lit: rune::Color,
    fill: rune::Color,
}

fn with_final_newline(source: &str) -> String {
    if source.is_empty() || source.ends_with('\n') { source.to_string() } else { format!("{source}\n") }
}

fn copy_frame(card: El, key: String, label: &'static str, source: String, streaming: bool, look: CopyLook) -> El {
    let frame = col().key(format!("{key}/frame")).w_full().hover_group().child(card);
    if streaming || source.is_empty() {
        return frame;
    }
    let button = text("Copy")
        .key(key)
        .label(label)
        .font(sans(12.0, 500.0))
        .color(look.rest)
        .group_color(look.lit)
        .group_opacity(0.0, 1.0)
        .fill(look.fill)
        .radius(6.0)
        .px(10.0)
        .py(6.0)
        .pin(None, Some(4.0), Some(4.0), None)
        .on_press(super::guard(move |s: &mut State, tx: &mut Tx| s.copy(&source, tx)));
    frame.child(button)
}

/// A link in text: the accent, the one colour that means "you can act on this", underlined at
/// 40%, the underline solid on hover. A lead mention is also weight 500, so a handle reads as a
/// name, and takes the accent wash on hover; other links open another app, where a hover fill
/// would outlive the pointer. Inline code links are drawn by `code_link`, in the accent only.
fn link_look(url: &str, p: &Palette) -> (Span, LinkPaint) {
    let accent = p.accent;
    let resting = Span::new(0, 0).color(accent).underline(accent.alpha(0.4));
    let hover = LinkPaint::new().underline(accent);
    if url.starts_with(links::LEAD) {
        return (resting.weight(500.0), hover.bg(accent.alpha(0.12)));
    }
    (resting, hover)
}

/// The mock's Today links: the text's own colour with a faint underline, a handle at 600 in
/// ink2, a q-ref at 600 in the accent; the underline solid on hover.
fn today_link_look(url: &str, p: &Palette) -> (Span, LinkPaint) {
    let (accent, handle) = (p.accent, p.ink2);
    if url.starts_with(today::QUESTION) {
        return (Span::new(0, 0).color(accent).weight(600.0).underline(accent.alpha(0.4)), LinkPaint::new().underline(accent));
    }
    let resting = Span::new(0, 0).underline(p.ink4);
    if url.starts_with(links::LEAD) {
        return (resting.color(handle).weight(600.0), LinkPaint::new().underline(handle).bg(accent.alpha(0.12)));
    }
    (resting, LinkPaint::new().underline(handle))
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
    let named = if lead.is_some() { who.as_str() } else { "" };
    let mut out = col()
        .key("focus-permission")
        .w_full()
        .child(kind_line(&theme::SHIELD, "Permission request", named, lead.map(|lead| lead.session_id.clone()), p))
        .child(title(headline, p));
    if let Some(lead) = lead {
        out = out.child(subtitle(model::label(lead), p)).children(asked(s.asked_or_brief_line(lead), p));
    }
    if !perm.input.is_empty() {
        let prompt = if command { "$ " } else { "" };
        let line = format!("{prompt}{}", perm.input);
        let spans = if command { vec![Span::new(0, prompt.len()).color(p.ink4)] } else { Vec::new() };
        out = out.child(section(if command { "The exact command" } else { "Input" }, p)).child(super::shell::card(
            prose(
                rich(line, spans).key("permission-input").selectable(true).uncopied(0..prompt.len()).font(mono(13.5).lh(21.6)).color(p.ink),
            )
            .w_full()
            .py(16.0)
            .px(20.0),
            p,
        ));
    }
    let mut facts = col().w_full().pt(20.0).gap(12.0).child(fact("Tool", mono_fact(&perm.tool_name, p), p));
    if !perm.path.is_empty() {
        facts = facts.child(fact("Working directory", mono_fact(&perm.path, p), p));
    }
    facts = facts.child(fact("Scope", prose(text("this command, once").selectable(true).font(FACT).color(p.ink2)), p));
    if command && lead.is_some() && !perm.description.is_empty() {
        let says = memo("permission-says-md", (perm.description.clone(), s.linking().version), || {
            rendered(s, &without_blocks(&perm.description), Look { ink: p.ink2, ..Look::page(FACT, true, p) }, p)
        });
        facts = facts.child(fact("The lead says", col().key("permission-says").w_full().child(says), p));
    }
    out.child(facts)
}

/// A fact's words: serif, as the mock's `.kv` values that aren't code.
const FACT: rune::TextStyle = serif(15.5, 400.0).lh(24.0);

fn mono_fact(value: &str, p: &Palette) -> El {
    prose(text(value.to_string()).selectable(true).font(mono(12.5).lh(22.0)).color(p.ink))
}

/// One row of the mock's `.kv` grid: a 112pt label, then the value.
fn fact(name: &str, value: El, p: &Palette) -> El {
    row()
        .w_full()
        .gap(16.0)
        .items_start()
        .child(text(name.to_string()).font(sans(13.0, 400.0).lh(22.0)).color(p.ink3).w(112.0))
        .child(value.grow(1.0).min_w(0.0))
}

/// `source` with its code blocks and headings turned into plain lines, for the lead's note beside
/// a permission, which mustn't pass for the sheet's own "exact command" block or its headings:
/// a code block's lines show as text, escaped and unindented, and a heading as a paragraph of its
/// words. Paragraphs, lists, inline code and links are left as written.
fn without_blocks(source: &str) -> String {
    use rune_markdown::{Event, Options, Parser, Tag, TagEnd};
    let options = Options::ENABLE_STRIKETHROUGH | Options::ENABLE_TABLES | Options::ENABLE_TASKLISTS;
    let mut edits: Vec<(std::ops::Range<usize>, String)> = Vec::new();
    let mut code: Option<(std::ops::Range<usize>, String)> = None;
    let mut heading: Option<(std::ops::Range<usize>, Option<std::ops::Range<usize>>)> = None;
    for (event, range) in Parser::new_ext(source, options).into_offset_iter() {
        match event {
            Event::Start(Tag::CodeBlock(_)) if code.is_none() && heading.is_none() => code = Some((range, String::new())),
            Event::Text(text) if code.is_some() => {
                if let Some((_, body)) = code.as_mut() {
                    body.push_str(&text);
                }
            }
            Event::End(TagEnd::CodeBlock) => {
                if let Some((block, body)) = code.take() {
                    let prefix = continuation(source, block.start);
                    let lines: Vec<String> = body.lines().map(|line| escaped(line.trim_start())).collect();
                    edits.push((block, lines.join(&format!("\n{prefix}"))));
                }
            }
            Event::Start(Tag::Heading { .. }) if code.is_none() && heading.is_none() => heading = Some((range, None)),
            Event::End(TagEnd::Heading(_)) => {
                if let Some((block, words)) = heading.take() {
                    edits.push((block, words.map_or_else(String::new, |words| source[words].to_string())));
                }
            }
            _ => {
                if let Some((_, words)) = heading.as_mut() {
                    *words = Some(words.as_ref().map_or(range.clone(), |words| words.start.min(range.start)..words.end.max(range.end)));
                }
            }
        }
    }
    let mut out = source.to_string();
    for (range, replacement) in edits.into_iter().rev() {
        let end = if source[..range.end].ends_with('\n') { range.end - 1 } else { range.end };
        out.replace_range(range.start..end, &replacement);
    }
    out
}

/// What starts a block's later lines inside its containers: the text before `at` on its line,
/// with list markers and indentation as spaces and quote markers kept.
fn continuation(source: &str, at: usize) -> String {
    let line = source[..at].rfind('\n').map_or(0, |n| n + 1);
    source[line..at].chars().map(|c| if c == '>' { '>' } else { ' ' }).collect()
}

/// `line` as literal Markdown text: inline markers escaped, and a character that would start a
/// block (a heading, list, quote or rule) escaped at its start.
fn escaped(line: &str) -> String {
    let mut out = String::with_capacity(line.len());
    for (at, c) in line.char_indices() {
        let starts_block = at == 0 && "#+-=>".contains(c);
        let ordered = at > 0 && ".)".contains(c) && line[..at].chars().all(|d| d.is_ascii_digit());
        if starts_block || ordered || "\\`*_[]<>!&|".contains(c) || (c == '~' && !line[at..].starts_with("~/")) {
            out.push('\\');
        }
        out.push(c);
    }
    out
}

#[cfg(test)]
mod tests {
    use super::without_blocks;

    #[test]
    fn a_notes_code_blocks_and_headings_become_plain_lines() {
        assert_eq!(
            without_blocks("Run it:\n\n```bash\nnpm run *e2e*\n  # retry\n```\n\nThen stop."),
            "Run it:\n\nnpm run \\*e2e\\*\n\\# retry\n\nThen stop."
        );
        assert_eq!(without_blocks("## The **plan**\n\nTwo steps"), "The **plan**\n\nTwo steps");
        assert_eq!(without_blocks("Steps\n\n    rm -rf build\n\nDone"), "Steps\n\nrm -rf build\n\nDone");
        assert_eq!(without_blocks("- first\n\n  ```\n  a\n  b\n  ```\n- second"), "- first\n\n  a\n  b\n- second");
        let kept = "A `code` span, a [link](https://example.com) and\n- a list\n- of two";
        assert_eq!(without_blocks(kept), kept);
    }
}
