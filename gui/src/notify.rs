//! Desktop notifications, as the mock's `notifyLead`: when something newly needs Brodie while he
//! isn't present, "@handle needs you" with the item's snippet, once per item; a click brings the
//! window forward and selects the item. Posted through `rune-notify` on macOS, which only posts
//! from the bundled, signed `.app` (`task install-gui`); a no-op elsewhere. Fixtures and tests
//! capture what would be posted.

use std::collections::{BTreeMap, BTreeSet};
use std::sync::mpsc::Sender;

use rune::Waker;

use crate::app::State;
use crate::model::{self, GroupKind, Kind, Target, Update};

/// Seconds after a notification click in which coming back keeps its selection instead of
/// dropping to home (window clock): the click may reach the app before or after the focus.
pub const OPENING: f64 = 5.0;
/// The most characters a notification's body takes.
const BODY: usize = 100;
/// Seconds after which notifications start even though a host never sent its snapshot (window
/// clock): what needs Brodie then is seeded as already seen.
pub const SEED_AFTER: f64 = 10.0;

/// A notification as posted: its id (the item's row key), title and body.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Posted {
    pub id: String,
    pub title: String,
    pub body: String,
}

/// Where notifications go: the system, or a list fixtures and tests read.
pub enum Notifier {
    Live,
    Capture { posted: Vec<Posted>, removed: Vec<String>, fronted: usize },
}

impl Default for Notifier {
    fn default() -> Self {
        Notifier::Capture { posted: Vec::new(), removed: Vec::new(), fronted: 0 }
    }
}

impl Notifier {
    fn post(&mut self, n: Posted) {
        match self {
            Notifier::Live => post_live(&n),
            Notifier::Capture { posted, .. } => posted.push(n),
        }
    }

    /// Takes delivered notifications back out of Notification Center.
    fn remove(&mut self, ids: Vec<String>) {
        match self {
            Notifier::Live => remove_live(&ids),
            Notifier::Capture { removed, .. } => removed.extend(ids),
        }
    }

    /// Brings the window forward for a click; on the UI thread.
    fn bring_to_front(&mut self) {
        match self {
            Notifier::Live => front_live(),
            Notifier::Capture { fronted, .. } => *fronted += 1,
        }
    }

    /// What was posted, for tests.
    pub fn posted(&self) -> &[Posted] {
        match self {
            Notifier::Live => &[],
            Notifier::Capture { posted, .. } => posted,
        }
    }

    /// What was taken back, for tests.
    pub fn removed(&self) -> &[String] {
        match self {
            Notifier::Live => &[],
            Notifier::Capture { removed, .. } => removed,
        }
    }

    /// How often a click brought the window forward, for tests.
    pub fn fronted(&self) -> usize {
        match self {
            Notifier::Live => 0,
            Notifier::Capture { fronted, .. } => *fronted,
        }
    }
}

#[cfg(target_os = "macos")]
fn post_live(n: &Posted) {
    rune_notify::post(&rune_notify::Notification::new(n.id.clone(), n.title.clone()).body(n.body.clone()));
}

#[cfg(not(target_os = "macos"))]
fn post_live(_: &Posted) {}

#[cfg(target_os = "macos")]
fn remove_live(ids: &[String]) {
    let ids: Vec<&str> = ids.iter().map(String::as_str).collect();
    rune_notify::remove(&ids);
}

#[cfg(not(target_os = "macos"))]
fn remove_live(_: &[String]) {}

#[cfg(target_os = "macos")]
fn front_live() {
    rune_notify::bring_to_front();
}

#[cfg(not(target_os = "macos"))]
fn front_live() {}

/// Hands notification clicks to the UI thread as [`Update::Opened`], and from the bundled app asks
/// for permission at launch, so macOS asks while Brodie is looking rather than at the first post.
#[cfg(target_os = "macos")]
pub fn listen(updates: Sender<Update>, waker: Waker) {
    rune_notify::on_click(move |click| {
        if updates.send(Update::Opened(click.id)).is_ok() {
            waker();
        }
    });
    if rune_notify::available() {
        rune_notify::request_permission(|_| {});
    }
}

#[cfg(not(target_os = "macos"))]
pub fn listen(_: Sender<Update>, _: Waker) {}

/// An item at the time it began needing Brodie: a failure's `state_since`, a question's or
/// permission's `created_at`. A lead that fails again is a new one.
pub type Need = (Target, i64);

