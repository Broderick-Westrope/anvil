use rune::{Color, Cycle, El, Icon, Span, Tx, col, icon, memo, rich, row, text};

use super::fit::{clipped, prose};
use super::sheet::{Look, markdown, rendered, section};
use super::shell::{ButtonLook, card, small_button};
use crate::api::{DisplayState, Lead};
use crate::app::{Mode, State};
use crate::model::Target;
use crate::readable;
use crate::theme::{self, Palette, mono, sans};
use crate::time::{clock_on, midnight};
use crate::timeline::{self, Item, Marker, Section, Tool, Turn, Who};

const STEPS_READING: &str = "Reading its steps…";

const STEPS_UNREAD: &str = "Its steps couldn't be read";

const STEPS_UNAVAILABLE: &str = "Its steps aren't available";

const EARLIER_STEPS: &str = "Earlier steps not loaded";

pub(super) fn timeline(s: &State, lead: &Lead, p: &Palette) -> Option<El> {
    let t = s.timeline.as_ref().filter(|t| t.lead == lead.session_id)?;
    let running = lead.display_state == DisplayState::Working;
    let key = format!("timeline-{}", lead.session_id);
    let answering = answering(s);
    let today = midnight(s.wall());
    let deps = (lead.session_id.clone(), t.version, s.linking().version, running, answering, today);
    Some(memo(key.clone(), deps, || {
        if t.loaded && t.too_old {
            return col().key(key).w_full().pt(16.0).child(quiet("timeline-note", timeline::TOO_OLD, p));
        }
        let mut out = col().key(key).w_full().child(section("Timeline", p).key("timeline-head"));
        if !t.loaded && t.failed && !t.reading {
            return out.child(
                row()
                    .key("timeline-retry")
                    .label("Read the timeline again")
                    .min_h(28.0)
                    .items_center()
                    .hover_group()
                    .focusable(true)
                    .press_on_return()
                    .child(text("Couldn't be read · Retry").font(sans(13.0, 400.0)).color(p.ink3).group_color(p.ink2))
                    .on_press(super::guard(|s: &mut State, _: &mut Tx| s.retry_timeline())),
            );
        }
        if !t.loaded {
            return out.child(quiet("timeline-note", "Reading…", p));
        }
        let scroll = s.selected.as_ref().map(super::sheet_scroll_key).unwrap_or_default();
        let shared = (s.linking().version, running, scroll.clone(), answering, today);
        let view = View { s, t, p, scroll, answering };
        for marker in &timeline::earlier_markers(&t.messages, &t.runs, t.has_earlier) {
            out = out.child(view.earlier(marker));
        }
        if t.has_earlier {
            let words = if t.reading_earlier { "Reading…" } else { "Show earlier" };
            out = out.child(
                row()
                    .key("timeline-earlier")
                    .label("Show earlier messages")
                    .min_h(28.0)
                    .items_center()
                    .hover_group()
                    .focusable(true)
                    .press_on_return()
                    .child(text(words).font(sans(13.0, 400.0)).color(p.ink3).group_color(p.ink2))
                    .on_press(super::guard(|s: &mut State, _: &mut Tx| s.show_earlier())),
            );
        }
        for turn in timeline::turns(&t.messages, &t.runs, !t.has_earlier, running) {
            let deps = (timeline::turn_version(&turn, t), shared.clone());
            out = out.child(memo(format!("tl-turn-{}", turn.key), deps, || view.turn(&turn)));
        }
        out
    }))
}

fn earlier_steps(key: &str, reading: bool, p: &Palette) -> El {
    let words = if reading { "Reading…" } else { "Show earlier" };
    row()
        .key(key.to_string())
        .label(format!("{EARLIER_STEPS}: show earlier messages"))
        .w_full()
        .min_h(24.0)
        .gap(8.0)
        .items_center()
        .hover_group()
        .focusable(true)
        .press_on_return()
        .child(icon(&theme::RIGHT, 13.0).color(p.ink4).group_color(p.ink2))
        .child(clipped(text(format!("{EARLIER_STEPS} · {words}")).font(sans(13.0, 400.0)).color(p.ink3).group_color(p.ink2)))
}

