//! The app: its state, the scenes `--scene` renders, and how background updates reach the
//! model (`setup` starts the threads, `poll` drains their channel on the UI thread and sends
//! held calls whose time has come).

use std::cell::RefCell;
use std::collections::{BTreeMap, BTreeSet};
use std::path::PathBuf;
use std::rc::Rc;
use std::sync::mpsc::{self, Receiver};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use rune::{App, AppSpec, TextEdit, Titlebar, Tx, Waker};

use crate::actions::{self, Actions, Outbox};
use crate::chat::{self, Chat};
use crate::chief;
use crate::discovery;
use crate::fixture;
use crate::focus;
use crate::home;
use crate::live::{self, Follow, Sessions};
use crate::model::{self, Group, Model, Target, Update};
use crate::notify::{self, Alerts, Notifier};
use crate::palette::Overlays;
use crate::theme;
use crate::transcript::Receipt;
use crate::ui;
use crate::wire::StreamMsg;

const TITLE: &str = "anvil";

/// What the decision dock shows for a question: the proposal, or a field.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub enum Mode {
    #[default]
    Proposal,
    /// The proposal, open in the field.
    Edit,
    /// An empty field for Brodie's own answer.
    Own,
    /// A failed lead's steer box, open.
    Steer,
    /// A done lead's feedback box, open.
    Feedback,
}

/// The decision dock's state for the selected row; selecting another row starts a fresh one.
#[derive(Clone, Debug, Default)]
pub struct Dock {
    pub mode: Mode,
    pub answer: TextEdit,
    pub followup: TextEdit,
    /// A lead's steer box, or a done lead's feedback.
    pub steer: TextEdit,
    pub open_specialists: Vec<String>,
    pub trace_all: bool,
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
    /// The queue as the last poll saw it, for where the cursor lands when its row leaves.
    pub last_groups: Vec<Group>,
    /// The window title last set: `(N) anvil` while N items need Brodie.
    pub title: String,
    /// When `usage.summary` was last asked for, on the window clock; none to ask now.
    pub usage_asked: Option<f64>,
    pub followed: focus::Followed,
    /// Each lead's brief as read for its card, the first line of its first message, shown when
    /// the host doesn't say what Brodie asked.
    pub briefs: BTreeMap<String, crate::focus::Brief>,
    pub sessions: Sessions,
    /// When the selection last changed, on the window clock.
    pub chosen_at: f64,
    /// Whether the window has focus and when it last had input; what counts as seen; home's
    /// closed leads.
    pub presence: home::Presence,
    pub seen: home::Seen,
    /// A `forbidden` mark has been toasted this run; it never is again.
    pub told_forbidden: bool,
    pub home: home::Home,
    pub swallow: home::Swallow,
    /// The handle and unsent draft of a selected row that left while the window was in the
    /// background, toasted when Brodie comes back.
    pub lost_draft: Option<(String, String)>,
    /// The last input time `poll` saw from Rune.
    pub last_input: Option<rune::time::Instant>,
    /// Whether Brodie was present at the last poll, so a change repaints the selected row's dot.
    pub was_present: bool,
    pub chief_presence: crate::chief_presence::ChiefPresence,
    /// Wall ms a fixture's presence clock is ahead of its window clock: sleep, which the window
    /// clock doesn't see. Tests set it; live presence reads the real wall clock.
    pub slept: i64,
    /// How far each sheet was scrolled, by its scroll key, so reselecting one (or coming back
    /// to home) finds it where it was. The sheet's scroll observer writes it during layout.
    pub sheet_scroll: Rc<RefCell<BTreeMap<String, f32>>>,
    /// Steers sent to running leads, newest last.
    pub receipts: Vec<Receipt>,
    /// The chief is slid in over a sheet. Never on home, where the conversation is the page.
    pub chief_open: bool,
    /// The lead whose page a link opened, which stays selected while the model holds it, row or
    /// not.
    pub opened_page: Option<String>,
    pub unread: crate::unread::Unread,
    pub ask_marks: crate::asks::AskMarks,
    pub linking: crate::links::Shared,
    /// What `~/` expands to in links: `HOME`, or a fixture's folder.
    pub home_dir: PathBuf,
    pub files_epoch: u64,
    /// The chief's conversation, its stream, and whether its messages are being read.
    pub chat: Option<Chat>,
    pub chief_follower: Option<Follow>,
    pub chief_sync: chief::ChiefSync,
    /// The composer, and the item `c` attached to it.
    pub composer: TextEdit,
    pub attach: Option<Attach>,
    /// A settled selection in one of the chief's replies or on a sheet, which the Quote button
    /// over it offers.
    pub quote_offer: Option<crate::quote::Offer>,
    /// Text a scene selects (key and byte range) at the next poll, since a scene has no `Tx`.
    pub scene_selection: Option<(String, std::ops::Range<usize>)>,
    /// Images and files pasted or dropped on the composer, sent with the next prompt.
    pub tray: crate::attachments::Tray,
    /// Files are being dragged over the window.
    pub drop_over: bool,
    /// The chief's reply has streamed text not yet painted, and when the window last painted.
    pub stream_dirty: bool,
    pub painted_at: f64,
    /// The row last scrolled into view, so a new selection (by key, or the cursor landing) is
    /// brought into view once.
    pub revealed: Option<Target>,
    pub handled: chief::HandledFold,
    /// Each done lead's selected change and the changes Brodie opened or shut, by lead.
    pub reviews: BTreeMap<String, crate::review::Review>,
    /// Each closed lead's `lead.artifacts` reads and Touched section, by lead.
    pub touched: BTreeMap<String, crate::touched::Touched>,
    /// The selected lead's timeline, dropped when the selection moves.
    pub timeline: Option<crate::timeline::Timeline>,
    pub compactions_open: BTreeSet<String>,
    pub overlays: Overlays,
    /// Where desktop notifications go, and what they have seen.
    pub notifier: Notifier,
    pub alerts: Alerts,
    /// Docks an undo gave back to a row other than the selected one, which held a draft: each
    /// returns when its row is selected.
    pub parked: BTreeMap<Target, Dock>,
    pub sizes: crate::sizing::Sizes,
}

/// An item `c` attached to the composer: its handle, kind word and snippet.
#[derive(Clone, Debug, PartialEq)]
pub struct Attach {
    pub handle: String,
    pub kind: String,
    pub snippet: String,
}

impl Attach {
    /// The quote a prompt about it starts with: `@handle (kind): snippet`.
    pub fn quote(&self) -> String {
        format!("{} ({}): {}", self.handle, self.kind, self.snippet)
    }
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
            last_groups: Vec::new(),
            title: TITLE.to_string(),
            usage_asked: None,
            followed: focus::Followed::default(),
            briefs: BTreeMap::new(),
            sessions: Sessions::Capture { opened: Vec::new(), closed: Vec::new(), since: Vec::new() },
            chosen_at: 0.0,
            presence: home::Presence { input_at: now, ..home::Presence::default() },
            seen: home::Seen::default(),
            told_forbidden: false,
            home: home::Home { known_stale: true, ..home::Home::default() },
            swallow: home::Swallow::default(),
            lost_draft: None,
            last_input: None,
            was_present: false,
            chief_presence: Default::default(),
            slept: 0,
            sheet_scroll: Rc::default(),
            receipts: Vec::new(),
            chief_open: false,
            opened_page: None,
            unread: crate::unread::Unread::default(),
            ask_marks: crate::asks::AskMarks::default(),
            linking: crate::links::Shared::default(),
            home_dir: crate::paths::home(),
            files_epoch: 0,
            chat: None,
            chief_follower: None,
            chief_sync: chief::ChiefSync::default(),
            composer: TextEdit::default(),
            attach: None,
            quote_offer: None,
            scene_selection: None,
            tray: crate::attachments::Tray::default(),
            drop_over: false,
            stream_dirty: false,
            painted_at: 0.0,
            revealed: None,
            handled: chief::HandledFold::default(),
            reviews: BTreeMap::new(),
            touched: BTreeMap::new(),
            timeline: None,
            compactions_open: BTreeSet::new(),
            overlays: Overlays::default(),
            notifier: Notifier::default(),
            alerts: Alerts::default(),
            parked: BTreeMap::new(),
            sizes: crate::sizing::Sizes::default(),
        }
    }

    /// Watches the real data dir (`ANVIL_GLOBAL_DATA` honoured).
    pub fn launch() -> State {
        let mut s = State::new(Model::default(), now_ms(), Some(discovery::data_dir()));
        s.unread.mark = crate::unread::saved();
        s.ask_marks = crate::asks::AskMarks::saved();
        s.sizes = crate::sizing::Sizes::saved();
        s
    }

    /// The fixture model at the fixture's clock, with nothing live: calls are captured, not sent.
    /// The working lead's session is already loaded.
    pub fn fixture() -> State {
        let mut s = State::new(fixture::model(), fixture::NOW, None);
        s.followed = focus::Followed::with(fixture::gate_transcript());
        s.briefs = fixture::briefs();
        s.receipts = fixture::gate_receipts();
        s.chat = Some(fixture::chief_chat());
        s.handled.questions = chief::handled_only(fixture::handled_questions(), fixture::NOW);
        s.home.leads = fixture::closed_leads();
        for (lead, artifacts) in fixture::artifacts() {
            s.touched.insert(lead, crate::touched::Touched { artifacts: Some(artifacts), ..Default::default() });
        }
        s.unread.mark = Some(fixture::chief_read());
        s.index_links();
        s
    }

    /// Applies every update the background threads queued; true when any arrived.
    pub fn drain(&mut self) -> bool {
        let Some(inbox) = &self.inbox else { return false };
        let updates: Vec<Update> = inbox.try_iter().collect();
        let mut changed = false;
        for update in updates {
            changed |= match update {
                Update::Sent { id, result } => {
                    if let Some((action, reply)) = self.actions.settle(id, result, self.clock) {
                        self.sent(action, reply);
                    }
                    true
                }
                Update::Messages { lead, seq, messages } => self.messages_arrived(&lead, seq, messages),
                Update::Brief { lead, line } => self.brief_arrived(lead, line),
                Update::Artifacts { lead, artifacts } => self.artifacts_arrived(&lead, artifacts),
                Update::Timeline { lead, before, window } => self.timeline_arrived(&lead, before, window),
                Update::Whole { lead, id, message } => self.whole_arrived(&lead, &id, message),
                Update::Steps { lead, call, before, window } => self.steps_arrived(&lead, &call, before, window),
                Update::Session { lead, news } => self.session_news(&lead, news),
                Update::ChiefLines { chief, leaf, lines } => self.chief_lines(&chief, &leaf, lines),
                Update::Chief { chief, news } => self.chief_news(&chief, news),
                Update::Turned { local, prompt, files, result } => self.turned(&local, &prompt, files, result),
                Update::Handled(result) => self.handled_arrived(result),
                Update::Home(result) => self.home_arrived(result),
                Update::Known(result) => self.known_arrived(result),
                Update::Viewed { activity, failed } => self.viewed_arrived(activity, failed),
                Update::ChiefPresence(failed) => self.chief_presence_replied(failed),
                Update::Opened(id) => self.opened(&id),
                Update::NotOpened(why) => {
                    self.actions.say(why, self.clock);
                    true
                }
                Update::Stream(id, msg @ (StreamMsg::Connected(_) | StreamMsg::Resumed | StreamMsg::Snapshot(_))) => {
                    if let Some(host) = self.model.hosts.get(&id) {
                        let socket = host.endpoint.socket.clone();
                        self.chief_host_back(&socket);
                    }
                    self.model.apply(Update::Stream(id, msg));
                    true
                }
                Update::Stream(id, StreamMsg::Event(event)) if event.kind == "lead_question.changed" => {
                    self.handled.changed();
                    self.model.apply(Update::Stream(id, StreamMsg::Event(event)));
                    true
                }
                update => {
                    self.model.apply(update);
                    true
                }
            };
        }
        changed | self.take_closed()
    }
}

pub(crate) fn now_ms() -> i64 {
    SystemTime::now().duration_since(UNIX_EPOCH).map(|d| d.as_millis() as i64).unwrap_or_default()
}

fn setup(s: &mut State, waker: Waker) {
    if let Some(dir) = s.data_dir.clone() {
        let (updates, inbox) = mpsc::channel();
        live::start(dir, updates.clone(), waker.clone());
        notify::listen(updates.clone(), waker.clone());
        s.notifier = Notifier::Live;
        s.sessions = Sessions::Live { updates: updates.clone(), waker: waker.clone() };
        s.tray.set_waker(waker.clone());
        s.actions.set_outbox(Outbox::Live { updates, waker });
        s.actions.set_no_open(actions::keeps_apps_shut(|name| std::env::var(name).ok()));
        s.inbox = Some(inbox);
    }
}

/// When a scene's selection is made, on the window clock: once its text is drawn.
const SCENE_SELECTS_AT: f64 = 0.1;

