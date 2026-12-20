//! What a lead's dock and keys do: steer it, stop it, retry or resume it, send a done lead
//! feedback, or close it. Each is a held send like an answer; those that move the lead on (a
//! retry, feedback, a close) leave the queue meanwhile, the rest stay on the lead.

use rune::Tx;
use serde_json::json;

use crate::actions::Ink;
use crate::api::Lead;
use crate::app::{Mode, State};
use crate::model::Target;

/// How a toast names a send that waits: `· held 5s before the lead reads it`.
const HELD: &str = " · held 5s before the lead reads it";

impl State {
    pub fn selected_lead(&self) -> Option<&Lead> {
        match &self.selected {
            Some(Target::Lead(id)) => self.model.lead(id),
            _ => None,
        }
    }

    fn lead_in(&self, states: &[&str]) -> Option<(String, String)> {
        let lead = self.selected_lead().filter(|lead| states.contains(&lead.display_state.as_str()))?;
        let who = self.handle_of(&Target::Lead(lead.session_id.clone()));
        Some((lead.session_id.clone(), who))
    }

    fn message_lead(&mut self, id: String, text: String, parts: Vec<(String, Ink)>, hides: bool, steer: bool, tx: &mut Tx) {
        let params = json!({"session_id": id, "text": text, "interrupt": false});
        self.hold_send(Target::Lead(id), "lead.message", params, parts, hides, steer.then_some(text), tx);
    }

    /// `y` on a failed lead: ask it to retry.
    pub fn retry(&mut self, tx: &mut Tx) {
        let Some((id, who)) = self.lead_in(&["error"]) else { return };
        let parts = vec![("Retry sent to ".into(), Ink::Plain), (who, Ink::Strong), (HELD.into(), Ink::Quiet)];
        self.message_lead(id, "Retry".into(), parts, true, false, tx);
    }

    /// `r` on a stopped lead: ask it to resume.
    pub fn resume(&mut self, tx: &mut Tx) {
        let Some((id, who)) = self.lead_in(&["interrupted"]) else { return };
        let parts = vec![("Sent to ".into(), Ink::Plain), (who, Ink::Strong), (HELD.into(), Ink::Quiet)];
        self.message_lead(id, "Resume".into(), parts, false, false, tx);
    }

    /// `x` on a failed, working or idle lead: cancel its call.
    pub fn stop(&mut self, tx: &mut Tx) {
        let Some((id, who)) = self.lead_in(&["error", "working", "idle"]) else { return };
        let parts = vec![("Stopped ".into(), Ink::Plain), (who, Ink::Strong), (". Work so far is kept.".into(), Ink::Quiet)];
        self.hold_send(Target::Lead(id.clone()), "subagent.cancel", json!({"child_session_id": id}), parts, false, None, tx);
    }

    /// `a` on a lead: open a failed lead's steer box, or go to a running lead's.
    pub fn open_steer(&mut self) {
        let Some(lead) = self.selected_lead() else { return };
        match lead.display_state.as_str() {
            "error" => {
                self.dock.mode = Mode::Steer;
                self.dock.steer.focused = true;
            }
            "working" | "idle" => self.dock.steer.focused = true,
            _ => {}
        }
    }

    /// Enter in a steer box: the text reaches the lead at its next tool boundary.
    pub fn send_steer(&mut self, tx: &mut Tx) {
        let Some((id, who)) = self.lead_in(&["error", "working", "idle"]) else { return };
        let text = self.dock.steer.text.trim().to_string();
        if text.is_empty() {
            self.actions.say("Write a steer first", tx.clock());
            self.dock.steer.focused = true;
            return;
        }
        let parts = vec![("Steer sent to ".into(), Ink::Plain), (who, Ink::Strong), (HELD.into(), Ink::Quiet)];
        self.message_lead(id, text, parts, false, true, tx);
    }

    /// `r` on a done lead: open the feedback box.
    pub fn request_changes(&mut self) {
        if self.lead_in(&["done"]).is_some() {
            self.dock.mode = Mode::Feedback;
            self.dock.steer.focused = true;
        }
    }

