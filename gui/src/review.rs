//! A done lead's review card, after the mock's `viewDone`: how each change reads (its PR state
//! as a word, its checks, its meta line, the lead's totals), which change is selected and which
//! are open, and the two ways out of the GUI, the PR in the browser (`o`) and the worktree in
//! Revu (`D`).

use std::collections::{BTreeMap, BTreeSet};

use rune::Tx;

use crate::api::{DisplayState, Lead, LeadChange, PullRequest};
use crate::app::State;
use crate::model::ChangeLook;

/// Which of a lead's changes is selected and which Brodie opened or shut, by `change_id`, so a
/// change keeps its place when the server reorders them.
#[derive(Clone, Debug, Default, PartialEq)]
pub struct Review {
    pub selected: Option<String>,
    pub open: BTreeMap<String, bool>,
    /// Whether the Recorded line shows its files.
    pub recorded_open: bool,
    /// The lead's last `lead.artifacts` reply, shown while a later read is out.
    pub artifacts: Option<crate::api::LeadArtifacts>,
    /// The selection (its `chosen_at`) the last `lead.artifacts` read went for, and whether that
    /// read is still out.
    pub artifacts_asked: Option<f64>,
    pub artifacts_reading: bool,
    /// When the last whole (not partial) `lead.artifacts` reply came, on the window clock.
    pub artifacts_whole_at: Option<f64>,
    /// How many replies have changed `artifacts`: the Touched section's and report's memo key.
    pub artifacts_replies: u64,
    /// Whether the last `lead.artifacts` read failed with no reply held.
    pub artifacts_failed: bool,
    /// Whether the Touched files show past the first `touched::FILES_SHOWN`.
    pub files_open: bool,
}

/// A change's ID among its lead's: its worktree, without slashes so it can sit in an element
/// key, or its place when it has no worktree.
pub fn change_id(change: &LeadChange, index: usize) -> String {
    if change.worktree.is_empty() { format!("#{index}") } else { change.worktree.trim_start_matches('/').replace('/', ":") }
}

fn position(lead: &Lead, id: &str) -> Option<usize> {
    lead.changes.iter().enumerate().position(|(index, change)| change_id(change, index) == id)
}

/// A change's PR state as the mock's `PRS` words it. Without a PR: "Pushed, no PR" once every
/// commit is on a remote, else "Local only".
pub fn state_word(change: &LeadChange) -> &'static str {
    match look_word(ChangeLook::of_change(change)) {
        Some(word) => word,
        None if pushed(change) => "Pushed, no PR",
        None => "Local only",
    }
}

/// A PR's state word, for the looks a PR has.
pub fn look_word(look: ChangeLook) -> Option<&'static str> {
    match look {
        ChangeLook::Open => Some("Open"),
        ChangeLook::Draft => Some("Draft"),
        ChangeLook::Merged => Some("Merged"),
        ChangeLook::Closed => Some("Closed"),
        ChangeLook::Local | ChangeLook::Several => None,
    }
}

/// Whether there are commits and every one is on a remote, as `commit_counts` counts them.
fn pushed(change: &LeadChange) -> bool {
    let (commits, unpushed) = commit_counts(change);
    commits > 0 && unpushed == 0
}

