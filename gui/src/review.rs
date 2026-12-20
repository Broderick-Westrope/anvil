//! A done lead's review card, after the mock's `viewDone`: how each change reads (its PR state
//! as a word, its checks, its meta line, the lead's totals), which change is selected and which
//! are open, and the two ways out of the GUI, the PR in the browser (`o`) and the worktree in
//! Revu (`D`).

use std::collections::BTreeMap;

use rune::Tx;

use crate::api::{Lead, LeadChange};
use crate::app::State;
use crate::model::ChangeLook;

/// Which of a lead's changes is selected and which Brodie opened or shut, by worktree, so a
/// change keeps its place when the server reorders them.
#[derive(Clone, Debug, Default, PartialEq)]
pub struct Review {
    pub selected: Option<String>,
    pub open: BTreeMap<String, bool>,
}

/// A change's PR state as the mock's `PRS` words it. Without a PR: "Pushed, no PR" once every
/// commit is on a remote, else "Local only".
pub fn state_word(change: &LeadChange) -> &'static str {
    match ChangeLook::of_change(change) {
        ChangeLook::Open => "Open",
        ChangeLook::Draft => "Draft",
        ChangeLook::Merged => "Merged",
        ChangeLook::Closed => "Closed",
        ChangeLook::Local | ChangeLook::Several if pushed(change) => "Pushed, no PR",
        ChangeLook::Local | ChangeLook::Several => "Local only",
    }
}

fn pushed(change: &LeadChange) -> bool {
    change.ahead.is_some_and(|n| n > 0) && change.unpushed == Some(0)
}

/// A PR's checks as one aggregate: the server sends no per-check counts.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Checks {
    Passing,
    Failing,
    Running,
}

impl Checks {
    pub fn of(change: &LeadChange) -> Option<Checks> {
        match change.pr.as_ref()?.checks.as_str() {
            "success" => Some(Checks::Passing),
            "failure" => Some(Checks::Failing),
            "pending" => Some(Checks::Running),
            _ => None,
        }
    }

    pub fn words(self) -> &'static str {
        match self {
            Checks::Passing => "checks passing",
            Checks::Failing => "checks failing",
            Checks::Running => "checks running",
        }
    }
}

/// Lines added and deleted across every change's files.
pub fn totals(changes: &[LeadChange]) -> (i64, i64) {
    let files = || changes.iter().flat_map(|c| &c.files);
    (files().map(|f| f.added).sum(), files().map(|f| f.deleted).sum())
}

/// The change's repo by its last path part.
pub fn repo_name(change: &LeadChange) -> &str {
    change.repo.rsplit('/').find(|part| !part.is_empty()).unwrap_or(&change.repo)
}

/// The mock's change meta in one line: repo, branch against base, commits, unpushed, uncommitted.
/// Also the byte ranges of the branch and base, which show in mono.
pub fn meta(change: &LeadChange) -> (String, Vec<(usize, usize)>) {
    let mut line = format!("{} · ", repo_name(change));
    let mut code = vec![(line.len(), line.len() + change.branch.len())];
    line.push_str(&change.branch);
    if !change.base.is_empty() {
        line.push_str(" against ");
        code.push((line.len(), line.len() + change.base.len()));
        line.push_str(&change.base);
    }
    if let Some(ahead) = change.ahead.filter(|n| *n > 0) {
        line.push_str(&format!(" · {ahead} commit{}", if ahead == 1 { "" } else { "s" }));
    }
    if let Some(unpushed) = change.unpushed.filter(|n| *n > 0) {
        line.push_str(&format!(" · ↑{unpushed}"));
    }
    if change.uncommitted > 0 {
        line.push_str(&format!(" · {} uncommitted", change.uncommitted));
    }
    if change.on_default_branch {
        line.push_str(" · default branch");
    }
    (line, code)
}

/// What Revu opens for a worktree, as `revu open` builds it: the path fully percent-encoded.
pub fn revu_url(worktree: &str) -> String {
    let mut path = String::new();
    for byte in worktree.bytes() {
        if byte.is_ascii_alphanumeric() || b"-._~".contains(&byte) {
            path.push(byte as char);
        } else {
            path.push_str(&format!("%{byte:02X}"));
        }
    }
    format!("vscode://broderick-westrope.revu/focus?path={path}")
}

