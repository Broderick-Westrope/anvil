//! What a lead's dock and keys do: steer it, stop it, retry or resume it, send a done lead
//! feedback, or close it. Each is a held send like an answer; those that move the lead on (a
//! retry, feedback, a close) leave the queue meanwhile, the rest stay on the lead. Each names the
//! lead states it assumes, and is dropped when the lead has moved on by the time it is due.

use rune::Tx;
use serde_json::json;

use crate::actions::{Ink, SendKind};
use crate::api::{DisplayState, Lead};
use crate::app::{Mode, State};
use crate::model::Target;

/// How a toast names a send that waits: `· held 5s before the lead reads it`.
const HELD: &str = " · held 5s before the lead reads it";

/// `x` on a failed lead closes it (`lead.close`) rather than stopping it, pending the chief's
/// confirmation; flip this to go back to Stop.
pub const CLOSE_FAILED: bool = true;

/// The lead states a steer reaches: failed, working, waiting or idle.
pub const STEERABLE: &[DisplayState] = &[DisplayState::Error, DisplayState::Working, DisplayState::Waiting, DisplayState::Idle];

impl State {
    pub fn selected_lead(&self) -> Option<&Lead> {
        match &self.selected {
            Some(Target::Lead(id)) => self.model.lead(id),
            _ => None,
        }
    }

    fn lead_in(&self, states: &[DisplayState]) -> Option<(String, String)> {
        let lead = self.selected_lead().filter(|lead| states.contains(&lead.display_state))?;
        let who = self.handle_of(&Target::Lead(lead.session_id.clone()));
        Some((lead.session_id.clone(), who))
    }

    #[allow(clippy::too_many_arguments)]
    fn message_lead(
        &mut self,
        id: String,
        text: String,
        parts: Vec<(String, Ink)>,
        hides: bool,
        steer: bool,
        expect: &'static [DisplayState],
        tx: &mut Tx,
    ) {
        let params = json!({"session_id": id, "text": text, "interrupt": false});
        let kind = if steer { SendKind::Steer(text) } else { SendKind::Message };
        self.hold_send(Target::Lead(id), "lead.message", params, parts, hides, kind, expect, tx);
    }

    /// `y` on a failed lead: ask it to retry.
    pub fn retry(&mut self, tx: &mut Tx) {
        let Some((id, who)) = self.lead_in(&[DisplayState::Error]) else { return };
        let parts = vec![("Retry sent to ".into(), Ink::Plain), (who, Ink::Strong), (HELD.into(), Ink::Quiet)];
        self.message_lead(id, "Retry".into(), parts, true, false, &[DisplayState::Error], tx);
    }

    /// `r` on a stopped lead: ask it to resume.
    pub fn resume(&mut self, tx: &mut Tx) {
        let Some((id, who)) = self.lead_in(&[DisplayState::Interrupted]) else { return };
        let parts = vec![("Sent to ".into(), Ink::Plain), (who, Ink::Strong), (HELD.into(), Ink::Quiet)];
        self.message_lead(id, "Resume".into(), parts, false, false, &[DisplayState::Interrupted], tx);
    }

    /// `x` on a working lead (or a failed one, unless [`CLOSE_FAILED`]): cancel its call.
    pub fn stop(&mut self, tx: &mut Tx) {
        if CLOSE_FAILED && self.lead_in(&[DisplayState::Error]).is_some() {
            return self.close_lead(tx);
        }
        let Some((id, who)) = self.lead_in(&[DisplayState::Error, DisplayState::Working]) else { return };
        let parts = vec![("Stopped ".into(), Ink::Plain), (who, Ink::Strong), (". Work so far is kept.".into(), Ink::Quiet)];
        let params = json!({"child_session_id": id});
        self.hold_send(
            Target::Lead(id.clone()),
            "subagent.cancel",
            params,
            parts,
            false,
            SendKind::Cancel,
            &[DisplayState::Error, DisplayState::Working],
            tx,
        );
    }

