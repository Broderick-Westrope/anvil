//! The ⌘K palette, as the mock's `openPalette`, `palItems`, `palKey` and `palRun`: a plain query
//! finds open leads (handle and label, fuzzily, closer matches first) and commands, `@handle` lists leads and
//! `@handle <text>` steers one through the held send, `>` lists commands only. The rules are pure
//! here; `ui::palette` draws them.

use rune::{Key, KeyEvent, TextEdit, Tx};

use crate::api::DisplayState;
use crate::app::{Dock, Mode, State};
use crate::leads::STEERABLE;
use crate::model::{self, ChangeLook, GroupKind, Kind, Target};
use crate::sizing::Column;

/// The most leads and commands a plain query lists.
const LEADS: usize = 8;
const COMMANDS: usize = 5;
/// The most characters of a steer the palette's subtitle shows.
const STEER_PREVIEW: usize = 56;

/// The palette's field and its highlighted entry, while open; empty while shut.
#[derive(Clone, Debug, Default)]
pub struct Pal {
    pub query: TextEdit,
    pub sel: usize,
    /// The query `sel` was chosen in; an edit since highlights the first entry again.
    pub typed: String,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Overlay {
    Palette,
    Keys,
    Settings,
    Cost,
}

/// What covers the window: at most one [`Overlay`] at a time, so opening one closes the others,
/// and the palette's field, which starts empty each time the palette opens. Nothing under an
/// overlay counts as seen.
#[derive(Clone, Debug, Default)]
pub struct Overlays {
    shown: Option<Overlay>,
    pub palette: Pal,
}

impl Overlays {
    pub fn any_open(&self) -> bool {
        self.shown.is_some()
    }

    pub fn is_open(&self, overlay: Overlay) -> bool {
        self.shown == Some(overlay)
    }

    /// Opens `overlay`, closing whichever was open and emptying the palette's field.
    pub fn open(&mut self, overlay: Overlay) {
        *self = Overlays { shown: Some(overlay), palette: Pal::default() };
    }

    /// Closes `overlay`, leaving another that is open alone.
    pub fn close(&mut self, overlay: Overlay) {
        if self.is_open(overlay) {
            self.close_all();
        }
    }

    /// Closes `overlay` if it is open, else opens it as [`Overlays::open`] does; true when it
    /// opened.
    pub fn toggle(&mut self, overlay: Overlay) -> bool {
        if self.is_open(overlay) {
            self.close_all();
            return false;
        }
        self.open(overlay);
        true
    }

    pub fn close_all(&mut self) {
        *self = Overlays::default();
    }
}

/// What the palette can run: the GUI's own actions, each with its key.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Command {
    Home,
    NextNeeding,
    ToggleChief,
    Discuss,
    OpenPr,
    Revu,
    Cost,
    Undo,
    Keys,
    Settings,
    IncreaseTextSize,
    DecreaseTextSize,
    ResetTextSize,
    FullColumn,
    NormalColumn,
}

impl Command {
    pub const ALL: [Command; 15] = [
        Command::NextNeeding,
        Command::OpenPr,
        Command::Revu,
        Command::Discuss,
        Command::ToggleChief,
        Command::Home,
        Command::Cost,
        Command::Undo,
        Command::Keys,
        Command::Settings,
        Command::IncreaseTextSize,
        Command::DecreaseTextSize,
        Command::ResetTextSize,
        Command::FullColumn,
        Command::NormalColumn,
    ];

    pub fn title(self) -> &'static str {
        match self {
            Command::Home => "Go home",
            Command::NextNeeding => "Next that needs you",
            Command::ToggleChief => "Show or hide the chief",
            Command::Discuss => "Discuss the selected item with the chief",
            Command::OpenPr => "Open the PR of the selected lead",
            Command::Revu => "Review in Revu",
            Command::Cost => "Open cost today",
            Command::Undo => "Undo the last send",
            Command::Keys => "Show keys",
            Command::Settings => "Settings",
            Command::IncreaseTextSize => "Increase text size",
            Command::DecreaseTextSize => "Decrease text size",
            Command::ResetTextSize => "Reset text size",
            Command::FullColumn => "Full-width column",
            Command::NormalColumn => "Normal column",
        }
    }

    pub fn key(self) -> &'static str {
        match self {
            Command::Home => "esc",
            Command::NextNeeding => "n",
            Command::ToggleChief => "\\",
            Command::Discuss => "c",
            Command::OpenPr => "o",
            Command::Revu => "D",
            Command::Cost => "",
            Command::Undo => "z",
            Command::Keys => "?",
            Command::Settings => "⌘,",
            Command::IncreaseTextSize => "⌘=",
            Command::DecreaseTextSize => "⌘-",
            Command::ResetTextSize => "⌘0",
            Command::FullColumn | Command::NormalColumn => "",
        }
    }
}

/// An entry's glyph: a lead's row glyph (and its change look, for a review), the steer arrow, or
/// a command's arrow.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Glyph {
    Row(Kind, ChangeLook),
    Steer,
    Command,
}

/// What Enter (or a click) does with an entry.
#[derive(Clone, Debug, PartialEq)]
pub enum Pick {
    /// Selects the lead's row (its question's or permission's while it needs Brodie).
    Jump(Target),
    /// Fills the field, as Tab does.
    Complete(String),
    /// Steers the lead with the text.
    Steer {
        lead: String,
        text: String,
    },
    Run(Command),
}

/// One line of the palette: glyph, the title (`title` then `handle`, which is set bold), the
/// subtitle, the key hint and what picking it does.
#[derive(Clone, Debug, PartialEq)]
pub struct Entry {
    pub glyph: Glyph,
    pub title: String,
    pub handle: String,
    pub subtitle: String,
    pub hint: String,
    pub pick: Pick,
}

