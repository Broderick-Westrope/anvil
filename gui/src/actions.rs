//! Calls. A send the lead acts on is held on the client for [`HOLD`] seconds with an undo
//! toast, then goes out on a thread of its own that makes the `POST /v1/call/{method}`; reads
//! (`usage.summary`) go out the same way at once. Results come back down the update channel like
//! stream news, so the UI thread never blocks on a socket and a slow call delays no other.
//! While a send is held or in flight its row leaves the queue; undo or a refusal brings it back,
//! and a success keeps it hidden until the server's events drop it (or [`SENT_FOR`] passes).

use std::collections::BTreeSet;
use std::sync::mpsc::Sender;

use rune::Waker;
use serde::de::DeserializeOwned;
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

/// Where calls go: a short-lived thread each, live, or a list tests and fixtures read.
pub enum Outbox {
    Live { updates: Sender<Update>, waker: Waker },
    Capture(Vec<Call>),
}

impl Outbox {
    /// Runs `call` on its own thread and sends what `finish` makes of the reply, waking the UI;
    /// false when no thread could start.
    fn run<T: DeserializeOwned>(&self, call: Call, finish: impl FnOnce(Result<T, String>) -> Option<Update> + Send + 'static) -> bool {
        let Outbox::Live { updates, waker } = self else { return true };
        let (updates, waker) = (updates.clone(), waker.clone());
        std::thread::Builder::new()
            .name(format!("anvil-gui-{}", call.method))
            .spawn(move || {
                let reply = Client::new(&call.socket, client_id()).call::<T>(&call.method, &call.params).map_err(|err| err.to_string());
                if let Some(update) = finish(reply)
                    && updates.send(update).is_ok()
                {
                    waker();
                }
            })
            .is_ok()
    }
}

#[derive(Clone, Copy, Debug, PartialEq)]
pub enum Phase {
    Held { due: f64 },
    InFlight,
}

/// A send that hasn't been answered yet. `dock` is the dock as it was, for undo to put back;
/// `parts` is what its toast says while it is held.
pub struct Action {
    pub id: u64,
    pub target: Target,
    pub handle: String,
    pub call: Call,
    pub phase: Phase,
    pub dock: Dock,
    parts: Vec<(String, Ink)>,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Ink {
    Plain,
    Strong,
    Quiet,
}

/// A message over the focus sheet; `undo` names the held send `z` takes back.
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
    /// A message with no undo (`say`, a refusal), shown below the held send's toast.
    notice: Option<Toast>,
}

impl Actions {
    pub fn new(outbox: Outbox) -> Actions {
        Actions { outbox, next_id: 1, pending: Vec::new(), sent: Vec::new(), reads: Vec::new(), notice: None }
    }

    pub fn set_outbox(&mut self, outbox: Outbox) {
        self.outbox = outbox;
    }

    /// The calls a capturing outbox has taken, oldest first.
    pub fn captured(&self) -> &[Call] {
        match &self.outbox {
            Outbox::Capture(calls) => calls,
            Outbox::Live { .. } => &[],
        }
    }

    /// Reads a capturing outbox has taken, oldest first.
    pub fn reads(&self) -> &[Call] {
        &self.reads
    }