fn poll(s: &mut State, clock: f64, tx: &mut Tx) -> bool {
    s.clock = clock;
    let mut changed = s.drain();
    if changed {
        s.index_links();
    }
    s.meet_asks();
    s.notify_new();
    s.prune_reviews();
    s.prune_touched();
    s.prune_briefs();
    if s.data_dir.is_some() {
        let now = now_ms();
        changed |= now / 60_000 != s.now / 60_000;
        s.now = now;
    }
    let (acted, wake) = s.actions.tick(clock, &s.model);
    if let Some(due) = wake {
        tx.wake_at(due);
    }
    s.ensure_cursor();
    if s.revealed != s.selected {
        if let Some(target) = &s.selected {
            tx.scroll_into_view(format!("row-{}", ui::target_key(target)));
            let key = ui::sheet_scroll_key(target);
            let at = s.sheet_scroll.borrow().get(&key).copied().unwrap_or_default();
            if at > 0.0 {
                tx.scroll_to_instant(key, 0.0, at);
            }
        }
        s.revealed = s.selected.clone();
    }
    s.follow_selected();
    s.read_brief();
    changed |= s.read_artifacts();
    if let Some(due) = s.artifacts_due() {
        tx.wake_at(due);
    }
    changed |= s.read_timeline();
    changed |= s.reread_steps();
    if let Some(due) = s.timeline_due() {
        tx.wake_at(due);
    }
    s.follow_chief();
    s.drop_stale_offer();
    if s.scene_selection.is_some() {
        if clock < SCENE_SELECTS_AT {
            tx.wake_at(SCENE_SELECTS_AT);
        } else if let Some((key, range)) = s.scene_selection.take() {
            tx.select_text(key, range);
        }
    }
    if let Some(due) = s.chief_due() {
        tx.wake_at(due);
    }
    if !tx.pressing() {
        s.swallow.released();
    }
    if let Some(at) = rune::last_input()
        && s.last_input != Some(at)
    {
        s.last_input = Some(at);
        let age = rune::time::now().saturating_duration_since(at).as_millis() as i64;
        let now = s.presence_wall();
        s.presence.input(now - age);
    }
    for target in s.actions.take_went_out() {
        s.acted_on(&target);
    }
    s.mark_viewed();
    if let Some(due) = s.seen.due(clock) {
        tx.wake_at(due);
    }
    s.settle_read();
    s.reveal_divider(tx);
    let unread = s.unread_count();
    s.mark_read();
    changed |= unread != s.unread_count();
    if let Some(due) = s.unread.seen.due(clock) {
        tx.wake_at(due);
    }
    let wall = s.presence_wall();
    if let Some(idle) = s.presence.idle_at(wall) {
        tx.wake_at(clock + (idle - wall) as f64 / 1000.0);
    }
    let present = s.present();
    if present != s.was_present {
        s.was_present = present;
        changed = true;
    }
    if let Some(due) = s.tell_chief_presence() {
        tx.wake_at(due);
    }
    s.ask_home(clock);
    s.ask_known();
    if let Some(due) = s.home_due() {
        tx.wake_at(due);
    }
    s.ask_handled(clock);
    if let Some(due) = s.handled.next_read() {
        tx.wake_at(due);
    }
    if s.chat.as_mut().is_some_and(|chat| chat.settle_queue()) {
        changed = true;
    }
    if s.stream_dirty {
        if clock - s.painted_at >= chat::STREAM_FRAME {
            s.stream_dirty = false;
            changed = true;
        } else {
            tx.wake_at(s.painted_at + chat::STREAM_FRAME);
        }
    }
    if !s.dwelt() {
        tx.wake_at(s.chosen_at + focus::DWELL);
    }
    let (aged, unseen) = s.age_receipts();
    if let Some(due) = unseen {
        tx.wake_at(clock + ((due - s.wall()).max(0) as f64 / 1000.0));
    }
    changed |= aged;
    s.ask_usage(clock);
    if let Some(due) = s.ask_cost_names(clock) {
        tx.wake_at(due);
    }
    let needing = model::needs_count(&s.last_groups);
    let title = if needing > 0 { format!("({needing}) {TITLE}") } else { TITLE.to_string() };
    if title != s.title {
        tx.set_title(title.clone());
        s.title = title;
    }
    if let Some(asked) = s.usage_asked {
        tx.wake_at(asked + USAGE_EVERY);
    }
    tx.wake_at(clock + (60_000 - s.now.rem_euclid(60_000)) as f64 / 1000.0);
    let draining = s.actions.held_toast().is_some();
    if draining {
        tx.wake_at(clock + 1.0 / 30.0);
    }
    changed |= s.track_targets();
    let paint = changed || acted || draining;
    if paint {
        s.painted_at = clock;
    }
    paint
}

/// Seconds between reads of today's cost.
const USAGE_EVERY: f64 = 60.0;

impl State {
    /// Reads today's cost once every host has answered, then every minute, and when the
    /// popover opens (which clears `usage_asked`).
    fn ask_usage(&mut self, clock: f64) {
        if !self.model.settled() || self.usage_asked.is_some_and(|at| clock - at < USAGE_EVERY) {
            return;
        }
        let Some(socket) = self.model.usage_socket() else { return };
        let to = self.now;
        let params = serde_json::json!({"from": crate::time::midnight(to), "to": to});
        self.actions.read(actions::Call { socket, method: "usage.summary".into(), params }, actions::Read::Usage);
        self.usage_asked = Some(clock);
    }

    /// Reads `lead.list` with closed leads when a cost row has a lead nothing names that no read
    /// has asked about yet (a host from before `usage.summary` named leads), at most once every
    /// [`USAGE_EVERY`]; returns when to look again while one waits on that.
    fn ask_cost_names(&mut self, clock: f64) -> Option<f64> {
        let unnamed = self.model.unnamed_cost_leads();
        let names = &self.model.cost_names;
        if !self.model.settled() || unnamed.iter().all(|(_, id)| names.tried.contains(id)) {
            return None;
        }
        if let Some(at) = names.asked.filter(|at| clock - at < USAGE_EVERY) {
            return Some(at + USAGE_EVERY);
        }
        let from = self.model.usage.as_ref().map_or(0, |u| u.from);
        let chiefs: BTreeSet<String> = unnamed.iter().map(|(chief, _)| chief.clone()).collect();
        for chief in chiefs {
            let Some(socket) = self.model.chief_socket(&chief).or_else(|| self.model.usage_socket()) else { continue };
            let params = serde_json::json!({"chief_session_id": chief, "include_closed": true, "closed_since": from});
            self.actions.read(actions::Call { socket, method: "lead.list".into(), params }, actions::Read::CostNames);
        }
        let names = &mut self.model.cost_names;
        names.tried.extend(unnamed.into_iter().map(|(_, id)| id));
        names.asked = Some(clock);
        None
    }

    /// Opens or closes the cost popover; opening reads the cost again.
    pub fn toggle_cost(&mut self) {
        self.overlays.cost_open = !self.overlays.cost_open;
        if self.overlays.cost_open {
            self.usage_asked = None;
        }
    }
}

fn on_key(s: &mut State, ev: &rune::KeyEvent, tx: &mut Tx) -> bool {
    s.key(ev, tx)
}

/// Replaces whatever state the app started with by the fixture, so a scene never shows or
/// starts live data.
fn scene(s: &mut State, selected: Option<Target>) {
    *s = State::fixture();
    s.select(selected);
    s.ensure_cursor();
}

fn asks(s: &mut State, selected: Option<Target>) {
    scene(s, None);
    for ask in fixture::asks() {
        s.model.apply(Update::Stream("chief".into(), StreamMsg::Event(ask)));
    }
    s.select(selected);
    s.ensure_cursor();
}

/// The main fixture plus the row kinds it lacks, so the queue shows every status line.
fn kinds(s: &mut State, selected: Option<Target>) {
    scene(s, None);
    for lead in fixture::row_kinds() {
        s.model.apply(Update::Stream("chief".into(), StreamMsg::Event(lead)));
    }
    s.select(selected);
    s.ensure_cursor();
}

/// A lead's page with its timeline and what it touched held, as they are once read.
fn lead_page(s: &mut State, target: Target) {
    scene(s, Some(target.clone()));
    let lead = match &target {
        Target::Lead(id) | Target::Closed(id) => id.clone(),
        _ => return,
    };
    s.timeline = Some(fixture::timeline_of(&lead));
    if let Some(artifacts) = fixture::page_artifacts(&lead) {
        s.touched.insert(lead, crate::touched::Touched { artifacts: Some(artifacts), ..Default::default() });
    }
}

