//! What a closed lead touched across every run, for its sheet's Touched section and its report's
//! PR chips: `lead.artifacts` read from its chief's host once the selection holds, kept per lead
//! on `State::touched`. A done lead's review card already shows its changes, so it isn't read.

use serde_json::json;

use crate::actions::{Call, Read};
use crate::api::{DisplayState, Lead, LeadArtifacts, PullRequest};
use crate::app::State;

/// Files the Touched section shows before its "+N more".
pub const FILES_SHOWN: usize = 8;

/// How long after a whole reply a later selection doesn't read again, in seconds of the window
/// clock: the read costs the host git and `gh`.
pub const ARTIFACTS_FRESH: f64 = 60.0;

pub const LIVE_EVERY: f64 = 30.0;

/// Touched's quiet line while the first read is out.
pub const READING: &str = "Reading…";

/// Touched's quiet line under a partial reply.
pub const PARTIAL: &str = "May be incomplete";

/// Touched's quiet line when the first read failed: a later selection reads again.
pub const UNREAD: &str = "Couldn't be read";

/// One lead's `lead.artifacts` reads and how its Touched section shows.
#[derive(Clone, Debug, Default, PartialEq)]
pub struct Touched {
    /// The last reply, shown while a later read is out.
    pub artifacts: Option<LeadArtifacts>,
    /// The selection (its `chosen_at`) the last read went for, and whether that read is still out.
    pub asked: Option<f64>,
    pub reading: bool,
    pub asked_at: Option<f64>,
    pub asked_of: Option<(i64, DisplayState)>,
    /// Whether the read out went for a lead that works now or did at the read before it, so its
    /// reply, partial or not, may hold files a whole one doesn't.
    pub grows: bool,
    /// When the last whole (not partial) reply came, on the window clock.
    pub whole_at: Option<f64>,
    /// How many replies have changed `artifacts`: the Touched section's and report's memo key.
    pub replies: u64,
    /// Whether the last read failed with no reply held.
    pub failed: bool,
    /// Whether the files show past the first [`FILES_SHOWN`].
    pub files_open: bool,
    pub closed_open: bool,
}

impl State {
    fn touched_lead(&self) -> Option<&Lead> {
        self.page_lead()
    }

    fn open_state(&self, lead: &str) -> Option<DisplayState> {
        self.model.lead(lead).map(|lead| lead.display_state)
    }

    fn moves_on(&self, lead: &str, touched: &Touched) -> bool {
        let active = |state: DisplayState| matches!(state, DisplayState::Working | DisplayState::Waiting);
        self.open_state(lead).is_some_and(active) || touched.asked_of.is_some_and(|(_, state)| active(state))
    }

    pub fn read_artifacts(&mut self) -> bool {
        let Some((lead, chief, now)) = self
            .touched_lead()
            .map(|lead| (lead.session_id.clone(), lead.chief_session_id.clone(), (lead.last_activity_at, lead.display_state)))
        else {
            return false;
        };
        let read = self.touched.get(&lead).is_none_or(|touched| {
            let selected = touched.asked != Some(self.chosen_at) && touched.whole_at.is_none_or(|at| self.clock - at >= ARTIFACTS_FRESH);
            let moved = self.present()
                && self.moves_on(&lead, touched)
                && touched.asked_of.is_some_and(|then| then != now)
                && touched.asked_at.is_none_or(|at| self.clock - at >= LIVE_EVERY);
            !touched.reading && (selected || moved)
        });
        if !read || !self.dwelt() {
            return false;
        }
        let Some(socket) = self.model.chief_socket(&chief) else { return false };
        self.actions
            .read(Call { socket, method: "lead.artifacts".into(), params: json!({"session_id": lead}) }, Read::Artifacts(lead.clone()));
        let touched = self.touched.entry(lead).or_default();
        let working = |of: Option<(i64, DisplayState)>| of.is_some_and(|(_, state)| state == DisplayState::Working);
        touched.grows = working(touched.asked_of) || working(Some(now));
        touched.asked = Some(self.chosen_at);
        touched.asked_at = Some(self.clock);
        touched.asked_of = Some(now);
        touched.reading = true;
        true
    }

    pub fn artifacts_arrived(&mut self, lead: &str, artifacts: Option<LeadArtifacts>) -> bool {
        let working = self.open_state(lead) == Some(DisplayState::Working);
        let Some(touched) = self.touched.get_mut(lead) else { return false };
        let live = working || touched.grows;
        touched.reading = false;
        touched.failed = artifacts.is_none() && touched.artifacts.is_none();
        let Some(reply) = artifacts else { return true };
        if !reply.partial {
            touched.whole_at = Some(self.clock);
        } else if !live && touched.artifacts.as_ref().is_some_and(|last| !last.partial) {
            return true;
        }
        touched.artifacts = Some(reply);
        touched.replies += 1;
        true
    }

    pub fn artifacts_due(&self) -> Option<f64> {
        if !self.present() {
            return None;
        }
        let lead = self.touched_lead()?;
        let touched = self.touched.get(&lead.session_id).filter(|touched| !touched.reading && self.moves_on(&lead.session_id, touched))?;
        let moved = touched.asked_of.is_some_and(|then| then != (lead.last_activity_at, lead.display_state));
        moved.then_some(touched.asked_at? + LIVE_EVERY).filter(|due| *due > self.clock)
    }

    /// How many replies have changed `lead`'s artifacts, for the memos that draw them.
    pub fn artifacts_replies(&self, lead: &Lead) -> u64 {
        self.touched.get(&lead.session_id).map_or(0, |touched| touched.replies)
    }

    /// Whether `lead`'s last read failed with no reply held.
    pub fn artifacts_failed(&self, lead: &Lead) -> bool {
        self.touched.get(&lead.session_id).is_some_and(|touched| touched.failed)
    }

    /// Whether a read for `lead` is out.
    pub fn artifacts_reading(&self, lead: &Lead) -> bool {
        self.touched.get(&lead.session_id).is_some_and(|touched| touched.reading)
    }

    /// The last reply for `lead`.
    pub fn artifacts(&self, lead: &Lead) -> Option<&LeadArtifacts> {
        self.touched.get(&lead.session_id)?.artifacts.as_ref()
    }

    /// Whether `lead`'s Touched files show past the first [`FILES_SHOWN`].
    pub fn touched_files_open(&self, lead: &Lead) -> bool {
        self.touched.get(&lead.session_id).is_some_and(|touched| touched.files_open)
    }

