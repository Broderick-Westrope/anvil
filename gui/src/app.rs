//! The app: its state, the scenes `--scene` renders, and how background updates reach the
//! model (`setup` starts the threads, `poll` drains their channel on the UI thread and sends
//! held calls whose time has come).

use std::path::PathBuf;
use std::sync::mpsc::{self, Receiver};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use rune::{App, AppSpec, TextEdit, Tx, Waker};

use crate::actions::{self, Actions, Outbox};
use crate::discovery;
use crate::fixture;
use crate::live;
use crate::model::{Model, Target, Update};
use crate::ui;

/// What the decision dock shows for a question: the proposal, or a field.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub enum Mode {
    #[default]
    Proposal,
    /// The proposal, open in the field.
    Edit,
    /// An empty field for Brodie's own answer.
    Own,
}

/// The decision dock's state for the selected row; selecting another row starts a fresh one.
#[derive(Clone, Debug, Default)]
pub struct Dock {
    pub mode: Mode,
    pub answer: TextEdit,
    pub followup: TextEdit,
}

pub struct State {
    pub model: Model,
    pub selected: Option<Target>,
    /// The clock ages are shown against, Unix ms.
    pub now: i64,
    /// The Anvil data dir to watch; none for a fixture.
    pub data_dir: Option<PathBuf>,
    pub inbox: Option<Receiver<Update>>,
    pub dock: Dock,
    pub actions: Actions,
    /// The window's clock at the last poll, seconds; holds and toasts run on it.
    pub clock: f64,
}

impl State {
    fn new(model: Model, now: i64, data_dir: Option<PathBuf>) -> State {
        State {
            model,
            selected: None,
            now,
            data_dir,
            inbox: None,
            dock: Dock::default(),
            actions: Actions::new(Outbox::Capture(Vec::new())),
            clock: 0.0,
        }
    }

    /// Watches the real data dir (`ANVIL_GLOBAL_DATA` honoured).
    pub fn launch() -> State {
        State::new(Model::default(), now_ms(), Some(discovery::data_dir()))
    }

    /// The fixture model at the fixture's clock, with nothing live: calls are captured, not sent.
    pub fn fixture() -> State {
        State::new(fixture::model(), fixture::NOW, None)
    }

    /// Applies every update the background threads queued; true when any arrived.
    pub fn drain(&mut self) -> bool {
        let Some(inbox) = &self.inbox else { return false };
        let mut changed = false;
        while let Ok(update) = inbox.try_recv() {
            match update {
                Update::Sent { id, result } => {
                    self.actions.settle(id, result, self.clock);
                }
                update => self.model.apply(update),
            }
            changed = true;
        }
        changed
    }
}

fn now_ms() -> i64 {
    SystemTime::now().duration_since(UNIX_EPOCH).map(|d| d.as_millis() as i64).unwrap_or_default()
}

fn setup(s: &mut State, waker: Waker) {
    if let Some(dir) = s.data_dir.clone() {
        let (updates, inbox) = mpsc::channel();
        live::start(dir, updates.clone(), waker.clone());
        s.actions.set_outbox(Outbox::Worker(actions::start(updates, waker)));
        s.inbox = Some(inbox);
    }
}

fn poll(s: &mut State, clock: f64, tx: &mut Tx) -> bool {
    s.clock = clock;
    let mut changed = s.drain();
    if s.data_dir.is_some() {
        let now = now_ms();
        changed |= now / 60_000 != s.now / 60_000;
        s.now = now;
    }
    let (acted, wake) = s.actions.tick(clock, &s.model);
    if let Some(due) = wake {
        tx.wake_at(due);
    }
    changed || acted
}

fn on_key(s: &mut State, ev: &rune::KeyEvent, tx: &mut Tx) -> bool {
    s.key(ev, tx)
}

/// Replaces whatever state the app started with by the fixture, so a scene never shows or
/// starts live data.
fn scene(s: &mut State, selected: Option<Target>) {
    *s = State::fixture();
    s.select(selected);
}

/// The proposal open in the field.
fn question_edit(s: &mut State) {
    scene(s, Some(Target::Question(41)));
    s.edit();
}

/// A follow-up typed under a permission.
fn permission_followup(s: &mut State) {
    scene(s, Some(Target::Permission("perm-1".into())));
    s.dock.followup = TextEdit::new("Why staging and not the local stack?");
    s.dock.followup.focused = true;
}

/// The proposal accepted, held with its undo toast; the cursor has moved on.
fn answer_held(s: &mut State) {
    scene(s, Some(Target::Question(41)));
    s.accept(&mut Tx::default());
}

