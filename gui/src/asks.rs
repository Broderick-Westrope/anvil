use std::collections::BTreeSet;

use rune::Tx;
use serde_json::json;

use crate::actions::{Ink, SendKind};
use crate::api::Question;
use crate::app::State;
use crate::model::{Group, Kind, Target};

const SEEN_AS: &str = "ask:";

pub fn seen_ask(name: &str) -> Option<i64> {
    name.strip_prefix(SEEN_AS)?.parse().ok()
}

/// Which of the chief's asks are seen, and which this window has met, so the read mark only
/// judges an ask when it first arrives. The live app keeps both in prefs.
#[derive(Clone, Debug, Default)]
pub struct AskMarks {
    seen: BTreeSet<i64>,
    met: BTreeSet<i64>,
}

impl AskMarks {
    /// The marks the live app saved.
    pub fn saved() -> AskMarks {
        AskMarks { seen: crate::unread::saved_asks_seen(), met: crate::unread::saved_asks_met() }
    }

    /// Whether ask `id` shows its dot: not seen, and not filed before the read mark
    /// (`read_past`) when it hasn't been met yet.
    fn unseen(&self, id: i64, read_past: bool) -> bool {
        let starts_seen = !self.met.contains(&id) && read_past;
        !starts_seen && !self.seen.contains(&id)
    }

    /// Meets each `(id, read_past)` ask on arrival, one filed before the read mark starting seen;
    /// true when any did.
    fn meet(&mut self, fresh: Vec<(i64, bool)>) -> bool {
        let mut seen = false;
        for (id, read_past) in fresh {
            self.met.insert(id);
            seen |= read_past && self.seen.insert(id);
        }
        seen
    }

    /// Sees ask `id` and forgets asks no longer `asked`; false when it was seen already.
    fn see(&mut self, id: i64, asked: impl Fn(&i64) -> bool) -> bool {
        if !self.seen.insert(id) {
            return false;
        }
        self.seen.retain(&asked);
        self.met.retain(&asked);
        true
    }

    fn save_seen(&self) {
        crate::unread::save_asks_seen(&self.seen);
    }

    fn save_met(&self) {
        crate::unread::save_asks_met(&self.met);
    }
}

impl State {
    pub fn ask(&self, target: &Target) -> Option<&Question> {
        match target {
            Target::Question(id) => self.model.question(*id).filter(|q| q.is_ask()),
            _ => None,
        }
    }

    pub fn selected_ask(&self) -> Option<i64> {
        let q = self.ask(self.selected.as_ref()?)?;
        (q.state == "open" || q.state == "proposed").then_some(q.question_id)
    }

    fn read_past(&self, q: &Question) -> bool {
        self.unread.mark.as_ref().is_some_and(|mark| mark.chief == q.chief_id && q.created_at <= mark.at)
    }

    pub fn ask_unseen(&self, q: &Question) -> bool {
        self.ask_marks.unseen(q.question_id, self.read_past(q))
    }

    /// An ask filed before the window's read mark starts seen; the mark judges it only on arrival,
    /// so reading later lines never clears the dot of an ask whose sheet hasn't shown.
    pub fn meet_asks(&mut self) {
        let fresh: Vec<(i64, bool)> = self
            .model
            .questions()
            .filter(|q| q.is_ask() && !self.ask_marks.met.contains(&q.question_id))
            .map(|q| (q.question_id, self.read_past(q)))
            .collect();
        if fresh.is_empty() {
            return;
        }
        let seen = self.ask_marks.meet(fresh);
        if self.data_dir.is_some() {
            self.ask_marks.save_met();
            if seen {
                self.ask_marks.save_seen();
            }
        }
    }

    pub fn mark_unseen_asks(&self, groups: &mut [Group]) {
        for item in groups.iter_mut().flat_map(|g| g.items.iter_mut()).filter(|item| item.kind == Kind::Ask) {
            item.unseen = self.ask(&item.target).is_some_and(|q| self.ask_unseen(q));
        }
    }

    pub(crate) fn ask_on_screen(&self, q: &Question) -> Vec<crate::home::Activity> {
        if self.ask_unseen(q) { vec![(format!("{SEEN_AS}{}", q.question_id), q.created_at)] } else { Vec::new() }
    }

    pub fn see_ask(&mut self, id: i64) {
        let model = &self.model;
        if !self.ask_marks.see(id, |id: &i64| model.question(*id).is_some_and(Question::is_ask)) {
            return;
        }
        if self.data_dir.is_some() {
            self.ask_marks.save_seen();
            self.ask_marks.save_met();
        }
    }

