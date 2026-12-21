//! A done lead's review card, after the mock's `viewDone`: how each change reads (its PR state
//! as a word, its checks, its meta line, the lead's totals), which change is selected and which
//! are open, and the two ways out of the GUI, the PR in the browser (`o`) and the worktree in
//! Revu (`D`).

use std::collections::BTreeMap;
use std::path::{Path, PathBuf};

use rune::Tx;

use crate::api::{Lead, LeadChange};
use crate::app::State;
use crate::model::ChangeLook;
use crate::paths;

/// Which of a lead's changes is selected and which Brodie opened or shut, by `change_id`, so a
/// change keeps its place when the server reorders them.
#[derive(Clone, Debug, Default, PartialEq)]
pub struct Review {
    pub selected: Option<String>,
    pub open: BTreeMap<String, bool>,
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
    match ChangeLook::of_change(change) {
        ChangeLook::Open => "Open",
        ChangeLook::Draft => "Draft",
        ChangeLook::Merged => "Merged",
        ChangeLook::Closed => "Closed",
        _ if pushed(change) => "Pushed, no PR",
        _ => "Local only",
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
        if !change.base.is_empty() {
            place.push_str(" against ");
            code.push((place.len(), place.len() + change.base.len()));
            place.push_str(&change.base);
        }
    }
    Meta {
        place,
        code,
        commits: change.ahead.filter(|n| *n > 0).map(|n| format!("{n} commit{}", if n == 1 { "" } else { "s" })),
        unpushed: change.unpushed.filter(|n| *n > 0),
        uncommitted: (change.uncommitted > 0).then(|| format!("{} uncommitted", change.uncommitted)),
        default_branch: change.on_default_branch,
    }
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
    pub(crate) fn done_lead(&self) -> Option<&Lead> {
        self.selected_lead().filter(|lead| lead.display_state == "done" && !lead.changes.is_empty())
    }

