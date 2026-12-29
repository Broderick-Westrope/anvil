//! Brodie's Today: the chief session's todo list, drawn at the top of the queue column. Open
//! items keep the chief's order and are numbered; completed ones sink to the foot unnumbered. An
//! open item that mentions a queue row (its `@handle`, its `q<id>`, or a PR in its lead's
//! changes) puts its number on that row, the priority cue.

use std::collections::{BTreeMap, BTreeSet};

use rune_kit::TextLink;

use crate::api::{Lead, PullRequest, Todo};
use crate::model::{Group, Item, Model, Target};

/// A link to a question's queue row, `question:<id>`.
pub const QUESTION: &str = "question:";

/// One item as Today draws it: its number while open (none once completed), and whether it is
/// the current focus (`in_progress`).
#[derive(Clone, Debug, PartialEq)]
pub struct Line<'a> {
    pub number: Option<usize>,
    pub current: bool,
    pub todo: &'a Todo,
}

impl Line<'_> {
    pub fn done(&self) -> bool {
        self.number.is_none()
    }
}

fn completed(todo: &Todo) -> bool {
    todo.status == "completed"
}

pub fn lines(todos: &[Todo]) -> Vec<Line<'_>> {
    let open = todos.iter().filter(|todo| !completed(todo)).enumerate();
    let open = open.map(|(at, todo)| Line { number: Some(at + 1), current: todo.status == "in_progress", todo });
    let done = todos.iter().filter(|todo| completed(todo)).map(|todo| Line { number: None, current: false, todo });
    open.chain(done).collect()
}

/// The Today number each row carries: the first open item that mentions it.
pub fn badges(todos: &[Todo], groups: &[Group], model: &Model) -> BTreeMap<Target, usize> {
    let mut out = BTreeMap::new();
    for line in lines(todos) {
        let Some(number) = line.number else { continue };
        let text = format!("{}\n{}", line.todo.content, line.todo.active_form);
        for item in groups.iter().flat_map(|group| &group.items) {
            if !out.contains_key(&item.target) && mentions(&text, item, model) {
                out.insert(item.target.clone(), number);
            }
        }
    }
    out
}

fn mentions(text: &str, item: &Item, model: &Model) -> bool {
    let handle = item.handle.strip_prefix('@').filter(|handle| !handle.is_empty());
    if handle.is_some_and(|handle| handles(text).contains(&handle)) {
        return true;
    }
    if let Target::Question(id) = item.target
        && q_refs(text).any(|(_, q)| q == id)
    {
        return true;
    }
    let prs = row_lead(&item.target, model).into_iter().flat_map(|lead| &lead.changes).filter_map(|change| change.pr.as_ref());
    prs.into_iter().any(|pr| names_url(text, &pr.url) || names_pr(text, pr, model))
}

/// Whether `text` names `pr` by number: as `repo#N` or `owner/repo#N` naming its repo, or as a
/// bare `#N` that no other open lead's PR shares.
fn names_pr(text: &str, pr: &PullRequest, model: &Model) -> bool {
    pr_numbers(text).filter(|(_, number, _)| *number == pr.number).any(|(range, _, bare)| {
        if bare {
            return sole_pr(model, pr.number).is_some_and(|url| url == pr.url);
        }
        let Some((owner, repo)) = url_repo(&pr.url) else { return false };
        match compact_repo(text, range.start) {
            Some((named_owner, named_repo)) => {
                named_repo.eq_ignore_ascii_case(repo) && named_owner.is_none_or(|named| named.eq_ignore_ascii_case(owner))
            }
            None => false,
        }
    })
}

/// The URL of the one open lead's PR numbered `number`, when exactly one has it.
fn sole_pr(model: &Model, number: i64) -> Option<&str> {
    let urls: BTreeSet<&str> = model
        .leads()
        .flat_map(|lead| &lead.changes)
        .filter_map(|change| change.pr.as_ref())
        .filter(|pr| pr.number == number && !pr.url.is_empty())
        .map(|pr| pr.url.as_str())
        .collect();
    if urls.len() == 1 { urls.into_iter().next() } else { None }
}