    /// `⌘↵` in the feedback box: the lead gets it and works on.
    pub fn send_feedback(&mut self, tx: &mut Tx) {
        let Some((id, who)) = self.lead_in(&["done"]) else { return };
        let text = self.dock.steer.text.trim().to_string();
        if text.is_empty() {
            self.actions.say("Write some feedback first", tx.clock());
            self.dock.steer.focused = true;
            return;
        }
        let parts = vec![("Sent feedback to ".into(), Ink::Plain), (who, Ink::Strong), (HELD.into(), Ink::Quiet)];
        self.message_lead(id, text, parts, true, false, tx);
    }

    /// `y` on a done lead: close it, recording it as the chief's close pass does.
    pub fn close_lead(&mut self, tx: &mut Tx) {
        let Some((id, who)) = self.lead_in(&["done"]) else { return };
        let parts = vec![("Closed ".into(), Ink::Plain), (who, Ink::Strong)];
        self.hold_send(Target::Lead(id.clone()), "lead.close", json!({"session_id": id}), parts, true, None, tx);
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

/// Every change's PR is merged, so the dock offers Close rather than Accept and record.
pub fn all_merged(lead: &Lead) -> bool {
    lead.changes.iter().all(|change| change.pr.as_ref().is_some_and(|pr| pr.state == "merged"))
}

#[cfg(test)]
mod tests {
    use std::sync::mpsc;

    use rune::{App, Env, Key, KeyEvent, Mods};
    use serde_json::{Value, json};

    use crate::actions::{Call, HOLD};
    use crate::app::{State, spec};
    use crate::model::{Target, Update};
    use crate::wire::StreamMsg;

    fn runtime(selected: &str) -> rune::Runtime<State> {
        let mut rt = App::new(spec()).headless_runtime((1440.0, 900.0), Env::new(true, 2.0));
        rt.state.select(Some(Target::Lead(selected.into())));
        rt.frame(0.0);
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

    fn texts(rt: &rune::Runtime<State>) -> Vec<String> {
        rt.elements().into_iter().filter_map(|e| e.text).collect()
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

    #[test]
    fn a_failed_lead_shows_its_failure_and_retries_stops_or_steers() {
        let mut rt = runtime("lead-decay");
        let shown = texts(&rt);
        assert!(shown.iter().any(|t| t == "go test ./bank/decay/... failed to build"), "{shown:?}");
        assert!(shown.iter().any(|t| t == "Apply the daily eucoin decay"));
        assert!(rt.find("failure").is_some());
        for key in ["dock-stop", "dock-steer", "dock-retry"] {
            assert!(rt.find(key).is_some(), "missing {key}");
        }
        typed(&mut rt, "y");
        assert_eq!(
            rt.state.actions.held_toast().map(|t| t.text()).as_deref(),
            Some("Retry sent to @eucoin-decay · held 5s before the lead reads it")
        );
        assert!(rt.find("row-lead-lead-decay").is_none(), "a retry moves the lead on");
        hold_ends(&mut rt);
        assert_eq!(rt.state.actions.captured(), &[steer("lead-decay", "Retry")]);

        let mut rt = runtime("lead-decay");
        typed(&mut rt, "a");
        assert!(rt.find("steerbox").is_some() && rt.state.dock.steer.focused);
        typed(&mut rt, "Pin ledger to v2 and rebuild");
        press(&mut rt, Key::Enter, Mods::default());
        typed(&mut rt, "x");
        hold_ends(&mut rt);
        assert_eq!(
            rt.state.actions.captured(),
            &[steer("lead-decay", "Pin ledger to v2 and rebuild"), call("subagent.cancel", json!({"child_session_id": "lead-decay"}))]
        );
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-decay".into())), "a steer and a stop stay on the lead");
    }

    #[test]
    fn a_steer_gets_a_receipt_that_turns_delivered_when_it_leaves_pending() {
        let mut rt = runtime("lead-gate");
        let shown = texts(&rt);
        for want in ["Specialists", "explorer", "fixer", "Trace", "latest 5 of 5", "task Write owners.yaml from the map", "Steer"] {
            assert!(shown.iter().any(|t| t == want), "missing {want}: {shown:?}");
        }
        typed(&mut rt, "a");
        typed(&mut rt, "Use the 2026 CODEOWNERS");
        press(&mut rt, Key::Enter, Mods::default());
        hold_ends(&mut rt);
        assert_eq!(rt.state.actions.captured(), &[steer("lead-gate", "Use the 2026 CODEOWNERS")]);
        let id = rt.state.actions.pending()[0].id;
        feed(&mut rt, vec![Update::Sent { id, result: Ok(json!({"delivered": "steer"})) }]);
        let receipt = rt.state.receipts.last().unwrap().clone();
        assert_eq!((receipt.text.as_str(), receipt.delivered), ("Use the 2026 CODEOWNERS", false));

        let call = |pending: Value| {
            let data = json!({"call_id": "call-gate", "session_id": "lead-gate", "parent_id": "chief-topics", "state": "running",
                "updated_at": receipt.at + 1000, "pending_steers": pending});
            Update::Session {
                lead: "lead-gate".into(),
                msg: StreamMsg::Event(crate::api::Event {
                    kind: "subagent_call.changed".into(),
                    key: "call:call-gate".into(),
                    data,
                    ..Default::default()
                }),
            }
        };
        feed(&mut rt, vec![call(json!([{"id": "s9", "text": "Use the 2026 CODEOWNERS"}]))]);
        assert!(!rt.state.receipts.last().unwrap().delivered);
        feed(&mut rt, vec![call(json!([]))]);
        assert!(rt.state.receipts.last().unwrap().delivered);
        assert!(texts(&rt).iter().any(|t| t == "delivered at next tool boundary"));
    }

    #[test]
    fn a_steer_its_chief_took_says_so() {
        let mut rt = runtime("lead-gate");
        typed(&mut rt, "a");
        typed(&mut rt, "Wrap up");
        press(&mut rt, Key::Enter, Mods::default());
        hold_ends(&mut rt);
        let id = rt.state.actions.pending()[0].id;
        let before = rt.state.receipts.len();
        feed(&mut rt, vec![Update::Sent { id, result: Ok(json!({"delivered": "chief"})) }]);
        assert_eq!(rt.state.actions.notice().map(|t| t.text()).as_deref(), Some("Sent to the chief about @gate-owners"));
        assert_eq!(rt.state.receipts.len(), before);
    }

    #[test]
    fn a_working_lead_stops_and_a_stopped_one_resumes() {
        let mut rt = runtime("lead-gate");
        assert!(rt.find("dock-stop").is_some());
        typed(&mut rt, "x");
        hold_ends(&mut rt);
        assert_eq!(rt.state.actions.captured(), &[call("subagent.cancel", json!({"child_session_id": "lead-gate"}))]);

        let mut rt = runtime("lead-prune");
        assert!(rt.find("stopped-banner").is_some());
        assert!(texts(&rt).iter().any(|t| t == "Stopped. Nothing runs until you resume."));
        typed(&mut rt, "a");
        assert!(!rt.state.dock.steer.focused, "a stopped lead's steer box is shut");
        typed(&mut rt, "r");
        hold_ends(&mut rt);
        assert_eq!(rt.state.actions.captured(), &[steer("lead-prune", "Resume")]);
    }

    #[test]
    fn a_done_lead_takes_feedback_or_closes() {
        let mut rt = runtime("lead-vera");
        assert!(texts(&rt).iter().any(|t| t == "Accept and record"));
        typed(&mut rt, "r");
        assert!(rt.find("feedback").is_some() && rt.find("dock-feedback").is_some());
        typed(&mut rt, "Promote it to an error");
        press(&mut rt, Key::Enter, Mods { cmd: true, ..Mods::default() });
        hold_ends(&mut rt);
        assert_eq!(rt.state.actions.captured(), &[steer("lead-vera", "Promote it to an error")]);

        let mut rt = runtime("lead-vera");
        typed(&mut rt, "r");
        press(&mut rt, Key::Escape, Mods::default());
        assert!(rt.find("feedback").is_none(), "esc closes the box");
        typed(&mut rt, "y");
        hold_ends(&mut rt);
        assert_eq!(rt.state.actions.captured(), &[call("lead.close", json!({"session_id": "lead-vera"}))]);
        let id = rt.state.actions.pending()[0].id;
        feed(&mut rt, vec![Update::Sent { id, result: Err("lead_open_questions: the lead has open questions".into()) }]);
        assert_eq!(
            rt.state.actions.notice().map(|t| t.text()).as_deref(),
            Some("Not sent to @vera-lint: lead_open_questions: the lead has open questions")
        );
        assert!(rt.find("row-lead-lead-vera").is_some(), "a refused close brings the lead back");

        let rt = runtime("lead-sse");
        assert!(texts(&rt).iter().any(|t| t == "Close"), "every PR merged: Close");
    }

    #[test]
    fn an_unseen_lead_is_marked_viewed_once() {
        let mut rt = runtime("lead-vera");
        let marks = |rt: &rune::Runtime<State>| rt.state.actions.reads().iter().filter(|c| c.method == "lead.mark_viewed").count();
        assert_eq!(marks(&rt), 1);
        assert_eq!(
            rt.state.actions.reads().iter().find(|c| c.method == "lead.mark_viewed").unwrap().params,
            json!({"session_id": "lead-vera"})
        );
        rt.frame(1.0);
        rt.frame(1.0);
        assert_eq!(marks(&rt), 1, "not again while it is in flight");
        feed(&mut rt, vec![Update::Viewed { lead: "lead-vera".into(), ok: false }]);
        assert_eq!(marks(&rt), 2, "a failed mark tries again");
        let seen = crate::api::Event {
            kind: "lead.changed".into(),
            key: "lead:lead-vera".into(),
            data: json!({"session_id": "lead-vera", "chief_session_id": "chief-topics", "handle": "vera-lint", "display_state": "done", "unseen": false}),
            ..Default::default()
        };
        feed(&mut rt, vec![Update::Stream("chief".into(), StreamMsg::Event(seen))]);
        rt.frame(1.0);
        assert_eq!(marks(&rt), 2);
    }

    #[test]
    fn selecting_a_running_lead_reads_its_messages_and_shows_them() {
        let mut rt = runtime("lead-docs");
        let list = rt.state.actions.reads().iter().find(|c| c.method == "message.list").cloned().expect("message.list");
        assert_eq!(list.params, json!({"session_id": "lead-docs"}));
        assert_eq!(rt.state.transcript.as_ref().map(|t| t.scopes()).as_deref(), Some("session:lead-docs,session:chief-topics"));
        let messages: crate::api::Messages = serde_json::from_value(json!({"messages": [
            {"id": "d1", "role": "assistant", "session_id": "lead-docs", "created_at": 1, "parts": [
                {"type": "tool_call", "data": {"id": "c1", "name": "view", "input": "{\"file_path\":\"plans/serve.md\"}", "finished": true}}]}
        ]}))
        .unwrap();
        feed(&mut rt, vec![Update::Messages { lead: "lead-docs".into(), messages: messages.messages }]);
        assert!(texts(&rt).iter().any(|t| t == "view plans/serve.md"));
        rt.state.select(Some(Target::Question(41)));
        rt.frame(1.0 / 60.0);
        assert!(rt.state.transcript.is_none(), "moving away lets the session go");
    }

    #[test]
    fn a_failed_leads_headline_is_its_results_first_line() {
        let model = crate::fixture::model();
        let lead = model.lead("lead-decay").unwrap();
        assert_eq!(crate::model::headline(lead), "go test ./bank/decay/... failed to build");
        let mut quiet = lead.clone();
        quiet.result = "\n  \n".into();
        assert_eq!(crate::model::headline(&quiet), "Apply the daily eucoin decay");
    }
}
