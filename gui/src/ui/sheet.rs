//! The focus sheet: what the selected row is, as the mock's focus views show it, with the dock
//! at its foot and the toast over it.

use rune::time::LocalTime;
use rune::{El, Icon, ScrollSpec, Span, col, el, icon, rich, row, text};
use rune_kit::{Markdown, MarkdownStyle};

use super::{change_glyph, dock};
use crate::api::{Lead, LeadChange, Permission, Question};
use crate::app::State;
use crate::model::{self, ChangeLook, Target};
use crate::theme::{self, Palette, mono, sans, serif};

/// The content column's widest, as the mock's `.fin` measure.
const MEASURE: f32 = 720.0;
const GUTTER: f32 = 56.0;

pub fn focus_pane(s: &State, p: &Palette) -> El {
    let body = match &s.selected {
        Some(Target::Question(id)) => s.model.question(*id).map(|q| question_view(s, q, p)),
        Some(Target::Permission(id)) => s.model.permission(id).map(|perm| permission_view(s, perm, p)),
        Some(Target::Lead(id)) => s.model.lead(id).map(|lead| lead_view(lead, p)),
        None => None,
    };
    let mut pane = col().key("focus").grow(1.0).min_w(0.0).h_full().my(8.0).fill(p.page).radius(16.0);
    pane = match body {
        Some(body) => {
            let page = col().w_full().max_w(MEASURE + 2.0 * GUTTER).px(GUTTER).pt(40.0).pb(56.0).child(body);
            pane.child(col().key("focus-scroll").w_full().grow(1.0).min_h(0.0).items_center().scroll(ScrollSpec::default()).child(page))
        }
        None => pane.child(empty(s, p)),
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
    let headline = if s.model.leads().next().is_some() { "Nothing in this view" } else { "Nothing running" };
    col()
        .key("focus-empty")
        .w_full()
        .grow(1.0)
        .items_center()
        .justify_center()
        .gap(8.0)
        .child(text(headline).font(serif(26.0, 450.0).lh(31.0)).color(p.ink2))
        .child(text("Ask the chief to start a lead.").font(sans(13.0, 400.0)).color(p.ink3))
}

/// The kind line over the title: glyph and word in one colour, and on the right what the lead
/// has cost so far.
fn kind_line(glyph: &'static Icon, word: &str, cost: f64, p: &Palette) -> El {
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
fn shows_cost(cost: f64) -> bool {
    cost >= 0.005
}

fn title(content: String, p: &Palette) -> El {
    text(content).key("focus-title").font(serif(34.0, 450.0).lh(40.0).tracking(-0.41)).color(p.ink).wrap().pb(8.0)
}

fn subtitle(content: String, p: &Palette) -> El {
    text(content).key("focus-subtitle").font(sans(13.0, 400.0)).color(p.ink3).wrap().pb(8.0)
}

/// The mock's kvline: `name <b>value</b>` pairs under the title.
fn kvline(name: &str, value: &str, p: &Palette) -> El {
    let line = format!("{name} {value}");
    let value = Span::new(name.len() + 1, line.len()).bold().color(p.ink2);
    rich(line, vec![value]).key("focus-kvline").font(sans(13.0, 400.0)).color(p.ink3).mt(4.0)
}

fn section(name: &str, p: &Palette) -> El {
    text(name.to_string()).font(sans(13.0, 600.0).lh(16.0)).color(p.ink2).pt(40.0).pb(12.0)
}

fn lead_label(s: &State, session_id: &str) -> Option<String> {
    s.model.lead(session_id).map(model::label)
}

fn question_view(s: &State, q: &Question, p: &Palette) -> El {
    let (head, rest) = match q.body.split_once("\n\n") {
        Some((head, rest)) => (head.trim().to_string(), rest.trim().to_string()),
        None => (q.body.trim().to_string(), String::new()),
    };
    let mut out = col().key("focus-question").w_full().child(kind_line(&theme::HELP, "Question", 0.0, p)).child(title(head, p));
    if let Some(label) = lead_label(s, &q.lead_id) {
        out = out.child(subtitle(label, p));
    }
    if !rest.is_empty() {
        out = out.child(message(&rest, p).mt(28.0));
    }
    out.child(dock::proposal_card(s, q, q.answer_sent_at == 0, p))
}

/// The lead's message, rendered as the Markdown it wrote.
fn message(source: &str, p: &Palette) -> El {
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
        .body_font(serif(17.0, 400.0).lh(28.0))
        .paragraph_margin(0.0, 12.0)
        .strong_weight(600.0);
    col().key("focus-message").w_full().child(Markdown::new(source).render(&style))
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
        .child(value.wrap().grow(1.0).min_w(0.0))
}

fn started(lead: &Lead) -> String {
    let at = LocalTime::at(lead.created_at);
    format!("{:02}:{:02}", at.hour, at.minute)
}

fn lead_view(lead: &Lead, p: &Palette) -> El {
    let (glyph, word): (&'static Icon, &str) = match lead.display_state.as_str() {
        "error" => (&theme::X_CIRCLE, "Error"),
        "done" => (&theme::DONE, "Ready to review"),
        "idle" => (&theme::DASH, "Idle"),
        "interrupted" => (&theme::STOP, "Stopped"),
        _ => (&theme::DOT, "Working"),
    };
    let done = lead.display_state == "done";
    let cost = if done { 0.0 } else { lead.cost };
    let mut out = col().key("focus-lead").w_full().child(kind_line(glyph, word, cost, p)).child(title(model::label(lead), p));
    if done {
        if shows_cost(lead.cost) {
            out = out.child(kvline("Cost", &format!("${:.2}", lead.cost), p));
        }
        if !lead.changes.is_empty() {
            out = out.child(changes(&lead.changes, p));
        }
    } else if lead.created_at > 0 {
        out = out.child(kvline("Started", &started(lead), p));
    }
    out
}

fn changes(changes: &[LeadChange], p: &Palette) -> El {
    let added: i64 = changes.iter().flat_map(|c| &c.files).map(|f| f.added).sum();
    let deleted: i64 = changes.iter().flat_map(|c| &c.files).map(|f| f.deleted).sum();
    let name = if changes.len() > 1 { format!("Changes · {}", changes.len()) } else { "Change".to_string() };
    let header = row()
        .w_full()
        .items_center()
        .gap(10.0)
        .pt(40.0)
        .pb(12.0)
        .child(text(name).font(sans(13.0, 600.0).lh(16.0)).color(p.ink2))
        .child(el().grow(1.0))
        .child(text(format!("+{added}")).font(sans(13.0, 500.0)).color(p.ok))
        .child(text(format!("\u{2212}{deleted}")).font(sans(13.0, 500.0)).color(p.bad));
    let mut out = col().key("changes").w_full().child(header);
    for (index, change) in changes.iter().enumerate() {
        out = out.child(change_card(change, index, p));
    }
    out
}

fn pr_state(change: &LeadChange) -> String {
    match &change.pr {
        Some(pr) if pr.state == "merged" => format!("#{} merged", pr.number),
        Some(pr) if pr.state == "closed" => format!("#{} closed", pr.number),
        Some(pr) if pr.draft => format!("#{} draft", pr.number),
        Some(pr) => format!("#{} open", pr.number),
        None if change.unpushed.is_some_and(|n| n > 0) || change.ahead.is_none() => "Local only".into(),
        None => "Pushed, no PR".into(),
    }
}

fn change_card(change: &LeadChange, index: usize, p: &Palette) -> El {
    let (glyph, tint) = change_glyph(ChangeLook::of(std::slice::from_ref(change)), p);
    let mut head = row()
        .w_full()
        .items_center()
        .gap(8.0)
        .child(icon(glyph, 16.0).color(tint))
        .child(text(pr_state(change)).font(sans(14.5, 600.0)).color(p.ink));
    if let Some(checks) = change.pr.as_ref().map(|pr| pr.checks.as_str()).filter(|c| !c.is_empty()) {
        let look = match checks {
            "success" => p.ok,
            "failure" => p.bad,
            _ => p.ink3,
        };
        head = head.child(el().grow(1.0)).child(text(format!("checks {checks}")).font(sans(13.0, 400.0)).color(look));
    }
    let mut card = col()
        .key(format!("change-{index}"))
        .w_full()
        .py(10.0)
        .gap(4.0)
        .child(head)
        .child(text(model::change_summary(change)).font(sans(13.0, 400.0)).color(p.ink3).wrap().pl(24.0));
    if !change.pr_error.is_empty() {
        card = card.child(text(format!("gh: {}", change.pr_error)).font(sans(12.0, 400.0)).color(p.bad).wrap().pl(24.0));
    }
    for file in &change.files {
        card = card.child(
            row()
                .w_full()
                .pl(24.0)
                .gap(8.0)
                .child(text(file.path.clone()).font(mono(12.5).lh(19.0)).color(p.ink2).truncate().grow(1.0).min_w(0.0))
                .child(text(format!("+{}", file.added)).font(mono(12.5)).color(p.ok))
                .child(text(format!("\u{2212}{}", file.deleted)).font(mono(12.5)).color(p.bad)),
        );
    }
    card
}