impl State {
    fn done_lead(&self) -> Option<&Lead> {
        self.selected_lead().filter(|lead| lead.display_state == "done" && !lead.changes.is_empty())
    }

    /// The index of `lead`'s selected change: the one Brodie last clicked, else the first.
    pub fn selected_change(&self, lead: &Lead) -> usize {
        self.reviews
            .get(&lead.session_id)
            .and_then(|review| review.selected.as_ref())
            .and_then(|worktree| lead.changes.iter().position(|c| &c.worktree == worktree))
            .unwrap_or(0)
    }

    /// Whether a change shows its files: as Brodie left it, else open when it's the only one.
    pub fn change_open(&self, lead: &Lead, index: usize) -> bool {
        let worktree = lead.changes.get(index).map(|c| c.worktree.as_str()).unwrap_or_default();
        self.reviews.get(&lead.session_id).and_then(|review| review.open.get(worktree).copied()).unwrap_or(lead.changes.len() == 1)
    }

    /// Selects the selected lead's change at `index`.
    pub fn select_change(&mut self, index: usize) {
        let Some(lead) = self.done_lead() else { return };
        let Some(change) = lead.changes.get(index) else { return };
        let (id, worktree) = (lead.session_id.clone(), change.worktree.clone());
        self.reviews.entry(id).or_default().selected = Some(worktree);
    }

    /// A click on a change's header, as the mock's `chg`: opens or shuts it, and selects it.
    pub fn toggle_change(&mut self, index: usize) {
        let Some(lead) = self.done_lead() else { return };
        let Some(change) = lead.changes.get(index) else { return };
        let open = !self.change_open(lead, index);
        let (id, worktree) = (lead.session_id.clone(), change.worktree.clone());
        let review = self.reviews.entry(id).or_default();
        review.open.insert(worktree.clone(), open);
        review.selected = Some(worktree);
    }

    fn change_at(&self, index: Option<usize>) -> Option<LeadChange> {
        let lead = self.done_lead()?;
        lead.changes.get(index.unwrap_or_else(|| self.selected_change(lead))).cloned()
    }

    /// `o`, or a change's PR link: opens the PR in the browser. A change without one says so.
    pub fn open_pr(&mut self, index: Option<usize>, tx: &mut Tx) {
        let Some(change) = self.change_at(index) else { return };
        if let Some(index) = index {
            self.select_change(index);
        }
        let Some(pr) = change.pr.as_ref().filter(|pr| !pr.url.is_empty()) else {
            let why = if pushed(&change) { "No PR yet: this change is pushed" } else { "No PR yet: this change is local" };
            self.actions.say(why, tx.clock());
            return;
        };
        match tx.open_url(&pr.url) {
            Ok(()) => self.actions.say(format!("Opened PR #{} · {}", pr.number, repo_name(&change)), tx.clock()),
            Err(why) => self.actions.say(format!("Couldn't open PR #{}: {why}", pr.number), tx.clock()),
        }
    }

    /// `D`, or a change's Review in Revu: opens its worktree in Revu.
    pub fn open_revu(&mut self, index: Option<usize>, tx: &mut Tx) {
        let Some(change) = self.change_at(index) else { return };
        if let Some(index) = index {
            self.select_change(index);
        }
        if change.worktree.is_empty() {
            self.actions.say("This change has no worktree to open", tx.clock());
            return;
        }
        let name = format!("{}/{}", repo_name(&change), change.branch);
        if self.actions.launch(&change.worktree, &revu_url(&change.worktree)) {
            self.actions.say(format!("Opened {name} in Revu"), tx.clock());
        } else {
            self.actions.say(format!("Couldn't open {name} in Revu"), tx.clock());
        }
    }

    /// Whether `o` and `D` mean anything for the selection.
    pub fn reviewing(&self) -> bool {
        self.done_lead().is_some()
    }
}

#[cfg(test)]
mod tests {
    use rune::{App, Env, Key, KeyEvent, Mods};
    use serde_json::{Value, json};

    use super::*;
    use crate::app::spec;
    use crate::focus::DWELL;
    use crate::model::{Target, Update};
    use crate::wire::StreamMsg;

    fn change(value: Value) -> LeadChange {
        serde_json::from_value(value).unwrap()
    }

