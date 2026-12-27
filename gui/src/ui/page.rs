//! A lead's page, the focus pane for an open or closed lead: its header (handle, label, state,
//! cost, runs and what Brodie asked), its card, its timeline and Touched, beside them in a
//! column when the pane is wide enough, else under the header.

use rune::{El, Icon, Span, Tx, col, el, icon, memo, rich, row, text};

use super::fit::prose;
use super::sheet::{keyed_title, shows_cost};
use crate::api::{DisplayState, Lead};
use crate::app::State;
use crate::model;
use crate::reading::Reading;
use crate::theme::{self, Palette, sans};

/// `lead`'s page: its header, its card (the read-only one when it's `closed`) and its timeline,
/// with Touched in a column `beside` them, else between the header and the card.
pub fn page(s: &State, lead: &Lead, closed: bool, beside: bool, p: &Palette) -> El {
    let card = if closed { super::lead::closed(s, lead, p) } else { super::lead::view(s, lead, p) };
    layout(s, lead, header(s, lead, "focus", p), card, beside, p)
}

/// `lead`'s page around `card`, its question's: the header over it, keyed `lead-…` so the card
/// keeps its own `focus-…` keys, then, while the lead works on past its question, its running
/// cards (specialists, trace, steer box), then the timeline, and Touched as on its page.
pub fn around(s: &State, lead: &Lead, card: El, beside: bool, p: &Palette) -> El {
    let live = matches!(lead.display_state, DisplayState::Working | DisplayState::Waiting | DisplayState::Idle | DisplayState::Interrupted);
    let card = if live { col().key("lead-cards").w_full().child(card).child(super::lead::view(s, lead, p).mt(24.0)) } else { card };
    layout(s, lead, header(s, lead, "lead", p), card, beside, p)
}

fn layout(s: &State, lead: &Lead, header: El, card: El, beside: bool, p: &Palette) -> El {
    let touched = super::touched::touched(s, lead, p);
    let timeline = super::timeline::timeline(s, lead, p);
    if !beside {
        return col().key("lead-page").w_full().child(header).children(touched).child(card).children(timeline);
    }
    let main = col().key("lead-main").grow(1.0).min_w(0.0).child(header).child(card).children(timeline);
    let side = col().key("lead-side").w(theme::SIDE_WIDTH).shrink_by(0.0).children(touched);
    row().key("lead-page").w_full().items_start().gap(theme::SIDE_GAP).child(main).child(side)
}

/// The glyph and word for `lead`'s state; a done lead's says whether its report names something
/// to review, as its card did.
fn state_word(s: &State, lead: &Lead) -> (&'static Icon, &'static str) {
    match lead.display_state {
        DisplayState::Working | DisplayState::Unknown => (&theme::DOT, "Working"),
        DisplayState::Waiting => (&theme::CLOCK, "Waiting"),
        DisplayState::Idle => (&theme::DASH, "Idle"),
        DisplayState::Interrupted => (&theme::STOP, "Stopped"),
        DisplayState::Error => (&theme::X_CIRCLE, "Error"),
        DisplayState::Closed if lead.closed_by == "chief" => (&theme::DONE, "Closed by the chief"),
        DisplayState::Closed => (&theme::DONE, "Closed"),
        DisplayState::Done => {
            let reading = Reading::of(lead.result.trim(), &s.linking().home_dir);
            let named = reading.named || !reading.items.is_empty() || !lead.changes.is_empty();
            (&theme::DONE, if named { "Ready to review" } else { "Done" })
        }
    }
}

/// "1 run", "3 runs".
fn runs_words(runs: usize) -> String {
    if runs == 1 { "1 run".to_string() } else { format!("{runs} runs") }
}