    pub fn dismiss_ask(&mut self, tx: &mut Tx) {
        let Some(id) = self.selected_ask() else { return };
        let parts = vec![
            ("Dismissed ".into(), Ink::Plain),
            (format!("q{id}"), Ink::Strong),
            (" · held 5s before the chief reads it".into(), Ink::Quiet),
        ];
        self.hold_send(Target::Question(id), "question.dismiss", json!({"id": id}), parts, true, SendKind::Answer, &[], tx);
    }
}

#[cfg(test)]
mod tests {
    use rune::{App, Env, Key, KeyEvent, Mods, Tx};
    use serde_json::json;

    use super::AskMarks;
    use crate::actions::{self, Call};
    use crate::app::{State, spec};
    use crate::fixture;
    use crate::model::{GroupKind, Target, Update};
    use crate::wire::StreamMsg;

    fn runtime(selected: Option<Target>) -> rune::Runtime<State> {
        let mut rt = crate::app::hooks(App::new(spec())).headless_runtime((1440.0, 900.0), Env::new(true, 2.0));
        rt.window_focus(true);
        rt.update(|s: &mut State, _: &mut Tx| {
            for ask in fixture::asks() {
                s.model.apply(Update::Stream("chief".into(), StreamMsg::Event(ask)));
            }
            s.select(selected);
        });
        rt.frame(0.0);
        rt
    }

    fn texts(rt: &rune::Runtime<State>) -> Vec<String> {
        rt.elements().into_iter().filter_map(|e| e.text).collect()
    }

    fn press(rt: &mut rune::Runtime<State>, key: Key, mods: Mods) {
        rt.key(KeyEvent { key, mods });
        rt.frame(1.0 / 60.0);
    }

    fn typed(rt: &mut rune::Runtime<State>, keys: &str) {
        press(rt, Key::Text(keys.into()), Mods::default());
    }

    fn hold_ends(rt: &mut rune::Runtime<State>) {
        rt.frame(actions::HOLD + 0.1);
        rt.frame(1.0 / 60.0);
    }

    fn calls(rt: &rune::Runtime<State>) -> Vec<Call> {
        rt.state.actions.captured().to_vec()
    }

    fn chief_call(method: &str, params: serde_json::Value) -> Call {
        Call { socket: "/tmp/anvil-fixture/chief.sock".into(), method: method.into(), params }
    }

    fn resolve(rt: &mut rune::Runtime<State>, id: i64, state: &str) {
        let event = crate::api::Event {
            kind: "lead_question.changed".into(),
            key: format!("question:{id}"),
            data: json!({"question_id": id, "lead_id": "chief-topics", "chief_id": "chief-topics", "state": state,
                "body": "Point ferry at v0.1.1?", "created_at": fixture::NOW, "updated_at": i64::MAX}),
            ..Default::default()
        };
        let (updates, inbox) = std::sync::mpsc::channel();
        rt.state.inbox = Some(inbox);
        updates.send(Update::Stream("chief".into(), StreamMsg::Event(event))).unwrap();
        rt.frame(1.0 / 60.0);
    }

    fn needs(s: &State) -> Vec<Target> {
        s.groups().into_iter().filter(|g| g.kind == GroupKind::NeedsYou).flat_map(|g| g.items).map(|i| i.target).collect()
    }

    #[test]
    fn seeing_an_ask_forgets_asks_no_longer_asked() {
        let mut marks = AskMarks::default();
        marks.meet(vec![(1, false), (2, true), (3, false)]);
        assert!(marks.see(1, |id| *id != 2));
        assert_eq!((marks.seen.iter().collect::<Vec<_>>(), marks.met.iter().collect::<Vec<_>>()), (vec![&1], vec![&1, &3]));
    }

    #[test]
    fn seeing_an_ask_seen_already_changes_nothing() {
        let mut marks = AskMarks::default();
        assert!(marks.see(1, |_| true));
        assert!(!marks.see(1, |_| true));
    }

    #[test]
    fn meeting_an_ask_sees_it_only_when_filed_before_the_read_mark() {
        let mut marks = AskMarks::default();
        assert!(!marks.meet(vec![(1, false)]));
        assert!(marks.unseen(1, true), "met unread, the mark no longer judges it");
        assert!(marks.meet(vec![(2, true)]));
        assert_eq!(marks.seen.iter().collect::<Vec<_>>(), [&2]);
        assert!(!marks.meet(vec![(2, true)]), "seen already");
    }

