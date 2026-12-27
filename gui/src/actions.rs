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

use crate::api::{BranchWindow, DisplayState, Lead, LeadArtifacts, Message, Messages, Question, TurnTicket, UsageSummary};
use crate::app::Dock;
use crate::chat;
use crate::model::{Model, Target, Update};
use crate::transcript;
use crate::wire::{Client, WireError};

/// Seconds a send waits on the client before it goes out.
pub const HOLD: f64 = 5.0;
/// Seconds a toast without undo stays up.
pub const TOAST_FOR: f64 = 3.2;
/// Seconds a refusal's toast stays up.
const REFUSAL_FOR: f64 = 6.0;
/// Seconds a sent row stays hidden when the server never says it changed.
pub const SENT_FOR: f64 = 30.0;
/// Seconds a lead's row stays hidden after a send that moves it on, while its state hasn't
/// changed: a message its chief takes can take a while to act on.
pub const LEAD_SENT_FOR: f64 = 600.0;

fn sent_for(target: &Target) -> f64 {
    if matches!(target, Target::Lead(_)) { LEAD_SENT_FOR } else { SENT_FOR }
}

pub fn queued_answers(prompts: &[String]) -> BTreeSet<Target> {
    let ask = format!("{} (answer to ask q", crate::model::at_handle(crate::model::CHIEF_HANDLE));
    prompts
        .iter()
        .filter_map(|prompt| {
            let quote = chat::split_quote(prompt).0?;
            let (id, _) = quote.strip_prefix(&ask)?.split_once(')')?;
            id.parse().ok().map(Target::Question)
        })
        .collect()
}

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
        self.run_wire(call, move |reply: Result<T, WireError>| finish(reply.map_err(|err| err.to_string())))
    }

    /// [`Outbox::run`] with the wire's error, for a caller that reads the contract's reason.
    fn run_wire<T: DeserializeOwned>(
        &self,
        call: Call,
        finish: impl FnOnce(Result<T, WireError>) -> Option<Update> + Send + 'static,
    ) -> bool {
        let Outbox::Live { updates, waker } = self else { return true };
        let (updates, waker) = (updates.clone(), waker.clone());
        std::thread::Builder::new()
            .name(format!("anvil-gui-{}", call.method))
            .spawn(move || {
                let reply = Client::new(&call.socket, client_id()).call::<T>(&call.method, &call.params);
                if let Some(update) = finish(reply)
                    && updates.send(update).is_ok()
                {
                    waker();
                }
            })
            .is_ok()
    }
}

/// How long the launch waits after opening the folder before the link: Revu's URI handler drops
/// a link unless a window already holds the folder, and `open` returns before that window
/// exists. `revu open` does the same two steps with `code`.
pub const FOLDER_WAIT: std::time::Duration = std::time::Duration::from_millis(1500);

/// The commands that open `folder` in VS Code and then `url`, by absolute path, since a launched
/// app's `PATH` holds only the system dirs. Refuses a folder that isn't an absolute path.
pub fn launch_commands(folder: &str, url: &str) -> Result<[Vec<String>; 2], String> {
    if !std::path::Path::new(folder).is_absolute() {
        return Err(format!("{folder:?} isn't an absolute path"));
    }
    let open = |args: &[&str]| std::iter::once("/usr/bin/open").chain(args.iter().copied()).map(String::from).collect();
    Ok([open(&["-b", "com.microsoft.VSCode", "--", folder]), open(&[url])])
}

#[cfg(target_os = "macos")]
fn run_command(argv: &[String]) -> Result<(), String> {
    let out = std::process::Command::new(&argv[0]).args(&argv[1..]).output().map_err(|err| format!("{}: {err}", argv[0]))?;
    if out.status.success() {
        return Ok(());
    }
    let stderr = String::from_utf8_lossy(&out.stderr);
    Err(stderr.lines().map(str::trim).find(|line| !line.is_empty()).map_or_else(|| format!("open {}", out.status), String::from))
}

#[cfg(target_os = "macos")]
fn launch_now(folder: &str, url: &str) -> Result<(), String> {
    let [open_folder, open_link] = launch_commands(folder, url)?;
    run_command(&open_folder)?;
    std::thread::sleep(FOLDER_WAIT);
    run_command(&open_link)
}