/// The page's header: the state's glyph and word, the handle, how many runs once the timeline
/// has been read, and the cost on the right; the label; then what Brodie asked, whole, which
/// slides the chief in at the message that holds it, or the brief when the host doesn't say. Its
/// parts are keyed `<prefix>-kind`, `-handle`, `-runs`, `-title` and `-asked`.
fn header(s: &State, lead: &Lead, prefix: &'static str, p: &Palette) -> El {
    let runs = s.timeline.as_ref().filter(|t| t.lead == lead.session_id && t.loaded && !t.runs.is_empty()).map(|t| t.runs.len());
    let asked = model::asked_full(lead);
    let line = asked.clone().unwrap_or_else(|| s.asked_or_brief_line(lead));
    let deps = (
        (lead.session_id.clone(), prefix),
        lead.display_state.as_str(),
        lead.closed_by.clone(),
        lead.result.clone(),
        lead.changes.is_empty(),
        s.linking().version,
        model::label(lead),
        model::lead_handle(lead),
        format!("{:.2}", lead.cost),
        runs,
        line.clone(),
        asked.is_some(),
    );
    memo("lead-header", deps, || {
        let (glyph, word) = state_word(s, lead);
        let handle = model::lead_handle(lead);
        let mut kind = row()
            .key(format!("{prefix}-kind"))
            .w_full()
            .items_center()
            .gap(6.0)
            .pb(20.0)
            .child(icon(glyph, 16.0).color(p.ink2))
            .child(text(word).font(sans(13.0, 600.0)).color(p.ink2));
        let dotted = |words: String, key: &str| {
            rich(format!("· {words}"), vec![Span::new(0, "·".len()).color(p.ink4)])
                .key(key.to_string())
                .selectable(true)
                .font(sans(13.0, 500.0))
                .color(p.ink3)
                .truncate()
        };
        if !handle.is_empty() {
            kind = kind.child(dotted(handle, &format!("{prefix}-handle")));
        }
        if let Some(runs) = runs {
            kind = kind.child(dotted(runs_words(runs), &format!("{prefix}-runs")));
        }
        if shows_cost(lead.cost) {
            let cost = format!("${:.2}", lead.cost);
            kind = kind
                .child(el().grow(1.0))
                .child(rich(cost.clone(), vec![Span::new(1, cost.len()).color(p.ink).bold()]).font(sans(13.0, 400.0)).color(p.ink3));
        }
        let title = keyed_title(model::label(lead), format!("{prefix}-title"), p);
        let mut out = col().key("lead-header").w_full().child(kind).child(title);
        if line.is_empty() {
            return out;
        }
        let words = text(line.clone()).key(format!("{prefix}-asked")).font(sans(13.0, 400.0)).color(p.ink3);
        out = out.child(if asked.is_some() {
            let id = lead.session_id.clone();
            prose(words.group_color(p.ink2))
                .label(format!("{line}. Show it in the chief's conversation"))
                .help("Show this in the chief's conversation")
                .hover_group()
                .focusable(true)
                .press_on_return()
                .pb(8.0)
                .on_press(super::guard(move |s: &mut State, tx: &mut Tx| s.show_asked(&id, tx)))
        } else {
            prose(words.selectable(true)).pb(8.0)
        });
        out
    })
}

#[cfg(test)]
mod tests {
    use rune::{App, Env, Tx};
    use serde_json::json;

    use crate::app::{State, spec};
    use crate::focus::DWELL;
    use crate::model::{Target, Update};

    fn runtime(target: Target) -> rune::Runtime<State> {
        runtime_at((1440.0, 900.0), target)
    }

    fn runtime_at(size: (f32, f32), target: Target) -> rune::Runtime<State> {
        let mut rt = crate::app::hooks(App::new(spec())).headless_runtime(size, Env::new(true, 2.0));
        rt.window_focus(true);
        rt.state.select(Some(target));
        rt.frame(0.0);
        rt
    }

    fn scene(name: &str) -> rune::Runtime<State> {
        let mut rt = crate::app::hooks(App::new(spec())).headless_runtime((1440.0, 900.0), Env::new(true, 2.0));
        let (_, setup) = spec().scenes.iter().find(|(scene, _)| *scene == name).copied().expect("the scene");
        rt.update(move |s: &mut State, _: &mut Tx| setup(s));
        rt.window_focus(true);
        rt.frame(0.0);
        rt
    }

