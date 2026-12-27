//! A lead's timeline (`crate::timeline`), at the foot of its sheet: each run's marker, each turn's
//! prompt, its folded rows behind one summary line, its latest text and the rows after it.

use rune::{Color, Cycle, El, Icon, Span, Tx, col, icon, memo, rich, row, text};

use super::clock;
use super::fit::{clipped, prose};
use super::sheet::{Look, markdown, rendered, section};
use super::shell::{ButtonLook, card, small_button};
use crate::api::{DisplayState, Lead};
use crate::app::{Mode, State};
use crate::model::Target;
use crate::readable;
use crate::theme::{self, Palette, mono, sans};
use crate::timeline::{self, Item, Marker, Section, Tool, Turn, Who};

/// A specialist row's note while its steps are read.
const STEPS_READING: &str = "Reading its steps…";

/// A specialist row's note when its steps couldn't be read.
const STEPS_UNREAD: &str = "Its steps couldn't be read";

/// A specialist row's note when no window read names its task, so its run isn't known: an
/// older host, or a call the host recorded no run for.
const STEPS_UNAVAILABLE: &str = "Its steps aren't available";

/// The line under a run marker whose steps before the window aren't held.
const EARLIER_STEPS: &str = "Earlier steps not loaded";

/// `lead`'s timeline, when the selected lead's is held: a quiet line while the first window is
/// read or when it couldn't be, else its turns oldest first, under "Show earlier" while older
/// messages exist. Memoised on the timeline's version, and each turn on its own
/// (`timeline::turn_version`), so a streamed message builds only its turn again.
pub(super) fn timeline(s: &State, lead: &Lead, p: &Palette) -> Option<El> {
    let t = s.timeline.as_ref().filter(|t| t.lead == lead.session_id)?;
    let running = lead.display_state == DisplayState::Working;
    let key = format!("timeline-{}", lead.session_id);
    let answering = answering(s);
    let deps = (lead.session_id.clone(), t.version, s.linking().version, running, answering);
    Some(memo(key.clone(), deps, || {
        if t.loaded && t.too_old {
            return col().key(key).w_full().pt(16.0).child(quiet("timeline-note", timeline::TOO_OLD, p));
        }
        let mut out = col().key(key).w_full().child(section("Timeline", p).key("timeline-head"));
        if !t.loaded {
            let words = if t.failed { "Couldn't be read" } else { "Reading…" };
            return out.child(quiet("timeline-note", words, p));
        }
        let earlier = timeline::earlier_markers(&t.messages, &t.runs, t.has_earlier);
        if t.has_earlier && earlier.is_empty() {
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
        let scroll = s.selected.as_ref().map(super::sheet_scroll_key).unwrap_or_default();
        let shared = (s.linking().version, running, scroll.clone(), answering);
        let view = View { s, t, p, scroll, answering };
        for marker in &earlier {
            out = out.child(view.earlier(marker));
        }
        for turn in timeline::turns(&t.messages, &t.runs, !t.has_earlier, running) {
            let deps = (timeline::turn_version(&turn, t), shared.clone());
            out = out.child(memo(format!("tl-turn-memo-{}", turn.key), deps, || view.turn(&turn)));
        }
        out
    }))
}

/// "Earlier steps not loaded · Show earlier" ("· Reading…" while `reading`), a Tab stop that
/// Return presses; the caller adds what pressing it does.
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
    /// The sheet's scroll viewport.
    scroll: String,
    answering: Option<Answering>,
}

/// The question the page is for, while it waits for an answer, which its ask in the timeline
/// answers in place: its ID, whether the chief proposed an answer, and whether the dock shows it
/// (rather than a field).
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
        let mut out = col().key(format!("tl-turn-{}", turn.key)).w_full().pt(16.0).gap(10.0);
        if let Some(marker) = &turn.marker {
            out = out.child(self.marker(marker));
        }
        for item in &turn.head {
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
                turn.folded.iter().fold(col().key(format!("tl-fold-{}/rows", turn.key)).w_full().pl(20.0).gap(8.0), |rows, item| {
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
        for item in &turn.after {
            out = out.child(self.item(item));
        }
        out
    }

    fn marker(&self, marker: &Marker) -> El {
        let p = self.p;
        let key = format!("tl-run-{}", marker.run);
        let mut out = col()
            .key(key.clone())
            .w_full()
            .pt(12.0)
            .gap(2.0)
            .child(prose(text(marker.heading(&clock(marker.at))).key(format!("{key}/heading")).font(sans(13.0, 600.0)).color(p.ink2)));
        if marker.by.is_some() && !marker.line.is_empty() {
            out = out.child(clipped(text(marker.line.clone()).key(format!("{key}/line")).font(sans(13.0, 400.0)).color(p.ink3)).w_full());
        }
        out
    }

    /// A run opened before the window: its marker, its opener's first lines, and the line that
    /// reads the steps between it and what's held.
    fn earlier(&self, marker: &Marker) -> El {
        let p = self.p;
        let key = format!("tl-run-{}", marker.run);
        let mut out = col()
            .key(key.clone())
            .w_full()
            .pt(12.0)
            .gap(2.0)
            .child(prose(text(marker.heading(&clock(marker.at))).key(format!("{key}/heading")).font(sans(13.0, 600.0)).color(p.ink2)));
        if !marker.line.is_empty() {
            out = out.child(col().key(format!("{key}/line")).w_full().child(rendered(
                self.s,
                &marker.line,
                Look::muted(sans(13.0, 400.0).lh(19.5), p),
                p,
            )));
        }
        out.child(
            earlier_steps(&format!("{key}/earlier"), self.t.reading_earlier, p)
                .mt(4.0)
                .on_press(super::guard(|s: &mut State, _: &mut Tx| s.show_earlier())),
        )
    }

    fn item(&self, item: &Item) -> El {
        let p = self.p;
        match item {
            Item::Prompt { id, who, text: words } => self.prompt(id, *who, words),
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

    /// A message to the lead on the band Brodie's own prompts sit on, under who wrote it. The
    /// brief shows its first lines until opened.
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

    /// An `ask_chief` call, by the window's entry for it: one line once its question was answered
    /// or dismissed, else the question in place, numbered when the window names it.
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

    /// An open ask's way to an answer: on its own question's page, the dock's buttons, which act
    /// on the selected question as the dock's do; elsewhere a link to its question.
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

    /// A tool row in `readable`'s words (a specialist by its name and description), opening to
    /// its input and output.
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
            let reading = trimmed.iter().any(|id| self.t.fetching.contains(*id));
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

    /// A specialist call's own steps under its row, the windows of its run (its task in the
    /// timeline's `tasks`) read so far, folded per turn as the lead's are, running while the call
    /// has no result; "Show earlier" first while earlier steps exist, or a quiet line alone while
    /// they're read, when they couldn't be, or when no window names its task.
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
                turns.iter().fold(out, |out, turn| out.child(self.turn(turn)))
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

/// The fold's one line: a caret, then what it holds, failures in the error colour. Pressing it
/// keeps it where it sat in the sheet's viewport `scroll`, as the TUI keeps a toggled line's row.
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

/// Keeps `key` where it sits in the viewport `scroll` through the change the handler makes.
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