#[cfg(not(target_os = "macos"))]
fn launch_now(_folder: &str, _url: &str) -> Result<(), String> {
    Err("Review in Revu works on macOS only".into())
}

pub fn open_file_command(path: &std::path::Path, reveal: bool) -> Vec<String> {
    let mut argv = vec!["/usr/bin/open".to_string()];
    if reveal {
        argv.push("-R".into());
    }
    argv.extend(["--".to_string(), path.display().to_string()]);
    argv
}

/// Opens `path` with `run`, or shows it in Finder when `reveal`; when no app takes it, shows it
/// in Finder instead. The error is the whole message to show.
pub fn open_or_reveal(path: &std::path::Path, reveal: bool, mut run: impl FnMut(&[String]) -> Result<(), String>) -> Result<(), String> {
    let name = crate::paths::file_name(path);
    let couldnt = |why: String| format!("Couldn't open {name}: {why}");
    let Err(why) = run(&open_file_command(path, reveal)) else { return Ok(()) };
    if reveal {
        return Err(couldnt(why));
    }
    run(&open_file_command(path, true)).map_err(couldnt)?;
    Err(format!("No app opened {name}, so it's shown in Finder"))
}

#[cfg(target_os = "macos")]
fn open_file_now(path: &std::path::Path, reveal: bool) -> Result<(), String> {
    open_or_reveal(path, reveal, run_command)
}

#[cfg(not(target_os = "macos"))]
fn open_file_now(path: &std::path::Path, _reveal: bool) -> Result<(), String> {
    Err(format!("Couldn't open {}: opening files works on macOS only", crate::paths::file_name(path)))
}

#[derive(Clone, Copy, Debug, PartialEq)]
pub enum Phase {
    Held { due: f64 },
    InFlight,
}

/// What a send is, for what its reply means.
#[derive(Clone, Debug, PartialEq)]
pub enum SendKind {
    /// An answer to a question or a permission.
    Answer,
    /// A `lead.message` that isn't a steer: Retry, Resume, feedback.
    Message,
    /// A steer, with its text for the receipt.
    Steer(String),
    /// `subagent.cancel`.
    Cancel,
    /// `lead.close`.
    Close,
}

/// What a send is before it is held: its call, who it's about, what its toast says, the dock as
/// it was (for undo to put back), whether its row leaves the queue meanwhile (an answer does; a
/// steer or a stop stays on its lead), what kind of send it is, the lead states it assumes (it
/// is dropped when the lead has moved on by the time it is due), and the lead's state now.
pub struct Hold {
    pub target: Target,
    pub handle: String,
    pub call: Call,
    pub parts: Vec<(String, Ink)>,
    pub dock: Dock,
    pub hides: bool,
    pub kind: SendKind,
    pub expect: &'static [DisplayState],
    pub state: Option<DisplayState>,
    pub ask: bool,
}

/// A send that hasn't been answered yet.
pub struct Action {
    pub id: u64,
    pub target: Target,
    pub handle: String,
    pub call: Call,
    pub phase: Phase,
    pub dock: Dock,
    pub hides: bool,
    pub kind: SendKind,
    expect: &'static [DisplayState],
    state: Option<DisplayState>,
    parts: Vec<(String, Ink)>,
    ask: bool,
}