    /// The index of `lead`'s selected change: the one Brodie last clicked, else the first.
    pub fn selected_change(&self, lead: &Lead) -> usize {
        self.reviews.get(&lead.session_id).and_then(|review| review.selected.as_deref()).and_then(|id| position(lead, id)).unwrap_or(0)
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

    /// Forgets the review state of leads the model no longer holds.
    pub fn prune_reviews(&mut self) {
        let model = &self.model;
        self.reviews.retain(|lead, _| model.lead(lead).is_some());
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
        if self.actions.launch(&change.worktree, &revu_url(&change.worktree)) {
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

/// What a lead's report names for Brodie to review: the files that exist and the GitHub PRs on
/// its last `Read:` line outside code fences, or with no such line, the PRs its report links. The
/// line leaves the report only when it holds nothing but those, so prose or a path that isn't
/// there stays on the card.
#[derive(Clone, Debug, Default, PartialEq)]
pub struct Reading {
    pub items: Vec<ReadItem>,
    pub report: String,
}

#[derive(Clone, Debug, PartialEq)]
pub enum ReadItem {
    File { written: String, path: PathBuf },
    Pr(PrLink),
}

#[derive(Clone, Debug, PartialEq)]
pub struct PrLink {
    pub url: String,
    pub repo: String,
    pub number: i64,
}

const GITHUB: &str = "https://github.com/";

/// The GitHub PR links in `text`, where each sits and what it names.
pub fn pr_links(text: &str) -> Vec<(std::ops::Range<usize>, PrLink)> {
    let mut out = Vec::new();
    for (at, _) in text.match_indices(GITHUB) {
        let rest = &text[at + GITHUB.len()..];
        let mut parts = rest.splitn(4, '/');
        let (Some(owner), Some(name), Some("pull"), Some(tail)) = (parts.next(), parts.next(), parts.next(), parts.next()) else {
            continue;
        };
        let digits = tail.bytes().take_while(u8::is_ascii_digit).count();
        let Ok(number) = tail[..digits].parse::<i64>() else { continue };
        let end = at + GITHUB.len() + owner.len() + name.len() + "//pull/".len() + digits;
        let repo = format!("{owner}/{name}");
        out.push((at..end, PrLink { url: format!("{GITHUB}{repo}/pull/{number}"), repo, number }));
    }
    out
}

/// The PR among a lead's changes that `link` names, for its state and checks.
pub fn pr_of<'a>(changes: &'a [LeadChange], link: &PrLink) -> Option<&'a crate::api::PullRequest> {
    changes.iter().filter_map(|c| c.pr.as_ref()).find(|pr| pr.url.trim_end_matches('/') == link.url)
}

/// A PR's state as the chip reads it: its state word, then the review and the checks while open.
pub fn pr_words(pr: &crate::api::PullRequest) -> Vec<&'static str> {
    let state = match (pr.state.as_str(), pr.draft) {
        ("merged", _) => "Merged",
        ("closed", _) => "Closed",
        (_, true) => "Draft",
        _ => "Open",
    };
    let mut words = vec![state];
    if state == "Open" || state == "Draft" {
        words.extend(match pr.review.as_str() {
            "approved" => Some("approved"),
            "changes_requested" => Some("changes requested"),
            _ => None,
        });
        words.extend(match pr.checks.as_str() {
            "success" => Some("checks passing"),
            "failure" => Some("checks failing"),
            "pending" => Some("checks running"),
            _ => None,
        });
    }
    words
}

impl Reading {
    pub fn of(report: &str, home: &Path) -> Reading {
        let lines: Vec<&str> = report.lines().collect();
        let mut fence: Option<&str> = None;
        let mut found = None;
        let mut linked: Vec<ReadItem> = Vec::new();
        for (at, line) in lines.iter().enumerate() {
            if let Some(marker) = paths::fence_marker(line) {
                fence = match fence {
                    None => Some(marker),
                    Some(open) if open == marker => None,
                    open => open,
                };
                continue;
            }
            if fence.is_some() || line.starts_with("    ") || line.starts_with('\t') {
                continue;
            }
            if let Some(rest) = after_read_label(line) {
                let items = read_items(rest, home);
                if !items.items.is_empty() || !items.only_items {
                    found = Some((at, items));
                }
                continue;
            }
            for (_, link) in pr_links(line) {
                if !linked.iter().any(|item| *item == ReadItem::Pr(link.clone())) {
                    linked.push(ReadItem::Pr(link));
                }
            }
        }
        match found {
            Some((at, ReadItems { items, only_items: true })) => {
                let kept: Vec<&str> = lines.iter().enumerate().filter(|&(i, _)| i != at).map(|(_, line)| *line).collect();
                Reading { items, report: kept.join("\n").trim().to_string() }
            }
            Some((_, ReadItems { items, only_items: false })) => Reading { items, report: report.to_string() },
            None => Reading { items: linked, report: report.to_string() },
        }
    }
}

fn after_read_label(line: &str) -> Option<&str> {
    let line = line.trim().trim_start_matches(['-', '*', '_', ' ']);
    let rest = line.strip_prefix("Read")?.trim_start_matches(['*', '_']).strip_prefix(':')?;
    Some(rest.trim_start_matches(['*', '_']).trim())
}

struct ReadItems {
    items: Vec<ReadItem>,
    only_items: bool,
}

fn read_items(rest: &str, home: &Path) -> ReadItems {
    let mut items: Vec<ReadItem> = Vec::new();
    let mut leftover = String::new();
    let mut add = |item: ReadItem| {
        if !items.contains(&item) {
            items.push(item);
        }
    };
    for (at, part) in rest.split('`').enumerate() {
        if at % 2 == 1 {
            let written = part.trim();
            if let Some((_, link)) = pr_links(written).into_iter().next() {
                add(ReadItem::Pr(link));
            } else if let Some(path) = paths::existing(written, home) {
                add(ReadItem::File { written: written.to_string(), path });
            } else {
                leftover.push_str(written);
            }
            continue;
        }
        let mut found: Vec<(std::ops::Range<usize>, ReadItem)> =
            pr_links(part).into_iter().map(|(r, link)| (r, ReadItem::Pr(link))).collect();
        let mut masked = part.to_string();
        for (range, _) in &found {
            masked.replace_range(range.clone(), &" ".repeat(range.len()));
        }
        for (range, path) in paths::find_paths(&masked, home) {
            found.push((range.clone(), ReadItem::File { written: part[range].to_string(), path }));
        }
        found.sort_by_key(|(range, _)| range.start);
        let mut gap = 0;
        for (range, item) in found {
            leftover.push_str(&part[gap..range.start]);
            leftover.push(' ');
            add(item);
            gap = range.end;
        }
        leftover.push_str(&part[gap..]);
        leftover.push(' ');
    }
    let separator = |c: char| c.is_whitespace() || ",;.()[]*_<>".contains(c);
    let only_items = leftover.split(separator).all(|word| word.is_empty() || word == "and" || word == "&");
    ReadItems { items, only_items }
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

    fn written(read: &Reading) -> Vec<&str> {
        read.items
            .iter()
            .map(|item| match item {
                ReadItem::File { written, .. } => written.as_str(),
                ReadItem::Pr(link) => link.url.as_str(),
            })
            .collect()
    }

    #[test]
    fn the_read_line_names_documents_and_leaves_the_report_when_all_are_there() {
        let home = tempfile::tempdir().unwrap();
        let root = home.path().display().to_string();
        for doc in ["days/2026-12-21.md", "plans/design.md", "mock.html", "Application Support/wt/plan.md"] {
            let path = home.path().join(doc);
            std::fs::create_dir_all(path.parent().unwrap()).unwrap();
            std::fs::write(path, "x").unwrap();
        }
        let report = format!("Built it.\n\nRecorded: tooling/notes.md, commit abc\nRead: `{root}/days/2026-12-21.md`, ~/plans/design.md.");
        let read = Reading::of(&report, home.path());
        assert_eq!(written(&read), [format!("{root}/days/2026-12-21.md"), "~/plans/design.md".into()]);
        assert_eq!(read.report, "Built it.\n\nRecorded: tooling/notes.md, commit abc");

        for kept in [format!("Read: [mock]({root}/mock.html)"), "Read: ~/plans/design.md (sections 3 and 4 only)".to_string()] {
            let read = Reading::of(&kept, home.path());
            assert_eq!(read.items.len(), 1, "{kept}");
            assert_eq!(read.report, kept, "words beside the paths keep the line");
        }

        let spaced =
            Reading::of(&format!("Done.\n**Read:** {root}/Application Support/wt/plan.md and ~/plans/design.md\n\nThanks"), home.path());
        assert_eq!(
            written(&spaced),
            [format!("{root}/Application Support/wt/plan.md"), "~/plans/design.md".into()],
            "an unquoted path keeps its spaces"
        );
        assert_eq!(spaced.report, "Done.\n\nThanks");
    }

    #[test]
    fn a_read_line_names_prs_beside_documents() {
        let home = tempfile::tempdir().unwrap();
        let doc = home.path().join("plan.md");
        std::fs::write(&doc, "x").unwrap();
        let report = format!("Done.\nRead: https://github.com/o/r/pull/12, `{}` and <https://github.com/o/r/pull/13>.", doc.display());
        let read = Reading::of(&report, home.path());
        assert_eq!(written(&read), ["https://github.com/o/r/pull/12", &doc.display().to_string(), "https://github.com/o/r/pull/13"]);
        assert_eq!(read.report, "Done.");
    }

    #[test]
    fn without_a_read_line_the_reports_pr_links_stand_in() {
        let home = tempfile::tempdir().unwrap();
        let report =
            "Opened https://github.com/o/r/pull/7 and [the stack](https://github.com/o/r/pull/8/files); see https://github.com/o/r/pull/7.";
        let read = Reading::of(report, home.path());
        assert_eq!(written(&read), ["https://github.com/o/r/pull/7", "https://github.com/o/r/pull/8"]);
        assert_eq!(read.report, report, "the report stays as written");
        assert!(Reading::of("See https://github.com/o/r/issues/7", home.path()).items.is_empty());
        let indented = Reading::of("Like so:\n\n    Read: /x/y.md\n", home.path());
        assert!(indented.items.is_empty() && indented.report.contains("Read:"), "an indented code line isn't a Read: line");
    }

    #[test]
    fn a_pr_chip_reads_its_state_review_and_checks() {
        let pr = |v: Value| serde_json::from_value::<crate::api::PullRequest>(v).unwrap();
        assert_eq!(
            pr_words(&pr(json!({"state": "open", "review": "approved", "checks": "success"}))),
            ["Open", "approved", "checks passing"]
        );
        assert_eq!(pr_words(&pr(json!({"state": "open", "draft": true, "checks": "pending"}))), ["Draft", "checks running"]);
        assert_eq!(pr_words(&pr(json!({"state": "merged", "review": "approved", "checks": "success"}))), ["Merged"]);
        let changes = [change(json!({"pr": {"number": 12, "url": "https://github.com/o/r/pull/12", "state": "open"}}))];
        let link = |n: i64| PrLink { url: format!("https://github.com/o/r/pull/{n}"), repo: "o/r".into(), number: n };
        assert_eq!(pr_of(&changes, &link(12)).map(|p| p.number), Some(12));
        assert!(pr_of(&changes, &link(13)).is_none());
    }

    #[test]
    fn a_missing_document_gets_no_chip_and_keeps_the_line_in_the_report() {
        let home = tempfile::tempdir().unwrap();
        let doc = home.path().join("plan.md");
        std::fs::write(&doc, "x").unwrap();
        for report in
            [format!("Done.\nRead: /nowhere/plan.md, {}", doc.display()), format!("Done.\nRead: `/nowhere/a b.md`, `{}`", doc.display())]
        {
            let read = Reading::of(&report, home.path());
            assert_eq!(read.items, [ReadItem::File { written: doc.display().to_string(), path: doc.clone() }], "{report}");
            assert_eq!(read.report, report);
        }
        let none = Reading::of("Done.\nRead: ~/gone.md\nRead: none", home.path());
        assert!(none.items.is_empty());
        assert_eq!(none.report, "Done.\nRead: ~/gone.md\nRead: none", "a later line with no path doesn't count");
    }

    #[test]
    fn bold_that_stops_before_the_colon_still_counts() {
        let home = tempfile::tempdir().unwrap();
        let doc = home.path().join("c.md");
        std::fs::write(&doc, "x").unwrap();
        let read = Reading::of(&format!("**Read**: {}", doc.display()), home.path());
        assert_eq!(written(&read), [doc.display().to_string()]);
    }

    #[test]
    fn no_read_line_or_nothing_to_read_leaves_the_report_alone() {
        let home = tempfile::tempdir().unwrap();
        for report in [
            "Done.\nRecorded: nothing new",
            "Done.\nRead: none",
            "Done.\nRead: the notes in tooling",
            "Ready: yes",
            "Like this:\n```\nRead: /x/y.md\n```",
            "~~~\nRead: /x/y.md\n~~~",
        ] {
            let read = Reading::of(report, home.path());
            assert!(read.items.is_empty(), "{report:?}: {:?}", read.items);
            assert_eq!(read.report, report);
        }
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
        let short = meta(&change(json!({"repo": "/src/wtp", "branch": "main", "ahead": 1, "on_default_branch": true})));
        assert_eq!(short.text(), "wtp · main · 1 commit · default branch");
        assert_eq!(short.code.len(), 1);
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
        assert_eq!(
            revu_url("/Users/b/Library/Application Support/wt/feat x"),
            format!("{focus}%2FUsers%2Fb%2FLibrary%2FApplication%20Support%2Fwt%2Ffeat%20x")
        );
        assert_eq!(revu_url("/a&b#c%d?e=f"), format!("{focus}%2Fa%26b%23c%25d%3Fe%3Df"));
        assert_eq!(revu_url("/wt/café"), format!("{focus}%2Fwt%2Fcaf%C3%A9"));
        assert_eq!(revu_url("-x/y"), format!("{focus}-x%2Fy"));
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
        assert_eq!(rt.state.actions.launched(), ["vscode://broderick-westrope.revu/focus?path=%2FUsers%2Fbrodie%2Fwt%2Ftally-lint"]);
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
            "pr": {"number": 412, "url": "https://github.com/example/tally/pull/412", "state": "open", "checks": "success", "review": "approved"}}]);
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
        assert!(rt.find(&key(SSE, "files")).is_none() && rt.find(&key(WTP, "files")).is_none(), "several start shut");
        typed(&mut rt, "o");
        assert_eq!(rt.take_url_requests(), ["https://github.com/Broderick-Westrope/anvil/pull/231"], "the first is selected");

        rt.click(&key(WTP, "head"));
        rt.frame(1.0 / 60.0);
        assert!(rt.find(&key(WTP, "files")).is_some() && rt.find(&key(SSE, "files")).is_none());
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
