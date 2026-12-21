//! Links in rendered Markdown: web links open in the browser, a known lead's handle (`@handle`,
//! or the handle as inline code) opens that lead's sheet, closed leads included, and a path to
//! something that exists opens in its default app. Unknown handles and missing paths stay text.

use std::collections::BTreeMap;
use std::hash::{Hash, Hasher};
use std::path::{Path, PathBuf};
use std::rc::Rc;

use rune::Tx;
use rune_kit::TextLink;

use crate::app::State;
use crate::model::Target;
use crate::paths::{FILE, Opening, existing, file_name, how_to_open, path_of};

pub const LEAD: &str = "lead:";
/// A ticket key in a lead's text: a click or its menu copies it.
pub const COPY: &str = "copy:";

/// What links resolve against: known handles, and the home folder `~/` paths expand to.
/// `version` changes when either does or when `State::files_epoch` moves, so caches keyed on it
/// relink paths to files made since.
#[derive(Clone, Debug, Default, PartialEq)]
pub struct Linking {
    pub by_handle: BTreeMap<String, String>,
    pub home_dir: PathBuf,
    pub version: u64,
}

impl Linking {
    pub fn new(pairs: impl IntoIterator<Item = (String, String)>, home_dir: PathBuf, files_epoch: u64) -> Linking {
        let mut by_handle = BTreeMap::new();
        for (handle, id) in pairs {
            let handle = handle.trim_start_matches('@').to_string();
            if !handle.is_empty() {
                by_handle.entry(handle).or_insert(id);
            }
        }
        let mut hasher = std::collections::hash_map::DefaultHasher::new();
        (&by_handle, &home_dir, files_epoch).hash(&mut hasher);
        Linking { by_handle, home_dir, version: hasher.finish() }
    }

    fn target(&self, handle: &str) -> Option<String> {
        self.by_handle.get(handle).map(|id| format!("{LEAD}{id}"))
    }
}

fn handle_char(c: char) -> bool {
    c.is_ascii_alphanumeric() || c == '-' || c == '_' || c == '.'
}

