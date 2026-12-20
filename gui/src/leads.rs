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
