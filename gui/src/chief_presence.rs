use serde_json::json;

use crate::actions::{Call, Read};
use crate::app::State;
use crate::model::Conn;

const SETTLE: f64 = 0.3;
const RETRY: f64 = 5.0;
const MAX_RETRY: f64 = 60.0;

#[derive(Clone, Debug, PartialEq)]
struct Report {
    socket: String,
    chief: String,
    open: bool,
    has_draft: bool,
    focused: bool,
}

#[derive(Clone, Debug)]
struct Pending {
    report: Report,
    since: f64,
}

/// What the chief's host was told through `client.presence` of what the GUI shows of the
/// chief and whether its composer holds a draft. Not `Presence`, which is the window's.
#[derive(Clone, Debug, Default)]
pub struct ChiefPresence {
    told: Option<Report>,
    pending: Option<Pending>,
    in_flight: usize,
    retry_at: f64,
    refusals: i32,
}

impl State {
    fn presence_report(&self) -> Option<Report> {
        let chief = self.model.chief()?;
        let socket = self.model.chief_socket(&chief)?;
        let live = self.model.hosts.values().any(|host| host.endpoint.socket == socket && host.conn == Conn::Live);
        live.then(|| Report {
            socket,
            chief,
            open: true,
            has_draft: self.chief_shown() && (!self.composer.text.is_empty() || !self.tray.items.is_empty()),
            focused: self.presence.here(),
        })
    }

    /// Reports a change once it has held for [`SETTLE`], one call at a time so the host never
    /// sees them out of order, returning when to look again.
    pub fn tell_chief_presence(&mut self) -> Option<f64> {
        let want = self.presence_report();
        let presence = &mut self.chief_presence;
        let Some(want) = want else {
            presence.pending = None;
            return None;
        };
        if presence.told.as_ref() == Some(&want) || presence.in_flight > 0 {
            presence.pending = None;
            return None;
        }
        if self.clock < presence.retry_at {
            return (presence.retry_at.is_finite()).then_some(presence.retry_at);
        }
        let since = match &presence.pending {
            Some(pending) if pending.report == want => pending.since,
            _ => {
                presence.pending = Some(Pending { report: want, since: self.clock });
                return Some(self.clock + SETTLE);
            }
        };
        if self.clock < since + SETTLE {
            return Some(since + SETTLE);
        }
        presence.pending = None;
        let mut calls = Vec::new();
        if let Some(old) = presence.told.replace(want.clone()).filter(|old| old.chief != want.chief) {
            calls.push(Report { open: false, has_draft: false, ..old });
        }
        calls.push(want);
        for report in calls {
            presence.in_flight += usize::from(self.actions.read(call(&report), Read::ChiefPresence));
        }
        None
    }

    pub fn chief_host_back(&mut self, socket: &str) {
        let presence = &mut self.chief_presence;
        if presence.told.as_ref().is_some_and(|told| told.socket == socket) {
            presence.told = None;
        }
        if presence.retry_at.is_finite() {
            presence.refusals = 0;
            presence.retry_at = 0.0;
        }
    }

    /// A report came back. A failure is told again later, backing off, except `forbidden`:
    /// the host won't take presence from this process at all (an agent's shell started it).
    pub fn chief_presence_replied(&mut self, failed: Option<String>) -> bool {
        let presence = &mut self.chief_presence;
        presence.in_flight = presence.in_flight.saturating_sub(1);
        let Some(reason) = failed else {
            presence.refusals = 0;
            return false;
        };
        presence.told = None;
        presence.retry_at =
            if reason == "forbidden" { f64::INFINITY } else { self.clock + (RETRY * 2f64.powi(presence.refusals)).min(MAX_RETRY) };
        presence.refusals = (presence.refusals + 1).min(8);
        false
    }
}

fn call(report: &Report) -> Call {
    let params = json!({"session_id": report.chief, "open": report.open, "has_draft": report.has_draft, "focused": report.focused});
    Call { socket: report.socket.clone(), method: "client.presence".into(), params }
}

#[cfg(test)]
mod tests {
    use rune::{App, Env, Key, KeyEvent, Mods};
    use serde_json::json;

