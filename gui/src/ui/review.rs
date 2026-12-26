//! A done lead's sheet, the mock's `viewDone`: what to review first (the report's `Read:`
//! documents and PRs as chips), the lead's report as Markdown, then its changes, one group each
//! (the mock's `chgHtml`), and the feedback box.

use rune::{Color, Cycle, El, Span, Tx, col, el, icon, memo, rich, row, text, text_input};

use super::change_glyph;
use super::fit::{clipped, flowing, prose};
use super::lead::box_keys;
use super::sheet::{asked, body, kind_line, kvline, shows_cost, title};
use crate::api::{Lead, LeadChange, PullRequest};
use crate::app::{Mode, State};
use crate::copy::{self, CopyItem};
use crate::model::{self, ChangeLook};
use crate::paths;
use crate::reading::{self, ReadItem, Reading};
use crate::review::{self, Checks};
use crate::theme::{self, Palette, mono, sans, serif};

pub fn done(s: &State, lead: &Lead, p: &Palette) -> El {
    let unnamed = if lead.changes.is_empty() { "Done" } else { "Ready to review" };
    let prs = || reading::change_prs(&lead.changes);
    let mut out = col().key("focus-lead").w_full().child(reported(s, lead, "report", "Ready to review", unnamed, &prs, p));
    if !lead.changes.is_empty() {
        out = out.child(changes(s, lead, p));
    }
    if !lead.recorded.is_empty() {
        out = out.child(recorded(s, lead, p));
    }
    if s.dock.mode == Mode::Feedback {
        let who = model::at_handle(&lead.handle);
        let field = text_input(&s.dock.steer, serif(16.5, 400.0).lh(25.6))
            .key("feedback-field")
            .label(format!("Feedback for {who}"))
            .placeholder("What should change? Comments sent from Revu reach the lead without this box.", p.ink3)
            .placeholder_font(serif(16.5, 400.0).lh(25.6).italic())
            .color(p.ink)
            .caret_color(p.ink)
            .w_full()
            .return_inserts_newline(true)
            .on_edit(|s: &mut State| &mut s.dock.steer)
            .on_submit(|s: &mut State, tx: &mut Tx| s.send_feedback(tx))
            .on_input_key(box_keys);
        let field = super::field::markdown_field(field, &s.dock.steer, |s| &mut s.dock.steer, 13.0, (3, 9), p);
        out = out
            .child(super::sheet::section(&format!("Feedback for {who}"), p))
            .child(super::shell::card(col().key("feedback").w_full().pt(16.0).px(20.0 - super::field::OUTSET).pb(16.0), p).child(field));
    }
    out
}

/// The top of a finished lead's sheet: the kind line (`named` when the report names something
/// to review, else `unnamed`), the title, the cost, what to review as chips (a PR's state from
/// `prs`), then the report. Memoised on what it shows, so a report's paths are checked and `prs`
/// gathered once rather than every frame.
pub(super) fn reported(
    s: &State,
    lead: &Lead,
    key: &str,
    named: &'static str,
    unnamed: &'static str,
    prs: &dyn Fn() -> Vec<PullRequest>,
    p: &Palette,
) -> El {
    let (label, handle) = (model::label(lead), model::lead_handle(lead));
    let asked_or_brief = s.asked_or_brief_line(lead);
    let deps = (
        lead.result.clone(),
        s.linking().version,
        label.clone(),
        asked_or_brief.clone(),
        handle.clone(),
        format!("{:.2}", lead.cost),
        named,
        unnamed,
        s.artifacts_replies(lead),
        lead.changes
            .iter()
            .filter_map(|change| change.pr.as_ref())
            .map(|pr| (&pr.url, &pr.state, pr.draft, &pr.checks, &pr.review_decision))
            .collect::<Vec<_>>(),
    );
    memo(format!("{key}-{}", lead.session_id), deps, || {
        let home = &s.linking().home_dir;
        let reading = Reading::of(lead.result.trim(), home);
        let word = if reading.named || !reading.items.is_empty() { named } else { unnamed };
        let mut out =
            col().w_full().child(kind_line(&theme::DONE, word, &handle, 0.0, p)).child(title(label, p)).children(asked(asked_or_brief, p));
        if shows_cost(lead.cost) {
            out = out.child(kvline("Cost", &format!("${:.2}", lead.cost), p));
        }
        if !reading.items.is_empty() {
            out = out.child(read_chips("read", &reading.items, &prs(), home, p).pt(20.0));
        }
        if !reading.report.is_empty() {
            out = out.child(col().key(key).w_full().pt(24.0).child(body(s, &reading.report, false, p)));
        }
        out
    })
}