    /// The texts inside the element keyed `key`, in order.
    fn texts_in(rt: &rune::Runtime<State>, key: &str) -> Vec<String> {
        let elements = rt.elements();
        let Some(path) = elements.iter().find(|e| e.key.as_deref() == Some(key)).map(|e| e.path.clone()) else { return Vec::new() };
        elements.into_iter().filter(|e| e.path.starts_with(&path)).filter_map(|e| e.text).collect()
    }

    fn count(rt: &rune::Runtime<State>, key: &str) -> usize {
        rt.elements().into_iter().filter(|e| e.key.as_deref() == Some(key)).count()
    }

    fn put_lead(rt: &mut rune::Runtime<State>, lead: serde_json::Value) {
        let key = format!("lead:{}", lead["session_id"].as_str().unwrap());
        let event = crate::api::Event { kind: "lead.changed".into(), key, data: lead, ..Default::default() };
        let (updates, inbox) = std::sync::mpsc::channel();
        rt.state.inbox = Some(inbox);
        updates.send(Update::Stream("chief".into(), crate::wire::StreamMsg::Event(event))).unwrap();
        rt.frame(1.0 / 60.0);
        rt.frame(1.0 / 60.0);
    }

    #[test]
    fn every_leads_header_names_its_state_handle_label_cost_and_asked() {
        let lint = "You asked: Add a lint rule so every deploy gate names an owner, as a warning until January";
        let decay = "You asked: Get tidepool's tides current before the ferry milestone via @tidepool-sync";
        for (target, want) in [
            (Target::Lead("lead-gate".into()), vec!["Working", "· @gate-owners", "$0.38", "Map deploy-gate owners from CODEOWNERS"]),
            (Target::Lead("lead-docs".into()), vec!["Idle", "· @serve-docs", "Document the serve contract's v1 writes"]),
            (Target::Lead("lead-prune".into()), vec!["Stopped", "· @wtp-prune-dry", "wtp prune: list what would be removed"]),
            (
                Target::Lead("lead-lint".into()),
                vec!["Ready to review", "· @tally-lint", "$2.41", "Add lint rules for deploy-gate owners", lint],
            ),
            (Target::Lead("lead-decay".into()), vec!["Error", "· @tide-decay", "$0.87", "Apply the daily tide decay", decay]),
            (
                Target::Closed("lead-tidepool".into()),
                vec!["Closed by the chief", "· @tidepool-sync", "$2.01", "Fix tidepool sync dropping repos on slow fetches"],
            ),
        ] {
            let rt = runtime(target.clone());
            let header = texts_in(&rt, "lead-header");
            for want in want {
                assert!(header.iter().any(|t| t == want), "{target:?}: missing {want}: {header:?}");
            }
        }
        let mut rt = scene("kinds");
        rt.update(|s: &mut State, _: &mut Tx| s.select(Some(Target::Lead("lead-tidepool".into()))));
        rt.frame(1.0 / 60.0);
        let header = texts_in(&rt, "lead-header");
        for want in ["Waiting", "· @tidepool-charts", "Land the tidepool charts for tomorrow's milestone"] {
            assert!(header.iter().any(|t| t == want), "waiting: missing {want}: {header:?}");
        }
    }

    #[test]
    fn the_cards_under_the_header_dont_repeat_it() {
        for target in [
            Target::Lead("lead-gate".into()),
            Target::Lead("lead-prune".into()),
            Target::Lead("lead-lint".into()),
            Target::Lead("lead-decay".into()),
            Target::Closed("lead-tidepool".into()),
        ] {
            let rt = runtime(target.clone());
            for key in ["focus-kind", "focus-handle", "focus-title", "focus-asked"] {
                assert!(count(&rt, key) <= 1, "{target:?}: {key} shows {} times", count(&rt, key));
            }
            assert!(count(&rt, "focus-title") == 1, "{target:?}: one title");
            let all: Vec<String> = rt.elements().into_iter().filter_map(|e| e.text).collect();
            assert!(!all.iter().any(|t| t.starts_with("Cost $")), "{target:?}: the cost is in the header: {all:?}");
        }
    }