    use crate::app::{State, spec};
    use crate::model::Update;
    use crate::wire::StreamMsg;

    fn runtime() -> rune::Runtime<State> {
        let mut rt = crate::app::hooks(App::new(spec())).headless_runtime((1440.0, 900.0), Env::new(true, 2.0));
        rt.window_focus(true);
        rt.frame(0.0);
        rt
    }

    fn told(rt: &rune::Runtime<State>) -> Vec<serde_json::Value> {
        rt.state.actions.reads().iter().filter(|call| call.method == "client.presence").map(|call| call.params.clone()).collect()
    }

    fn typed(rt: &mut rune::Runtime<State>, keys: &str) {
        rt.key(KeyEvent { key: Key::Text(keys.into()), mods: Mods::default() });
        rt.frame(1.0 / 60.0);
    }

    fn feed(rt: &mut rune::Runtime<State>, updates: Vec<Update>) {
        let (tx, inbox) = std::sync::mpsc::channel();
        rt.state.inbox = Some(inbox);
        for update in updates {
            tx.send(update).unwrap();
        }
        rt.frame(1.0 / 60.0);
    }

    fn draft(has_draft: bool) -> serde_json::Value {
        json!({"session_id": "chief-topics", "open": true, "has_draft": has_draft, "focused": true})
    }

    fn settled(rt: &mut rune::Runtime<State>) {
        rt.frame(1.0 / 60.0);
        rt.frame(super::SETTLE + 0.1);
    }

    #[test]
    fn the_chief_is_claimed_at_once_and_a_draft_told_once_it_holds_and_cleared_when_sent() {
        let mut rt = runtime();
        settled(&mut rt);
        assert_eq!(told(&rt), [draft(false)], "home shows the chief, so the GUI views it");
        rt.click("composer-field");
        rt.frame(1.0 / 60.0);
        typed(&mut rt, "h");
        rt.frame(0.1);
        assert_eq!(told(&rt).len(), 1, "not until it holds");
        rt.frame(super::SETTLE);
        assert_eq!(told(&rt), [draft(false), draft(true)]);
        typed(&mut rt, "i");
        rt.frame(1.0);
        assert_eq!(told(&rt).len(), 2, "more typing changes nothing");
        rt.key(KeyEvent { key: Key::Enter, mods: Mods { cmd: true, ..Mods::default() } });
        settled(&mut rt);
        assert_eq!(told(&rt), [draft(false), draft(true), draft(false)], "sending empties the composer");
    }

    #[test]
    fn a_draft_typed_and_deleted_at_once_is_never_told() {
        let mut rt = runtime();
        settled(&mut rt);
        rt.click("composer-field");
        rt.frame(1.0 / 60.0);
        typed(&mut rt, "x");
        rt.key(KeyEvent { key: Key::Backspace, mods: Mods::default() });
        rt.frame(1.0 / 60.0);
        rt.frame(1.0);
        assert_eq!(told(&rt), [draft(false)]);
    }

    #[test]
    fn a_lost_or_resumed_host_is_told_again() {
        let mut rt = runtime();
        rt.click("composer-field");
        rt.frame(1.0 / 60.0);
        typed(&mut rt, "draft");
        settled(&mut rt);
        assert_eq!(told(&rt), [draft(true)]);
        feed(&mut rt, vec![Update::Stream("chief".into(), StreamMsg::Lost("gone".into()))]);
        rt.frame(1.0);
        assert_eq!(told(&rt).len(), 1, "nothing goes while the host is away");
        feed(&mut rt, vec![Update::Stream("chief".into(), StreamMsg::Resumed)]);
        settled(&mut rt);
        assert_eq!(told(&rt), [draft(true), draft(true)]);
        feed(
            &mut rt,
            vec![Update::Stream("chief".into(), StreamMsg::Lost("gone".into())), Update::Stream("chief".into(), StreamMsg::Resumed)],
        );
        settled(&mut rt);
        assert_eq!(told(&rt).len(), 3, "a reconnect between two polls is told again too");
    }

