//! The selected lead's live side: following its session (and its chief's, for the lead's own
//! call) while its sheet shows specialists and trace, steer receipts, and `lead.mark_viewed`.

use std::sync::atomic::Ordering;

use serde_json::{Value, json};

use crate::actions::{Action, Call, Read};
use crate::api::{LeadMessageResult, Message};
use crate::app::{State, now_ms};
use crate::live;
use crate::model::Target;
use crate::transcript::{self, Receipt, Transcript};
use crate::wire::StreamMsg;

/// Receipts kept, across leads.
const RECEIPTS: usize = 16;

impl State {
    /// The wall clock, Unix ms: the real one live, the fixture's otherwise.
    fn wall(&self) -> i64 {
        if self.data_dir.is_some() { now_ms() } else { self.now }
    }

    /// The selected lead whose sheet shows its session: working, idle or stopped.
    fn followed_lead(&self) -> Option<(String, String)> {
        let Some(Target::Lead(id)) = &self.selected else { return None };
        let lead = self.model.lead(id)?;
        matches!(lead.display_state.as_str(), "working" | "idle" | "interrupted")
            .then(|| (lead.session_id.clone(), lead.chief_session_id.clone()))
    }

    /// Keeps exactly the selected lead's session followed: reads its messages and opens its
    /// stream when the selection moves to it, and stops the stream when it moves away.
    pub fn follow_selected(&mut self) {
        let want = self.followed_lead();
        if self.transcript.as_ref().map(|t| &t.lead) == want.as_ref().map(|(lead, _)| lead) {
            return;
        }
        if let Some(stop) = self.follower.take() {
            stop.store(true, Ordering::Relaxed);
        }
        self.transcript = None;
        let Some((lead, chief)) = want else { return };
        let transcript = Transcript::new(&lead, &chief);
        let target = Target::Lead(lead.clone());
        if let Some(socket) = self.model.socket_for(&target) {
            let call = Call { socket: socket.clone(), method: "message.list".into(), params: json!({"session_id": lead}) };
            self.actions.read(call, Read::Messages(lead.clone()));
            if let Some((updates, waker)) = &self.live {
                self.follower = Some(live::follow_session(&socket, transcript.scopes(), lead.clone(), updates.clone(), waker.clone()));
            }
        }
        self.transcript = Some(transcript);
    }

    pub fn messages_arrived(&mut self, lead: &str, messages: Vec<Message>) {
        if let Some(t) = self.transcript.as_mut().filter(|t| t.lead == lead) {
            t.set_messages(messages);
        }
    }

    pub fn session_news(&mut self, lead: &str, msg: &StreamMsg) {
        let Some(t) = self.transcript.as_mut().filter(|t| t.lead == lead) else { return };
        if let Some(call) = t.apply(msg) {
            transcript::deliver(&mut self.receipts, &call);
        }
    }

    /// A held send went through: a steer the lead took gets a receipt; one its chief took instead
    /// gets a toast.
    pub fn sent(&mut self, action: Action, reply: Value) {
        let (Some(text), Target::Lead(lead)) = (action.steer, &action.target) else { return };
        let result: LeadMessageResult = serde_json::from_value(reply).unwrap_or_default();
        if result.delivered == "chief" {
            self.actions.say(format!("Sent to the chief about {}", action.handle), self.clock);
            return;
        }
        self.receipts.push(Receipt { lead: lead.clone(), text, at: self.wall(), delivered: false });
        let excess = self.receipts.len().saturating_sub(RECEIPTS);
        self.receipts.drain(..excess);
        if let Some(call) = self.transcript.as_ref().filter(|t| &t.lead == lead).and_then(|t| t.lead_call.clone()) {
            transcript::deliver(&mut self.receipts, &call);
        }
    }

    /// Marks the selected lead viewed once while it shows unseen; the server's `lead.changed`
    /// clears its dot.
    pub fn mark_viewed(&mut self) {
        let model = &self.model;
        self.viewing.retain(|id| model.lead(id).is_some_and(|lead| lead.unseen));
        let Some(Target::Lead(id)) = &self.selected else { return };
        let Some(lead) = self.model.lead(id).filter(|lead| lead.unseen) else { return };
        if self.viewing.contains(id) {
            return;
        }
        let Some(socket) = self.model.socket_for(&Target::Lead(id.clone())) else { return };
        let call = Call { socket, method: "lead.mark_viewed".into(), params: json!({"session_id": lead.session_id}) };
        self.viewing.insert(id.clone());
        self.actions.read(call, Read::MarkViewed(id.clone()));
    }

    /// The selected lead's steer receipts, newest last, at most four.
    pub fn receipts_for(&self, lead: &str) -> Vec<&Receipt> {
        let mine: Vec<&Receipt> = self.receipts.iter().filter(|r| r.lead == lead).collect();
        mine[mine.len().saturating_sub(4)..].to_vec()
    }
}