    /// `a` on a lead: open a failed lead's steer box, or go to a running lead's.
    pub fn open_steer(&mut self) {
        let Some(lead) = self.selected_lead() else { return };
        match lead.display_state {
            DisplayState::Error => {
                self.dock.mode = Mode::Steer;
                self.dock.steer.focused = true;
            }
            DisplayState::Working | DisplayState::Waiting | DisplayState::Idle => self.dock.steer.focused = true,
            _ => {}
        }
    }

    /// ⌘Enter in a steer box: the text reaches the lead at its next tool boundary. The box is on
    /// the lead's page and on its question's.
    pub fn send_steer(&mut self, tx: &mut Tx) {
        let steered = match &self.selected {
            Some(Target::Question(_)) => self.page_lead(),
            _ => self.selected_lead(),
        };
        let Some(id) = steered.filter(|lead| STEERABLE.contains(&lead.display_state)).map(|lead| lead.session_id.clone()) else {
            return;
        };
        let text = crate::compose::sendable(&self.dock.steer.text);
        if text.is_empty() {
            self.actions.say("Write a steer first", tx.clock());
            self.dock.steer.focused = true;
            return;
        }
        self.steer(id, text, tx);
    }

    /// Holds a steer for lead `id`; undo puts the dock it took from `self.dock` back.
    pub(crate) fn steer(&mut self, id: String, text: String, tx: &mut Tx) {
        let who = self.handle_of(&Target::Lead(id.clone()));
        let parts = vec![("Steer sent to ".into(), Ink::Plain), (who, Ink::Strong), (HELD.into(), Ink::Quiet)];
        self.message_lead(id, text, parts, false, true, STEERABLE, tx);
    }

    /// `r` on a done lead: open the feedback box.
    pub fn request_changes(&mut self) {
        if self.lead_in(&[DisplayState::Done]).is_some() {
            self.dock.mode = Mode::Feedback;
            self.dock.steer.focused = true;
        }
    }

    /// `⌘↵` in the feedback box: the lead gets it and works on.
    pub fn send_feedback(&mut self, tx: &mut Tx) {
        let Some((id, who)) = self.lead_in(&[DisplayState::Done]) else { return };
        let text = crate::compose::sendable(&self.dock.steer.text);
        if text.is_empty() {
            self.actions.say("Write some feedback first", tx.clock());
            self.dock.steer.focused = true;
            return;
        }
        let parts = vec![("Sent feedback to ".into(), Ink::Plain), (who, Ink::Strong), (HELD.into(), Ink::Quiet)];
        self.message_lead(id, text, parts, true, false, &[DisplayState::Done], tx);
    }

    /// `y` on a done or waiting lead (or `x` on a failed one, with [`CLOSE_FAILED`]): close it,
    /// which starts the chief's close pass and kills the jobs a waiting lead waits on.
    pub fn close_lead(&mut self, tx: &mut Tx) {
        let states: &[DisplayState] = if CLOSE_FAILED {
            &[DisplayState::Done, DisplayState::Waiting, DisplayState::Error]
        } else {
            &[DisplayState::Done, DisplayState::Waiting]
        };
        let Some((id, who)) = self.lead_in(states) else { return };
        let expect: &'static [DisplayState] = match self.selected_lead().map(|lead| lead.display_state) {
            Some(DisplayState::Error) => &[DisplayState::Error],
            Some(DisplayState::Waiting) => &[DisplayState::Waiting],
            _ => &[DisplayState::Done],
        };
        let tail = if expect == [DisplayState::Waiting] { " and stopping its jobs" } else { "" };
        let parts = vec![("Closing ".into(), Ink::Plain), (who, Ink::Strong), (tail.into(), Ink::Plain)];
        self.hold_send(Target::Lead(id.clone()), "lead.close", json!({"session_id": id}), parts, true, SendKind::Close, expect, tx);
    }

    /// `esc` in a lead's box: close it, keeping what was typed.
    pub fn close_box(&mut self) -> bool {
        if matches!(self.dock.mode, Mode::Steer | Mode::Feedback) {
            self.dock.mode = Mode::Proposal;
            self.dock.steer.focused = false;
            return true;
        }
        self.dock.steer.focused = false;
        false
    }
}

