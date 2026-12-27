//! The selected lead's live side: once a selection has held for [`DWELL`], read its messages
//! and follow its session (and its chief's, for the lead's own call) while its sheet shows
//! specialists and trace; and steer receipts. Marking viewed is `home`'s, on its own second.

use serde_json::{Value, json};

use crate::actions::{Action, Call, Read, SendKind};
use crate::api::{DisplayState, Lead, LeadMessageResult};
use crate::app::{State, now_ms};
use crate::live::{Follow, Sessions, Stream};
use crate::model::{self, Target};
use crate::transcript::{self, Receipt, SessionNews, SlimMessage, Transcript};

/// How long a selection holds before it reads or follows anything, seconds: moving
/// through the queue with `j` touches nothing on the way.
pub const DWELL: f64 = 0.4;
/// Receipts kept, across leads.
const RECEIPTS: usize = 16;

/// A lead's brief as read for its card, shown when the host doesn't say what Brodie asked.
#[derive(Clone, Debug, PartialEq)]
pub enum Brief {
    /// `message.list_user` is out, for the selection made at this clock time.
    Reading(f64),
    /// The read for the selection made at this clock time failed or found no brief.
    Missing(f64),
    Found(String),
}

/// The selected lead's session, while its sheet shows its specialists and trace, and the
/// stream that follows it.
#[derive(Default)]
pub struct Followed {
    transcript: Option<Transcript>,
    follower: Option<Follow>,
}

impl Followed {
    /// Following nothing yet, with `transcript` already loaded.
    pub fn with(transcript: Transcript) -> Followed {
        Followed { transcript: Some(transcript), follower: None }
    }

    #[cfg(test)]
    pub fn transcript(&self) -> Option<&Transcript> {
        self.transcript.as_ref()
    }

    /// The transcript, when it is `lead`'s.
    pub fn of(&self, lead: &str) -> Option<&Transcript> {
        self.transcript.as_ref().filter(|t| t.lead == lead)
    }

    pub fn of_mut(&mut self, lead: &str) -> Option<&mut Transcript> {
        self.transcript.as_mut().filter(|t| t.lead == lead)
    }

    /// Whether `lead`'s stream is open.
    pub fn following(&self, lead: &str) -> bool {
        self.of(lead).is_some() && self.follower.is_some()
    }

    /// Lets the session go: closes its stream and drops its transcript.
    fn close(&mut self, sessions: &mut Sessions) {
        if let Some(follow) = self.follower.take() {
            sessions.close(follow);
        }
        self.transcript = None;
    }
}

impl State {
    /// The wall clock, Unix ms: the real one live, the fixture's otherwise.
    pub fn wall(&self) -> i64 {
        if self.data_dir.is_some() { now_ms() } else { self.now }
    }

    /// The selection has held long enough for side effects.
    pub fn dwelt(&self) -> bool {
        self.clock - self.chosen_at >= DWELL
    }

    /// The selected lead whose sheet shows its session: working, waiting, idle or stopped, on its
    /// own page or its question's (`ask_chief` doesn't block, so a lead works on while its question
    /// stands in for it in the queue).
    pub(crate) fn followed_lead(&self) -> Option<(String, String)> {
        let lead = match &self.selected {
            Some(Target::Lead(id)) => self.model.lead(id)?,
            Some(Target::Question(_)) => self.page_lead()?,
            _ => return None,
        };
        matches!(lead.display_state, DisplayState::Working | DisplayState::Waiting | DisplayState::Idle | DisplayState::Interrupted)
            .then(|| (lead.session_id.clone(), lead.chief_session_id.clone()))
    }

    /// What Brodie asked that started `lead`, or its brief when the host doesn't say
    /// ([`model::asked_or_brief`]).
    pub fn asked_or_brief_line(&self, lead: &Lead) -> String {
        let brief = match self.briefs.get(&lead.session_id) {
            Some(Brief::Found(brief)) => Some(brief.as_str()),
            _ => None,
        };
        model::asked_or_brief(lead, brief)
    }

    /// Reads the brief of the selected card's lead (an open or closed lead's, or a question's or
    /// permission's asker's) from its chief's host once the selection has
    /// held, when the host doesn't say what Brodie asked in a form this GUI knows: once a run
    /// when it's found, and again on a later selection when a read failed or found none.
    pub fn read_brief(&mut self) {
        let Some(target @ (Target::Lead(_) | Target::Question(_) | Target::Closed(_) | Target::Permission(_))) = &self.selected else {
            return;
        };
        let Some((lead, chief)) = self
            .lead_of(target)
            .filter(|lead| model::asked_line(lead).is_none())
            .map(|lead| (lead.session_id.clone(), lead.chief_session_id.clone()))
        else {
            return;
        };
        let read = match self.briefs.get(&lead) {
            Some(Brief::Found(_) | Brief::Reading(_)) => false,
            Some(Brief::Missing(chosen_at)) => *chosen_at != self.chosen_at,
            None => true,
        };
        if !read || !self.dwelt() {
            return;
        }
        let Some(socket) = self.model.chief_socket(&chief) else { return };
        self.actions
            .read(Call { socket, method: "message.list_user".into(), params: json!({"session_id": lead}) }, Read::Brief(lead.clone()));
        self.briefs.insert(lead, Brief::Reading(self.chosen_at));
    }

    /// A lead's brief came back: kept when found; when the read failed or found none, tried
    /// again on a later selection, unless a brief was already found, which it leaves.
    pub fn brief_arrived(&mut self, lead: String, line: Option<String>) -> bool {
        let found = line.filter(|line| !line.is_empty());
        let entry = match (found, self.briefs.get(&lead)) {
            (Some(line), _) => Brief::Found(line),
            (None, Some(Brief::Found(_))) => return false,
            (None, Some(Brief::Reading(chosen_at))) => Brief::Missing(*chosen_at),
            (None, _) => Brief::Missing(self.chosen_at),
        };
        self.briefs.insert(lead, entry);
        true
    }

