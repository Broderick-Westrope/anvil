//! Links in rendered Markdown: web links open in the browser, and a known lead's handle
//! (`@handle`, or the handle as inline code) opens that lead's sheet, closed leads included.
//! Unknown handles stay text.

use std::collections::BTreeMap;
use std::hash::{Hash, Hasher};
use std::rc::Rc;

use rune::Tx;
use rune_kit::TextLink;

use crate::app::State;
use crate::model::Target;

pub const LEAD: &str = "lead:";

#[derive(Clone, Debug, Default, PartialEq)]
pub struct Handles {
    pub by_handle: BTreeMap<String, String>,
    pub version: u64,
}

impl Handles {
    pub fn new(pairs: impl IntoIterator<Item = (String, String)>) -> Handles {
        let mut by_handle = BTreeMap::new();
        for (handle, id) in pairs {
            let handle = handle.trim_start_matches('@').to_string();
            if !handle.is_empty() {
                by_handle.entry(handle).or_insert(id);
            }
        }
        let mut hasher = std::collections::hash_map::DefaultHasher::new();
        by_handle.hash(&mut hasher);
        Handles { by_handle, version: hasher.finish() }
    }

    fn target(&self, handle: &str) -> Option<String> {
        self.by_handle.get(handle).map(|id| format!("{LEAD}{id}"))
    }
}

fn handle_char(c: char) -> bool {
    c.is_ascii_alphanumeric() || c == '-' || c == '_' || c == '.'
}

pub fn mentions(run: &str, handles: &Handles) -> Vec<TextLink> {
    let mut out = Vec::new();
    for (at, _) in run.match_indices('@') {
        if run[..at].chars().next_back().is_some_and(handle_char) {
            continue;
        }
        let rest = &run[at + 1..];
        let end = rest.find(|c: char| !handle_char(c)).unwrap_or(rest.len());
        let handle = rest[..end].trim_end_matches(['.', '-']);
        if let Some(target) = handles.target(handle) {
            out.push(TextLink::new(at..at + 1 + handle.len(), target));
        }
    }
    out
}

pub fn code(code: &str, handles: &Handles) -> Option<String> {
    handles.target(code.trim().trim_start_matches('@'))
}

#[derive(Clone, Debug, PartialEq)]
pub enum Destination {
    Web(String),
    Lead(String),
    Refused,
}

pub fn follow(url: &str) -> Destination {
    if let Some(id) = url.strip_prefix(LEAD) {
        return Destination::Lead(id.to_string());
    }
    let lower = url.to_ascii_lowercase();
    if lower.starts_with("https://") || lower.starts_with("http://") {
        return Destination::Web(url.to_string());
    }
    Destination::Refused
}

pub type Shared = Rc<Handles>;

impl State {
    pub fn handles(&self) -> Shared {
        self.handles.clone()
    }

    pub fn index_handles(&mut self) {
        let open = self.model.leads().map(|l| (l.handle.clone(), l.session_id.clone()));
        let closed = self.home.leads.iter().chain(&self.home.known).map(|l| (l.handle.clone(), l.session_id.clone()));
        let fresh = Handles::new(open.chain(closed).collect::<Vec<_>>());
        if fresh != *self.handles {
            self.handles = Rc::new(fresh);
        }
    }

    pub fn follow_link(&mut self, url: &str, tx: &mut Tx) {
        match follow(url) {
            Destination::Web(url) => {
                let opened = tx.open_url_then(&url, |s: &mut State, result, tx: &mut Tx| {
                    if let Err(why) = result {
                        s.actions.say(format!("Couldn't open the link: {why}"), tx.clock());
                    }
                });
                if let Err(why) = opened {
                    self.actions.say(format!("Couldn't open {url}: {why}"), tx.clock());
                }
            }
            Destination::Lead(id) => self.open_lead(&id),
            Destination::Refused => self.actions.say(format!("Can't open {url}"), self.clock),
        }
    }

    pub fn open_lead(&mut self, id: &str) {
        let row = self
            .groups()
            .into_iter()
            .flat_map(|g| g.items)
            .map(|item| item.target)
            .filter(|t| !matches!(t, Target::Handled(_)))
            .find(|t| self.lead_of(t).is_some_and(|l| l.session_id == id));
        let target = match row {
            Some(target) => target,
            None if self.home.lead(id).is_some() => Target::Closed(id.to_string()),
            None => {
                self.actions.say("That lead isn't open here", self.clock);
                return;
            }
        };
        self.open_row(target);
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn handles() -> Handles {
        Handles::new([("gui-v1-single-chief".to_string(), "s1".to_string()), ("@tally-lint".to_string(), "s2".to_string())])
    }

    #[test]
    fn only_known_handles_link() {
        let h = handles();
        let hits = mentions("Ask @gui-v1-single-chief. Then @nobody, or mail a@tally-lint and @tally-lint-", &h);
        assert_eq!(hits, [TextLink::new(4..24, "lead:s1"), TextLink::new(65..76, "lead:s2")]);
        assert!(mentions("@unknown and plain words", &h).is_empty());
        assert_eq!(code("tally-lint", &h).as_deref(), Some("lead:s2"));
        assert_eq!(code("@gui-v1-single-chief", &h).as_deref(), Some("lead:s1"));
        assert_eq!(code("cargo test", &h), None);
    }

    #[test]
    fn links_open_the_web_or_a_lead_and_nothing_else() {
        assert_eq!(follow("https://github.com/x/y/pull/1"), Destination::Web("https://github.com/x/y/pull/1".into()));
        assert_eq!(follow("lead:s1"), Destination::Lead("s1".into()));
        assert_eq!(follow("file:///etc/hosts"), Destination::Refused);
        assert_eq!(follow("javascript:alert(1)"), Destination::Refused);
        assert_eq!(follow("mailto:a@b.c?body=x"), Destination::Refused, "a lead's text never drafts mail");
    }
}

#[cfg(test)]
mod headless {
    use std::sync::mpsc;

