//! What Brodie has read of the chief's conversation. The `Mark` is the newest line read, kept per
//! window in the app's prefs; it holds the message's time as well as its ID so it still places
//! itself once the message leaves the window. A look freezes a copy of it that the "New since"
//! divider sits under until the next look. Reading follows `home::Seen`'s presence rule.

use std::collections::{BTreeMap, BTreeSet, HashMap};
use std::sync::OnceLock;
use std::sync::mpsc::{self, Sender};

use serde::{Deserialize, Serialize};

use crate::app::State;
use crate::chat::{self, Entry, Line, Role};
use crate::home::Seen;

pub(crate) const APP_ID: &str = "io.github.broderick-westrope.anvil";
const READ_KEY: &str = "chief_read";
const ASKS_SEEN_KEY: &str = "asks_seen";
const ASKS_MET_KEY: &str = "asks_met";

#[derive(Clone, Debug, Default, PartialEq, Serialize, Deserialize)]
pub struct Mark {
    pub chief: String,
    pub id: String,
    pub at: i64,
    pub read_at: i64,
}

/// Where a mark falls in the lines held, found once per pass: at its message while that is held,
/// else at the time it was written.
#[derive(Clone, Copy, Debug)]
enum Edge {
    At(usize),
    Time(i64),
}

impl Edge {
    fn of(mark: &Mark, lines: &[&Line]) -> Edge {
        match lines.iter().position(|line| line.id == mark.id) {
            Some(at) => Edge::At(at),
            None => Edge::Time(mark.at),
        }
    }

    fn passed_by(self, lines: &[&Line], at: usize) -> bool {
        match self {
            Edge::At(marked) => at > marked,
            Edge::Time(time) => lines[at].at > time,
        }
    }
}

fn places<'a>(lines: &[&'a Line]) -> HashMap<&'a str, usize> {
    lines.iter().enumerate().map(|(at, line)| (line.id.as_str(), at)).collect()
}

/// A line the mark may rest on: one the host has, and not a chief step still streaming.
fn settled(line: &Line) -> bool {
    !line.pending && !(line.role == Role::Chief && line.finish.is_empty())
}

#[derive(Clone, Debug, Default)]
pub struct Unread {
    pub mark: Option<Mark>,
    /// The mark when this look began (launch, home from a sheet, coming back, the chief slid in).
    pub look: Option<Mark>,
    /// Entries in view now, by their first message's ID.
    pub visible: BTreeSet<String>,
    pub seen: Seen,
    /// A look began: bring the divider into view once the conversation shows.
    pub reveal: bool,
    /// The chief whose conversation has loaded and had its first look.
    pub loaded: Option<String>,
}

pub fn unread<'a>(lines: &[&'a Line], mark: Option<&Mark>) -> Vec<&'a Line> {
    let edge = mark.map(|m| Edge::of(m, lines));
    let mut out = Vec::new();
    for (index, line) in lines.iter().enumerate() {
        if line.reply() && edge.is_none_or(|e| e.passed_by(lines, index)) {
            out.push(*line);
        }
    }
    out
}

pub fn divider_index(entries: &[Entry], lines: &[&Line], look: &Mark) -> Option<usize> {
    let (edge, places) = (Edge::of(look, lines), places(lines));
    entries.iter().position(|entry| places.get(entry.id()).is_some_and(|at| edge.passed_by(lines, *at)))
}

pub fn cut(lines: &[&Line], look: Option<&Mark>) -> Option<usize> {
    let edge = Edge::of(look?, lines);
    (0..lines.len()).find(|at| edge.passed_by(lines, *at))
}

pub fn saved() -> Option<Mark> {
    let raw: String = rune::prefs::Prefs::open(APP_ID).get(READ_KEY)?;
    serde_json::from_str(&raw).ok()
}

pub fn saved_asks_seen() -> BTreeSet<i64> {
    saved_ids(ASKS_SEEN_KEY)
}

pub fn saved_asks_met() -> BTreeSet<i64> {
    saved_ids(ASKS_MET_KEY)
}

fn saved_ids(key: &str) -> BTreeSet<i64> {
    let raw: Option<String> = rune::prefs::Prefs::open(APP_ID).get(key);
    raw.and_then(|raw| serde_json::from_str(&raw).ok()).unwrap_or_default()
}