    /// "+N more", or "Show fewer": opens or shuts the selected lead's files.
    pub fn toggle_touched_files(&mut self) {
        let Some(lead) = self.touched_lead().map(|lead| lead.session_id.clone()) else { return };
        let touched = self.touched.entry(lead).or_default();
        touched.files_open = !touched.files_open;
    }

    pub fn touched_closed_open(&self, lead: &Lead) -> bool {
        self.touched.get(&lead.session_id).is_some_and(|touched| touched.closed_open)
    }

    pub fn toggle_touched_closed(&mut self) {
        let Some(lead) = self.touched_lead().map(|lead| lead.session_id.clone()) else { return };
        let touched = self.touched.entry(lead).or_default();
        touched.closed_open = !touched.closed_open;
    }

    /// Forgets the Touched state of leads neither the model nor home holds any more.
    pub fn prune_touched(&mut self) {
        let (model, home) = (&self.model, &self.home);
        self.touched.retain(|lead, _| model.lead(lead).is_some() || home.lead(lead).is_some());
    }
}

/// Every PR the lead's artifacts know: those on its changes, then those its reports name.
pub fn prs(artifacts: &LeadArtifacts) -> Vec<PullRequest> {
    let mut out: Vec<PullRequest> = Vec::new();
    for pr in artifacts.changes.iter().filter_map(|change| change.pr.as_ref()).chain(&artifacts.prs) {
        let url = pr.url.trim_end_matches('/');
        if !url.is_empty() && !out.iter().any(|seen| seen.url.trim_end_matches('/').eq_ignore_ascii_case(url)) {
            out.push(pr.clone());
        }
    }
    out
}

/// "1 edit", "3 edits".
pub fn edits_words(edits: i64) -> String {
    if edits == 1 { "1 edit".to_string() } else { format!("{edits} edits") }
}

#[cfg(test)]
mod tests {
    use rune::{App, Env};
    use serde_json::Value;

    use super::*;
    use crate::app::spec;
    use crate::focus::DWELL;
    use crate::model::{Target, Update};

    fn runtime(target: Target) -> rune::Runtime<State> {
        let mut rt = crate::app::hooks(App::new(spec())).headless_runtime((1440.0, 2400.0), Env::new(true, 2.0));
        rt.window_focus(true);
        rt.state.touched.clear();
        rt.state.select(Some(target));
        rt.frame(0.0);
        rt
    }

    fn dwell(rt: &mut rune::Runtime<State>) {
        rt.frame(DWELL + 0.05);
    }

    fn reads(rt: &rune::Runtime<State>) -> Vec<(String, Value)> {
        rt.state.actions.reads().iter().filter(|c| c.method == "lead.artifacts").map(|c| (c.socket.clone(), c.params.clone())).collect()
    }

    fn feed(rt: &mut rune::Runtime<State>, lead: &str, artifacts: Option<Value>) {
        let (updates, inbox) = std::sync::mpsc::channel();
        rt.state.inbox = Some(inbox);
        let artifacts = artifacts.map(|value| serde_json::from_value(value).unwrap());
        updates.send(Update::Artifacts { lead: lead.into(), artifacts }).unwrap();
        rt.frame(1.0 / 60.0);
        rt.frame(1.0 / 60.0);
    }

    fn texts(rt: &rune::Runtime<State>) -> Vec<String> {
        rt.elements().into_iter().filter_map(|e| e.text).collect()
    }

    /// Each Touched file row's name and folder, in order.
    fn file_rows(rt: &rune::Runtime<State>) -> Vec<(String, String)> {
        let part = |at: usize, name: &str| {
            rt.elements().into_iter().find(|e| e.key.as_deref() == Some(&format!("touched-file-{at}/{name}"))).and_then(|e| e.text)
        };
        (0..).map_while(|at| Some((part(at, "name")?, part(at, "folder")?))).collect()
    }

    fn files(paths: &[&str]) -> Value {
        let files: Vec<Value> = paths.iter().map(|path| json!({"path": path, "first_at": 1, "last_at": 2, "edits": 3})).collect();
        json!({"files": files})
    }

    fn reselect(rt: &mut rune::Runtime<State>, target: Target) {
        rt.state.select(Some(Target::Permission("perm-1".into())));
        rt.frame(DWELL + 0.05);
        rt.state.select(Some(target));
        rt.frame(1.0 / 60.0);
    }

    /// Whether `lead`'s sheet draws a Touched section.
    fn touched(rt: &rune::Runtime<State>, lead: &str) -> bool {
        rt.find(&format!("touched-{lead}")).is_some()
    }

    /// The quiet line under Touched, if one shows.
    fn note(rt: &rune::Runtime<State>) -> Option<String> {
        rt.elements().into_iter().find(|e| e.key.as_deref() == Some("touched-note")).and_then(|e| e.text)
    }

    fn tidepool() -> Target {
        Target::Closed("lead-tidepool".into())
    }

    fn chip_under(rt: &rune::Runtime<State>, key: &str) -> Option<String> {
        rt.elements().into_iter().find(|e| e.key.as_deref() == Some(&format!("{key}/under"))).and_then(|e| e.text)
    }

    fn chip_names(rt: &rune::Runtime<State>, name: &str) -> Vec<String> {
        let prefix = format!("{name}-");
        rt.elements()
            .into_iter()
            .filter(|e| e.key.as_deref().is_some_and(|key| key.starts_with(&prefix) && key.ends_with("/name")))
            .filter_map(|e| e.text)
            .collect()
    }

    #[test]
    fn a_closed_lead_reads_what_it_touched_once_the_selection_holds() {
        let mut rt = runtime(tidepool());
        assert!(reads(&rt).is_empty(), "nothing read before the selection holds");
        dwell(&mut rt);
        assert_eq!(reads(&rt), [("/tmp/anvil-fixture/chief.sock".to_string(), json!({"session_id": "lead-tidepool"}))]);
        rt.frame(1.0);
        assert_eq!(reads(&rt).len(), 1, "one read in flight");
    }

    fn gate() -> Target {
        Target::Lead("lead-gate".into())
    }

    fn gate_active_at(rt: &mut rune::Runtime<State>, at: i64) {
        let lead = json!({"session_id": "lead-gate", "chief_session_id": "chief-topics", "handle": "gate-owners",
            "label": "Map deploy-gate owners from CODEOWNERS", "display_state": "working", "last_activity_at": at});
        let event = crate::api::Event { kind: "lead.changed".into(), key: "lead:lead-gate".into(), data: lead, ..Default::default() };
        rt.state.model.apply(Update::Stream("chief".into(), crate::wire::StreamMsg::Event(event)));
        rt.frame(1.0 / 60.0);
    }