/// The chief's todo list as Brodie's Today over the main fixture.
fn today(s: &mut State, selected: Option<Target>) {
    scene(s, None);
    if let Some(chat) = s.chat.as_mut() {
        chat.todos = fixture::today();
    }
    s.select(selected);
    s.ensure_cursor();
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

/// The palette open over `selected` with `query` typed.
fn palette(s: &mut State, selected: Option<Target>, query: &str) {
    scene(s, selected);
    s.toggle_palette();
    s.overlays.palette.query = TextEdit::new(query);
    s.overlays.palette.query.focused = true;
}

/// The app's spec, without the live launch: tests run it headless on the fixture.
pub fn spec() -> AppSpec<State> {
    AppSpec::<State> {
        scenes: &[
            ("queue", |s| scene(s, Some(Target::Question(41)))),
            ("lead", |s| scene(s, Some(Target::Lead("lead-lint".into())))),
            ("permission", |s| scene(s, Some(Target::Permission("perm-1".into())))),
            ("failed", |s| scene(s, Some(Target::Lead("lead-decay".into())))),
            ("working", |s| scene(s, Some(Target::Lead("lead-gate".into())))),
            ("stopped", |s| scene(s, Some(Target::Lead("lead-prune".into())))),
            ("done", |s| scene(s, Some(Target::Lead("lead-lint".into())))),
            ("kinds", |s| kinds(s, Some(Target::Lead("lead-ferry".into())))),
            ("done-multi", |s| {
                scene(s, None);
                s.model.apply(Update::Stream("chief".into(), StreamMsg::Event(fixture::two_changes())));
                s.select(Some(Target::Lead("lead-sse".into())));
                s.toggle_change("Users:brodie:wt:wtp-prune");
            }),
            ("done-mermaid", |s| {
                scene(s, None);
                s.model.apply(Update::Stream("chief".into(), StreamMsg::Event(fixture::diagram_report())));
                s.select(Some(Target::Lead("lead-lint".into())));
            }),
            ("done-read", |s| {
                scene(s, None);
                s.model.apply(Update::Stream("chief".into(), StreamMsg::Event(fixture::read_report())));
                s.select(Some(Target::Lead("lead-lint".into())));
            }),
            ("chief", |s| {
                scene(s, Some(Target::Question(41)));
                s.chief_open = true;
            }),
            ("chief-discuss", |s| {
                scene(s, Some(Target::Question(41)));
                s.discuss();
                s.composer = TextEdit::new("Would 503s ever need more than 5?");
            }),
            ("handled", |s| {
                scene(s, Some(Target::Question(41)));
                s.handled.open = true;
                s.select(Some(Target::Handled(33)));
                s.ensure_cursor();
            }),
            ("handled-long", |s| {
                scene(s, None);
                s.handled.questions.insert(0, fixture::long_handled());
                s.handled.open = true;
                s.select(Some(Target::Handled(20)));
            }),
            ("done-feedback", |s| {
                scene(s, Some(Target::Lead("lead-lint".into())));
                s.request_changes();
                s.dock.steer = TextEdit::new("Promote gate-owner to an error once the backlog is under five.");
            }),
            ("failed-steer", |s| {
                scene(s, Some(Target::Lead("lead-decay".into())));
                s.open_steer();
            }),
            ("question-long", |s| {
                scene(s, None);
                s.model.apply(Update::Stream("chief".into(), StreamMsg::Event(fixture::long_question())));
                s.select(Some(Target::Question(57)));
            }),
            ("question-structured", |s| {
                scene(s, None);
                s.model.apply(Update::Stream("chief".into(), StreamMsg::Event(fixture::structured_question())));
                s.select(Some(Target::Question(58)));
            }),
            ("question-edit", question_edit),
            ("ask", |s| asks(s, Some(Target::Question(61)))),
            ("ask-plain", |s| asks(s, Some(Target::Question(62)))),
            ("permission-followup", permission_followup),
            ("answer-held", answer_held),
            ("cost", |s| {
                scene(s, Some(Target::Question(41)));
                s.overlays.cost_open = true;
            }),
            ("palette", |s| palette(s, Some(Target::Lead("lead-lint".into())), "re")),
            ("palette-steer", |s| {
                palette(s, Some(Target::Question(41)), "@gate-owners Use the root CODEOWNERS file, not the per-team ones")
            }),
            ("keys", |s| {
                scene(s, Some(Target::Question(41)));
                s.open_keys();
            }),
            ("settings", |s| {
                scene(s, Some(Target::Question(41)));
                s.toggle_settings();
            }),
            ("home", |s| scene(s, None)),
            ("zoomed", |s| {
                scene(s, None);
                s.sizes.zoom = 1.5;
            }),
            ("today", |s| today(s, None)),
            ("today-sheet", |s| today(s, Some(Target::Lead("lead-lint".into())))),
            ("home-attachments", |s| {
                scene(s, None);
                s.tray.paste(&fixture::screenshot()).expect("under the limit");
                s.tray.attach(&fixture::attached_notes()).expect("a text file");
                s.composer = TextEdit::new("Is this the error the decay job hit?");
                s.composer.focused = true;
            }),
            ("home-markdown", |s| {
                scene(s, None);
                s.composer = TextEdit::new(fixture::MARKDOWN_DRAFT);
                s.composer.focused = true;
            }),
            ("home-quote", |s| {
                scene(s, None);
                let paragraph = "It matches the retries doc and covers 503.";
                let from = paragraph.find("the retries doc").unwrap_or(0);
                let text = "#0/focus/chief-home/chief-msgs/chief-list/chief-line-c5/#!chief-line-c5%2Fbody/#0/b2";
                s.scene_selection = Some((text.into(), from..paragraph.len()));
            }),
            ("lead-quote", |s| {
                scene(s, Some(Target::Lead("lead-lint".into())));
                let sentence = "Reviewer flagged one nit (a test name) and it was fixed.";
                let text = "#0/focus/focus-scroll-lead-lead-lint/#0/lead-page/lead-main/focus-lead/report-lead-lint/report/#0/b4";
                s.scene_selection = Some((text.into(), 0..sentence.len()));
            }),
            ("home-quiet", |s| {
                scene(s, None);
                s.home.leads.clear();
            }),
            ("home-compaction", |s| {
                scene(s, None);
                s.home.leads.clear();
                let before = fixture::NOW - 80 * 60_000;
                s.unread.mark =
                    Some(crate::unread::Mark { chief: "chief-topics".into(), id: "before".into(), at: before, read_at: before });
            }),
            ("home-closed-sheet", |s| scene(s, Some(Target::Closed("lead-tidepool".into())))),
            ("lead-timeline", |s| {
                scene(s, Some(Target::Lead("lead-lint".into())));
                let mut timeline = fixture::lint_timeline();
                timeline.open.extend(["turn:m1", "turn:m15", "brief:m1"].map(String::from));
                timeline.open.extend(["c-edit", "c-test", "c-review", "c-count", "c-glob"].map(crate::timeline::tool_key));
                s.timeline = Some(timeline);
                let at = ui::sheet_scroll_key(&Target::Lead("lead-lint".into()));
                s.sheet_scroll.borrow_mut().insert(at, 1700.0);
            }),
            ("lead-page-working", |s| lead_page(s, Target::Lead("lead-gate".into()))),
            ("lead-page-done", |s| lead_page(s, Target::Lead("lead-lint".into()))),
            ("lead-page-closed", |s| lead_page(s, Target::Closed("lead-tidepool".into()))),
            ("away-selected", |s| {
                scene(s, Some(Target::Lead("lead-lint".into())));
                s.presence.input_at = fixture::NOW - home::IDLE;
            }),
            ("empty", |s| {
                *s = State::fixture();
                s.model = Model::default();
                s.model.scanned = true;
                s.ensure_cursor();
                s.data_dir = Some(PathBuf::from("~/.local/share/anvil"));
            }),
        ],
        setup: Some(setup),
        poll: Some(poll),
        on_key: Some(on_key),
        fonts: theme::FONTS,
        families: theme::FAMILIES,
        ..AppSpec::new("Anvil", (1440.0, 900.0), State::fixture, ui::view)
    }
}

/// The window hooks home needs: focus, the screen lock, and every key as input. Tests run them
/// too.
pub fn hooks(app: App<State>) -> App<State> {
    app.on_focus(|s: &mut State, focused, tx| s.window_focus(focused, tx.clock(), tx.pressing()))
        .on_power(|s: &mut State, event, tx| s.power(event, tx.clock(), tx.pressing()))
        .on_key_capture(|s: &mut State, ev, tx| {
            s.input(tx.clock());
            if s.size_key(ev, tx) {
                return true;
            }
            let only_cmd = ev.mods.cmd && !ev.mods.shift && !ev.mods.alt && !ev.mods.ctrl;
            if only_cmd && ev.is_command(',') {
                if !tx.key_repeat() {
                    s.toggle_settings();
                }
                return true;
            }
            let cmd_k = only_cmd && ev.is_command('k');
            if cmd_k && s.link_in_field(tx.focused()) {
                return true;
            }
            if cmd_k && !tx.key_repeat() {
                s.toggle_palette();
            }
            cmd_k
        })
}

impl State {
    fn link_in_field(&mut self, focused: Option<&str>) -> bool {
        let edit = match focused {
            Some("composer-field") => &mut self.composer,
            Some("steer-field" | "feedback-field") => &mut self.dock.steer,
            Some("answer-field") => &mut self.dock.answer,
            _ => return false,
        };
        crate::compose::link(edit)
    }
}

pub fn app() -> App<State> {
    hooks(App::new(spec()))
        .titlebar(Titlebar::new(theme::TOP_BAR))
        .init(State::launch)
        .settle_ready(Duration::from_secs(10), |s: &State| s.data_dir.is_none() || s.model.settled())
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
        runtime_at((1440.0, 900.0), selected)
    }

    fn texts(rt: &rune::Runtime<State>) -> Vec<String> {
        rt.elements().into_iter().filter_map(|e| e.text).collect()
    }

    fn texts_of(rt: &rune::Runtime<State>, key: &str) -> Vec<String> {
        let Some(area) = rt.elements().into_iter().find(|e| e.key.as_deref() == Some(key)).map(|e| e.rect) else { return Vec::new() };
        rt.elements()
            .into_iter()
            .filter(|e| e.rect[1] >= area[1] && e.rect[1] < area[1] + area[3] && e.rect[0] >= area[0] && e.rect[0] < area[0] + area[2])
            .filter_map(|e| e.text)
            .collect()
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
    fn the_queue_renders_the_mocks_sections_in_order_from_the_fixture() {
        let rt = runtime(Some(Target::Question(41)));
        let order: Vec<f32> =
            ["group-Needs you", "group-To review", "group-Working", "group-Stopped"].iter().map(|key| rt.find(key).expect(key).1).collect();
        assert!(order.windows(2).all(|pair| pair[0] < pair[1]), "groups out of order: {order:?}");
        for key in [
            "row-question-41",
            "row-question-57",
            "row-permission-perm-1",
            "row-permission-perm-3",
            "row-lead-lead-decay",
            "row-lead-lead-lint",
            "row-lead-lead-docs",
            "row-lead-lead-prune",
            "chief-rail",
            "topbar",
        ] {
            assert!(rt.find(key).is_some(), "missing {key}");
        }
        for key in
            ["row-lead-lead-retry", "row-lead-lead-flaky", "row-lead-lead-alerts", "row-lead-lead-cycle", "row-permission-perm-2", "leads"]
        {
            assert!(rt.find(key).is_none(), "{key} should not show");
        }
        assert!(rt.find("focus-question").is_some());
        let texts = texts(&rt);
        assert!(texts.iter().any(|t| t == "Cap retries at 5, or time-box the retry loop to 10 minutes?"));
        assert!(texts.iter().any(|t| t == "Wants to run npm run e2e -- --project=staging --repeat-each=5"));
        assert!(!texts.iter().any(|t| t == "Leads" || t == "read-only"), "no lead list: {texts:?}");
        for key in ["dock-edit", "dock-own", "dock-accept"] {
            assert!(rt.find(key).is_some(), "missing {key}");
        }
    }

    #[test]
    fn launch_lands_on_home_and_the_title_counts_what_needs_you() {
        let mut rt = runtime(None);
        assert_eq!(rt.state.selected, None, "nothing is selected on launch");
        assert!(rt.find("home").is_some() && rt.find("dock").is_none());
        assert_eq!(rt.state.title, "(5) anvil");
        rt.click("row-question-41");
        rt.frame(1.0 / 60.0);
        rt.click("dock-accept");
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.title, "(4) anvil");
    }

    #[test]
    fn a_selected_row_that_leaves_lands_the_cursor_on_the_next_that_needs_you() {
        let mut rt = runtime(Some(Target::Question(57)));
        let gone = crate::api::Event {
            kind: "lead_question.changed".into(),
            key: "question:57".into(),
            data: json!({"question_id": 57, "lead_id": "lead-alerts", "chief_id": "chief-topics", "state": "answered", "updated_at": i64::MAX}),
            ..Default::default()
        };
        rt.state.model.apply_event("chief", gone);
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-decay".into())));
    }

    #[test]
    fn the_foot_of_the_queue_speaks_only_when_a_host_is_wrong() {
        let mut rt = runtime(None);
        assert!(rt.find("hosts").is_none(), "all well: nothing");
        let (updates, inbox) = mpsc::channel();
        rt.state.inbox = Some(inbox);
        updates.send(Update::Stream("9f2c1a".into(), crate::wire::StreamMsg::Lost("connection refused".into()))).unwrap();
        updates.send(Update::Stream("chief".into(), crate::wire::StreamMsg::Refused("speaks protocol 2".into()))).unwrap();
        rt.frame(1.0 / 60.0);
        let texts = texts(&rt);
        assert!(texts.iter().any(|t| t == "tidepool reconnecting: connection refused"), "{texts:?}");
        assert!(texts.iter().any(|t| t == "topics: speaks protocol 2"));

        updates.send(Update::Hosts(Vec::new())).unwrap();
        rt.frame(1.0 / 60.0);
        assert!(texts_of(&rt, "hosts").contains(&"No Anvil hosts running".to_string()));
    }

    #[test]
    fn cost_today_opens_and_closes_its_popover() {
        let mut rt = runtime(Some(Target::Question(41)));
        assert!(texts(&rt).iter().any(|t| t == "$14.12 today"));
        rt.click("cost");
        rt.frame(1.0 / 60.0);
        assert!(rt.state.overlays.cost_open && rt.find("cost-popover").is_some());
        let texts = texts(&rt);
        for want in [
            "Cost today",
            "Chief",
            "$3.18",
            "@anvil-serve-sse",
            "@decay-backfill",
            "Backfill decay for November",
            "unknown lead",
            "abe2ac90",
            "Total",
            "$14.12",
        ] {
            assert!(texts.iter().any(|t| t == want), "missing {want}: {texts:?}");
        }
        press(&mut rt, Key::Escape, Mods::default());
        assert!(!rt.state.overlays.cost_open && rt.find("cost-popover").is_none());
        rt.click("cost");
        rt.frame(1.0 / 60.0);
        rt.click("row-lead-lead-docs");
        rt.frame(1.0 / 60.0);
        assert!(!rt.state.overlays.cost_open, "a click outside closes it");
        assert_eq!(rt.state.selected, Some(Target::Question(41)), "the click outside only closes it");
    }

    #[test]
    fn cost_is_read_from_the_chief_host_and_hidden_until_it_arrives() {
        let mut rt = runtime(None);
        let usage = |rt: &rune::Runtime<State>| {
            rt.state.actions.reads().iter().filter(|c| c.method == "usage.summary").cloned().collect::<Vec<_>>()
        };
        let reads = usage(&rt);
        assert_eq!(reads.len(), 1, "read once the hosts settle");
        assert_eq!(reads[0].socket, "/tmp/anvil-fixture/chief.sock");
        assert_eq!(reads[0].method, "usage.summary");
        let (from, to) = (reads[0].params["from"].as_i64().unwrap(), reads[0].params["to"].as_i64().unwrap());
        assert_eq!(to, fixture::NOW);
        assert!(to - from < 86_400_000 && to >= from);
        rt.frame(30.0);
        assert_eq!(usage(&rt).len(), 1);
        rt.frame(31.0);
        assert_eq!(usage(&rt).len(), 2, "and again a minute later");
        rt.click("cost");
        rt.frame(1.0 / 60.0);
        assert_eq!(usage(&rt).len(), 3, "and when the popover opens");

        let mut rt = crate::app::hooks(App::new(spec())).headless_runtime((1440.0, 900.0), Env::new(true, 2.0));
        rt.state.model.usage = None;
        rt.frame(0.0);
        assert!(rt.find("cost").is_none());
        assert!(rt.find("topbar").is_some());
    }

    #[test]
    fn each_scene_selects_what_it_is_named_for() {
        let want = [
            ("queue", Target::Question(41)),
            ("lead", Target::Lead("lead-lint".into())),
            ("permission", Target::Permission("perm-1".into())),
            ("failed", Target::Lead("lead-decay".into())),
            ("working", Target::Lead("lead-gate".into())),
            ("stopped", Target::Lead("lead-prune".into())),
            ("done-multi", Target::Lead("lead-sse".into())),
            ("done-mermaid", Target::Lead("lead-lint".into())),
            ("kinds", Target::Lead("lead-ferry".into())),
            ("question-long", Target::Question(57)),
            ("question-structured", Target::Question(58)),
            ("question-edit", Target::Question(41)),
            ("ask", Target::Question(61)),
            ("ask-plain", Target::Question(62)),
            ("permission-followup", Target::Permission("perm-1".into())),
            ("today-sheet", Target::Lead("lead-lint".into())),
            ("lead-timeline", Target::Lead("lead-lint".into())),
            ("lead-page-working", Target::Lead("lead-gate".into())),
            ("lead-page-done", Target::Lead("lead-lint".into())),
            ("lead-page-closed", Target::Closed("lead-tidepool".into())),
        ];
        let spec = spec();
        for (name, target) in want {
            let (_, setup) = spec.scenes.iter().find(|(scene, _)| *scene == name).expect(name);
            let mut s = State::fixture();
            setup(&mut s);
            assert_eq!(s.selected, Some(target), "{name}");
        }
    }

    #[test]
    fn an_idle_window_wakes_once_a_minute_and_a_held_toast_drains_smoothly() {
        let mut rt = runtime(Some(Target::Question(41)));
        rt.frame(1.0);
        let idle = rt.wake_deadline().expect("an idle window still wakes for ages and cost");
        let wait = idle - rt.state.clock;
        assert!((58.0..=60.5).contains(&wait), "idle wake in {wait}s");
        typed(&mut rt, "y");
        let wait = rt.wake_deadline().unwrap() - rt.state.clock;
        assert!(wait <= 1.0 / 30.0 + 1e-6, "toast wake in {wait}s");
    }

    #[test]
    fn the_toast_fits_its_message() {
        let mut rt = runtime(Some(Target::Question(41)));
        rt.click("dock-accept");
        rt.frame(1.0 / 60.0);
        let rect = |key: &str| rt.elements().into_iter().find(|e| e.key.as_deref() == Some(key)).map(|e| e.rect).expect(key);
        let toast = rect("toast");
        assert!(toast[2] > 400.0, "toast squeezed to {}", toast[2]);
        let message = rt
            .elements()
            .into_iter()
            .find(|e| e.text.as_deref() == Some("Sent to @pipeline-retry · held 5s before the lead reads it"))
            .expect("message");
        let undo = rect("toast-undo");
        assert!(message.rect[0] + message.rect[2] <= undo[0], "the message runs into Undo");
        assert!(message.rect[2] > 300.0, "message cut to {}", message.rect[2]);
    }

    #[test]
    fn cost_rows_nothing_names_read_lead_list_once_a_minute_at_most() {
        let lists = |rt: &rune::Runtime<State>| {
            rt.state
                .actions
                .reads()
                .iter()
                .filter(|c| c.method == "lead.list" && c.params["closed_since"] == fixture::NOW - 900 * 60_000)
                .cloned()
                .collect::<Vec<_>>()
        };
        let mut rt = runtime(None);
        let reads = lists(&rt);
        assert_eq!(reads.len(), 1, "the fixture's unnamed lead reads lead.list");
        assert_eq!(reads[0].socket, "/tmp/anvil-fixture/chief.sock");
        assert_eq!(
            reads[0].params,
            json!({"chief_session_id": "chief-topics", "include_closed": true, "closed_since": fixture::NOW - 900 * 60_000})
        );
        rt.frame(61.0);
        assert_eq!(lists(&rt).len(), 1, "not again for the same lead");

        let mut usage = rt.state.model.usage.clone().unwrap();
        usage.chiefs[0].leads.push(crate::api::LeadUsage { session_id: "m$$call-new".into(), cost: 0.1, ..Default::default() });
        rt.state.model.apply(Update::Usage(usage.clone()));
        rt.frame(1.0 / 60.0);
        assert_eq!(lists(&rt).len(), 2, "a new unnamed lead reads again");
        usage.chiefs[0].leads.push(crate::api::LeadUsage { session_id: "m$$call-newer".into(), cost: 0.1, ..Default::default() });
        rt.state.model.apply(Update::Usage(usage));
        rt.frame(30.0);
        assert_eq!(lists(&rt).len(), 2, "but not within the minute");
        rt.frame(31.0);
        assert_eq!(lists(&rt).len(), 3, "and once the minute is up");

        let mut rt = crate::app::hooks(App::new(spec())).headless_runtime((1440.0, 900.0), Env::new(true, 2.0));
        let usage = rt.state.model.usage.as_mut().unwrap();
        usage.chiefs[0].leads.retain(|l| !l.session_id.starts_with("abe2ac90"));
        rt.window_focus(true);
        rt.frame(0.0);
        rt.frame(61.0);
        assert!(lists(&rt).is_empty(), "no read when every row is named");
    }

    #[test]
    fn a_lead_with_no_cost_shows_none() {
        let mut rt = runtime(Some(Target::Lead("lead-docs".into())));
        assert!(rt.find("focus-lead").is_some());
        assert!(!texts(&rt).iter().any(|t| (t.starts_with('$') && !t.ends_with("today")) || t.starts_with("Cost")), "{:?}", texts(&rt));
        let (updates, inbox) = mpsc::channel();
        rt.state.inbox = Some(inbox);
        let free = crate::api::Event {
            kind: "lead.changed".into(),
            key: "lead:lead-sse".into(),
            data: json!({"session_id": "lead-sse", "handle": "anvil-serve-sse", "display_state": "done", "cost": 0.001}),
            ..Default::default()
        };
        updates.send(Update::Stream("chief".into(), crate::wire::StreamMsg::Event(free))).unwrap();
        rt.frame(1.0 / 60.0);
        rt.click("row-lead-lead-sse");
        rt.frame(1.0 / 60.0);
        assert!(rt.find("focus-lead").is_some());
        assert!(!texts(&rt).iter().any(|t| t.starts_with("Cost")), "{:?}", texts(&rt));
    }

    #[test]
    fn a_done_lead_shows_its_changes_and_cost() {
        let mut rt = runtime(None);
        rt.click("row-lead-lead-lint");
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-lint".into())));
        assert!(rt.find("focus-lead").is_some());
        assert!(rt.find("dock-close").is_some());
        let texts = texts(&rt);
        for want in ["Ready to review", "$2.41", "PR #412", "Open", "checks passing", "+18", "\u{2212}1"] {
            assert!(texts.iter().any(|t| t == want), "missing {want}: {texts:?}");
        }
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
            rt.state.actions.held_toast().map(|t| t.text()).as_deref(),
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

    fn scene_runtime(name: &str) -> rune::Runtime<State> {
        let mut rt = runtime(None);
        let (_, scene) = spec().scenes.iter().find(|(scene, _)| *scene == name).copied().expect("the scene");
        rt.update(move |s: &mut State, _: &mut Tx| scene(s));
        rt.frame(0.1);
        rt.frame(0.1);
        rt
    }

    #[test]
    fn a_proposal_renders_its_paragraphs_and_list_as_markdown() {
        let rt = scene_runtime("question-structured");
        let proposal = texts_of(&rt, "proposal-text");
        assert!(proposal.iter().any(|t| t.starts_with("Page the secondary at night") && t.contains("severity: critical")), "{proposal:?}");
        assert!(proposal.iter().any(|t| t == "Before changing the policy:"), "its own paragraph: {proposal:?}");
        assert!(proposal.iter().any(|t| t.contains("update the on-call doc in the same PR") && !t.contains("tag the 4")), "{proposal:?}");
        assert!(!proposal.iter().any(|t| t.contains('`') || t.contains("\n\n") || t.contains("- tag")), "no source shows: {proposal:?}");
    }

    #[test]
    fn a_proposals_first_line_stays_a_line_of_its_own() {
        let mut rt = runtime(None);
        rt.update(|s: &mut State, _: &mut Tx| {
            let event = crate::api::Event {
                kind: "lead_question.changed".into(),
                key: "question:41".into(),
                data: json!({"question_id": 41, "lead_id": "lead-retry", "chief_id": "chief-topics", "state": "proposed",
                    "handle": "pipeline-retry", "body": "Cap retries at 5?", "proposal": "Cap at 5 attempts\nThe gate already retries 3 times",
                    "created_at": crate::fixture::NOW, "updated_at": i64::MAX}),
                ..Default::default()
            };
            s.model.apply(Update::Stream("chief".into(), StreamMsg::Event(event)));
            s.select(Some(Target::Question(41)));
        });
        rt.frame(0.1);
        rt.frame(0.1);
        let proposal = rect_of(&rt, "proposal-text");
        let lines: Vec<String> =
            texts_of(&rt, "proposal-text").iter().flat_map(|t| t.lines().map(str::to_string).collect::<Vec<_>>()).collect();
        assert_eq!(lines, ["Cap at 5 attempts", "The gate already retries 3 times"]);
        assert!((proposal[3] - 2.0 * 28.0).abs() < 1.0, "two 28pt lines: {proposal:?}");
    }

    #[test]
    fn the_chiefs_reason_is_its_own_markdown_block_under_the_proposal_heading() {
        let rt = scene_runtime("question-structured");
        let heading = rt.elements().into_iter().find(|e| e.text.as_deref() == Some("The chief proposes")).expect("the heading").rect;
        let reason = rect_of(&rt, "proposal-unsure");
        let text = texts_of(&rt, "proposal-unsure").join(" ");
        assert!(text.starts_with("Unsure:") && text.contains("only Brodie knows"), "{text}");
        assert!(!text.contains("**"), "the reason renders: {text}");
        assert!(reason[1] >= heading[1] + heading[3], "under the heading: {reason:?} {heading:?}");
        assert!((reason[0] - heading[0]).abs() < 1.0, "a block of its own, not beside the heading: {reason:?} {heading:?}");
        let proposal = rect_of(&rt, "proposal-text");
        assert!(proposal[1] >= reason[1] + reason[3], "the proposal follows it: {proposal:?} {reason:?}");
    }

    #[test]
    fn a_proposal_reads_at_the_sheets_body_size() {
        let rt = scene_runtime("question-structured");
        let line = |key: &str, text: &str| {
            let area = rect_of(&rt, key);
            rt.elements()
                .into_iter()
                .find(|e| e.rect[1] >= area[1] && e.rect[1] < area[1] + area[3] && e.text.as_deref().is_some_and(|t| t.starts_with(text)))
                .unwrap_or_else(|| panic!("no {text:?} in {key}"))
        };
        let body = line("focus-message", "The escalation policy");
        let proposal = line("proposal-text", "Before changing the policy");
        let (body_type, proposal_type) = (body.text_style.expect("the body's type"), proposal.text_style.expect("the proposal's type"));
        assert_eq!(
            (proposal_type.family.as_deref(), proposal_type.size, proposal_type.line_height),
            (body_type.family.as_deref(), body_type.size, body_type.line_height),
            "the body's font, size and leading"
        );
        assert!((proposal.rect[3] - body_type.line_height).abs() < 1.0, "one line: {:?}", proposal.rect);
        assert!(body.rect[3] > body_type.line_height * 4.0 - 1.0, "the body wraps: {:?}", body.rect);
    }

    #[test]
    fn what_the_lead_says_about_a_permission_renders_as_markdown() {
        let mut rt = runtime(None);
        rt.update(|s: &mut State, _: &mut Tx| {
            let event = crate::api::Event {
                kind: "permission.requested".into(),
                key: "permission:perm-2".into(),
                data: json!({"id": "perm-2", "session_id": "lead-flaky", "tool_call_id": "call-10", "tool_name": "bash",
                    "description": "Rerun **only** the `checkout` spec against staging", "input": "npm run e2e -- checkout", "created_at": crate::fixture::NOW}),
                ..Default::default()
            };
            s.model.apply(Update::Stream("chief".into(), StreamMsg::Event(event)));
            s.select(Some(Target::Permission("perm-2".into())));
        });
        rt.frame(0.1);
        rt.frame(0.1);
        let says = texts_of(&rt, "permission-says").join(" ");
        assert!(says.starts_with("Rerun only the") && says.contains("checkout"), "{says}");
        assert!(!says.contains('`') && !says.contains("**"), "no source shows: {says}");
    }

    #[test]
    fn a_fenced_block_in_the_leads_note_reads_as_plain_lines_not_code() {
        let mut rt = runtime(None);
        rt.update(|s: &mut State, _: &mut Tx| {
            let event = crate::api::Event {
                kind: "permission.requested".into(),
                key: "permission:perm-2".into(),
                data: json!({"id": "perm-2", "session_id": "lead-flaky", "tool_call_id": "call-10", "tool_name": "bash",
                    "description": "Rerun the spec:\n\n```bash\nnpm run e2e -- payments\n```", "input": "npm run e2e -- checkout",
                    "created_at": crate::fixture::NOW}),
                ..Default::default()
            };
            s.model.apply(Update::Stream("chief".into(), StreamMsg::Event(event)));
            s.select(Some(Target::Permission("perm-2".into())));
        });
        rt.frame(0.1);
        rt.frame(0.1);
        let area = rect_of(&rt, "permission-says");
        let line = rt
            .elements()
            .into_iter()
            .find(|e| e.rect[1] >= area[1] && e.rect[1] < area[1] + area[3] && e.text.as_deref() == Some("npm run e2e -- payments"))
            .expect("the fenced line as text");
        let style = line.text_style.expect("its type");
        assert!((style.size - 15.5).abs() < 0.01, "the note's serif, not code's mono: {style:?}");
        assert!(!rt.elements().iter().any(|e| e.key.as_deref().is_some_and(|k| k.starts_with("copy-code"))), "no code block");
    }

    #[test]
    fn command_enter_sends_only_from_an_open_field_and_y_types_there() {
        let mut rt = runtime(Some(Target::Question(41)));
        command_enter(&mut rt);
        assert!(rt.state.actions.pending().is_empty(), "no field open: nothing sent");
        typed(&mut rt, "e");
        typed(&mut rt, " y");
        typed(&mut rt, "y");
        assert!(rt.state.actions.pending().is_empty(), "y typed into the field doesn't accept");
        assert!(rt.state.dock.answer.text.ends_with(" yy"));
        command_enter(&mut rt);
        assert_eq!(rt.state.actions.pending().len(), 1);
    }

    #[test]
    fn clicking_the_selected_row_keeps_its_draft() {
        let mut rt = runtime(Some(Target::Question(57)));
        typed(&mut rt, "a");
        typed(&mut rt, "Ten minutes.");
        rt.click("row-question-57");
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.dock.answer.text, "Ten minutes.");
    }

    #[test]
    fn a_draft_survives_esc_and_a() {
        let mut rt = runtime(Some(Target::Question(57)));
        typed(&mut rt, "a");
        typed(&mut rt, "Ten minutes.");
        press(&mut rt, Key::Escape, Mods::default());
        typed(&mut rt, "a");
        assert_eq!(rt.state.dock.answer.text, "Ten minutes.");
        assert!(rt.state.dock.answer.focused);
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
    fn undo_takes_back_the_newest_held_send_then_the_one_before() {
        let mut rt = runtime(Some(Target::Permission("perm-1".into())));
        typed(&mut rt, "y");
        assert_eq!(rt.state.selected, Some(Target::Permission("perm-3".into())));
        typed(&mut rt, "x");
        assert_eq!(rt.state.actions.pending().len(), 2);
        assert_eq!(
            rt.state.actions.held_toast().map(|t| t.text()).as_deref(),
            Some("Denied. @cycle-time will pick another route · held 5s")
        );
        typed(&mut rt, "z");
        assert_eq!(rt.state.selected, Some(Target::Permission("perm-3".into())));
        assert!(rt.find("toast-undo").is_some(), "the older send is still held");
        assert_eq!(rt.state.actions.notice().map(|t| t.text()).as_deref(), Some("Undone"));
        typed(&mut rt, "z");
        assert_eq!(rt.state.selected, Some(Target::Permission("perm-1".into())));
        assert!(rt.state.actions.pending().is_empty());
        hold_ends(&mut rt);
        assert!(rt.state.actions.captured().is_empty());
    }

    #[test]
    fn a_refusal_while_another_send_is_held_keeps_undo() {
        let mut rt = runtime(Some(Target::Permission("perm-1".into())));
        typed(&mut rt, "y");
        hold_ends(&mut rt);
        let refused = rt.state.actions.pending()[0].id;
        rt.state.select(Some(Target::Permission("perm-3".into())));
        typed(&mut rt, "x");
        let (updates, inbox) = mpsc::channel();
        rt.state.inbox = Some(inbox);
        updates.send(Update::Sent { id: refused, result: Err("already_resolved: another client answered first".into()) }).unwrap();
        rt.frame(1.0 / 60.0);
        assert!(rt.find("toast-notice").is_some() && rt.find("toast-undo").is_some(), "both show");
        typed(&mut rt, "z");
        assert_eq!(rt.state.selected, Some(Target::Permission("perm-3".into())));
        hold_ends(&mut rt);
        assert_eq!(rt.state.actions.captured().len(), 1, "only the first, refused, call went out");
    }

    #[test]
    fn a_send_whose_target_was_answered_during_the_hold_is_dropped() {
        let mut rt = runtime(Some(Target::Permission("perm-1".into())));
        typed(&mut rt, "y");
        let (updates, inbox) = mpsc::channel();
        rt.state.inbox = Some(inbox);
        let resolved = crate::api::Event { kind: "permission.resolved".into(), key: "permission:perm-1".into(), ..Default::default() };
        updates.send(Update::Stream("chief".into(), crate::wire::StreamMsg::Event(resolved))).unwrap();
        hold_ends(&mut rt);
        assert!(rt.state.actions.captured().is_empty());
        assert!(rt.state.actions.pending().is_empty());
        assert_eq!(rt.state.actions.notice().map(|t| t.text()).as_deref(), Some("@ferry-flaky was answered elsewhere"));
    }

    #[test]
    fn a_send_whose_host_left_during_the_hold_is_dropped() {
        let mut rt = runtime(Some(Target::Permission("perm-3".into())));
        typed(&mut rt, "y");
        let (updates, inbox) = mpsc::channel();
        rt.state.inbox = Some(inbox);
        let chief = rt.state.model.hosts["chief"].endpoint.clone();
        updates.send(Update::Hosts(vec![chief])).unwrap();
        hold_ends(&mut rt);
        assert!(rt.state.actions.captured().is_empty());
        assert_eq!(rt.state.actions.notice().map(|t| t.text()).as_deref(), Some("@cycle-time's host stopped; nothing was sent"));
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
        assert!(texts(&rt).iter().any(|t| t == "Not sent to @pipeline-retry: already_resolved: another client answered first"));
    }

    #[test]
    fn a_permission_is_allowed_or_denied_on_the_endpoint_that_asked() {
        let mut rt = runtime(Some(Target::Permission("perm-1".into())));
        assert!(texts(&rt).iter().any(|t| t == "$ npm run e2e -- --project=staging --repeat-each=5"));
        typed(&mut rt, "y");
        assert_eq!(rt.state.selected, Some(Target::Permission("perm-3".into())));
        rt.click("dock-deny");
        hold_ends(&mut rt);
        assert_eq!(
            rt.state.actions.captured(),
            &[
                call("chief", "permission.answer", json!({"id": "perm-1", "decision": "allow_once"})),
                call("9f2c1a", "permission.answer", json!({"id": "perm-3", "decision": "deny"})),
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
        assert!(texts(&rt).iter().any(|t| t == "⌘Enter sends as deny with your question; the lead will ask again."));
        command_enter(&mut rt);
        hold_ends(&mut rt);
        assert_eq!(
            rt.state.actions.captured(),
            &[call("chief", "permission.answer", json!({"id": "perm-1", "decision": "deny", "reason": "Why staging?"}))]
        );
    }

    #[test]
    fn every_send_field_sends_only_on_cmd_enter() {
        type Open = fn(&mut rune::Runtime<State>, &str);
        type Case = (&'static str, Option<Target>, fn(&mut State), Open, &'static str);
        let asks = |s: &mut State| {
            for ask in fixture::asks() {
                s.model.apply(Update::Stream("chief".into(), StreamMsg::Event(ask)));
            }
        };
        let click: Open = |rt, field| rt.click(field);
        let feedback: Open = |rt, _| typed(rt, "r");
        let cases: [Case; 6] = [
            ("composer-field", None, |_| {}, click, "turn.submit"),
            ("steer-field", Some(Target::Lead("lead-gate".into())), |_| {}, click, "lead.message"),
            ("followup-field", Some(Target::Permission("perm-1".into())), |_| {}, click, "permission.answer"),
            ("answer-field", Some(Target::Question(62)), asks, click, "question.answer"),
            ("answer-field", Some(Target::Question(57)), |_| {}, click, "question.answer"),
            ("feedback-field", Some(Target::Lead("lead-lint".into())), |_| {}, feedback, "lead.message"),
        ];
        let modified = [Mods::default(), Mods { shift: true, ..Mods::default() }, Mods { cmd: true, shift: true, ..Mods::default() }];
        for (field, selected, setup, open, method) in cases {
            let mut rt = crate::app::hooks(App::new(spec())).headless_runtime((1440.0, 900.0), Env::new(true, 2.0));
            rt.window_focus(true);
            rt.update(|s: &mut State, _: &mut Tx| {
                setup(s);
                s.select(selected.clone());
            });
            rt.frame(0.0);
            rt.frame(focus::DWELL + 0.05);
            open(&mut rt, field);
            rt.frame(1.0 / 60.0);
            typed(&mut rt, "Ship it");
            let sent = |rt: &rune::Runtime<State>| {
                let actions = &rt.state.actions;
                actions.captured().iter().chain(actions.reads()).filter(|c| c.method == method).count()
            };
            for mods in modified {
                press(&mut rt, Key::Enter, mods);
                hold_ends(&mut rt);
                assert!(sent(&rt) == 0 && rt.state.actions.pending().is_empty(), "{field} for {selected:?} sent on {mods:?}");
            }
            command_enter(&mut rt);
            hold_ends(&mut rt);
            assert_eq!(sent(&rt), 1, "{field} for {selected:?} sends once on ⌘Enter");
        }
    }

    #[test]
    fn j_k_arrows_and_n_move_the_cursor() {
        let mut rt = runtime(None);
        typed(&mut rt, "j");
        assert_eq!(rt.state.selected, Some(Target::Question(41)), "j from home starts at the first row");
        typed(&mut rt, "j");
        assert_eq!(rt.state.selected, Some(Target::Question(57)));
        press(&mut rt, Key::Down, Mods::default());
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-decay".into())));
        typed(&mut rt, "k");
        press(&mut rt, Key::Up, Mods::default());
        assert_eq!(rt.state.selected, Some(Target::Question(41)));
        rt.state.select(Some(Target::Lead("lead-lint".into())));
        typed(&mut rt, "n");
        assert_eq!(rt.state.selected, Some(Target::Question(41)));
        rt.state.select(Some(Target::Permission("perm-3".into())));
        typed(&mut rt, "n");
        assert_eq!(rt.state.selected, Some(Target::Question(41)), "n wraps");

        let mut rt = runtime(None);
        typed(&mut rt, "k");
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-prune".into())), "k from home starts at the last row");
        press(&mut rt, Key::Escape, Mods::default());
        assert_eq!(rt.state.selected, None);
        typed(&mut rt, "n");
        assert_eq!(rt.state.selected, Some(Target::Question(41)), "n from home is the oldest that needs you");
    }

    #[test]
    fn a_held_key_repeats_only_to_move_the_cursor() {
        let mut rt = runtime(Some(Target::Permission("perm-1".into())));
        rt.key(KeyEvent { key: Key::Text("y".into()), mods: Mods::default() });
        rt.frame(1.0 / 60.0);
        for _ in 0..3 {
            rt.repeat_key(KeyEvent { key: Key::Text("y".into()), mods: Mods::default() });
            rt.frame(1.0 / 60.0);
        }
        assert_eq!(rt.state.actions.pending().len(), 1, "one answer, not one per row");
        assert_eq!(rt.state.selected, Some(Target::Permission("perm-3".into())));
        rt.repeat_key(KeyEvent { key: Key::Text("k".into()), mods: Mods::default() });
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-decay".into())), "k repeats");
        assert!(crate::decide::repeatable(&Key::Down) && crate::decide::repeatable(&Key::Text("k".into())));
        for key in [Key::Text("y".into()), Key::Text("x".into()), Key::Text("z".into()), Key::Text("n".into()), Key::Escape, Key::Enter] {
            assert!(!crate::decide::repeatable(&key), "{key:?}");
        }
    }

    #[test]
    fn n_says_when_nothing_else_needs_you() {
        let mut rt = runtime(None);
        rt.state.model = Model::default();
        rt.frame(1.0 / 60.0);
        typed(&mut rt, "n");
        assert_eq!(rt.state.actions.notice().map(|t| t.text()).as_deref(), Some("Nothing needs you"));
        assert!(rt.find("home").is_some());

        let mut rt = runtime(None);
        for id in ["perm-1", "perm-3"] {
            rt.state.model.apply_event(
                "chief",
                crate::api::Event { kind: "permission.resolved".into(), key: format!("permission:{id}"), ..Default::default() },
            );
        }
        rt.state.model.apply_event(
            "9f2c1a",
            crate::api::Event { kind: "permission.resolved".into(), key: "permission:perm-3".into(), ..Default::default() },
        );
        for id in [41, 57] {
            rt.state.model.apply_event(
                "chief",
                crate::api::Event {
                    kind: "lead_question.changed".into(),
                    key: format!("question:{id}"),
                    data: json!({"question_id": id, "chief_id": "chief-topics", "state": "answered", "updated_at": i64::MAX}),
                    ..Default::default()
                },
            );
        }
        rt.frame(1.0 / 60.0);
        typed(&mut rt, "n");
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-decay".into())));
        typed(&mut rt, "n");
        assert_eq!(rt.state.actions.notice().map(|t| t.text()).as_deref(), Some("That is the only one that needs you"));
    }

    /// Every text of the queue stays inside the queue column and inside its own row at each
    /// frame of a selection change: nothing flies in from another row's place.
    fn assert_rows_hold_their_text(rt: &rune::Runtime<State>, when: &str) {
        let elements = rt.elements();
        let column = elements.iter().find(|e| e.key.as_deref() == Some("queue")).map(|e| e.rect).expect("queue");
        let rows: Vec<(&str, [f32; 4], &str)> = elements
            .iter()
            .filter(|e| !e.exiting)
            .filter_map(|e| e.key.as_deref().filter(|k| k.starts_with("row-")).map(|k| (k, e.rect, e.path.as_str())))
            .collect();
        for e in elements.iter().filter(|e| e.text.is_some() && e.path.contains("queue-scroll")) {
            let [x, y, w, h] = e.rect;
            let text = e.text.as_deref().unwrap_or_default();
            assert!(
                x >= column[0] - 0.5 && x + w <= column[0] + column[2] + 0.5,
                "{when}: {text:?} at {:?} runs out of the queue column {column:?} (exiting: {})",
                e.rect,
                e.exiting
            );
            if let Some((key, row, _)) = rows.iter().find(|(_, _, path)| e.path.starts_with(path) && e.path.len() > path.len()) {
                assert!(
                    y >= row[1] - 0.5 && y + h <= row[1] + row[3] + 0.5 && x >= row[0] - 0.5 && x + w <= row[0] + row[2] + 0.5,
                    "{when}: {text:?} at {:?} sits outside its row {key} at {row:?}",
                    e.rect
                );
            }
        }
    }

    #[test]
    fn a_selection_change_moves_no_text_out_of_its_row() {
        let mut rt = runtime(Some(Target::Question(57)));
        rt.frame(1.0);
        rt.click("row-lead-lead-decay");
        let mut at = 0.0;
        for dt in [0.0, 0.016, 0.034, 0.05, 0.1, 0.2, 0.4] {
            rt.frame(dt);
            at += dt;
            assert_rows_hold_their_text(&rt, &format!("{:.0}ms after the click", at * 1000.0));
        }
        rt.click("row-permission-perm-1");
        for dt in [0.0, 0.016, 0.034, 0.05, 0.1, 0.2] {
            rt.frame(dt);
            assert_rows_hold_their_text(&rt, "selecting the next row");
        }
    }

    /// No text of the focus sheet travels while the sheet changes to another row's: each lands
    /// in its place, as a new page would.
    fn assert_sheet_texts_land(rt: &rune::Runtime<State>, when: &str) {
        let elements = rt.elements();
        let sheet = elements.iter().find(|e| e.key.as_deref() == Some("focus")).map(|e| e.rect).expect("focus");
        for e in elements.iter().filter(|e| e.text.is_some() && e.path.contains("focus-scroll") && !e.exiting) {
            let text = e.text.as_deref().unwrap_or_default();
            let [x, _, w, _] = e.rect;
            assert!(
                x >= sheet[0] - 0.5 && x + w <= sheet[0] + sheet[2] + 0.5,
                "{when}: {text:?} at {:?} outside the sheet {sheet:?}",
                e.rect
            );
            let moved = e.rect.iter().zip(e.target.iter()).any(|(a, b)| (a - b).abs() > 0.5);
            assert!(!moved, "{when}: {text:?} travels from {:?} to {:?}", e.rect, e.target);
        }
    }

    #[test]
    fn a_sheet_change_moves_no_text_across_the_sheet() {
        let mut rt = runtime(Some(Target::Lead("lead-gate".into())));
        rt.frame(1.0);
        for next in ["row-lead-lead-docs", "row-lead-lead-lint", "row-question-41", "row-lead-lead-decay"] {
            rt.click(next);
            for dt in [0.0, 0.016, 0.034, 0.05, 0.1, 0.2, 0.4] {
                rt.frame(dt);
                assert_sheet_texts_land(&rt, next);
            }
        }
    }

    /// Every text of a home line stays inside its line.
    fn assert_home_lines_hold_their_text(rt: &rune::Runtime<State>, when: &str) {
        let elements = rt.elements();
        let lines: Vec<(&str, [f32; 4], &str)> = elements
            .iter()
            .filter(|e| !e.exiting)
            .filter_map(|e| {
                e.key.as_deref().filter(|k| k.starts_with("home-lead-") && !k.contains('/')).map(|k| (k, e.rect, e.path.as_str()))
            })
            .collect();
        for e in elements.iter().filter(|e| e.text.is_some() && !e.exiting) {
            if let Some((key, line, _)) = lines.iter().find(|(_, _, path)| e.path.starts_with(path) && e.path.len() > path.len()) {
                let [x, y, w, h] = e.rect;
                assert!(
                    y >= line[1] - 0.5 && y + h <= line[1] + line[3] + 0.5 && x >= line[0] - 0.5 && x + w <= line[0] + line[2] + 0.5,
                    "{when}: {:?} at {:?} sits outside its line {key} at {line:?}",
                    e.text,
                    e.rect
                );
            }
        }
    }

    #[test]
    fn switching_between_home_and_a_sheet_moves_no_text() {
        let mut rt = runtime(None);
        rt.frame(1.0);
        for next in ["home-lead-tidepool", "wordmark", "row-lead-lead-lint", "wordmark", "home-lead-hero", "row-question-41", "wordmark"] {
            rt.click(next);
            for dt in [0.0, 0.016, 0.034, 0.05, 0.1, 0.2, 0.4] {
                rt.frame(dt);
                assert_sheet_texts_land(&rt, next);
                assert_home_lines_hold_their_text(&rt, next);
                assert_rows_hold_their_text(&rt, next);
            }
        }
        let closed = crate::api::Event {
            kind: "lead.changed".into(),
            key: "lead:lead-sse".into(),
            data: json!({"session_id": "lead-sse", "chief_session_id": "chief-topics", "handle": "anvil-serve-sse",
                "label": "serve: SSE event stream for the GUI", "display_state": "closed", "closed_by": "chief",
                "closed_at": fixture::NOW, "last_activity_at": fixture::NOW, "unseen": true}),
            ..Default::default()
        };
        let (updates, inbox) = mpsc::channel();
        rt.state.inbox = Some(inbox);
        updates.send(Update::Stream("chief".into(), crate::wire::StreamMsg::Event(closed))).unwrap();
        for dt in [0.0, 0.016, 0.034, 0.05, 0.1, 0.2, 0.4] {
            rt.frame(dt);
            assert_sheet_texts_land(&rt, "a new line at the top");
            assert_home_lines_hold_their_text(&rt, "a new line at the top");
            assert_rows_hold_their_text(&rt, "its row leaving the queue");
        }
        assert!(rt.find("home-lead-sse").is_some());
    }

    #[test]
    fn a_selection_change_across_chief_handled_rows_moves_no_text_out_of_its_row() {
        let mut rt = runtime(Some(Target::Question(41)));
        rt.click("handled-fold");
        rt.frame(1.0);
        rt.click("row-handled-33");
        rt.frame(1.0);
        for next in ["row-handled-31", "row-handled-35", "row-handled-33"] {
            rt.click(next);
            for dt in [0.0, 0.016, 0.034, 0.05, 0.1, 0.2] {
                rt.frame(dt);
                assert_rows_hold_their_text(&rt, next);
            }
        }
    }

    /// Every text of the chief pane stays inside the pane and inside its own message.
    fn assert_lines_hold_their_text(rt: &rune::Runtime<State>, when: &str) {
        let elements = rt.elements();
        let pane = elements.iter().find(|e| e.key.as_deref() == Some("chief-pane")).map(|e| e.rect).expect("chief pane");
        let lines: Vec<(&str, [f32; 4], &str)> = elements
            .iter()
            .filter(|e| !e.exiting)
            .filter_map(|e| {
                e.key.as_deref().filter(|k| k.starts_with("chief-line-") && !k.contains('/')).map(|k| (k, e.rect, e.path.as_str()))
            })
            .collect();
        for e in elements.iter().filter(|e| e.text.is_some() && e.path.contains("chief-msgs")) {
            let [x, y, w, h] = e.rect;
            let text = e.text.as_deref().unwrap_or_default();
            assert!(
                x >= pane[0] - 0.5 && x + w <= pane[0] + pane[2] + 0.5,
                "{when}: {text:?} at {:?} runs out of the pane {pane:?}",
                e.rect
            );
            let hover_time = e.key.as_deref().is_some_and(|k| k.ends_with("/time"));
            if let Some((key, line, _)) =
                lines.iter().find(|(_, _, path)| !hover_time && e.path.starts_with(path) && e.path.len() > path.len())
            {
                assert!(
                    y >= line[1] - 0.5 && y + h <= line[1] + line[3] + 0.5,
                    "{when}: {text:?} at {:?} sits outside its message {key} at {line:?}",
                    e.rect
                );
            }
        }
    }

    #[test]
    fn a_new_chief_message_moves_no_text_out_of_its_line() {
        use crate::chat::{ChiefNews, Line, Role};
        let mut rt = runtime(Some(Target::Question(41)));
        rt.state.set_chief_open(true);
        rt.frame(0.0);
        rt.frame(1.0);
        let (tx, inbox) = mpsc::channel();
        rt.state.inbox = Some(inbox);
        let line = |id: &str, you: bool, text: &str| Update::Chief {
            chief: "chief-topics".into(),
            news: ChiefNews::Line(Line {
                id: id.into(),
                role: if you { Role::You } else { Role::Chief },
                parts: vec![(0, text.into())],
                quote: None,
                at: fixture::NOW,
                pending: false,
                finish: String::new(),
                files: Vec::new(),
                compacted: None,
            }),
        };
        tx.send(line("n1", true, "What else is blocked?")).unwrap();
        for dt in [0.0, 0.016, 0.034, 0.05, 0.1, 0.2] {
            rt.frame(dt);
            assert_lines_hold_their_text(&rt, "after a prompt arrives");
        }
        tx.send(line("n2", false, "Only **@studio-alerts**, which has no proposal.")).unwrap();
        for dt in [0.0, 0.016, 0.034, 0.05, 0.1, 0.2] {
            rt.frame(dt);
            assert_lines_hold_their_text(&rt, "after a reply arrives");
        }
    }

    /// A 100-character token with no break in it: wider than the sheet's column in mono.
    const TOKEN: &str = "unbrokentokenunbrokentokenunbrokentokenunbrokentokenunbrokentokenunbrokentokenunbrokentokenunbrokent";

    /// Every text under `scope` holding the token wraps it: no visual line holds the whole token,
    /// which would run past the column, and no text element runs past `edge`. Lines are found by
    /// hit-testing each line's left edge for its first byte.
    fn assert_token_wraps(rt: &rune::Runtime<State>, scope: &str, edge: &str) {
        let elements = rt.elements();
        let area = elements.iter().find(|e| e.key.as_deref() == Some(edge)).map(|e| e.rect).expect(edge);
        let mut seen = false;
        for e in elements.iter().filter(|e| e.text.is_some() && e.path.contains(scope)) {
            assert!(e.rect[0] + e.rect[2] <= area[0] + area[2] + 0.5, "{:?} at {:?} runs past {edge} at {area:?}", e.text, e.rect);
            let text = e.text.as_deref().unwrap_or_default();
            let Some(at) = text.find(TOKEN) else { continue };
            seen = true;
            let line = e.text_style.as_ref().map_or(20.0, |style| style.line_height);
            let mut starts: Vec<usize> = (0..)
                .map(|n| e.rect[1] + line * (n as f32 + 0.5))
                .take_while(|y| *y < e.rect[1] + e.rect[3])
                .filter_map(|y| rt.text_offset_at(&e.path, e.rect[0] + 0.5, y))
                .collect();
            starts.dedup();
            starts.push(text.len());
            let whole = starts.windows(2).any(|pair| pair[0] <= at && at + TOKEN.len() <= pair[1]);
            assert!(!whole, "under {scope}, one line holds the whole token: {text:?} (line starts {starts:?})");
        }
        assert!(seen, "the token shows under {scope}");
    }

    #[test]
    fn a_long_unbroken_token_wraps_inside_the_chief_pane_the_report_and_a_question() {
        use crate::chat::{ChiefNews, Line, Role};
        let mut rt = runtime(Some(Target::Question(41)));
        rt.state.set_chief_open(true);
        rt.frame(0.0);
        let (tx, inbox) = mpsc::channel();
        rt.state.inbox = Some(inbox);
        let reply = format!("- **Commit:** `{TOKEN}` (\"Add notes.md\")\n- Bare: {TOKEN}");
        tx.send(Update::Chief {
            chief: "chief-topics".into(),
            news: ChiefNews::Line(Line {
                id: "n1".into(),
                role: Role::Chief,
                parts: vec![(0, reply.clone())],
                quote: None,
                at: fixture::NOW,
                pending: false,
                finish: String::new(),
                files: Vec::new(),
                compacted: None,
            }),
        })
        .unwrap();
        let lead = crate::api::Event {
            kind: "lead.changed".into(),
            key: "lead:lead-lint".into(),
            data: json!({"session_id": "lead-lint", "chief_session_id": "chief-topics", "handle": "tally-lint", "display_state": "done",
                "result": reply}),
            ..Default::default()
        };
        tx.send(Update::Stream("chief".into(), crate::wire::StreamMsg::Event(lead))).unwrap();
        let question = crate::api::Event {
            kind: "lead_question.changed".into(),
            key: "question:41".into(),
            data: json!({"question_id": 41, "lead_id": "lead-retry", "chief_id": "chief-topics", "state": "open", "updated_at": i64::MAX,
                "body": format!("Which commit? I made `{TOKEN}` and {TOKEN} on the branch.")}),
            ..Default::default()
        };
        tx.send(Update::Stream("chief".into(), crate::wire::StreamMsg::Event(question))).unwrap();
        rt.frame(0.1);
        rt.frame(0.1);
        assert_token_wraps(&rt, "chief-msgs", "chief-pane");
        assert_token_wraps(&rt, "focus-message", "focus");
        rt.click("row-lead-lead-lint");
        rt.frame(0.1);
        assert_token_wraps(&rt, "report", "focus");
    }

    #[test]
    fn a_poll_that_moves_the_link_targets_relinks_and_paints() {
        let mut rt = runtime(None);
        for _ in 0..3 {
            rt.frame(1.0 / 60.0);
        }
        assert!(!poll(&mut rt.state, 1.0, &mut Tx::default()), "nothing to paint once settled");
        let mut event = crate::fixture::diagram_report();
        let data = event.data.to_string().replace("lead-lint", "lead-twin").replace("/tally/", "/ferry/");
        event.key = "lead:lead-twin".into();
        event.data = serde_json::from_str(&data).expect("a lead decodes");
        rt.state.model.apply(model::Update::Stream("chief".into(), crate::wire::StreamMsg::Event(event)));
        assert!(poll(&mut rt.state, 1.0, &mut Tx::default()), "a second #412 unlinks the first");
        assert_eq!(rt.state.linking.targets.prs.get(&412).map(|urls| urls.len()), Some(2));
    }

    fn runtime_at(size: (f32, f32), selected: Option<Target>) -> rune::Runtime<State> {
        let mut rt = crate::app::hooks(App::new(spec())).headless_runtime(size, Env::new(true, 2.0));
        rt.window_focus(true);
        rt.state.select(selected);
        rt.frame(0.0);
        rt
    }

    fn rect_of(rt: &rune::Runtime<State>, key: &str) -> [f32; 4] {
        rt.elements().into_iter().find(|e| e.key.as_deref() == Some(key)).map(|e| e.rect).unwrap_or_else(|| panic!("no {key}"))
    }

    /// Adds the rows that stretch a queue row's line: a long handle, the widest age (`99h59`) and a
    /// change count.
    fn add_widest_rows(rt: &mut rune::Runtime<State>) {
        let lead = json!({"session_id": "lead-long", "chief_session_id": "chief-topics", "handle": "stop-leads-opening-apps-on-the-desktop",
            "label": "Stop leads opening apps", "display_state": "done", "state_since": crate::fixture::NOW - 3 * 60_000,
            "created_at": crate::fixture::NOW - 9 * 60_000});
        let event = crate::api::Event { kind: "lead.changed".into(), key: "lead:lead-long".into(), data: lead, ..Default::default() };
        rt.state.model.apply(Update::Stream("chief".into(), StreamMsg::Event(event)));
        let oldest = json!({"session_id": "lead-old", "chief_session_id": "chief-topics", "handle": "weekend-soak-test-runner",
            "label": "Soak test", "display_state": "working", "created_at": crate::fixture::NOW - (99 * 60 + 59) * 60_000 - 1});
        let event = crate::api::Event { kind: "lead.changed".into(), key: "lead:lead-old".into(), data: oldest, ..Default::default() };
        rt.state.model.apply(Update::Stream("chief".into(), StreamMsg::Event(event)));
        rt.state.model.apply(Update::Stream("chief".into(), StreamMsg::Event(crate::fixture::two_changes())));
        rt.frame(0.0);
    }

    #[test]
    fn a_lead_sheet_is_titled_by_its_label_and_names_its_handle() {
        let text_of = |rt: &rune::Runtime<State>, key: &str| {
            rt.elements().into_iter().find(|e| e.key.as_deref() == Some(key)).and_then(|e| e.text).unwrap_or_else(|| panic!("no {key}"))
        };
        for (target, label, handle) in [
            (Target::Lead("lead-decay".into()), "Apply the daily tide decay", "@tide-decay"),
            (Target::Lead("lead-lint".into()), "Add lint rules for deploy-gate owners", "@tally-lint"),
            (Target::Lead("lead-gate".into()), "Map deploy-gate owners from CODEOWNERS", "@gate-owners"),
        ] {
            let rt = runtime(Some(target.clone()));
            assert_eq!(text_of(&rt, "focus-title"), label, "{target:?}");
            assert_eq!(text_of(&rt, "focus-handle"), format!("· {handle}"), "{target:?}");
        }
        let rt = runtime(Some(Target::Question(41)));
        assert_eq!(text_of(&rt, "lead-title"), "Stop flaky e2e tests blocking the deploy gate", "a question's page header");
        assert_eq!(text_of(&rt, "focus-handle"), "· @pipeline-retry");
    }

    #[test]
    fn each_card_says_what_brodie_asked_beside_the_label() {
        let asked_of = |target: Target| {
            let key = if matches!(target, Target::Question(_)) { "lead-asked" } else { "focus-asked" };
            let rt = runtime(Some(target));
            rt.elements().into_iter().find(|e| e.key.as_deref() == Some(key)).and_then(|e| e.text)
        };
        assert_eq!(
            asked_of(Target::Question(41)).as_deref(),
            Some("You answered 'Make the deploy gate retry flaky e2e runs?': Yes, but keep it bounded"),
            "the question card"
        );
        assert_eq!(
            asked_of(Target::Lead("lead-lint".into())).as_deref(),
            Some("You asked: Add a lint rule so every deploy gate names an owner, as a warning until January")
        );
        assert_eq!(
            asked_of(Target::Lead("lead-decay".into())).as_deref(),
            Some("You asked: Get tidepool's tides current before the ferry milestone via @tidepool-sync"),
            "the failed card"
        );
        assert_eq!(
            asked_of(Target::Lead("lead-sse".into())).as_deref(),
            Some("Brief: Add an SSE event stream to anvil serve for the GUI"),
            "a lead with no asked shows its brief"
        );
        assert_eq!(
            asked_of(Target::Question(57)).as_deref(),
            Some("Brief: Pick how studio-site escalates unacked pages"),
            "a question card's lead with no asked"
        );

        let rt = runtime(None);
        let help = |key: &str| rt.elements().into_iter().find(|e| e.key.as_deref() == Some(key)).and_then(|e| e.help);
        assert_eq!(
            help("row-lead-lead-lint").as_deref(),
            Some(
                "@tally-lint · Add lint rules for deploy-gate owners · You asked: Add a lint rule so every deploy gate names an owner, as a warning until January"
            )
        );
        assert_eq!(
            help("row-lead-lead-sse").as_deref(),
            Some("@anvil-serve-sse · serve: SSE event stream for the GUI · Brief: Add an SSE event stream to anvil serve for the GUI")
        );
        assert_eq!(
            help("row-lead-lead-docs").as_deref(),
            Some("@serve-docs · Document the serve contract's v1 writes"),
            "a brief not read"
        );
    }

    #[test]
    fn a_card_whose_lead_has_no_asked_reads_its_brief_once_the_selection_holds() {
        let briefs = |rt: &rune::Runtime<State>| -> Vec<serde_json::Value> {
            rt.state.actions.reads().iter().filter(|c| c.method == "message.list_user").map(|c| c.params.clone()).collect()
        };
        let mut rt = runtime(None);
        rt.state.briefs.clear();
        rt.update(|s: &mut State, _: &mut Tx| s.select(Some(Target::Lead("lead-sse".into()))));
        rt.frame(0.0);
        assert!(briefs(&rt).is_empty(), "nothing read before the selection holds");
        rt.frame(crate::focus::DWELL + 0.05);
        rt.frame(1.0 / 60.0);
        assert_eq!(briefs(&rt), vec![json!({"session_id": "lead-sse"})], "read once");

        rt.update(|s: &mut State, _: &mut Tx| {
            s.brief_arrived("lead-sse".into(), Some("Stream serve events".into()));
        });
        rt.frame(1.0 / 60.0);
        let asked = rt.elements().into_iter().find(|e| e.key.as_deref() == Some("focus-asked")).and_then(|e| e.text);
        assert_eq!(asked.as_deref(), Some("Brief: Stream serve events"));

        rt.update(|s: &mut State, _: &mut Tx| s.select(Some(Target::Question(57))));
        rt.frame(crate::focus::DWELL + 0.05);
        assert_eq!(briefs(&rt)[1..], [json!({"session_id": "lead-alerts"})], "a question card reads its lead's");

        rt.update(|s: &mut State, _: &mut Tx| {
            s.brief_arrived("lead-alerts".into(), None);
        });
        rt.frame(1.0 / 60.0);
        rt.frame(1.0);
        assert_eq!(briefs(&rt).len(), 2, "a failed read isn't repeated while the selection holds");
        assert!(rt.find("focus-asked").is_none(), "a failed read shows nothing");

        rt.update(|s: &mut State, _: &mut Tx| s.select(Some(Target::Lead("lead-lint".into()))));
        rt.frame(crate::focus::DWELL + 0.05);
        assert_eq!(briefs(&rt).len(), 2, "a lead with an asked reads nothing");
        rt.update(|s: &mut State, _: &mut Tx| s.select(Some(Target::Question(57))));
        rt.frame(crate::focus::DWELL + 0.05);
        assert_eq!(briefs(&rt)[2..], [json!({"session_id": "lead-alerts"})], "a failed read is tried again on the next selection");

        rt.update(|s: &mut State, _: &mut Tx| {
            s.brief_arrived("lead-alerts".into(), Some(String::new()));
        });
        rt.update(|s: &mut State, _: &mut Tx| s.select(Some(Target::Lead("lead-lint".into()))));
        rt.frame(crate::focus::DWELL + 0.05);
        rt.update(|s: &mut State, _: &mut Tx| s.select(Some(Target::Question(57))));
        rt.frame(crate::focus::DWELL + 0.05);
        assert_eq!(briefs(&rt).len(), 4, "and so is one that found no brief");

        rt.update(|s: &mut State, _: &mut Tx| {
            s.brief_arrived("lead-alerts".into(), Some("Escalate pages".into()));
        });
        rt.update(|s: &mut State, _: &mut Tx| s.select(Some(Target::Lead("lead-lint".into()))));
        rt.frame(crate::focus::DWELL + 0.05);
        rt.update(|s: &mut State, _: &mut Tx| s.select(Some(Target::Question(57))));
        rt.frame(crate::focus::DWELL + 0.05);
        assert_eq!(briefs(&rt).len(), 4, "a found brief is kept for the run");
    }

    #[test]
    fn a_closed_leads_sheet_reads_its_brief_from_its_chiefs_host() {
        let briefs = |rt: &rune::Runtime<State>| -> Vec<(String, serde_json::Value)> {
            let reads = rt.state.actions.reads();
            reads.iter().filter(|c| c.method == "message.list_user").map(|c| (c.socket.clone(), c.params.clone())).collect()
        };
        let mut rt = runtime(None);
        rt.state.briefs.clear();
        rt.update(|s: &mut State, _: &mut Tx| s.select(Some(Target::Closed("lead-tidepool".into()))));
        rt.frame(crate::focus::DWELL + 0.05);
        let socket = rt.state.model.chief_socket("chief-topics").unwrap();
        assert_eq!(briefs(&rt), vec![(socket.clone(), json!({"session_id": "lead-tidepool"}))]);

        rt.update(|s: &mut State, _: &mut Tx| {
            s.brief_arrived("lead-tidepool".into(), Some("Fix tidepool's sync".into()));
        });
        rt.frame(1.0 / 60.0);
        let asked = rt.elements().into_iter().find(|e| e.key.as_deref() == Some("focus-asked")).and_then(|e| e.text);
        assert_eq!(asked.as_deref(), Some("Brief: Fix tidepool's sync"));

        rt.update(|s: &mut State, _: &mut Tx| s.select(Some(Target::Permission("perm-1".into()))));
        rt.frame(crate::focus::DWELL + 0.05);
        assert_eq!(briefs(&rt)[1..], [(socket, json!({"session_id": "lead-flaky"}))], "a permission's card reads its lead's");
    }

    #[test]
    fn a_late_failed_or_empty_brief_read_keeps_a_found_brief() {
        let mut rt = runtime(None);
        rt.update(|s: &mut State, _: &mut Tx| {
            s.briefs.insert("lead-alerts".into(), crate::focus::Brief::Found("Escalate pages".into()));
            s.brief_arrived("lead-alerts".into(), None);
            s.brief_arrived("lead-alerts".into(), Some(String::new()));
        });
        assert_eq!(rt.state.briefs.get("lead-alerts"), Some(&crate::focus::Brief::Found("Escalate pages".into())));
    }

    #[test]
    fn briefs_of_leads_that_left_are_forgotten() {
        let mut rt = runtime(None);
        rt.update(|s: &mut State, _: &mut Tx| {
            for lead in ["lead-tidepool", "lead-gone"] {
                s.briefs.insert(lead.into(), crate::focus::Brief::Found("Fix it".into()));
            }
        });
        rt.frame(1.0 / 60.0);
        let kept: Vec<&str> = rt.state.briefs.keys().map(String::as_str).collect();
        assert_eq!(kept, ["lead-alerts", "lead-sse", "lead-tidepool"], "an open or closed lead's stays");
    }

    #[test]
    fn a_card_whose_lead_has_an_asked_of_an_unknown_kind_reads_its_brief() {
        let mut rt = runtime(None);
        rt.state.briefs.clear();
        let lead = serde_json::from_value(json!({
            "type": "lead.changed", "key": "lead:lead-lint", "class": "state", "scope": "global",
            "data": {"session_id": "lead-lint", "chief_session_id": "chief-topics", "handle": "tally-lint", "display_state": "done",
                "asked": {"kind": "guessed", "text": "Add a lint rule"}}
        }))
        .unwrap();
        rt.update(|s: &mut State, _: &mut Tx| {
            s.model.apply_event("chief", lead);
            s.select(Some(Target::Lead("lead-lint".into())));
        });
        rt.frame(crate::focus::DWELL + 0.05);
        let reads = rt.state.actions.reads().iter().filter(|c| c.method == "message.list_user").count();
        assert_eq!(reads, 1);

        rt.update(|s: &mut State, _: &mut Tx| {
            s.brief_arrived("lead-lint".into(), Some("Lint deploy gates".into()));
        });
        rt.frame(1.0 / 60.0);
        let asked = rt.elements().into_iter().find(|e| e.key.as_deref() == Some("focus-asked")).and_then(|e| e.text);
        assert_eq!(asked.as_deref(), Some("Brief: Lint deploy gates"));
    }

    #[test]
    fn every_row_kind_shows_one_status_line_under_its_handle() {
        let mut rt = runtime_at((1440.0, 1400.0), None);
        kinds(&mut rt.state, Some(Target::Question(41)));
        rt.frame(0.0);
        let line = |row: &str| {
            let element = rt
                .elements()
                .into_iter()
                .find(|e| e.key.as_deref() == Some(&format!("row-{row}/line")) || e.key.as_deref() == Some(&format!("row-{row}/status")));
            element.unwrap_or_else(|| panic!("row-{row} has no status line"))
        };
        for (row, status) in [
            ("question-41", "Cap retries at 5, or time-box the retry loop to 10 minutes?"),
            ("permission-perm-1", "Wants to run npm run e2e -- --project=staging --repeat-each=5"),
            ("lead-lead-decay", "Failed: go test ./tides/decay/... failed to build"),
            ("lead-lead-lint", "PR #412 · review required · checks passing"),
            ("lead-lead-sse", "PR #231 merged"),
            ("lead-lead-ferry", "PR #318 approved · merge"),
            ("lead-lead-disk", "Disk picks for you"),
            ("lead-lead-bare", "Done"),
            ("lead-lead-tidepool", "Waiting on #427 review"),
            ("lead-lead-docs", "idle"),
        ] {
            let element = line(row);
            assert_eq!(element.text.as_deref(), Some(status), "row-{row}");
            assert!(element.rect[3] <= 21.0, "row-{row}'s status is one line, {:?}", element.rect);
        }
        let working = line("lead-lead-gate");
        assert!(working.text.as_deref().is_none_or(str::is_empty), "a working row shows no status text: {:?}", working.text);
    }

    #[test]
    fn queue_ages_share_one_right_edge_inside_the_column_and_working_rows_show_no_snippet() {
        for width in [1280.0, 1600.0, 2300.0] {
            let mut rt = runtime_at((width, 900.0), None);
            add_widest_rows(&mut rt);
            let queue = rect_of(&rt, "queue");
            let elements = rt.elements();
            let ages: Vec<_> = elements
                .iter()
                .filter(|e| e.key.as_deref().is_some_and(|k| k.starts_with("row-") && k.ends_with("/age") && k.matches('/').count() == 1))
                .collect();
            assert!(ages.len() >= 8, "{width}: every row has an age, found {}", ages.len());
            assert!(ages.iter().any(|e| e.text.as_deref() == Some("99h59")), "{width}: the widest age shows");
            let edge = ages[0].rect[0] + ages[0].rect[2];
            for age in &ages {
                let right = age.rect[0] + age.rect[2];
                assert!((right - edge).abs() < 0.5, "{width}: {:?} ends at {right}, not {edge}", age.key);
                let row = age.key.as_deref().unwrap().trim_end_matches("/age");
                let handle = rect_of(&rt, &format!("{row}/handle"));
                assert!(handle[0] + handle[2] <= age.rect[0] + 0.5, "{width}: {row}'s handle runs into its age");
                if let Some(changes) = elements.iter().find(|e| e.key.as_deref() == Some(format!("{row}/changes").as_str())) {
                    assert!(changes.rect[0] + changes.rect[2] <= age.rect[0] + 0.5, "{width}: {row}'s change count runs into its age");
                }
            }
            assert!(edge <= queue[0] + queue[2] - 23.5, "{width}: ages end at {edge}, past the row's padding in {queue:?}");
            for row in ["row-lead-lead-gate", "row-lead-lead-docs"] {
                assert!(rt.find(&format!("{row}/line")).is_none(), "{width}: {row} shows a snippet");
            }
            let gate = elements.iter().find(|e| e.key.as_deref() == Some("row-lead-lead-gate")).and_then(|e| e.help.clone());
            assert_eq!(
                gate.as_deref(),
                Some("@gate-owners · Searching · Map deploy-gate owners from CODEOWNERS"),
                "{width}: the snippet moves to the tooltip"
            );
            let home: Vec<_> = elements
                .iter()
                .filter(|e| e.key.as_deref().is_some_and(|k| k.starts_with("home-") && k.ends_with("/age")))
                .map(|e| (e.key.clone().unwrap(), e.rect))
                .collect();
            assert!(home.len() >= 2, "{width}: home lists its closed leads");
            for (key, rect) in &home {
                assert!((rect[0] + rect[2] - (home[0].1[0] + home[0].1[2])).abs() < 0.5, "{width}: {key} leaves home's age column");
                let handle = rect_of(&rt, &key.replace("/age", "/handle"));
                assert!(handle[0] + handle[2] <= rect[0] + 0.5, "{width}: {key}'s handle runs into its age");
            }
            let clipped: Vec<_> = rt.overflow_warnings().into_iter().map(|w| format!("{w:?}")).filter(|w| w.contains("queue")).collect();
            assert!(clipped.is_empty(), "{width}: {clipped:?}");
        }
    }

    #[test]
    fn a_lead_page_and_its_dock_share_the_pane_centre_at_every_width() {
        for width in [1280.0, 1600.0, 2300.0] {
            let rt = runtime_at((width, 900.0), Some(Target::Lead("lead-lint".into())));
            let pane = rect_of(&rt, "focus");
            let page = rect_of(&rt, "lead-page");
            let column = rect_of(&rt, "focus-lead");
            let centre = |r: [f32; 4]| r[0] + r[2] / 2.0;
            assert!((centre(pane) - centre(page)).abs() < 0.5, "{width}: page {page:?} off the centre of {pane:?}");
            let room = pane[2] - 2.0 * theme::SHEET_GUTTER - theme::SIDE_EXTRA;
            let want = theme::SHEET_MEASURE.min(room);
            assert!((column[2] - want).abs() < 0.5, "{width}: column is {} wide, want {want}", column[2]);
            let accept = rect_of(&rt, "dock-close");
            assert!((accept[0] + accept[2] - (column[0] + column[2])).abs() < 0.5, "{width}: the dock ends where the column does");
        }
    }

    /// Runs `check` at each window size and chosen text size layouts must hold at, one test each so
    /// the runner spreads them over its threads; 1100pt at 2x lays out at its effective zoom,
    /// 1100/640.
    macro_rules! at_each_size {
        ($check:ident) => {
            mod $check {
                #[test]
                fn at_1440x900_1x() {
                    super::$check((1440.0, 900.0), 1.0)
                }
                #[test]
                fn at_1440x900_1_5x() {
                    super::$check((1440.0, 900.0), 1.5)
                }
                #[test]
                fn at_1440x900_1_75x() {
                    super::$check((1440.0, 900.0), 1.75)
                }
                #[test]
                fn at_1440x900_2x() {
                    super::$check((1440.0, 900.0), 2.0)
                }
                #[test]
                fn at_1280x800_2x() {
                    super::$check((1280.0, 800.0), 2.0)
                }
                #[test]
                fn at_1512x982_2x() {
                    super::$check((1512.0, 982.0), 2.0)
                }
                #[test]
                fn at_960x900_1x() {
                    super::$check((960.0, 900.0), 1.0)
                }
                #[test]
                fn at_1100x800_2x() {
                    super::$check((1100.0, 800.0), 2.0)
                }
            }
        };
    }

    /// How far past its paragraph rune-kit's Markdown lets an inline code span run at some
    /// widths despite `wrap_anywhere`: a few points, more with spaces in it. A long word that
    /// didn't wrap, such as `fixture::LONG_TOKEN`, runs far further.
    const INLINE_CODE_OVERSHOOT: f32 = 6.0;

    /// Overflow `--tree` reports, less the rotated "Chief" rail label, which is known, and the
    /// inline code overshoot in the paragraphs of question 57 and handled answer 20 (no more than
    /// `INLINE_CODE_OVERSHOOT`), plus what Rune doesn't check: a vertical scroll viewport's
    /// children wider than it.
    fn unexpected_overflow(rt: &rune::Runtime<State>) -> Vec<String> {
        let elements = rt.elements();
        let by_path: BTreeMap<&str, &rune::ElementInfo> = elements.iter().map(|e| (e.path.as_str(), e)).collect();
        let past_viewports = elements.iter().filter(|e| !e.exiting).filter_map(|e| {
            let viewport = by_path.get(e.path.rsplit_once('/')?.0)?;
            let over = (e.rect[0] + e.rect[2] - viewport.rect[0] - viewport.rect[2]).max(viewport.rect[0] - e.rect[0]);
            (viewport.scroll_axes == [false, true] && over > 1.0)
                .then(|| format!("overflow: {} {over:.1}pt past its scroll viewport", e.path))
        });
        let inline_code = |w: &rune::OverflowWarning| {
            w.kind == rune::OverflowKind::UnbreakableWord
                && w.overflow_pt < INLINE_CODE_OVERSHOOT
                && (w.path.ends_with("focus-scroll-question-57/#0/focus-question/focus-message/focus-message-body/b0")
                    || w.path
                        .ends_with("focus-scroll-question-57/#0/lead-page/lead-cards/focus-question/focus-message/focus-message-body/b0")
                    || w.path
                        .ends_with("focus-scroll-handled-20/#0/focus-handled/handled-answer/#!handled-answer%2Ftext/handled-answer-md/b0"))
        };
        rt.overflow_warnings()
            .into_iter()
            .filter(|w| !w.path.ends_with("chief-rail/#1/#0") && !inline_code(w))
            .map(|w| w.message)
            .chain(past_viewports)
            .collect()
    }

    fn every_scene_lays_out_inside_its_parents(size: (f32, f32), zoom: f32) {
        let mut clipped = Vec::new();
        for (name, setup) in spec().scenes {
            let mut rt = crate::app::hooks(App::new(crate::app::spec())).headless_runtime(size, Env::new(true, 2.0));
            rt.update(|s: &mut State, _: &mut Tx| {
                setup(s);
                s.sizes.zoom = zoom;
            });
            rt.window_focus(true);
            rt.frame(0.0);
            rt.frame(5.0);
            assert_eq!(rt.zoom(), crate::sizing::effective_zoom(zoom, size.0));
            clipped.extend(unexpected_overflow(&rt).into_iter().map(|w| format!("{name} at {} x{zoom}: {w}", size.0)));
        }
        assert!(clipped.is_empty(), "{clipped:#?}");
    }

    at_each_size!(every_scene_lays_out_inside_its_parents);

    fn long_words_wrap_or_truncate_inside_their_boxes(size: (f32, f32), zoom: f32) {
        type Scene = (&'static str, fn(&mut State));
        let extras: [Scene; 2] = [
            ("waiting-sheet", |s| kinds(s, Some(Target::Lead("lead-tidepool".into())))),
            ("lookup-failed-recorded", |s| {
                scene(s, None);
                s.model.apply(Update::Stream("chief".into(), StreamMsg::Event(fixture::failed_lookup())));
                s.select(Some(Target::Lead("lead-lint".into())));
                s.toggle_recorded();
            }),
        ];
        let mut clipped = Vec::new();
        for &(name, setup) in spec().scenes.iter().chain(&extras) {
            let mut rt = crate::app::hooks(App::new(spec())).headless_runtime(size, Env::new(true, 2.0));
            rt.update(|s: &mut State, _: &mut Tx| {
                fixture::stretched(|| setup(s));
                s.sizes.zoom = zoom;
            });
            rt.window_focus(true);
            rt.frame(0.0);
            rt.frame(5.0);
            if name != "empty" {
                assert!(texts(&rt).iter().any(|t| t.contains(fixture::LONG_TOKEN)), "{name} shows the long token");
            }
            assert_eq!(rt.zoom(), crate::sizing::effective_zoom(zoom, size.0));
            clipped.extend(unexpected_overflow(&rt).into_iter().map(|w| format!("{name} at {} x{zoom}: {w}", size.0)));
        }
        assert!(clipped.is_empty(), "{clipped:#?}");
    }

    at_each_size!(long_words_wrap_or_truncate_inside_their_boxes);

    /// Toasts stand on the bar Brodie acts from next and cover nothing he reads: not the sheet's
    /// scroll area (its title and headings) or the chief's messages, as far as either shows, nor
    /// the queue's rows and group headings, the dock or a composer. Cases: a held answer with a
    /// notice on a sheet, on a handled sheet (no dock), under the chief's overlay (and with a
    /// seven-line draft), under the palette, and on home.
    fn toasts_cover_no_title_heading_or_bar(size: (f32, f32), zoom: f32) {
        type Case = (&'static str, fn(&mut State));
        let cases: [Case; 6] = [
            ("sheet", answer_held),
            ("handled", |s| {
                answer_held(s);
                s.handled.open = true;
                s.select(Some(Target::Handled(33)));
            }),
            ("sheet-chief", |s| {
                answer_held(s);
                s.chief_open = true;
            }),
            ("sheet-chief-draft", |s| {
                answer_held(s);
                s.chief_open = true;
                s.composer = TextEdit::new("one\ntwo\nthree\nfour\nfive\nsix\nseven");
            }),
            ("sheet-palette", |s| {
                answer_held(s);
                s.toggle_palette();
            }),
            ("home", |s| {
                answer_held(s);
                s.select(None);
            }),
        ];
        let clip = |a: [f32; 4], b: [f32; 4]| {
            let (x, y) = (a[0].max(b[0]), a[1].max(b[1]));
            [x, y, (a[0] + a[2]).min(b[0] + b[2]) - x, (a[1] + a[3]).min(b[1] + b[3]) - y]
        };
        let overlaps = |a: [f32; 4], b: [f32; 4]| {
            let both = clip(a, b);
            both[2] > 0.5 && both[3] > 0.5
        };
        let mut covered = Vec::new();
        for (name, setup) in cases {
            let mut rt = crate::app::hooks(App::new(spec())).headless_runtime(size, Env::new(true, 2.0));
            rt.window_focus(true);
            rt.update(|s: &mut State, _: &mut Tx| {
                fixture::stretched(|| setup(s));
                s.sizes.zoom = zoom;
                s.actions.say("Copied https://github.com/broderick-westrope/anvil/pull/1234#discussion_r1234567890", s.clock);
            });
            rt.frame(0.0);
            rt.frame(1.0);
            assert_eq!(rt.zoom(), crate::sizing::effective_zoom(zoom, size.0));
            if name == "handled" {
                assert_eq!(rt.state.selected, Some(Target::Handled(33)), "the handled sheet shows");
            }
            let elements = rt.elements();
            let key = |e: &rune::ElementInfo| e.key.clone().unwrap_or_default();
            let chief = elements.iter().find(|e| key(e) == "chief-pane" && !e.exiting).map(|e| e.rect);
            let shown = |e: &rune::ElementInfo| match chief {
                Some(chief) if key(e).starts_with("focus-") => [e.rect[0], e.rect[1], e.rect[2].min(chief[0] - e.rect[0]), e.rect[3]],
                _ => e.rect,
            };
            let read = |k: &str| ["queue", "dock", "chief-compose", "chief-msgs"].contains(&k) || k.starts_with("focus-scroll");
            let cards: Vec<_> = elements.iter().filter(|e| matches!(e.key.as_deref(), Some("toast" | "toast-notice"))).collect();
            assert_eq!(cards.len(), 2, "{name}: every toast shows");
            for card in &cards {
                for other in elements.iter().filter(|e| !e.exiting && read(&key(e))) {
                    let k = key(other);
                    if overlaps(card.rect, shown(other)) {
                        covered.push(format!("{name} at {size:?} x{zoom}: {:?} {:?} covers {k} {:?}", card.key, card.rect, shown(other)));
                    }
                }
                if card.rect[1] < 0.0 || card.rect[1] + card.rect[3] > size.1 / rt.zoom() + 0.5 {
                    covered.push(format!("{name} at {size:?} x{zoom}: {:?} {:?} leaves the window", card.key, card.rect));
                }
            }
        }
        assert!(covered.is_empty(), "{covered:#?}");
    }

    at_each_size!(toasts_cover_no_title_heading_or_bar);
}
