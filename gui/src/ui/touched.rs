//! A closed lead's Touched section: what it touched across every run, from `lead.artifacts`
//! (`crate::touched`), under its report on the closed sheet.

use rune::{El, Tx, col, memo, row, text};

use super::fit::clipped;
use super::review::{commit_list, folder, read_chips};
use crate::api::{DisplayState, Lead, PullRequest, TouchedFile};
use crate::app::State;
use crate::copy::{self, CopyItem};
use crate::model::ChangeLook;
use crate::paths;
use crate::reading::{self, ReadItem, Reading};
use crate::theme::{Palette, mono, sans};

/// What a closed lead touched across every run, from `lead.artifacts`: the PRs (`touched::prs`) the
/// report's chips don't already show, the merged and closed ones behind a count only when open
/// ones show too, then its own commits, then the files, under a quiet line
/// when the reply is partial. Before the first reply a quiet line says it's reading or that the
/// read failed, with none before the first read; empty when a whole reply holds nothing to show.
/// Memoised like `reported`, whose chips it reads.
pub(super) fn touched(s: &State, lead: &Lead, p: &Palette) -> Option<El> {
    let (artifacts, failed) = (s.artifacts(lead), s.artifacts_failed(lead));
    if artifacts.is_none() && !failed && !s.artifacts_reading(lead) {
        return None;
    }
    let (open, closed_open) = (s.touched_files_open(lead), s.touched_closed_open(lead));
    let key = format!("touched-{}", lead.session_id);
    let on_card: Vec<String> = lead.changes.iter().filter_map(|change| change.pr.as_ref().map(|pr| pr.url.clone())).collect();
    let deps = (
        lead.result.clone(),
        s.linking().version,
        s.artifacts_replies(lead),
        open,
        closed_open,
        failed,
        lead.display_state.as_str(),
        on_card,
    );
    Some(memo(key.clone(), deps, || {
        let head = super::sheet::section("Touched", p).key("touched-head");
        let note = |words: &str| text(words.to_string()).key("touched-note").font(sans(13.0, 400.0)).color(p.ink3).pb(4.0);
        let Some(artifacts) = artifacts else {
            let words = if failed { crate::touched::UNREAD } else { crate::touched::READING };
            return col().key(key).w_full().child(head).child(note(words));
        };
        let home = &s.linking().home_dir;
        let reading = Reading::of(lead.result.trim(), home);
        let on_card = reading::change_prs(&lead.changes);
        let in_report = |pr: &PullRequest| {
            let url = pr.url.trim_end_matches('/');
            reading.items.iter().any(|item| matches!(item, ReadItem::Pr(link) if link.url.eq_ignore_ascii_case(url)))
                || on_card.iter().any(|shown| shown.url.trim_end_matches('/').eq_ignore_ascii_case(url))
        };
        let prs = crate::touched::prs(artifacts);
        let (mut shut, mut live): (Vec<&PullRequest>, Vec<&PullRequest>) = prs
            .iter()
            .filter(|pr| !in_report(pr) && !reading::pr_links(&pr.url).is_empty())
            .partition(|pr| matches!(ChangeLook::of_pr(pr), ChangeLook::Merged | ChangeLook::Closed));
        if live.is_empty() {
            live = std::mem::take(&mut shut);
        }
        let shown = live.iter().chain(if closed_open { shut.as_slice() } else { &[] });
        let items: Vec<ReadItem> =
            shown.filter_map(|pr| reading::pr_links(&pr.url).into_iter().next().map(|(_, link)| ReadItem::Pr(link))).collect();
        let mut parts = Vec::new();
        if artifacts.partial {
            parts.push(note(crate::touched::PARTIAL));
        }
        if !items.is_empty() {
            parts.push(read_chips("touched-pr", &items, &prs, true, home, p));
        }
        if !shut.is_empty() {
            let words = if closed_open { "Hide closed".to_string() } else { format!("+{} closed", shut.len()) };
            parts.push(toggle("touched-closed", words, if closed_open { "Hide closed PRs" } else { "Show closed PRs" }, p, |s| {
                s.toggle_touched_closed()
            }));
        }
        let reviewed = lead.display_state == DisplayState::Done;
        for (index, change) in artifacts.changes.iter().filter(|change| !reviewed && !change.commits.is_empty()).enumerate() {
            parts.push(commit_list(change, &format!("touched-change-{index}"), 0.0, p));
        }
        if !artifacts.files.is_empty() {
            parts.push(touched_files(&artifacts.files, open, home, p));
        }
        if !reviewed && !artifacts.recorded.is_empty() {
            parts.push(
                text(crate::review::recorded_words(&artifacts.recorded))
                    .key("touched-recorded")
                    .font(sans(13.0, 400.0))
                    .color(p.ink3)
                    .truncate()
                    .mt(8.0),
            );
        }
        if parts.is_empty() {
            return col().key(key);
        }
        col().key(key).w_full().child(head).children(parts)
    }))
}

