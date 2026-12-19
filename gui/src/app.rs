//! The app: its state, the scenes `--scene` renders, and how background updates reach the
//! model (`setup` starts the threads, `poll` drains their channel on the UI thread).

use std::path::PathBuf;
use std::sync::mpsc::Receiver;
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use rune::{App, AppSpec, Tx, Waker};

use crate::discovery;
use crate::fixture;
use crate::live;
use crate::model::{Model, Target, Update};
use crate::ui;

pub struct State {
    pub model: Model,
    pub selected: Option<Target>,
    /// The clock ages are shown against, Unix ms.
    pub now: i64,
    /// The Anvil data dir to watch; none for a fixture.
    pub data_dir: Option<PathBuf>,
    pub inbox: Option<Receiver<Update>>,
}

impl State {
    /// Watches the real data dir (`ANVIL_GLOBAL_DATA` honoured).
    pub fn launch() -> State {
        State { model: Model::default(), selected: None, now: now_ms(), data_dir: Some(discovery::data_dir()), inbox: None }
    }

    /// The fixture model at the fixture's clock, with nothing live.
    pub fn fixture() -> State {
        State { model: fixture::model(), selected: None, now: fixture::NOW, data_dir: None, inbox: None }
    }

    /// Applies every update the background threads queued; true when any arrived.
    pub fn drain(&mut self) -> bool {
        let Some(inbox) = &self.inbox else { return false };
        let mut changed = false;
        while let Ok(update) = inbox.try_recv() {
            self.model.apply(update);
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
        s.inbox = Some(live::start(dir, waker));
    }
}

fn poll(s: &mut State, _clock: f64, _tx: &mut Tx) -> bool {
    if s.data_dir.is_none() {
        return false;
    }
    let changed = s.drain();
    let now = now_ms();
    let ticked = now / 60_000 != s.now / 60_000;
    s.now = now;
    changed || ticked
}

/// Replaces whatever state the app started with by the fixture, so a scene never shows or
/// starts live data.
fn scene(s: &mut State, selected: Option<Target>) {
    *s = State::fixture();
    s.selected = selected;
}

pub fn app() -> App<State> {
    let spec = AppSpec::<State> {
        scenes: &[
            ("queue", |s| scene(s, Some(Target::Question(41)))),
            ("lead", |s| scene(s, Some(Target::Lead("lead-vera".into())))),
            ("permission", |s| scene(s, Some(Target::Permission("perm-1".into())))),
            ("failed", |s| scene(s, Some(Target::Lead("lead-decay".into())))),
            ("empty", |s| {
                *s = State::fixture();
                s.model = Model::default();
                s.model.scanned = true;
                s.data_dir = Some(PathBuf::from("~/.local/share/anvil"));
            }),
        ],
        setup: Some(setup),
        poll: Some(poll),
        ..AppSpec::new("Anvil", (1440.0, 900.0), State::fixture, ui::view)
    };
    App::new(spec).init(State::launch).settle_ready(Duration::from_secs(10), |s: &State| s.data_dir.is_none() || s.model.settled())
}

#[cfg(test)]
mod tests {
    use super::*;
    use rune::Env;

    fn runtime(selected: Option<Target>) -> rune::Runtime<State> {
        let mut rt = App::new(AppSpec::new("Anvil", (1440.0, 900.0), State::fixture, ui::view))
            .headless_runtime((1440.0, 900.0), Env::new(true, 2.0));
        rt.state.selected = selected;
        rt.frame(0.0);
        rt
    }

    fn texts(rt: &rune::Runtime<State>) -> Vec<String> {
        rt.elements().into_iter().filter_map(|e| e.text).collect()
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
            "row-lead-lead-decay",
            "row-lead-lead-vera",
            "row-lead-lead-flaky",
        ] {
            assert!(rt.find(key).is_some(), "missing {key}");
        }
        assert!(rt.find("focus-question").is_some());
        let texts = texts(&rt);
        assert!(texts.iter().any(|t| t == "Cap retries at 5, or time-box the retry loop to 10 minutes?"));
        assert!(texts.iter().any(|t| t == "The chief proposes"));
        assert!(texts.iter().any(|t| t == "Topics chief"), "chief groups: {texts:?}");
        assert!(texts.iter().any(|t| t == "bank"));
    }

    #[test]
    fn clicking_a_lead_shows_its_changes() {
        let mut rt = runtime(None);
        rt.click("leadrow-lead-vera");
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-vera".into())));
        assert!(rt.find("focus-lead").is_some());
        assert!(texts(&rt).iter().any(|t| t == "#412 open"));
    }
}