    #[test]
    fn the_header_counts_the_runs_once_the_timeline_is_read() {
        let mut rt = runtime(Target::Lead("lead-lint".into()));
        assert!(!texts_in(&rt, "lead-header").iter().any(|t| t.ends_with(" runs") || t.ends_with(" run")), "none before the read");
        rt.update(|s: &mut State, _: &mut Tx| s.timeline = Some(crate::fixture::lint_timeline()));
        rt.frame(1.0 / 60.0);
        let runs = crate::fixture::lint_timeline().runs.len();
        assert_eq!(runs, 2);
        assert!(texts_in(&rt, "lead-header").iter().any(|t| t == "· 2 runs"), "{:?}", texts_in(&rt, "lead-header"));
    }

    #[test]
    fn the_header_shows_the_whole_asked() {
        let long = "Add a lint rule so every deploy gate names an owner. ".repeat(8);
        let mut rt = runtime(Target::Lead("lead-lint".into()));
        put_lead(
            &mut rt,
            json!({"session_id": "lead-lint", "chief_session_id": "chief-topics", "handle": "tally-lint", "display_state": "done",
                "asked": {"kind": "prompt", "text": format!("{long}\nAnd a second line."), "via": "tidepool-sync"}}),
        );
        let asked = texts_in(&rt, "focus-asked");
        assert_eq!(asked, [format!("You asked: {long}\nAnd a second line. via @tidepool-sync")]);
        put_lead(
            &mut rt,
            json!({"session_id": "lead-lint", "chief_session_id": "chief-topics", "handle": "tally-lint", "display_state": "done",
                "asked": {"kind": "answer", "question": long.clone(), "text": "Yes"}}),
        );
        assert_eq!(texts_in(&rt, "focus-asked"), [format!("You answered '{}': Yes", long.trim())]);
    }

    #[test]
    fn pressing_the_asked_opens_the_chief_at_the_message_it_names() {
        let mut rt = runtime(Target::Lead("lead-lint".into()));
        put_lead(
            &mut rt,
            json!({"session_id": "lead-lint", "chief_session_id": "chief-topics", "handle": "tally-lint", "display_state": "done",
                "asked": {"kind": "prompt", "text": "Which of today's leads can wait until after lunch?", "chief_message_id": "c1"}}),
        );
        rt.frame(DWELL);
        rt.click("focus-asked");
        rt.frame(1.0 / 60.0);
        rt.frame(1.0 / 60.0);
        assert!(rt.state.chief_open, "the chief slides in");
        let rect = |key: &str| rt.elements().into_iter().find(|e| e.key.as_deref() == Some(key)).map(|e| e.rect).expect(key);
        let (line, view) = (rect("chief-line-c1"), rect("chief-msgs"));
        assert!(line[1] >= view[1] - 0.5 && line[1] < view[1] + view[3], "c1 {line:?} is in view in {view:?}");
    }

    #[test]
    fn pressing_an_asked_whose_message_isnt_held_still_opens_the_chief() {
        let mut rt = runtime(Target::Lead("lead-lint".into()));
        rt.click("focus-asked");
        rt.frame(1.0 / 60.0);
        assert!(rt.state.chief_open);
    }

    fn rect(rt: &rune::Runtime<State>, key: &str) -> [f32; 4] {
        rt.elements().into_iter().find(|e| e.key.as_deref() == Some(key)).map(|e| e.rect).unwrap_or_else(|| panic!("no {key}"))
    }

    fn zoomed(size: (f32, f32), zoom: f32, target: Target) -> rune::Runtime<State> {
        let mut rt = crate::app::hooks(App::new(spec())).headless_runtime(size, Env::new(true, 2.0));
        rt.window_focus(true);
        rt.update(move |s: &mut State, _: &mut Tx| {
            s.select(Some(target.clone()));
            s.sizes.zoom = zoom;
        });
        rt.frame(0.0);
        rt.frame(1.0 / 60.0);
        rt
    }