/// The change's commit count and how many aren't pushed. The lead's own commits when the host
/// sends them; else, from a host older than anvil#267 or a lead that committed before it, the
/// branch's commits ahead of its base, except on the default branch, where that counts every
/// commit since the remote's and says nothing about the lead.
fn commit_counts(change: &LeadChange) -> (i64, i64) {
    if !change.commits.is_empty() {
        let unpushed = change.commits.iter().filter(|commit| !commit.pushed).count();
        return (change.commits.len() as i64, unpushed as i64);
    }
    if change.on_default_branch {
        return (0, 0);
    }
    (change.ahead.unwrap_or(0), change.unpushed.unwrap_or(0))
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
        Checks::of_pr(change.pr.as_ref()?)
    }

    pub fn of_pr(pr: &crate::api::PullRequest) -> Option<Checks> {
        match pr.checks.as_str() {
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

/// The Recorded line's words for a lead's changes in notes repos: its files and repos, each
/// counted once across worktrees, or its commits when they touched no file.
pub fn recorded_words(recorded: &[LeadChange]) -> String {
    let repos: BTreeSet<&str> = recorded.iter().map(|c| c.repo.as_str()).collect();
    let files: BTreeSet<(&str, &str)> = recorded.iter().flat_map(|c| c.files.iter().map(|f| (c.repo.as_str(), f.path.as_str()))).collect();
    let (count, noun) = if files.is_empty() { (recorded.iter().map(|c| c.commits.len()).sum(), "commit") } else { (files.len(), "file") };
    format!("Recorded {} in {}", plural(count, noun), plural(repos.len(), "repo"))
}

fn plural(n: usize, noun: &str) -> String {
    if n == 1 { format!("1 {noun}") } else { format!("{n} {noun}s") }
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

/// How a toast names a change: `repo/branch`, or the repo alone on a detached HEAD.
pub fn change_name(change: &LeadChange) -> String {
    if change.branch.is_empty() { repo_name(change).to_string() } else { format!("{}/{}", repo_name(change), change.branch) }
}

/// The mock's change meta: where the change is (repo, branch against base, with the byte
/// ranges of the branch and base, which show in mono; a detached HEAD has neither), then its
/// commits, unpushed commits (drawn with the up glyph), uncommitted files, and whether it sits on
/// the default branch.
#[derive(Clone, Debug, PartialEq)]
pub struct Meta {
    pub place: String,
    pub code: Vec<(usize, usize)>,
    pub commits: Option<String>,
    pub unpushed: Option<i64>,
    pub uncommitted: Option<String>,
    pub default_branch: bool,
}

impl Meta {
    /// The meta as one line, `↑N` for the unpushed commits.
    pub fn text(&self) -> String {
        let mut parts = vec![self.place.clone()];
        parts.extend(self.commits.clone());
        parts.extend(self.unpushed.map(|n| format!("↑{n}")));
        parts.extend(self.uncommitted.clone());
        if self.default_branch {
            parts.push("default branch".into());
        }
        parts.join(" · ")
    }
}

pub fn meta(change: &LeadChange) -> Meta {
    let mut place = repo_name(change).to_string();
    let mut code = Vec::new();
    if !change.branch.is_empty() {
        place.push_str(" · ");
        code.push((place.len(), place.len() + change.branch.len()));
        place.push_str(&change.branch);
        if !change.base.is_empty() && !(change.on_default_branch && change.base == change.branch) {
            place.push_str(" against ");
            code.push((place.len(), place.len() + change.base.len()));
            place.push_str(&change.base);
        }
    }
    let (commits, unpushed) = commit_counts(change);
    Meta {
        place,
        code,
        commits: (commits > 0).then(|| format!("{commits} commit{}", if commits == 1 { "" } else { "s" })),
        unpushed: (unpushed > 0).then_some(unpushed),
        uncommitted: (change.uncommitted > 0).then(|| format!("{} uncommitted", change.uncommitted)),
        default_branch: change.on_default_branch,
    }
}

/// What Revu opens for a change, as `revu open` builds it: the worktree fully percent-encoded,
/// and the lead's own range as `base` and `head` when the host sends both as full hashes, which
/// Revu needs (it ignores short ones). Never `base` alone: that diffs to the working tree, others'
/// edits included.
pub fn revu_url(change: &LeadChange) -> String {
    let mut path = String::new();
    for byte in change.worktree.bytes() {
        if byte.is_ascii_alphanumeric() || b"-._~".contains(&byte) {
            path.push(byte as char);
        } else {
            path.push_str(&format!("%{byte:02X}"));
        }
    }
    let mut url = format!("vscode://broderick-westrope.revu/focus?path={path}");
    if full_hash(&change.commits_base) && full_hash(&change.commits_head) {
        url.push_str(&format!("&base={}&head={}", change.commits_base, change.commits_head));
    }
    url
}

/// A whole SHA-1 or SHA-256 object name, lowercase as git writes it and Revu reads it.
fn full_hash(sha: &str) -> bool {
    matches!(sha.len(), 40 | 64) && sha.bytes().all(|b| matches!(b, b'0'..=b'9' | b'a'..=b'f'))
}

/// The most characters of a report's first line a done row shows before it uses the PR's state.
pub const REPORT_MAX: usize = 48;

/// A done lead's row status. Once every change has a decided PR (merged, closed, or approved with
/// checks passing) and no unpushed commits, the first PR approved and owed a merge, else the last;
/// a PR whose lookup failed is never decided. Otherwise its report's first line when it fits in [`REPORT_MAX`], else the
/// state of its first undecided PR, else "Done".
pub fn done_status(lead: &Lead) -> DoneStatus {
    let prs: Vec<(usize, &PullRequest)> =
        lead.changes.iter().enumerate().filter_map(|(at, change)| Some((at, change.pr.as_ref()?))).collect();
    let decided: Option<Vec<(usize, &PullRequest, String)>> = lead
        .changes
        .iter()
        .enumerate()
        .map(|(at, change)| {
            let pr = change.pr.as_ref().filter(|_| change.pr_error.is_empty() && commit_counts(change).1 == 0)?;
            decided_pr(pr).map(|status| (at, pr, status))
        })
        .collect();
    if let Some(mut decided) = decided {
        let owed = decided.iter().position(|(_, pr, _)| ChangeLook::of_pr(pr) == ChangeLook::Open);
        if let Some((at, _, text)) = owed.or(decided.len().checked_sub(1)).map(|at| decided.swap_remove(at)) {
            return DoneStatus { text, change: Some(at) };
        }
    }
    let line = report_line(&crate::model::first_line(&lead.result));
    if !line.is_empty() && line.chars().count() <= REPORT_MAX {
        return DoneStatus { text: line, change: None };
    }
    match prs.into_iter().find(|(_, pr)| decided_pr(pr).is_none()) {
        Some((at, pr)) => DoneStatus { text: pr_status(pr), change: Some(at) },
        None => DoneStatus { text: "Done".into(), change: None },
    }
}

/// A done row's status line, and the index of the change whose PR it names.
#[derive(Clone, Debug, PartialEq)]
pub struct DoneStatus {
    pub text: String,
    pub change: Option<usize>,
}

/// A PR's state when nothing is left but merging it, or it's over.
fn decided_pr(pr: &PullRequest) -> Option<String> {
    let n = pr.number;
    match ChangeLook::of_pr(pr) {
        ChangeLook::Merged => Some(format!("PR #{n} merged")),
        ChangeLook::Closed => Some(format!("PR #{n} closed")),
        ChangeLook::Open if pr.review_decision == "approved" && Checks::of_pr(pr) == Some(Checks::Passing) => {
            Some(format!("PR #{n} approved · merge"))
        }
        _ => None,
    }
}

/// A PR's review decision in words.
pub fn decision_word(pr: &PullRequest) -> Option<&'static str> {
    match pr.review_decision.as_str() {
        "approved" => Some("approved"),
        "changes_requested" => Some("changes requested"),
        "review_required" => Some("review required"),
        _ => None,
    }
}

/// An undecided PR's state: draft, its review decision and its checks.
fn pr_status(pr: &PullRequest) -> String {
    let decision = match pr.review_decision.as_str() {
        "review_required" => Some("review required"),
        "changes_requested" => Some("changes requested"),
        "approved" => Some("approved"),
        _ => None,
    };
    let words: Vec<&str> = pr.draft.then_some("draft").into_iter().chain(decision).chain(Checks::of_pr(pr).map(|c| c.words())).collect();
    if words.is_empty() { format!("PR #{} open", pr.number) } else { format!("PR #{} · {}", pr.number, words.join(" · ")) }
}

/// A report's first line as a row reads it: link and image text kept, bare and `<…>` URLs
/// dropped, code spans' backticks, emphasis and heading marks gone, spaces collapsed. Emphasis
/// touching a word character outside its markers (`__init__.py`, `a*b*`) stays as written.
fn report_line(text: &str) -> String {
    use rune_markdown::{Event, LinkType, Options, Parser, Tag};
    let mut out = String::new();
    let mut skip = 0usize;
    for (event, range) in Parser::new_ext(text, Options::ENABLE_AUTOLINKS).into_offset_iter() {
        if skip > 0 {
            match event {
                Event::Start(_) => skip += 1,
                Event::End(_) => skip -= 1,
                _ => {}
            }
            continue;
        }
        match event {
            Event::Start(Tag::Link { link_type: LinkType::Autolink | LinkType::Email, .. }) => skip = 1,
            Event::Start(Tag::Emphasis | Tag::Strong) if in_a_word(text, range.clone()) => {
                out.push_str(&text[range]);
                skip = 1;
            }
            Event::Text(t) | Event::Code(t) => out.push_str(&t),
            Event::SoftBreak | Event::HardBreak => out.push(' '),
            _ => {}
        }
    }
    out.split_whitespace().collect::<Vec<_>>().join(" ")
}

/// Whether the text at `range` touches a letter or digit just outside it, or a `.` before one.
fn in_a_word(text: &str, range: std::ops::Range<usize>) -> bool {
    let before = text[..range.start].chars().next_back();
    let mut after = text[range.end..].chars();
    let next = after.next();
    let word = |c: Option<char>| c.is_some_and(char::is_alphanumeric);
    word(before) || word(next) || (next == Some('.') && word(after.next()))
}

impl State {
    pub(crate) fn done_lead(&self) -> Option<&Lead> {
        self.selected_lead().filter(|lead| lead.display_state == DisplayState::Done && !lead.changes.is_empty())
    }

    /// The index of `lead`'s selected change: the one Brodie last clicked, else the one whose PR
    /// its row names, else the first.
    pub fn selected_change(&self, lead: &Lead) -> usize {
        let picked = self.reviews.get(&lead.session_id).and_then(|review| review.selected.as_deref()).and_then(|id| position(lead, id));
        picked.or_else(|| done_status(lead).change).unwrap_or(0)
    }

    /// Whether a change shows its files: as Brodie left it, else open when it's the only one.
    pub fn change_open(&self, lead: &Lead, index: usize) -> bool {
        let Some(change) = lead.changes.get(index) else { return false };
        let id = change_id(change, index);
        self.reviews.get(&lead.session_id).and_then(|review| review.open.get(&id).copied()).unwrap_or(lead.changes.len() == 1)
    }

    /// Selects the selected lead's change `id`.
    pub fn select_change(&mut self, id: &str) {
        let Some(lead) = self.done_lead() else { return };
        if position(lead, id).is_none() {
            return;
        }
        let lead = lead.session_id.clone();
        self.reviews.entry(lead).or_default().selected = Some(id.to_string());
    }

    /// A click on a change's header, as the mock's `chg`: opens or shuts it, and selects it.
    pub fn toggle_change(&mut self, id: &str) {
        let Some(lead) = self.done_lead() else { return };
        let Some(index) = position(lead, id) else { return };
        let open = !self.change_open(lead, index);
        let lead = lead.session_id.clone();
        self.reviews.entry(lead).or_default().open.insert(id.to_string(), open);
        self.select_change(id);
    }

    /// Whether the selected lead's Recorded line shows its files; shut until Brodie opens it.
    pub fn recorded_open(&self, lead: &Lead) -> bool {
        self.reviews.get(&lead.session_id).is_some_and(|review| review.recorded_open)
    }

    /// A click on the Recorded line: opens or shuts its files.
    pub fn toggle_recorded(&mut self) {
        let Some(lead) = self.selected_lead().filter(|lead| lead.display_state == DisplayState::Done && !lead.recorded.is_empty()) else {
            return;
        };
        let review = self.reviews.entry(lead.session_id.clone()).or_default();
        review.recorded_open = !review.recorded_open;
    }

    /// Forgets the review state of leads neither the model nor home holds any more.
    pub fn prune_reviews(&mut self) {
        let (model, home) = (&self.model, &self.home);
        self.reviews.retain(|lead, _| model.lead(lead).is_some() || home.lead(lead).is_some());
    }

    /// The change `id`, selecting it, or the selected one.
    fn take_change(&mut self, id: Option<&str>) -> Option<LeadChange> {
        if let Some(id) = id {
            self.select_change(id);
        }
        let lead = self.done_lead()?;
        let index = match id {
            Some(id) => position(lead, id)?,
            None => self.selected_change(lead),
        };
        lead.changes.get(index).cloned()
    }

    /// `o`, or a change's PR link: opens the PR in the browser, saying so only if it didn't
    /// open. A change without a PR, or with a link that isn't `https`, says so.
    pub fn open_pr(&mut self, id: Option<&str>, tx: &mut Tx) {
        let Some(change) = self.take_change(id) else { return };
        let Some(pr) = change.pr.as_ref().filter(|pr| !pr.url.is_empty()) else {
            let why = if pushed(&change) { "No PR yet: this change is pushed" } else { "No PR yet: this change is local" };
            self.actions.say(why, tx.clock());
            return;
        };
        if !pr.url.starts_with("https://") {
            self.actions.say("PR link isn't https", tx.clock());
            return;
        }
        if self.actions.withheld(&pr.url) {
            return;
        }
        let number = pr.number;
        let opened = tx.open_url_then(&pr.url, move |s: &mut State, result, tx: &mut Tx| {
            if let Err(why) = result {
                s.actions.say(format!("Couldn't open PR #{number}: {why}"), tx.clock());
            }
        });
        if let Err(why) = opened {
            self.actions.say(format!("Couldn't open PR #{number}: {why}"), tx.clock());
        }
    }

    /// `D`, or a change's Review in Revu: opens its worktree in Revu. A failure on the way
    /// comes back as `Update::NotOpened`.
    pub fn open_revu(&mut self, id: Option<&str>, tx: &mut Tx) {
        let Some(change) = self.take_change(id) else { return };
        if change.worktree.is_empty() {
            self.actions.say("This change has no worktree to open", tx.clock());
            return;
        }
        if !std::path::Path::new(&change.worktree).is_absolute() {
            self.actions.say(format!("Can't open {} in Revu: not an absolute path", change.worktree), tx.clock());
            return;
        }
        let name = change_name(&change);
        if self.actions.launch(&change.worktree, &revu_url(&change)) {
            self.actions.say(format!("Opening {name} in Revu"), tx.clock());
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

    fn status(lead: &Lead) -> String {
        done_status(lead).text
    }

    #[test]
    fn a_decided_lead_owing_a_merge_says_so_over_a_later_merged_pr() {
        let approved = json!({"number": 409, "state": "open", "review_decision": "approved", "checks": "success"});
        let merged = json!({"number": 410, "state": "merged"});
        assert_eq!(status(&lead_with_prs("Short report", &[approved, merged])), "PR #409 approved · merge");
    }

    #[test]
    fn an_undecided_pr_after_an_approved_one_is_the_fallback() {
        let approved = json!({"number": 409, "state": "open", "review_decision": "approved", "checks": "success"});
        let waiting = json!({"number": 410, "state": "open", "review_decision": "review_required"});
        let long = "x".repeat(REPORT_MAX + 1);
        assert_eq!(status(&lead_with_prs(&long, &[approved.clone(), waiting.clone()])), "PR #410 · review required");
        assert_eq!(status(&lead_with_prs("Short report", &[approved, waiting])), "Short report");
    }

    #[test]
    fn a_failed_pr_lookup_keeps_a_lead_from_reading_as_decided() {
        let lead = |result: &str| -> Lead {
            serde_json::from_value(json!({"session_id": "d", "display_state": "done", "result": result, "changes": [
                {"repo": "r", "branch": "a", "pr": {"number": 409, "state": "merged"}},
                {"repo": "r", "branch": "b", "pr_error": "gh: not logged in"}
            ]}))
            .unwrap()
        };
        assert_eq!(status(&lead("Short report")), "Short report");
        assert_eq!(status(&lead(&"x".repeat(REPORT_MAX + 1))), "Done");
    }

    #[test]
    fn local_work_keeps_a_merged_pr_from_reading_as_decided() {
        let lead = |result: &str, local: Value| -> Lead {
            serde_json::from_value(json!({"session_id": "d", "display_state": "done", "result": result, "changes": [
                {"repo": "r", "branch": "a", "pr": {"number": 409, "state": "merged"}},
                local
            ]}))
            .unwrap()
        };
        let unpushed = json!({"repo": "r", "branch": "b", "pr": {"number": 410, "state": "merged"},
            "commits": [{"sha": "a1", "subject": "x", "pushed": true}, {"sha": "b2", "subject": "y", "pushed": false}]});
        assert_eq!(status(&lead("Short report", unpushed.clone())), "Short report");
        assert_eq!(status(&lead(&"x".repeat(REPORT_MAX + 1), unpushed)), "Done");
        let no_pr = json!({"repo": "r", "branch": "c", "commits": [{"sha": "c3", "subject": "z", "pushed": true}]});
        assert_eq!(status(&lead("Short report", no_pr)), "Short report");
        let open = json!({"repo": "r", "branch": "d", "ahead": 1, "unpushed": 1, "pr": {"number": 411, "state": "open"}});
        assert_eq!(status(&lead(&"x".repeat(REPORT_MAX + 1), open)), "PR #411 open", "the open PR is still the fallback");
    }

    fn lead_with_prs(result: &str, prs: &[Value]) -> Lead {
        let changes: Vec<Value> = prs.iter().map(|pr| json!({"repo": "r", "branch": "b", "pr": pr})).collect();
        serde_json::from_value(json!({"session_id": "d", "display_state": "done", "result": result, "changes": changes})).unwrap()
    }

    #[test]
    fn a_done_lead_whose_pr_merged_says_so_over_its_report() {
        let lead = lead_with_prs("Short report", &[json!({"number": 409, "state": "merged"})]);
        assert_eq!(status(&lead), "PR #409 merged");
        let lead = lead_with_prs("Short report", &[json!({"number": 409, "state": "closed"})]);
        assert_eq!(status(&lead), "PR #409 closed");
    }

    #[test]
    fn a_done_lead_whose_pr_is_approved_and_green_asks_for_the_merge() {
        let pr = json!({"number": 409, "state": "open", "review_decision": "approved", "checks": "success"});
        assert_eq!(status(&lead_with_prs("Short report", &[pr])), "PR #409 approved · merge");
    }

    #[test]
    fn a_done_lead_shows_its_reports_first_line_when_short() {
        let pr = json!({"number": 409, "state": "open", "review_decision": "review_required"});
        assert_eq!(status(&lead_with_prs("\nNeeds your **merge** OK\n\nDetail.", &[pr])), "Needs your merge OK");
    }

    #[test]
    fn a_reports_first_line_loses_links_urls_emphasis_and_heading_marks_before_the_count() {
        let report = "Opened [PR #412](https://github.com/o/r/pull/412), needs your merge";
        assert_eq!(status(&lead_with_prs(report, &[])), "Opened PR #412, needs your merge");
        assert_eq!(report_line("## Fixed *the* _retry_ loop, see https://x.io/a/b"), "Fixed the retry loop, see");
        assert_eq!(report_line("Opened <https://x.io/a> for **you**"), "Opened for you");
        assert_eq!(report_line("Kept `*.go` and snake_case and 5 * 3"), "Kept *.go and snake_case and 5 * 3");
        assert_eq!(report_line("#409 merged"), "#409 merged");
    }

    #[test]
    fn a_reports_first_line_keeps_identifiers_globs_alt_text_and_link_text() {
        assert_eq!(report_line("Fixed __init__.py and *.go files"), "Fixed __init__.py and *.go files");
        assert_eq!(report_line("Kept *.go and a*b and 5 * 3"), "Kept *.go and a*b and 5 * 3");
        assert_eq!(report_line("See ![the chart](x.png) now"), "See the chart now");
        assert_eq!(report_line("Read [Foo](https://en.wiki/Foo_(bar)) first"), "Read Foo first");
    }

    #[test]
    fn the_report_cutoff_counts_characters_not_bytes() {
        let fits = "é".repeat(REPORT_MAX);
        assert_eq!(status(&lead_with_prs(&fits, &[])), fits);
        assert_eq!(status(&lead_with_prs(&"é".repeat(REPORT_MAX + 1), &[])), "Done");
    }

    #[test]
    fn a_done_lead_with_a_long_report_shows_its_first_prs_state() {
        let long = "x".repeat(REPORT_MAX + 1);
        let pr = |extra: Value| {
            let mut pr = json!({"number": 409, "state": "open"});
            pr.as_object_mut().unwrap().extend(extra.as_object().unwrap().clone());
            pr
        };
        let status = |prs: &[Value]| status(&lead_with_prs(&long, prs));
        assert_eq!(
            status(&[pr(json!({"review_decision": "review_required"})), json!({"number": 410, "state": "merged"})]),
            "PR #409 · review required"
        );
        assert_eq!(
            status(&[pr(json!({"review_decision": "changes_requested", "checks": "failure"}))]),
            "PR #409 · changes requested · checks failing"
        );
        assert_eq!(status(&[pr(json!({"draft": true}))]), "PR #409 · draft");
        assert_eq!(status(&[pr(json!({}))]), "PR #409 open");
        assert_eq!(status(&[]), "Done");
        assert_eq!(done_status(&lead_with_prs("", &[])).text, "Done");
    }

    #[test]
    fn a_decided_pr_wins_only_when_every_pr_is_decided() {
        let merged = json!({"number": 409, "state": "merged"});
        let open = json!({"number": 410, "state": "open", "review_decision": "review_required"});
        let long = "x".repeat(REPORT_MAX + 1);
        assert_eq!(status(&lead_with_prs(&long, &[merged.clone(), open.clone()])), "PR #410 · review required");
        assert_eq!(done_status(&lead_with_prs(&long, &[merged.clone(), open.clone()])).change, Some(1), "the PR it names");
        assert_eq!(done_status(&lead_with_prs("Short report", &[merged.clone(), open.clone()])).change, None, "a report names none");
        assert_eq!(status(&lead_with_prs("Short report", &[merged.clone(), open])), "Short report");
        let closed = json!({"number": 411, "state": "closed"});
        assert_eq!(status(&lead_with_prs("Short report", &[merged, closed])), "PR #411 closed");
    }

    #[test]
    fn a_review_decision_has_words_for_each_state_github_sends() {
        let pr = |decision: &str| serde_json::from_value::<PullRequest>(json!({"review_decision": decision})).unwrap();
        assert_eq!(decision_word(&pr("approved")), Some("approved"));
        assert_eq!(decision_word(&pr("changes_requested")), Some("changes requested"));
        assert_eq!(decision_word(&pr("review_required")), Some("review required"));
        assert_eq!(decision_word(&pr("")), None);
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
        let full =
            meta(&change(json!({"repo": "/src/anvil", "branch": "feat/x", "base": "main", "ahead": 3, "unpushed": 1, "uncommitted": 2})));
        assert_eq!(full.text(), "anvil · feat/x against main · 3 commits · ↑1 · 2 uncommitted");
        assert_eq!(full.code.iter().map(|&(a, b)| &full.place[a..b]).collect::<Vec<_>>(), ["feat/x", "main"]);
        assert_eq!(full.unpushed, Some(1));
        let short = meta(&change(json!({"repo": "/src/wtp", "branch": "main", "base": "main", "ahead": 1, "on_default_branch": true,
            "commits": [{"sha": "a1", "subject": "x", "pushed": true}]})));
        assert_eq!(short.text(), "wtp · main · 1 commit · default branch", "no base against itself");
        assert_eq!(short.code.len(), 1);
    }

    #[test]
    fn the_meta_counts_the_leads_own_commits_not_the_branchs() {
        let commit = |pushed: bool| json!({"sha": "a1", "subject": "x", "pushed": pushed});
        let own = meta(&change(json!({"repo": "/src/hub", "branch": "master", "base": "master", "ahead": 931, "unpushed": 931,
            "on_default_branch": true, "commits": [commit(true), commit(false)]})));
        assert_eq!(own.text(), "hub · master · 2 commits · ↑1 · default branch");
        let feature = meta(&change(json!({"repo": "/src/a", "branch": "feat/x", "base": "main", "ahead": 9, "unpushed": 9,
            "commits": [commit(true)]})));
        assert_eq!(feature.text(), "a · feat/x against main · 1 commit", "ahead and unpushed are the branch's, not the lead's");
    }

    #[test]
    fn without_commits_the_meta_falls_back_to_the_branch_off_the_default_branch() {
        let older = meta(&change(json!({"repo": "/src/hub", "branch": "master", "base": "master", "ahead": 931, "unpushed": 931,
            "on_default_branch": true, "uncommitted": 1})));
        assert_eq!(older.text(), "hub · master · 1 uncommitted · default branch", "931 commits since the remote's say nothing");
        let feature = meta(&change(json!({"repo": "/src/a", "branch": "feat/x", "base": "main", "ahead": 3, "unpushed": 1})));
        assert_eq!(feature.text(), "a · feat/x against main · 3 commits · ↑1");
    }

    #[test]
    fn pushed_reads_the_leads_own_commits_when_there_are_some() {
        let commit = |pushed: bool| json!({"sha": "a1", "subject": "x", "pushed": pushed});
        let word = |extra: Value| {
            let mut value = json!({"ahead": 5, "unpushed": 0});
            value.as_object_mut().unwrap().extend(extra.as_object().unwrap().clone());
            state_word(&change(value))
        };
        assert_eq!(word(json!({"commits": [commit(true), commit(true)]})), "Pushed, no PR");
        assert_eq!(word(json!({"commits": [commit(true), commit(false)]})), "Local only", "the branch is pushed, the lead's last isn't");
        assert_eq!(word(json!({})), "Pushed, no PR", "an older host's branch counts");
        assert_eq!(word(json!({"on_default_branch": true})), "Local only", "but not on the default branch");
    }

    #[test]
    fn a_detached_head_has_no_branch_in_its_meta_or_its_name() {
        let detached = change(json!({"repo": "/src/anvil", "worktree": "/wt/x", "branch": "", "base": "main", "ahead": 2}));
        let line = meta(&detached);
        assert_eq!(line.text(), "anvil · 2 commits");
        assert!(line.code.is_empty());
        assert_eq!(change_name(&detached), "anvil");
        assert_eq!(change_name(&change(json!({"repo": "/src/anvil", "branch": "feat/x"}))), "anvil/feat/x");
    }

    #[test]
    fn change_ids_are_worktrees_without_slashes_or_their_place() {
        assert_eq!(change_id(&change(json!({"worktree": "/Users/b/wt/x"})), 3), "Users:b:wt:x");
        assert_eq!(change_id(&change(json!({})), 3), "#3");
    }

    #[test]
    fn the_revu_link_encodes_the_whole_path() {
        let focus = "vscode://broderick-westrope.revu/focus?path=";
        let url = |worktree: &str| revu_url(&change(json!({"worktree": worktree})));
        assert_eq!(
            url("/Users/b/Library/Application Support/wt/feat x"),
            format!("{focus}%2FUsers%2Fb%2FLibrary%2FApplication%20Support%2Fwt%2Ffeat%20x")
        );
        assert_eq!(url("/a&b#c%d?e=f"), format!("{focus}%2Fa%26b%23c%25d%3Fe%3Df"));
        assert_eq!(url("/wt/café"), format!("{focus}%2Fwt%2Fcaf%C3%A9"));
        assert_eq!(url("-x/y"), format!("{focus}-x%2Fy"));
    }

    #[test]
    fn the_revu_link_focuses_the_leads_range_only_with_both_full_hashes() {
        let base = "1a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d";
        let head = "e07f3d2c1b0a9f8e7d6c5b4a3f2e1d0c9b8a7f61";
        let url = |b: &str, h: &str| revu_url(&change(json!({"worktree": "/wt/x", "commits_base": b, "commits_head": h})));
        assert_eq!(url(base, head), format!("vscode://broderick-westrope.revu/focus?path=%2Fwt%2Fx&base={base}&head={head}"));
        let plain = "vscode://broderick-westrope.revu/focus?path=%2Fwt%2Fx";
        assert_eq!(url(base, ""), plain, "never base alone: that diffs to the working tree");
        assert_eq!(url("", head), plain);
        assert_eq!(url("1a2b3c4", head), plain, "Revu ignores short hashes");
        assert_eq!(url(&format!("{}&x=y", &base[..36]), head), plain, "only hex reaches the link");
        assert_eq!(url(base, &head.to_uppercase()), plain, "Revu reads lowercase only, so it would keep the base alone");
        let sha256 = "ab".repeat(32);
        assert!(url(&sha256, &sha256).ends_with(&format!("&base={sha256}&head={sha256}")));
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

    const LINT: &str = "change-Users:brodie:wt:tally-lint";
    const SSE: &str = "change-Users:brodie:wt:serve-sse";
    const WTP: &str = "change-Users:brodie:wt:wtp-prune";

    fn key(group: &str, part: &str) -> String {
        format!("{group}/{part}")
    }

    fn feed(rt: &mut rune::Runtime<State>, update: Update) {
        let (updates, inbox) = std::sync::mpsc::channel();
        rt.state.inbox = Some(inbox);
        updates.send(update).unwrap();
        rt.frame(1.0 / 60.0);
    }

    fn lint_with(changes: Value) -> Update {
        let event = crate::api::Event {
            kind: "lead.changed".into(),
            key: "lead:lead-lint".into(),
            data: json!({"session_id": "lead-lint", "chief_session_id": "chief-topics", "handle": "tally-lint", "display_state": "done",
                "changes": changes}),
            ..Default::default()
        };
        Update::Stream("chief".into(), StreamMsg::Event(event))
    }

    fn texts(rt: &rune::Runtime<State>) -> Vec<String> {
        rt.elements().into_iter().filter_map(|e| e.text).collect()
    }

    fn notice(rt: &rune::Runtime<State>) -> Option<String> {
        rt.state.actions.notice().map(|t| t.text())
    }

    #[test]
    fn o_opens_the_selected_changes_pr_and_d_opens_its_worktree_in_revu() {
        let mut rt = runtime("lead-lint", false);
        typed(&mut rt, "o");
        assert_eq!(rt.take_url_requests(), ["https://github.com/example/tally/pull/412"]);
        assert_eq!(notice(&rt), None, "an open that worked says nothing");
        typed(&mut rt, "D");
        assert_eq!(
            rt.state.actions.launched(),
            [
                "vscode://broderick-westrope.revu/focus?path=%2FUsers%2Fbrodie%2Fwt%2Ftally-lint&base=1a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d&head=e07f3d2c1b0a9f8e7d6c5b4a3f2e1d0c9b8a7f61"
            ],
            "the lead's own range"
        );
        assert_eq!(notice(&rt).as_deref(), Some("Opening tally/lint-rules in Revu"));
        assert!(rt.state.actions.captured().is_empty(), "nothing sent to a host");

        rt.click(&key(LINT, "pr"));
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.take_url_requests().len(), 1, "the PR link opens it too");
        rt.click(&key(LINT, "revu"));
        rt.click("dock-revu");
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.actions.launched().len(), 3, "and both Revu buttons");
    }

    #[test]
    fn o_opens_the_pr_the_row_names_until_brodie_picks_a_change() {
        let mut rt = runtime("lead-lint", false);
        let change = |branch: &str, pr: Value| json!({"repo": "/src/a", "worktree": format!("/wt/{branch}"), "branch": branch, "pr": pr});
        feed(
            &mut rt,
            lint_with(json!([
                change("a", json!({"number": 8, "url": "https://github.com/o/r/pull/8", "state": "merged"})),
                change(
                    "b",
                    json!({"number": 9, "url": "https://github.com/o/r/pull/9", "state": "open", "review_decision": "approved",
                    "checks": "success"})
                ),
            ])),
        );
        let lead = rt.state.model.lead("lead-lint").unwrap().clone();
        assert_eq!(done_status(&lead).text, "PR #9 approved · merge");
        assert_eq!(rt.state.selected_change(&lead), 1);
        typed(&mut rt, "o");
        assert_eq!(rt.take_url_requests(), ["https://github.com/o/r/pull/9"]);
        rt.state.select_change("wt:a");
        typed(&mut rt, "o");
        assert_eq!(rt.take_url_requests(), ["https://github.com/o/r/pull/8"], "a change Brodie picked wins");
    }

    #[test]
    fn o_and_d_act_only_on_a_done_lead_with_changes() {
        let mut rt = runtime("lead-prune", false);
        typed(&mut rt, "o");
        typed(&mut rt, "D");
        assert!(rt.take_url_requests().is_empty() && rt.state.actions.launched().is_empty());

        let mut rt = runtime("lead-lint", false);
        feed(&mut rt, lint_with(json!([])));
        typed(&mut rt, "o");
        typed(&mut rt, "D");
        assert!(rt.take_url_requests().is_empty() && rt.state.actions.launched().is_empty(), "no changes, nothing to open");
        assert_eq!(notice(&rt), None);
    }

    #[test]
    fn o_and_d_typed_in_the_feedback_box_open_nothing() {
        let mut rt = runtime("lead-lint", false);
        typed(&mut rt, "r");
        typed(&mut rt, "o");
        typed(&mut rt, "D");
        assert_eq!(rt.state.dock.steer.text, "oD");
        assert!(rt.take_url_requests().is_empty() && rt.state.actions.launched().is_empty());
    }

    #[test]
    fn a_pr_link_opens_only_over_https() {
        for url in ["file:///etc/passwd", "mailto:x@y", "http://github.com/a/b/pull/1"] {
            let mut rt = runtime("lead-lint", false);
            feed(
                &mut rt,
                lint_with(json!([{"repo": "/src/a", "worktree": "/wt/a", "branch": "b", "files": [],
                "pr": {"number": 9, "url": url, "state": "open"}}])),
            );
            typed(&mut rt, "o");
            assert!(rt.take_url_requests().is_empty(), "{url} opened");
            assert_eq!(notice(&rt).as_deref(), Some("PR link isn't https"), "{url}");
        }
    }

    #[test]
    fn revu_refuses_a_relative_worktree_and_hides_for_none() {
        let mut rt = runtime("lead-lint", false);
        feed(&mut rt, lint_with(json!([{"repo": "/src/a", "worktree": "wt/a", "branch": "b", "files": []}])));
        typed(&mut rt, "D");
        assert!(rt.state.actions.launched().is_empty());
        assert_eq!(notice(&rt).as_deref(), Some("Can't open wt/a in Revu: not an absolute path"));

        feed(&mut rt, lint_with(json!([{"repo": "/src/a", "worktree": "", "branch": "b", "files": []}])));
        assert!(rt.find("change-#0").is_some(), "keyed by place without a worktree");
        assert!(rt.find("change-#0/revu").is_none() && rt.find("dock-revu").is_none(), "no worktree, no Revu button");
    }

    #[test]
    fn read_chips_open_the_documents_and_the_report_drops_the_line() {
        let dir = tempfile::tempdir().unwrap();
        let doc = dir.path().join("design.md");
        std::fs::write(&doc, "# Design").unwrap();
        let mut rt = runtime("lead-lint", false);
        let report = format!("Built the rule.\n\nRecorded: tooling/notes.md\nRead: `{}`, /nowhere/plan.md", doc.display());
        let lead = json!({"session_id": "lead-lint", "chief_session_id": "chief-topics", "handle": "tally-lint", "display_state": "done", "result": report});
        let event = crate::api::Event { kind: "lead.changed".into(), key: "lead:lead-lint".into(), data: lead, ..Default::default() };
        feed(&mut rt, Update::Stream("chief".into(), StreamMsg::Event(event)));
        rt.frame(1.0 / 60.0);
        let all = texts(&rt);
        assert!(all.iter().any(|t| t == "design.md"), "{all:?}");
        let folder = std::fs::canonicalize(dir.path()).unwrap_or(dir.path().to_path_buf());
        assert!(all.iter().any(|t| *t == folder.display().to_string() || *t == dir.path().display().to_string()), "its folder: {all:?}");
        assert!(rt.find("read-1").is_none(), "a missing document gets no chip");
        assert!(all.iter().any(|t| t.contains("Read:")), "with a document missing, the line stays in the report: {all:?}");
        assert!(all.iter().any(|t| t.contains("Recorded:")));
        rt.click("read-0");
        assert_eq!(rt.state.actions.launched(), [format!("/usr/bin/open -- {}", std::fs::canonicalize(&doc).unwrap().display())]);
    }

    fn done_lead(report: &str, changes: Value) -> Update {
        let lead = json!({"session_id": "lead-lint", "chief_session_id": "chief-topics", "handle": "tally-lint", "display_state": "done",
            "result": report, "changes": changes});
        Update::Stream(
            "chief".into(),
            StreamMsg::Event(crate::api::Event {
                kind: "lead.changed".into(),
                key: "lead:lead-lint".into(),
                data: lead,
                ..Default::default()
            }),
        )
    }

    #[test]
    fn a_pr_chip_shows_its_state_and_opens_in_the_browser() {
        let mut rt = runtime("lead-lint", false);
        let pr = json!([{"repo": "/r", "worktree": "/wt", "branch": "b", "files": [],
            "pr": {"number": 412, "url": "https://github.com/example/tally/pull/412", "state": "open", "checks": "success", "review_decision": "approved"}}]);
        feed(&mut rt, done_lead("Opened the PR.\nRead: https://github.com/example/tally/pull/412", pr));
        rt.frame(1.0 / 60.0);
        let all = texts(&rt);
        assert!(all.iter().any(|t| t == "PR #412"), "{all:?}");
        assert!(all.iter().any(|t| t == "example/tally · Open · approved · checks passing"), "{all:?}");
        assert!(all.iter().any(|t| t == "Ready to review"));
        rt.click("read-0");
        assert_eq!(rt.take_url_requests(), ["https://github.com/example/tally/pull/412"]);
    }

    #[test]
    fn an_older_report_without_a_read_line_shows_its_pr_links() {
        let mut rt = runtime("lead-lint", false);
        feed(&mut rt, done_lead("Landed in https://github.com/o/r/pull/9 after review.", json!([])));
        rt.frame(1.0 / 60.0);
        let all = texts(&rt);
        assert!(all.iter().any(|t| t == "PR #9") && all.iter().any(|t| t == "o/r"), "{all:?}");
        assert!(all.iter().any(|t| t == "Ready to review"), "a PR to look at is something to review: {all:?}");
    }

    #[test]
    fn a_lead_with_nothing_to_review_is_done() {
        let mut rt = runtime("lead-lint", false);
        feed(&mut rt, done_lead("Answered the question; nothing changed.", json!([])));
        rt.frame(1.0 / 60.0);
        let all = texts(&rt);
        assert!(all.iter().any(|t| t == "Done") && !all.iter().any(|t| t == "Ready to review"), "{all:?}");
        assert!(rt.find("read-0").is_none() && rt.find("report").is_some());
    }

    fn notes(repo: &str, worktree: &str, files: &[&str], commits: usize) -> Value {
        let files: Vec<Value> = files.iter().map(|path| json!({"path": path, "added": 1, "deleted": 0})).collect();
        let commits: Vec<Value> = (0..commits).map(|at| json!({"sha": format!("{at:040x}"), "subject": "Record it"})).collect();
        json!({"repo": repo, "worktree": worktree, "branch": "main", "on_default_branch": true, "files": files, "commits": commits})
    }

    #[test]
    fn recorded_words_count_each_file_and_repo_once() {
        let words = |changes: Vec<Value>| recorded_words(&serde_json::from_value::<Vec<LeadChange>>(json!(changes)).unwrap());
        assert_eq!(words(vec![notes("/n/a", "/n/a", &["open.md"], 1)]), "Recorded 1 file in 1 repo");
        assert_eq!(
            words(vec![
                notes("/n/a", "/n/a", &["open.md", "notes.md"], 1),
                notes("/n/a", "/wt/a", &["open.md"], 1),
                notes("/n/b", "/n/b", &["open.md"], 1)
            ]),
            "Recorded 3 files in 2 repos",
            "a file in two worktrees of one repo is one file, and the same name in another repo is another"
        );
        assert_eq!(words(vec![notes("/n/a", "/n/a", &[], 2)]), "Recorded 2 commits in 1 repo", "commits that touched no file");
    }

    fn done_with_recorded(report: &str, changes: Value, recorded: Value) -> Update {
        let Update::Stream(id, StreamMsg::Event(mut event)) = done_lead(report, changes) else { unreachable!() };
        event.data["recorded"] = recorded;
        Update::Stream(id, StreamMsg::Event(event))
    }

    #[test]
    fn a_lead_that_only_recorded_notes_is_done_with_one_quiet_line() {
        let mut rt = runtime("lead-lint", false);
        feed(
            &mut rt,
            done_with_recorded(
                "Recorded the finding.\nRecorded: open.md",
                json!([]),
                json!([notes("/n/tally", "/n/tally", &["open.md", "notes.md"], 1)]),
            ),
        );
        rt.frame(1.0 / 60.0);
        let all = texts(&rt);
        assert!(all.iter().any(|t| t == "Done") && !all.iter().any(|t| t == "Ready to review"), "{all:?}");
        assert!(all.iter().any(|t| t == "Recorded 2 files in 1 repo"), "{all:?}");
        assert!(rt.find("changes").is_none(), "no Changes section");
        assert!(!all.iter().any(|t| t == "notes.md"), "the files start shut: {all:?}");
        rt.click("recorded-head");
        rt.frame(1.0 / 60.0);
        let all = texts(&rt);
        assert!(all.iter().any(|t| t == "/n/tally") && all.iter().any(|t| t == "notes.md"), "{all:?}");
        rt.click("recorded-head");
        rt.frame(1.0 / 60.0);
        assert!(!texts(&rt).iter().any(|t| t == "notes.md"), "a second click shuts them");
    }

    #[test]
    fn recorded_notes_leave_a_code_changes_count_alone() {
        let mut rt = runtime("lead-lint", false);
        let code = json!([{"repo": "/r", "worktree": "/wt", "branch": "b", "files": [{"path": "a.go", "added": 3, "deleted": 0}]}]);
        feed(
            &mut rt,
            done_with_recorded("Fixed it.", code, json!([notes("/n/a", "/n/a", &["open.md"], 1), notes("/n/b", "/n/b", &["open.md"], 1)])),
        );
        rt.frame(1.0 / 60.0);
        let all = texts(&rt);
        assert!(all.iter().any(|t| t == "Ready to review") && all.iter().any(|t| t == "Change"), "one change, not three: {all:?}");
        assert!(all.iter().any(|t| t == "+3") && all.iter().any(|t| t == "Recorded 2 files in 2 repos"), "{all:?}");
        assert_eq!(rt.state.model.lead("lead-lint").map(|l| l.changes.len()), Some(1));
    }

    #[test]
    fn a_closed_lead_shows_its_chips_too() {
        let dir = tempfile::tempdir().unwrap();
        let doc = dir.path().join("design.md");
        std::fs::write(&doc, "# Design").unwrap();
        let mut rt = runtime("lead-lint", false);
        let mut closed = crate::fixture::closed_leads();
        closed[0].result = format!("Done.\nRead: `{}`", doc.display());
        let id = closed[0].session_id.clone();
        rt.update(move |s: &mut State, _: &mut rune::Tx| {
            s.home.leads = closed;
            s.open_row(Target::Closed(id));
        });
        rt.frame(1.0 / 60.0);
        rt.frame(1.0 / 60.0);
        let all = texts(&rt);
        assert!(all.iter().any(|t| t == "Closed by the chief"), "the closed sheet shows: {all:?}");
        assert!(all.iter().any(|t| t == "design.md") && !all.iter().any(|t| t.contains("Read:")), "{all:?}");
    }

    #[test]
    fn a_document_written_later_gets_its_chip_when_the_window_comes_forward() {
        let dir = tempfile::tempdir().unwrap();
        let doc = dir.path().join("later.md");
        let mut rt = runtime("lead-lint", false);
        feed(&mut rt, done_lead(&format!("Writing it.\nRead: `{}`", doc.display()), json!([])));
        rt.frame(1.0 / 60.0);
        assert!(rt.find("read-0").is_none());
        std::fs::write(&doc, "# Later").unwrap();
        rt.window_focus(false);
        rt.window_focus(true);
        rt.frame(1.0 / 60.0);
        assert!(rt.find("read-0").is_some(), "relinked on coming forward");
    }

    #[test]
    fn a_launch_that_fails_says_why() {
        let mut rt = runtime("lead-lint", false);
        feed(&mut rt, Update::NotOpened("Couldn't open Revu: The file /wt/gone does not exist.".into()));
        assert_eq!(notice(&rt).as_deref(), Some("Couldn't open Revu: The file /wt/gone does not exist."));
    }

    #[test]
    fn reviews_of_leads_that_left_are_forgotten() {
        let mut rt = runtime("lead-lint", false);
        rt.click(&key(LINT, "head"));
        rt.frame(1.0 / 60.0);
        assert!(rt.state.reviews.contains_key("lead-lint"));
        rt.state.reviews.insert("lead-gone".into(), Review::default());
        rt.frame(1.0 / 60.0);
        assert!(!rt.state.reviews.contains_key("lead-gone") && rt.state.reviews.contains_key("lead-lint"));
    }

    #[test]
    fn an_open_change_lists_the_leads_own_commits() {
        let mut rt = runtime("lead-lint", false);
        let all = texts(&rt);
        for want in ["4be1c0d", "Add the gate-owner lint rule as a warning", "e07f3d2", "Rename the rollout test", "3 commits"] {
            assert!(all.iter().any(|t| t == want), "missing {want}: {all:?}");
        }
        assert!(rt.find(&key(LINT, "commit-0/up")).is_none(), "pushed commits carry no up glyph");
        rt.click(&key(LINT, "head"));
        rt.frame(1.0 / 60.0);
        assert!(rt.find(&key(LINT, "commits")).is_none(), "shut with the files");

        feed(
            &mut rt,
            lint_with(json!([{"repo": "/src/hub", "worktree": "/wt/hub", "branch": "master", "base": "master",
            "ahead": 931, "unpushed": 931, "on_default_branch": true, "files": []}])),
        );
        let all = texts(&rt);
        assert!(!all.iter().any(|t| t.contains("931")), "an older host's count on the default branch hides: {all:?}");
        assert!(rt.find("change-wt:hub/commits").is_none());
    }

    #[test]
    fn a_single_change_starts_open_and_its_header_shuts_it() {
        let mut rt = runtime("lead-lint", false);
        assert!(rt.find(&key(LINT, "files")).is_some(), "one change shows its files");
        assert!(texts(&rt).iter().any(|t| t == "lint/rules/gate-owner.yaml"));
        rt.click(&key(LINT, "head"));
        rt.frame(1.0 / 60.0);
        assert!(rt.find(&key(LINT, "files")).is_none());
        assert!(!texts(&rt).iter().any(|t| t == "lint/rules/gate-owner.yaml"));
        rt.click(&key(LINT, "head"));
        rt.frame(1.0 / 60.0);
        assert!(rt.find(&key(LINT, "files")).is_some());
    }

    #[test]
    fn several_changes_start_shut_and_a_click_selects_one_for_o_and_d() {
        let mut rt = runtime("lead-sse", true);
        let all = texts(&rt);
        for want in ["Changes · 2", "PR #231", "Merged", "Local only", "wtp · wtp-prune-dry against main", "2 commits"] {
            assert!(all.iter().any(|t| t == want), "missing {want}: {all:?}");
        }
        assert!(rt.find(&key(WTP, "meta-unpushed")).is_some(), "↑2 with the up glyph");
        assert!(all.iter().any(|t| t == "3 commits"), "the older host's change falls back to the branch: {all:?}");
        assert!(rt.find(&key(SSE, "files")).is_none() && rt.find(&key(WTP, "files")).is_none(), "several start shut");
        typed(&mut rt, "o");
        assert_eq!(rt.take_url_requests(), ["https://github.com/Broderick-Westrope/anvil/pull/231"], "the first is selected");

        rt.click(&key(WTP, "head"));
        rt.frame(1.0 / 60.0);
        assert!(rt.find(&key(WTP, "files")).is_some() && rt.find(&key(SSE, "files")).is_none());
        assert!(rt.find(&key(WTP, "commit-0/up")).is_some() && rt.find(&key(SSE, "commits")).is_none(), "the lead's commits, unpushed");
        typed(&mut rt, "o");
        assert!(rt.take_url_requests().is_empty());
        assert_eq!(notice(&rt).as_deref(), Some("No PR yet: this change is local"));
        typed(&mut rt, "D");
        assert_eq!(rt.state.actions.launched(), ["vscode://broderick-westrope.revu/focus?path=%2FUsers%2Fbrodie%2Fwt%2Fwtp-prune"]);

        typed(&mut rt, "j");
        typed(&mut rt, "k");
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-sse".into())));
        assert!(rt.find(&key(WTP, "files")).is_some(), "the choice outlasts moving away");
    }

    #[test]
    fn the_report_renders_as_markdown_with_its_code() {
        let rt = runtime("lead-lint", false);
        assert!(rt.find("report").is_some());
        let all = texts(&rt);
        assert!(all.iter().any(|t| t.contains("as a warning, promoting to an error on 15 Jan.")), "first paragraph: {all:?}");
        assert!(all.iter().any(|t| t.contains("11 existing gates fail the rule today")), "list item");
        assert!(all.iter().any(|t| t.contains("promote_after: 2027-01-15")), "code block");
        assert!(!all.iter().any(|t| t.contains("```")), "fences don't show");
    }

    #[test]
    fn a_mermaid_report_draws_its_diagram() {
        let mut rt = runtime("lead-lint", false);
        feed(&mut rt, Update::Stream("chief".into(), StreamMsg::Event(crate::fixture::diagram_report())));
        let report = rt.elements().into_iter().find(|e| e.key.as_deref() == Some("report")).expect("report").path;
        let card = rt.elements().into_iter().find(|e| e.role == "figure" && e.label.as_deref() == Some("Flowchart"));
        assert!(card.is_some_and(|card| card.path.starts_with(&report)), "the diagram draws in the report");
        assert!(texts(&rt).iter().any(|t| t == "CODEOWNERS"), "with its nodes");
    }

    #[test]
    fn a_pr_error_shows_muted_under_its_change() {
        let mut rt = runtime("lead-lint", false);
        feed(
            &mut rt,
            lint_with(json!([{"repo": "/src/tally", "worktree": "/wt/lint", "branch": "lint-rules", "files": [],
            "pr_error": "gh: not logged in"}])),
        );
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
        for (group, part) in [(SSE, "head"), (WTP, "head"), (SSE, "head"), (WTP, "revu"), (SSE, "revu"), (WTP, "head")] {
            let click = key(group, part);
            let click = click.as_str();
            rt.click(click);
            for dt in [0.0, 0.016, 0.034, 0.05, 0.1, 0.2, 0.4] {
                rt.frame(dt);
                assert_groups_hold_their_text(&rt, click);
            }
        }
        let mut rt = runtime("lead-lint", false);
        rt.frame(1.0);
        for _ in 0..2 {
            let click = key(LINT, "head");
            let click = click.as_str();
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
        rt.click(&key(WTP, "revu"));
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.selected_change(&lead(&rt)), 1, "Review in Revu selects its change");
        assert!(!rt.state.change_open(&lead(&rt), 1), "without opening it");
        rt.click(&key(SSE, "pr"));
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.selected_change(&lead(&rt)), 0, "so does the PR link");
        assert!(!rt.state.change_open(&lead(&rt), 0));
        let mut gone = lead(&rt);
        gone.changes.remove(0);
        assert_eq!(rt.state.selected_change(&gone), 0, "a change that left falls back to the first");
    }

    #[test]
    fn only_the_selected_change_shows_the_d_that_opens_it_in_revu() {
        let rt = runtime("lead-lint", false);
        assert!(rt.find(&key(LINT, "revu/d")).is_none(), "one change: D needs no marker");
        let mut rt = runtime("lead-sse", true);
        rt.click(&key(WTP, "revu"));
        rt.frame(1.0 / 60.0);
        rt.window_focus(false);
        rt.frame(1.0 / 60.0);
        assert!(rt.find(&key(WTP, "revu/d")).is_some(), "the clicked change is the one D opens");
        assert!(rt.find(&key(SSE, "revu/d")).is_none());
    }
}