/// `path`'s folder with home written `~`.
fn folder(path: &std::path::Path, home: &std::path::Path) -> String {
    tilde(path.parent().unwrap_or(path), home)
}

/// `dir` with home written `~`.
fn tilde(dir: &std::path::Path, home: &std::path::Path) -> String {
    match dir.strip_prefix(home) {
        Ok(rest) if !home.as_os_str().is_empty() && rest.as_os_str().is_empty() => "~".to_string(),
        Ok(rest) if !home.as_os_str().is_empty() => format!("~/{}", rest.display()),
        _ => dir.display().to_string(),
    }
}

struct Chip {
    glyph: &'static rune::Icon,
    tint: Color,
    name: String,
    under: String,
    label: String,
    press: Press,
    copy: CopyItem,
}

enum Press {
    File(std::path::PathBuf),
    Web(String),
}

fn chip(item: &ReadItem, prs: &[PullRequest], home: &std::path::Path, p: &Palette) -> Chip {
    match item {
        ReadItem::File(path) => Chip {
            glyph: &theme::DOC,
            tint: p.ink2,
            name: paths::file_name(path),
            under: folder(path, home),
            label: format!("Open {}", path.display()),
            press: Press::File(path.clone()),
            copy: CopyItem::new("path", path.display().to_string()),
        },
        ReadItem::Pr(link) => {
            let pr = reading::pr_of(prs, link).filter(|pr| !pr.state.is_empty());
            let (glyph, tint) = pr.map_or((&theme::PR, p.ink2), |pr| change_glyph(ChangeLook::of_pr(pr), p));
            let mut under = vec![link.repo.as_str()];
            under.extend(pr.map(reading::pr_words).unwrap_or_default());
            Chip {
                glyph,
                tint,
                name: format!("PR #{}", link.number),
                under: under.join(" · "),
                label: format!("Open {}", link.url),
                press: Press::Web(link.url.clone()),
                copy: CopyItem::new("link", link.url.clone()),
            }
        }
    }
}

fn read_chips(group: &str, items: &[ReadItem], prs: &[PullRequest], home: &std::path::Path, p: &Palette) -> El {
    let mut chips = row().key(group).w_full().flex_wrap().gap(8.0);
    for (at, item) in items.iter().enumerate() {
        let key = format!("{group}-{at}");
        let part = |name: &str| format!("{key}/{name}");
        let Chip { glyph, tint, name, under, label, press, copy } = chip(item, prs, home, p);
        let words = col()
            .key(part("words"))
            .grow(1.0)
            .min_w(0.0)
            .child(text(name).key(part("name")).font(sans(14.5, 600.0).lh(18.0)).color(p.ink).truncate())
            .child(text(under).key(part("under")).font(sans(12.0, 400.0).lh(16.0)).color(p.ink3).truncate());
        chips = chips.child(copy::on_right_click(
            row()
                .key(key.clone())
                .label(label.clone())
                .help(label)
                .max_w(420.0)
                .shrink()
                .min_w(0.0)
                .min_h(48.0)
                .py(8.0)
                .pl(12.0)
                .pr(16.0)
                .gap(10.0)
                .items_center()
                .fill(p.wash)
                .radius(10.0)
                .hover_group()
                .child(icon(glyph, 18.0).key(part("glyph")).color(tint).group_color(if tint == p.ink2 { p.ink } else { tint }))
                .child(words)
                .on_press(super::guard(move |s: &mut State, tx: &mut Tx| match &press {
                    Press::File(path) => s.open_file(path, tx.clock()),
                    Press::Web(url) => s.follow_link(url, tx),
                })),
            vec![copy],
        ));
    }
    chips
}