    #[test]
    fn a_wide_pane_puts_touched_in_a_column_beside_the_cards_and_timeline() {
        let rt = zoomed((1440.0, 900.0), 1.0, Target::Closed("lead-tidepool".into()));
        let (main, side, pane) = (rect(&rt, "lead-main"), rect(&rt, "lead-side"), rect(&rt, "focus"));
        assert!(pane[2] >= crate::theme::SIDE_COLUMN_PANE, "the pane is {} wide", pane[2]);
        assert!(side[0] >= main[0] + main[2], "Touched {side:?} sits right of {main:?}");
        assert!((side[1] - main[1]).abs() < 0.5, "and starts level with the header");
        let touched = rect(&rt, "touched-lead-tidepool");
        assert!(touched[0] >= side[0] - 0.5 && touched[0] + touched[2] <= side[0] + side[2] + 0.5, "{touched:?} in {side:?}");
        let card = rect(&rt, "focus-closed");
        assert!(card[0] + card[2] <= main[0] + main[2] + 0.5, "the card stays in the main column");
    }

    #[test]
    fn a_narrow_pane_puts_touched_under_the_header() {
        let rt = zoomed((1440.0, 900.0), 1.5, Target::Closed("lead-tidepool".into()));
        assert!(rt.find("lead-side").is_none(), "no side column");
        let (header, touched, card) = (rect(&rt, "lead-header"), rect(&rt, "touched-lead-tidepool"), rect(&rt, "focus-closed"));
        assert!(touched[1] >= header[1] + header[3] - 0.5, "Touched {touched:?} under the header {header:?}");
        assert!(card[1] >= touched[1] + touched[3] - 0.5, "and over the card {card:?}");
    }

    #[test]
    fn beside_touched_the_docks_buttons_end_where_the_cards_do() {
        for width in [1280.0, 1600.0, 2300.0] {
            let rt = zoomed((width, 900.0), 1.0, Target::Lead("lead-lint".into()));
            assert!(rt.find("lead-side").is_some(), "{width}: a side column");
            let (card, close) = (rect(&rt, "focus-lead"), rect(&rt, "dock-close"));
            assert!((close[0] + close[2] - (card[0] + card[2])).abs() < 0.5, "{width}: {close:?} ends where {card:?} does");
            assert!(card[2] <= crate::theme::SHEET_MEASURE + 0.5, "{width}: the cards keep their measure at most");
        }
    }

    /// Presses the element keyed `key` and lets the selection settle.
    fn press(rt: &mut rune::Runtime<State>, key: &str) {
        assert!(rt.find(key).is_some(), "no {key}");
        rt.click(key);
        rt.frame(1.0 / 60.0);
        rt.frame(1.0 / 60.0);
    }

    fn opens_the_page_of(rt: &mut rune::Runtime<State>, key: &str, lead: &str) {
        press(rt, key);
        assert_eq!(rt.state.selected, Some(Target::Lead(lead.into())), "{key} opens {lead}");
        rt.frame(1.0);
        assert_eq!(rt.state.selected, Some(Target::Lead(lead.into())), "{key}: the page stays");
        assert!(rt.find("lead-header").is_some(), "{key}: {lead}'s page shows");
    }