/// The app's spec, without the live launch: tests run it headless on the fixture.
pub fn spec() -> AppSpec<State> {
    AppSpec::<State> {
        scenes: &[
            ("queue", |s| scene(s, Some(Target::Question(41)))),
            ("lead", |s| scene(s, Some(Target::Lead("lead-vera".into())))),
            ("permission", |s| scene(s, Some(Target::Permission("perm-1".into())))),
            ("failed", |s| scene(s, Some(Target::Lead("lead-decay".into())))),
            ("question-edit", question_edit),
            ("permission-followup", permission_followup),
            ("answer-held", answer_held),
            ("empty", |s| {
                *s = State::fixture();
                s.model = Model::default();
                s.model.scanned = true;
                s.data_dir = Some(PathBuf::from("~/.local/share/anvil"));
            }),
        ],
        setup: Some(setup),
        poll: Some(poll),
        on_key: Some(on_key),
        ..AppSpec::new("Anvil", (1440.0, 900.0), State::fixture, ui::view)
    }
}

pub fn app() -> App<State> {
    App::new(spec()).init(State::launch).settle_ready(Duration::from_secs(10), |s: &State| s.data_dir.is_none() || s.model.settled())
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::actions::Call;
    use rune::{Env, Key, KeyEvent, Mods};
    use serde_json::json;

    const PROPOSAL: &str =
        "Cap at 5 attempts with exponential backoff from 2s, and treat 503 like 429. Fail the gate with the last error attached.";

    fn runtime(selected: Option<Target>) -> rune::Runtime<State> {
        let mut rt = App::new(spec()).headless_runtime((1440.0, 900.0), Env::new(true, 2.0));
        rt.state.select(selected);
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

    fn command_enter(rt: &mut rune::Runtime<State>) {
        press(rt, Key::Enter, Mods { cmd: true, ..Mods::default() });
    }

    /// Lets the 5s hold run out.
    fn hold_ends(rt: &mut rune::Runtime<State>) {
        rt.frame(actions::HOLD + 0.1);
        rt.frame(1.0 / 60.0);
    }

    fn call(socket: &str, method: &str, params: serde_json::Value) -> Call {
        Call { socket: format!("/tmp/anvil-fixture/{socket}.sock"), method: method.into(), params }
    }

    #[test]
    fn the_queue_renders_its_groups_in_order_from_the_fixture() {
        let rt = runtime(Some(Target::Question(41)));
        let order: Vec<f32> =
            ["group-Needs you", "group-To review", "group-Working"].iter().map(|key| rt.find(key).expect(key).1).collect();
        assert!(order.windows(2).all(|pair| pair[0] < pair[1]), "groups out of order: {order:?}");
        for key in [
            "row-question-41",
            "row-question-57",
            "row-permission-perm-1",
            "row-permission-perm-2",
            "row-lead-lead-decay",
            "row-lead-lead-vera",
            "row-lead-lead-flaky",
            "leadrow-lead-decay",
        ] {
            assert!(rt.find(key).is_some(), "missing {key}");
        }
        assert!(rt.find("focus-question").is_some());
        let texts = texts(&rt);
        assert!(texts.iter().any(|t| t == "Cap retries at 5, or time-box the retry loop to 10 minutes?"));
        assert!(texts.iter().any(|t| t == "The chief proposes"));
        assert!(!texts.iter().any(|t| t == "Topics chief" || t == "read-only"), "single chief: {texts:?}");
        for key in ["dock-edit", "dock-own", "dock-accept"] {
            assert!(rt.find(key).is_some(), "missing {key}");
        }
    }

    #[test]
    fn clicking_a_lead_shows_its_changes() {
        let mut rt = runtime(None);
        rt.click("leadrow-lead-vera");
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-vera".into())));
        assert!(rt.find("focus-lead").is_some());
        assert!(rt.find("dock").is_none());
        assert!(texts(&rt).iter().any(|t| t == "#412 open"));
    }

    #[test]
    fn accepting_a_proposal_sends_it_once_the_hold_ends() {
        let mut rt = runtime(Some(Target::Question(41)));
        rt.click("dock-accept");
        rt.frame(1.0 / 60.0);
        assert!(rt.state.actions.captured().is_empty(), "held, not sent");
        assert!(rt.find("row-question-41").is_none(), "hidden while held");
        assert_eq!(rt.state.selected, Some(Target::Question(57)), "the cursor moves to the next item that needs you");
        assert_eq!(
            rt.state.actions.toast.as_ref().map(|t| t.text()).as_deref(),
            Some("Sent to @pipeline-retry · held 5s before the lead reads it")
        );
        assert!(rt.find("toast-undo").is_some());
        hold_ends(&mut rt);
        assert_eq!(rt.state.actions.captured(), &[call("chief", "question.answer", json!({"id": 41, "text": PROPOSAL}))]);
        assert!(rt.find("toast").is_none());
        assert!(rt.find("row-question-41").is_none(), "hidden until the server drops it");
    }

    #[test]
    fn an_edited_proposal_sends_the_edit() {
        let mut rt = runtime(Some(Target::Question(41)));
        typed(&mut rt, "e");
        assert!(rt.state.dock.answer.focused);
        assert!(rt.find("dock-send").is_some() && rt.find("dock-back").is_some());
        typed(&mut rt, " Retry 502 too.");
        command_enter(&mut rt);
        hold_ends(&mut rt);
        let text = format!("{PROPOSAL} Retry 502 too.");
        assert_eq!(rt.state.actions.captured(), &[call("chief", "question.answer", json!({"id": 41, "text": text}))]);
    }

    #[test]
    fn an_empty_answer_of_your_own_sends_nothing() {
        let mut rt = runtime(Some(Target::Question(41)));
        rt.click("dock-own");
        rt.frame(1.0 / 60.0);
        assert!(rt.find("answer-field").is_some());
        rt.click("dock-send");
        hold_ends(&mut rt);
        assert!(rt.state.actions.captured().is_empty());
        assert!(rt.find("row-question-41").is_some());
        press(&mut rt, Key::Escape, Mods::default());
        assert!(rt.find("dock-accept").is_some(), "esc goes back to the proposal");
    }

    #[test]
    fn a_question_without_a_proposal_opens_the_field() {
        let mut rt = runtime(Some(Target::Question(57)));
        assert!(rt.find("answer-field").is_some());
        assert!(texts(&rt).iter().any(|t| t == "The chief has no proposal"));
        assert!(rt.find("dock-back").is_none());
        typed(&mut rt, "a");
        typed(&mut rt, "Ten minutes.");
        rt.click("dock-send");
        hold_ends(&mut rt);
        assert_eq!(rt.state.actions.captured(), &[call("chief", "question.answer", json!({"id": 57, "text": "Ten minutes."}))]);
    }

    #[test]
    fn undo_within_the_hold_sends_nothing() {
        let mut rt = runtime(Some(Target::Question(41)));
        typed(&mut rt, "y");
        assert!(rt.find("row-question-41").is_none());
        rt.frame(2.0);
        typed(&mut rt, "z");
        hold_ends(&mut rt);
        assert!(rt.state.actions.captured().is_empty());
        assert!(rt.find("row-question-41").is_some());
        assert_eq!(rt.state.selected, Some(Target::Question(41)));
    }

    #[test]
    fn a_refused_call_brings_the_row_back_with_the_reason() {
        let mut rt = runtime(Some(Target::Question(41)));
        rt.click("dock-accept");
        hold_ends(&mut rt);
        let id = rt.state.actions.pending()[0].id;
        let (updates, inbox) = mpsc::channel();
        rt.state.inbox = Some(inbox);
        updates.send(Update::Sent { id, result: Err("already_resolved: another client answered first".into()) }).unwrap();
        rt.frame(1.0 / 60.0);
        assert!(rt.find("row-question-41").is_some());
        assert!(texts(&rt).iter().any(|t| t == ": already_resolved: another client answered first"));
    }

    #[test]
    fn a_permission_is_allowed_or_denied_on_the_endpoint_that_asked() {
        let mut rt = runtime(Some(Target::Permission("perm-1".into())));
        assert!(texts(&rt).iter().any(|t| t == "npm run e2e -- --project=staging --repeat-each=5"));
        typed(&mut rt, "y");
        assert_eq!(rt.state.selected, Some(Target::Permission("perm-2".into())));
        rt.click("dock-deny");
        hold_ends(&mut rt);
        assert_eq!(
            rt.state.actions.captured(),
            &[
                call("chief", "permission.answer", json!({"id": "perm-1", "decision": "allow_once"})),
                call("9f2c1a", "permission.answer", json!({"id": "perm-2", "decision": "deny"})),
            ]
        );
    }

    #[test]
    fn a_follow_up_denies_with_the_question_as_the_reason() {
        let mut rt = runtime(Some(Target::Permission("perm-1".into())));
        typed(&mut rt, "f");
        assert!(rt.state.dock.followup.focused);
        typed(&mut rt, "Why staging?");
        assert_eq!(rt.state.selected, Some(Target::Permission("perm-1".into())), "keys type into the field");
        assert!(rt.find("followup-send").is_some());
        press(&mut rt, Key::Enter, Mods::default());
        hold_ends(&mut rt);
        assert_eq!(
            rt.state.actions.captured(),
            &[call("chief", "permission.answer", json!({"id": "perm-1", "decision": "deny", "reason": "Why staging?"}))]
        );
    }

    #[test]
    fn j_k_and_n_move_the_cursor() {
        let mut rt = runtime(None);
        typed(&mut rt, "j");
        assert_eq!(rt.state.selected, Some(Target::Question(41)));
        typed(&mut rt, "j");
        assert_eq!(rt.state.selected, Some(Target::Question(57)));
        typed(&mut rt, "k");
        assert_eq!(rt.state.selected, Some(Target::Question(41)));
        rt.state.select(Some(Target::Lead("lead-vera".into())));
        typed(&mut rt, "n");
        assert_eq!(rt.state.selected, Some(Target::Question(41)));
        rt.state.select(Some(Target::Permission("perm-2".into())));
        typed(&mut rt, "n");
        assert_eq!(rt.state.selected, Some(Target::Question(41)), "n wraps");
    }
}
