//! What a done or closed lead touched across every run, for its sheet's Touched section:
//! `lead.artifacts` read from its chief's host once the selection holds, kept on the lead's
//! `review::Review`.

use serde_json::json;

use crate::actions::{Call, Read};
use crate::api::{DisplayState, Lead, LeadArtifacts};
use crate::app::State;
use crate::model::Target;

/// Files the Touched section shows before its "+N more".
pub const FILES_SHOWN: usize = 8;

impl State {
    /// The selected lead whose sheet has a Touched section: a done lead's or a closed one's.
    fn touched_lead(&self) -> Option<&Lead> {
        match self.selected.as_ref()? {
            Target::Lead(id) => self.model.lead(id).filter(|lead| lead.display_state == DisplayState::Done),
            Target::Closed(id) => self.home.lead(id),
            _ => None,
        }
    }

    /// Reads what the selected done or closed lead touched once the selection has held: one
    /// read in flight per lead, and again on a later selection.
    pub fn read_artifacts(&mut self) {
        let Some((lead, chief)) = self.touched_lead().map(|lead| (lead.session_id.clone(), lead.chief_session_id.clone())) else {
            return;
        };
        let review = self.reviews.get(&lead);
        let read = review.is_none_or(|review| !review.artifacts_reading && review.artifacts_asked != Some(self.chosen_at));
        if !read || !self.dwelt() {
            return;
        }
        let Some(socket) = self.model.chief_socket(&chief) else { return };
        self.actions
            .read(Call { socket, method: "lead.artifacts".into(), params: json!({"session_id": lead}) }, Read::Artifacts(lead.clone()));
        let review = self.reviews.entry(lead).or_default();
        review.artifacts_asked = Some(self.chosen_at);
        review.artifacts_reading = true;
    }

    /// `lead.artifacts` came back: shown until a later reply; a failure leaves the section out
    /// until a later selection reads it again.
    pub fn artifacts_arrived(&mut self, lead: &str, artifacts: Option<LeadArtifacts>) -> bool {
        let Some(review) = self.reviews.get_mut(lead) else { return false };
        review.artifacts_reading = false;
        review.artifacts = artifacts;
        true
    }

    /// The last reply for `lead`.
    pub fn artifacts(&self, lead: &Lead) -> Option<&LeadArtifacts> {
        self.reviews.get(&lead.session_id)?.artifacts.as_ref()
    }

    /// Whether `lead`'s Touched files show past the first [`FILES_SHOWN`].
    pub fn touched_files_open(&self, lead: &Lead) -> bool {
        self.reviews.get(&lead.session_id).is_some_and(|review| review.files_open)
    }

    /// "+N more", or "Show fewer": opens or shuts the selected lead's files.
    pub fn toggle_touched_files(&mut self) {
        let Some(lead) = self.touched_lead().map(|lead| lead.session_id.clone()) else { return };
        let review = self.reviews.entry(lead).or_default();
        review.files_open = !review.files_open;
    }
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
        rt.state.reviews.clear();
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

    fn files(paths: &[&str]) -> Value {
        let files: Vec<Value> = paths.iter().map(|path| json!({"path": path, "first_at": 1, "last_at": 2, "edits": 3})).collect();
        json!({"files": files})
    }

    fn reselect(rt: &mut rune::Runtime<State>, target: Target) {
        rt.state.select(Some(Target::Question(41)));
        rt.frame(DWELL + 0.05);
        rt.state.select(Some(target));
        rt.frame(1.0 / 60.0);
    }

    #[test]
    fn a_done_lead_reads_what_it_touched_once_the_selection_holds() {
        let mut rt = runtime(Target::Lead("lead-lint".into()));
        assert!(reads(&rt).is_empty(), "nothing read before the selection holds");
        dwell(&mut rt);
        assert_eq!(reads(&rt), [("/tmp/anvil-fixture/chief.sock".to_string(), json!({"session_id": "lead-lint"}))]);
        rt.frame(1.0);
        assert_eq!(reads(&rt).len(), 1, "one read in flight");
    }

    #[test]
    fn a_closed_lead_reads_what_it_touched_too() {
        let mut rt = runtime(Target::Closed("lead-muninn".into()));
        dwell(&mut rt);
        assert_eq!(reads(&rt).iter().map(|(_, params)| params.clone()).collect::<Vec<_>>(), [json!({"session_id": "lead-muninn"})]);
    }

    #[test]
    fn a_working_lead_reads_nothing() {
        let mut rt = runtime(Target::Lead("lead-gate".into()));
        dwell(&mut rt);
        assert!(reads(&rt).is_empty());
    }