    #[test]
    fn state_words_follow_the_pr_or_where_the_commits_are() {
        let pr = |pr: Value| change(json!({"pr": pr}));
        assert_eq!(state_word(&pr(json!({"number": 1, "state": "open"}))), "Open");
        assert_eq!(state_word(&pr(json!({"number": 1, "state": "open", "draft": true}))), "Draft");
        assert_eq!(state_word(&pr(json!({"number": 1, "state": "merged"}))), "Merged");
        assert_eq!(state_word(&pr(json!({"number": 1, "state": "closed"}))), "Closed");
        assert_eq!(state_word(&change(json!({"ahead": 2, "unpushed": 2}))), "Local only");
        assert_eq!(state_word(&change(json!({"ahead": 2, "unpushed": 0}))), "Pushed, no PR");
        assert_eq!(state_word(&change(json!({"ahead": 0, "unpushed": 0, "uncommitted": 3}))), "Local only", "nothing committed");
        assert_eq!(state_word(&change(json!({}))), "Local only", "no remote to compare with");
    }

    #[test]
    fn checks_read_from_the_aggregate() {
        let with = |checks: &str| Checks::of(&change(json!({"pr": {"number": 1, "state": "open", "checks": checks}})));
        assert_eq!(with("success").map(Checks::words), Some("checks passing"));
        assert_eq!(with("failure").map(Checks::words), Some("checks failing"));
        assert_eq!(with("pending").map(Checks::words), Some("checks running"));
        assert_eq!(with(""), None);
        assert_eq!(Checks::of(&change(json!({}))), None, "no PR, no checks");
    }

    #[test]
    fn totals_add_every_changes_files() {
        let changes = [
            change(json!({"files": [{"path": "a", "added": 13, "deleted": 0}, {"path": "b", "added": 5, "deleted": 1}]})),
            change(json!({"files": [{"path": "c", "added": 48, "deleted": 6}]})),
            change(json!({})),
        ];
        assert_eq!(totals(&changes), (66, 7));
        assert_eq!(totals(&[]), (0, 0));
    }

    #[test]
    fn the_meta_line_marks_branch_and_base_as_code() {
        let full = change(json!({"repo": "/src/anvil", "branch": "feat/x", "base": "main", "ahead": 3, "unpushed": 1, "uncommitted": 2}));
        let (line, code) = meta(&full);
        assert_eq!(line, "anvil · feat/x against main · 3 commits · ↑1 · 2 uncommitted");
        assert_eq!(code.iter().map(|&(a, b)| &line[a..b]).collect::<Vec<_>>(), ["feat/x", "main"]);
        let (line, code) = meta(&change(json!({"repo": "/src/wtp", "branch": "main", "ahead": 1, "on_default_branch": true})));
        assert_eq!(line, "wtp · main · 1 commit · default branch");
        assert_eq!(code.len(), 1);
    }

    #[test]
    fn the_revu_link_encodes_the_whole_path() {
        assert_eq!(
            revu_url("/Users/b/Library/Application Support/wt/feat x"),
            "vscode://broderick-westrope.revu/focus?path=%2FUsers%2Fb%2FLibrary%2FApplication%20Support%2Fwt%2Ffeat%20x"
        );
    }

    /// A runtime on the fixture with `selected` chosen and, for the multi-change scene, a second
    /// change on `lead-sse`.
    fn runtime(selected: &str, multi: bool) -> rune::Runtime<State> {
        let mut rt = crate::app::hooks(App::new(spec())).headless_runtime((1440.0, 900.0), Env::new(true, 2.0));
        rt.window_focus(true);
        if multi {
            rt.state.model.apply(Update::Stream("chief".into(), StreamMsg::Event(crate::fixture::two_changes())));
        }
        rt.state.select(Some(Target::Lead(selected.into())));
        rt.frame(0.0);
        rt.frame(DWELL + 0.05);
        rt
    }

    fn typed(rt: &mut rune::Runtime<State>, keys: &str) {
        rt.key(KeyEvent { key: Key::Text(keys.into()), mods: Mods::default() });
        rt.frame(1.0 / 60.0);
    }

    fn texts(rt: &rune::Runtime<State>) -> Vec<String> {
        rt.elements().into_iter().filter_map(|e| e.text).collect()
    }

    fn notice(rt: &rune::Runtime<State>) -> Option<String> {
        rt.state.actions.notice().map(|t| t.text())
    }