    #[test]
    fn an_open_lead_reads_what_it_touched_once_the_selection_holds() {
        let mut rt = runtime(gate());
        assert!(reads(&rt).is_empty(), "nothing read before the selection holds");
        dwell(&mut rt);
        assert_eq!(reads(&rt), [("/tmp/anvil-fixture/chief.sock".to_string(), json!({"session_id": "lead-gate"}))]);
        feed(&mut rt, "lead-gate", Some(files(&["/w/gate/owners.go"])));
        assert!(touched(&rt, "lead-gate"));
        assert_eq!(file_rows(&rt).len(), 1);
    }

    #[test]
    fn a_live_lead_is_read_again_when_it_moves_on_at_most_every_thirty_seconds() {
        let mut rt = runtime(gate());
        dwell(&mut rt);
        assert_eq!(reads(&rt).len(), 1);
        gate_active_at(&mut rt, crate::fixture::NOW + 1_000);
        assert_eq!(reads(&rt).len(), 1, "not while a read is out");
        feed(&mut rt, "lead-gate", Some(files(&["/w/gate/owners.go"])));
        rt.frame(1.0);
        assert_eq!(reads(&rt).len(), 1, "not within thirty seconds of the last read");
        rt.frame(LIVE_EVERY);
        assert_eq!(reads(&rt).len(), 2, "once thirty seconds have passed, since it moved on during the read");
        feed(&mut rt, "lead-gate", Some(files(&["/w/gate/owners.go"])));
        rt.frame(LIVE_EVERY + 1.0);
        assert_eq!(reads(&rt).len(), 2, "not when nothing changed");
        gate_active_at(&mut rt, crate::fixture::NOW + 60_000);
        rt.frame(1.0 / 60.0);
        assert_eq!(reads(&rt).len(), 3, "a change after the thirty seconds reads at once");
    }

    #[test]
    fn a_live_lead_that_moves_on_within_thirty_seconds_wakes_the_window_for_the_next_read() {
        let mut rt = runtime(gate());
        dwell(&mut rt);
        feed(&mut rt, "lead-gate", Some(files(&["/w/gate/owners.go"])));
        gate_active_at(&mut rt, crate::fixture::NOW + 1_000);
        let asked = rt.state.touched["lead-gate"].asked_at.expect("asked");
        assert_eq!(rt.state.artifacts_due(), Some(asked + LIVE_EVERY));
        feed(&mut rt, "lead-gate", None);
        rt.frame(LIVE_EVERY);
        assert_eq!(rt.state.artifacts_due(), None, "read again, so nothing is due");
    }

    #[test]
    fn a_live_lead_isnt_read_again_while_brodie_isnt_at_the_window() {
        let mut rt = runtime(gate());
        dwell(&mut rt);
        feed(&mut rt, "lead-gate", Some(files(&["/w/gate/owners.go"])));
        rt.window_focus(false);
        gate_active_at(&mut rt, crate::fixture::NOW + 1_000);
        assert_eq!(rt.state.artifacts_due(), None, "nothing wakes the window for it");
        rt.frame(LIVE_EVERY + 1.0);
        assert_eq!(reads(&rt).len(), 1, "no git or gh while unfocused");
        rt.window_focus(true);
        rt.frame(1.0 / 60.0);
        assert_eq!(reads(&rt).len(), 2, "read once Brodie is back");
    }

    fn lead_changed(rt: &mut rune::Runtime<State>, lead: &str, handle: &str, state: &str, at: i64) {
        let data = json!({"session_id": lead, "chief_session_id": "chief-topics", "handle": handle,
            "label": "A lead", "display_state": state, "last_activity_at": at});
        let event = crate::api::Event { kind: "lead.changed".into(), key: format!("lead:{lead}"), data, ..Default::default() };
        rt.state.model.apply(Update::Stream("chief".into(), crate::wire::StreamMsg::Event(event)));
        rt.frame(1.0 / 60.0);
    }

    #[test]
    fn a_done_lead_isnt_read_again_as_its_activity_changes() {
        let mut rt = runtime(Target::Lead("lead-lint".into()));
        dwell(&mut rt);
        feed(&mut rt, "lead-lint", Some(files(&["/w/tally/lint.go"])));
        lead_changed(&mut rt, "lead-lint", "tally-lint", "done", crate::fixture::NOW + 1_000);
        rt.frame(LIVE_EVERY + 1.0);
        assert_eq!(reads(&rt).len(), 1, "read once for the selection");
        assert_eq!(rt.state.artifacts_due(), None);
    }

    #[test]
    fn a_working_lead_that_finishes_is_read_once_more() {
        let mut rt = runtime(gate());
        dwell(&mut rt);
        feed(&mut rt, "lead-gate", Some(files(&["/w/gate/owners.go"])));
        lead_changed(&mut rt, "lead-gate", "gate-owners", "done", crate::fixture::NOW + 1_000);
        rt.frame(LIVE_EVERY);
        assert_eq!(reads(&rt).len(), 2, "its last files");
        feed(&mut rt, "lead-gate", Some(files(&["/w/gate/owners.go"])));
        lead_changed(&mut rt, "lead-gate", "gate-owners", "done", crate::fixture::NOW + 2_000);
        rt.frame(LIVE_EVERY + 1.0);
        assert_eq!(reads(&rt).len(), 2, "done now, so not again");
    }

    #[test]
    fn a_partial_last_reply_for_a_lead_that_just_finished_replaces_a_whole_one() {
        let mut rt = runtime(gate());
        dwell(&mut rt);
        feed(&mut rt, "lead-gate", Some(files(&["/w/gate/owners.go"])));
        lead_changed(&mut rt, "lead-gate", "gate-owners", "done", crate::fixture::NOW + 1_000);
        rt.frame(LIVE_EVERY);
        assert_eq!(reads(&rt).len(), 2);
        let mut partial = files(&["/w/gate/later.go", "/w/gate/owners.go"]);
        partial["partial"] = json!(true);
        feed(&mut rt, "lead-gate", Some(partial));
        assert_eq!(file_rows(&rt).len(), 2, "what it wrote last");
    }

    #[test]
    fn a_partial_reply_leaves_a_whole_one_for_a_done_lead() {
        let mut rt = runtime(Target::Lead("lead-lint".into()));
        dwell(&mut rt);
        feed(&mut rt, "lead-lint", Some(files(&["/w/tally/lint.go", "/w/tally/rules.go"])));
        rt.frame(ARTIFACTS_FRESH + 1.0);
        reselect(&mut rt, Target::Lead("lead-lint".into()));
        rt.frame(DWELL + 0.05);
        assert_eq!(reads(&rt).len(), 2);
        let mut partial = files(&["/w/tally/lint.go"]);
        partial["partial"] = json!(true);
        feed(&mut rt, "lead-lint", Some(partial));
        assert_eq!(file_rows(&rt).len(), 2, "the whole reply stays");
    }