    #[test]
    fn an_ask_row_reads_chief_and_its_q_id_and_opens_the_ask_sheet() {
        let mut rt = runtime(None);
        assert!(rt.find("row-question-61").is_some() && rt.find("row-question-62").is_some());
        let shown = texts(&rt);
        assert!(shown.iter().any(|t| t == "chief") && shown.iter().any(|t| t == "· q61"), "{shown:?}");
        assert!(shown.iter().any(|t| t == "Point ferry at v0.1.1?"));
        assert!(rt.find("row-question-61/new").is_some(), "unseen until its sheet has shown");

        rt.click("row-question-61");
        rt.frame(1.0 / 60.0);
        assert!(rt.find("focus-ask").is_some());
        let shown = texts(&rt);
        for want in ["Chief asks", "Point ferry at v0.1.1?", "Yes, v0.1.1 from the workflow", "Your answer goes to the chief"] {
            assert!(shown.iter().any(|t| t == want), "missing {want}: {shown:?}");
        }
        for key in ["dock-dismiss", "dock-own", "dock-accept"] {
            assert!(rt.find(key).is_some(), "{key}");
        }
        assert!(rt.find("dock-edit").is_none(), "the ask dock is Dismiss, Write my own and Accept");

        rt.click("row-question-41");
        rt.frame(1.0 / 60.0);
        assert!(rt.find("dock-dismiss").is_none(), "Dismiss is only on the chief's asks");
    }

    #[test]
    fn accept_holds_the_answer_then_sends_it_to_the_chiefs_host() {
        let mut rt = runtime(Some(Target::Question(61)));
        typed(&mut rt, "y");
        let toast = rt.state.actions.held_toast().expect("held").text();
        assert!(toast.contains("the chief") && toast.contains("before the chief reads it"), "{toast}");
        assert!(!needs(&rt.state).contains(&Target::Question(61)), "the row leaves while held");
        assert!(calls(&rt).is_empty());
        hold_ends(&mut rt);
        assert_eq!(calls(&rt), [chief_call("question.answer", json!({"id": 61, "text": "Yes, v0.1.1 from the workflow"}))]);
    }

    #[test]
    fn without_a_proposal_the_dock_holds_the_reply_field_and_x_dismisses() {
        let mut rt = runtime(Some(Target::Question(62)));
        assert!(rt.find("proposal").is_none(), "no proposal card");
        assert!(rt.find("dock-dismiss").is_some() && rt.find("dock-send").is_some());
        let field = rt.elements().into_iter().find(|e| e.key.as_deref() == Some("answer-field")).expect("reply field").rect;
        let dock = rt.elements().into_iter().find(|e| e.key.as_deref() == Some("dock")).expect("dock").rect;
        assert!(field[1] >= dock[1], "the reply field sits in the dock");
        rt.state.dock.answer = rune::TextEdit::new("Not yet, after the release.");
        press(&mut rt, Key::Enter, Mods { cmd: true, ..Mods::default() });
        hold_ends(&mut rt);
        assert_eq!(calls(&rt), [chief_call("question.answer", json!({"id": 62, "text": "Not yet, after the release."}))]);

        rt.state.select(Some(Target::Question(61)));
        rt.frame(1.0 / 60.0);
        typed(&mut rt, "x");
        assert!(rt.state.actions.held_toast().expect("held").text().contains("before the chief reads it"));
        assert!(!needs(&rt.state).contains(&Target::Question(61)));
        hold_ends(&mut rt);
        assert_eq!(calls(&rt)[1], chief_call("question.dismiss", json!({"id": 61})));
    }

    #[test]
    fn the_reply_field_is_a_markdown_field_and_sends_every_line() {
        let mut rt = runtime(Some(Target::Question(62)));
        rt.click("answer-field");
        rt.frame(1.0 / 60.0);
        typed(&mut rt, "- not yet");
        press(&mut rt, Key::Enter, Mods::default());
        typed(&mut rt, "after the release");
        assert_eq!(rt.state.dock.answer.text, "- not yet\n- after the release");
        press(&mut rt, Key::Enter, Mods { cmd: true, ..Mods::default() });
        hold_ends(&mut rt);
        assert_eq!(calls(&rt), [chief_call("question.answer", json!({"id": 62, "text": "- not yet\n- after the release"}))]);
    }

    #[test]
    fn x_on_a_lead_question_dismisses_nothing() {
        let mut rt = runtime(Some(Target::Question(41)));
        typed(&mut rt, "x");
        assert!(rt.state.actions.pending().is_empty());
    }

    #[test]
    fn an_answer_still_goes_when_the_chief_resolved_the_ask_during_the_hold_but_a_dismissal_doesnt() {
        let mut rt = runtime(Some(Target::Question(61)));
        typed(&mut rt, "y");
        resolve(&mut rt, 61, "answered");
        hold_ends(&mut rt);
        assert_eq!(calls(&rt).len(), 1, "his text still reaches the chief as a turn");

        let mut rt = runtime(Some(Target::Question(61)));
        typed(&mut rt, "x");
        resolve(&mut rt, 61, "answered");
        hold_ends(&mut rt);
        assert!(calls(&rt).is_empty(), "nothing left to dismiss");

        let mut rt = runtime(Some(Target::Question(61)));
        typed(&mut rt, "y");
        rt.state.model.forget_question(61);
        hold_ends(&mut rt);
        assert_eq!(calls(&rt).len(), 1, "a snapshot that left the resolved ask out still lets his answer go");
    }