/// A read that needs no hold, and what its reply becomes.
#[derive(Clone, Debug, PartialEq)]
pub enum Read {
    Usage,
    /// `message.list` for a lead's session.
    Messages(String),
    /// `message.list_user` for a lead's brief.
    Brief(String),
    /// `lead.artifacts` for a closed lead's Touched section and PR chips.
    Artifacts(String),
    /// `message.branch_path` for a lead's timeline: its newest window, or the one `before` a
    /// message.
    Timeline {
        lead: String,
        before: Option<String>,
    },
    /// `message.branch_path` for a window of subagent call `call`'s messages in a specialist's
    /// session, which its task row in a lead's timeline opens to: the newest, or the one `before`
    /// a message.
    Steps {
        lead: String,
        session: String,
        call: String,
        before: Option<String>,
    },
    /// `message.get` for a trimmed message of a lead's timeline.
    Whole {
        lead: String,
        id: String,
    },
    /// `lead.mark_viewed` for a lead at an activity time: the server's `lead.changed` clears the
    /// dot, and a failure comes back (the contract's reason, such as `forbidden`) so the mark is
    /// tried again.
    MarkViewed((String, i64)),
    /// `message.branch_path` for the chief's session, ending at `leaf`.
    ChiefMessages {
        chief: String,
        leaf: String,
    },
    /// `turn.submit` to the chief: not held, as the mock doesn't hold chief messages. `local`
    /// names the prompt shown at once, `prompt` what was sent.
    Turn {
        local: String,
        prompt: String,
        files: Vec<crate::attachments::Attachment>,
    },
    /// `question.list` for the Chief handled fold.
    Handled,
    /// `lead.list` with the closed leads home lists.
    Home,
    Known,
    /// `lead.list` with closed leads, to name cost rows.
    CostNames,
    /// `client.presence` for the chief; its reply, failed or not, comes back.
    ChiefPresence,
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
    /// A lead's state when it was sent: its row comes back once that changes.
    state: Option<DisplayState>,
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
    /// Targets whose held send went out since the last `take_went_out`.
    went_out: Vec<Target>,
    launched: Vec<String>,
    /// `keeps_apps_shut`: opens and launches are logged and recorded in `launched`, never run.
    no_open: bool,
}

/// Whether the GUI should keep other apps shut: `ANVIL_GUI_NO_OPEN` (`1` on, `0` off), else on
/// when an agent's shell started it (`ANVIL=1`), since anything it opens lands on Brodie's desktop.
pub fn keeps_apps_shut(var: impl Fn(&str) -> Option<String>) -> bool {
    match var("ANVIL_GUI_NO_OPEN").as_deref().map(str::trim) {
        Some("1" | "true") => true,
        Some("0" | "false") => false,
        _ => var("ANVIL").as_deref() == Some("1"),
    }
}

impl Actions {
    pub fn new(outbox: Outbox) -> Actions {
        Actions {
            outbox,
            next_id: 1,
            pending: Vec::new(),
            sent: Vec::new(),
            reads: Vec::new(),
            notice: None,
            went_out: Vec::new(),
            launched: Vec::new(),
            no_open: false,
        }
    }

    pub fn set_no_open(&mut self, no_open: bool) {
        self.no_open = no_open;
    }

