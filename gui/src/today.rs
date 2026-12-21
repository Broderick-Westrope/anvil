//! Brodie's Today: the chief session's todo list, drawn at the top of the queue column. Open
//! items keep the chief's order and are numbered; completed ones sink to the foot unnumbered. An
//! open item that mentions a queue row (its `@handle`, its `q<id>`, or a PR in its lead's
//! changes) puts its number on that row, the priority cue.

use std::collections::{BTreeMap, BTreeSet};

use rune_kit::TextLink;

use crate::api::{Lead, Todo};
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
    let numbers: Vec<i64> = pr_numbers(text).map(|(_, number, _)| number).collect();
    prs.into_iter().any(|pr| numbers.contains(&pr.number) || names_url(text, &pr.url))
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

/// Each `q<id>` in `text` that stands alone as a word, with its byte range.
fn q_refs(text: &str) -> impl Iterator<Item = (std::ops::Range<usize>, i64)> + '_ {
    text.match_indices('q').filter_map(|(at, _)| {
        if text[..at].chars().next_back().is_some_and(|c| c.is_ascii_alphanumeric() || c == '_') {
            return None;
        }
        digits_at(text, at + 1).map(|(end, id)| (at..end, id))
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

/// What Today's references can link to: the questions showing in the queue, and the PRs of open
/// leads by number.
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

/// Links in a plain run of a Today item: `q<id>` to a question showing in the queue, and a bare
/// `#N` to the one open lead's PR with that number.
pub fn links(run: &str, targets: &Targets) -> Vec<TextLink> {
    let questions = q_refs(run).filter(|(_, id)| targets.questions.contains(id)).map(|(range, id)| (range, format!("{QUESTION}{id}")));
    let prs = pr_numbers(run).filter(|(_, _, bare)| *bare).filter_map(|(range, number, _)| match targets.prs.get(&number) {
        Some(urls) if urls.len() == 1 => urls.first().map(|url| (range, url.clone())),
        _ => None,
    });
    let mut found: Vec<_> = questions.chain(prs).collect();
    found.sort_by_key(|(range, _)| range.start);
    found.into_iter().map(|(range, target)| TextLink::new(range, target)).collect()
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
    fn q_refs_link_to_showing_questions_and_bare_pr_numbers_to_one_open_leads_pr() {
        let (model, groups) = queue();
        let targets = Targets::new(&groups, &model);
        assert!(targets.questions.contains(&41) && targets.questions.contains(&57));
        let run = "q41 then #412, not q99, #231x, tally#412, q41b or #7";
        let want = vec![TextLink::new(0..3, format!("{QUESTION}41")), TextLink::new(9..13, "https://github.com/example/tally/pull/412")];
        assert_eq!(links(run, &targets), want);
        let mut twice = targets.clone();
        twice.prs.entry(412).or_default().insert("https://github.com/example/ferry/pull/412".into());
        assert_eq!(links("#412", &twice), vec![], "a number two leads' PRs share stays text");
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
            rt.state.chat.as_mut().expect("the fixture's chief").todos = crate::fixture::today();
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
    fn a_q_ref_is_text_once_its_question_leaves_the_queue() {
        let mut rt = runtime(true, Some(Target::Question(41)));
        assert!(links(&rt).iter().any(|k| k == "question:41"));
        rt.state.accept(&mut rune::Tx::default());
        rt.frame(1.0 / 60.0);
        assert!(!links(&rt).iter().any(|k| k == "question:41"));
    }
}
