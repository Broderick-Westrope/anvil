//! Writes. A send the lead acts on is held on the client for [`HOLD`] seconds with an undo
//! toast, then goes to a worker thread that makes the `POST /v1/call/{method}`; the result comes
//! back down the update channel like stream news, so the UI thread never blocks on a socket.
//! While a send is held or in flight its row leaves the queue; undo or a refusal brings it back,
//! and a success keeps it hidden until the server's events drop it (or [`SENT_FOR`] passes).

use std::collections::BTreeSet;
use std::sync::mpsc::{self, Sender};

use rune::Waker;
use serde_json::Value;

use crate::api::UsageSummary;
use crate::app::Dock;
use crate::model::{Model, Target, Update};
use crate::wire::Client;

/// Seconds a send waits on the client before it goes out.
pub const HOLD: f64 = 5.0;
/// Seconds a toast without undo stays up.
const TOAST_FOR: f64 = 3.2;
/// Seconds a refusal's toast stays up.
const REFUSAL_FOR: f64 = 6.0;
/// Seconds a sent row stays hidden when the server never says it changed.
pub const SENT_FOR: f64 = 30.0;

/// The client ID every request from this process carries.
pub fn client_id() -> String {
    format!("anvil-gui-{}", std::process::id())
}

/// One `POST /v1/call/{method}` to the endpoint at `socket`.
#[derive(Clone, Debug, PartialEq)]
pub struct Call {
    pub socket: String,
    pub method: String,
    pub params: Value,
}

pub enum Job {
    /// A held send, once its hold ends; its result comes back as [`Update::Sent`].
    Send { id: u64, call: Call },
    /// `usage.summary`, read straight away; its result comes back as [`Update::Usage`].
    Usage(Call),
}

/// Where calls go once their hold ends: the worker thread, or a list tests and fixtures read.
pub enum Outbox {
    Worker(Sender<Job>),
    Capture(Vec<Call>),
}

/// Starts the worker; each result comes back as [`Update::Sent`] and the waker fires.
pub fn start(updates: Sender<Update>, waker: Waker) -> Sender<Job> {
    let (jobs, rx) = mpsc::channel::<Job>();
    let client_id = client_id();
    let _ = std::thread::Builder::new().name("anvil-gui-calls".into()).spawn(move || {
        while let Ok(job) = rx.recv() {
            let update = match job {
                Job::Send { id, call } => {
                    let client = Client::new(&call.socket, &client_id);
                    let result = client.call::<Value>(&call.method, &call.params).map(|_| ()).map_err(|err| err.to_string());
                    Update::Sent { id, result }
                }
                Job::Usage(call) => match Client::new(&call.socket, &client_id).call::<UsageSummary>(&call.method, &call.params) {
                    Ok(summary) => Update::Usage(summary),
                    Err(_) => continue,
                },
            };
            if updates.send(update).is_err() {
                return;
            }
            waker();
        }
    });
    jobs
}

#[derive(Clone, Copy, Debug, PartialEq)]
pub enum Phase {
    Held { due: f64 },
    InFlight,
}

/// A send that hasn't been answered yet. `dock` is the dock as it was, for undo to put back.
pub struct Action {
    pub id: u64,
    pub target: Target,
    pub handle: String,
    pub call: Call,
    pub phase: Phase,
    pub dock: Dock,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Ink {
    Plain,
    Strong,
    Quiet,
}

/// The message at the foot of the focus sheet; `undo` names the held send `z` takes back.
#[derive(Clone, Debug, PartialEq)]
pub struct Toast {
    pub parts: Vec<(String, Ink)>,
    pub undo: Option<u64>,
    pub until: f64,
}

impl Toast {
    pub fn text(&self) -> String {
        self.parts.iter().map(|(part, _)| part.as_str()).collect()
    }
}

struct Sent {
    target: Target,
    at: f64,
}

pub struct Actions {
    outbox: Outbox,
    next_id: u64,
    pending: Vec<Action>,
    sent: Vec<Sent>,
    /// Reads a capturing outbox took instead of sending.
    reads: Vec<Call>,
    pub toast: Option<Toast>,
}

impl Actions {
    pub fn new(outbox: Outbox) -> Actions {
        Actions { outbox, next_id: 1, pending: Vec::new(), sent: Vec::new(), reads: Vec::new(), toast: None }
    }