/// The owner and repo of a GitHub PR URL, `https://github.com/<owner>/<repo>/pull/N`.
fn url_repo(url: &str) -> Option<(&str, &str)> {
    let path = url.split_once("://").map_or(url, |(_, rest)| rest);
    let mut parts = path.split('/').skip(1);
    let (owner, repo) = (parts.next()?, parts.next()?);
    (!owner.is_empty() && !repo.is_empty()).then_some((owner, repo))
}

/// The `repo` or `owner/repo` written right before the `#` at byte `hash`.
fn compact_repo(text: &str, hash: usize) -> Option<(Option<&str>, &str)> {
    let before = &text[..hash];
    let start =
        before.rfind(|c: char| !(handle_char(c) || c == '/')).map_or(0, |at| at + before[at..].chars().next().map_or(1, char::len_utf8));
    let name = &before[start..];
    let (owner, repo) = match name.split_once('/') {
        Some((owner, repo)) if !owner.is_empty() && !repo.contains('/') => (Some(owner), repo),
        Some(_) => return None,
        None => (None, name),
    };
    (!repo.is_empty()).then_some((owner, repo))
}

/// The lead a row stands for: a lead's own, a question's asker, a permission's session.
fn row_lead<'a>(target: &Target, model: &'a Model) -> Option<&'a Lead> {
    match target {
        Target::Lead(id) => model.lead(id),
        Target::Question(id) => model.question(*id).and_then(|q| model.lead(&q.lead_id)),
        Target::Permission(id) => {
            model.permission(id).and_then(|perm| model.lead(&perm.session_id).or_else(|| model.lead(&perm.root_session_id)))
        }
        Target::Handled(_) | Target::Closed(_) => None,
    }
}

fn names_url(text: &str, url: &str) -> bool {
    !url.is_empty() && text.match_indices(url).any(|(at, _)| !text[at + url.len()..].starts_with(|c: char| c.is_ascii_alphanumeric()))
}

fn handle_char(c: char) -> bool {
    c.is_ascii_alphanumeric() || c == '-' || c == '_' || c == '.'
}

/// The handles `text` mentions as `@handle`.
fn handles(text: &str) -> Vec<&str> {
    let mut out = Vec::new();
    for (at, _) in text.match_indices('@') {
        if text[..at].chars().next_back().is_some_and(handle_char) {
            continue;
        }
        let rest = &text[at + 1..];
        let end = rest.find(|c: char| !handle_char(c)).unwrap_or(rest.len());
        out.push(rest[..end].trim_end_matches(['.', '-']));
    }
    out
}

/// A run of digits right after byte `at`, ending where no letter or digit follows.
fn digits_at(text: &str, at: usize) -> Option<(usize, i64)> {
    let rest = &text[at..];
    let len = rest.find(|c: char| !c.is_ascii_digit()).unwrap_or(rest.len());
    if len == 0 || rest[len..].starts_with(|c: char| c.is_ascii_alphanumeric()) {
        return None;
    }
    rest[..len].parse().ok().map(|number| (at + len, number))
}

/// Each `q<id>` in `text` that stands alone as a word, with its byte range; one inside a path,
/// branch or file name (`feat/q57-fix`, `/tmp/q57`, `q57.md`) is none.
fn q_refs(text: &str) -> impl Iterator<Item = (std::ops::Range<usize>, i64)> + '_ {
    text.match_indices('q').filter_map(|(at, _)| {
        if text[..at].chars().next_back().is_some_and(|c| c.is_ascii_alphanumeric() || matches!(c, '_' | '-' | '/' | '.' | '~')) {
            return None;
        }
        let (end, id) = digits_at(text, at + 1)?;
        let mut after = text[end..].chars();
        if matches!(after.next(), Some('-' | '/' | '.')) && after.next().is_some_and(|c| c.is_ascii_alphanumeric()) {
            return None;
        }
        Some((at..end, id))
    })
}

/// Each `#N` in `text`, with its byte range and whether it is bare: not part of a word, a
/// compact reference (`tally#412`) or a URL.
fn pr_numbers(text: &str) -> impl Iterator<Item = (std::ops::Range<usize>, i64, bool)> + '_ {
    text.match_indices('#').filter_map(|(at, _)| {
        let bare = !text[..at].chars().next_back().is_some_and(|c| c.is_ascii_alphanumeric() || matches!(c, '-' | '_' | '/' | '.'));
        digits_at(text, at + 1).map(|(end, number)| (at..end, number, bare))
    })
}