/// What notifications have seen: every item that has needed Brodie (none before the first
/// settle, which seeds it with what needs him at launch). It only grows, so a host leaving and
/// coming back, or a snapshot replacing the model, never notifies again. `delivered` holds the
/// notifications still showing, by id.
#[derive(Clone, Debug, Default)]
pub struct Alerts {
    seen: Option<BTreeSet<Need>>,
    pub delivered: BTreeMap<String, Need>,
    /// When a click last opened an item, on the window clock.
    pub opened_at: Option<f64>,
}

/// A needs-you row's body: the question, the permission's command, or its status line.
fn snippet(item: &model::Item) -> String {
    let text = match item.kind {
        Kind::Permission if !item.command.is_empty() => format!("wants to run: {}", item.command),
        _ => item.text.clone(),
    };
    if text.chars().count() <= BODY {
        return text;
    }
    let cut: String = text.chars().take(BODY - 1).collect();
    format!("{}…", cut.trim_end())
}

impl State {
    /// Notifies each item that newly needs Brodie while he isn't present, once per time it began
    /// needing him, never for what needed him at the first settle (or [`SEED_AFTER`], when a
    /// host never answers). Rows hidden by his own held sends count as still there, so an undo
    /// or a refusal bringing one back isn't news. A delivered notification whose item left is
    /// taken back.
    pub fn notify_new(&mut self) {
        let groups = model::queue(&self.model, &Default::default());
        let needs: Vec<&model::Item> = groups.iter().filter(|g| g.kind == GroupKind::NeedsYou).flat_map(|g| g.items.iter()).collect();
        let now: BTreeSet<Need> = needs.iter().map(|item| (item.target.clone(), item.since)).collect();
        let Some(seen) = &mut self.alerts.seen else {
            if self.model.settled() || self.clock >= SEED_AFTER {
                self.alerts.seen = Some(now);
            }
            return;
        };
        let fresh: Vec<&model::Item> = needs.into_iter().filter(|item| seen.insert((item.target.clone(), item.since))).collect();
        let gone: Vec<String> = self.alerts.delivered.iter().filter(|(_, need)| !now.contains(need)).map(|(id, _)| id.clone()).collect();
        if !gone.is_empty() {
            for id in &gone {
                self.alerts.delivered.remove(id);
            }
            self.notifier.remove(gone);
        }
        if self.present() {
            return;
        }
        let mut posts = Vec::new();
        for item in fresh {
            let title = match self.ask(&item.target) {
                Some(_) => "The chief asks".to_string(),
                None => format!("{} needs you", item.handle),
            };
            let id = format!("{}@{}", crate::ui::target_key(&item.target), item.since);
            posts.push((id, (item.target.clone(), item.since), title, snippet(item)));
        }
        for (id, need, title, body) in posts {
            self.alerts.delivered.insert(id.clone(), need);
            self.notifier.post(Posted { id, title, body });
        }
    }

    /// A notification was clicked: the window comes forward, and when its item still needs
    /// Brodie it is selected, which a coming back in the next [`OPENING`] seconds keeps.
    pub fn opened(&mut self, id: &str) -> bool {
        self.notifier.bring_to_front();
        let Some((target, _)) = self.alerts.delivered.get(id).cloned() else { return false };
        if !model::order(&self.groups()).contains(&target) {
            return false;
        }
        self.alerts.opened_at = Some(self.clock);
        self.swallow_until = None;
        self.swallowed = false;
        self.overlays.close_all();
        self.open_row(target);
        true
    }

    /// Whether a notification click opened an item in the last [`OPENING`] seconds.
    pub fn opening(&self) -> bool {
        self.alerts.opened_at.is_some_and(|at| self.clock - at < OPENING)
    }
}

#[cfg(test)]
mod tests {
    use rune::{App, Env};
    use serde_json::json;

    use super::*;
    use crate::api::Event;
    use crate::app::spec;
    use crate::fixture;
    use crate::wire::StreamMsg;

    fn runtime() -> rune::Runtime<State> {
        let mut rt = crate::app::hooks(App::new(spec())).headless_runtime((1440.0, 900.0), Env::new(true, 2.0));
        rt.window_focus(true);
        rt.frame(0.0);
        rt
    }

    fn question(id: i64, lead: &str, body: &str) -> Update {
        let event = Event {
            kind: "lead_question.changed".into(),
            key: format!("question:{id}"),
            data: json!({"question_id": id, "lead_id": lead, "chief_id": "chief-topics", "state": "open", "body": body,
                "created_at": fixture::NOW, "updated_at": fixture::NOW + id}),
            ..Default::default()
        };
        Update::Stream("chief".into(), StreamMsg::Event(event))
    }