/// The lead has changes and every one's PR is merged, so the dock offers Close rather than
/// Accept and record.
pub fn all_merged(lead: &Lead) -> bool {
    !lead.changes.is_empty() && lead.changes.iter().all(|change| change.pr.as_ref().is_some_and(|pr| pr.state == "merged"))
}

#[cfg(test)]
mod tests {
    use std::sync::mpsc;

    use rune::{App, Env, Key, KeyEvent, Mods};
    use serde_json::{Value, json};

    use crate::actions::{Call, HOLD};
    use crate::app::{State, spec};
    use crate::focus::DWELL;
    use crate::live::Sessions;
    use crate::model::{Target, Update};
    use crate::palette::Overlay;
    use crate::transcript::{Receipt, ReceiptState, SessionNews, slim};
    use crate::wire::StreamMsg;

    /// A runtime on the fixture with `selected` chosen and held past the dwell.
    fn runtime(selected: &str) -> rune::Runtime<State> {
        let mut rt = crate::app::hooks(App::new(spec())).headless_runtime((1440.0, 900.0), Env::new(true, 2.0));
        rt.window_focus(true);
        rt.state.select(Some(Target::Lead(selected.into())));
        rt.frame(0.0);
        rt.frame(DWELL + 0.05);
        rt
    }

    fn press(rt: &mut rune::Runtime<State>, key: Key, mods: Mods) {
        rt.key(KeyEvent { key, mods });
        rt.frame(1.0 / 60.0);
    }

    fn typed(rt: &mut rune::Runtime<State>, keys: &str) {
        press(rt, Key::Text(keys.into()), Mods::default());
    }

    fn hold_ends(rt: &mut rune::Runtime<State>) {
        rt.frame(HOLD + 0.1);
        rt.frame(1.0 / 60.0);
    }

    fn call(method: &str, params: Value) -> Call {
        Call { socket: "/tmp/anvil-fixture/chief.sock".into(), method: method.into(), params }
    }

    fn steer(lead: &str, text: &str) -> Call {
        call("lead.message", json!({"session_id": lead, "text": text, "interrupt": false}))
    }

    #[test]
    fn the_steer_box_is_a_markdown_field() {
        let mut rt = runtime("lead-gate");
        rt.click("steer-field");
        rt.frame(1.0 / 60.0);
        typed(&mut rt, "Two things");
        press(&mut rt, Key::Enter, Mods::default());
        assert_eq!(rt.state.dock.steer.text, "Two things\n", "outside a list Enter adds a line");
        typed(&mut rt, "- use the root file");
        press(&mut rt, Key::Enter, Mods::default());
        assert_eq!(rt.state.dock.steer.text, "Two things\n- use the root file\n- ");
        assert!(texts(&rt).iter().any(|t| t == "⌘Enter steers at the lead's next tool boundary"));
        rt.state.dock.steer.set_selection(17, 20);
        press(&mut rt, Key::Command('k'), Mods { cmd: true, ..Mods::default() });
        assert_eq!(rt.state.dock.steer.text, "Two things\n- use [the]() root file\n- ");
        assert!(!rt.state.overlays.is_open(Overlay::Palette));
        hold_ends(&mut rt);
        assert!(rt.state.actions.captured().is_empty() && rt.state.actions.pending().is_empty(), "Enter never steers");
        press(&mut rt, Key::Enter, Mods { cmd: true, ..Mods::default() });
        hold_ends(&mut rt);
        assert_eq!(rt.state.actions.captured(), &[steer("lead-gate", "Two things\n- use [the]() root file")]);
    }

    fn texts(rt: &rune::Runtime<State>) -> Vec<String> {
        rt.elements().into_iter().filter_map(|e| e.text).collect()
    }

    fn notice(rt: &rune::Runtime<State>) -> Option<String> {
        rt.state.actions.notice().map(|t| t.text())
    }

    /// Feeds updates through the same channel live threads use.
    fn feed(rt: &mut rune::Runtime<State>, updates: Vec<Update>) {
        let (tx, inbox) = mpsc::channel();
        rt.state.inbox = Some(inbox);
        for update in updates {
            tx.send(update).unwrap();
        }
        rt.frame(1.0 / 60.0);
    }