/// The mock's Changes section: its label with the lead's totals, then one group per change.
fn changes(s: &State, lead: &Lead, p: &Palette) -> El {
    let (added, deleted) = review::totals(&lead.changes);
    let several = lead.changes.len() > 1;
    let name = if several { format!("Changes · {}", lead.changes.len()) } else { "Change".to_string() };
    let header = row()
        .key("changes-head")
        .w_full()
        .items_center()
        .gap(10.0)
        .pt(40.0)
        .pb(12.0)
        .child(text(name).font(sans(13.0, 600.0).lh(16.0)).color(p.ink2))
        .child(el().grow(1.0))
        .child(text(format!("+{added}")).font(sans(13.0, 500.0)).color(p.ok))
        .child(text(format!("\u{2212}{deleted}")).font(sans(13.0, 500.0)).color(p.bad));
    let selected = s.selected_change(lead);
    let mut list = col().key("changes-list").w_full().gap(4.0);
    for (index, change) in lead.changes.iter().enumerate() {
        let id = review::change_id(change, index);
        list = list.child(change_group(change, id, s.change_open(lead, index), several && index == selected, p));
    }
    col().key("changes").w_full().child(header).child(list)
}

/// The lead's commits in notes repos as one quiet line under its changes, which opens to each
/// repo and the files recorded there.
fn recorded(s: &State, lead: &Lead, p: &Palette) -> El {
    let open = s.recorded_open(lead);
    let caret = if open { &theme::DOWN } else { &theme::RIGHT };
    let head = row()
        .key("recorded-head")
        .label(if open { "Hide recorded files" } else { "Show recorded files" })
        .w_full()
        .min_h(28.0)
        .gap(10.0)
        .items_center()
        .child(row().w(14.0).child(icon(caret, 12.0).color(p.ink3)))
        .child(text(review::recorded_words(&lead.recorded)).key("recorded-words").font(sans(13.0, 400.0)).color(p.ink3))
        .on_press(super::guard(|s: &mut State, _: &mut Tx| s.toggle_recorded()));
    let out = col().key("recorded").w_full().pt(if lead.changes.is_empty() { 32.0 } else { 20.0 }).child(head);
    if !open {
        return out;
    }
    let home = &s.linking().home_dir;
    let mut list = col().key("recorded-list").w_full().pl(24.0).mt(4.0);
    for (at, change) in lead.recorded.iter().enumerate() {
        let part = |name: &str| format!("recorded-{at}/{name}");
        let place = if change.worktree.is_empty() { &change.repo } else { &change.worktree };
        list = list.child(
            prose(
                text(tilde(std::path::Path::new(place), home))
                    .key(part("repo"))
                    .selectable(true)
                    .font(sans(12.5, 500.0).lh(18.75))
                    .color(p.ink3),
            )
            .mt(4.0),
        );
        for (index, file) in change.files.iter().enumerate() {
            list = list.child(
                text(file.path.clone())
                    .key(part(&format!("file-{index}")))
                    .selectable(true)
                    .font(mono(12.5).lh(18.75))
                    .color(p.ink3)
                    .truncate()
                    .pl(12.0),
            );
        }
    }
    out.child(list)
}