    fn arrive(rt: &mut rune::Runtime<State>, update: Update) {
        let (updates, inbox) = std::sync::mpsc::channel();
        rt.state.inbox = Some(inbox);
        updates.send(update).unwrap();
        rt.frame(1.0 / 60.0);
    }

    fn away(rt: &mut rune::Runtime<State>) {
        rt.window_focus(false);
        rt.frame(1.0 / 60.0);
    }

    #[test]
    fn nothing_present_at_launch_notifies() {
        let mut rt = runtime();
        away(&mut rt);
        rt.frame(1.0);
        assert!(rt.state.notifier.posted().is_empty(), "{:?}", rt.state.notifier.posted());
    }

    #[test]
    fn a_new_question_notifies_once_while_the_window_is_unfocused() {
        let mut rt = runtime();
        away(&mut rt);
        arrive(&mut rt, question(70, "lead-gate", "Which CODEOWNERS file wins for the gate?"));
        assert_eq!(
            rt.state.notifier.posted(),
            &[Posted {
                id: format!("question-70@{}", fixture::NOW),
                title: "@gate-owners needs you".into(),
                body: "Which CODEOWNERS file wins for the gate?".into()
            }]
        );
        rt.frame(1.0);
        arrive(&mut rt, question(70, "lead-gate", "Which CODEOWNERS file wins for the gate, really?"));
        assert_eq!(rt.state.notifier.posted().len(), 1, "one notification per item");
    }

    #[test]
    fn nothing_notifies_while_brodie_is_present() {
        let mut rt = runtime();
        arrive(&mut rt, question(70, "lead-gate", "Which file wins?"));
        assert!(rt.state.notifier.posted().is_empty());
        away(&mut rt);
        rt.frame(1.0);
        assert!(rt.state.notifier.posted().is_empty(), "seen while present: not news later");
    }

    #[test]
    fn an_idle_window_notifies() {
        let mut rt = runtime();
        rt.state.presence.input_at = fixture::NOW - crate::home::IDLE - 1;
        arrive(&mut rt, question(70, "lead-gate", "Which file wins?"));
        assert_eq!(rt.state.notifier.posted().len(), 1, "focused but nobody there");
    }

    #[test]
    fn an_undone_send_coming_back_is_not_news() {
        let mut rt = runtime();
        rt.state.select(Some(Target::Question(41)));
        rt.frame(1.0 / 60.0);
        rt.key(rune::KeyEvent { key: rune::Key::Text("y".into()), mods: rune::Mods::default() });
        rt.frame(1.0 / 60.0);
        away(&mut rt);
        rt.state.undo(&mut rune::Tx::default());
        rt.frame(1.0);
        assert!(rt.state.notifier.posted().is_empty(), "{:?}", rt.state.notifier.posted());
    }

    #[test]
    fn a_failed_lead_and_a_permission_notify_with_their_snippets() {
        let mut rt = runtime();
        away(&mut rt);
        let failed = Event {
            kind: "lead.changed".into(),
            key: "lead:lead-gate".into(),
            data: json!({"session_id": "lead-gate", "chief_session_id": "chief-topics", "handle": "gate-owners",
                "label": "Map deploy-gate owners from CODEOWNERS", "display_state": "error", "state_since": fixture::NOW,
                "result": "CODEOWNERS parse failed at line 12\nmore", "updated_at": i64::MAX}),
            ..Default::default()
        };
        arrive(&mut rt, Update::Stream("chief".into(), StreamMsg::Event(failed)));
        let posted = rt.state.notifier.posted();
        assert_eq!(posted.len(), 1);
        assert_eq!(posted[0].title, "@gate-owners needs you");
        assert_eq!(posted[0].body, "Failed: CODEOWNERS parse failed at line 12");
    }

    #[test]
    fn a_click_brings_the_window_forward_and_selects_the_item() {
        let mut rt = runtime();
        away(&mut rt);
        arrive(&mut rt, question(70, "lead-gate", "Which file wins?"));
        arrive(&mut rt, Update::Opened(format!("question-70@{}", fixture::NOW)));
        assert_eq!(rt.state.notifier.fronted(), 1);
        assert_eq!(rt.state.selected, Some(Target::Question(70)));
    }

    #[test]
    fn a_click_selects_its_item_after_or_before_a_coming_back() {
        // The focus first: coming back drops to home, then the click selects.
        let mut rt = runtime();
        away(&mut rt);
        arrive(&mut rt, question(70, "lead-gate", "Which file wins?"));
        rt.state.slept = crate::home::AWAY + 1000;
        rt.window_focus(true);
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.selected, None, "coming back drops to home");
        arrive(&mut rt, Update::Opened(format!("question-70@{}", fixture::NOW)));
        assert_eq!(rt.state.selected, Some(Target::Question(70)));