    #[test]
    fn a_draft_counts_only_while_the_composer_shows() {
        let mut rt = runtime();
        rt.click("composer-field");
        rt.frame(1.0 / 60.0);
        typed(&mut rt, "draft");
        settled(&mut rt);
        assert_eq!(told(&rt), [draft(true)]);
        rt.state.select(Some(crate::model::Target::Lead("lead-lint".into())));
        settled(&mut rt);
        assert_eq!(told(&rt), [draft(true), draft(false)], "a lead's sheet hides the composer, so the draft stops holding the chief");
    }

    #[test]
    fn attachments_alone_count_as_a_draft() {
        let mut rt = runtime();
        settled(&mut rt);
        rt.state.tray.paste(&crate::fixture::screenshot()).expect("under the limit");
        settled(&mut rt);
        assert_eq!(told(&rt), [draft(false), draft(true)]);
    }

    #[test]
    fn the_palette_over_the_composer_keeps_the_draft() {
        let mut rt = runtime();
        rt.click("composer-field");
        rt.frame(1.0 / 60.0);
        typed(&mut rt, "draft");
        settled(&mut rt);
        rt.state.toggle_palette();
        settled(&mut rt);
        assert_eq!(told(&rt), [draft(true)]);
    }

    #[test]
    fn a_new_chief_leaves_the_old_one() {
        let mut rt = runtime();
        rt.click("composer-field");
        rt.frame(1.0 / 60.0);
        typed(&mut rt, "draft");
        settled(&mut rt);
        assert_eq!(told(&rt), [draft(true)]);
        let old = rt.state.chief_presence.told.clone().expect("told");
        rt.state.chief_presence.told = Some(super::Report { chief: "chief-before".into(), ..old });
        settled(&mut rt);
        let after = told(&rt);
        assert_eq!(
            after[1],
            json!({"session_id": "chief-before", "open": false, "has_draft": false, "focused": true}),
            "the old chief is left"
        );
        assert_eq!(after[2], draft(true));
    }

    #[test]
    fn a_refused_report_is_tried_again_later_even_when_it_cleared_the_draft() {
        let mut rt = runtime();
        rt.click("composer-field");
        rt.frame(1.0 / 60.0);
        typed(&mut rt, "draft");
        settled(&mut rt);
        rt.key(KeyEvent { key: Key::Enter, mods: Mods { cmd: true, ..Mods::default() } });
        settled(&mut rt);
        assert_eq!(told(&rt), [draft(true), draft(false)]);
        feed(&mut rt, vec![Update::ChiefPresence(Some("timeout".into()))]);
        rt.frame(1.0);
        assert_eq!(told(&rt).len(), 2);
        rt.frame(super::RETRY);
        settled(&mut rt);
        assert_eq!(told(&rt), [draft(true), draft(false), draft(false)]);
    }

    #[test]
    fn a_forbidden_report_is_never_retried() {
        let mut rt = runtime();
        settled(&mut rt);
        feed(&mut rt, vec![Update::ChiefPresence(Some("forbidden".into()))]);
        rt.frame(super::MAX_RETRY + 1.0);
        settled(&mut rt);
        assert_eq!(told(&rt).len(), 1);
    }

    #[test]
    fn one_report_goes_at_a_time_and_the_latest_follows_the_reply() {
        let mut rt = runtime();
        settled(&mut rt);
        rt.state.chief_presence.in_flight = 1;
        rt.click("composer-field");
        rt.frame(1.0 / 60.0);
        typed(&mut rt, "draft");
        settled(&mut rt);
        assert_eq!(told(&rt), [draft(false)], "nothing goes while a report is in flight");
        feed(&mut rt, vec![Update::ChiefPresence(None)]);
        settled(&mut rt);
        assert_eq!(told(&rt), [draft(false), draft(true)]);
    }

    #[test]
    fn leaving_the_window_is_reported_unfocused() {
        let mut rt = runtime();
        settled(&mut rt);
        rt.window_focus(false);
        settled(&mut rt);
        assert_eq!(told(&rt)[1], json!({"session_id": "chief-topics", "open": true, "has_draft": false, "focused": false}));
    }
}