    fn lead_now(id: &str, handle: &str, state: &str) -> Update {
        let data = json!({"session_id": id, "chief_session_id": "chief-topics", "handle": handle, "display_state": state});
        Update::Stream(
            "chief".into(),
            StreamMsg::Event(crate::api::Event { kind: "lead.changed".into(), key: format!("lead:{id}"), data, ..Default::default() }),
        )
    }

    fn reply(rt: &mut rune::Runtime<State>, result: Result<Value, String>) {
        let id = rt.state.actions.pending()[0].id;
        feed(rt, vec![Update::Sent { id, result }]);
    }

    fn opened(rt: &rune::Runtime<State>) -> (usize, usize) {
        match &rt.state.sessions {
            Sessions::Capture { opened, closed, .. } => {
                let lead = |scope: &&String| scope.starts_with("session:lead-");
                (opened.iter().filter(lead).count(), closed.iter().filter(lead).count())
            }
            Sessions::Live { .. } => unreachable!(),
        }
    }

    fn messages_for(lead: &str) -> Update {
        Update::Messages { lead: lead.into(), seq: Some("e1.40".into()), messages: Some(Vec::new()) }
    }

    #[test]
    fn a_failed_lead_shows_its_failure_and_retries_closes_or_steers() {
        let mut rt = runtime("lead-decay");
        let shown = texts(&rt);
        assert!(shown.iter().any(|t| t.starts_with("go test ./tides/decay/... failed to build\n")), "{shown:?}");
        assert!(shown.iter().any(|t| t == "Apply the daily tide decay"), "the label is the title");
        assert!(rt.find("failure").is_some());
        for key in ["dock-close", "dock-steer", "dock-retry"] {
            assert!(rt.find(key).is_some(), "missing {key}");
        }
        typed(&mut rt, "y");
        assert_eq!(
            rt.state.actions.held_toast().map(|t| t.text()).as_deref(),
            Some("Retry sent to @tide-decay · held 5s before the lead reads it")
        );
        assert!(rt.find("row-lead-lead-decay").is_none(), "a retry moves the lead on");
        hold_ends(&mut rt);
        assert_eq!(rt.state.actions.captured(), &[steer("lead-decay", "Retry")]);
        reply(&mut rt, Ok(json!({"delivered": "chief"})));
        assert_eq!(notice(&rt).as_deref(), Some("Sent to the chief about @tide-decay"));
        rt.frame(120.0);
        rt.frame(1.0 / 60.0);
        assert!(rt.find("row-lead-lead-decay").is_none(), "hidden while its state hasn't changed, past the old 30s cap");
        feed(&mut rt, vec![lead_now("lead-decay", "tide-decay", "working")]);
        assert!(rt.find("row-lead-lead-decay").is_some(), "back once the chief resumed it");

        let mut rt = runtime("lead-decay");
        typed(&mut rt, "a");
        assert!(rt.find("steerbox").is_some() && rt.state.dock.steer.focused);
        typed(&mut rt, "Pin ledger to v2 and rebuild");
        press(&mut rt, Key::Enter, Mods { cmd: true, ..Mods::default() });
        typed(&mut rt, "x");
        assert_eq!(rt.state.actions.held_toast().map(|t| t.text()).as_deref(), Some("Closing @tide-decay"));
        hold_ends(&mut rt);
        assert_eq!(
            rt.state.actions.captured(),
            &[steer("lead-decay", "Pin ledger to v2 and rebuild"), call("lead.close", json!({"session_id": "lead-decay"}))]
        );
    }