    pub fn set_outbox(&mut self, outbox: Outbox) {
        self.outbox = outbox;
    }

    /// The calls a capturing outbox has taken, oldest first.
    pub fn captured(&self) -> &[Call] {
        match &self.outbox {
            Outbox::Capture(calls) => calls,
            Outbox::Worker(_) => &[],
        }
    }

    /// Reads a capturing outbox has taken, oldest first.
    pub fn reads(&self) -> &[Call] {
        &self.reads
    }

    /// A read that needs no hold, such as `usage.summary`: sent straight away.
    pub fn read(&mut self, call: Call) {
        match &mut self.outbox {
            Outbox::Worker(jobs) => {
                let _ = jobs.send(Job::Usage(call));
            }
            Outbox::Capture(_) => self.reads.push(call),
        }
    }

    pub fn pending(&self) -> &[Action] {
        &self.pending
    }

    /// Rows the queue leaves out: sends held, in flight, or sent and not yet dropped.
    pub fn hidden(&self) -> BTreeSet<Target> {
        self.pending.iter().map(|a| a.target.clone()).chain(self.sent.iter().map(|s| s.target.clone())).collect()
    }

    /// Holds `call` until `clock + HOLD`, showing `parts` with Undo.
    pub fn hold(&mut self, target: Target, handle: String, call: Call, parts: Vec<(String, Ink)>, dock: Dock, clock: f64) -> u64 {
        let id = self.next_id;
        self.next_id += 1;
        let due = clock + HOLD;
        self.pending.push(Action { id, target, handle, call, phase: Phase::Held { due }, dock });
        self.toast = Some(Toast { parts, undo: Some(id), until: due });
        id
    }

    pub fn say(&mut self, text: impl Into<String>, clock: f64) {
        self.toast = Some(Toast { parts: vec![(text.into(), Ink::Plain)], undo: None, until: clock + TOAST_FOR });
    }

    /// Takes back the send the toast offers to undo, while it is still held.
    pub fn undo(&mut self, clock: f64) -> Option<Action> {
        let id = self.toast.as_ref().and_then(|t| t.undo);
        let at = self.pending.iter().position(|a| Some(a.id) == id && matches!(a.phase, Phase::Held { .. }));
        let Some(at) = at else {
            self.say("Nothing to undo", clock);
            return None;
        };
        self.say("Undone", clock);
        Some(self.pending.remove(at))
    }

    /// Sends what is due, drops expired toasts and sent rows the server has moved on from, and
    /// returns whether anything visible changed and when to look again.
    pub fn tick(&mut self, clock: f64, model: &Model) -> (bool, Option<f64>) {
        let mut changed = false;
        let mut refused = Vec::new();
        for action in &mut self.pending {
            let Phase::Held { due } = action.phase else { continue };
            if due > clock {
                continue;
            }
            action.phase = Phase::InFlight;
            match &mut self.outbox {
                Outbox::Worker(jobs) => {
                    if jobs.send(Job::Send { id: action.id, call: action.call.clone() }).is_err() {
                        refused.push(action.id);
                    }
                }
                Outbox::Capture(calls) => calls.push(action.call.clone()),
            }
        }
        for id in refused {
            changed |= self.settle(id, Err("the call worker stopped".into()), clock);
        }
        if self.toast.as_ref().is_some_and(|t| t.until <= clock) {
            self.toast = None;
            changed = true;
        }
        let before = self.sent.len();
        self.sent.retain(|sent| model.awaits_answer(&sent.target) && clock - sent.at < SENT_FOR);
        changed |= self.sent.len() != before;

        let wake = self
            .pending
            .iter()
            .filter_map(|a| if let Phase::Held { due } = a.phase { Some(due) } else { None })
            .chain(self.toast.as_ref().map(|t| t.until))
            .chain(self.sent.iter().map(|s| s.at + SENT_FOR))
            .min_by(f64::total_cmp);
        (changed, wake)
    }