/// What `q<id>` and bare `#N` link to wherever Markdown is drawn (`links::Linking::targets`): the
/// questions showing in the queue, and the PRs of open leads by number.
#[derive(Clone, Debug, Default, Hash, PartialEq)]
pub struct Targets {
    pub questions: BTreeSet<i64>,
    pub prs: BTreeMap<i64, BTreeSet<String>>,
}

impl Targets {
    pub fn new(groups: &[Group], model: &Model) -> Targets {
        let mut targets = Targets::default();
        for item in groups.iter().flat_map(|group| &group.items) {
            if let Target::Question(id) = item.target {
                targets.questions.insert(id);
            }
        }
        for pr in model.leads().flat_map(|lead| &lead.changes).filter_map(|change| change.pr.as_ref()) {
            if !pr.url.is_empty() {
                targets.prs.entry(pr.number).or_default().insert(pr.url.clone());
            }
        }
        targets
    }
}

/// Links in a plain run of text: `q<id>` to a question showing in the queue, and, when
/// `bare_prs` (Today only, since the chief cites other repos' `#N` elsewhere), a bare `#N` to the
/// one open lead's PR with that number.
pub fn links(run: &str, targets: &Targets, bare_prs: bool) -> Vec<TextLink> {
    references(run, targets, bare_prs).into_iter().map(|(range, target)| TextLink::new(range, target)).collect()
}

fn references(run: &str, targets: &Targets, bare_prs: bool) -> Vec<(std::ops::Range<usize>, String)> {
    let questions = q_refs(run).filter(|(_, id)| targets.questions.contains(id)).map(|(range, id)| (range, format!("{QUESTION}{id}")));
    let prs = pr_numbers(run).filter(|(_, _, bare)| bare_prs && *bare).filter_map(|(range, number, _)| match targets.prs.get(&number) {
        Some(urls) if urls.len() == 1 => urls.first().map(|url| (range, url.clone())),
        _ => None,
    });
    let mut found: Vec<_> = questions.chain(prs).collect();
    found.sort_by_key(|(range, _)| range.start);
    found
}