/// Whether `query`'s characters appear in `hay` in order, ignoring case; an empty query matches.
pub fn fuzzy(hay: &str, query: &str) -> bool {
    let mut want = query.chars().flat_map(char::to_lowercase).peekable();
    for c in hay.chars().flat_map(char::to_lowercase) {
        if want.peek() == Some(&c) {
            want.next();
        }
    }
    want.peek().is_none()
}

/// How well `query` matches a row, best first: inside its handle, inside its handle and label,
/// or only fuzzily; none when it doesn't match.
fn rank(handle: &str, hay: &str, query: &str) -> Option<u8> {
    let q = query.to_lowercase();
    if handle.to_lowercase().contains(&q) {
        Some(0)
    } else if hay.to_lowercase().contains(&q) {
        Some(1)
    } else {
        fuzzy(hay, query).then_some(2)
    }
}

/// The word the field leads with for `query`'s mode: "Commands" for `>`, "Steer" for `@`, none
/// (the search glyph) otherwise.
pub fn mode_word(query: &str) -> Option<&'static str> {
    match query.trim_start().chars().next() {
        Some('>') => Some("Commands"),
        Some('@') => Some("Steer"),
        _ => None,
    }
}

fn state_word(kind: Kind) -> &'static str {
    match kind {
        Kind::Question => "question",
        Kind::Ask => "ask",
        Kind::Permission => "permission",
        Kind::Failed => "failed",
        Kind::Review => "done",
        Kind::Working => "working",
        Kind::Waiting => "waiting",
        Kind::Idle => "idle",
        Kind::Stopped => "stopped",
        Kind::Handled => "handled",
    }
}

fn cut(text: &str, most: usize) -> String {
    if text.chars().count() <= most {
        return text.to_string();
    }
    let head: String = text.chars().take(most - 1).collect();
    format!("{}…", head.trim_end())
}

fn command_entry(command: Command) -> Entry {
    Entry {
        glyph: Glyph::Command,
        title: command.title().to_string(),
        handle: String::new(),
        subtitle: String::new(),
        hint: command.key().to_string(),
        pick: Pick::Run(command),
    }
}

/// A queue row the palette can jump to, with its lead's bare handle and what a query matches.
struct Row {
    item: model::Item,
    /// The lead's handle without `@`, when the row is a lead's.
    handle: Option<String>,
    state: Option<DisplayState>,
    hay: String,
}

impl State {
    /// The commands that do something now.
    pub fn commands(&self) -> Vec<Command> {
        let change = self.done_lead().and_then(|lead| lead.changes.get(self.selected_change(lead)));
        Command::ALL
            .into_iter()
            .filter(|command| match command {
                Command::Discuss | Command::ToggleChief => self.selected.is_some(),
                Command::OpenPr => change.is_some_and(|c| c.pr.as_ref().is_some_and(|pr| !pr.url.is_empty())),
                Command::Revu => change.is_some_and(|c| !c.worktree.is_empty()),
                Command::Cost => model::cost_today(&self.model).is_some(),
                Command::Undo => self.actions.held_toast().is_some(),
                Command::Home | Command::NextNeeding | Command::Keys | Command::Settings => true,
                Command::IncreaseTextSize => self.sizes.zoom() < crate::sizing::ZOOM_MAX,
                Command::DecreaseTextSize => self.sizes.zoom() > crate::sizing::ZOOM_MIN,
                Command::ResetTextSize => self.sizes.zoom() != 1.0,
                Command::FullColumn => self.sizes.column() == Column::Normal,
                Command::NormalColumn => self.sizes.column() == Column::Full,
            })
            .collect()
    }

    /// Every row of the queue, in its order, but the Chief handled fold's.
    fn palette_rows(&self) -> Vec<Row> {
        self.groups()
            .into_iter()
            .filter(|g| g.kind != GroupKind::Handled)
            .flat_map(|g| g.items)
            .map(|item| {
                let lead = self.lead_of(&item.target);
                let handle = lead.map(|l| l.handle.trim_start_matches('@').to_string()).filter(|h| !h.is_empty());
                let hay = match lead {
                    Some(lead) => format!("{} {}", item.handle, model::label(lead)),
                    None => format!("{} {}", item.handle, item.text),
                };
                Row { state: lead.map(|l| l.display_state), item, handle, hay }
            })
            .collect()
    }

    /// What the palette lists for `query`.
    pub fn palette_entries(&self, query: &str) -> Vec<Entry> {
        let q = query.trim_start();
        if let Some(rest) = q.strip_prefix('>') {
            let rest = rest.trim();
            return self.matching_commands(rest).into_iter().map(command_entry).collect();
        }
        if let Some(rest) = q.strip_prefix('@') {
            return self.at_entries(rest);
        }
        let s = q.trim();
        let mut rows: Vec<(u8, Row)> =
            self.palette_rows().into_iter().filter_map(|row| rank(&row.item.handle, &row.hay, s).map(|r| (r, row))).collect();
        rows.sort_by_key(|(r, _)| *r);
        let leads = rows.into_iter().map(|(_, row)| row).take(LEADS).map(|row| Entry {
            glyph: Glyph::Row(row.item.kind, row.item.look),
            title: String::new(),
            handle: row.item.handle.clone(),
            subtitle: state_word(row.item.kind).to_string(),
            hint: String::new(),
            pick: Pick::Jump(row.item.target),
        });
        let commands = if s.is_empty() { Vec::new() } else { self.matching_commands(s) };
        leads.chain(commands.into_iter().take(COMMANDS).map(command_entry)).collect()
    }