    use rune::{App, Env};
    use serde_json::json;

    use crate::app::{State, spec};
    use crate::chat::{ChiefNews, Line, Role};
    use crate::model::{Target, Update};

    fn runtime() -> rune::Runtime<State> {
        let mut rt = crate::app::hooks(App::new(spec())).headless_runtime((1440.0, 900.0), Env::new(true, 2.0));
        rt.window_focus(true);
        rt.frame(0.0);
        rt
    }

    fn say(rt: &mut rune::Runtime<State>, id: &str, role: Role, text: &str) {
        let (tx, inbox) = mpsc::channel();
        rt.state.inbox = Some(inbox);
        let line = Line {
            id: id.into(),
            role,
            parts: vec![(0, text.into())],
            quote: None,
            at: crate::fixture::NOW,
            pending: false,
            finish: "end_turn".into(),
        };
        tx.send(Update::Chief { chief: "chief-topics".into(), news: ChiefNews::Line(line) }).unwrap();
        rt.frame(1.0 / 60.0);
        rt.update(|_: &mut State, tx: &mut rune::Tx| tx.scroll_into_view("chief-end"));
        for _ in 0..30 {
            rt.frame(1.0 / 60.0);
        }
    }

    fn links(rt: &rune::Runtime<State>) -> Vec<String> {
        rt.elements().into_iter().filter(|e| e.role == "link").filter_map(|e| e.key).collect()
    }

    fn click(rt: &mut rune::Runtime<State>, key: &str) {
        let (x, y) = rt.find(key).unwrap_or_else(|| panic!("no link {key}: {:?}", links(rt)));
        rt.pointer_move(x, y);
        rt.frame(1.0 / 60.0);
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(1.0 / 60.0);
    }

    #[test]
    fn web_links_open_in_the_browser_and_known_handles_open_their_lead() {
        let mut rt = runtime();
        say(
            &mut rt,
            "x1",
            Role::Chief,
            "See https://github.com/o/r/pull/9 and [Linear](https://linear.app/t/ENG-1). @tally-lint is done, `gate-owners` runs, @nobody and `cargo test` are text.",
        );
        let found: Vec<String> =
            rt.elements().into_iter().filter(|e| e.role == "link" && e.path.contains("chief-line-x1/")).filter_map(|e| e.key).collect();
        for want in ["https://github.com/o/r/pull/9", "https://linear.app/t/ENG-1", "lead:lead-lint", "lead:lead-gate"] {
            assert!(found.iter().any(|k| k == want), "missing {want}: {found:?}");
        }
        assert_eq!(found.iter().filter(|k| k.starts_with("lead:")).count(), 2, "unknown handles and other code stay text: {found:?}");
        click(&mut rt, "https://github.com/o/r/pull/9");
        assert_eq!(rt.take_url_requests(), ["https://github.com/o/r/pull/9"]);
        click(&mut rt, "lead:lead-lint");
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-lint".into())));
    }

    #[test]
    fn a_closed_lead_from_the_last_month_opens_read_only() {
        let mut rt = runtime();
        let old: crate::api::Lead = serde_json::from_value(json!({"session_id": "lead-v1", "chief_session_id": "chief-topics",
            "handle": "gui-v1-single-chief", "label": "GUI v1", "display_state": "closed", "closed_by": "user", "closed_at": crate::fixture::NOW - 5 * 86_400_000})).unwrap();
        let (tx, inbox) = mpsc::channel();
        rt.state.inbox = Some(inbox);
        tx.send(Update::Known(Ok(vec![old]))).unwrap();
        rt.frame(1.0 / 60.0);
        say(&mut rt, "x2", Role::You, "> Did @gui-v1-single-chief land?\n\nIt did, I think.");
        assert!(!rt.elements().iter().filter_map(|e| e.text.clone()).any(|t| t.starts_with("> ")), "a quote renders, not raw");
        assert!(rt.elements().iter().filter_map(|e| e.text.clone()).any(|t| t.contains("Did @gui-v1-single-chief land?")));
        click(&mut rt, "lead:lead-v1");
        assert_eq!(rt.state.selected, Some(Target::Closed("lead-v1".into())));
    }
}