        // The click first: coming back keeps the selection.
        let mut rt = runtime();
        away(&mut rt);
        arrive(&mut rt, question(70, "lead-gate", "Which file wins?"));
        rt.state.slept = crate::home::AWAY + 1000;
        arrive(&mut rt, Update::Opened(format!("question-70@{}", fixture::NOW)));
        rt.window_focus(true);
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.selected, Some(Target::Question(70)), "the click's selection wins over the drop");
        assert!(rt.state.swallow_until.is_none());
    }

    fn failed(state: &str, since: i64) -> Update {
        let event = Event {
            kind: "lead.changed".into(),
            key: "lead:lead-gate".into(),
            data: json!({"session_id": "lead-gate", "chief_session_id": "chief-topics", "handle": "gate-owners",
                "label": "Map deploy-gate owners from CODEOWNERS", "display_state": state, "state_since": since,
                "result": "CODEOWNERS parse failed", "updated_at": since + 1}),
            ..Default::default()
        };
        Update::Stream("chief".into(), StreamMsg::Event(event))
    }

    #[test]
    fn a_lead_that_fails_again_notifies_again_and_a_recovered_one_is_taken_back() {
        let mut rt = runtime();
        away(&mut rt);
        arrive(&mut rt, failed("error", fixture::NOW + 1000));
        arrive(&mut rt, failed("working", fixture::NOW + 2000));
        let first = format!("lead-lead-gate@{}", fixture::NOW + 1000);
        assert_eq!(rt.state.notifier.removed(), std::slice::from_ref(&first), "it left Needs you");
        arrive(&mut rt, failed("error", fixture::NOW + 3000));
        let ids: Vec<&str> = rt.state.notifier.posted().iter().map(|n| n.id.as_str()).collect();
        assert_eq!(ids, [first.clone(), format!("lead-lead-gate@{}", fixture::NOW + 3000)]);
        arrive(&mut rt, Update::Opened(first));
        assert_eq!(rt.state.notifier.fronted(), 1, "a click on a gone item only brings the window forward");
        assert_eq!(rt.state.selected, None);
    }

    #[test]
    fn a_host_leaving_and_coming_back_notifies_nothing() {
        let mut rt = runtime();
        away(&mut rt);
        let others: Vec<_> = rt.state.model.hosts.iter().filter(|(id, _)| *id != "chief").map(|(_, h)| h.endpoint.clone()).collect();
        arrive(&mut rt, Update::Hosts(others));
        assert!(rt.state.model.question(41).is_none(), "its items left");
        rt.state.model = fixture::model();
        rt.frame(1.0 / 60.0);
        assert!(rt.state.notifier.posted().is_empty(), "{:?}", rt.state.notifier.posted());
    }

    #[test]
    fn launching_with_the_window_never_focused_notifies_nothing_for_what_is_there() {
        let mut rt = crate::app::hooks(App::new(spec())).headless_runtime((1440.0, 900.0), Env::new(true, 2.0));
        rt.frame(0.0);
        rt.frame(1.0);
        assert!(rt.state.notifier.posted().is_empty());
        arrive(&mut rt, question(70, "lead-gate", "Which file wins?"));
        assert_eq!(rt.state.notifier.posted().len(), 1, "what comes after does");
    }

    #[test]
    fn a_host_that_never_answers_doesnt_hold_notifications_back() {
        let mut rt = crate::app::hooks(App::new(spec())).headless_runtime((1440.0, 900.0), Env::new(true, 2.0));
        rt.state.model.hosts.get_mut("chief").unwrap().synced = false;
        rt.frame(0.0);
        assert!(!rt.state.model.settled());
        rt.frame(SEED_AFTER + 0.1);
        arrive(&mut rt, question(70, "lead-gate", "Which file wins?"));
        assert_eq!(rt.state.notifier.posted().len(), 1);
    }

    #[test]
    fn a_long_snippet_is_cut() {
        let mut item = model::Item::new(Target::Question(1), Kind::Question, "@x".into(), "word ".repeat(40), 0);
        assert_eq!(snippet(&item).chars().count(), BODY);
        assert!(snippet(&item).ends_with('…'));
        item.kind = Kind::Permission;
        item.command = "npm test".into();
        assert_eq!(snippet(&item), "wants to run: npm test");
    }
}