    /// The commands that do something now and match `query`, those whose title holds it first.
    fn matching_commands(&self, query: &str) -> Vec<Command> {
        let mut commands: Vec<Command> = self.commands().into_iter().filter(|c| fuzzy(c.title(), query)).collect();
        let q = query.to_lowercase();
        commands.sort_by_key(|c| !c.title().to_lowercase().contains(&q));
        commands
    }

    /// `@handle`: the leads whose handle holds it, each completing to `@handle `; `@handle text`
    /// with an exact handle: steer that lead, or open it when it isn't running.
    fn at_entries(&self, rest: &str) -> Vec<Entry> {
        let (wanted, text) = match rest.find(char::is_whitespace) {
            Some(at) => (&rest[..at], Some(rest[at..].trim_start())),
            None => (rest, None),
        };
        let rows = self.palette_rows();
        if let Some(text) = text
            && let Some(row) = rows.iter().find(|row| row.handle.as_deref() == Some(wanted))
        {
            let Some(id) = self.lead_of(&row.item.target).map(|l| l.session_id.clone()) else { return Vec::new() };
            let state = row.state.unwrap_or_default();
            if !STEERABLE.contains(&state) {
                return vec![Entry {
                    glyph: Glyph::Row(row.item.kind, row.item.look),
                    title: String::new(),
                    handle: row.item.handle.clone(),
                    subtitle: format!("{}, nothing to steer: Enter opens it", state_word(row.item.kind)),
                    hint: String::new(),
                    pick: Pick::Jump(row.item.target.clone()),
                }];
            }
            let subtitle = if text.trim().is_empty() { "type the steer…".to_string() } else { cut(text.trim(), STEER_PREVIEW) };
            return vec![Entry {
                glyph: Glyph::Steer,
                title: "Steer ".into(),
                handle: row.item.handle.clone(),
                subtitle,
                hint: "⌘↵".into(),
                pick: Pick::Steer { lead: id, text: text.trim().to_string() },
            }];
        }
        let wanted = wanted.to_lowercase();
        rows.into_iter()
            .filter(|row| row.handle.as_ref().is_some_and(|h| h.to_lowercase().contains(&wanted)))
            .map(|row| Entry {
                glyph: Glyph::Steer,
                title: String::new(),
                handle: row.item.handle.clone(),
                subtitle: row.state.unwrap_or_default().as_str().to_string(),
                hint: String::new(),
                pick: Pick::Complete(format!(
                    "{} {}",
                    model::at_handle(row.handle.as_deref().unwrap_or_default()),
                    text.unwrap_or_default()
                )),
            })
            .collect()
    }

    /// The entries for the palette's field now, and the highlighted one kept in range.
    pub fn palette_now(&self) -> (Vec<Entry>, usize) {
        let entries = self.palette_entries(&self.overlays.palette.query.text);
        let sel = if self.overlays.palette.query.text == self.overlays.palette.typed { self.overlays.palette.sel } else { 0 };
        let sel = sel.min(entries.len().saturating_sub(1));
        (entries, sel)
    }

    /// ⌘K (or the top bar's search): opens the palette with an empty field, or closes it. Nothing
    /// counts as seen while it is open.
    pub fn toggle_palette(&mut self) {
        if self.overlays.toggle(Overlay::Palette) {
            self.blur_fields();
            self.overlays.palette.query.focused = true;
        }
    }

    /// Takes focus from the dock's fields and the composer, as an overlay opens over them.
    pub(crate) fn blur_fields(&mut self) {
        self.dock.answer.focused = false;
        self.dock.followup.focused = false;
        self.dock.steer.focused = false;
        self.composer.focused = false;
    }

    pub fn close_palette(&mut self) {
        self.overlays.close(Overlay::Palette);
    }

    /// The palette field's keys, before the field edits: arrows (and ctrl+n, ctrl+p) move and
    /// bring the highlighted entry into view, Tab completes, Enter runs (a steer only on ⌘↵, as
    /// every prompt sends), `esc` closes; anything else goes to the field.
    pub fn palette_key(&mut self, ev: &KeyEvent, tx: &mut Tx) -> bool {
        let (entries, sel) = self.palette_now();
        let last = entries.len().saturating_sub(1);
        let ctrl = |c: &str| ev.mods.ctrl && matches!(&ev.key, Key::Text(t) if t.eq_ignore_ascii_case(c));
        let to = match &ev.key {
            Key::Escape => {
                self.close_palette();
                return true;
            }
            Key::Down => (sel + 1).min(last),
            _ if ctrl("n") => (sel + 1).min(last),
            Key::Up => sel.saturating_sub(1),
            _ if ctrl("p") => sel.saturating_sub(1),
            Key::Tab => {
                if let Some(Pick::Complete(text)) = entries.get(sel).map(|e| &e.pick) {
                    self.fill_palette(text.clone());
                }
                return true;
            }
            Key::Enter => {
                let steer = matches!(entries.get(sel).map(|e| &e.pick), Some(Pick::Steer { .. }));
                if !steer || crate::compose::is_send(ev) {
                    self.palette_pick(sel, tx);
                }
                return true;
            }
            _ => return false,
        };
        self.overlays.palette.sel = to;
        self.overlays.palette.typed = self.overlays.palette.query.text.clone();
        tx.scroll_into_view(format!("palette-item-{to}"));
        true
    }

    fn fill_palette(&mut self, text: String) {
        self.overlays.palette.query = TextEdit::new(text.clone());
        self.overlays.palette.query.focused = true;
        self.overlays.palette.sel = 0;
        self.overlays.palette.typed = text;
    }