    #[test]
    fn an_ask_stays_out_of_needs_you_while_its_answer_waits_in_the_chiefs_queue() {
        let mut rt = runtime(None);
        let prompt = "About @chief (answer to ask q61): Point ferry at v0.1.1?\n\nYes, v0.1.1 from the workflow".to_string();
        rt.update(|s: &mut State, _: &mut Tx| {
            let mut chat = crate::chat::Chat::new("chief-topics");
            chat.apply(crate::chat::ChiefNews::Queue(vec![prompt]));
            s.chief_pane.chat = Some(chat);
        });
        rt.frame(1.0 / 60.0);
        assert!(rt.state.actions.hidden().is_empty(), "no send of this window's hides it");
        assert!(!needs(&rt.state).contains(&Target::Question(61)), "queued behind the chief's turn");
        assert!(rt.find("row-question-61").is_none() && rt.find("row-question-62").is_some());

        rt.update(|s: &mut State, _: &mut Tx| {
            s.chief_pane.chat.as_mut().unwrap().apply(crate::chat::ChiefNews::Queue(vec![]));
        });
        rt.frame(1.0 / 60.0);
        assert!(rt.find("row-question-61").is_some(), "the turn took it and the ask is still open");
    }

    #[test]
    fn an_asks_dot_clears_once_its_sheet_has_shown() {
        let mut rt = runtime(Some(Target::Question(61)));
        for _ in 0..6 {
            rt.frame(0.25);
        }
        assert!(rt.state.ask_marks.seen.contains(&61));
        rt.state.select(None);
        rt.frame(1.0 / 60.0);
        assert!(rt.find("row-question-61/new").is_none(), "seen");
        assert!(rt.find("row-question-62/new").is_some(), "the other still unseen");
        assert!(rt.state.actions.reads().iter().all(|c| c.method != "lead.mark_viewed"), "an ask has no lead to mark");
    }

    #[test]
    fn the_read_mark_judges_an_ask_only_when_it_arrives() {
        let mut s = State::fixture();
        let mark = s.unread.mark.clone().expect("fixture mark");
        let arrive = |s: &mut State, id: i64, created_at: i64| {
            let mut ask = fixture::asks().into_iter().find(|e| e.key == format!("question:{}", id.min(62))).unwrap();
            ask.key = format!("question:{id}");
            ask.data["question_id"] = json!(id);
            ask.data["created_at"] = json!(created_at);
            s.model.apply(Update::Stream("chief".into(), StreamMsg::Event(ask)));
            s.meet_asks();
        };
        arrive(&mut s, 61, mark.at - 1);
        arrive(&mut s, 62, mark.at + 1);
        assert!(!s.ask_unseen(s.model.question(61).unwrap()), "filed before the conversation's read mark");
        assert!(s.ask_unseen(s.model.question(62).unwrap()));

        s.unread.mark = Some(crate::unread::Mark { at: mark.at + 10, ..mark.clone() });
        s.meet_asks();
        assert!(s.ask_unseen(s.model.question(62).unwrap()), "reading later lines leaves an unopened ask's dot");
        arrive(&mut s, 63, mark.at + 5);
        assert!(!s.ask_unseen(s.model.question(63).unwrap()), "an ask arriving behind the moved mark starts seen");
    }

    #[test]
    fn c_on_an_ask_quotes_it_as_the_queues_answer_does() {
        let mut rt = runtime(Some(Target::Question(61)));
        typed(&mut rt, "c");
        assert_eq!(rt.state.attach.as_ref().map(|a| a.quote()).as_deref(), Some("@chief (ask q61): Point ferry at v0.1.1?"));
    }

    #[test]
    fn a_fresh_ask_notifies_while_brodie_is_away() {
        let mut rt = runtime(None);
        rt.window_focus(false);
        rt.frame(1.0);
        let ask = |id: i64, minutes: i64| crate::api::Event {
            kind: "lead_question.changed".into(),
            key: format!("question:{id}"),
            data: json!({"question_id": id, "lead_id": "chief-topics", "chief_id": "chief-topics", "state": "open",
                "body": format!("Ask {id}?"), "created_at": fixture::NOW - minutes * 60_000, "updated_at": fixture::NOW}),
            ..Default::default()
        };
        let (updates, inbox) = std::sync::mpsc::channel();
        rt.state.inbox = Some(inbox);
        updates.send(Update::Stream("chief".into(), StreamMsg::Event(ask(70, 4)))).unwrap();
        rt.frame(1.0 / 60.0);
        let posted = rt.state.notifier.posted();
        assert_eq!(posted.len(), 1, "{posted:?}");
        assert_eq!((posted[0].title.as_str(), posted[0].body.as_str()), ("The chief asks", "Ask 70?"));
    }
}
