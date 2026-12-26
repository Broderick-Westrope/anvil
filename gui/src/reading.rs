//! What a lead's report names for Brodie to review: the files that exist and the GitHub PRs on
//! its last `Read:` line outside code, or with no such line, the PRs its report links. The card
//! shows them as chips; the line leaves the report only when it holds nothing but those, so
//! prose or a path that isn't there stays on the card.

use std::ops::Range;
use std::path::{Path, PathBuf};

use crate::api::{LeadChange, PullRequest};
use crate::model::ChangeLook;
use crate::paths;
use crate::review::{Checks, decision_word, look_word};

#[derive(Clone, Debug, Default, PartialEq)]
pub struct Reading {
    pub items: Vec<ReadItem>,
    /// The report had a `Read:` line naming something, found or not.
    pub named: bool,
    pub report: String,
}

#[derive(Clone, Debug, PartialEq)]
pub enum ReadItem {
    File(PathBuf),
    Pr(PrLink),
}

#[derive(Clone, Debug, PartialEq)]
pub struct PrLink {
    pub url: String,
    pub repo: String,
    pub number: i64,
}

const GITHUB: &str = "https://github.com/";

pub fn pr_links(text: &str) -> Vec<(Range<usize>, PrLink)> {
    let mut out = Vec::new();
    for (at, _) in text.match_indices(GITHUB) {
        let rest = &text[at + GITHUB.len()..];
        let mut parts = rest.splitn(4, '/');
        let (Some(owner), Some(name), Some("pull"), Some(tail)) = (parts.next(), parts.next(), parts.next(), parts.next()) else {
            continue;
        };
        let part_ok = |part: &str| !part.is_empty() && part.chars().all(|c| c.is_ascii_alphanumeric() || "-_.".contains(c));
        let digits = tail.bytes().take_while(u8::is_ascii_digit).count();
        let (true, true, Ok(number)) = (part_ok(owner), part_ok(name), tail[..digits].parse::<i64>()) else {
            continue;
        };
        let end = at + GITHUB.len() + owner.len() + name.len() + "//pull/".len() + digits;
        let repo = format!("{owner}/{name}");
        out.push((at..end, PrLink { url: format!("{GITHUB}{repo}/pull/{number}"), repo, number }));
    }
    out
}

pub fn pr_of<'a>(prs: &'a [PullRequest], link: &PrLink) -> Option<&'a PullRequest> {
    prs.iter().find(|pr| pr.url.trim_end_matches('/').eq_ignore_ascii_case(&link.url))
}

/// The PRs on `changes`, for [`pr_of`].
pub fn change_prs(changes: &[LeadChange]) -> Vec<PullRequest> {
    changes.iter().filter_map(|c| c.pr.clone()).collect()
}

/// A PR chip's state: the state word, then while it's open the review decision (unless it only
/// says a review is owed) and the checks.
pub fn pr_words(pr: &PullRequest) -> Vec<&'static str> {
    let look = ChangeLook::of_pr(pr);
    let mut words: Vec<&'static str> = look_word(look).into_iter().collect();
    if matches!(look, ChangeLook::Open | ChangeLook::Draft) {
        words.extend(decision_word(pr).filter(|_| pr.review_decision != "review_required"));
        words.extend(Checks::of_pr(pr).map(Checks::words));
    }
    words
}