pub fn mentions(run: &str, handles: &Linking) -> Vec<TextLink> {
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

pub fn code(code: &str, handles: &Linking) -> Option<String> {
    handles.target(code.trim().trim_start_matches('@'))
}

/// Standards that are written like ticket keys (`SHA-256`, `ISO-8601`), never linked.
const NOT_TICKETS: &[&str] = &["SHA", "ISO", "RFC", "UTF", "MP3", "IEEE", "ECMA", "PEP"];

/// Whether `word` is a ticket key (`EN-14654`): 2 to 10 capitals and digits starting with a
/// capital, a hyphen, then two or more digits. A commit hash isn't linked, since a double-click
/// already selects one whole.
pub fn is_ticket(word: &str) -> bool {
    let Some((key, number)) = word.split_once('-') else { return false };
    (2..=10).contains(&key.len())
        && key.starts_with(|c: char| c.is_ascii_uppercase())
        && key.bytes().all(|b| b.is_ascii_uppercase() || b.is_ascii_digit())
        && !NOT_TICKETS.contains(&key)
        && number.len() >= 2
        && number.bytes().all(|b| b.is_ascii_digit())
}

/// Ticket keys in a plain text run, linked to copy themselves. Words inside a path or URL (a
/// token with a `/`) or overlapping a `taken` range (another link) are left to those.
pub fn ids(run: &str, taken: &[std::ops::Range<usize>]) -> Vec<TextLink> {
    let mut out = Vec::new();
    let word_char = |c: char| c.is_ascii_alphanumeric() || c == '-';
    let mut token = 0;
    for part in run.split_inclusive(char::is_whitespace) {
        if !part.contains('/') {
            let mut chars = part.char_indices().peekable();
            while let Some((start, c)) = chars.next() {
                if !word_char(c) {
                    continue;
                }
                let mut end = start + c.len_utf8();
                while let Some(&(at, next)) = chars.peek().filter(|(_, next)| word_char(*next)) {
                    end = at + next.len_utf8();
                    chars.next();
                }
                let word = part[start..end].trim_end_matches('-');
                let range = token + start..token + start + word.len();
                if is_ticket(word) && !taken.iter().any(|t| t.start < range.end && range.start < t.end) {
                    out.push(TextLink::new(range, format!("{COPY}{word}")));
                }
            }
        }
        token += part.len();
    }
    out
}

/// Inline code that is a ticket key, linked to copy itself.
pub fn code_id(code: &str) -> Option<String> {
    let code = code.trim();
    is_ticket(code).then(|| format!("{COPY}{code}"))
}

#[derive(Clone, Debug, PartialEq)]
pub enum Destination {
    Web(String),
    Lead(String),
    File(PathBuf),
    Copy(String),
    Refused,
}

pub fn follow(url: &str, home: &Path) -> Destination {
    if let Some(id) = url.strip_prefix(LEAD) {
        return Destination::Lead(id.to_string());
    }
    if let Some(id) = url.strip_prefix(COPY) {
        return Destination::Copy(id.to_string());
    }
    let lower = url.to_ascii_lowercase();
    if lower.starts_with("https://") || lower.starts_with("http://") {
        return Destination::Web(url.to_string());
    }
    let written = path_of(url).unwrap_or_else(|| url.to_string());
    match existing(&written, home) {
        Some(path) => Destination::File(path),
        None => Destination::Refused,
    }
}

pub type Shared = Rc<Linking>;

impl State {
    pub fn linking(&self) -> Shared {
        self.linking.clone()
    }

    pub fn index_links(&mut self) {
        let open = self.model.leads().map(|l| (l.handle.clone(), l.session_id.clone()));
        let closed = self.home.leads.iter().chain(&self.home.known).map(|l| (l.handle.clone(), l.session_id.clone()));
        let fresh = Linking::new(open.chain(closed).collect::<Vec<_>>(), self.home_dir.clone(), self.files_epoch);
        if fresh != *self.linking {
            self.linking = Rc::new(fresh);
        }
    }

    /// Relinks paths on the next draw, for files made while Brodie was elsewhere.
    pub fn look_at_files_again(&mut self) {
        self.files_epoch += 1;
        self.index_links();
    }

    pub fn follow_link(&mut self, url: &str, tx: &mut Tx) {
        match follow(url, &self.linking.home_dir) {
            Destination::Web(url) => {
                if self.actions.withheld(&url) {
                    return;
                }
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
            Destination::Copy(id) => self.copy(&id, tx),
            Destination::File(path) => self.open_file(&path, tx.clock()),
            Destination::Refused if url.starts_with(FILE) => {
                let path = path_of(url).unwrap_or_default();
                self.actions.say(format!("{} isn't there any more", file_name(Path::new(&path))), self.clock)
            }
            Destination::Refused => self.actions.say(format!("Can't open {url}"), self.clock),
        }
    }

    pub fn open_file(&mut self, path: &Path, clock: f64) {
        let name = file_name(path);
        let Ok(real) = std::fs::canonicalize(path) else {
            self.actions.say(format!("{name} isn't there any more"), clock);
            return;
        };
        if existing(&real.display().to_string(), &self.linking.home_dir).is_none() {
            self.actions.say(format!("{name} leads somewhere the GUI doesn't open files from"), clock);
            return;
        }
        let how = how_to_open(&real);
        if !self.actions.open_file(&real, how == Opening::Reveal) {
            self.actions.say(format!("Couldn't open {name}"), clock);
        } else if how == Opening::Reveal {
            self.actions.say(format!("Showing {name} in Finder, since only text, source, images and HTML open from a link"), clock);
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

    fn handles() -> Linking {
        Linking::new(
            [("gui-v1-single-chief".to_string(), "s1".to_string()), ("@tally-lint".to_string(), "s2".to_string())],
            PathBuf::new(),
            0,
        )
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
    fn ticket_keys_link_to_copy_themselves() {
        let run = "Fixed EN-14654 in 4be1c0d (and AB12-99), not UTF-8, SHA-256, ISO-8601, 2026-12-21, X-11 or en-12.";
        let want = |word: &str| {
            let at = run.find(word).unwrap();
            TextLink::new(at..at + word.len(), format!("{COPY}{word}"))
        };
        assert_eq!(ids(run, &[]), [want("EN-14654"), want("AB12-99")]);
        assert_eq!(ids("EN-14654.", &[]), [TextLink::new(0..8, "copy:EN-14654")]);
        let quoted = "\u{201c}EN-14654\u{201d} and fix\u{2014}EN-15";
        let words: Vec<_> = ["EN-14654", "EN-15"].iter().map(|w| (quoted.find(w).unwrap(), w.len())).collect();
        let links: Vec<_> =
            words.iter().map(|&(at, len)| TextLink::new(at..at + len, format!("{COPY}{}", &quoted[at..at + len]))).collect();
        assert_eq!(ids(quoted, &[]), links, "offsets are bytes, past multibyte punctuation");
        assert!(ids("https://linear.app/t/issue/EN-14654 and /tmp/EN-14654.md", &[]).is_empty(), "URLs and paths keep their own links");
        assert!(ids("see Plan EN-1234 notes.md", std::slice::from_ref(&(4..25))).is_empty(), "a link already there wins");
        assert_eq!(code_id(" EN-14654 "), Some("copy:EN-14654".to_string()));
        assert_eq!(code_id("4be1c0d"), None);
        assert_eq!(follow("copy:EN-14654", Path::new("/")), Destination::Copy("EN-14654".into()));
    }

    #[test]
    fn links_open_the_web_a_lead_or_a_file_and_nothing_else() {
        let home = tempfile::tempdir().unwrap();
        let doc = home.path().join("plan.md");
        std::fs::write(&doc, "# Plan").unwrap();
        let at = |url: &str| follow(url, home.path());
        assert_eq!(at("https://github.com/x/y/pull/1"), Destination::Web("https://github.com/x/y/pull/1".into()));
        assert_eq!(at("lead:s1"), Destination::Lead("s1".into()));
        let file = format!("{FILE}{}", doc.display());
        assert_eq!(at(&file), Destination::File(doc.clone()));
        assert_eq!(at(&doc.display().to_string()), Destination::File(doc.clone()), "a written link to a path");
        assert_eq!(at("~/plan.md"), Destination::File(doc.clone()));
        let spaced = home.path().join("My Docs/plan.md");
        std::fs::create_dir_all(spaced.parent().unwrap()).unwrap();
        std::fs::write(&spaced, "x").unwrap();
        let encoded = format!("{FILE}{}", spaced.display()).replace(' ', "%20");
        assert_eq!(at(&encoded), Destination::File(spaced), "a written file:// link may be percent-encoded");
        assert_eq!(at(&format!("{FILE}{}/gone.md", home.path().display())), Destination::Refused, "a file that isn't there");
        assert_eq!(at(&format!("{}:12", doc.display())), Destination::File(doc.clone()), "a line suffix");
        assert_eq!(at("javascript:alert(1)"), Destination::Refused);
        assert_eq!(at("mailto:a@b.c?body=x"), Destination::Refused, "a lead's text never drafts mail");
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
            files: Vec::new(),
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
    fn a_path_that_exists_opens_in_its_app_and_a_program_is_shown_in_finder() {
        let dir = tempfile::tempdir().unwrap();
        let (doc, script) = (dir.path().join("plan.md"), dir.path().join("run.sh"));
        std::fs::write(&doc, "# Plan").unwrap();
        std::fs::write(&script, "echo").unwrap();
        let mut rt = runtime();
        let text = format!("Plan at {}, script `{}`, and /nowhere/at/all.md.", doc.display(), script.display());
        say(&mut rt, "x3", Role::Chief, &text);
        let (doc_link, script_link) = (format!("{}{}", super::FILE, doc.display()), format!("{}{}", super::FILE, script.display()));
        let found = links(&rt);
        assert!(found.contains(&doc_link) && found.contains(&script_link), "{found:?}");
        assert!(!found.iter().any(|k| k.contains("nowhere")), "a missing path stays text: {found:?}");
        click(&mut rt, &doc_link);
        click(&mut rt, &script_link);
        let real = |p: &std::path::Path| std::fs::canonicalize(p).unwrap().display().to_string();
        let want = [format!("/usr/bin/open -- {}", real(&doc)), format!("/usr/bin/open -R -- {}", real(&script))];
        assert_eq!(rt.state.actions.launched(), want, "the script is shown in Finder, not run");
        std::fs::remove_file(&doc).unwrap();
        click(&mut rt, &doc_link);
        assert_eq!(rt.state.actions.notice().map(|t| t.text()).as_deref(), Some("plan.md isn't there any more"));
        assert_eq!(rt.state.actions.launched().len(), 2);
    }

    #[test]
    fn an_html_mock_opens_in_its_default_app() {
        let dir = tempfile::tempdir().unwrap();
        let mock = dir.path().join("mock.html");
        std::fs::write(&mock, "<!DOCTYPE html>\n<html><body>mock</body></html>").unwrap();
        let mut rt = runtime();
        say(&mut rt, "x4", Role::Chief, &format!("Mock at {}.", mock.display()));
        let link = format!("{}{}", super::FILE, mock.display());
        assert!(links(&rt).contains(&link));
        click(&mut rt, &link);
        let real = std::fs::canonicalize(&mock).unwrap();
        assert_eq!(rt.state.actions.launched(), [format!("/usr/bin/open -- {}", real.display())]);
    }

    #[test]
    fn home_paths_in_parentheses_link_rather_than_strike_through() {
        let home = tempfile::tempdir().unwrap();
        let dir = home.path().join("plans");
        std::fs::create_dir_all(&dir).unwrap();
        for doc in ["a.md", "b.md"] {
            std::fs::write(dir.join(doc), "x").unwrap();
        }
        let mut rt = runtime();
        rt.state.home_dir = home.path().to_path_buf();
        rt.state.index_links();
        say(&mut rt, "x4", Role::Chief, "Design (~/plans/a.md) and notes (~/plans/b.md).");
        let found = links(&rt);
        for doc in ["a.md", "b.md"] {
            let want = format!("{}{}", super::FILE, dir.join(doc).display());
            assert!(found.contains(&want), "missing {want}: {found:?}");
        }
    }

    #[cfg(unix)]
    #[test]
    fn a_symlink_is_judged_by_what_it_points_at() {
        let dir = tempfile::tempdir().unwrap();
        let (script, alias) = (dir.path().join("run.sh"), dir.path().join("notes.md"));
        std::fs::write(&script, "echo").unwrap();
        std::os::unix::fs::symlink(&script, &alias).unwrap();
        let mut rt = runtime();
        rt.state.open_file(&alias, 0.0);
        let real = std::fs::canonicalize(&script).unwrap();
        assert_eq!(rt.state.actions.launched(), [format!("/usr/bin/open -R -- {}", real.display())]);
        assert!(rt.take_url_requests().is_empty(), "files don't go through open_url");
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
