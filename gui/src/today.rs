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