    /// True when apps are kept shut (`keeps_apps_shut`): logs "would open `what`" and records it
    /// in `launched` instead, so the caller opens nothing.
    pub fn withheld(&mut self, what: &str) -> bool {
        if !self.no_open {
            return false;
        }
        eprintln!("anvil-gui: would open {what}");
        self.launched.push(what.to_string());
        true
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

    /// A read that needs no hold: sent straight away, its reply coming back as an update.
    /// True when that reply will come (false when captured).
    pub fn read(&mut self, call: Call, read: Read) -> bool {
        if let Outbox::Capture(_) = self.outbox {
            self.reads.push(call);
            return false;
        }
        match read {
            Read::Usage => self.outbox.run::<UsageSummary>(call, |reply| reply.ok().map(Update::Usage)),
            Read::Messages(lead) => self.outbox.run::<Messages>(call, move |reply| {
                let list = reply.ok();
                let seq = list.as_ref().map(|l| l.seq.clone()).filter(|seq| !seq.is_empty());
                Some(Update::Messages { lead, seq, messages: list.map(|l| l.messages.iter().map(transcript::slim).collect()) })
            }),
            Read::Brief(lead) => self.outbox.run::<Vec<Message>>(call, move |reply| {
                Some(Update::Brief { lead, line: reply.ok().map(|list| transcript::brief(&list)) })
            }),
            Read::Artifacts(lead) => {
                self.outbox.run::<LeadArtifacts>(call, move |reply| Some(Update::Artifacts { lead, artifacts: reply.ok() }))
            }
            Read::Timeline { lead, before } => {
                self.outbox.run::<BranchWindow>(call, move |reply| Some(Update::Timeline { lead, before, window: reply.ok() }))
            }
            Read::Steps { lead, call: subagent, before, .. } => {
                self.outbox.run::<BranchWindow>(call, move |reply| Some(Update::Steps { lead, call: subagent, before, window: reply.ok() }))
            }
            Read::Whole { lead, id } => {
                self.outbox.run::<Message>(call, move |reply| Some(Update::Whole { lead, id, message: reply.ok() }))
            }
            Read::MarkViewed(activity) => self.outbox.run_wire::<Value>(call, move |reply| {
                let failed = reply.err().map(|err| match err {
                    WireError::Call { reason, .. } => reason,
                    other => other.to_string(),
                });
                Some(Update::Viewed { activity, failed })
            }),
            Read::ChiefMessages { chief, leaf } => self.outbox.run::<Messages>(call, move |reply| {
                let lines = reply.ok().map(|list| {
                    let ids = list.messages.iter().map(|m| m.id.clone()).collect();
                    (list.messages.iter().filter_map(chat::line).collect(), ids)
                });
                Some(Update::ChiefLines { chief, leaf, lines })
            }),
            Read::Turn { local, prompt, files } => {
                self.outbox.run::<TurnTicket>(call, move |reply| Some(Update::Turned { local, prompt, files, result: reply }))
            }
            Read::Handled => self.outbox.run::<Vec<Question>>(call, |reply| Some(Update::Handled(reply))),
            Read::Home => self.outbox.run::<Vec<Lead>>(call, |reply| Some(Update::Home(reply))),
            Read::Known => self.outbox.run::<Vec<Lead>>(call, |reply| Some(Update::Known(reply))),
            Read::CostNames => self.outbox.run::<Vec<Lead>>(call, |reply| Some(Update::CostNames(reply))),
            Read::ChiefPresence => self.outbox.run_wire::<Value>(call, |reply| {
                Some(Update::ChiefPresence(reply.err().map(|err| match err {
                    WireError::Call { reason, .. } => reason,
                    other => other.to_string(),
                })))
            }),
        }
    }

    /// What a capturing outbox, or a run that keeps apps shut, took instead of handing to the
    /// system, oldest first: Revu links from `launch`, `open` command lines from `open_file`, and
    /// web links `withheld` refused.
    pub fn launched(&self) -> &[String] {
        &self.launched
    }

    /// Opens `folder` in VS Code and then `url` on a thread of its own (`launch_commands`), for
    /// links Rune's `open_url` refuses (`vscode:`). A failure comes back as `Update::NotOpened`;
    /// false when no thread could start.
    pub fn launch(&mut self, folder: &str, url: &str) -> bool {
        let (folder, url_owned) = (folder.to_string(), url.to_string());
        self.in_background(url, move || launch_now(&folder, &url_owned).map_err(|why| format!("Couldn't open Revu: {why}")))
    }

    /// Opens `path` in its default app, or shows it in Finder (`reveal`), on a thread of its own.
    /// A failure comes back as `Update::NotOpened`; false when no thread could start.
    pub fn open_file(&mut self, path: &std::path::Path, reveal: bool) -> bool {
        let shown = open_file_command(path, reveal).join(" ");
        let path = path.to_path_buf();
        self.in_background(&shown, move || open_file_now(&path, reveal))
    }

    fn in_background(&mut self, what: &str, job: impl FnOnce() -> Result<(), String> + Send + 'static) -> bool {
        if self.withheld(what) {
            return true;
        }
        let Outbox::Live { updates, waker } = &self.outbox else {
            self.launched.push(what.to_string());
            return true;
        };
        let (updates, waker) = (updates.clone(), waker.clone());
        std::thread::Builder::new()
            .name("anvil-gui-launch".into())
            .spawn(move || {
                if let Err(why) = job()
                    && updates.send(Update::NotOpened(why)).is_ok()
                {
                    waker();
                }
            })
            .is_ok()
    }

    /// The targets whose held send went out since the last call: Brodie acted on them.
    pub fn take_went_out(&mut self) -> Vec<Target> {
        std::mem::take(&mut self.went_out)
    }

    pub fn pending(&self) -> &[Action] {
        &self.pending
    }

    /// Rows the queue leaves out: answers held, in flight, or sent and not yet dropped.
    pub fn hidden(&self) -> BTreeSet<Target> {
        self.pending.iter().filter(|a| a.hides).map(|a| a.target.clone()).chain(self.sent.iter().map(|s| s.target.clone())).collect()
    }

    /// Holds `send` until `clock + HOLD`, showing its toast with Undo.
    pub fn hold(&mut self, send: Hold, clock: f64) -> u64 {
        let id = self.next_id;
        self.next_id += 1;
        let Hold { target, handle, call, parts, dock, hides, kind, expect, state, ask } = send;
        let phase = Phase::Held { due: clock + HOLD };
        self.pending.push(Action { id, target, handle, call, phase, dock, hides, kind, expect, state, parts, ask });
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
            let moved_on = match &action.target {
                Target::Lead(lead) if !action.expect.is_empty() => {
                    model.lead(lead).is_some_and(|lead| !action.expect.contains(&lead.display_state))
                }
                _ => false,
            };
            if moved_on {
                dropped.push((id, format!("{} changed; nothing was sent", action.handle)));
                continue;
            }
            let answers_an_ask = action.ask && action.call.method == "question.answer";
            let open = model.still_open(&action.target) || answers_an_ask;
            let held_host = || {
                let socket = &action.call.socket;
                (answers_an_ask && model.hosts.values().any(|h| &h.endpoint.socket == socket)).then(|| socket.clone())
            };
            let socket = open.then(|| model.socket_for(&action.target).or_else(held_host)).flatten();
            let Some(socket) = socket else {
                let host_left = !model.hosts.values().any(|h| h.endpoint.socket == action.call.socket);
                let why = match (&action.target, host_left) {
                    (_, true) => format!("{}'s host stopped; nothing was sent", action.handle),
                    (Target::Lead(_), false) => format!("{} has closed; nothing was sent", action.handle),
                    _ => format!("{} was answered elsewhere", action.handle),
                };
                dropped.push((id, why));
                continue;
            };
            action.call.socket = socket;
            action.phase = Phase::InFlight;
            self.went_out.push(action.target.clone());
            match &mut self.outbox {
                Outbox::Capture(calls) => calls.push(action.call.clone()),
                live => {
                    let started = live.run::<Value>(action.call.clone(), move |reply| Some(Update::Sent { id, result: reply }));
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
            self.settle(id, Err("couldn't start the call".into()), clock);
        }
        if self.notice.as_ref().is_some_and(|t| t.until <= clock) {
            self.notice = None;
            changed = true;
        }
        let before = self.sent.len();
        self.sent.retain(|sent| {
            let current = match &sent.target {
                Target::Lead(id) => model.lead(id).is_some_and(|lead| Some(lead.display_state) == sent.state),
                target => model.awaits_answer(target),
            };
            current && clock - sent.at < sent_for(&sent.target)
        });
        changed |= self.sent.len() != before;

        let wake = self
            .pending
            .iter()
            .filter_map(|a| if let Phase::Held { due } = a.phase { Some(due) } else { None })
            .chain(self.notice.as_ref().map(|t| t.until))
            .chain(self.sent.iter().map(|s| s.at + sent_for(&s.target)))
            .min_by(f64::total_cmp);
        (changed, wake)
    }

    /// A call's result. A success keeps a hidden row hidden until the server moves it on, and
    /// hands the action and the reply back; a refusal brings the row back with the reason in a
    /// toast.
    pub fn settle(&mut self, id: u64, result: Result<Value, String>, clock: f64) -> Option<(Action, Value)> {
        let at = self.pending.iter().position(|a| a.id == id)?;
        let action = self.pending.remove(at);
        match result {
            Ok(reply) => {
                if action.hides {
                    self.sent.push(Sent { target: action.target.clone(), at: clock, state: action.state });
                }
                return Some((action, reply));
            }
            Err(why) => {
                self.notice = Some(Toast {
                    parts: vec![("Not sent to ".into(), Ink::Plain), (action.handle, Ink::Strong), (format!(": {why}"), Ink::Plain)],
                    undo: None,
                    until: clock + REFUSAL_FOR,
                });
            }
        }
        None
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
        let hold = Hold {
            target: Target::Permission(id.into()),
            handle: "@a".into(),
            call: call(id),
            parts: vec![("Denied".into(), Ink::Plain)],
            dock: Dock::default(),
            hides: true,
            kind: SendKind::Answer,
            expect: &[],
            state: None,
            ask: false,
        };
        actions.hold(hold, clock)
    }

    #[test]
    fn an_ask_stays_hidden_while_its_answer_waits_in_the_chiefs_queue() {
        let prompts = [
            "About @chief (answer to ask q61): Point ferry at v0.1.1?\n\nYes.".to_string(),
            "About @chief (ask q63): Quoted to discuss it\n\nWhat's the risk?".to_string(),
            "About @pipeline-retry (question): Cap retries at 5?\n\nCap it.".to_string(),
            "About @chief (answer to ask qx): not an id\n\nNo.".to_string(),
            "Then the decay job".to_string(),
            "About @chief (answer to ask q62): Start a lead on TLY-88?\n\nNot yet.".to_string(),
        ];
        assert_eq!(queued_answers(&prompts), BTreeSet::from([Target::Question(61), Target::Question(62)]));
        assert!(queued_answers(&[]).is_empty());
    }

    #[test]
    fn a_file_no_app_opens_is_shown_in_finder_instead() {
        let path = std::path::Path::new("/w/plan.mmd");
        let mut ran = Vec::new();
        let result = open_or_reveal(path, false, |argv| {
            ran.push(argv.join(" "));
            if argv.iter().any(|a| a == "-R") { Ok(()) } else { Err("no application".into()) }
        });
        assert_eq!(ran, ["/usr/bin/open -- /w/plan.mmd", "/usr/bin/open -R -- /w/plan.mmd"]);
        assert_eq!(result, Err("No app opened plan.mmd, so it's shown in Finder".into()));
        let failed = open_or_reveal(path, true, |_| Err("gone".into()));
        assert_eq!(failed, Err("Couldn't open plan.mmd: gone".into()));
        assert_eq!(open_or_reveal(path, false, |_| Ok(())), Ok(()));
    }

    #[test]
    fn apps_stay_shut_under_an_agent_or_when_asked() {
        let env = |pairs: &'static [(&'static str, &'static str)]| {
            move |name: &str| pairs.iter().find(|(k, _)| *k == name).map(|(_, v)| v.to_string())
        };
        assert!(!keeps_apps_shut(env(&[])));
        assert!(keeps_apps_shut(env(&[("ANVIL", "1")])));
        assert!(keeps_apps_shut(env(&[("ANVIL_GUI_NO_OPEN", "1")])));
        assert!(keeps_apps_shut(env(&[("ANVIL_GUI_NO_OPEN", "true")])));
        assert!(!keeps_apps_shut(env(&[("ANVIL", "1"), ("ANVIL_GUI_NO_OPEN", "0")])));
    }

    #[test]
    fn a_live_run_that_keeps_apps_shut_records_what_it_would_open_and_runs_nothing() {
        let (updates, inbox) = std::sync::mpsc::channel();
        let mut actions = Actions::new(Outbox::Live { updates, waker: std::sync::Arc::new(|| {}) });
        actions.set_no_open(true);
        assert!(actions.open_file(std::path::Path::new("/w/plan.md"), false));
        assert!(actions.launch("/w", "vscode://x/focus?path=%2Fw"));
        assert!(actions.withheld("https://github.com/o/r/pull/1"));
        assert_eq!(actions.launched(), ["/usr/bin/open -- /w/plan.md", "vscode://x/focus?path=%2Fw", "https://github.com/o/r/pull/1"]);
        assert!(inbox.recv_timeout(std::time::Duration::from_millis(200)).is_err(), "no launch thread ran");
    }

    #[test]
    fn launch_commands_open_the_folder_then_the_link() {
        let [folder, link] = launch_commands("/Users/b/Application Support/wt", "vscode://x/focus?path=%2F").unwrap();
        assert_eq!(folder, ["/usr/bin/open", "-b", "com.microsoft.VSCode", "--", "/Users/b/Application Support/wt"]);
        assert_eq!(link, ["/usr/bin/open", "vscode://x/focus?path=%2F"]);
        assert!(launch_commands("-a Calculator", "vscode://x").is_err(), "a leading dash is relative");
        assert!(launch_commands("wt/lint", "vscode://x").is_err());
        assert!(launch_commands("", "vscode://x").is_err());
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
        assert!(actions.settle(id, Err("already_resolved: another client answered first".into()), 6.0).is_none());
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
        actions.settle(first, Ok(Value::Null), 5.5);
        actions.settle(second, Ok(Value::Null), 5.5);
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