    #[test]
    fn a_newer_partial_reply_replaces_a_whole_one_for_an_open_lead() {
        let mut rt = runtime(gate());
        dwell(&mut rt);
        feed(&mut rt, "lead-gate", Some(files(&["/w/gate/owners.go"])));
        gate_active_at(&mut rt, crate::fixture::NOW + 1_000);
        rt.frame(LIVE_EVERY);
        assert_eq!(reads(&rt).len(), 2);
        let mut partial = files(&["/w/gate/later.go", "/w/gate/owners.go"]);
        partial["partial"] = json!(true);
        feed(&mut rt, "lead-gate", Some(partial.clone()));
        assert_eq!(rt.state.touched["lead-gate"].artifacts, Some(serde_json::from_value(partial).unwrap()), "its files may have grown");
        assert_eq!(file_rows(&rt).len(), 2);
    }

    #[test]
    fn a_done_lead_shows_its_files_but_not_the_prs_its_review_card_shows() {
        let mut rt = runtime(Target::Lead("lead-lint".into()));
        dwell(&mut rt);
        assert_eq!(reads(&rt).len(), 1, "a done lead is read too");
        let mut artifacts = files(&["/w/tally/lint.go"]);
        artifacts["changes"] = json!([{"repo": "/Users/brodie/dev/tally", "worktree": "/Users/brodie/wt/tally-lint",
            "pr": {"number": 412, "url": "https://github.com/example/tally/pull/412", "state": "open"},
            "commits": [{"sha": "4be1c0d9a2f37e6b8c5d0a1f2e3b4c5d6e7f8091", "subject": "Add the gate-owner lint rule as a warning", "pushed": true}]}]);
        artifacts["prs"] = json!([{"number": 7, "url": "https://github.com/example/docs/pull/7", "state": "open"}]);
        feed(&mut rt, "lead-lint", Some(artifacts));
        assert!(touched(&rt, "lead-lint"));
        assert_eq!(file_rows(&rt).len(), 1, "files still show");
        assert_eq!(chip_names(&rt, "touched-pr"), ["PR #7"], "the change's PR is on the review card");
        assert!(rt.find("touched-change-0/commits").is_none(), "and so are its commits");
    }

    #[test]
    fn a_done_leads_question_page_shows_its_commits_and_recorded_since_no_review_card_does() {
        let mut rt = runtime(Target::Question(41));
        lead_changed(&mut rt, "lead-retry", "pipeline-retry", "done", crate::fixture::NOW);
        dwell(&mut rt);
        let mut artifacts = files(&["/w/retry/runner.go"]);
        artifacts["changes"] = json!([{"repo": "/w/retry", "worktree": "/w/retry",
            "commits": [{"sha": "4be1c0d9e8f7", "subject": "Cap retries", "pushed": true}]}]);
        artifacts["recorded"] = json!([{"repo": "/w/notes", "worktree": "/w/notes", "files": [{"path": "retry.md"}]}]);
        feed(&mut rt, "lead-retry", Some(artifacts));
        assert!(rt.find("touched-change-0/commits").is_some(), "{:?}", texts(&rt));
        assert!(rt.find("touched-recorded").is_some());
    }

    #[test]
    fn a_working_lead_shows_every_pr_since_its_card_shows_none() {
        let mut rt = runtime(gate());
        let lead = json!({"session_id": "lead-gate", "chief_session_id": "chief-topics", "handle": "gate-owners",
            "label": "Map deploy-gate owners from CODEOWNERS", "display_state": "working", "last_activity_at": crate::fixture::NOW,
            "result": "Opened https://github.com/example/docs/pull/7",
            "changes": [{"repo": "/w/gate", "worktree": "/w/gate", "pr": {"number": 412, "url": "https://github.com/example/gate/pull/412", "state": "open"}}]});
        let event = crate::api::Event { kind: "lead.changed".into(), key: "lead:lead-gate".into(), data: lead, ..Default::default() };
        rt.state.model.apply(Update::Stream("chief".into(), crate::wire::StreamMsg::Event(event)));
        dwell(&mut rt);
        let mut artifacts = files(&["/w/gate/owners.go"]);
        artifacts["changes"] = json!([{"repo": "/w/gate", "worktree": "/w/gate",
            "pr": {"number": 412, "url": "https://github.com/example/gate/pull/412", "state": "open"}}]);
        artifacts["prs"] = json!([{"number": 7, "url": "https://github.com/example/docs/pull/7", "state": "open"}]);
        feed(&mut rt, "lead-gate", Some(artifacts));
        assert_eq!(chip_names(&rt, "touched-pr"), ["PR #412", "PR #7"]);
    }

    #[test]
    fn touched_says_its_reading_until_the_first_reply() {
        let mut rt = runtime(tidepool());
        assert!(!touched(&rt, "lead-tidepool"), "nothing before the read");
        dwell(&mut rt);
        assert_eq!(note(&rt).as_deref(), Some(READING));
        feed(&mut rt, "lead-tidepool", Some(files(&["/w/tidepool/sync.go"])));
        assert_eq!(note(&rt), None, "the reply replaces it");
        rt.frame(ARTIFACTS_FRESH);
        reselect(&mut rt, tidepool());
        dwell(&mut rt);
        assert_eq!(note(&rt), None, "a later read shows the last reply instead");
    }

    #[test]
    fn a_failed_first_read_replaces_reading() {
        let mut rt = runtime(tidepool());
        dwell(&mut rt);
        feed(&mut rt, "lead-tidepool", None);
        assert_eq!(note(&rt).as_deref(), Some(UNREAD));
    }

    #[test]
    fn a_closed_sheet_lists_the_files_with_their_edits() {
        let mut rt = runtime(tidepool());
        dwell(&mut rt);
        feed(&mut rt, "lead-tidepool", Some(files(&["/w/tidepool/sync.go", "/w/tidepool/sync_test.go"])));
        assert!(touched(&rt, "lead-tidepool"));
        let tidepool = |name: &str| (name.to_string(), "/w/tidepool".to_string());
        assert_eq!(file_rows(&rt), [tidepool("sync.go"), tidepool("sync_test.go")]);
        let all = texts(&rt);
        assert!(all.iter().any(|t| t == "3 edits"), "{all:?}");
    }