    #[test]
    fn a_waiting_lead_says_what_it_waits_on_takes_steers_and_closes_with_its_jobs() {
        let mut rt = runtime("lead-gate");
        let data = json!({"session_id": "lead-gate", "chief_session_id": "chief-topics", "handle": "gate-owners",
            "display_state": "waiting", "waiting_on": "job: Watch #409/#410"});
        let event = crate::api::Event { kind: "lead.changed".into(), key: "lead:lead-gate".into(), data, ..Default::default() };
        feed(&mut rt, vec![Update::Stream("chief".into(), StreamMsg::Event(event))]);
        let shown = texts(&rt);
        assert!(shown.iter().any(|t| t == "Waiting"), "{shown:?}");
        assert!(shown.iter().any(|t| t == "Waiting on job: Watch #409/#410. Anvil wakes the lead when it ends."), "{shown:?}");
        assert!(shown.iter().any(|t| t == "Steer"), "a waiting lead can still be steered");

        assert!(shown.iter().any(|t| t == "Sent to the chief, who resumes @gate-owners"), "{shown:?}");

        typed(&mut rt, "x");
        assert!(rt.state.actions.held_toast().is_none(), "nothing runs to stop");
        typed(&mut rt, "a");
        typed(&mut rt, "Stop watching; the PR is merged");
        press(&mut rt, Key::Enter, Mods { cmd: true, ..Mods::default() });
        hold_ends(&mut rt);
        assert_eq!(rt.state.actions.captured(), &[steer("lead-gate", "Stop watching; the PR is merged")]);
        reply(&mut rt, Ok(json!({"delivered": "chief"})));
        assert!(rt.find("dock-close").is_some());
        rt.state.dock.steer.focused = false;
        typed(&mut rt, "y");
        assert_eq!(rt.state.actions.held_toast().map(|t| t.text()).as_deref(), Some("Closing @gate-owners and stopping its jobs"));
        hold_ends(&mut rt);
        assert_eq!(rt.state.actions.captured()[1], call("lead.close", json!({"session_id": "lead-gate"})));
    }

    #[test]
    fn a_held_lead_send_is_dropped_when_the_lead_moved_on() {
        let mut rt = runtime("lead-decay");
        typed(&mut rt, "y");
        feed(&mut rt, vec![lead_now("lead-decay", "tide-decay", "working")]);
        hold_ends(&mut rt);
        assert!(rt.state.actions.captured().is_empty());
        assert_eq!(notice(&rt).as_deref(), Some("@tide-decay changed; nothing was sent"));
    }

    #[test]
    fn a_specialist_lists_its_calls_when_pressed_and_the_trace_shows_all_on_asking() {
        let mut rt = runtime("lead-gate");
        assert!(!texts(&rt).iter().any(|t| t == "Request changes · 2 important, 1 suggestion"));
        rt.click("spec-reviewer");
        rt.frame(0.5);
        let shown = texts(&rt);
        for want in ["Review the owners map", "Request changes · 2 important, 1 suggestion", "Recheck the owners map"] {
            assert!(shown.iter().any(|t| t == want), "missing {want}: {shown:?}");
        }
        rt.click("spec-reviewer");
        rt.frame(0.5);
        assert!(!texts(&rt).iter().any(|t| t == "Request changes · 2 important, 1 suggestion"), "pressing it again folds the list");
        assert!(texts(&rt).iter().any(|t| t == "Show all 8"));

        let more: Vec<serde_json::Value> = (0..3)
            .map(|n| json!({"id": format!("x{n}"), "role": "assistant", "session_id": "lead-gate", "created_at": 1,
                "parts": [{"type": "tool_call", "data": {"id": format!("xc{n}"), "name": "bash", "input": json!({"command": "true", "description": format!("Extra step {n}")}).to_string(), "finished": true}}]}))
            .collect();
        let news = more.into_iter().map(|m| {
            let message: crate::api::Message = serde_json::from_value(m).unwrap();
            Update::Session { lead: "lead-gate".into(), news: SessionNews::Message(slim(&message), Box::new(message)) }
        });
        feed(&mut rt, news.collect());
        assert!(!texts(&rt).iter().any(|t| t == "Find **/CODEOWNERS"), "the oldest line is past the latest five");
        assert!(texts(&rt).iter().any(|t| t == "Show all 11"));
        rt.click("trace-all");
        rt.frame(0.5);
        assert!(texts(&rt).iter().any(|t| t == "Find **/CODEOWNERS"));
        assert!(texts(&rt).iter().any(|t| t == "Show latest"));
        let clipped: Vec<String> = rt
            .overflow_warnings()
            .into_iter()
            .map(|w| format!("{w:?}"))
            .filter(|w| w.contains("specialists") || w.contains("trace") || w.contains("step-"))
            .collect();
        assert!(clipped.is_empty(), "{clipped:?}");
    }