    /// Runs entry `index`, as Enter on it or a click does.
    pub fn palette_pick(&mut self, index: usize, tx: &mut Tx) {
        let (entries, _) = self.palette_now();
        let Some(entry) = entries.into_iter().nth(index) else { return };
        match entry.pick {
            Pick::Complete(text) => self.fill_palette(text),
            Pick::Steer { text, .. } if text.is_empty() => {}
            Pick::Steer { lead, text } => {
                self.close_palette();
                self.steer_lead(&lead, text, tx);
            }
            Pick::Jump(target) => {
                self.close_palette();
                self.open_row(target);
                tx.blur();
            }
            Pick::Run(command) => {
                self.close_palette();
                tx.blur();
                self.run_command(command, tx);
            }
        }
    }

    pub fn run_command(&mut self, command: Command, tx: &mut Tx) {
        match command {
            Command::Home => self.go_home(),
            Command::NextNeeding => {
                let groups = self.groups();
                self.next_needing(&groups, tx);
            }
            Command::ToggleChief => self.toggle_chief(),
            Command::Discuss => self.discuss(),
            Command::OpenPr => self.open_pr(None, tx),
            Command::Revu => self.open_revu(None, tx),
            Command::Cost => {
                if !self.overlays.is_open(Overlay::Cost) {
                    self.toggle_cost();
                }
            }
            Command::Undo => self.undo(tx),
            Command::Keys => self.open_keys(),
            Command::Settings => self.toggle_settings(),
            Command::IncreaseTextSize => self.step_zoom(1),
            Command::DecreaseTextSize => self.step_zoom(-1),
            Command::ResetTextSize => self.reset_zoom(),
            Command::FullColumn => self.set_column(Column::Full),
            Command::NormalColumn => self.set_column(Column::Normal),
        }
    }

    /// A steer from the palette: the same held send as the sheet's steer box, whatever is
    /// selected. Undo puts the text back in the lead's steer box.
    pub fn steer_lead(&mut self, lead: &str, text: String, tx: &mut Tx) {
        let failed = self.model.lead(lead).is_some_and(|l| l.display_state == DisplayState::Error);
        let mut dock = Dock { steer: TextEdit::new(text.clone()), ..Dock::default() };
        if failed {
            dock.mode = Mode::Steer;
        }
        let keep = std::mem::replace(&mut self.dock, dock);
        self.steer(lead.to_string(), text, tx);
        self.dock = keep;
    }
}

#[cfg(test)]
mod tests {
    use rune::{App, Env, Mods};
    use serde_json::json;

    use super::*;
    use crate::actions::{self, Call};
    use crate::app::spec;

    fn runtime(selected: Option<Target>) -> rune::Runtime<State> {
        let mut rt = crate::app::hooks(App::new(spec())).headless_runtime((1440.0, 900.0), Env::new(true, 2.0));
        rt.window_focus(true);
        rt.state.select(selected);
        rt.frame(0.0);
        rt
    }

    fn press(rt: &mut rune::Runtime<State>, key: Key, mods: Mods) {
        rt.key(KeyEvent { key, mods });
        rt.frame(1.0 / 60.0);
    }

    #[test]
    fn opening_an_overlay_closes_the_others_and_empties_the_palette() {
        let mut overlays = Overlays::default();
        assert!(!overlays.any_open());
        overlays.open(Overlay::Palette);
        overlays.palette = Pal { query: TextEdit::new("re"), sel: 2, typed: "re".into() };
        overlays.open(Overlay::Cost);
        assert!(overlays.is_open(Overlay::Cost) && !overlays.is_open(Overlay::Palette));
        assert_eq!((overlays.palette.query.text.as_str(), overlays.palette.sel, overlays.palette.typed.as_str()), ("", 0, ""));
        overlays.close(Overlay::Keys);
        assert!(overlays.is_open(Overlay::Cost), "closing one that isn't open leaves the open one");
        overlays.close(Overlay::Cost);
        assert!(!overlays.any_open());

        let mut s = State::fixture();
        let open = |s: &mut State, overlay: Overlay| match overlay {
            Overlay::Palette => s.toggle_palette(),
            Overlay::Keys => s.open_keys(),
            Overlay::Settings => s.toggle_settings(),
            Overlay::Cost => s.toggle_cost(),
        };
        let all = [Overlay::Palette, Overlay::Keys, Overlay::Settings, Overlay::Cost];
        for before in all {
            for after in all.into_iter().filter(|after| *after != before) {
                s.overlays.close_all();
                open(&mut s, before);
                open(&mut s, after);
                assert!(s.overlays.is_open(after) && !s.overlays.is_open(before), "{after:?} after {before:?}");
            }
        }
    }

    #[test]
    fn opening_the_cost_clears_the_asked_time_and_closing_does_not() {
        let mut s = State::fixture();
        s.usage_asked = Some(1.0);
        s.toggle_cost();
        assert!(s.overlays.is_open(Overlay::Cost) && s.usage_asked.is_none());
        s.usage_asked = Some(2.0);
        s.toggle_cost();
        assert!(!s.overlays.any_open() && s.usage_asked == Some(2.0), "closing reads nothing");
    }

    #[test]
    fn a_press_on_the_cost_button_under_another_overlay_only_closes_that_overlay() {
        let open: [fn(&mut State); 3] = [State::toggle_palette, State::open_keys, State::toggle_settings];
        for open in open {
            let mut rt = runtime(Some(Target::Question(41)));
            let cost = rt.elements().into_iter().find(|e| e.key.as_deref() == Some("cost")).expect("the cost button").rect;
            let centre = (cost[0] + cost[2] / 2.0, cost[1] + cost[3] / 2.0);
            rt.update(move |s: &mut State, _: &mut Tx| open(s));
            rt.frame(1.0 / 60.0);
            assert!(rt.state.overlays.any_open());
            rt.pointer_down(centre.0, centre.1);
            rt.pointer_up(centre.0, centre.1);
            rt.frame(1.0 / 60.0);
            assert!(!rt.state.overlays.any_open(), "the scrim takes the press, so the cost never opens over another overlay");
        }
    }