    #[test]
    fn a_closed_sheet_lists_its_prs_then_commits_then_files() {
        let mut rt = runtime(tidepool());
        dwell(&mut rt);
        let mut artifacts = files(&["/w/tidepool/sync.go"]);
        artifacts["changes"] = json!([{"repo": "/w/tidepool", "worktree": "/w/tidepool", "branch": "fix-sync",
            "pr": {"number": 88, "url": "https://github.com/example/tidepool/pull/88", "state": "merged"},
            "commits": [{"sha": "4be1c0d9e8f7", "subject": "Retry slow fetches", "pushed": true}]}]);
        artifacts["prs"] = json!([{"number": 7, "url": "https://github.com/example/docs/pull/7", "state": "open", "checks": "success"}]);
        feed(&mut rt, "lead-tidepool", Some(artifacts));
        let all = texts(&rt);
        for want in ["4be1c0d", "Retry slow fetches", "sync.go"] {
            assert!(all.iter().any(|t| t == want), "missing {want}: {all:?}");
        }
        assert_eq!(chip_names(&rt, "touched-pr"), ["PR #7"], "the merged one behind its count");
        assert_eq!(chip_under(&rt, "touched-pr-0").as_deref(), Some("example/docs · Open · checks passing"));
    }

    #[test]
    fn the_reports_pr_chip_takes_its_state_from_the_artifacts_and_touched_leaves_it_out() {
        let mut rt = runtime(tidepool());
        rt.update(|s: &mut State, _: &mut rune::Tx| {
            for lead in s.home.leads.iter_mut().filter(|lead| lead.session_id == "lead-tidepool") {
                lead.result =
                    "Fixed it.\n\n- Follow-up: https://github.com/example/tidepool/pull/90\n- Docs: https://github.com/example/docs/pull/7"
                        .into();
            }
        });
        dwell(&mut rt);
        assert_eq!(chip_under(&rt, "read-0").as_deref(), Some("example/tidepool"), "no state before the reply");
        let mut artifacts = files(&["/w/tidepool/sync.go"]);
        artifacts["changes"] = json!([{"repo": "/w/tidepool", "worktree": "/w/tidepool",
            "pr": {"number": 7, "url": "https://github.com/example/docs/pull/7", "state": "closed"}}]);
        artifacts["prs"] = json!([
            {"number": 90, "url": "https://github.com/example/tidepool/pull/90", "state": "merged"},
            {"number": 91, "url": "https://github.com/example/tidepool/pull/91", "state": "open"}
        ]);
        feed(&mut rt, "lead-tidepool", Some(artifacts));
        assert_eq!(chip_under(&rt, "read-0").as_deref(), Some("example/tidepool · Merged"), "from prs");
        assert_eq!(chip_under(&rt, "read-1").as_deref(), Some("example/docs · Closed"), "from changes");
        assert_eq!(chip_names(&rt, "touched-pr"), ["PR #91"], "the report's chips aren't repeated");
    }

    #[test]
    fn a_pr_whose_lookup_failed_shows_no_state() {
        let mut rt = runtime(tidepool());
        rt.update(|s: &mut State, _: &mut rune::Tx| {
            for lead in s.home.leads.iter_mut().filter(|lead| lead.session_id == "lead-tidepool") {
                lead.result = "Fixed it.\n\n- Follow-up: https://github.com/example/tidepool/pull/90".into();
            }
        });
        dwell(&mut rt);
        let mut artifacts = files(&["/w/tidepool/sync.go"]);
        artifacts["prs"] = json!([
            {"number": 90, "url": "https://github.com/example/tidepool/pull/90", "state": "", "checks": "success"},
            {"number": 91, "url": "https://github.com/example/tidepool/pull/91", "state": ""}
        ]);
        artifacts["partial"] = json!(true);
        feed(&mut rt, "lead-tidepool", Some(artifacts));
        assert_eq!(chip_under(&rt, "read-0").as_deref(), Some("example/tidepool"), "the report's chip");
        assert_eq!(chip_under(&rt, "touched-pr-0").as_deref(), Some("example/tidepool"), "Touched's chip");
    }

    #[test]
    fn a_closed_lead_whose_only_pr_merged_shows_it_without_a_count() {
        let mut rt = runtime(tidepool());
        dwell(&mut rt);
        let mut artifacts = files(&[]);
        artifacts["changes"] = json!([{"repo": "/w/tidepool", "worktree": "/w/tidepool",
            "pr": {"number": 88, "url": "https://github.com/example/tidepool/pull/88", "state": "merged"}}]);
        feed(&mut rt, "lead-tidepool", Some(artifacts));
        assert_eq!(chip_names(&rt, "touched-pr"), ["PR #88"]);
        assert!(rt.find("touched-closed").is_none(), "no count with nothing open beside it");
    }

    #[test]
    fn closed_and_merged_prs_sit_behind_a_count_that_opens_them() {
        let mut rt = runtime(tidepool());
        dwell(&mut rt);
        let mut artifacts = files(&[]);
        artifacts["changes"] = json!([{"repo": "/w/tidepool", "worktree": "/w/tidepool",
            "pr": {"number": 88, "url": "https://github.com/example/tidepool/pull/88", "state": "merged"}}]);
        artifacts["prs"] = json!([
            {"number": 9, "url": "https://github.com/example/docs/pull/9", "state": "closed"},
            {"number": 7, "url": "https://github.com/example/docs/pull/7", "state": "open"}
        ]);
        feed(&mut rt, "lead-tidepool", Some(artifacts));
        assert_eq!(chip_names(&rt, "touched-pr"), ["PR #7"]);
        assert!(texts(&rt).iter().any(|t| t == "+2 closed"), "{:?}", texts(&rt));
        rt.click("touched-closed");
        rt.frame(1.0 / 60.0);
        assert_eq!(chip_names(&rt, "touched-pr"), ["PR #7", "PR #88", "PR #9"]);
        rt.click("touched-closed");
        rt.frame(1.0 / 60.0);
        assert_eq!(chip_names(&rt, "touched-pr"), ["PR #7"], "a second press shuts them");
    }

    #[test]
    fn touched_ends_with_what_the_lead_recorded_as_one_quiet_line() {
        let mut rt = runtime(tidepool());
        dwell(&mut rt);
        let mut artifacts = files(&["/w/tidepool/sync.go"]);
        artifacts["recorded"] = json!([{"repo": "/w/notes", "worktree": "/w/notes",
            "files": [{"path": "open.md", "added": 1, "deleted": 0}, {"path": "notes.md", "added": 2, "deleted": 0}]}]);
        feed(&mut rt, "lead-tidepool", Some(artifacts));
        let line = rt.elements().into_iter().find(|e| e.key.as_deref() == Some("touched-recorded")).expect("the line");
        assert_eq!(line.text.as_deref(), Some("Recorded 2 files in 1 repo"));
        let file = rt.elements().into_iter().find(|e| e.key.as_deref() == Some("touched-file-0")).expect("a file").rect;
        assert!(line.rect[1] >= file[1] + file[3] - 0.5, "after the files");
    }