    #[test]
    fn a_steer_gets_a_receipt_that_turns_delivered_when_it_leaves_pending() {
        let mut rt = runtime("lead-gate");
        let shown = texts(&rt);
        for want in [
            "Specialists",
            "Explorer",
            "Reviewer",
            "×2",
            "Latest: Approve · no findings",
            "Fixer",
            "Trace",
            "Write owners.yaml from the map",
            "Steer",
        ] {
            assert!(shown.iter().any(|t| t == want), "missing {want}: {shown:?}");
        }
        typed(&mut rt, "a");
        typed(&mut rt, "Use the 2026 CODEOWNERS");
        press(&mut rt, Key::Enter, Mods { cmd: true, ..Mods::default() });
        hold_ends(&mut rt);
        assert_eq!(rt.state.actions.captured(), &[steer("lead-gate", "Use the 2026 CODEOWNERS")]);
        reply(&mut rt, Ok(json!({"delivered": "steer"})));
        let receipt = rt.state.receipts.last().unwrap().clone();
        assert_eq!((receipt.text.as_str(), receipt.state), ("Use the 2026 CODEOWNERS", ReceiptState::Queued));

        let copy = |pending: Value, state: &str| {
            let data = json!({"call_id": "call-gate", "session_id": "lead-gate", "parent_id": "chief-topics", "state": state,
                "updated_at": receipt.at + 1000, "pending_steers": pending});
            Update::Session { lead: "lead-gate".into(), news: SessionNews::Call(serde_json::from_value(data).unwrap()) }
        };
        feed(&mut rt, vec![copy(json!([{"id": "s9", "text": "Use the 2026 CODEOWNERS"}]), "running")]);
        assert_eq!(rt.state.receipts.last().unwrap().state, ReceiptState::Queued);
        feed(&mut rt, vec![copy(json!([]), "running")]);
        assert_eq!(rt.state.receipts.last().unwrap().state, ReceiptState::Delivered);
        assert!(texts(&rt).iter().any(|t| t == "delivered at next tool boundary"));
    }

    #[test]
    fn a_steer_still_waiting_when_the_lead_stops_shows_it_went_to_the_chief() {
        let mut rt = runtime("lead-gate");
        typed(&mut rt, "a");
        typed(&mut rt, "Skip vendored");
        press(&mut rt, Key::Enter, Mods { cmd: true, ..Mods::default() });
        hold_ends(&mut rt);
        reply(&mut rt, Ok(json!({"delivered": "steer"})));
        let at = rt.state.receipts.last().unwrap().at;
        let data = json!({"call_id": "call-gate", "session_id": "lead-gate", "parent_id": "chief-topics", "state": "finished",
            "updated_at": at + 500, "pending_steers": [{"id": "s1", "text": "Skip vendored"}]});
        feed(&mut rt, vec![Update::Session { lead: "lead-gate".into(), news: SessionNews::Call(serde_json::from_value(data).unwrap()) }]);
        assert_eq!(rt.state.receipts.last().unwrap().state, ReceiptState::Returned);
        assert!(texts(&rt).iter().any(|t| t == "returned to the chief"));
    }

    #[test]
    fn a_stopped_lead_keeps_its_steer_receipts() {
        let mut rt = crate::app::hooks(App::new(spec())).headless_runtime((1440.0, 900.0), Env::new(true, 2.0));
        rt.window_focus(true);
        rt.state.receipts.push(Receipt { state: ReceiptState::Returned, ..Receipt::queued("lead-prune", "Skip vendored", 0) });
        rt.state.select(Some(Target::Lead("lead-prune".into())));
        rt.frame(0.0);
        assert!(rt.find("steerbox").is_none());
        assert!(texts(&rt).iter().any(|t| t == "returned to the chief"), "{:?}", texts(&rt));
    }