fn quiet(key: &str, words: &str, p: &Palette) -> El {
    prose(text(words.to_string()).key(key.to_string()).font(sans(13.0, 400.0)).color(p.ink3)).pb(4.0)
}

struct View<'a> {
    s: &'a State,
    t: &'a timeline::Timeline,
    p: &'a Palette,
    scroll: String,
    answering: Option<Answering>,
}

#[derive(Clone, Copy, Debug, Hash, PartialEq)]
struct Answering {
    question: i64,
    proposed: bool,
    showing_proposal: bool,
}

fn answering(s: &State) -> Option<Answering> {
    let Some(Target::Question(id)) = &s.selected else { return None };
    let q = s.model.question(*id).filter(|q| q.answer_sent_at == 0)?;
    Some(Answering {
        question: q.question_id,
        proposed: !q.proposal.is_empty(),
        showing_proposal: s.question_mode(&q.proposal) == Mode::Proposal,
    })
}

impl View<'_> {
    fn turn(&self, turn: &Turn) -> El {
        let p = self.p;
        let mut out = col().w_full().pt(16.0).gap(10.0);
        if let Some(marker) = &turn.marker {
            out = out.child(self.marker(marker));
        }
        for item in turn.head.iter().filter(|item| self.shown(item)) {
            out = out.child(self.item(item));
        }
        let reply = match &turn.reply {
            Some(Item::Text { id, text }) => {
                Some(col().key(format!("tl-reply-{id}")).w_full().child(markdown(self.s, text, 16.0, 26.0, p)))
            }
            _ => None,
        };
        if let Some(counts) = &turn.counts {
            let fold = format!("turn:{}", turn.key);
            let open = self.t.open.contains(&fold);
            let line = summary(turn.key, counts, open, fold, self.scroll.clone(), p);
            let rows = open.then(|| {
                turn.folded
                    .iter()
                    .filter(|item| self.shown(item))
                    .fold(col().key(format!("tl-fold-{}/rows", turn.key)).w_full().pl(20.0).gap(8.0), |rows, item| {
                        rows.child(self.item(item))
                    })
            });
            match reply {
                Some(reply) => out = out.children(rows).child(reply).child(line),
                None => out = out.child(line).children(rows),
            }
        } else if let Some(reply) = reply {
            out = out.child(reply);
        }
        for item in turn.after.iter().filter(|item| self.shown(item)) {
            out = out.child(self.item(item));
        }
        out
    }

    fn marker(&self, marker: &Marker) -> El {
        let p = self.p;
        let key = format!("tl-run-{}", marker.run);
        let heading = marker.heading(&clock_on(marker.at, self.s.wall()));
        col()
            .key(key.clone())
            .w_full()
            .pt(12.0)
            .gap(2.0)
            .child(prose(text(heading).key(format!("{key}/heading")).font(sans(13.0, 600.0)).color(p.ink2)))
    }

    fn earlier(&self, marker: &Marker) -> El {
        let p = self.p;
        let key = format!("tl-run-{}", marker.run);
        let heading = marker.heading(&clock_on(marker.at, self.s.wall()));
        let out = col()
            .key(key.clone())
            .w_full()
            .pt(12.0)
            .gap(2.0)
            .child(prose(text(heading).key(format!("{key}/heading")).font(sans(13.0, 600.0)).color(p.ink2)));
        if marker.line.is_empty() {
            return out;
        }
        out.child(col().key(format!("{key}/line")).w_full().child(rendered(
            self.s,
            &marker.line,
            Look::muted(sans(13.0, 400.0).lh(19.5), p),
            p,
        )))
    }

    /// Whether to draw an item: not a prompt delivering an answer that its
    /// ask's row already shows.
    fn shown(&self, item: &Item) -> bool {
        match item {
            Item::Prompt { answers, .. } if *answers > 0 => {
                !self.t.asks.values().any(|ask| ask.question_id == *answers && timeline::ask_line(ask).is_some())
            }
            _ => true,
        }
    }

    fn item(&self, item: &Item) -> El {
        let p = self.p;
        match item {
            Item::Prompt { id, who, text: words, .. } => self.prompt(id, *who, words),
            Item::Notice { id, text: words } => {
                clipped(text(words.clone()).key(format!("tl-notice-{id}")).font(sans(13.0, 400.0)).color(p.ink3)).w_full()
            }
            Item::Text { id, text: words } => col().key(format!("tl-text-{id}-{}", words.len())).w_full().child(rendered(
                self.s,
                words,
                Look::muted(sans(14.0, 400.0).lh(22.0), p),
                p,
            )),
            Item::Tool(tool) if tool.call.name == "ask_chief" => self.ask(tool),
            Item::Tool(tool) => self.tool(tool),
        }
    }

    fn prompt(&self, id: &str, who: Who, words: &str) -> El {
        let p = self.p;
        let key = format!("tl-prompt-{id}-{}", who.word());
        let fold = format!("brief:{id}");
        let lines = words.lines().count();
        let cut = who == Who::Brief && lines > timeline::BRIEF_LINES && !self.t.open.contains(&fold);
        let shown = if cut { words.lines().take(timeline::BRIEF_LINES).collect::<Vec<_>>().join("\n") } else { words.to_string() };
        let mut body = col()
            .key(key.clone())
            .w_full()
            .fill(p.band)
            .radius(8.0)
            .py(10.0)
            .px(14.0)
            .gap(4.0)
            .child(text(who.word()).key(format!("{key}/who")).font(sans(12.0, 600.0)).color(p.ink3))
            .child(rendered(self.s, &shown, Look::page(sans(14.0, 400.0).lh(22.0), true, p), p));
        if who == Who::Brief && lines > timeline::BRIEF_LINES {
            let words = if cut { "Show all" } else { "Show less" };
            body = body.child(
                row()
                    .key(format!("{key}/more"))
                    .label(if cut { "Show the whole brief" } else { "Show less of the brief" })
                    .hover_group()
                    .focusable(true)
                    .press_on_return()
                    .child(text(words).font(sans(12.5, 400.0)).color(p.ink3).group_color(p.ink))
                    .on_press(super::guard(move |s: &mut State, _: &mut Tx| s.toggle_fold(&fold))),
            );
        }
        body
    }

    fn ask(&self, tool: &Tool) -> El {
        let p = self.p;
        let key = format!("tl-ask-{}", tool.call.id);
        let ask = self.t.asks.get(&tool.call.id);
        if let Some(line) = ask.and_then(timeline::ask_line) {
            return row()
                .key(key.clone())
                .w_full()
                .gap(8.0)
                .items_center()
                .child(icon(&theme::CHECK, 13.0).color(p.ink3))
                .child(clipped(text(line).key(format!("{key}/line")).font(sans(13.5, 400.0)).color(p.ink2)));
        }
        let input: serde_json::Map<String, serde_json::Value> =
            serde_json::from_str::<serde_json::Value>(&tool.call.input).ok().and_then(|v| v.as_object().cloned()).unwrap_or_default();
        let question = readable::field(&input, &["question"]);
        let head = match ask.map(|ask| ask.question_id).filter(|id| *id > 0) {
            Some(id) => format!("Asked the chief · q{id}"),
            None => "Asked the chief".to_string(),
        };
        let open = ask.filter(|ask| ask.question_id > 0 && matches!(ask.state.as_str(), "open" | "proposed"));
        card(col().key(key.clone()).w_full().py(12.0).px(16.0).gap(6.0), p)
            .child(text(head).key(format!("{key}/head")).font(sans(12.5, 600.0)).color(p.ink2))
            .child(rendered(self.s, &question, Look::page(sans(14.0, 400.0).lh(22.0), true, p), p))
            .children(open.map(|ask| self.answer(&key, ask.question_id)))
    }

    fn answer(&self, key: &str, question: i64) -> El {
        let p = self.p;
        let foot = row().key(format!("{key}/foot")).w_full().pt(4.0).gap(6.0).flex_wrap().justify_end();
        match self.answering.filter(|a| a.question == question) {
            Some(a) if a.proposed && a.showing_proposal => foot
                .child(small_button(&format!("{key}/edit"), "Edit", "e", ButtonLook::Plain, p, |s, _| s.edit()))
                .child(small_button(&format!("{key}/own"), "Write my own", "a", ButtonLook::Plain, p, |s, _| s.write_own()))
                .child(small_button(&format!("{key}/accept"), "Accept", "y", ButtonLook::Primary, p, |s, tx| s.accept(tx))),
            Some(_) => foot.child(small_button(&format!("{key}/own"), "Write my own", "a", ButtonLook::Plain, p, |s, _| s.write_own())),
            None => foot.justify_start().child(
                row()
                    .key(format!("{key}/answer"))
                    .label(format!("Answer q{question}"))
                    .hover_group()
                    .focusable(true)
                    .press_on_return()
                    .child(text("Answer").font(sans(13.0, 500.0)).color(p.accent).group_color(p.ink))
                    .on_press(super::guard(move |s: &mut State, _: &mut Tx| s.open_row(Target::Question(question)))),
            ),
        }
    }

    fn tool(&self, tool: &Tool) -> El {
        let p = self.p;
        let id = tool.call.id.clone();
        let key = format!("tl-tool-{id}");
        let open = self.t.open.contains(&timeline::tool_key(&id));
        let input: serde_json::Map<String, serde_json::Value> =
            serde_json::from_str::<serde_json::Value>(&tool.call.input).ok().and_then(|v| v.as_object().cloned()).unwrap_or_default();
        let label = readable::label(&tool.call.name, &input);
        let words = if tool.agent() && matches!(tool.call.name.as_str(), "task" | "agent") {
            let kind = readable::field(&input, &["subagent_type", "handle"]);
            let name = if kind.is_empty() { "Specialist".to_string() } else { readable::specialist_name(&kind) };
            format!("{name}: {}", label.verb)
        } else if label.object.is_empty() {
            label.verb.clone()
        } else {
            format!("{} {}", label.verb, label.object)
        };
        let ink = if tool.failed() { p.bad } else { p.ink2 };
        let line = row()
            .key(key.clone())
            .label(words.clone())
            .w_full()
            .min_h(24.0)
            .gap(8.0)
            .items_center()
            .hover_group()
            .focusable(true)
            .press_on_return()
            .child(row().w(14.0).h(14.0).items_center().justify_center().child(glyph(tool, open, p)))
            .child(clipped(text(words).key(format!("{key}/words")).font(sans(13.5, 400.0)).color(ink).group_color(p.ink)))
            .on_press(super::guard(move |s: &mut State, _: &mut Tx| s.toggle_tool(&id)));
        if !open {
            return line;
        }
        let steps = tool.specialist().then(|| self.steps(&key, tool));
        let mut detail = col().key(format!("{key}/detail")).w_full().pl(22.0).gap(6.0);
        let trimmed = tool.trimmed();
        if !trimmed.is_empty() {
            let reading = trimmed.iter().any(|id| self.t.fetching.contains_key(*id));
            let note = if reading { timeline::READING_WHOLE } else { timeline::UNREAD_WHOLE };
            detail = detail.child(quiet(&format!("{key}/whole"), note, p));
            if reading {
                return col().key(format!("{key}/open")).w_full().gap(6.0).child(line).children(steps).child(detail);
            }
        }
        for (at, (name, part)) in timeline::detail(tool).into_iter().enumerate() {
            detail = detail.child(text(name).key(format!("{key}/label-{at}")).font(sans(12.0, 600.0)).color(p.ink3));
            detail = detail.child(self.section(&format!("{key}/part-{at}"), part));
        }
        col().key(format!("{key}/open")).w_full().gap(6.0).child(line).children(steps).child(detail)
    }

    fn steps(&self, key: &str, tool: &Tool) -> El {
        let key = format!("{key}/steps");
        let mut out = col().key(key.clone()).w_full().pl(22.0).gap(6.0);
        let Some(task) = self.t.tasks.get(&tool.call.id) else {
            return out.child(quiet(&format!("{key}/note"), STEPS_UNAVAILABLE, self.p));
        };
        match self.t.specialists.get(&task.call_id) {
            Some(steps) if !steps.reading || !steps.messages.is_empty() => {
                if steps.failed {
                    return out.child(quiet(&format!("{key}/note"), STEPS_UNREAD, self.p));
                }
                if steps.has_earlier {
                    let call = task.call_id.clone();
                    let press = super::guard(move |s: &mut State, _: &mut Tx| s.show_earlier_steps(&call));
                    out = out.child(earlier_steps(&format!("{key}/earlier"), steps.reading_earlier, self.p).on_press(press));
                }
                let turns = timeline::turns(&steps.messages, &[], !steps.has_earlier, tool.running);
                turns.iter().fold(out, |out, turn| out.child(self.turn(turn).key(format!("tl-turn-{}", turn.key))))
            }
            _ => out.child(quiet(&format!("{key}/note"), STEPS_READING, self.p)),
        }
    }

    fn section(&self, key: &str, part: Section) -> El {
        let p = self.p;
        let block = |inner: El| card(col().key(key.to_string()).w_full().py(10.0).px(14.0), p).child(inner);
        match part {
            Section::Code(code) => block(prose(text(code).selectable(true).font(mono(12.0).lh(18.0)).color(p.ink2))),
            Section::Diff(lines) => {
                let mut all = String::new();
                let mut spans = Vec::new();
                for (sign, line) in lines {
                    let start = all.len();
                    all.push_str(&format!("{sign} {line}\n"));
                    let ink: Color = if sign == '+' { p.ok } else { p.bad };
                    spans.push(Span::new(start, all.len()).color(ink));
                }
                block(prose(rich(all.trim_end().to_string(), spans).selectable(true).font(mono(12.0).lh(18.0)).color(p.ink2)))
            }
            Section::Markdown(source) => block(rendered(self.s, &source, Look::page(sans(14.0, 400.0).lh(22.0), false, p), p)),
            Section::Note(note) => quiet(key, &note, p),
        }
    }
}