    #[test]
    fn a_done_leads_touched_leaves_its_records_to_the_review_card() {
        let mut rt = runtime(Target::Lead("lead-lint".into()));
        dwell(&mut rt);
        let mut artifacts = files(&["/w/tally/lint.go"]);
        artifacts["recorded"] = json!([{"repo": "/w/notes", "worktree": "/w/notes", "files": [{"path": "open.md"}]}]);
        feed(&mut rt, "lead-lint", Some(artifacts));
        assert!(rt.find("touched-recorded").is_none());
    }

    #[test]
    fn a_whole_reply_isnt_read_again_for_a_minute() {
        let mut rt = runtime(tidepool());
        dwell(&mut rt);
        feed(&mut rt, "lead-tidepool", Some(files(&["/w/tidepool/sync.go"])));
        reselect(&mut rt, tidepool());
        dwell(&mut rt);
        assert_eq!(reads(&rt).len(), 1, "not again within a minute of a whole reply");
        rt.frame(ARTIFACTS_FRESH);
        reselect(&mut rt, tidepool());
        dwell(&mut rt);
        assert_eq!(reads(&rt).len(), 2, "again once a minute has passed");
    }

    #[test]
    fn a_failed_read_keeps_the_last_reply_and_reads_again_on_a_later_selection() {
        let mut rt = runtime(tidepool());
        dwell(&mut rt);
        feed(&mut rt, "lead-tidepool", Some(files(&["/w/tidepool/sync.go"])));
        rt.frame(ARTIFACTS_FRESH);
        reselect(&mut rt, tidepool());
        dwell(&mut rt);
        assert_eq!(reads(&rt).len(), 2, "again on the next selection");
        assert_eq!(file_rows(&rt).len(), 1, "the last reply shows while the read is out");
        feed(&mut rt, "lead-tidepool", None);
        assert_eq!(file_rows(&rt).len(), 1, "a failed read keeps the last reply");
        rt.frame(1.0);
        assert_eq!(reads(&rt).len(), 2, "not again while the selection holds");
        reselect(&mut rt, tidepool());
        assert_eq!(reads(&rt).len(), 2, "not before it holds");
        dwell(&mut rt);
        assert_eq!(reads(&rt).len(), 3, "again on a later selection");
    }

    fn whole(files_at: &[&str]) -> Value {
        let mut artifacts = files(files_at);
        artifacts["changes"] = json!([{"repo": "/w/tidepool", "worktree": "/w/tidepool",
            "pr": {"number": 88, "url": "https://github.com/example/tidepool/pull/88", "state": "merged"},
            "commits": [{"sha": "4be1c0d9e8f7", "subject": "Retry slow fetches", "pushed": true}]}]);
        artifacts["recorded"] = json!([{"repo": "/w/notes", "worktree": "/w/notes"}]);
        artifacts["prs"] = json!([{"number": 7, "url": "https://github.com/example/docs/pull/7", "state": "open"}]);
        artifacts
    }

    /// Feeds a whole reply for tidepool, then lets a minute pass and reselects so it's read again.
    fn whole_then_read_again(rt: &mut rune::Runtime<State>, files_at: &[&str]) {
        dwell(rt);
        feed(rt, "lead-tidepool", Some(whole(files_at)));
        rt.frame(ARTIFACTS_FRESH);
        reselect(rt, tidepool());
        dwell(rt);
    }

    #[test]
    fn a_partial_reply_leaves_a_whole_one_untouched() {
        let mut rt = runtime(tidepool());
        whole_then_read_again(&mut rt, &["/w/tidepool/sync.go"]);
        let replies = rt.state.touched["lead-tidepool"].replies;
        let mut partial = files(&["/w/tidepool/later.go", "/w/tidepool/sync.go"]);
        partial["prs"] = json!([{"number": 9, "url": "https://github.com/example/docs/pull/9", "state": "open"}]);
        partial["partial"] = json!(true);
        feed(&mut rt, "lead-tidepool", Some(partial));
        let touched = &rt.state.touched["lead-tidepool"];
        assert_eq!(touched.artifacts, Some(serde_json::from_value(whole(&["/w/tidepool/sync.go"])).unwrap()));
        assert_eq!(touched.replies, replies, "nothing to redraw");
        assert_eq!(chip_names(&rt, "touched-pr"), ["PR #7"], "the merged one behind its count");
        rt.frame(1.0);
        assert_eq!(reads(&rt).len(), 2, "not again while the selection holds");
        reselect(&mut rt, tidepool());
        dwell(&mut rt);
        assert_eq!(reads(&rt).len(), 3, "again on a later selection");
    }

    #[test]
    fn a_partial_reply_with_fewer_files_doesnt_shrink_a_whole_one() {
        let mut rt = runtime(tidepool());
        whole_then_read_again(&mut rt, &["/w/tidepool/later.go", "/w/tidepool/sync.go"]);
        let mut partial = files(&["/w/tidepool/later.go"]);
        partial["partial"] = json!(true);
        feed(&mut rt, "lead-tidepool", Some(partial));
        let kept = rt.state.touched["lead-tidepool"].artifacts.clone().unwrap();
        let paths: Vec<_> = kept.files.iter().map(|file| file.path.as_str()).collect();
        assert_eq!(paths, ["/w/tidepool/later.go", "/w/tidepool/sync.go"]);
        assert_eq!(file_rows(&rt).len(), 2);
    }

    #[test]
    fn a_partial_first_reply_shows_what_came() {
        let mut rt = runtime(tidepool());
        dwell(&mut rt);
        let mut partial = whole(&["/w/tidepool/sync.go"]);
        partial["partial"] = json!(true);
        feed(&mut rt, "lead-tidepool", Some(partial.clone()));
        let got = rt.state.touched["lead-tidepool"].artifacts.clone().unwrap();
        assert_eq!(got, serde_json::from_value::<LeadArtifacts>(partial).unwrap());
        assert_eq!(chip_names(&rt, "touched-pr"), ["PR #7"], "the merged one behind its count");
    }