    #[test]
    fn a_link_to_an_asking_lead_opens_its_question_which_is_its_page() {
        let mut rt = runtime(Target::Lead("lead-lint".into()));
        rt.update(|s: &mut State, _: &mut Tx| s.open_lead("lead-retry"));
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.selected, Some(Target::Question(41)));
        for key in ["lead-header", "focus-question", "dock-accept"] {
            assert!(rt.find(key).is_some(), "no {key}");
        }
    }

    #[test]
    fn a_leads_question_shows_its_page_around_the_card_and_its_dock() {
        let mut rt = runtime(Target::Question(41));
        rt.update(|s: &mut State, _: &mut Tx| s.timeline = Some(crate::fixture::timeline_of("lead-retry")));
        rt.frame(1.0 / 60.0);
        let (header, card, timeline) = (rect(&rt, "lead-header"), rect(&rt, "focus-question"), rect(&rt, "timeline-lead-retry"));
        assert!(card[1] >= header[1] + header[3] - 0.5, "the card {card:?} under the header {header:?}");
        assert!(timeline[1] >= card[1] + card[3] - 0.5, "the timeline {timeline:?} under the card {card:?}");
        assert!(rt.find("lead-side").is_some(), "Touched's column beside them");
        assert!(rt.find("dock-accept").is_some(), "the answer dock stays");
        assert_eq!(texts_in(&rt, "lead-header")[..2], ["Working".to_string(), "· @pipeline-retry".to_string()]);
    }

    #[test]
    fn a_leads_question_card_leaves_the_label_and_asked_to_the_header() {
        let rt = runtime(Target::Question(41));
        assert_eq!(texts_in(&rt, "lead-title"), ["Stop flaky e2e tests blocking the deploy gate"]);
        assert_eq!(texts_in(&rt, "lead-asked"), ["You answered 'Make the deploy gate retry flaky e2e runs?': Yes, but keep it bounded"]);
        assert!(rt.find("focus-subtitle").is_none(), "the card repeats the label");
        assert!(rt.find("focus-asked").is_none(), "the card repeats the asked line");
        for key in ["focus-kind", "focus-title", "focus-message", "dock-accept"] {
            assert!(rt.find(key).is_some(), "no {key}");
        }
    }

    #[test]
    fn a_leads_question_reads_its_timeline_and_what_it_touched() {
        let mut rt = runtime(Target::Question(41));
        rt.state.timeline = None;
        rt.state.touched.clear();
        rt.frame(DWELL + 0.05);
        let reads: Vec<(String, serde_json::Value)> =
            rt.state.actions.reads().iter().map(|c| (c.method.clone(), c.params.clone())).collect();
        assert!(reads.contains(&("message.list".into(), json!({"session_id": "lead-retry"}))), "its stream, then its timeline: {reads:?}");
        assert!(reads.contains(&("lead.artifacts".into(), json!({"session_id": "lead-retry"}))), "{reads:?}");
    }

    #[test]
    fn a_working_leads_question_page_follows_its_stream_and_reads_its_timeline_from_it() {
        let mut rt = runtime(Target::Question(41));
        rt.state.timeline = None;
        rt.state.followed = Default::default();
        rt.frame(DWELL + 0.05);
        let reads = |rt: &rune::Runtime<State>, method: &str| -> Vec<serde_json::Value> {
            rt.state.actions.reads().iter().filter(|c| c.method == method).map(|c| c.params.clone()).collect()
        };
        assert_eq!(reads(&rt, "message.list"), [json!({"session_id": "lead-retry"})]);
        assert!(reads(&rt, "message.branch_path").is_empty(), "the window waits for the stream");
        let (updates, inbox) = std::sync::mpsc::channel();
        rt.state.inbox = Some(inbox);
        updates.send(Update::Messages { lead: "lead-retry".into(), seq: Some("e1.40".into()), messages: Some(Vec::new()) }).unwrap();
        rt.frame(1.0 / 60.0);
        rt.frame(1.0 / 60.0);
        let crate::live::Sessions::Capture { opened, .. } = &rt.state.sessions else { unreachable!() };
        assert!(opened.contains(&"session:lead-retry".to_string()), "{opened:?}");
        assert_eq!(reads(&rt, "message.branch_path"), [json!({"session_id": "lead-retry", "limit": 200})]);
        assert!(rt.state.timeline.as_ref().is_some_and(|t| t.followed), "read as followed, so a done lead reads again");
    }

    #[test]
    fn a_working_leads_question_page_shows_its_running_cards_between_the_question_and_the_timeline() {
        let mut rt = runtime(Target::Question(41));
        rt.update(|s: &mut State, _: &mut Tx| s.timeline = Some(crate::fixture::timeline_of("lead-retry")));
        rt.frame(1.0 / 60.0);
        let (card, running, timeline) = (rect(&rt, "focus-question"), rect(&rt, "focus-lead"), rect(&rt, "timeline-lead-retry"));
        assert!(running[1] >= card[1] + card[3] - 0.5, "the running cards {running:?} under the question {card:?}");
        assert!(timeline[1] >= running[1] + running[3] - 0.5, "the timeline {timeline:?} under them {running:?}");
        assert!(rt.find("steerbox").is_some(), "the steer box");
    }

    #[test]
    fn a_steer_from_a_leads_question_page_goes_to_the_lead() {
        let mut rt = runtime(Target::Question(41));
        rt.update(|s: &mut State, tx: &mut Tx| {
            s.dock.steer = rune::TextEdit::new("Keep the retries to three");
            s.send_steer(tx);
        });
        rt.frame(5.1);
        rt.frame(1.0 / 60.0);
        let calls: Vec<(String, serde_json::Value)> =
            rt.state.actions.captured().iter().map(|c| (c.method.clone(), c.params.clone())).collect();
        assert_eq!(
            calls,
            [("lead.message".into(), json!({"session_id": "lead-retry", "text": "Keep the retries to three", "interrupt": false}))]
        );
    }

    #[test]
    fn a_chiefs_ask_has_no_lead_page() {
        let rt = scene("ask");
        assert!(matches!(rt.state.selected, Some(Target::Question(_))));
        assert!(rt.find("focus-ask").is_some());
        assert!(rt.find("lead-header").is_none());
    }

    #[test]
    fn a_permission_cards_handle_and_its_docks_who_open_the_leads_page() {
        let mut rt = runtime(Target::Permission("perm-1".into()));
        opens_the_page_of(&mut rt, "focus-handle", "lead-flaky");
        let mut rt = runtime(Target::Permission("perm-1".into()));
        opens_the_page_of(&mut rt, "dock-who", "lead-flaky");
    }

    #[test]
    fn a_permission_card_shows_what_brodie_asked() {
        let mut rt = runtime(Target::Permission("perm-1".into()));
        put_lead(
            &mut rt,
            json!({"session_id": "lead-flaky", "chief_session_id": "chief-topics", "handle": "ferry-flaky", "display_state": "working",
                "asked": {"kind": "prompt", "text": "Find the flaky ferry upload test"}}),
        );
        assert_eq!(texts_in(&rt, "focus-asked"), ["You asked: Find the flaky ferry upload test"]);
    }

    #[test]
    fn the_chiefs_handled_sheet_links_its_lead_and_shows_what_brodie_asked() {
        let mut rt = scene("handled");
        assert_eq!(rt.state.selected, Some(Target::Handled(33)));
        assert_eq!(
            texts_in(&rt, "focus-asked"),
            ["You asked: Add a lint rule so every deploy gate names an owner, as a warning until January"]
        );
        opens_the_page_of(&mut rt, "focus-subtitle", "lead-lint");
    }

    #[test]
    fn a_home_line_shows_what_brodie_asked_and_opens_the_leads_page() {
        let mut rt = crate::app::hooks(App::new(spec())).headless_runtime((1440.0, 900.0), Env::new(true, 2.0));
        rt.update(|s: &mut State, _: &mut Tx| {
            for lead in s.home.leads.iter_mut().filter(|lead| lead.session_id == "lead-tidepool") {
                lead.asked = serde_json::from_value(json!({"kind": "prompt", "text": "Fix tidepool's sync"})).unwrap();
            }
        });
        rt.window_focus(true);
        rt.frame(0.0);
        assert_eq!(texts_in(&rt, "home-lead-tidepool/asked"), ["You asked: Fix tidepool's sync"]);
        press(&mut rt, "home-lead-tidepool/handle");
        assert_eq!(rt.state.selected, Some(Target::Closed("lead-tidepool".into())));
        assert!(rt.find("lead-header").is_some());
    }

    #[test]
    fn a_lead_on_its_own_page_doesnt_link_to_itself() {
        let rt = runtime(Target::Lead("lead-lint".into()));
        let handle = rt.elements().into_iter().find(|e| e.key.as_deref() == Some("focus-handle")).expect("the handle");
        assert!(!handle.focusable, "not a link");
    }

    #[test]
    fn the_lead_page_scenes_show_a_header_touched_beside_the_cards_and_a_timeline() {
        for (name, lead) in [("lead-page-working", "lead-gate"), ("lead-page-done", "lead-lint"), ("lead-page-closed", "lead-tidepool")] {
            let mut rt = scene(name);
            rt.frame(1.0 / 60.0);
            for key in ["lead-header", "lead-side", "focus-runs", &format!("touched-{lead}"), &format!("timeline-{lead}"), "touched-file-0"]
            {
                assert!(rt.find(key).is_some(), "{name}: no {key}");
            }
        }
    }
}