    #[test]
    fn a_steer_its_chief_took_says_so() {
        let mut rt = runtime("lead-gate");
        typed(&mut rt, "a");
        typed(&mut rt, "Wrap up");
        press(&mut rt, Key::Enter, Mods { cmd: true, ..Mods::default() });
        hold_ends(&mut rt);
        let before = rt.state.receipts.len();
        reply(&mut rt, Ok(json!({"delivered": "chief"})));
        assert_eq!(notice(&rt).as_deref(), Some("Sent to the chief about @gate-owners"));
        assert_eq!(rt.state.receipts.len(), before);
    }

    #[test]
    fn a_working_lead_stops_and_a_stopped_one_resumes() {
        let mut rt = runtime("lead-gate");
        assert!(rt.find("dock-stop").is_some());
        typed(&mut rt, "x");
        hold_ends(&mut rt);
        assert_eq!(rt.state.actions.captured(), &[call("subagent.cancel", json!({"child_session_id": "lead-gate"}))]);
        reply(&mut rt, Ok(json!({"cancelled": false})));
        assert_eq!(notice(&rt).as_deref(), Some("@gate-owners isn't running here"));

        let mut rt = runtime("lead-prune");
        assert!(rt.find("stopped-banner").is_some());
        assert!(texts(&rt).iter().any(|t| t == "Stopped. Nothing runs until you resume."));
        typed(&mut rt, "a");
        assert!(!rt.state.dock.steer.focused, "a stopped lead's steer box is shut");
        assert!(rt.find("steerbox").is_none(), "a stopped lead has no steer box: the dock resumes it");
        typed(&mut rt, "r");
        hold_ends(&mut rt);
        assert_eq!(rt.state.actions.captured(), &[steer("lead-prune", "Resume")]);
        reply(&mut rt, Ok(json!({"delivered": "chief"})));
        assert_eq!(notice(&rt).as_deref(), Some("Sent to the chief about @wtp-prune-dry"));
    }

    #[test]
    fn a_done_lead_takes_feedback_or_closes() {
        let mut rt = runtime("lead-lint");
        assert!(texts(&rt).iter().any(|t| t == "Accept and record"));
        typed(&mut rt, "r");
        assert!(rt.find("feedback").is_some() && rt.find("dock-feedback").is_some());
        typed(&mut rt, "Promote it to an error");
        press(&mut rt, Key::Enter, Mods { cmd: true, ..Mods::default() });
        hold_ends(&mut rt);
        assert_eq!(rt.state.actions.captured(), &[steer("lead-lint", "Promote it to an error")]);
        reply(&mut rt, Ok(json!({"delivered": "chief"})));
        assert_eq!(notice(&rt).as_deref(), Some("Sent to the chief about @tally-lint"));

        let mut rt = runtime("lead-lint");
        typed(&mut rt, "r");
        press(&mut rt, Key::Escape, Mods::default());
        assert!(rt.find("feedback").is_none(), "esc closes the box");
        typed(&mut rt, "y");
        hold_ends(&mut rt);
        assert_eq!(rt.state.actions.captured(), &[call("lead.close", json!({"session_id": "lead-lint"}))]);
        reply(&mut rt, Err("lead_open_questions: the lead has open questions".into()));
        assert_eq!(notice(&rt).as_deref(), Some("Not sent to @tally-lint: lead_open_questions: the lead has open questions"));
        assert!(rt.find("row-lead-lead-lint").is_some(), "a refused close brings the lead back");

        let rt = runtime("lead-sse");
        assert!(texts(&rt).iter().any(|t| t == "Close"), "every PR merged: Close");
    }