    fn typed(rt: &mut rune::Runtime<State>, keys: &str) {
        press(rt, Key::Text(keys.into()), Mods::default());
    }

    fn open(rt: &mut rune::Runtime<State>) {
        press(rt, Key::Command('k'), Mods { cmd: true, ..Mods::default() });
    }

    fn picks(s: &State, query: &str) -> Vec<Pick> {
        s.palette_entries(query).into_iter().map(|e| e.pick).collect()
    }

    fn handles(s: &State, query: &str) -> Vec<String> {
        s.palette_entries(query).into_iter().filter(|e| !e.handle.is_empty()).map(|e| e.handle).collect()
    }

    #[test]
    fn fuzzy_matches_characters_in_order_ignoring_case() {
        assert!(fuzzy("@tally-lint Add lint rules", "tl"));
        assert!(fuzzy("@tally-lint Add lint rules", "LINT"));
        assert!(fuzzy("anything", ""));
        assert!(!fuzzy("@tally-lint", "la"));
        assert_eq!(mode_word(">"), Some("Commands"));
        assert_eq!(mode_word("  @ta"), Some("Steer"));
        assert_eq!(mode_word("tally"), None);
    }

    #[test]
    fn a_plain_query_finds_leads_by_handle_and_label_then_commands() {
        let s = State::fixture();
        assert_eq!(handles(&s, "ta")[0], "@tally-lint", "a handle match first");
        assert!(handles(&s, "ta").contains(&"@anvil-serve-sse".to_string()), "then fuzzy ones");
        assert_eq!(rank("@tally-lint", "@tally-lint Add lint", "lint"), Some(0));
        assert_eq!(rank("@tally-lint", "@tally-lint Add lint", "add"), Some(1));
        assert_eq!(rank("@tally-lint", "@tally-lint Add lint", "tlt"), Some(2));
        assert_eq!(rank("@tally-lint", "@tally-lint Add lint", "zz"), None);
        assert_eq!(handles(&s, "CODEOWNERS"), ["@gate-owners"], "matches the label");
        let empty = s.palette_entries("");
        assert_eq!(empty.len(), LEADS, "up to eight leads, no commands without a query");
        assert!(empty.iter().all(|e| matches!(e.pick, Pick::Jump(_))));
        let retry = picks(&s, "retry");
        assert_eq!(retry[0], Pick::Jump(Target::Question(41)), "a lead that needs you jumps to its question");
        assert!(retry.iter().all(|p| matches!(p, Pick::Jump(_))), "no command matches");
        assert!(!picks(&s, "chief").contains(&Pick::Run(Command::ToggleChief)), "home is the chief: nothing to show or hide");
        let next = s.palette_entries("next");
        let first = next.iter().find(|e| matches!(e.pick, Pick::Run(_))).unwrap();
        assert_eq!((first.title.as_str(), first.hint.as_str()), ("Next that needs you", "n"), "a title holding the query first");
    }

    #[test]
    fn the_palette_sizes_the_text_and_the_column() {
        let mut rt = runtime(None);
        let text: Vec<(String, String)> = rt.state.palette_entries("text size").into_iter().map(|e| (e.title, e.hint)).collect();
        let want = [("Increase text size", "⌘="), ("Decrease text size", "⌘-")];
        assert_eq!(text, want.map(|(t, h)| (t.to_string(), h.to_string())), "no Reset text size at 100%");
        let titles = |s: &State| -> Vec<String> { s.palette_entries("text size").into_iter().map(|e| e.title).collect() };
        rt.state.sizes.choose_zoom(crate::sizing::ZOOM_MAX);
        assert_eq!(titles(&rt.state), ["Decrease text size", "Reset text size"], "no Increase text size at the largest");
        rt.state.sizes.choose_zoom(crate::sizing::ZOOM_MIN);
        assert_eq!(titles(&rt.state), ["Increase text size", "Reset text size"], "no Decrease text size at the smallest");
        rt.state.sizes.choose_zoom(1.0);
        let column = |rt: &rune::Runtime<State>| -> Vec<(String, String)> {
            rt.state.palette_entries(">column").into_iter().map(|e| (e.title, e.hint)).collect()
        };
        assert_eq!(column(&rt), [("Full-width column".to_string(), String::new())], "one command, for the state it leads to");
        open(&mut rt);
        typed(&mut rt, ">increase");
        press(&mut rt, Key::Enter, Mods::default());
        assert!(!rt.state.overlays.is_open(Overlay::Palette));
        assert_eq!(rt.state.sizes.zoom(), 1.1);
        let mut tx = Tx::default();
        rt.state.run_command(Command::IncreaseTextSize, &mut tx);
        rt.state.run_command(Command::DecreaseTextSize, &mut tx);
        rt.state.run_command(Command::DecreaseTextSize, &mut tx);
        assert_eq!(rt.state.sizes.zoom(), 1.0);
        rt.state.run_command(Command::IncreaseTextSize, &mut tx);
        rt.state.run_command(Command::ResetTextSize, &mut tx);
        assert_eq!(rt.state.sizes.zoom(), 1.0);
        rt.state.run_command(Command::FullColumn, &mut tx);
        assert_eq!(rt.state.sizes.column(), crate::sizing::Column::Full);
        assert_eq!(column(&rt), [("Normal column".to_string(), String::new())]);
        rt.state.run_command(Command::NormalColumn, &mut tx);
        assert_eq!(rt.state.sizes.column(), crate::sizing::Column::Normal);
    }