/// What a closed lead touched across every run, from `lead.artifacts`: the PRs (`touched::prs`) the
/// report's chips don't already show, then its own commits, then the files, under a quiet line
/// when the reply is partial. None until a reply comes or the first read fails, which a quiet
/// line says, and empty when a whole reply holds nothing to show. Memoised like `reported`, whose
/// chips it reads.
pub(super) fn touched(s: &State, lead: &Lead, p: &Palette) -> Option<El> {
    let (artifacts, failed) = (s.artifacts(lead), s.artifacts_failed(lead));
    if artifacts.is_none() && !failed {
        return None;
    }
    let open = s.touched_files_open(lead);
    let key = format!("touched-{}", lead.session_id);
    let deps = (lead.result.clone(), s.linking().version, s.artifacts_replies(lead), open, failed);
    Some(memo(key.clone(), deps, || {
        let head = super::sheet::section("Touched", p).key("touched-head");
        let note = |words: &str| text(words.to_string()).key("touched-note").font(sans(13.0, 400.0)).color(p.ink3).pb(4.0);
        let Some(artifacts) = artifacts else {
            return col().key(key).w_full().child(head).child(note(crate::touched::UNREAD));
        };
        let home = &s.linking().home_dir;
        let reading = Reading::of(lead.result.trim(), home);
        let in_report = |pr: &PullRequest| {
            let url = pr.url.trim_end_matches('/');
            reading.items.iter().any(|item| matches!(item, ReadItem::Pr(link) if link.url.eq_ignore_ascii_case(url)))
        };
        let prs = crate::touched::prs(artifacts);
        let items: Vec<ReadItem> = prs
            .iter()
            .filter(|pr| !in_report(pr))
            .map(|pr| {
                let link = reading::pr_links(&pr.url).into_iter().next().map(|(_, link)| link);
                ReadItem::Pr(link.unwrap_or_else(|| {
                    let change = artifacts.changes.iter().find(|change| change.pr.as_ref().is_some_and(|own| own.url == pr.url));
                    reading::PrLink { url: pr.url.clone(), repo: change.map_or("", review::repo_name).to_string(), number: pr.number }
                }))
            })
            .collect();
        let mut parts = Vec::new();
        if artifacts.partial {
            parts.push(note(crate::touched::PARTIAL));
        }
        if !items.is_empty() {
            parts.push(read_chips("touched-pr", &items, &prs, home, p));
        }
        for (index, change) in artifacts.changes.iter().filter(|change| !change.commits.is_empty()).enumerate() {
            parts.push(commit_list(change, &format!("touched-change-{index}"), 0.0, p));
        }
        if !artifacts.files.is_empty() {
            parts.push(touched_files(&artifacts.files, open, home, p));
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
/// its worktree was removed, stays listed, muted, and doesn't open.
fn touched_files(files: &[crate::api::TouchedFile], open: bool, home: &std::path::Path, p: &Palette) -> El {
    let shown = if open { files.len() } else { files.len().min(crate::touched::FILES_SHOWN) };
    let mut list = col().key("touched-files").w_full().mt(8.0);
    for (at, file) in files.iter().take(shown).enumerate() {
        let key = format!("touched-file-{at}");
        let path = std::path::PathBuf::from(&file.path);
        let there = paths::existing(&file.path, home).is_some();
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
                    .child(if there { name.color(p.ink2).group_color(p.ink) } else { name.color(p.ink3) })
                    .child(clipped(text(folder(&path, home)).key(format!("{key}/folder")).font(sans(12.0, 400.0).lh(18.75)).color(p.ink3))),
            )
            .child(text(crate::touched::edits_words(file.edits)).key(format!("{key}/edits")).font(sans(12.5, 400.0)).color(p.ink3));
        if there {
            let label = format!("Open {}", file.path);
            line = line
                .label(label.clone())
                .help(label)
                .hover_group()
                .focusable(true)
                .press_on_return()
                .on_press(super::guard(move |s: &mut State, tx: &mut Tx| s.open_file(&path, tx.clock())));
        } else {
            line = line.label(file.path.clone()).help(format!("{} isn't there any more", file.path));
        }
        list = list.child(copy::on_right_click(line, vec![CopyItem::new("path", file.path.clone())]));
    }
    let hidden = files.len().saturating_sub(crate::touched::FILES_SHOWN);
    if hidden > 0 {
        let words = if open { "Show fewer".to_string() } else { format!("+{hidden} more") };
        list = list.child(
            row()
                .key("touched-more")
                .label(if open { "Show fewer files" } else { "Show every file" })
                .min_h(28.0)
                .items_center()
                .hover_group()
                .focusable(true)
                .press_on_return()
                .child(text(words).key("touched-more/words").font(sans(13.0, 400.0)).color(p.ink3).group_color(p.ink2))
                .on_press(super::guard(|s: &mut State, _: &mut Tx| s.toggle_touched_files())),
        );
    }
    list
}

fn state_ink(look: ChangeLook, p: &Palette) -> Color {
    match look {
        ChangeLook::Open => p.ink2,
        ChangeLook::Closed => p.bad,
        _ => p.ink3,
    }
}

/// One change, as the mock's `.chg`: a header that opens and selects it (caret, PR glyph, the PR
/// link or where the work is, the state word, checks and Review in Revu), the meta line, any
/// `gh` error, and the lead's commits and the files while open. Every child is keyed from the
/// group's key, since the commits, the files and the error come and go.
fn change_group(change: &LeadChange, id: String, open: bool, selected: bool, p: &Palette) -> El {
    let key = format!("change-{id}");
    let part = |name: &str| format!("{key}/{name}");
    let look = ChangeLook::of_change(change);
    let (glyph, tint) = change_glyph(look, p);
    let caret = if open { &theme::DOWN } else { &theme::RIGHT };
    let mut name = row().key(part("name")).gap(8.0).items_center().child(icon(glyph, 16.0).key(part("glyph")).color(tint));
    let mut head = row()
        .key(part("head"))
        .label(match (open, change.commits.is_empty()) {
            (true, true) => "Hide files",
            (false, true) => "Show files",
            (true, false) => "Hide commits and files",
            (false, false) => "Show commits and files",
        })
        .w_full()
        .min_h(32.0)
        .flex_wrap()
        .gap(10.0)
        .items_center()
        .child(row().key(part("caret")).w(14.0).child(icon(caret, 14.0).color(p.ink3)));
    if let Some(pr) = &change.pr {
        let at = id.clone();
        let link = vec![CopyItem::new("PR link", pr.url.clone())];
        name = name.child(copy::on_right_click(
            row()
                .key(part("pr"))
                .label(format!("Open PR #{}", pr.number))
                .help("Open PR")
                .help_keys(["o"])
                .gap(5.0)
                .items_center()
                .hover_group()
                .child(text(format!("PR #{}", pr.number)).font(sans(14.5, 600.0)).color(p.ink))
                .child(icon(&theme::EXT, 12.0).color(p.ink3).group_color(p.ink))
                .on_press(super::guard(move |s: &mut State, tx: &mut Tx| s.open_pr(Some(&at), tx))),
            link,
        ));
        head =
            head.child(name).child(text(review::state_word(change)).key(part("state")).font(sans(13.0, 500.0)).color(state_ink(look, p)));
    } else {
        name = name.child(text(review::state_word(change)).key(part("where")).font(sans(14.5, 600.0)).color(p.ink));
        head = head.child(name);
    }
    head = head.child(el().key(part("gap")).grow(1.0));
    if let Some(checks) = Checks::of(change) {
        let (mark, ink) = match checks {
            Checks::Passing => (&theme::CHECK, p.ok),
            Checks::Failing => (&theme::X, p.bad),
            Checks::Running => (&theme::DOT, p.ink3),
        };
        let mut mark = icon(mark, 14.0).color(ink);
        if checks == Checks::Running {
            mark = mark.cycle(Cycle { period: 1.2, phase: 0.0, stops: theme::PULSE, still: 1.0, fps: Cycle::DISPLAY_RATE });
        }
        head = head.child(
            row().key(part("checks")).gap(6.0).items_center().child(mark).child(text(checks.words()).font(sans(13.0, 400.0)).color(p.ink2)),
        );
    }
    if !change.worktree.is_empty() {
        head = head.child(revu_button(part("revu"), id.clone(), selected, p));
    }
    let at = id.clone();
    let head = head.on_press(super::guard(move |s: &mut State, _: &mut Tx| s.toggle_change(&at)));
    let mut group = col().key(key.clone()).w_full().pt(10.0).pb(8.0).child(head).child(meta_line(change, &key, p));
    if !change.pr_error.is_empty() {
        group = group.child(
            prose(text(change.pr_error.clone()).key(part("error")).selectable(true).font(sans(12.5, 400.0)).color(p.ink3)).ml(24.0).mt(4.0),
        );
    }
    if open && !change.commits.is_empty() {
        group = group.child(commit_list(change, &key, 24.0, p));
    }
    if open && !change.files.is_empty() {
        let mut files = col().key(part("files")).w_full().pl(24.0).mt(8.0).mb(4.0);
        for (at, file) in change.files.iter().enumerate() {
            files = files.child(
                row()
                    .key(part(&format!("file-{at}")))
                    .w_full()
                    .py(4.0)
                    .gap(16.0)
                    .child(clipped(text(file.path.clone()).selectable(true).font(mono(12.5).lh(18.75)).color(p.ink2)))
                    .child(
                        row()
                            .gap(8.0)
                            .child(text(format!("+{}", file.added)).font(mono(12.5).lh(18.75)).color(p.ok))
                            .child(text(format!("\u{2212}{}", file.deleted)).font(mono(12.5).lh(18.75)).color(p.bad)),
                    ),
            );
        }
        group = group.child(files);
    }
    group
}

/// The commits the lead made here, oldest first: the short hash, the subject, and the up glyph on
/// one not pushed. Under the change's header, so they sit under its PR when it has one.
fn commit_list(change: &LeadChange, key: &str, indent: f32, p: &Palette) -> El {
    let part = |name: &str| format!("{key}/{name}");
    let mut list = col().key(part("commits")).w_full().pl(indent).mt(8.0);
    for (at, commit) in change.commits.iter().enumerate() {
        let short: String = commit.sha.chars().take(7).collect();
        let mut line = row()
            .key(part(&format!("commit-{at}")))
            .w_full()
            .py(3.0)
            .gap(12.0)
            .items_center()
            .child(copy::on_right_click(
                text(short).key(part(&format!("commit-{at}/sha"))).selectable(true).font(mono(12.5).lh(18.75)).color(p.ink3),
                vec![CopyItem::new("commit hash", commit.sha.clone())],
            ))
            .child(clipped(text(commit.subject.clone()).selectable(true).font(sans(13.5, 400.0).lh(18.75)).color(p.ink2)));
        if !commit.pushed {
            line =
                line.child(row().key(part(&format!("commit-{at}/up"))).label("Not pushed").child(icon(&theme::SEND, 12.0).color(p.ink2)));
        }
        list = list.child(line);
    }
    list
}

/// The mock's `.chm`: where the change is, its commits, the unpushed ones with the up glyph, and
/// what isn't committed, joined by dots and wrapping as a whole.
fn meta_line(change: &LeadChange, key: &str, p: &Palette) -> El {
    let meta = review::meta(change);
    let part = |name: &str| format!("{key}/meta-{name}");
    let plain = |name: &str, words: String| text(words).key(part(name)).font(sans(13.0, 400.0)).color(p.ink3);
    let spans = meta.code.iter().map(|&(a, b)| Span::new(a, b).mono().size(12.5).color(p.ink2)).collect();
    let mut pieces =
        vec![flowing(rich(meta.place.clone(), spans).key(part("place")).selectable(true).font(sans(13.0, 400.0)).color(p.ink3))];
    pieces.extend(meta.commits.map(|words| plain("commits", words)));
    pieces.extend(meta.unpushed.map(|n| {
        row()
            .key(part("unpushed"))
            .label(format!("{n} not pushed"))
            .gap(1.0)
            .items_center()
            .child(icon(&theme::SEND, 12.0).color(p.ink2))
            .child(text(n.to_string()).font(sans(13.0, 600.0)).color(p.ink2))
    }));
    pieces.extend(meta.uncommitted.map(|words| plain("uncommitted", words)));
    if meta.default_branch {
        pieces.push(plain("default", "default branch".into()));
    }
    let mut line = row().key(format!("{key}/meta")).w_full().flex_wrap().items_center().gap(4.0).pl(24.0).mt(2.0);
    for (at, piece) in pieces.into_iter().enumerate() {
        if at > 0 {
            line = line.child(plain(&format!("dot-{at}"), "·".into()));
        }
        line = line.child(piece);
    }
    line
}

fn revu_button(key: String, id: String, selected: bool, p: &Palette) -> El {
    let part = format!("{key}/d");
    let button = row()
        .key(key)
        .label("Review in Revu")
        .h(30.0)
        .px(10.0)
        .gap(8.0)
        .items_center()
        .hover_group()
        .help("Key")
        .help_keys(["D"])
        .child(icon(&theme::CODE, 14.0).color(p.ink2).group_color(p.ink))
        .child(text("Review in Revu").font(sans(13.0, 550.0)).color(p.ink2).group_color(p.ink))
        .children(selected.then(|| text("D").key(part).font(sans(12.0, 600.0)).color(p.ink3)));
    button.on_press(super::guard(move |s: &mut State, tx: &mut Tx| s.open_revu(Some(&id), tx)))
}