impl Reading {
    pub fn of(report: &str, home: &Path) -> Reading {
        let lines: Vec<&str> = report.lines().collect();
        let in_code = paths::code_lines(report);
        let mut found = None;
        let mut linked: Vec<ReadItem> = Vec::new();
        for (at, line) in lines.iter().enumerate() {
            if in_code.get(at).copied().unwrap_or(false) {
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
                let item = ReadItem::Pr(link);
                if !linked.contains(&item) {
                    linked.push(item);
                }
            }
        }
        match found {
            Some((at, ReadItems { items, only_items: true })) => {
                let kept: Vec<&str> = lines.iter().enumerate().filter(|&(i, _)| i != at).map(|(_, line)| *line).collect();
                Reading { items, named: true, report: kept.join("\n").trim().to_string() }
            }
            Some((_, ReadItems { items, only_items: false })) => Reading { items, named: true, report: report.to_string() },
            None => Reading { items: linked, named: false, report: report.to_string() },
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
    for (at, part) in rest.split('`').enumerate() {
        let quoted = at % 2 == 1;
        let whole_pr = pr_links(part.trim()).into_iter().find(|(range, _)| range.len() == part.trim().len());
        if quoted && let Some((_, link)) = whole_pr {
            items.push(ReadItem::Pr(link));
            continue;
        }
        if quoted && let Some(path) = paths::existing(part.trim(), home) {
            items.push(ReadItem::File(path));
            continue;
        }
        if quoted {
            leftover.push_str(part);
            leftover.push(' ');
            continue;
        }
        let mut found: Vec<(Range<usize>, ReadItem)> =
            pr_links(part).into_iter().map(|(range, link)| (range, ReadItem::Pr(link))).collect();
        let mut masked = part.to_string();
        for (range, _) in &found {
            masked.replace_range(range.clone(), &" ".repeat(range.len()));
        }
        found.extend(paths::find_paths(&masked, home).into_iter().map(|(range, path)| (range, ReadItem::File(path))));
        found.sort_by_key(|(range, _)| range.start);
        let mut gap = 0;
        for (range, item) in found {
            leftover.push_str(&part[gap..range.start]);
            leftover.push(' ');
            items.push(item);
            gap = range.end;
        }
        leftover.push_str(&part[gap..]);
        leftover.push(' ');
    }
    let mut unique: Vec<ReadItem> = Vec::new();
    for item in items {
        if !unique.contains(&item) {
            unique.push(item);
        }
    }
    let separator = |c: char| c.is_whitespace() || ",;.()[]*_<>".contains(c);
    let only_items = leftover.split(separator).all(|word| word.is_empty() || word == "and" || word == "&");
    ReadItems { items: unique, only_items }
}

#[cfg(test)]
mod tests {
    use serde_json::{Value, json};

    use super::*;

    fn named(read: &Reading) -> Vec<String> {
        read.items
            .iter()
            .map(|item| match item {
                ReadItem::File(path) => path.display().to_string(),
                ReadItem::Pr(link) => link.url.clone(),
            })
            .collect()
    }

    fn home_with(files: &[&str]) -> tempfile::TempDir {
        let home = tempfile::tempdir().unwrap();
        for file in files {
            let path = home.path().join(file);
            std::fs::create_dir_all(path.parent().unwrap()).unwrap();
            std::fs::write(path, "x").unwrap();
        }
        home
    }

    #[test]
    fn the_read_line_names_documents_and_leaves_the_report_when_it_holds_only_them() {
        let home = home_with(&["days/2026-12-21.md", "plans/design.md", "mock.html", "Application Support/wt/plan.md"]);
        let root = home.path().display().to_string();
        let report = format!("Built it.\n\nRecorded: tooling/notes.md, commit abc\nRead: `{root}/days/2026-12-21.md`, ~/plans/design.md.");
        let read = Reading::of(&report, home.path());
        assert_eq!(named(&read), [format!("{root}/days/2026-12-21.md"), format!("{root}/plans/design.md")]);
        assert_eq!(read.report, "Built it.\n\nRecorded: tooling/notes.md, commit abc");

        for kept in [format!("Read: [mock]({root}/mock.html)"), "Read: ~/plans/design.md (sections 3 and 4 only)".to_string()] {
            let read = Reading::of(&kept, home.path());
            assert_eq!(read.items.len(), 1, "{kept}");
            assert_eq!(read.report, kept, "words beside the paths keep the line");
        }

        let spaced =
            Reading::of(&format!("Done.\n**Read:** {root}/Application Support/wt/plan.md and ~/plans/design.md\n\nThanks"), home.path());
        assert_eq!(named(&spaced), [format!("{root}/Application Support/wt/plan.md"), format!("{root}/plans/design.md")]);
        assert_eq!(spaced.report, "Done.\n\nThanks");

        let twice = Reading::of(&format!("Read: ~/plans/design.md, {root}/plans/design.md"), home.path());
        assert_eq!(twice.items.len(), 1, "one file written two ways is one chip");
    }

    #[test]
    fn a_read_line_names_prs_beside_documents() {
        let home = home_with(&["plan.md"]);
        let doc = home.path().join("plan.md");
        let report = format!("Done.\nRead: https://github.com/o/r/pull/12, `{}` and <https://github.com/o/r/pull/13>.", doc.display());
        let read = Reading::of(&report, home.path());
        assert_eq!(
            named(&read),
            ["https://github.com/o/r/pull/12".to_string(), doc.display().to_string(), "https://github.com/o/r/pull/13".into()]
        );
        assert_eq!(read.report, "Done.");
        let prose = "Read: `check https://github.com/o/r/pull/7 after deploy`";
        let kept = Reading::of(prose, home.path());
        assert!(kept.items.is_empty() && kept.report == prose, "a code span with words around a link isn't a chip");
    }

    #[test]
    fn without_a_read_line_the_reports_pr_links_stand_in() {
        let home = tempfile::tempdir().unwrap();
        let report =
            "Opened https://github.com/o/r/pull/7 and [the stack](https://github.com/o/r/pull/8/files); see https://github.com/o/r/pull/7.";
        let read = Reading::of(report, home.path());
        assert_eq!(named(&read), ["https://github.com/o/r/pull/7", "https://github.com/o/r/pull/8"]);
        assert_eq!(read.report, report, "the report stays as written");
        assert!(!read.named);
        assert!(Reading::of("See https://github.com/o/r/issues/7", home.path()).items.is_empty());
        assert!(pr_links("https://github.com/ and then /x/pull/1").is_empty(), "owner and repo must be names");
    }

    #[test]
    fn code_is_never_a_read_line() {
        let home = tempfile::tempdir().unwrap();
        for report in [
            "Like so:\n\n    Read: /x/y.md\n",
            "````\n```\nRead: https://github.com/o/r/pull/1\n```\n````",
            "~~~\nRead: https://github.com/o/r/pull/1\n~~~",
        ] {
            let read = Reading::of(report, home.path());
            assert!(read.items.is_empty() && read.report == report, "{report:?}");
        }
        let continued = Reading::of("- Built it\n    Read: https://github.com/o/r/pull/3", home.path());
        assert_eq!(continued.items.len(), 1, "a list item's continuation is prose");
    }

    #[test]
    fn a_pr_chip_reads_its_state_review_and_checks() {
        let pr = |v: Value| serde_json::from_value::<PullRequest>(v).unwrap();
        assert_eq!(
            pr_words(&pr(json!({"state": "open", "review_decision": "approved", "checks": "success"}))),
            ["Open", "approved", "checks passing"]
        );
        assert_eq!(pr_words(&pr(json!({"state": "open", "draft": true, "checks": "pending"}))), ["Draft", "checks running"]);
        assert_eq!(pr_words(&pr(json!({"state": "open", "review_decision": "changes_requested"}))), ["Open", "changes requested"]);
        assert_eq!(
            pr_words(&pr(json!({"state": "open", "review_decision": "review_required", "checks": "success"}))),
            ["Open", "checks passing"],
            "the card is where Brodie reviews, so it doesn't say a review is owed"
        );
        assert_eq!(pr_words(&pr(json!({"state": "merged", "review_decision": "approved", "checks": "success"}))), ["Merged"]);
        let changes: Vec<LeadChange> =
            serde_json::from_value(json!([{"pr": {"number": 12, "url": "https://github.com/O/R/pull/12", "state": "open"}}])).unwrap();
        let link = |n: i64| PrLink { url: format!("https://github.com/o/r/pull/{n}"), repo: "o/r".into(), number: n };
        let prs = change_prs(&changes);
        assert_eq!(pr_of(&prs, &link(12)).map(|p| p.number), Some(12), "owner and repo match in any case");
        assert!(pr_of(&prs, &link(13)).is_none());
    }

    #[test]
    fn a_missing_document_gets_no_chip_and_keeps_the_line_in_the_report() {
        let home = home_with(&["plan.md"]);
        let doc = home.path().join("plan.md");
        for report in
            [format!("Done.\nRead: /nowhere/plan.md, {}", doc.display()), format!("Done.\nRead: `/nowhere/a b.md`, `{}`", doc.display())]
        {
            let read = Reading::of(&report, home.path());
            assert_eq!(read.items, [ReadItem::File(doc.clone())], "{report}");
            assert_eq!(read.report, report);
        }
        let only_missing = Reading::of("Done.\nRead: ~/gone.md", home.path());
        assert!(only_missing.items.is_empty() && only_missing.named, "something was named, so it's still to review");
    }

    #[test]
    fn bold_that_stops_before_the_colon_still_counts() {
        let home = home_with(&["c.md"]);
        let doc = home.path().join("c.md");
        let read = Reading::of(&format!("**Read**: {}", doc.display()), home.path());
        assert_eq!(read.items, [ReadItem::File(doc)]);
    }

    #[test]
    fn no_read_line_or_nothing_to_read_leaves_the_report_alone() {
        let home = tempfile::tempdir().unwrap();
        for report in ["Done.\nRecorded: nothing new", "Done.\nRead: none", "Done.\nRead: the notes in tooling", "Ready: yes"] {
            let read = Reading::of(report, home.path());
            assert!(read.items.is_empty(), "{report:?}: {:?}", read.items);
            assert_eq!(read.report, report);
        }
    }
}