    #[test]
    fn commands_only_with_a_chevron_and_only_those_that_apply() {
        let mut s = State::fixture();
        let all: Vec<Pick> = picks(&s, ">");
        assert!(all.iter().all(|p| matches!(p, Pick::Run(_))));
        assert!(all.contains(&Pick::Run(Command::Home)) && all.contains(&Pick::Run(Command::Keys)));
        assert!(all.contains(&Pick::Run(Command::Cost)));
        assert!(!all.contains(&Pick::Run(Command::OpenPr)), "nothing selected: no PR");
        assert!(!all.contains(&Pick::Run(Command::Discuss)) && !all.contains(&Pick::Run(Command::Undo)));
        s.select(Some(Target::Lead("lead-lint".into())));
        let done = picks(&s, "> ");
        assert!(done.contains(&Pick::Run(Command::OpenPr)) && done.contains(&Pick::Run(Command::Revu)));
        assert!(done.contains(&Pick::Run(Command::Discuss)));
        assert_eq!(picks(&s, ">revu"), [Pick::Run(Command::Revu)]);
    }

    #[test]
    fn at_lists_leads_and_an_exact_handle_with_text_steers() {
        let s = State::fixture();
        assert_eq!(picks(&s, "@gate"), [Pick::Complete("@gate-owners ".into())]);
        assert!(handles(&s, "@").contains(&"@pipeline-retry".to_string()));
        let steer = s.palette_entries("@gate-owners  Use the root CODEOWNERS ");
        assert_eq!(steer.len(), 1);
        assert_eq!((steer[0].title.as_str(), steer[0].handle.as_str()), ("Steer ", "@gate-owners"));
        assert_eq!(steer[0].subtitle, "Use the root CODEOWNERS");
        assert_eq!(steer[0].pick, Pick::Steer { lead: "lead-gate".into(), text: "Use the root CODEOWNERS".into() });
        assert_eq!(s.palette_entries("@gate-owners ")[0].subtitle, "type the steer…");
        assert_eq!(
            picks(&s, "@pipeline-retry go"),
            [Pick::Steer { lead: "lead-retry".into(), text: "go".into() }],
            "a lead behind a question steers too"
        );
        assert_eq!(picks(&s, "@tally-lint tidy up"), [Pick::Jump(Target::Lead("lead-lint".into()))], "a done lead isn't steered");
        assert_eq!(
            picks(&s, "@gate-own text"),
            [Pick::Complete("@gate-owners text".into())],
            "not exact: the leads it starts, keeping the text"
        );
    }

    #[test]
    fn cmd_k_opens_the_palette_from_anywhere_and_closes_it() {
        let mut rt = runtime(Some(Target::Question(57)));
        assert!(rt.state.dock.answer.focused || rt.find("answer-field").is_some());
        open(&mut rt);
        assert!(rt.state.overlays.is_open(Overlay::Palette) && rt.find("palette").is_some());
        assert!(rt.state.overlays.palette.query.focused && !rt.state.dock.answer.focused);
        open(&mut rt);
        assert!(!rt.state.overlays.is_open(Overlay::Palette) && rt.find("palette").is_none());
        open(&mut rt);
        press(&mut rt, Key::Escape, Mods::default());
        assert!(!rt.state.overlays.is_open(Overlay::Palette));
        assert_eq!(rt.state.selected, Some(Target::Question(57)), "esc only closes it");
        rt.click("search");
        rt.frame(1.0 / 60.0);
        assert!(rt.state.overlays.is_open(Overlay::Palette), "the top bar's search opens it");
        rt.pointer_down(40.0, 860.0);
        rt.pointer_up(40.0, 860.0);
        rt.frame(1.0 / 60.0);
        assert!(!rt.state.overlays.is_open(Overlay::Palette), "a click outside closes it");
    }

    #[test]
    fn typing_filters_arrows_move_and_enter_jumps() {
        let mut rt = runtime(None);
        open(&mut rt);
        typed(&mut rt, "o");
        assert_eq!(rt.state.overlays.palette.query.text, "o");
        press(&mut rt, Key::Down, Mods::default());
        press(&mut rt, Key::Down, Mods::default());
        assert_eq!(rt.state.overlays.palette.sel, 2);
        press(&mut rt, Key::Up, Mods::default());
        assert_eq!(rt.state.overlays.palette.sel, 1);
        press(&mut rt, Key::Text("n".into()), Mods { ctrl: true, ..Mods::default() });
        assert_eq!(rt.state.overlays.palette.sel, 2);
        press(&mut rt, Key::Text("p".into()), Mods { ctrl: true, ..Mods::default() });
        assert_eq!(rt.state.overlays.palette.query.text, "o", "ctrl keys move, they don't type");
        typed(&mut rt, "wners");
        assert_eq!(rt.state.palette_now().1, 0, "typing highlights the first again");
        assert!(rt.find("palette-item-0").is_some());
        press(&mut rt, Key::Enter, Mods::default());
        assert!(!rt.state.overlays.is_open(Overlay::Palette));
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-gate".into())));
    }

    #[test]
    fn a_click_picks_an_entry() {
        let mut rt = runtime(None);
        open(&mut rt);
        typed(&mut rt, "tally");
        rt.click("palette-item-0");
        rt.frame(1.0 / 60.0);
        assert!(!rt.state.overlays.is_open(Overlay::Palette));
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-lint".into())));
    }