/// Inline code that is only a `q<id>` or a bare `#N`, linked as [`links`] would link it in prose.
pub fn code_link(code: &str, targets: &Targets, bare_prs: bool) -> Option<String> {
    let code = code.trim();
    match references(code, targets, bare_prs).as_slice() {
        [(range, target)] if *range == (0..code.len()) => Some(target.clone()),
        _ => None,
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::model;

    fn todo(content: &str, status: &str, next: &str) -> Todo {
        Todo { content: content.into(), status: status.into(), active_form: next.into() }
    }

    #[test]
    fn open_items_are_numbered_in_order_and_completed_ones_sink_unnumbered() {
        let todos = [
            todo("Land the lint rule", "pending", "a"),
            todo("Ship the retry fix", "completed", "b"),
            todo("Answer q41", "in_progress", "c"),
            todo("Size the tidepool charts", "pending", "d"),
        ];
        let shape: Vec<(Option<usize>, bool, &str)> =
            lines(&todos).iter().map(|l| (l.number, l.current, l.todo.content.as_str())).collect();
        assert_eq!(
            shape,
            [
                (Some(1), false, "Land the lint rule"),
                (Some(2), true, "Answer q41"),
                (Some(3), false, "Size the tidepool charts"),
                (None, false, "Ship the retry fix"),
            ]
        );
        assert!(lines(&todos)[3].done());
        assert!(lines(&[]).is_empty());
    }

    fn queue() -> (Model, Vec<Group>) {
        let model = crate::fixture::model();
        let groups = model::queue(&model, &Default::default());
        (model, groups)
    }

    #[test]
    fn a_row_carries_the_number_of_the_first_open_item_that_mentions_it() {
        let (model, groups) = queue();
        let todos = [
            todo("Ship the retry fix", "completed", "@tally-lint and q57 are done here"),
            todo("Get #412 merged", "pending", "a review"),
            todo("Unblock the retry", "in_progress", "answer q41, then @ferry-flaky's command"),
            todo("Land @tally-lint", "pending", "and q57"),
            todo("Tidy", "pending", "@tally-lintish, q410, #4120 and @nobody"),
        ];
        let badges = badges(&todos, &groups, &model);
        let want = BTreeMap::from([
            (Target::Lead("lead-lint".into()), 1),
            (Target::Question(41), 2),
            (Target::Permission("perm-1".into()), 2),
            (Target::Question(57), 3),
        ]);
        assert_eq!(badges, want, "a PR in the lead's changes, a q-ref, a handle on a permission row; done items count for nothing");
    }

    #[test]
    fn a_full_pr_url_mentions_its_lead_and_a_chief_ask_needs_its_q_ref() {
        let (model, groups) = queue();
        let todos = [todo("Merge https://github.com/example/tally/pull/412", "pending", ""), todo("Ask @chief and q4", "pending", "")];
        assert_eq!(badges(&todos, &groups, &model), BTreeMap::from([(Target::Lead("lead-lint".into()), 1)]));
    }

    #[test]
    fn a_q_ref_inside_a_path_or_branch_badges_nothing() {
        let (model, groups) = queue();
        let todos = [todo("Rebase feat/q57-fix", "pending", "see ~/notes/q41.md and tally-q57")];
        assert_eq!(badges(&todos, &groups, &model), BTreeMap::new());
    }

    #[test]
    fn a_compact_pr_reference_badges_only_the_lead_whose_pr_is_in_that_repo() {
        let (model, groups) = queue();
        let lint = BTreeMap::from([(Target::Lead("lead-lint".into()), 1)]);
        assert_eq!(badges(&[todo("Merge tally#412", "pending", "")], &groups, &model), lint);
        assert_eq!(badges(&[todo("Merge example/tally#412", "pending", "")], &groups, &model), lint);
        assert_eq!(badges(&[todo("Merge ferry#412", "pending", "")], &groups, &model), BTreeMap::new(), "another repo's #412");
    }

    #[test]
    fn a_bare_pr_number_two_open_leads_share_badges_neither() {
        let (mut model, groups) = queue();
        let mut event = crate::fixture::diagram_report();
        let data = event.data.to_string().replace("lead-lint", "lead-twin").replace("/tally/", "/ferry/");
        event.key = "lead:lead-twin".into();
        event.data = serde_json::from_str(&data).expect("a lead decodes");
        model.apply(model::Update::Stream("chief".into(), crate::wire::StreamMsg::Event(event)));
        assert!(model.lead("lead-twin").is_some());
        assert_eq!(badges(&[todo("Get #412 merged", "pending", "")], &groups, &model), BTreeMap::new());
        let lint = BTreeMap::from([(Target::Lead("lead-lint".into()), 1)]);
        assert_eq!(badges(&[todo("Get tally#412 merged", "pending", "")], &groups, &model), lint, "the repo picks one");
    }

    #[test]
    fn q_refs_link_to_showing_questions_and_bare_pr_numbers_to_one_open_leads_pr() {
        let (model, groups) = queue();
        let targets = Targets::new(&groups, &model);
        assert!(targets.questions.contains(&41) && targets.questions.contains(&57));
        let run = "q41 then #412, not q99, #231x, tally#412, q41b or #7";
        let want = vec![TextLink::new(0..3, format!("{QUESTION}41")), TextLink::new(9..13, "https://github.com/example/tally/pull/412")];
        assert_eq!(links(run, &targets, true), want);
        assert_eq!(links(run, &targets, false), want[..1], "bare numbers only where asked");
        let mut twice = targets.clone();
        twice.prs.entry(412).or_default().insert("https://github.com/example/ferry/pull/412".into());
        assert_eq!(links("#412", &twice, true), vec![], "a number two leads' PRs share stays text");
        for text in ["feat/q57-fix", "~/nope/q57/x.md", "/tmp/q57", "v1.q57", "tally-q57", "~q57", "q57.md", "q57-fix", "q57/x"] {
            assert_eq!(links(text, &targets, true), vec![], "{text:?} is a path or branch");
        }
        assert_eq!(links("Answer q57.", &targets, true), vec![TextLink::new(7..10, format!("{QUESTION}57"))], "a sentence ends");
        assert_eq!(links("q57- and q41/", &targets, true).len(), 2, "nothing after the mark");
    }

    #[test]
    fn inline_code_that_is_only_a_q_ref_or_a_bare_pr_number_links_as_prose_does() {
        let (model, groups) = queue();
        let targets = Targets::new(&groups, &model);
        assert_eq!(code_link(" q41 ", &targets, true).as_deref(), Some("question:41"));
        assert_eq!(code_link("#412", &targets, true).as_deref(), Some("https://github.com/example/tally/pull/412"));
        for text in ["q99", "q41b", "see q41", "#7", "tally#412", "#412 and #413", ""] {
            assert_eq!(code_link(text, &targets, true), None, "{text:?}");
        }
    }
}

#[cfg(test)]
mod headless {
    use rune::{App, Env, Key, KeyEvent, Mods};

    use crate::app::State;
    use crate::model::{self, Target};

    fn runtime(todos: bool, selected: Option<Target>) -> rune::Runtime<State> {
        let mut rt = crate::app::hooks(App::new(crate::app::spec())).headless_runtime((1440.0, 900.0), Env::new(true, 2.0));
        rt.window_focus(true);
        if todos {
            rt.state.chief_pane.chat.as_mut().expect("the fixture's chief").todos = crate::fixture::today();
        }
        rt.state.select(selected);
        rt.frame(0.0);
        rt
    }

    fn text_of(rt: &rune::Runtime<State>, key: &str) -> Option<String> {
        rt.elements().into_iter().find(|e| e.key.as_deref() == Some(key)).and_then(|e| e.text)
    }

    fn text_within(rt: &rune::Runtime<State>, key: &str) -> String {
        let key = format!("!{}/", key.replace('/', "%2F"));
        rt.elements().into_iter().filter(|e| e.path.contains(&key)).filter_map(|e| e.text).collect()
    }

    fn links(rt: &rune::Runtime<State>) -> Vec<String> {
        rt.elements().into_iter().filter(|e| e.role == "link" && e.path.contains("today/")).filter_map(|e| e.key).collect()
    }

    fn click(rt: &mut rune::Runtime<State>, key: &str) {
        let (x, y) = rt.find(key).unwrap_or_else(|| panic!("no {key}: {:?}", links(rt)));
        rt.pointer_move(x, y);
        rt.frame(1.0 / 60.0);
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(1.0 / 60.0);
    }

    #[test]
    fn today_sits_above_the_queue_on_home_and_over_a_sheet_and_hides_when_empty() {
        let rt = runtime(false, None);
        assert!(rt.find("today").is_none(), "no list, no group");
        for selected in [None, Some(Target::Lead("lead-lint".into()))] {
            let rt = runtime(true, selected);
            let today = rt.find("today").expect("Today");
            let needs = rt.find("group-Needs you").expect("Needs you");
            assert!(today.1 < needs.1, "Today comes first");
            let numbers: Vec<Option<String>> = (0..4).map(|i| text_of(&rt, &format!("today-line-{i}/number"))).collect();
            assert_eq!(numbers, [Some("1".into()), Some("2".into()), Some("3".into()), None], "the done item sinks, with a check");
            assert!(rt.find("today-line-3/check").is_some());
            assert_eq!(text_of(&rt, "today-line-3/title").as_deref(), Some("Ship the ferry sync fix"));
            assert!(rt.find("today-line-3/next").is_none(), "a done item has no next step");
            assert_eq!(text_within(&rt, "today-line-0/next"), "Accept the 5-attempt cap, or write your own");
            assert!(
                rt.find("today-line-0/current").is_some() && rt.find("today-line-1/current").is_none(),
                "the in-progress item is current"
            );
        }
    }

    #[test]
    fn rows_an_open_item_mentions_carry_its_number_before_the_age() {
        let rt = runtime(true, None);
        assert_eq!(text_of(&rt, "row-question-41/today").as_deref(), Some("1"));
        assert_eq!(text_of(&rt, "row-lead-lead-lint/today").as_deref(), Some("2"));
        assert_eq!(text_of(&rt, "row-question-57/today").as_deref(), Some("3"));
        assert!(rt.find("row-permission-perm-1/today").is_none() && rt.find("row-lead-lead-sse/today").is_none());
        let (badge, age) = (rt.find("row-question-41/today").unwrap(), rt.find("row-question-41/age").unwrap());
        assert!(badge.0 < age.0, "before the age");
    }

    #[test]
    fn j_and_k_skip_today_and_a_press_on_it_selects_nothing() {
        let mut rt = runtime(true, None);
        let first = model::order(&rt.state.groups()).first().cloned();
        click(&mut rt, "today-line-1/number");
        assert_eq!(rt.state.selected, None);
        rt.key(KeyEvent { key: Key::Text("j".into()), mods: Mods::default() });
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.selected, first, "j lands on the queue's first row");
    }

    #[test]
    fn references_link_a_q_ref_to_its_row_a_handle_to_its_lead_and_a_pr_number_to_the_pr() {
        let mut rt = runtime(true, None);
        let found = links(&rt);
        for want in ["question:41", "lead:lead-retry", "https://github.com/example/tally/pull/412", "lead:lead-lint", "question:57"] {
            assert!(found.iter().any(|k| k == want), "missing {want}: {found:?}");
        }
        assert!(!found.iter().any(|k| k.contains("/pull/318")), "a done item's links are text: {found:?}");
        click(&mut rt, "question:41");
        assert_eq!(rt.state.selected, Some(Target::Question(41)));
        click(&mut rt, "https://github.com/example/tally/pull/412");
        assert_eq!(rt.take_url_requests(), ["https://github.com/example/tally/pull/412"]);
        click(&mut rt, "lead:lead-lint");
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-lint".into())));
    }

    #[test]
    fn references_in_inline_code_link_and_open_as_in_prose() {
        let mut rt = runtime(false, None);
        rt.state.chief_pane.chat.as_mut().expect("the fixture's chief").todos = serde_json::from_value(serde_json::json!([
            {"content": "Answer `q41`, then merge `#412`", "status": "in_progress", "active_form": "Ask `@tally-lint` first"}
        ]))
        .unwrap();
        rt.frame(1.0 / 60.0);
        let found = links(&rt);
        for want in ["question:41", "https://github.com/example/tally/pull/412", "lead:lead-lint"] {
            assert!(found.iter().any(|k| k == want), "missing {want}: {found:?}");
        }
        click(&mut rt, "question:41");
        assert_eq!(rt.state.selected, Some(Target::Question(41)));
        click(&mut rt, "https://github.com/example/tally/pull/412");
        assert_eq!(rt.take_url_requests(), ["https://github.com/example/tally/pull/412"]);
        click(&mut rt, "lead:lead-lint");
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-lint".into())));
    }

    #[test]
    fn compact_references_and_ticket_keys_link_in_today_as_in_the_chat() {
        let mut rt = runtime(false, None);
        rt.state.chief_pane.chat.as_mut().expect("the fixture's chief").todos = serde_json::from_value(serde_json::json!([
            {"content": "Merge tally#413 for TLY-1432", "status": "in_progress", "active_form": "Then https://github.com/o/r/pull/9"}
        ]))
        .unwrap();
        rt.frame(1.0 / 60.0);
        let found = links(&rt);
        for want in ["https://github.com/example/tally/pull/413", "copy:TLY-1432", "https://github.com/o/r/pull/9"] {
            assert!(found.iter().any(|k| k == want), "missing {want}: {found:?}");
        }
        click(&mut rt, "https://github.com/example/tally/pull/413");
        click(&mut rt, "https://github.com/o/r/pull/9");
        assert_eq!(rt.take_url_requests(), ["https://github.com/example/tally/pull/413", "https://github.com/o/r/pull/9"]);
        assert_eq!(rt.state.selected, None, "opening a link selects no row");
    }

    #[test]
    fn a_right_click_on_a_today_link_offers_its_copy_menu() {
        let mut rt = runtime(true, None);
        let board = rune::clipboard::memory();
        rt.use_clipboard(&board);
        let (x, y) = rt.find("question:41").expect("q41 links");
        rt.pointer_move(x, y);
        rt.frame(1.0 / 60.0);
        rt.secondary_down(x, y);
        rt.secondary_up(x, y);
        rt.frame(1.0 / 60.0);
        rt.resolve_popup(Some("0")).unwrap_or_else(|why| panic!("no menu on q41: {why:?}"));
        rt.frame(1.0 / 60.0);
        assert_eq!(board.text().map(|t| t.to_string()).as_deref(), Some("q41"));
        assert_eq!(rt.state.selected, None, "a right-click selects no row");
    }

    fn drag(rt: &mut rune::Runtime<State>, from: &str, to: &str) {
        let rect = |rt: &rune::Runtime<State>, text: &str| {
            rt.elements()
                .into_iter()
                .find(|e| e.path.contains("today/") && e.text.as_deref().is_some_and(|t| t.contains(text)))
                .unwrap_or_else(|| panic!("no {text:?} in Today"))
                .rect
        };
        let (a, b) = (rect(rt, from), rect(rt, to));
        let (start, end) = ((a[0] + 1.0, a[1] + 3.0), (b[0] + b[2] - 1.0, b[1] + b[3] - 3.0));
        rt.pointer_move(start.0, start.1);
        rt.frame(1.0 / 60.0);
        rt.pointer_down(start.0, start.1);
        rt.frame(1.0 / 60.0);
        rt.pointer_move((start.0 + end.0) / 2.0, (start.1 + end.1) / 2.0);
        rt.frame(1.0 / 60.0);
        rt.pointer_move(end.0, end.1);
        rt.frame(1.0 / 60.0);
        rt.pointer_up(end.0, end.1);
        rt.frame(1.0 / 60.0);
        rt.frame(1.0 / 60.0);
    }

    fn press_quote(rt: &mut rune::Runtime<State>) {
        let quote = rt.elements().into_iter().find(|e| e.key.as_deref() == Some("chief-quote")).expect("Quote over the selection").rect;
        let (x, y) = (quote[0] + quote[2] / 2.0, quote[1] + quote[3] / 2.0);
        rt.pointer_move(x, y);
        rt.frame(1.0 / 60.0);
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(1.0 / 60.0);
    }

    #[test]
    fn a_today_selection_on_home_quotes_into_the_composer_beside_it() {
        let mut rt = runtime(true, None);
        drag(&mut rt, "Accept the 5-attempt", "Accept the 5-attempt");
        press_quote(&mut rt);
        let text = rt.state.composer.text.clone();
        assert!(text.starts_with("About @chief (Today):\n\n> Accept the 5-attempt cap"), "{text:?}");
        assert!(rt.state.composer.focused, "the composer takes the cursor");
        assert_eq!(rt.state.selected, None, "home stays home");
        assert_eq!(rt.state.quote_offer, None, "the offer goes once used");
    }

    #[test]
    fn a_selection_runs_across_todays_items_and_quotes_to_the_chief_headed_as_today() {
        let mut rt = runtime(true, Some(Target::Lead("lead-lint".into())));
        drag(&mut rt, "Accept the 5-attempt", "Get the lint rule");
        let selected = rt.selected_text().unwrap_or_default();
        assert!(selected.contains("Accept the 5-attempt") && selected.contains("Get the lint rule"), "{selected:?}");
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-lint".into())), "a drag presses nothing");
        press_quote(&mut rt);
        let text = rt.state.composer.text.clone();
        assert!(text.starts_with("About @chief (Today):\n\n> Accept the 5-attempt cap"), "{text:?}");
        assert!(text.contains("> Get the lint rule"), "{text:?}");
        assert!(rt.state.chief_open && rt.state.composer.focused, "the chief slides in over the sheet");
    }

    #[test]
    fn a_today_offer_goes_when_today_empties() {
        let mut rt = runtime(true, None);
        drag(&mut rt, "Accept the 5-attempt", "Accept the 5-attempt");
        assert!(rt.state.quote_offer.is_some());
        rt.state.chief_pane.chat.as_mut().expect("the fixture's chief").todos.clear();
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.quote_offer, None);
    }

    #[test]
    fn a_q_ref_is_text_once_its_question_leaves_the_queue() {
        let mut rt = runtime(true, Some(Target::Question(41)));
        assert!(links(&rt).iter().any(|k| k == "question:41"));
        rt.state.accept(&mut rune::Tx::default());
        rt.frame(1.0 / 60.0);
        assert!(!links(&rt).iter().any(|k| k == "question:41"));
    }
}