    #[test]
    fn a_partial_reply_over_a_partial_one_replaces_it() {
        let mut rt = runtime(tidepool());
        dwell(&mut rt);
        let mut first = whole(&["/w/tidepool/sync.go", "/w/tidepool/sync_test.go"]);
        first["partial"] = json!(true);
        feed(&mut rt, "lead-tidepool", Some(first));
        reselect(&mut rt, tidepool());
        dwell(&mut rt);
        assert_eq!(reads(&rt).len(), 2, "a partial reply is read again on the next selection");
        let replies = rt.state.touched["lead-tidepool"].replies;
        let mut second = files(&["/w/tidepool/later.go"]);
        second["prs"] = json!([{"number": 9, "url": "https://github.com/example/docs/pull/9", "state": "open"}]);
        second["partial"] = json!(true);
        feed(&mut rt, "lead-tidepool", Some(second.clone()));
        let touched = &rt.state.touched["lead-tidepool"];
        assert_eq!(touched.artifacts, Some(serde_json::from_value(second).unwrap()));
        assert_eq!(touched.replies, replies + 1);
        assert_eq!(chip_names(&rt, "touched-pr"), ["PR #9"]);
        assert_eq!(file_rows(&rt).len(), 1);
    }

    #[test]
    fn a_whole_reply_replaces_the_last_one() {
        let mut rt = runtime(tidepool());
        dwell(&mut rt);
        feed(&mut rt, "lead-tidepool", Some(whole(&["/w/tidepool/sync.go"])));
        rt.frame(ARTIFACTS_FRESH);
        reselect(&mut rt, tidepool());
        dwell(&mut rt);
        feed(&mut rt, "lead-tidepool", Some(files(&["/w/tidepool/later.go"])));
        let got = rt.state.touched["lead-tidepool"].artifacts.clone().unwrap();
        assert_eq!(got, serde_json::from_value::<LeadArtifacts>(files(&["/w/tidepool/later.go"])).unwrap());
        assert!(chip_names(&rt, "touched-pr").is_empty());
    }

    #[test]
    fn a_failed_first_read_says_so_and_is_read_again_on_a_later_selection() {
        let mut rt = runtime(tidepool());
        dwell(&mut rt);
        feed(&mut rt, "lead-tidepool", None);
        assert!(touched(&rt, "lead-tidepool"));
        assert_eq!(note(&rt).as_deref(), Some(UNREAD));
        assert!(file_rows(&rt).is_empty());
        reselect(&mut rt, tidepool());
        dwell(&mut rt);
        assert_eq!(reads(&rt).len(), 2, "a failed read is read again on the next selection");
        feed(&mut rt, "lead-tidepool", Some(files(&["/w/tidepool/sync.go"])));
        assert_eq!(file_rows(&rt).len(), 1, "the next reply shows");
        assert_eq!(note(&rt), None, "and the note goes");
    }

    #[test]
    fn a_failed_read_over_a_reply_shows_the_reply_without_a_note() {
        let mut rt = runtime(tidepool());
        dwell(&mut rt);
        feed(&mut rt, "lead-tidepool", Some(files(&["/w/tidepool/sync.go"])));
        rt.frame(ARTIFACTS_FRESH);
        reselect(&mut rt, tidepool());
        dwell(&mut rt);
        feed(&mut rt, "lead-tidepool", None);
        assert_eq!(file_rows(&rt).len(), 1);
        assert_eq!(note(&rt), None);
    }

    #[test]
    fn a_partial_reply_says_it_may_be_incomplete() {
        let mut rt = runtime(tidepool());
        dwell(&mut rt);
        let mut partial = files(&["/w/tidepool/sync.go"]);
        partial["partial"] = json!(true);
        feed(&mut rt, "lead-tidepool", Some(partial));
        assert_eq!(note(&rt).as_deref(), Some(PARTIAL));
        assert_eq!(file_rows(&rt).len(), 1);
        rt.frame(1.0);
        reselect(&mut rt, tidepool());
        dwell(&mut rt);
        feed(&mut rt, "lead-tidepool", Some(files(&["/w/tidepool/sync.go"])));
        assert_eq!(note(&rt), None, "a whole reply has no note");
    }

    #[test]
    fn a_partial_reply_with_nothing_in_it_still_says_so() {
        let mut rt = runtime(tidepool());
        dwell(&mut rt);
        feed(&mut rt, "lead-tidepool", Some(json!({"partial": true})));
        assert!(touched(&rt, "lead-tidepool"));
        assert_eq!(note(&rt).as_deref(), Some(PARTIAL));
    }

    #[test]
    fn pressing_a_file_opens_it() {
        let dir = tempfile::tempdir().unwrap();
        let doc = dir.path().join("notes.md");
        std::fs::write(&doc, "# Notes").unwrap();
        let mut rt = runtime(tidepool());
        dwell(&mut rt);
        feed(&mut rt, "lead-tidepool", Some(files(&[&doc.display().to_string()])));
        rt.click("touched-file-0");
        let real = std::fs::canonicalize(&doc).unwrap();
        assert_eq!(rt.state.actions.launched(), [format!("/usr/bin/open -- {}", real.display())]);
    }

    #[test]
    fn a_file_that_isnt_there_any_more_stays_listed_but_doesnt_open() {
        let dir = tempfile::tempdir().unwrap();
        let doc = dir.path().join("notes.md");
        std::fs::write(&doc, "# Notes").unwrap();
        let gone = dir.path().join("gone.md").display().to_string();
        let mut rt = runtime(tidepool());
        dwell(&mut rt);
        feed(&mut rt, "lead-tidepool", Some(files(&[&gone, &doc.display().to_string()])));
        let row = |rt: &rune::Runtime<State>, at: usize| {
            rt.elements().into_iter().find(|e| e.key.as_deref() == Some(&format!("touched-file-{at}"))).expect("the row")
        };
        assert_eq!(file_rows(&rt).iter().map(|(name, _)| name.as_str()).collect::<Vec<_>>(), ["gone.md", "notes.md"]);
        assert!(!row(&rt, 0).focusable, "not a Tab stop");
        assert_eq!(row(&rt, 0).label, Some(gone.clone()), "named by its path, not offered to open");
        assert!(row(&rt, 1).focusable);
        rt.click("touched-file-0");
        rt.frame(1.0 / 60.0);
        assert!(rt.state.actions.launched().is_empty(), "nothing opens");
        assert!(!texts(&rt).iter().any(|t| t.contains("isn't there any more")), "and nothing toasts");
    }

    #[test]
    fn a_file_the_gui_doesnt_open_from_is_listed_as_there_but_doesnt_open() {
        let mut rt = runtime(tidepool());
        dwell(&mut rt);
        feed(&mut rt, "lead-tidepool", Some(files(&["/etc/hosts"])));
        let row = rt.elements().into_iter().find(|e| e.key.as_deref() == Some("touched-file-0")).expect("the row");
        assert!(!row.focusable, "not a Tab stop");
        assert_eq!(row.label.as_deref(), Some("/etc/hosts"));
        assert_eq!(row.help.as_deref(), Some("Can't be opened from here"), "not said to be gone");
        rt.click("touched-file-0");
        rt.frame(1.0 / 60.0);
        assert!(rt.state.actions.launched().is_empty(), "nothing opens");
    }