    #[test]
    fn a_done_sheet_lists_the_files_with_their_edits() {
        let mut rt = runtime(Target::Lead("lead-lint".into()));
        dwell(&mut rt);
        assert!(rt.find("touched").is_none(), "nothing before the reply");
        feed(&mut rt, "lead-lint", Some(files(&["/w/tally/lint.go", "/w/tally/lint_test.go"])));
        let all = texts(&rt);
        assert!(all.iter().any(|t| t == "/w/tally/lint.go") && all.iter().any(|t| t == "/w/tally/lint_test.go"), "{all:?}");
        assert!(all.iter().any(|t| t == "3 edits"), "{all:?}");
    }

    #[test]
    fn a_closed_sheet_lists_its_pr_commits_and_files() {
        let mut rt = runtime(Target::Closed("lead-muninn".into()));
        dwell(&mut rt);
        let mut artifacts = files(&["/w/muninn/sync.go"]);
        artifacts["changes"] = json!([{"repo": "/w/muninn", "worktree": "/w/muninn", "branch": "fix-sync",
            "pr": {"number": 88, "url": "https://github.com/example/muninn/pull/88", "state": "merged"},
            "commits": [{"sha": "4be1c0d9e8f7", "subject": "Retry slow fetches", "pushed": true}]}]);
        feed(&mut rt, "lead-muninn", Some(artifacts));
        let all = texts(&rt);
        for want in ["PR #88", "example/muninn · Merged", "4be1c0d", "Retry slow fetches", "/w/muninn/sync.go"] {
            assert!(all.iter().any(|t| t == want), "missing {want}: {all:?}");
        }
    }

    #[test]
    fn a_failed_read_leaves_the_section_out_and_reads_again_on_a_later_selection() {
        let lint = Target::Lead("lead-lint".into());
        let mut rt = runtime(lint.clone());
        dwell(&mut rt);
        feed(&mut rt, "lead-lint", None);
        assert!(rt.find("touched").is_none());
        rt.frame(1.0);
        assert_eq!(reads(&rt).len(), 1, "not again while the selection holds");
        reselect(&mut rt, lint);
        assert_eq!(reads(&rt).len(), 1, "not before it holds");
        dwell(&mut rt);
        assert_eq!(reads(&rt).len(), 2, "again on the next selection");
    }

    #[test]
    fn a_later_selection_reads_again_and_keeps_the_last_reply_meanwhile() {
        let lint = Target::Lead("lead-lint".into());
        let mut rt = runtime(lint.clone());
        dwell(&mut rt);
        feed(&mut rt, "lead-lint", Some(files(&["/w/tally/lint.go"])));
        reselect(&mut rt, lint);
        dwell(&mut rt);
        assert_eq!(reads(&rt).len(), 2);
        assert!(texts(&rt).iter().any(|t| t == "/w/tally/lint.go"), "the last reply shows while the read is out");
    }

    #[test]
    fn pressing_a_file_opens_it() {
        let dir = tempfile::tempdir().unwrap();
        let doc = dir.path().join("notes.md");
        std::fs::write(&doc, "# Notes").unwrap();
        let mut rt = runtime(Target::Lead("lead-lint".into()));
        dwell(&mut rt);
        feed(&mut rt, "lead-lint", Some(files(&[&doc.display().to_string()])));
        rt.click("touched-file-0");
        let real = std::fs::canonicalize(&doc).unwrap();
        assert_eq!(rt.state.actions.launched(), [format!("/usr/bin/open -- {}", real.display())]);
    }

    #[test]
    fn more_than_eight_files_open_past_the_eighth_on_more() {
        let mut rt = runtime(Target::Lead("lead-lint".into()));
        dwell(&mut rt);
        let paths: Vec<String> = (0..11).map(|at| format!("/w/tally/f{at}.go")).collect();
        feed(&mut rt, "lead-lint", Some(files(&paths.iter().map(String::as_str).collect::<Vec<_>>())));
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
    fn touched_state_of_leads_that_left_is_forgotten_and_closed_ones_kept() {
        let mut rt = runtime(Target::Closed("lead-muninn".into()));
        dwell(&mut rt);
        feed(&mut rt, "lead-muninn", Some(files(&["/w/muninn/sync.go"])));
        rt.state.reviews.insert("lead-gone".into(), crate::review::Review::default());
        rt.frame(1.0 / 60.0);
        assert!(!rt.state.reviews.contains_key("lead-gone"));
        assert!(rt.state.reviews.contains_key("lead-muninn"), "home holds it");
    }
}