    #[test]
    fn following_opens_after_a_dwell_and_closes_on_moving_away_or_finishing() {
        let mut rt = runtime("lead-docs");
        let list = rt.state.actions.reads().iter().find(|c| c.method == "message.list").cloned().expect("message.list");
        assert_eq!(list.params, json!({"session_id": "lead-docs"}));
        assert_eq!(opened(&rt), (0, 0), "the stream waits for the messages and their cursor");
        let listed = crate::api::Messages {
            messages: serde_json::from_value(json!([{"id": "d1", "role": "assistant", "session_id": "lead-docs", "created_at": 1,
                "parts": [{"type": "tool_call", "data": {"id": "c1", "name": "view", "input": "{\"file_path\":\"plans/serve.md\"}", "finished": true}}]}]))
            .unwrap(),
            seq: "e1.9".into(),
        };
        feed(
            &mut rt,
            vec![Update::Messages {
                lead: "lead-docs".into(),
                seq: Some(listed.seq),
                messages: Some(listed.messages.iter().map(slim).collect()),
            }],
        );
        assert_eq!(opened(&rt), (1, 0));
        assert!(texts(&rt).iter().any(|t| t == "Read plans/serve.md"));

        typed(&mut rt, "k");
        assert_eq!(opened(&rt), (1, 1), "moving away closes it at once");
        assert!(rt.state.followed.transcript().is_none());

        let mut rt = runtime("lead-docs");
        feed(&mut rt, vec![messages_for("lead-docs")]);
        feed(&mut rt, vec![lead_now("lead-docs", "serve-docs", "done")]);
        assert_eq!(opened(&rt), (1, 1), "a lead that finishes stops being followed");
    }

    #[test]
    fn holding_j_through_the_queue_follows_nothing() {
        let mut rt = runtime("lead-docs");
        feed(&mut rt, vec![messages_for("lead-docs")]);
        assert_eq!(opened(&rt), (1, 0));
        let lists = |rt: &rune::Runtime<State>| rt.state.actions.reads().iter().filter(|c| c.method == "message.list").count();
        let before = lists(&rt);
        typed(&mut rt, "j");
        rt.repeat_key(KeyEvent { key: Key::Text("k".into()), mods: Mods::default() });
        rt.frame(0.1);
        typed(&mut rt, "j");
        rt.frame(0.1);
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-gate".into())));
        assert_eq!(lists(&rt), before, "nothing read while moving through");
        assert_eq!(opened(&rt), (1, 1));
    }

    #[test]
    fn an_idle_leads_steer_says_it_goes_to_the_chief_and_gets_no_receipt() {
        let mut rt = runtime("lead-docs");
        assert!(texts(&rt).iter().any(|t| t == "Sent to the chief, who resumes @serve-docs"));
        assert!(!texts(&rt).iter().any(|t| t == "⌘Enter steers at the lead's next tool boundary"));
        typed(&mut rt, "a");
        typed(&mut rt, "Write the writes section next");
        press(&mut rt, Key::Enter, Mods { cmd: true, ..Mods::default() });
        hold_ends(&mut rt);
        reply(&mut rt, Ok(json!({"delivered": "chief"})));
        assert_eq!(notice(&rt).as_deref(), Some("Sent to the chief about @serve-docs"));
        assert!(rt.find("receipts").is_none());

        let rt = runtime("lead-gate");
        assert!(texts(&rt).iter().any(|t| t == "⌘Enter steers at the lead's next tool boundary"));
        assert!(rt.find("receipts").is_some());
    }

    #[test]
    fn close_needs_changes_that_are_all_merged() {
        let model = crate::fixture::model();
        let mut lead = model.lead("lead-sse").unwrap().clone();
        assert!(super::all_merged(&lead));
        lead.changes.clear();
        assert!(!super::all_merged(&lead), "no changes: Accept and record");
        let mut rt = runtime("lead-sse");
        feed(&mut rt, vec![lead_now("lead-sse", "anvil-serve-sse", "done")]);
        assert!(texts(&rt).iter().any(|t| t == "Accept and record"));
        assert!(!texts(&rt).iter().any(|t| t == "Close"));
    }

    #[test]
    fn a_failed_leads_headline_is_its_results_first_line() {
        let model = crate::fixture::model();
        let lead = model.lead("lead-decay").unwrap();
        assert_eq!(crate::model::headline(lead), "go test ./tides/decay/... failed to build");
        let mut quiet = lead.clone();
        quiet.result = "\n  \n".into();
        assert_eq!(crate::model::headline(&quiet), "Apply the daily tide decay");
    }
}