/// The files the lead wrote or edited, newest first, each its name then its folder, muted and
/// clipped, as the report's chips show a document, and opening by the `paths` rules: the first
/// `touched::FILES_SHOWN`, then "+N more" for the rest. A file that isn't there any more, as when
/// its worktree was removed, stays listed, muted, and doesn't open; nor does one the rules refuse.
fn touched_files(files: &[TouchedFile], open: bool, home: &std::path::Path, p: &Palette) -> El {
    let shown = if open { files.len() } else { files.len().min(crate::touched::FILES_SHOWN) };
    let mut list = col().key("touched-files").w_full().mt(8.0);
    for (at, file) in files.iter().take(shown).enumerate() {
        let key = format!("touched-file-{at}");
        let path = std::path::PathBuf::from(&file.path);
        let opens = paths::existing(&file.path, home);
        let gone = opens.is_none() && !path.exists();
        let name = text(paths::file_name(&path)).key(format!("{key}/name")).font(mono(12.5).lh(18.75)).truncate();
        let mut line = row()
            .key(key.clone())
            .w_full()
            .py(3.0)
            .gap(16.0)
            .items_center()
            .child(
                row()
                    .key(format!("{key}/where"))
                    .grow(1.0)
                    .min_w(0.0)
                    .gap(8.0)
                    .items_baseline()
                    .child(match (&opens, gone) {
                        (Some(_), _) => name.color(p.ink2).group_color(p.ink),
                        (None, false) => name.color(p.ink2),
                        (None, true) => name.color(p.ink3),
                    })
                    .child(clipped(text(folder(&path, home)).key(format!("{key}/folder")).font(sans(12.0, 400.0).lh(18.75)).color(p.ink3))),
            )
            .child(text(crate::touched::edits_words(file.edits)).key(format!("{key}/edits")).font(sans(12.5, 400.0)).color(p.ink3));
        if let Some(opens) = opens {
            let label = format!("Open {}", file.path);
            line = line
                .label(label.clone())
                .help(label)
                .hover_group()
                .focusable(true)
                .press_on_return()
                .on_press(super::guard(move |s: &mut State, tx: &mut Tx| s.open_file(&opens, tx.clock())));
        } else if gone {
            line = line.label(file.path.clone()).help(format!("{} isn't there any more", file.path));
        } else {
            line = line.label(file.path.clone()).help("Can't be opened from here");
        }
        list = list.child(copy::on_right_click(line, vec![CopyItem::new("path", file.path.clone())]));
    }
    let hidden = files.len().saturating_sub(crate::touched::FILES_SHOWN);
    if hidden > 0 {
        let words = if open { "Show fewer".to_string() } else { format!("+{hidden} more") };
        let label = if open { "Show fewer files" } else { "Show every file" };
        list = list.child(toggle("touched-more", words, label, p, |s| s.toggle_touched_files()));
    }
    list
}

/// A quiet line that shows or hides more of Touched, a Tab stop that Return and Space press.
fn toggle(key: &str, words: String, label: &str, p: &Palette, press: fn(&mut State)) -> El {
    row()
        .key(key.to_string())
        .label(label.to_string())
        .min_h(28.0)
        .items_center()
        .hover_group()
        .focusable(true)
        .press_on_return()
        .child(text(words).key(format!("{key}/words")).font(sans(13.0, 400.0)).color(p.ink3).group_color(p.ink2))
        .on_press(super::guard(move |s: &mut State, _: &mut Tx| press(s)))
}