    #[test]
    fn tab_completes_a_handle_and_cmd_enter_steers_through_the_hold() {
        let mut rt = runtime(Some(Target::Question(57)));
        open(&mut rt);
        typed(&mut rt, "@gate");
        press(&mut rt, Key::Tab, Mods::default());
        assert_eq!(rt.state.overlays.palette.query.text, "@gate-owners ");
        assert!(rt.state.overlays.is_open(Overlay::Palette));
        press(&mut rt, Key::Enter, Mods::CMD);
        assert!(rt.state.overlays.is_open(Overlay::Palette), "no steer typed: stays open");
        typed(&mut rt, "Use the root CODEOWNERS");
        assert_eq!(rt.state.palette_now().0[0].hint, "⌘↵");
        press(&mut rt, Key::Enter, Mods::CMD);
        assert!(!rt.state.overlays.is_open(Overlay::Palette));
        assert_eq!(rt.state.selected, Some(Target::Question(57)), "the selection stays");
        assert!(rt.state.actions.captured().is_empty(), "held");
        assert_eq!(
            rt.state.actions.held_toast().map(|t| t.text()).as_deref(),
            Some("Steer sent to @gate-owners · held 5s before the lead reads it")
        );
        rt.frame(actions::HOLD + 0.1);
        rt.frame(1.0 / 60.0);
        assert_eq!(
            rt.state.actions.captured(),
            &[Call {
                socket: "/tmp/anvil-fixture/chief.sock".into(),
                method: "lead.message".into(),
                params: json!({"session_id": "lead-gate", "text": "Use the root CODEOWNERS", "interrupt": false}),
            }]
        );
    }

    #[test]
    fn enter_without_cmd_alone_never_steers() {
        let mut rt = runtime(None);
        open(&mut rt);
        typed(&mut rt, "@gate-owners Use the root file");
        for mods in [Mods::default(), Mods { shift: true, ..Mods::default() }, Mods { cmd: true, ctrl: true, ..Mods::default() }] {
            press(&mut rt, Key::Enter, mods);
            assert!(rt.state.overlays.is_open(Overlay::Palette), "{mods:?}");
        }
        assert_eq!(rt.state.overlays.palette.query.text, "@gate-owners Use the root file");
        rt.frame(actions::HOLD + 0.1);
        assert!(rt.state.actions.captured().is_empty() && rt.state.actions.pending().is_empty());
        assert!(rt.state.actions.held_toast().is_none());
    }

    #[test]
    fn undoing_a_palette_steer_puts_the_text_in_the_leads_box() {
        let mut rt = runtime(None);
        open(&mut rt);
        typed(&mut rt, "@gate-owners Use the root file");
        press(&mut rt, Key::Enter, Mods::CMD);
        typed(&mut rt, "z");
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-gate".into())));
        assert_eq!(rt.state.dock.steer.text, "Use the root file");
        rt.frame(actions::HOLD + 0.1);
        assert!(rt.state.actions.captured().is_empty());
    }

    #[test]
    fn a_click_inside_the_card_off_the_field_keeps_the_palette_typing() {
        let mut rt = runtime(None);
        open(&mut rt);
        typed(&mut rt, "ta");
        rt.click("palette-foot");
        rt.frame(1.0 / 60.0);
        assert!(rt.state.overlays.is_open(Overlay::Palette) && rt.state.overlays.palette.query.focused);
        typed(&mut rt, "lly");
        assert_eq!(rt.state.overlays.palette.query.text, "tally");
        press(&mut rt, Key::Escape, Mods::default());
        assert!(!rt.state.overlays.is_open(Overlay::Palette));
    }

    #[test]
    fn the_highlighted_entry_scrolls_into_view() {
        let mut rt = runtime(None);
        open(&mut rt);
        typed(&mut rt, "e");
        assert!(rt.state.palette_now().0.len() > 10, "more entries than the list shows");
        for _ in 0..13 {
            press(&mut rt, Key::Down, Mods::default());
        }
        rt.frame(0.5);
        let (_, sel) = rt.state.palette_now();
        let rect = |key: &str| rt.elements().into_iter().find(|e| e.key.as_deref() == Some(key)).map(|e| e.rect).expect(key);
        let (list, item) = (rect("palette-list"), rect(&format!("palette-item-{sel}")));
        assert!(item[1] >= list[1] - 0.5 && item[1] + item[3] <= list[1] + list[3] + 0.5, "{item:?} outside {list:?}");
    }

    #[test]
    fn only_an_edit_highlights_the_first_entry_again() {
        let mut rt = runtime(None);
        open(&mut rt);
        press(&mut rt, Key::Down, Mods::default());
        press(&mut rt, Key::Down, Mods::default());
        press(&mut rt, Key::Left, Mods::default());
        assert_eq!(rt.state.palette_now().1, 2, "a caret move keeps it");
        typed(&mut rt, "e");
        assert_eq!(rt.state.palette_now().1, 0);
    }

    #[test]
    fn completing_a_partial_handle_keeps_the_typed_steer() {
        let mut rt = runtime(None);
        open(&mut rt);
        typed(&mut rt, "@gate Use the root file");
        press(&mut rt, Key::Tab, Mods::default());
        assert_eq!(rt.state.overlays.palette.query.text, "@gate-owners Use the root file");
        assert_eq!(rt.state.palette_now().0[0].pick, Pick::Steer { lead: "lead-gate".into(), text: "Use the root file".into() });
    }

    #[test]
    fn cmd_k_with_another_modifier_does_nothing() {
        let mut rt = runtime(None);
        press(&mut rt, Key::Command('k'), Mods { cmd: true, shift: true, ..Mods::default() });
        press(&mut rt, Key::Command('k'), Mods { cmd: true, alt: true, ..Mods::default() });
        assert!(!rt.state.overlays.is_open(Overlay::Palette));
    }