    /// A read that needs no hold, such as `usage.summary`: sent straight away.
    pub fn read(&mut self, call: Call) {
        match &self.outbox {
            Outbox::Live { .. } => {
                self.outbox.run::<UsageSummary>(call, |reply| reply.ok().map(Update::Usage));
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
        self.pending.push(Action { id, target, handle, call, phase: Phase::Held { due }, dock, parts });
        id
    }

    pub fn say(&mut self, text: impl Into<String>, clock: f64) {
        self.notice = Some(Toast { parts: vec![(text.into(), Ink::Plain)], undo: None, until: clock + TOAST_FOR });
    }

    fn newest_held(&self) -> Option<usize> {
        self.pending.iter().enumerate().filter(|(_, a)| matches!(a.phase, Phase::Held { .. })).max_by_key(|(_, a)| a.id).map(|(at, _)| at)
    }

    /// The newest held send's toast, with Undo; up while any send is held.
    pub fn held_toast(&self) -> Option<Toast> {
        let action = &self.pending[self.newest_held()?];
        let Phase::Held { due } = action.phase else { return None };
        Some(Toast { parts: action.parts.clone(), undo: Some(action.id), until: due })
    }

    /// The message with no undo, if one is up.
    pub fn notice(&self) -> Option<&Toast> {
        self.notice.as_ref()
    }

    /// What shows over the sheet, top first: the held send's toast, then any message.
    pub fn toasts(&self) -> Vec<Toast> {
        self.held_toast().into_iter().chain(self.notice.clone()).collect()
    }

    /// Takes back the newest send still held, whatever message shows.
    pub fn undo(&mut self, clock: f64) -> Option<Action> {
        let Some(at) = self.newest_held() else {
            self.say("Nothing to undo", clock);
            return None;
        };
        self.say("Undone", clock);
        Some(self.pending.remove(at))
    }

    /// Sends what is due to the endpoint that holds its target now, dropping it with a message
    /// when the target no longer waits for an answer; drops expired toasts and sent rows the server has moved on from, and
    /// returns whether anything visible changed and when to look again.
    pub fn tick(&mut self, clock: f64, model: &Model) -> (bool, Option<f64>) {
        let mut changed = false;
        let mut refused = Vec::new();
        let mut dropped = Vec::new();
        for action in &mut self.pending {
            let Phase::Held { due } = action.phase else { continue };
            if due > clock {
                continue;
            }
            changed = true;
            let id = action.id;
            let socket = model.awaits_answer(&action.target).then(|| model.socket_for(&action.target)).flatten();
            let Some(socket) = socket else {
                let host_left = !model.hosts.values().any(|h| h.endpoint.socket == action.call.socket);
                let why = if host_left {
                    format!("{}'s host stopped; nothing was sent", action.handle)
                } else {
                    format!("{} was answered elsewhere", action.handle)
                };
                dropped.push((id, why));
                continue;
            };
            action.call.socket = socket;
            action.phase = Phase::InFlight;
            match &mut self.outbox {
                Outbox::Capture(calls) => calls.push(action.call.clone()),
                live => {
                    let started = live.run::<Value>(action.call.clone(), move |reply| Some(Update::Sent { id, result: reply.map(|_| ()) }));
                    if !started {
                        refused.push(id);
                    }
                }
            }
        }
        for (id, why) in dropped {
            self.pending.retain(|a| a.id != id);
            self.say(why, clock);
        }
        for id in refused {
            changed |= self.settle(id, Err("couldn't start the call".into()), clock);
        }
        if self.notice.as_ref().is_some_and(|t| t.until <= clock) {
            self.notice = None;
            changed = true;
        }
        let before = self.sent.len();
        self.sent.retain(|sent| model.awaits_answer(&sent.target) && clock - sent.at < SENT_FOR);
        changed |= self.sent.len() != before;

        let wake = self
            .pending
            .iter()
            .filter_map(|a| if let Phase::Held { due } = a.phase { Some(due) } else { None })
            .chain(self.notice.as_ref().map(|t| t.until))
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
                self.notice = Some(Toast {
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
        Call {
            socket: "/tmp/anvil-fixture/chief.sock".into(),
            method: "permission.answer".into(),
            params: json!({"id": id, "decision": "deny"}),
        }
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
        assert!(actions.toasts().is_empty(), "the undo toast ends with the hold");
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
        assert_eq!(actions.notice().unwrap().text(), "Nothing to undo");
    }

    #[test]
    fn a_refusal_brings_the_row_back_with_its_reason() {
        let model = crate::fixture::model();
        let mut actions = Actions::new(Outbox::Capture(Vec::new()));
        let id = held(&mut actions, "perm-1", 0.0);
        actions.tick(5.0, &model);
        assert!(actions.settle(id, Err("already_resolved: another client answered first".into()), 6.0));
        assert!(actions.hidden().is_empty());
        assert_eq!(actions.notice().unwrap().text(), "Not sent to @a: already_resolved: another client answered first");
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