    /// Forgets the briefs of leads neither the model nor home holds any more.
    pub fn prune_briefs(&mut self) {
        let (model, home) = (&self.model, &self.home);
        self.briefs.retain(|lead, _| model.lead(lead).is_some() || home.lead(lead).is_some());
    }

    /// Keeps exactly the selected lead's session followed. Moving away lets it go at once;
    /// arriving reads its messages once the selection has held, and the stream opens when they
    /// come back (from their cursor). With no endpoint for the lead it tries again next poll.
    pub fn follow_selected(&mut self) {
        let want = self.followed_lead();
        if self.followed.transcript.as_ref().map(|t| &t.lead) != want.as_ref().map(|(lead, _)| lead) {
            self.followed.close(&mut self.sessions);
        }
        let Some((lead, chief)) = want else { return };
        if self.followed.transcript.is_some() || !self.dwelt() {
            return;
        }
        let Some(socket) = self.model.chief_socket(&chief) else { return };
        self.actions
            .read(Call { socket, method: "message.list".into(), params: json!({"session_id": lead}) }, Read::Messages(lead.clone()));
        self.followed.transcript = Some(Transcript::new(&lead, &chief));
    }

    /// `message.list` came back: take its messages and, the first time, open the stream from its
    /// cursor (or from now, when the read failed).
    pub fn messages_arrived(&mut self, lead: &str, seq: Option<String>, messages: Option<Vec<SlimMessage>>) -> bool {
        let Some(t) = self.followed.of_mut(lead) else { return false };
        if let Some(messages) = messages {
            t.set_messages(messages);
        }
        if self.followed.follower.is_none() {
            let socket = self.model.socket_for(&Target::Lead(lead.to_string()));
            if let Some(socket) = socket {
                self.followed.follower = Some(self.sessions.open(&socket, Stream::Lead(lead.to_string()), seq));
            }
        }
        true
    }

    /// Follows `lead`'s stream again from `seq`, when it's followed and `seq` is a cursor.
    pub(crate) fn follow_from(&mut self, lead: &str, seq: &str) {
        if seq.is_empty() || !self.followed.following(lead) {
            return;
        }
        let Some(socket) = self.model.socket_for(&Target::Lead(lead.to_string())) else { return };
        if let Some(follow) = self.followed.follower.take() {
            self.sessions.close(follow);
        }
        self.followed.follower = Some(self.sessions.open(&socket, Stream::Lead(lead.to_string()), Some(seq.to_string())));
    }

    /// News from the stream; true when the sheet shows something new.
    pub fn session_news(&mut self, lead: &str, news: SessionNews) -> bool {
        let timeline = self.timeline_news(lead, &news);
        let Some(t) = self.followed.of_mut(lead) else { return timeline };
        let applied = t.apply(news);
        let mut visible = applied.visible | timeline;
        if let Some(call) = applied.lead_call {
            let before = self.receipts.clone();
            transcript::deliver(&mut self.receipts, &call);
            visible |= before != self.receipts;
        }
        if applied.relist
            && let Some(socket) = self.model.socket_for(&Target::Lead(lead.to_string()))
        {
            self.actions.read(
                Call { socket, method: "message.list".into(), params: json!({"session_id": lead}) },
                Read::Messages(lead.to_string()),
            );
        }
        visible
    }

    /// A held send went through. A message its chief took instead of the lead says so; a steer
    /// the lead took gets a receipt; a stop with nothing to cancel says so.
    pub fn sent(&mut self, action: Action, reply: Value) {
        let Target::Lead(lead) = &action.target else { return };
        match &action.kind {
            SendKind::Message | SendKind::Steer(_) => {
                let result: LeadMessageResult = serde_json::from_value(reply).unwrap_or_default();
                if result.delivered == "chief" {
                    self.actions.say(format!("Sent to the chief about {}", action.handle), self.clock);
                } else if let SendKind::Steer(text) = &action.kind {
                    self.receipts.push(Receipt::queued(lead, text, self.wall()));
                    let excess = self.receipts.len().saturating_sub(RECEIPTS);
                    self.receipts.drain(..excess);
                    if let Some(call) = self.followed.of(lead).and_then(|t| t.lead_call.clone()) {
                        transcript::deliver(&mut self.receipts, &call);
                    }
                }
            }
            SendKind::Cancel => {
                if reply.get("cancelled").and_then(Value::as_bool) == Some(false) {
                    self.actions.say(format!("{} isn't running here", action.handle), self.clock);
                }
            }
            SendKind::Answer | SendKind::Close => {}
        }
    }

    /// Steers no copy of their call listed within a few seconds count as delivered while their
    /// lead still works; returns whether any moved on, and when to look again (Unix ms).
    pub fn age_receipts(&mut self) -> (bool, Option<i64>) {
        let now = self.wall();
        let model = &self.model;
        let moved = transcript::deliver_unseen(&mut self.receipts, now, |lead| {
            model.lead(lead).is_some_and(|l| l.display_state == DisplayState::Working)
        });
        (moved, transcript::next_unseen(&self.receipts))
    }

    /// The selected lead's steer receipts, newest last, at most four.
    pub fn receipts_for(&self, lead: &str) -> Vec<&Receipt> {
        let mine: Vec<&Receipt> = self.receipts.iter().filter(|r| r.lead == lead).collect();
        mine[mine.len().saturating_sub(4)..].to_vec()
    }
}