    #[test]
    fn a_file_named_with_a_line_opens_the_file() {
        let dir = tempfile::tempdir().unwrap();
        let doc = dir.path().join("notes.md");
        std::fs::write(&doc, "# Notes").unwrap();
        let mut rt = runtime(tidepool());
        dwell(&mut rt);
        feed(&mut rt, "lead-tidepool", Some(files(&[&format!("{}:3", doc.display())])));
        rt.click("touched-file-0");
        let real = std::fs::canonicalize(&doc).unwrap();
        assert_eq!(rt.state.actions.launched(), [format!("/usr/bin/open -- {}", real.display())]);
    }

    #[test]
    fn the_files_and_more_take_the_keyboard() {
        use rune::{Key, KeyEvent, Mods};
        let dir = tempfile::tempdir().unwrap();
        let paths: Vec<String> = (0..9).map(|at| dir.path().join(format!("f{at}.md")).display().to_string()).collect();
        for path in &paths {
            std::fs::write(path, "# Notes").unwrap();
        }
        let mut rt = runtime(tidepool());
        dwell(&mut rt);
        feed(&mut rt, "lead-tidepool", Some(files(&paths.iter().map(String::as_str).collect::<Vec<_>>())));
        let press = |rt: &mut rune::Runtime<State>, at: &'static str, key: Key| {
            rt.update(move |_: &mut State, tx: &mut rune::Tx| tx.focus(at, true));
            rt.frame(1.0 / 60.0);
            rt.key(KeyEvent { key, mods: Mods::default() });
            rt.frame(1.0 / 60.0);
        };
        press(&mut rt, "touched-file-0", Key::Enter);
        let real = std::fs::canonicalize(&paths[0]).unwrap();
        assert_eq!(rt.state.actions.launched(), [format!("/usr/bin/open -- {}", real.display())], "Return opens a file");
        press(&mut rt, "touched-more", Key::Enter);
        assert!(rt.find("touched-file-8").is_some(), "Return opens the rest");
        press(&mut rt, "touched-more", Key::Text(" ".into()));
        assert!(rt.find("touched-file-8").is_none(), "Space shuts them");
    }

    #[test]
    fn a_touched_pr_chip_takes_the_keyboard() {
        use rune::{Key, KeyEvent, Mods};
        let mut rt = runtime(tidepool());
        dwell(&mut rt);
        let mut artifacts = files(&[]);
        artifacts["prs"] = json!([{"number": 7, "url": "https://github.com/example/docs/pull/7", "state": "open"}]);
        feed(&mut rt, "lead-tidepool", Some(artifacts));
        let chip = rt.elements().into_iter().find(|e| e.key.as_deref() == Some("touched-pr-0")).expect("the chip");
        assert!(chip.focusable, "a Tab stop");
        rt.update(|_: &mut State, tx: &mut rune::Tx| tx.focus("touched-pr-0", true));
        rt.frame(1.0 / 60.0);
        rt.key(KeyEvent { key: Key::Enter, mods: Mods::default() });
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.take_url_requests(), ["https://github.com/example/docs/pull/7"], "Return opens it");
    }

    #[test]
    fn a_pr_whose_link_cant_be_read_shows_no_chip() {
        let mut rt = runtime(tidepool());
        dwell(&mut rt);
        let mut artifacts = files(&["/w/tidepool/sync.go"]);
        artifacts["prs"] = json!([
            {"number": 3, "url": "https://gitlab.com/example/docs/-/merge_requests/3", "state": "open"},
            {"number": 7, "url": "https://github.com/example/docs/pull/7", "state": "open"}
        ]);
        feed(&mut rt, "lead-tidepool", Some(artifacts));
        assert_eq!(chip_names(&rt, "touched-pr"), ["PR #7"]);
    }

    #[test]
    fn more_than_eight_files_open_past_the_eighth_on_more() {
        let mut rt = runtime(tidepool());
        dwell(&mut rt);
        let paths: Vec<String> = (0..11).map(|at| format!("/w/tidepool/f{at}.go")).collect();
        feed(&mut rt, "lead-tidepool", Some(files(&paths.iter().map(String::as_str).collect::<Vec<_>>())));
        assert!(rt.find("touched-file-7").is_some() && rt.find("touched-file-8").is_none());
        assert!(texts(&rt).iter().any(|t| t == "+3 more"));
        rt.click("touched-more");
        rt.frame(1.0 / 60.0);
        assert!(rt.find("touched-file-10").is_some());
        rt.click("touched-more");
        rt.frame(1.0 / 60.0);
        assert!(rt.find("touched-file-8").is_none(), "a second press shuts them");
    }

    #[test]
    fn files_under_a_long_worktree_show_their_names_before_their_folders() {
        let mut rt = runtime(tidepool());
        let (_, scene) = spec().scenes.iter().find(|(scene, _)| *scene == "home-closed-sheet").copied().expect("the scene");
        rt.update(move |s: &mut State, _: &mut rune::Tx| scene(s));
        rt.frame(0.1);
        rt.frame(0.1);
        let rows = file_rows(&rt);
        let names: Vec<_> = rows.iter().map(|(name, _)| name.as_str()).collect();
        assert_eq!(names, ["fetch.go", "fetch_test.go", "retry.go", "tick.go"]);
        let (_, folder) = &rows[2];
        assert!(folder.contains("Application Support/wtp/worktrees") && folder.ends_with("/sync"), "{folder}");
        let label = rt.elements().into_iter().find(|e| e.key.as_deref() == Some("touched-file-2")).and_then(|e| e.label);
        let path = "/Users/sam/Library/Application Support/wtp/worktrees/github.com/example/tidepool/fix/slow-fetch/sync/retry.go";
        assert_eq!(label.as_deref(), Some(path), "the label keeps the whole path of a file that isn't there");
    }

    #[test]
    fn touched_state_of_leads_that_left_is_forgotten_and_closed_ones_kept() {
        let mut rt = runtime(tidepool());
        dwell(&mut rt);
        feed(&mut rt, "lead-tidepool", Some(files(&["/w/tidepool/sync.go"])));
        rt.state.touched.insert("lead-gone".into(), Touched::default());
        rt.frame(1.0 / 60.0);
        assert!(!rt.state.touched.contains_key("lead-gone"));
        assert!(rt.state.touched.contains_key("lead-tidepool"), "home holds it");
    }
}