    #[test]
    fn o_opens_the_selected_changes_pr_and_d_opens_its_worktree_in_revu() {
        let mut rt = runtime("lead-vera", false);
        typed(&mut rt, "o");
        assert_eq!(rt.take_url_requests(), ["https://github.com/eucalyptusvc/agentic-pipeline/pull/412"]);
        assert_eq!(notice(&rt).as_deref(), Some("Opened PR #412 · agentic-pipeline"));
        typed(&mut rt, "D");
        assert_eq!(rt.state.actions.launched(), ["vscode://broderick-westrope.revu/focus?path=%2FUsers%2Fbrodie%2Fwt%2Fvera-lint"]);
        assert_eq!(notice(&rt).as_deref(), Some("Opened agentic-pipeline/vera-lint-rules in Revu"));
        assert!(rt.state.actions.captured().is_empty(), "nothing sent to a host");

        rt.click("change-0/pr");
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.take_url_requests().len(), 1, "the PR link opens it too");
        rt.click("change-0/revu");
        rt.click("dock-revu");
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.actions.launched().len(), 3, "and both Revu buttons");
    }

    #[test]
    fn o_and_d_act_only_on_a_done_lead() {
        let mut rt = runtime("lead-prune", false);
        typed(&mut rt, "o");
        typed(&mut rt, "D");
        assert!(rt.take_url_requests().is_empty() && rt.state.actions.launched().is_empty());
    }

    #[test]
    fn a_single_change_starts_open_and_its_header_shuts_it() {
        let mut rt = runtime("lead-vera", false);
        assert!(rt.find("change-0/files").is_some(), "one change shows its files");
        assert!(texts(&rt).iter().any(|t| t == "lint/rules/gate-owner.yaml"));
        rt.click("change-0/head");
        rt.frame(1.0 / 60.0);
        assert!(rt.find("change-0/files").is_none());
        assert!(!texts(&rt).iter().any(|t| t == "lint/rules/gate-owner.yaml"));
        rt.click("change-0/head");
        rt.frame(1.0 / 60.0);
        assert!(rt.find("change-0/files").is_some());
    }

    #[test]
    fn several_changes_start_shut_and_a_click_selects_one_for_o_and_d() {
        let mut rt = runtime("lead-sse", true);
        let all = texts(&rt);
        for want in ["Changes · 2", "PR #231", "Merged", "Local only", "wtp · wtp-prune-dry against main · 2 commits · ↑2"] {
            assert!(all.iter().any(|t| t == want), "missing {want}: {all:?}");
        }
        assert!(rt.find("change-0/files").is_none() && rt.find("change-1/files").is_none(), "several start shut");
        typed(&mut rt, "o");
        assert_eq!(rt.take_url_requests(), ["https://github.com/Broderick-Westrope/anvil/pull/231"], "the first is selected");

        rt.click("change-1/head");
        rt.frame(1.0 / 60.0);
        assert!(rt.find("change-1/files").is_some() && rt.find("change-0/files").is_none());
        typed(&mut rt, "o");
        assert!(rt.take_url_requests().is_empty());
        assert_eq!(notice(&rt).as_deref(), Some("No PR yet: this change is local"));
        typed(&mut rt, "D");
        assert_eq!(rt.state.actions.launched(), ["vscode://broderick-westrope.revu/focus?path=%2FUsers%2Fbrodie%2Fwt%2Fwtp-prune"]);

        typed(&mut rt, "j");
        typed(&mut rt, "k");
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-sse".into())));
        assert!(rt.find("change-1/files").is_some(), "the choice outlasts moving away");
    }

    #[test]
    fn the_report_renders_as_markdown_with_its_code() {
        let rt = runtime("lead-vera", false);
        assert!(rt.find("report").is_some());
        let all = texts(&rt);
        assert!(all.iter().any(|t| t.contains("as a warning, promoting to an error on 15 Jan.")), "first paragraph: {all:?}");
        assert!(all.iter().any(|t| t.contains("11 existing gates fail the rule today")), "list item");
        assert!(all.iter().any(|t| t.contains("promote_after: 2027-01-15")), "code block");
        assert!(!all.iter().any(|t| t.contains("```")), "fences don't show");
    }

    #[test]
    fn a_pr_error_shows_muted_under_its_change() {
        let mut rt = runtime("lead-vera", false);
        let event = crate::api::Event {
            kind: "lead.changed".into(),
            key: "lead:lead-vera".into(),
            data: json!({"session_id": "lead-vera", "chief_session_id": "chief-topics", "handle": "vera-lint", "display_state": "done",
                "changes": [{"repo": "/src/agentic-pipeline", "worktree": "/wt/vera", "branch": "vera-lint-rules", "files": [],
                    "pr_error": "gh: not logged in"}]}),
            ..Default::default()
        };
        let (updates, inbox) = std::sync::mpsc::channel();
        rt.state.inbox = Some(inbox);
        updates.send(Update::Stream("chief".into(), StreamMsg::Event(event))).unwrap();
        rt.frame(1.0 / 60.0);
        assert!(texts(&rt).iter().any(|t| t == "gh: not logged in"), "{:?}", texts(&rt));
    }

    /// Every text of a change group stays inside its group, and inside the sheet, at each frame.
    fn assert_groups_hold_their_text(rt: &rune::Runtime<State>, when: &str) {
        let elements = rt.elements();
        let sheet = elements.iter().find(|e| e.key.as_deref() == Some("focus")).map(|e| e.rect).expect("focus");
        let groups: Vec<(&str, [f32; 4], &str)> = elements
            .iter()
            .filter(|e| !e.exiting)
            .filter_map(|e| e.key.as_deref().filter(|k| k.starts_with("change-") && !k.contains('/')).map(|k| (k, e.rect, e.path.as_str())))
            .collect();
        assert!(!groups.is_empty(), "{when}: no change groups");
        for e in elements.iter().filter(|e| e.text.is_some() && e.path.contains("focus-scroll")) {
            let [x, y, w, h] = e.rect;
            let text = e.text.as_deref().unwrap_or_default();
            assert!(x >= sheet[0] - 0.5 && x + w <= sheet[0] + sheet[2] + 0.5, "{when}: {text:?} at {:?} leaves the sheet", e.rect);
            if let Some((key, group, _)) = groups.iter().find(|(_, _, path)| e.path.starts_with(path) && e.path.len() > path.len()) {
                assert!(
                    y >= group[1] - 0.5 && y + h <= group[1] + group[3] + 0.5 && x >= group[0] - 0.5 && x + w <= group[0] + group[2] + 0.5,
                    "{when}: {text:?} at {:?} sits outside {key} at {group:?} (exiting: {})",
                    e.rect,
                    e.exiting
                );
            }
        }
    }

    #[test]
    fn opening_shutting_and_selecting_changes_moves_no_text_out_of_its_group() {
        let mut rt = runtime("lead-sse", true);
        rt.frame(1.0);
        for click in ["change-0/head", "change-1/head", "change-0/head", "change-1/revu", "change-0/revu", "change-1/head"] {
            rt.click(click);
            for dt in [0.0, 0.016, 0.034, 0.05, 0.1, 0.2, 0.4] {
                rt.frame(dt);
                assert_groups_hold_their_text(&rt, click);
            }
        }
        let mut rt = runtime("lead-vera", false);
        rt.frame(1.0);
        for click in ["change-0/head", "change-0/head"] {
            rt.click(click);
            for dt in [0.0, 0.016, 0.034, 0.05, 0.1, 0.2, 0.4] {
                rt.frame(dt);
                assert_groups_hold_their_text(&rt, click);
            }
        }
    }

    #[test]
    fn the_selected_change_is_the_one_last_clicked() {
        let mut rt = runtime("lead-sse", true);
        let lead = |rt: &rune::Runtime<State>| rt.state.model.lead("lead-sse").unwrap().clone();
        assert_eq!(rt.state.selected_change(&lead(&rt)), 0);
        rt.click("change-1/revu");
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.selected_change(&lead(&rt)), 1, "Review in Revu selects its change");
        assert!(!rt.state.change_open(&lead(&rt), 1), "without opening it");
        rt.click("change-0/pr");
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.selected_change(&lead(&rt)), 0, "so does the PR link");
        assert!(!rt.state.change_open(&lead(&rt), 0));
        let mut gone = lead(&rt);
        gone.changes.remove(0);
        assert_eq!(rt.state.selected_change(&gone), 0, "a change that left falls back to the first");
    }
}