    /// A call's result. A success keeps the row hidden until the server drops it; a refusal
    /// brings it back with the reason in the toast.
    pub fn settle(&mut self, id: u64, result: Result<(), String>, clock: f64) -> bool {
        let Some(at) = self.pending.iter().position(|a| a.id == id) else { return false };
        let action = self.pending.remove(at);
        match result {
            Ok(()) => self.sent.push(Sent { target: action.target, at: clock }),
            Err(why) => {
                self.toast = Some(Toast {
                    parts: vec![("Not sent to ".into(), Ink::Plain), (action.handle, Ink::Strong), (format!(": {why}"), Ink::Plain)],
                    undo: None,
                    until: clock + REFUSAL_FOR,
                });
            }
        }
        true
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn call(id: &str) -> Call {
        Call { socket: "/tmp/s.sock".into(), method: "permission.answer".into(), params: json!({"id": id, "decision": "deny"}) }
    }

    fn held(actions: &mut Actions, id: &str, clock: f64) -> u64 {
        actions.hold(Target::Permission(id.into()), "@a".into(), call(id), vec![("Denied".into(), Ink::Plain)], Dock::default(), clock)
    }

    #[test]
    fn a_held_send_goes_out_when_its_hold_ends_and_hides_its_row_meanwhile() {
        let model = crate::fixture::model();
        let mut actions = Actions::new(Outbox::Capture(Vec::new()));
        held(&mut actions, "perm-1", 10.0);
        assert!(actions.hidden().contains(&Target::Permission("perm-1".into())));
        assert_eq!(actions.tick(14.9, &model), (false, Some(15.0)));
        assert!(actions.captured().is_empty());
        actions.tick(15.0, &model);
        assert_eq!(actions.captured(), &[call("perm-1")]);
        assert_eq!(actions.pending()[0].phase, Phase::InFlight);
        assert!(actions.toast.is_none(), "the undo toast ends with the hold");
    }

    #[test]
    fn undo_within_the_hold_sends_nothing_and_brings_the_row_back() {
        let model = crate::fixture::model();
        let mut actions = Actions::new(Outbox::Capture(Vec::new()));
        held(&mut actions, "perm-1", 0.0);
        let undone = actions.undo(2.0).expect("held");
        assert_eq!(undone.target, Target::Permission("perm-1".into()));
        actions.tick(10.0, &model);
        assert!(actions.captured().is_empty());
        assert!(actions.hidden().is_empty());
        assert!(actions.undo(10.0).is_none());
        assert_eq!(actions.toast.as_ref().unwrap().text(), "Nothing to undo");
    }

    #[test]
    fn a_refusal_brings_the_row_back_with_its_reason() {
        let model = crate::fixture::model();
        let mut actions = Actions::new(Outbox::Capture(Vec::new()));
        let id = held(&mut actions, "perm-1", 0.0);
        actions.tick(5.0, &model);
        assert!(actions.settle(id, Err("already_resolved: another client answered first".into()), 6.0));
        assert!(actions.hidden().is_empty());
        assert_eq!(actions.toast.as_ref().unwrap().text(), "Not sent to @a: already_resolved: another client answered first");
    }

    #[test]
    fn a_sent_row_stays_hidden_until_the_server_drops_it_or_time_runs_out() {
        let mut model = crate::fixture::model();
        let mut actions = Actions::new(Outbox::Capture(Vec::new()));
        let first = held(&mut actions, "perm-1", 0.0);
        let second = held(&mut actions, "perm-2", 0.0);
        actions.tick(5.0, &model);
        actions.settle(first, Ok(()), 5.5);
        actions.settle(second, Ok(()), 5.5);
        assert_eq!(actions.hidden().len(), 2);

        let resolved = crate::api::Event {
            kind: "permission.resolved".into(),
            key: "permission:perm-1".into(),
            data: json!({"request_id": "perm-1", "outcome": "denied"}),
            ..Default::default()
        };
        model.apply_event("chief", resolved);
        actions.tick(6.0, &model);
        assert_eq!(actions.hidden(), BTreeSet::from([Target::Permission("perm-2".into())]));
        actions.tick(5.5 + SENT_FOR, &model);
        assert!(actions.hidden().is_empty());
    }
}