    #[test]
    fn undoing_a_palette_steer_keeps_another_sheets_draft() {
        let mut rt = runtime(Some(Target::Question(57)));
        typed(&mut rt, "a");
        typed(&mut rt, "Ten minutes.");
        assert_eq!(rt.state.dock.answer.text, "Ten minutes.");
        open(&mut rt);
        typed(&mut rt, "@gate-owners Use the root file");
        press(&mut rt, Key::Enter, Mods::CMD);
        typed(&mut rt, "z");
        assert!(rt.state.actions.pending().is_empty(), "undone");
        assert_eq!(rt.state.selected, Some(Target::Question(57)), "the selection stays");
        assert_eq!(rt.state.dock.answer.text, "Ten minutes.", "and its draft");
        rt.state.select(Some(Target::Lead("lead-gate".into())));
        assert_eq!(rt.state.dock.steer.text, "Use the root file", "the steer waits in the lead's box");
    }

    #[test]
    fn a_palette_steer_reaches_a_failed_lead_and_undo_reopens_its_steer_box() {
        let mut rt = runtime(None);
        open(&mut rt);
        typed(&mut rt, "@tide-decay Retry with the cache cleared");
        press(&mut rt, Key::Enter, Mods::CMD);
        assert_eq!(
            rt.state.actions.held_toast().map(|t| t.text()).as_deref(),
            Some("Steer sent to @tide-decay · held 5s before the lead reads it")
        );
        typed(&mut rt, "z");
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-decay".into())));
        assert_eq!((rt.state.dock.mode, rt.state.dock.steer.text.as_str()), (Mode::Steer, "Retry with the cache cleared"));
        rt.state.go_home();
        open(&mut rt);
        typed(&mut rt, "@tide-decay Retry with the cache cleared");
        press(&mut rt, Key::Enter, Mods::CMD);
        rt.frame(actions::HOLD + 0.1);
        rt.frame(1.0 / 60.0);
        assert_eq!(
            rt.state.actions.captured(),
            &[Call {
                socket: "/tmp/anvil-fixture/chief.sock".into(),
                method: "lead.message".into(),
                params: json!({"session_id": "lead-decay", "text": "Retry with the cache cleared", "interrupt": false}),
            }]
        );
    }

    #[test]
    fn commands_run_from_the_palette() {
        let mut rt = runtime(Some(Target::Question(41)));
        let run = |rt: &mut rune::Runtime<State>, query: &str| {
            open(rt);
            typed(rt, query);
            press(rt, Key::Enter, Mods::default());
        };
        run(&mut rt, ">next");
        assert_eq!(rt.state.selected, Some(Target::Question(57)));
        run(&mut rt, ">show or hide");
        assert!(rt.state.chief_open);
        run(&mut rt, ">home");
        assert_eq!(rt.state.selected, None);
        run(&mut rt, ">cost");
        assert!(rt.state.overlays.is_open(Overlay::Cost));
        press(&mut rt, Key::Escape, Mods::default());
        run(&mut rt, ">keys");
        assert!(rt.state.overlays.is_open(Overlay::Keys) && rt.find("keys").is_some());
        press(&mut rt, Key::Escape, Mods::default());
        rt.state.select(Some(Target::Lead("lead-lint".into())));
        run(&mut rt, ">open the pr");
        assert_eq!(rt.take_url_requests().len(), 1, "opens the PR");
        run(&mut rt, ">discuss");
        assert!(rt.state.attach.is_some() && rt.state.composer.focused);
    }

    #[test]
    fn nothing_counts_as_seen_while_the_palette_is_open() {
        let mut rt = runtime(Some(Target::Lead("lead-lint".into())));
        open(&mut rt);
        rt.frame(1.5);
        rt.frame(1.0);
        assert!(!rt.state.actions.reads().iter().any(|c| c.method == "lead.mark_viewed"), "covered by the palette");
        press(&mut rt, Key::Escape, Mods::default());
        rt.frame(1.5);
        rt.frame(1.0);
        assert!(rt.state.actions.reads().iter().any(|c| c.method == "lead.mark_viewed"));
    }

    /// Every text the palette draws stays inside its card while it opens and while it filters.
    fn assert_texts_inside(rt: &rune::Runtime<State>, when: &str) {
        let elements = rt.elements();
        let Some(card) = elements.iter().find(|e| e.key.as_deref() == Some("palette")) else { panic!("{when}: no palette") };
        let (area, path) = (card.rect, card.path.as_str());
        let inside = |r: [f32; 4]| {
            r[0] >= area[0] - 0.5
                && r[0] + r[2] <= area[0] + area[2] + 0.5
                && r[1] >= area[1] - 0.5
                && r[1] + r[3] <= area[1] + area[3] + 0.5
        };
        let mut seen = 0;
        for e in elements.iter().filter(|e| e.path.starts_with(path) && e.path.len() > path.len() && !e.exiting) {
            if let Some(text) = &e.text {
                seen += 1;
                assert!(inside(e.rect), "{when}: {text:?} at {:?} outside {area:?}", e.rect);
            }
        }
        assert!(seen > 0, "{when}: no text in the palette");
    }

    #[test]
    fn opening_and_typing_moves_no_text_out_of_the_palette() {
        let mut rt = runtime(Some(Target::Question(41)));
        open(&mut rt);
        for step in 0..12 {
            rt.frame(1.0 / 60.0);
            assert_texts_inside(&rt, &format!("opening, frame {step}"));
        }
        for typed_ in ["g", "a", "t", "e"] {
            rt.key(KeyEvent { key: Key::Text(typed_.into()), mods: Mods::default() });
            for step in 0..8 {
                rt.frame(1.0 / 60.0);
                assert_texts_inside(&rt, &format!("typing {typed_}, frame {step}"));
            }
        }
        rt.key(KeyEvent { key: Key::Text(">".into()), mods: Mods::default() });
        for step in 0..8 {
            rt.frame(1.0 / 60.0);
            assert_texts_inside(&rt, &format!("commands, frame {step}"));
        }
    }
}