fn save(mark: &Mark) {
    if let Ok(raw) = serde_json::to_string(mark) {
        write_pref(READ_KEY, raw);
    }
}

pub fn save_asks_seen(ids: &BTreeSet<i64>) {
    save_ids(ASKS_SEEN_KEY, ids);
}

pub fn save_asks_met(ids: &BTreeSet<i64>) {
    save_ids(ASKS_MET_KEY, ids);
}

fn save_ids(key: &'static str, ids: &BTreeSet<i64>) {
    if let Ok(raw) = serde_json::to_string(ids) {
        write_pref(key, raw);
    }
}

pub(crate) fn write_pref(key: &'static str, raw: String) {
    static WRITER: OnceLock<Option<Sender<(&'static str, String)>>> = OnceLock::new();
    let writer = WRITER.get_or_init(|| {
        let (tx, rx) = mpsc::channel::<(&'static str, String)>();
        std::thread::Builder::new()
            .name("anvil-gui-prefs".into())
            .spawn(move || {
                while let Ok(first) = rx.recv() {
                    let mut due = BTreeMap::from([first]);
                    due.extend(rx.try_iter());
                    let mut prefs = rune::prefs::Prefs::open(APP_ID);
                    for (key, raw) in due {
                        let _ = prefs.set(key, &raw);
                    }
                }
            })
            .ok()
            .map(|_| tx)
    });
    if let Some(writer) = writer {
        let _ = writer.send((key, raw));
    }
}

impl State {
    pub fn chief_shown(&self) -> bool {
        self.selected.is_none() || self.chief_open
    }

    fn lines(&self) -> Vec<&Line> {
        self.chief_pane.chat.iter().flat_map(|chat| chat.lines.iter()).collect()
    }

    fn mark(&self) -> Option<&Mark> {
        let chief = &self.chief_pane.chat.as_ref()?.chief;
        self.unread.mark.as_ref().filter(|m| &m.chief == chief)
    }

    pub fn unread_count(&self) -> usize {
        let Some(mark) = self.mark() else { return 0 };
        let lines = self.lines();
        let fresh: BTreeSet<&str> = unread(&lines, Some(mark)).into_iter().map(|line| line.id.as_str()).collect();
        let mut count = 0;
        let mut in_answer = false;
        for line in &lines {
            if line.role != Role::Chief {
                in_answer = false;
            } else if fresh.contains(line.id.as_str()) {
                count += usize::from(!in_answer);
                in_answer = true;
            }
        }
        count
    }

    pub fn entries(&self) -> Vec<Entry<'_>> {
        let Some(chat) = &self.chief_pane.chat else { return Vec::new() };
        chat::entries(&chat.lines, cut(&self.lines(), self.unread.look.as_ref()))
    }

    pub fn divider(&self) -> Option<(String, i64)> {
        let look = self.unread.look.as_ref()?;
        let entries = self.entries();
        let at = divider_index(&entries, &self.lines(), look)?.max(entries.len().saturating_sub(chat::SHOWN));
        Some((entries[at].id().to_string(), look.read_at))
    }

    pub fn new_look(&mut self) {
        self.unread.look = self.mark().cloned();
        self.unread.seen.restart();
        self.unread.reveal = true;
    }

    pub fn reveal_divider(&mut self, tx: &mut rune::Tx) {
        if !self.unread.reveal || !self.chief_shown() {
            return;
        }
        self.unread.reveal = false;
        if self.divider().is_some() {
            tx.scroll_key_to("chief-divider", 24.0);
        }
    }

    fn set_mark(&mut self, line: &Line, chief: String) {
        let mark = Mark { chief, id: line.id.clone(), at: line.at, read_at: self.wall() };
        if self.data_dir.is_some() {
            save(&mark);
        }
        self.unread.mark = Some(mark);
    }

    pub fn settle_read(&mut self) {
        let Some(chat) = &self.chief_pane.chat else { return };
        let empty = chat.snapshot && chat.leaf.is_none();
        let loaded = self.chief_pane.sync.listed.is_some() || empty || self.data_dir.is_none();
        if !loaded || self.unread.loaded.as_deref() == Some(chat.chief.as_str()) {
            return;
        }
        let chief = chat.chief.clone();
        self.unread.loaded = Some(chief.clone());
        if self.mark().is_none() {
            match chat.lines.iter().rev().find(|line| settled(line)).cloned() {
                Some(newest) => self.set_mark(&newest, chief),
                None => {
                    let start = Line {
                        id: String::new(),
                        role: Role::Chief,
                        parts: Vec::new(),
                        quote: None,
                        at: self.wall(),
                        pending: false,
                        finish: String::new(),
                        files: Vec::new(),
                        compacted: None,
                    };
                    self.set_mark(&start, chief);
                }
            }
        }
        self.new_look();
    }

    pub fn read_all(&mut self) {
        let Some(chat) = &self.chief_pane.chat else { return };
        let chief = chat.chief.clone();
        if let Some(newest) = chat.lines.iter().rev().find(|line| settled(line)).cloned() {
            self.set_mark(&newest, chief);
        }
        self.unread.look = None;
    }

    pub fn mark_read(&mut self) {
        let Some(chief) = self.chief_pane.chat.as_ref().map(|chat| chat.chief.clone()) else { return };
        let looking =
            self.present() && !self.overlays.any_open() && self.chief_shown() && self.unread.loaded.as_deref() == Some(chief.as_str());
        if !looking {
            self.unread.seen.tick(None, self.clock);
            return;
        }
        let edge = self.mark().map(|m| Edge::of(m, &self.lines()));
        let entries = self.entries();
        let lines: Vec<&Line> = self.chief_pane.chat.iter().flat_map(|chat| chat.lines.iter()).collect();
        let places = places(&lines);
        let newest = lines.last().map(|line| line.id.as_str()).unwrap_or_default();
        let readable: Vec<(String, usize)> = entries
            .iter()
            .filter(|entry| !matches!(entry, Entry::Line(line) if line.pending))
            .filter(|entry| entry.whole() || entry.last() != newest)
            .filter(|entry| self.unread.visible.contains(entry.id()))
            .filter_map(|entry| places.get(entry.last()).map(|at| (entry.id().to_string(), *at)))
            .filter(|(_, at)| edge.is_none_or(|e| e.passed_by(&lines, *at)))
            .collect();
        let watched = readable.iter().map(|(_, at)| (lines[*at].id.clone(), lines[*at].at)).collect();
        let held: BTreeSet<&str> = places.keys().copied().collect();
        self.unread.seen.prune(|id| held.contains(id));
        let read = self.unread.seen.tick(Some(watched), self.clock);
        let Some((_, at)) = readable.iter().rev().find(|(_, at)| read.iter().any(|(r, _)| *r == lines[*at].id)) else { return };
        let newest = lines[*at].clone();
        self.set_mark(&newest, chief);
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::chat::Role;

    fn line(id: &str, role: Role, text: &str, at: i64) -> Line {
        Line {
            id: id.into(),
            role,
            parts: vec![(0, text.into())],
            quote: None,
            at,
            pending: false,
            finish: String::new(),
            files: Vec::new(),
            compacted: None,
        }
    }

    fn mark(id: &str, at: i64) -> Mark {
        Mark { chief: "c".into(), id: id.into(), at, read_at: 0 }
    }

    #[test]
    fn replies_after_the_mark_are_unread_and_the_divider_sits_above_the_first_new_line() {
        let held = [
            line("u1", Role::You, "go", 1),
            line("r1", Role::Chief, "Started.", 2),
            line("n1", Role::Notice(1), "", 3),
            line("r2", Role::Chief, "Main is red.", 4),
            line("u2", Role::You, "thanks", 5),
            line("r3", Role::Chief, "", 6),
        ];
        let lines: Vec<&Line> = held.iter().collect();
        let ids = |list: Vec<&Line>| list.into_iter().map(|l| l.id.clone()).collect::<Vec<_>>();
        assert_eq!(ids(unread(&lines, Some(&mark("r1", 2)))), ["r2"], "prompts and empty steps never count");
        let mut chat = crate::chat::Chat::new("c");
        chat.lines = held.iter().cloned().collect();
        let entries = crate::chat::entries(&chat.lines, None);
        let at = |m: Mark| divider_index(&entries, &lines, &m).map(|i| entries[i].id().to_string());
        assert_eq!(at(mark("r1", 2)).as_deref(), Some("r2"), "a wake that wrote text: the divider sits over its reply");
        assert_eq!(at(mark("r2", 4)).as_deref(), Some("u2"), "anything after the mark starts the new part");
        assert_eq!(at(mark("u2", 5)), None, "nothing drawn after it");
        assert_eq!(ids(unread(&lines, Some(&mark("gone", 3)))), ["r2"], "a mark whose message left goes by time");
    }
}

#[cfg(test)]
mod headless {
    use std::sync::mpsc;

    use rune::{App, Env, Key, KeyEvent, Mods};

    use crate::app::{State, spec};
    use crate::chat::{ChiefNews, Line, Role};
    use crate::model::{Target, Update};

    fn runtime(selected: Option<Target>, focused: bool) -> rune::Runtime<State> {
        let mut rt = crate::app::hooks(App::new(spec())).headless_runtime((1440.0, 900.0), Env::new(true, 2.0));
        rt.window_focus(focused);
        rt.update(|s: &mut State, _: &mut rune::Tx| s.select(selected));
        rt.frame(0.0);
        rt
    }

    fn step(rt: &mut rune::Runtime<State>, seconds: f64) {
        for _ in 0..(seconds * 4.0) as usize {
            rt.frame(0.25);
        }
    }

    fn reply(rt: &mut rune::Runtime<State>, id: &str, text: &str) {
        let (tx, inbox) = mpsc::channel();
        rt.state.inbox = Some(inbox);
        let line = Line {
            id: id.into(),
            role: Role::Chief,
            parts: vec![(0, text.into())],
            quote: None,
            at: crate::fixture::NOW,
            pending: false,
            finish: "end_turn".into(),
            files: Vec::new(),
            compacted: None,
        };
        tx.send(Update::Chief { chief: "chief-topics".into(), news: ChiefNews::Line(line) }).unwrap();
        rt.frame(1.0 / 60.0);
    }

    fn marked(rt: &rune::Runtime<State>) -> String {
        rt.state.unread.mark.as_ref().map(|m| m.id.clone()).unwrap_or_default()
    }

    #[test]
    fn home_on_screen_while_present_reads_the_new_replies_after_a_second() {
        let mut rt = runtime(None, true);
        assert_eq!(rt.state.unread_count(), 2);
        assert!(rt.find("chief-divider").is_some(), "the divider over what came since 09:00");
        rt.frame(0.5);
        assert_eq!(marked(&rt), "c2", "not before a second");
        step(&mut rt, 1.5);
        assert_eq!(marked(&rt), "c8", "the look opens with the divider at the top, and all that came since fits under it");
        let (x, y) = rt.find("chief-msgs").unwrap();
        rt.pointer_move(x, y);
        rt.wheel(x, y, -5000.0);
        step(&mut rt, 2.0);
        assert_eq!(marked(&rt), "c8", "scrolled to: read");
        assert_eq!(rt.state.unread_count(), 0);
        assert!(rt.find("chief-divider").is_some(), "the divider stays for this look");
        rt.update(|s: &mut State, _: &mut rune::Tx| s.select(Some(Target::Question(41))));
        rt.frame(0.1);
        rt.update(|s: &mut State, _: &mut rune::Tx| s.go_home());
        rt.frame(0.1);
        assert!(rt.find("chief-divider").is_none(), "a new look: nothing came since");
    }

    #[test]
    fn a_new_look_opens_at_the_divider() {
        let mut rt = runtime(Some(Target::Question(41)), true);
        let (tx, inbox) = mpsc::channel();
        rt.state.inbox = Some(inbox);
        for n in 0..30 {
            let line = Line {
                id: format!("x{n}"),
                role: Role::Chief,
                parts: vec![(0, format!("Reply {n}\n\nwith a second paragraph to take room"))],
                quote: None,
                at: crate::fixture::NOW,
                pending: false,
                finish: "end_turn".into(),
                files: Vec::new(),
                compacted: None,
            };
            tx.send(Update::Chief { chief: "chief-topics".into(), news: ChiefNews::Line(line) }).unwrap();
        }
        rt.frame(0.1);
        rt.update(|s: &mut State, _: &mut rune::Tx| s.go_home());
        for _ in 0..30 {
            rt.frame(1.0 / 60.0);
        }
        let (_, divider_y) = rt.find("chief-divider").unwrap();
        let top = rt.elements().into_iter().find(|e| e.key.as_deref() == Some("chief-msgs")).map(|e| e.rect[1]).unwrap();
        assert!(divider_y > top + 20.0 && divider_y < top + 60.0, "divider at {divider_y}, view top at {top}");
    }

    #[test]
    fn home_in_the_background_reads_nothing() {
        let mut rt = runtime(None, false);
        step(&mut rt, 3.0);
        assert_eq!(marked(&rt), "c2");
        rt.window_focus(true);
        rt.state.presence.input_at = crate::fixture::NOW - crate::home::IDLE - 1;
        step(&mut rt, 3.0);
        assert_eq!(marked(&rt), "c2", "focused with nobody at it");
    }

    #[test]
    fn a_reply_that_lands_behind_a_sheet_counts_on_the_wordmark_until_the_chief_slides_in() {
        let mut rt = runtime(Some(Target::Question(41)), true);
        step(&mut rt, 2.0);
        assert_eq!(marked(&rt), "c2", "the sheet covers the conversation");
        reply(&mut rt, "c10", "Main's CI is red since 10:40.");
        rt.frame(0.1);
        assert_eq!(rt.state.unread_count(), 2, "c5 and c8, then c10 runs on from c8 with nothing between");
        assert!(rt.find("wordmark/unread").is_some(), "the home entry counts them");
        assert!(rt.elements().iter().any(|e| e.label.as_deref() == Some("Home, 2 unread from the chief")));
        rt.key(KeyEvent { key: Key::Text("\\".into()), mods: Mods::default() });
        step(&mut rt, 1.0);
        let (x, y) = rt.find("chief-pane/chief-msgs").unwrap();
        rt.pointer_move(x, y);
        rt.wheel(x, y, -20000.0);
        step(&mut rt, 2.0);
        assert_eq!(marked(&rt), "c10");
        assert!(rt.find("wordmark/unread").is_none());
    }

    #[test]
    fn the_palette_over_home_keeps_replies_unread() {
        let mut rt = runtime(None, true);
        rt.update(|s: &mut State, _: &mut rune::Tx| s.toggle_palette());
        step(&mut rt, 2.0);
        assert_eq!(marked(&rt), "c2");
    }

    #[test]
    fn a_wake_that_wrote_text_gets_the_divider_and_sending_clears_it() {
        let mut rt = runtime(None, true);
        rt.state.unread.mark = Some(super::Mark { chief: "chief-topics".into(), id: "c8".into(), at: 0, read_at: 0 });
        rt.update(|s: &mut State, _: &mut rune::Tx| s.new_look());
        rt.frame(0.1);
        assert!(rt.find("chief-divider").is_none(), "nothing since c8");
        let (tx, inbox) = mpsc::channel();
        rt.state.inbox = Some(inbox);
        let notice = Line {
            id: "n9".into(),
            role: Role::Notice(1),
            parts: vec![],
            quote: None,
            at: 0,
            pending: false,
            finish: String::new(),
            files: Vec::new(),
            compacted: None,
        };
        tx.send(Update::Chief { chief: "chief-topics".into(), news: ChiefNews::Line(notice) }).unwrap();
        rt.frame(0.05);
        reply(&mut rt, "c9", "Main's CI is red since 10:40.");
        rt.update(|s: &mut State, _: &mut rune::Tx| s.new_look());
        rt.frame(0.1);
        assert_eq!(rt.state.divider().map(|d| d.0).as_deref(), Some("c9"), "over the wake's reply, not its unseen notice");
        assert!(rt.find("chief-divider").is_some());
        rt.state.composer = rune::TextEdit::new("thanks");
        rt.update(|s: &mut State, tx: &mut rune::Tx| s.send_chief(tx));
        rt.frame(0.1);
        assert!(rt.find("chief-divider").is_none(), "his own prompt never sits under New since");
        assert_eq!(marked(&rt), "c9");
        rt.update(|_: &mut State, tx: &mut rune::Tx| tx.scroll_into_view("chief-end"));
        step(&mut rt, 2.0);
        assert_eq!(marked(&rt), "c9", "a prompt the host doesn't have yet is never the mark");
    }

    #[test]
    fn the_docks_keys_wait_while_the_chief_covers_the_sheet() {
        let mut rt = runtime(Some(Target::Question(41)), true);
        rt.key(KeyEvent { key: Key::Text("\\".into()), mods: Mods::default() });
        rt.frame(0.05);
        rt.key(KeyEvent { key: Key::Text("y".into()), mods: Mods::default() });
        rt.frame(0.05);
        assert!(rt.state.actions.toasts().is_empty(), "y doesn't accept the hidden proposal");
        assert_eq!(rt.state.selected, Some(Target::Question(41)));
    }

    #[test]
    fn silent_wakes_seen_clear_the_divider_and_a_streaming_reply_waits() {
        let mut rt = runtime(None, true);
        let (x, y) = rt.find("chief-msgs").unwrap();
        rt.pointer_move(x, y);
        rt.wheel(x, y, -5000.0);
        step(&mut rt, 2.0);
        assert_eq!(marked(&rt), "c8");
        let (tx, inbox) = mpsc::channel();
        rt.state.inbox = Some(inbox);
        let send = |tx: &mpsc::Sender<Update>, line: Line| {
            tx.send(Update::Chief { chief: "chief-topics".into(), news: ChiefNews::Line(line) }).unwrap()
        };
        let mk = |id: &str, role: Role, text: &str, finish: &str| Line {
            id: id.into(),
            role,
            parts: vec![(0, text.into())],
            quote: None,
            at: crate::fixture::NOW,
            pending: false,
            finish: finish.into(),
            files: Vec::new(),
            compacted: None,
        };
        send(&tx, mk("n20", Role::Notice(2), "", ""));
        send(&tx, mk("s20", Role::Chief, "", "end_turn"));
        rt.frame(0.05);
        rt.update(|_: &mut State, tx: &mut rune::Tx| tx.scroll_into_view("chief-end"));
        step(&mut rt, 2.0);
        assert_eq!(marked(&rt), "s20", "a fold of silent wakes on screen is read too");
        rt.update(|s: &mut State, _: &mut rune::Tx| s.new_look());
        rt.frame(0.1);
        assert!(rt.find("chief-divider").is_none(), "so the divider doesn't come back over it");

        send(&tx, mk("u21", Role::You, "from the TUI", ""));
        send(&tx, mk("r21", Role::Chief, "Halfway through a long", ""));
        rt.frame(0.05);
        rt.update(|_: &mut State, tx: &mut rune::Tx| tx.scroll_into_view("chief-end"));
        step(&mut rt, 2.0);
        assert_eq!(marked(&rt), "u21", "the streaming reply isn't read yet");
        send(&tx, mk("r21", Role::Chief, "Halfway through a long reply.", "end_turn"));
        rt.frame(0.05);
        step(&mut rt, 2.0);
        assert_eq!(marked(&rt), "r21");
    }

    #[test]
    fn cmd_enter_sends_nothing_from_the_dock_the_chief_covers() {
        let mut rt = runtime(Some(Target::Question(57)), true);
        rt.state.dock.answer = rune::TextEdit::new("Ten minutes.");
        rt.state.dock.mode = crate::app::Mode::Own;
        rt.key(KeyEvent { key: Key::Text("\\".into()), mods: Mods::default() });
        rt.frame(0.05);
        rt.key(KeyEvent { key: Key::Enter, mods: Mods { cmd: true, ..Mods::default() } });
        rt.frame(0.05);
        assert!(rt.state.actions.toasts().is_empty(), "the hidden draft stays put");
    }

    #[test]
    fn brodies_line_breaks_stay_and_closed_leads_in_the_overlay_are_seen() {
        let mut rt = runtime(Some(Target::Question(41)), true);
        let (tx, inbox) = mpsc::channel();
        rt.state.inbox = Some(inbox);
        let line = Line {
            id: "u9".into(),
            role: Role::You,
            parts: vec![(0, "first line\nsecond line <u8> stays".into())],
            quote: None,
            at: crate::fixture::NOW,
            pending: false,
            finish: String::new(),
            files: Vec::new(),
            compacted: None,
        };
        tx.send(Update::Chief { chief: "chief-topics".into(), news: ChiefNews::Line(line) }).unwrap();
        rt.frame(0.05);
        rt.key(KeyEvent { key: Key::Text("\\".into()), mods: Mods::default() });
        rt.frame(0.05);
        rt.update(|_: &mut State, tx: &mut rune::Tx| tx.scroll_into_view("chief-end"));
        step(&mut rt, 2.0);
        let texts: Vec<String> = rt.elements().into_iter().filter_map(|e| e.text).collect();
        assert!(!texts.iter().any(|t| t.contains("first line second line")), "a newline he typed isn't a space: {texts:?}");
        assert!(texts.iter().any(|t| t.contains("second line <u8> stays")), "angle brackets he typed aren't HTML: {texts:?}");
        rt.update(|_: &mut State, tx: &mut rune::Tx| tx.scroll_key_to("home", 0.0));
        step(&mut rt, 2.0);
        let marks: Vec<String> = rt
            .state
            .actions
            .reads()
            .iter()
            .filter(|c| c.method == "lead.mark_viewed")
            .map(|c| c.params["session_id"].as_str().unwrap_or_default().to_string())
            .collect();
        assert!(!marks.is_empty(), "the closed leads the overlay shows count as seen");
    }

    #[test]
    fn going_home_from_the_overlay_draws_home_at_its_own_measure() {
        let mut fresh = runtime(None, true);
        fresh.frame(0.1);
        let width = |rt: &rune::Runtime<State>| {
            rt.elements().into_iter().find(|e| e.key.as_deref() == Some("chief-line-c8/body")).map(|e| e.rect[2])
        };
        let want = width(&fresh);
        let mut rt = runtime(Some(Target::Question(41)), true);
        rt.key(KeyEvent { key: Key::Text("\\".into()), mods: Mods::default() });
        rt.frame(0.1);
        rt.update(|s: &mut State, _: &mut rune::Tx| s.go_home());
        rt.frame(0.1);
        rt.frame(0.1);
        assert!(want.is_some());
        assert_eq!(width(&rt), want);
    }

    #[test]
    fn a_click_on_a_closed_lead_in_the_overlay_slides_the_chief_out() {
        let mut rt = runtime(Some(Target::Question(41)), true);
        rt.key(KeyEvent { key: Key::Text("\\".into()), mods: Mods::default() });
        rt.frame(0.1);
        let (x, y) = rt.find("chief-pane/chief-msgs").unwrap();
        rt.pointer_move(x, y);
        rt.wheel(x, y, 3000.0);
        for _ in 0..30 {
            rt.frame(1.0 / 60.0);
        }
        let line = rt.elements().into_iter().find(|e| e.key.as_deref() == Some("home-lead-tidepool")).unwrap().rect;
        let (x, y) = (line[0] + line[2] / 2.0, line[1] + line[3] / 2.0);
        rt.pointer_move(x, y);
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(0.1);
        assert_eq!(rt.state.selected, Some(Target::Closed("lead-tidepool".into())));
        assert!(!rt.state.chief_open);
    }

    #[test]
    fn an_empty_first_conversation_still_counts_what_comes_next() {
        let mut rt = runtime(None, true);
        rt.state.unread = super::Unread::default();
        rt.state.chief_pane.chat = Some(crate::chat::Chat::new("chief-topics"));
        rt.frame(0.1);
        rt.update(|s: &mut State, _: &mut rune::Tx| s.select(Some(Target::Question(41))));
        rt.frame(0.1);
        let later = Line {
            id: "z1".into(),
            role: Role::Chief,
            parts: vec![(0, "hi".into())],
            quote: None,
            at: rt.state.wall() + 60_000,
            pending: false,
            finish: "end_turn".into(),
            files: Vec::new(),
            compacted: None,
        };
        let (tx, inbox) = mpsc::channel();
        rt.state.inbox = Some(inbox);
        tx.send(Update::Chief { chief: "chief-topics".into(), news: ChiefNews::Line(later) }).unwrap();
        rt.frame(0.1);
        assert_eq!(rt.state.unread_count(), 1);
    }
}