fn summary(turn: &str, counts: &timeline::Counts, open: bool, fold: String, scroll: String, p: &Palette) -> El {
    let key = format!("tl-fold-{turn}");
    let mut line = String::new();
    let mut spans = Vec::new();
    for (at, (part, bad)) in counts.parts().into_iter().enumerate() {
        if at > 0 {
            line.push_str(" · ");
        }
        let start = line.len();
        line.push_str(&part);
        if bad {
            spans.push(Span::new(start, line.len()).color(p.bad));
        }
    }
    let label = if open { format!("Hide: {line}") } else { format!("Show: {line}") };
    row()
        .key(key.clone())
        .label(label)
        .w_full()
        .min_h(24.0)
        .gap(8.0)
        .items_center()
        .hover_group()
        .focusable(true)
        .press_on_return()
        .child(icon(if open { &theme::DOWN } else { &theme::RIGHT }, 13.0).color(p.ink4).group_color(p.ink2))
        .child(clipped(rich(line, spans).key(format!("{key}/parts")).font(sans(13.0, 400.0)).color(p.ink3)))
        .on_press(super::guard(move |s: &mut State, tx: &mut Tx| {
            s.toggle_fold(&fold);
            keep_in_place(tx, key.clone(), scroll.clone());
        }))
}

fn keep_in_place(tx: &mut Tx, key: String, scroll: String) {
    tx.read_layout(key.clone(), move |_: &mut State, line, tx| {
        let Some(line) = line else { return };
        tx.read_layout(scroll, move |_: &mut State, viewport, tx| {
            if let Some(viewport) = viewport {
                tx.scroll_key_to(key, line[1] - viewport[1]);
            }
        });
    });
}

fn glyph(tool: &Tool, open: bool, p: &Palette) -> El {
    let (mark, ink): (&'static Icon, Color) = if tool.failed() {
        (&theme::X_CIRCLE, p.bad)
    } else if tool.running {
        (&theme::DOT, p.ink)
    } else if open {
        (&theme::DOWN, p.ink3)
    } else {
        (&theme::RIGHT, p.ink4)
    };
    let mark = icon(mark, 13.0).color(ink);
    if tool.running {
        mark.cycle(Cycle { period: 1.4, phase: 0.0, stops: theme::PULSE, still: 1.0, fps: Cycle::DISPLAY_RATE })
    } else {
        mark
    }
}
