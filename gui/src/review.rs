//! A done lead's review card, after the mock's `viewDone`: how each change reads (its PR state
//! as a word, its checks, its meta line, the lead's totals), which change is selected and which
//! are open, and the two ways out of the GUI, the PR in the browser (`o`) and the worktree in
//! Revu (`D`).

use std::collections::BTreeMap;

use rune::Tx;

use crate::api::{Lead, LeadChange};
use crate::app::State;
use crate::model::ChangeLook;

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

/// The documents a lead's report names for Brodie to read, from its last `Read:` line outside
/// code fences. The card shows them as chips, so the line leaves the report when every one is
/// there; otherwise the line stays, so what the lead wrote is still on the card. A report with
/// no line, or a line naming no absolute or `~/` path, keeps its text as written.
#[derive(Clone, Debug, Default, PartialEq)]
pub struct Reading {
    pub docs: Vec<Doc>,
    pub report: String,
}

/// A path as the lead wrote it, and the file it names when that exists.
#[derive(Clone, Debug, PartialEq)]
pub struct Doc {
    pub written: String,
    pub path: Option<std::path::PathBuf>,
}

impl Reading {
    pub fn of(report: &str, home: &std::path::Path) -> Reading {
        let lines: Vec<&str> = report.lines().collect();
        let mut fenced = false;
        let mut found = None;
        for (at, line) in lines.iter().enumerate() {
            if line.trim_start().starts_with("```") {
                fenced = !fenced;
            } else if !fenced && let Some(rest) = read_line(line) {
                let docs = read_docs(rest, home);
                if !docs.is_empty() {
                    found = Some((at, docs));
                }
            }
        }
        let Some((at, docs)) = found else {
            return Reading { docs: Vec::new(), report: report.to_string() };
        };
        if docs.iter().any(|d| d.path.is_none()) {
            return Reading { docs, report: report.to_string() };
        }
        let kept: Vec<&str> = lines.iter().enumerate().filter(|&(i, _)| i != at).map(|(_, line)| *line).collect();
        Reading { docs, report: kept.join("\n").trim().to_string() }
    }
}

/// What follows `Read:` on a line, allowing a list dash and bold or italic around the word.
fn read_line(line: &str) -> Option<&str> {
    let line = line.trim().trim_start_matches(['-', '*', '_', ' ']);
    let rest = line.strip_prefix("Read")?.trim_start_matches(['*', '_']).strip_prefix(':')?;
    Some(rest.trim_start_matches(['*', '_']).trim())
}

/// The paths on a `Read:` line: backticked ones whole, and in the rest the paths that exist
/// (spaces and all, as `links::find_paths` reads them) plus any other path-shaped word, which
/// can only be missing.
fn read_docs(rest: &str, home: &std::path::Path) -> Vec<Doc> {
    let path_shaped = |p: &str| p.starts_with('/') || p.starts_with("~/");
    let mut written: Vec<String> = Vec::new();
    for (at, part) in rest.split('`').enumerate() {
        if at % 2 == 1 {
            written.push(part.trim().to_string());
            continue;
        }
        let mut gap = 0;
        for (range, _) in crate::links::find_paths(part, home) {
            written.extend(words(&part[gap..range.start]));
            written.push(part[range.clone()].to_string());
            gap = range.end;
        }
        written.extend(words(&part[gap..]));
    }
    let mut out: Vec<Doc> = Vec::new();
    for piece in written {
        let piece = piece.trim_end_matches(['.', ':', '!', '?']);
        if path_shaped(piece) && !out.iter().any(|d| d.written == piece) {
            out.push(Doc { written: piece.to_string(), path: crate::links::existing(piece, home) });
        }
    }
    out
}

/// Path-shaped text that isn't there, one per item of a list (split at a comma, semicolon or
/// " and "): from a `/` or `~/` that starts a word, running on over following words that hold a
/// `/` (`Application Support/wt/plan.md`), so a missing path keeps its spaces but not the prose
/// after it.
fn words(text: &str) -> Vec<String> {
    let mut out = Vec::new();
    for item in text.split([',', ';']).flat_map(|item| item.split(" and ")) {
        let start = item.char_indices().find(|&(at, c)| {
            let begins = c == '/' || item[at..].starts_with("~/");
            begins && item[..at].chars().next_back().is_none_or(|b| b.is_whitespace() || "([".contains(b))
        });
        if let Some((at, _)) = start {
            let mut parts = item[at..].split(' ');
            let mut path = parts.next().unwrap_or_default().to_string();
            for part in parts.take_while(|part| part.contains('/')) {
                path = format!("{path} {part}");
            }
            out.push(path.trim_end_matches([')', ']']).to_string());
        }
    }
    out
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
        read.docs.iter().map(|d| d.written.as_str()).collect()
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
        let report = format!(
            "Built it.\n\nRecorded: tooling/notes.md, commit abc\nRead: `{root}/days/2026-12-21.md`, ~/plans/design.md, [mock]({root}/mock.html)."
        );
        let read = Reading::of(&report, home.path());
        assert_eq!(written(&read), [format!("{root}/days/2026-12-21.md"), "~/plans/design.md".into(), format!("{root}/mock.html")]);
        assert!(read.docs.iter().all(|d| d.path.is_some()));
        assert_eq!(read.report, "Built it.\n\nRecorded: tooling/notes.md, commit abc");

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
    fn a_missing_document_keeps_the_line_in_the_report() {
        let home = tempfile::tempdir().unwrap();
        let report = "Done.\nRead: /nowhere/plan.md";
        let read = Reading::of(report, home.path());
        assert_eq!(read.docs, [Doc { written: "/nowhere/plan.md".into(), path: None }]);
        assert_eq!(read.report, report);
    }

    #[test]
    fn a_missing_unquoted_path_keeps_its_spaces() {
        let home = tempfile::tempdir().unwrap();
        let read = Reading::of(
            "Read: ~/Library/Application Support/wt/plan.md, the [mock](/gone/mock.html) and /gone/b.md for the design.",
            home.path(),
        );
        assert_eq!(written(&read), ["~/Library/Application Support/wt/plan.md", "/gone/mock.html", "/gone/b.md"]);
        let bold = Reading::of("**Read**: /gone/c.md", home.path());
        assert_eq!(written(&bold), ["/gone/c.md"], "bold that stops before the colon");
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
        ] {
            let read = Reading::of(report, home.path());
            assert!(read.docs.is_empty(), "{report:?}: {:?}", read.docs);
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
        assert!(all.iter().any(|t| t == "design.md") && all.iter().any(|t| t == "plan.md"), "{all:?}");
        assert!(all.iter().any(|t| t == "Not found in /nowhere"), "a missing document says so: {all:?}");
        assert!(all.iter().any(|t| t.contains("Read:")), "with a document missing, the line stays in the report: {all:?}");
        assert!(all.iter().any(|t| t.contains("Recorded:")));
        rt.click("read-0");
        assert_eq!(rt.state.actions.launched(), [format!("/usr/bin/open -- {}", std::fs::canonicalize(&doc).unwrap().display())]);
        rt.click("read-1");
        assert_eq!(notice(&rt).as_deref(), Some("/nowhere/plan.md isn't there"));
        assert_eq!(rt.state.actions.launched().len(), 1);
    }

    #[test]
    fn a_report_without_a_read_line_shows_no_chips() {
        let rt = runtime("lead-lint", false);
        assert!(rt.find("read").is_none() && rt.find("read-0").is_none());
        assert!(rt.find("report").is_some());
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
