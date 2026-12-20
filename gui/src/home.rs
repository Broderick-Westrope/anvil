//! Home, the resting state (topics hub, `tooling/mockups/gui-poc-2026-12-16/visual/HOME.md`):
//! whether Brodie is present, when a sheet on screen counts as seen, the "Since you last looked"
//! lines, and coming back to the window. The rules are pure here; `State` drives them from the
//! focus hook, input and `poll`.

use std::collections::BTreeSet;

use serde_json::json;

use crate::actions::{Call, Read};
use crate::api::Lead;
use crate::app::{Mode, State};
use crate::model::Target;

/// Seconds unfocused after which focusing the window is coming back.
pub const AWAY: f64 = 180.0;
/// Seconds without input after which a focused window has nobody at it.
pub const IDLE: f64 = 600.0;
/// Seconds a sheet must be on screen while present to count as seen.
pub const SEEN: f64 = 1.0;
/// Seconds after a drop to home in which a pointer press is the focusing click, and swallowed.
pub const SWALLOW: f64 = 0.3;
/// Seconds between reads of the closed leads while home shows.
pub const HOME_EVERY: f64 = 60.0;
const DAY: i64 = 86_400_000;

/// The window's focus, the screen lock and the last input in the window, on the window clock
/// (seconds). On macOS a window often stays key while the screen is locked, so a lock counts as
/// leaving and an unlock as focusing again.
#[derive(Clone, Debug)]
pub struct Presence {
    pub focused: bool,
    pub blurred_at: f64,
    pub input_at: f64,
    pub locked: bool,
    pub locked_at: f64,
}

impl Default for Presence {
    fn default() -> Presence {
        Presence { focused: true, blurred_at: 0.0, input_at: 0.0, locked: false, locked_at: 0.0 }
    }
}

impl Presence {
    /// Focused and unlocked, with keyboard or mouse input in the last [`IDLE`] seconds.
    pub fn present(&self, clock: f64) -> bool {
        self.focused && !self.locked && clock - self.input_at < IDLE
    }

    pub fn lock(&mut self, clock: f64) {
        if !self.locked {
            self.locked = true;
            self.locked_at = clock;
        }
    }

    /// The screen unlocked; true when that is coming back to a window that stayed focused
    /// through a lock of [`AWAY`] or more. Unlocking counts as input.
    pub fn unlock(&mut self, clock: f64) -> bool {
        if !std::mem::take(&mut self.locked) || !self.focused {
            return false;
        }
        self.input_at = clock;
        clock - self.locked_at.max(self.blurred_at) >= AWAY
    }

    pub fn blur(&mut self, clock: f64) {
        if self.focused {
            self.focused = false;
            self.blurred_at = clock;
        }
    }

    /// The window took focus; true when that is coming back (unfocused for [`AWAY`] or more).
    /// Focusing counts as input; a repeated focus report while focused is nothing.
    pub fn focus(&mut self, clock: f64) -> bool {
        if self.focused {
            return false;
        }
        let back = clock - self.blurred_at >= AWAY;
        self.focused = true;
        self.input_at = clock;
        back
    }

    /// A key, press, move or wheel at `clock`; input to an unfocused window doesn't count.
    pub fn input(&mut self, clock: f64) {
        if self.focused && clock > self.input_at {
            self.input_at = clock;
        }
    }

    /// When a present window stops being present, if it is now.
    pub fn idle_at(&self, clock: f64) -> Option<f64> {
        self.present(clock).then_some(self.input_at + IDLE)
    }
}

/// A lead at one activity time: what `lead.mark_viewed` is sent for, once.
pub type Activity = (String, i64);

/// The second a sheet has been on screen while present.
#[derive(Clone, Debug, Default)]
pub struct Seen {
    watch: Option<(Vec<Activity>, f64)>,
    sent: BTreeSet<Activity>,
}

impl Seen {
    /// Starts the second again: a new selection, or coming back.
    pub fn restart(&mut self) {
        self.watch = None;
    }

    /// What is on screen and unseen, or none while nobody is looking (not present, or an overlay
    /// covers the sheet). Returns the leads to mark viewed now: those unseen on screen for
    /// [`SEEN`], each once per activity time. A new activity time on screen starts the second
    /// again; so does anything leaving or joining what is on screen.
    pub fn tick(&mut self, looking: Option<Vec<Activity>>, clock: f64) -> Vec<Activity> {
        let Some(mut on_screen) = looking else {
            self.watch = None;
            return Vec::new();
        };
        on_screen.retain(|a| !self.sent.contains(a));
        if on_screen.is_empty() {
            self.watch = None;
            return Vec::new();
        }
        match &self.watch {
            Some((watched, since)) if *watched == on_screen => {
                if clock - since < SEEN {
                    return Vec::new();
                }
            }
            _ => {
                self.watch = Some((on_screen, clock));
                return Vec::new();
            }
        }
        self.watch = None;
        self.sent.extend(on_screen.iter().cloned());
        on_screen
    }

    /// When the second running now ends.
    pub fn due(&self) -> Option<f64> {
        self.watch.as_ref().map(|(_, since)| since + SEEN)
    }
}

/// Home's data: the chief's leads closed in the window, what this look has seen, and when
/// Brodie last came back (wall clock, Unix ms).
#[derive(Clone, Debug, Default)]
pub struct Home {
    pub leads: Vec<Lead>,
    /// Leads marked seen since the last coming back: they stay listed until the next one.
    pub look: BTreeSet<String>,
    pub back_at: i64,
    pub prev_back_at: Option<i64>,
    /// When `lead.list` was last asked, on the window clock; none to ask once the hosts settle.
    pub asked: Option<f64>,
    /// A read is wanted now: coming back, or a lead closed.
    pub stale: bool,
    /// The model's `closes` home has read since.
    pub closes: u64,
}

impl Home {
    /// Coming back at `now`: a new look, and a read of what closed meanwhile.
    pub fn came_back(&mut self, now: i64) {
        self.prev_back_at = Some(self.back_at);
        self.back_at = now;
        self.look.clear();
        self.stale = true;
    }

    /// Takes a closed lead's newer copy (from `lead.list` or a `lead.changed`).
    pub fn put(&mut self, lead: Lead) {
        match self.leads.iter_mut().find(|l| l.session_id == lead.session_id) {
            Some(held) => *held = lead,
            None => self.leads.push(lead),
        }
    }

    pub fn lead(&self, id: &str) -> Option<&Lead> {
        self.leads.iter().find(|l| l.session_id == id)
    }

    pub fn lines(&self) -> Vec<&Lead> {
        lines(&self.leads, &self.look, self.back_at)
    }
}

/// "Since you last looked": leads the chief closed itself that are unseen, closed since the
/// last coming back (`back_at`), or seen this look, newest first.
pub fn lines<'a>(leads: &'a [Lead], look: &BTreeSet<String>, back_at: i64) -> Vec<&'a Lead> {
    let mut out: Vec<&Lead> = leads
        .iter()
        .filter(|l| l.display_state == "closed" && l.closed_by == "chief")
        .filter(|l| l.unseen || l.closed_at >= back_at || look.contains(&l.session_id))
        .collect();
    out.sort_by(|a, b| closed_time(b).cmp(&closed_time(a)).then_with(|| a.session_id.cmp(&b.session_id)));
    out
}

/// When a home line's lead closed, for its order and age.
pub fn closed_time(lead: &Lead) -> i64 {
    if lead.closed_at > 0 { lead.closed_at } else { lead.last_activity_at }
}

/// Where the closed-lead read starts, Unix ms: the later of a day before local midnight and the
/// previous coming back.
pub fn window_start(now: i64, prev_back_at: Option<i64>) -> i64 {
    let floor = crate::chief::midnight(now) - DAY;
    prev_back_at.map_or(floor, |prev| prev.max(floor))
}

impl State {
    /// Brodie is at the window: focused, with input in the last ten minutes.
    pub fn present(&self) -> bool {
        self.presence.present(self.clock)
    }

    /// Something covers the sheet, so nothing on it counts as seen.
    pub fn overlay_open(&self) -> bool {
        self.cost_open
    }

    /// The selected row's sheet doesn't skip its dot unless Brodie is looking at it.
    pub fn shows_dot(&self, target: &Target, unseen: bool) -> bool {
        unseen && !(self.selected.as_ref() == Some(target) && self.present())
    }

    /// Home: nothing selected.
    pub fn go_home(&mut self) {
        self.select(None);
    }

    /// The focus hook. Coming back (focus after [`AWAY`] unfocused) starts a new look, reads
    /// what closed meanwhile and drops the selection to home, unless the selected sheet holds an
    /// unsent draft or an open edit; after a drop the next pointer press, the click that focused
    /// the window, is swallowed (one already held, when the press came first, too).
    pub fn window_focus(&mut self, focused: bool, clock: f64, pressing: bool) {
        self.clock = self.clock.max(clock);
        self.seen.restart();
        if !focused {
            self.presence.blur(clock);
            return;
        }
        if self.presence.focus(clock) {
            self.came_back(clock, pressing);
        }
    }

    /// The power hook: a screen lock or sleep ends presence like a blur, and unlocking a window
    /// that stayed focused can be coming back.
    pub fn power(&mut self, event: rune::PowerEvent, clock: f64, pressing: bool) {
        self.clock = self.clock.max(clock);
        match event {
            rune::PowerEvent::ScreenLocked | rune::PowerEvent::WillSleep | rune::PowerEvent::SessionInactive => {
                self.seen.restart();
                self.presence.lock(clock);
            }
            rune::PowerEvent::ScreenUnlocked | rune::PowerEvent::SessionActive => {
                self.seen.restart();
                if self.presence.unlock(clock) {
                    self.came_back(clock, pressing);
                }
            }
            _ => {}
        }
    }

    fn came_back(&mut self, clock: f64, pressing: bool) {
        let now = self.wall();
        self.home.came_back(now);
        if let Some((handle, draft)) = self.lost_draft.take() {
            self.actions.say(format!("{handle} closed while you were away; your unsent draft went with it: {}", short(&draft)), clock);
        }
        if self.selected.is_some() && self.draft().is_none() {
            self.go_home();
            self.swallow_until = Some(clock + SWALLOW);
            self.swallowed = pressing;
        }
    }

    /// A pointer press anywhere in the window, before its target hears it: input, and the press
    /// a drop swallows when it comes within [`SWALLOW`].
    pub fn pointer_down(&mut self, clock: f64) {
        self.presence.input(clock);
        if self.swallow_until.take().is_some_and(|until| clock <= until) {
            self.swallowed = true;
        }
    }

    /// Whether the click being handled is the swallowed one; a press handler acts only when not.
    pub fn take_swallowed(&mut self) -> bool {
        std::mem::take(&mut self.swallowed)
    }

    /// The selected sheet's unsent draft, or the open edit, if any.
    pub fn draft(&self) -> Option<String> {
        let d = &self.dock;
        let typed = [&d.answer.text, &d.followup.text, &d.steer.text].into_iter().map(|t| t.trim()).find(|t| !t.is_empty());
        match typed {
            Some(text) => Some(text.to_string()),
            None if d.mode != Mode::Proposal => Some(String::new()),
            None => None,
        }
    }

    /// What is on screen and unseen: the selected sheet's lead, or home's unseen lines.
    fn on_screen(&self) -> Vec<Activity> {
        let lead = match &self.selected {
            None => {
                return self.home.lines().into_iter().filter(|l| l.unseen).map(|l| (l.session_id.clone(), l.last_activity_at)).collect();
            }
            Some(Target::Closed(id)) => self.home.lead(id),
            Some(Target::Lead(id)) => self.model.lead(id),
            Some(Target::Question(id)) => self.model.question(*id).and_then(|q| self.model.lead(&q.lead_id)),
            Some(Target::Permission(id)) => {
                self.model.permission(id).and_then(|p| self.model.lead(&p.session_id).or_else(|| self.model.lead(&p.root_session_id)))
            }
            Some(Target::Handled(_)) => None,
        };
        lead.filter(|l| l.unseen).map(|l| vec![(l.session_id.clone(), l.last_activity_at)]).unwrap_or_default()
    }

    /// Marks viewed what has been on screen unseen for a second while Brodie is present and no
    /// overlay covers it, once per activity time. A closed lead marked from home or its sheet
    /// joins this look, so it stays listed until the next coming back.
    pub fn mark_viewed(&mut self) {
        let looking = (self.present() && !self.overlay_open()).then(|| self.on_screen());
        for (id, _) in self.seen.tick(looking, self.clock) {
            let (lead, closed) = match self.model.lead(&id) {
                Some(lead) => (lead, false),
                None => match self.home.lead(&id) {
                    Some(lead) => (lead, true),
                    None => continue,
                },
            };
            let Some(socket) = self.model.chief_socket(&lead.chief_session_id) else { continue };
            let call = Call { socket, method: "lead.mark_viewed".into(), params: json!({"session_id": id}) };
            self.actions.read(call, Read::MarkViewed);
            if closed {
                self.home.look.insert(id);
            }
        }
    }

    /// Reads the chief's leads closed in home's window once the hosts settle, on coming back,
    /// when a lead closes, and every minute while home shows.
    pub fn ask_home(&mut self, clock: f64) {
        if self.model.closes != self.home.closes {
            self.home.closes = self.model.closes;
            self.home.stale = true;
        }
        let due = match self.home.asked {
            None => true,
            Some(at) => self.home.stale || (self.selected.is_none() && clock - at >= HOME_EVERY),
        };
        if !due || !self.model.settled() {
            return;
        }
        let Some((chief, socket)) = self.model.chief().and_then(|chief| self.model.chief_socket(&chief).map(|socket| (chief, socket)))
        else {
            return;
        };
        let since = window_start(self.wall(), self.home.prev_back_at);
        let params = json!({"chief_session_id": chief, "include_closed": true, "closed_since": since});
        self.actions.read(Call { socket, method: "lead.list".into(), params }, Read::Home);
        self.home.asked = Some(clock);
        self.home.stale = false;
    }

    /// When home next reads, while it shows.
    pub fn home_due(&self) -> Option<f64> {
        self.home.asked.filter(|_| self.selected.is_none()).map(|at| at + HOME_EVERY)
    }

    /// `lead.list` came back: its closed leads replace home's.
    pub fn home_arrived(&mut self, result: Result<Vec<Lead>, String>) -> bool {
        match result {
            Ok(list) => self.home.leads = list.into_iter().filter(|l| l.display_state == "closed").collect(),
            Err(why) => self.actions.say(format!("Couldn't read the closed leads: {why}"), self.clock),
        }
        true
    }

    /// Takes the closed leads the stream brought into home; true when any came.
    pub fn take_closed(&mut self) -> bool {
        let news = std::mem::take(&mut self.model.closed_news);
        let any = !news.is_empty();
        for lead in news {
            self.home.put(lead);
        }
        any
    }
}

/// A lost draft as its toast quotes it: at most 60 characters.
fn short(text: &str) -> String {
    let line = text.split_whitespace().collect::<Vec<_>>().join(" ");
    if line.chars().count() <= 60 { line } else { format!("{}…", line.chars().take(59).collect::<String>()) }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn closed(id: &str, by: &str, closed_at: i64, unseen: bool) -> Lead {
        Lead {
            session_id: id.into(),
            display_state: "closed".into(),
            closed_by: by.into(),
            closed_at,
            last_activity_at: closed_at,
            unseen,
            ..Lead::default()
        }
    }

    #[test]
    fn present_means_focused_with_input_in_the_last_ten_minutes() {
        let mut p = Presence::default();
        assert!(p.present(0.0));
        assert!(p.present(IDLE - 1.0));
        assert!(!p.present(IDLE), "ten minutes without input is nobody there");
        p.input(IDLE + 5.0);
        assert!(p.present(IDLE + 5.0));
        assert_eq!(p.idle_at(IDLE + 5.0), Some(2.0 * IDLE + 5.0));
        p.blur(700.0);
        assert!(!p.present(700.0));
        p.input(710.0);
        assert_eq!(p.input_at, IDLE + 5.0, "input to an unfocused window doesn't count");
        assert!(!p.focus(710.0), "back after ten seconds isn't coming back");
        assert!(p.present(710.0) && p.input_at == 710.0, "focusing counts as input");
        p.blur(800.0);
        assert!(!p.focus(800.0 + AWAY - 1.0));
        p.blur(1000.0);
        assert!(p.focus(1000.0 + AWAY), "three minutes away and back is coming back");
        assert!(!p.focus(2000.0), "focus while focused isn't");
        assert_eq!(p.input_at, 1000.0 + AWAY, "nor is it input");

        p.input(3000.0);
        p.lock(3000.0);
        assert!(!p.present(3001.0), "a locked screen is nobody there, though the window stays key");
        assert!(!p.unlock(3000.0 + AWAY - 1.0), "a short lock isn't coming back");
        assert!(p.present(3000.0 + AWAY));
        p.lock(4000.0);
        assert!(p.unlock(4000.0 + AWAY), "a long one is");
    }

    #[test]
    fn a_sheet_counts_as_seen_after_a_second_on_screen_once_per_activity() {
        let mut seen = Seen::default();
        let a = |at: i64| Some(vec![("l1".to_string(), at)]);
        assert!(seen.tick(a(5), 0.0).is_empty());
        assert_eq!(seen.due(), Some(SEEN));
        assert!(seen.tick(a(5), 0.9).is_empty());
        assert_eq!(seen.tick(a(5), 1.0), [("l1".to_string(), 5)]);
        assert!(seen.tick(a(5), 2.0).is_empty() && seen.tick(a(5), 9.0).is_empty(), "once per activity time");

        assert!(seen.tick(a(6), 10.0).is_empty(), "new activity starts the second");
        assert!(seen.tick(a(6), 10.5).is_empty());
        assert!(seen.tick(None, 10.6).is_empty(), "an overlay or nobody present stops it");
        assert!(seen.tick(a(6), 10.7).is_empty(), "and it starts again after");
        assert!(seen.tick(a(6), 11.6).is_empty());
        assert_eq!(seen.tick(a(6), 11.7), [("l1".to_string(), 6)]);

        assert!(seen.tick(a(7), 20.0).is_empty());
        seen.restart();
        assert!(seen.tick(a(7), 20.9).is_empty(), "a new selection or coming back restarts it");
        assert!(seen.tick(a(7), 21.5).is_empty());
        assert_eq!(seen.tick(a(7), 21.9).len(), 1);
    }

    #[test]
    fn home_lists_only_leads_the_chief_closed_unseen_or_closed_since_coming_back_newest_first() {
        let leads = vec![
            closed("old-seen", "chief", 100, false),
            closed("old-unseen", "chief", 200, true),
            closed("yours", "user", 900, true),
            closed("new-seen", "chief", 1_100, false),
            closed("newest", "chief", 1_200, true),
            Lead { session_id: "open".into(), display_state: "done".into(), unseen: true, ..Lead::default() },
        ];
        let mut look = BTreeSet::new();
        let ids = |look: &BTreeSet<String>| lines(&leads, look, 1_000).iter().map(|l| l.session_id.clone()).collect::<Vec<_>>();
        assert_eq!(ids(&look), ["newest", "new-seen", "old-unseen"]);
        look.insert("old-seen".to_string());
        assert_eq!(ids(&look), ["newest", "new-seen", "old-unseen", "old-seen"], "seen this look stays until the next coming back");
    }

    #[test]
    fn coming_back_clears_the_look_and_wants_a_read() {
        let mut home = Home { back_at: 50, ..Home::default() };
        home.put(closed("a", "chief", 10, false));
        home.look.insert("a".into());
        assert_eq!(home.lines().len(), 1);
        home.came_back(500);
        assert!(home.stale && home.look.is_empty());
        assert_eq!((home.back_at, home.prev_back_at), (500, Some(50)));
        assert!(home.lines().is_empty());
        home.put(Lead { unseen: true, ..closed("a", "chief", 10, true) });
        assert_eq!(home.leads.len(), 1, "a newer copy replaces the held one");
        assert_eq!(home.lines().len(), 1);
    }

    #[test]
    fn the_read_starts_at_the_later_of_yesterday_and_the_previous_coming_back() {
        let now = crate::fixture::NOW;
        let floor = crate::chief::midnight(now) - DAY;
        assert_eq!(window_start(now, None), floor);
        assert_eq!(window_start(now, Some(floor - 5)), floor);
        assert_eq!(window_start(now, Some(now - 60_000)), now - 60_000);
    }
}

/// The window driven headless: focus and blur through the same hook a real window calls, the
/// clock stepped by frames, keys and clicks as input.
#[cfg(test)]
mod headless {
    use std::sync::mpsc;

    use rune::{App, Env, Key, KeyEvent, Mods};
    use serde_json::json;

    use super::*;
    use crate::actions::Call;
    use crate::app::spec;
    use crate::fixture;
    use crate::model::Update;

    fn runtime(selected: Option<Target>) -> rune::Runtime<State> {
        let mut rt = crate::app::hooks(App::new(spec())).headless_runtime((1440.0, 900.0), Env::new(true, 2.0));
        rt.state.select(selected);
        rt.frame(0.0);
        rt
    }

    fn step(rt: &mut rune::Runtime<State>, dt: f64) {
        rt.frame(dt);
        rt.frame(1.0 / 60.0);
    }

    fn typed(rt: &mut rune::Runtime<State>, keys: &str) {
        rt.key(KeyEvent { key: Key::Text(keys.into()), mods: Mods::default() });
        rt.frame(1.0 / 60.0);
    }

    fn click(rt: &mut rune::Runtime<State>, key: &str) {
        rt.click(key);
        rt.frame(1.0 / 60.0);
    }

    fn feed(rt: &mut rune::Runtime<State>, updates: Vec<Update>) {
        let (tx, inbox) = mpsc::channel();
        rt.state.inbox = Some(inbox);
        for update in updates {
            tx.send(update).unwrap();
        }
        rt.frame(1.0 / 60.0);
    }

    fn marks(rt: &rune::Runtime<State>) -> Vec<String> {
        rt.state
            .actions
            .reads()
            .iter()
            .filter(|c| c.method == "lead.mark_viewed")
            .map(|c| c.params["session_id"].as_str().unwrap_or_default().to_string())
            .collect()
    }

    fn lists(rt: &rune::Runtime<State>) -> Vec<Call> {
        rt.state.actions.reads().iter().filter(|c| c.method == "lead.list").cloned().collect()
    }

    fn away(rt: &mut rune::Runtime<State>, seconds: f64) {
        rt.window_focus(false);
        step(rt, seconds);
        rt.window_focus(true);
        rt.frame(1.0 / 60.0);
    }

    fn texts(rt: &rune::Runtime<State>) -> Vec<String> {
        rt.elements().into_iter().filter_map(|e| e.text).collect()
    }

    #[test]
    fn esc_the_wordmark_and_empty_queue_space_go_home() {
        let mut rt = runtime(Some(Target::Question(41)));
        rt.key(KeyEvent { key: Key::Escape, mods: Mods::default() });
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.selected, None, "esc with nothing open goes home");
        assert!(rt.find("home").is_some());

        rt.state.select(Some(Target::Lead("lead-vera".into())));
        rt.frame(1.0 / 60.0);
        click(&mut rt, "wordmark");
        assert_eq!(rt.state.selected, None, "the wordmark goes home");

        rt.state.select(Some(Target::Lead("lead-vera".into())));
        rt.frame(1.0 / 60.0);
        let (x, y) = rt.find("group-Needs you").unwrap();
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-vera".into())), "a group header isn't empty space");
        let scroll = rt.elements().into_iter().find(|e| e.key.as_deref() == Some("queue-scroll")).unwrap().rect;
        let (x, y) = (scroll[0] + 100.0, scroll[1] + scroll[3] - 4.0);
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.selected, None, "empty queue space goes home");

        rt.state.select(Some(Target::Lead("lead-vera".into())));
        rt.state.request_changes();
        rt.frame(1.0 / 60.0);
        rt.state.dock.steer.focused = false;
        let mut tx = rune::Tx::default();
        rt.state.key(&KeyEvent { key: Key::Escape, mods: Mods::default() }, &mut tx);
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-vera".into())), "esc closes an open box first");
        rt.state.key(&KeyEvent { key: Key::Escape, mods: Mods::default() }, &mut tx);
        assert_eq!(rt.state.selected, None, "then goes home");
    }

    #[test]
    fn a_lead_is_marked_viewed_after_a_second_while_present_never_unfocused_or_idle() {
        let mut rt = runtime(Some(Target::Lead("lead-vera".into())));
        step(&mut rt, 0.5);
        assert!(marks(&rt).is_empty(), "not within the second");
        step(&mut rt, 0.6);
        assert_eq!(marks(&rt), ["lead-vera"]);
        let call = rt.state.actions.reads().iter().find(|c| c.method == "lead.mark_viewed").cloned().unwrap();
        assert_eq!(call.socket, "/tmp/anvil-fixture/chief.sock");
        step(&mut rt, 30.0);
        assert_eq!(marks(&rt), ["lead-vera"], "once per activity time");

        let mut rt = runtime(Some(Target::Lead("lead-prune".into())));
        rt.window_focus(false);
        step(&mut rt, 5.0);
        assert!(marks(&rt).is_empty(), "never while the window is in the background");
        rt.state.go_home();
        rt.window_focus(true);
        step(&mut rt, IDLE + 1.0);
        let at_home = marks(&rt).len();
        rt.state.select(Some(Target::Lead("lead-prune".into())));
        step(&mut rt, 5.0);
        assert_eq!(marks(&rt).len(), at_home, "nor while nobody has touched it for ten minutes");
        typed(&mut rt, "q");
        step(&mut rt, 0.5);
        assert_eq!(marks(&rt).len(), at_home, "input starts the second");
        step(&mut rt, 1.0);
        assert_eq!(marks(&rt).last().map(String::as_str), Some("lead-prune"));

        let mut rt = runtime(Some(Target::Lead("lead-vera".into())));
        rt.state.cost_open = true;
        step(&mut rt, 3.0);
        assert!(marks(&rt).is_empty(), "nothing counts while an overlay covers the sheet");
        rt.state.cost_open = false;
        rt.frame(1.0 / 60.0);
        step(&mut rt, 0.9);
        assert!(marks(&rt).is_empty(), "the second starts again once it closes");
        step(&mut rt, 0.2);
        assert_eq!(marks(&rt), ["lead-vera"]);
    }

    #[test]
    fn a_question_on_screen_marks_its_lead_viewed_and_the_selected_row_keeps_its_dot_until_seen() {
        let mut rt = runtime(None);
        let triage = json!({"session_id": "lead-triage", "chief_session_id": "chief-topics", "handle": "triage-intake",
            "display_state": "idle", "unseen": true, "last_activity_at": fixture::NOW});
        let event = crate::api::Event { kind: "lead.changed".into(), key: "lead:lead-triage".into(), data: triage, ..Default::default() };
        feed(&mut rt, vec![Update::Stream("chief".into(), crate::wire::StreamMsg::Event(event))]);
        assert!(rt.find("row-question-57/new").is_some(), "a question asked is its lead's activity");
        click(&mut rt, "row-question-57");
        assert!(rt.find("row-question-57/new").is_none(), "the selected row skips its dot while present");
        rt.window_focus(false);
        rt.frame(1.0 / 60.0);
        assert!(rt.find("row-question-57/new").is_some(), "and shows it while away");
        rt.window_focus(true);
        rt.frame(1.0 / 60.0);
        step(&mut rt, 1.1);
        assert_eq!(marks(&rt), ["lead-triage"]);
    }

    #[test]
    fn coming_back_after_three_minutes_lands_on_home_and_swallows_the_focusing_click() {
        let mut rt = runtime(Some(Target::Lead("lead-vera".into())));
        away(&mut rt, 120.0);
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-vera".into())), "two minutes away isn't coming back");

        let before = lists(&rt).len();
        rt.window_focus(false);
        step(&mut rt, 120.0);
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-vera".into())), "idle or away never drops while away");
        step(&mut rt, 61.0);
        rt.window_focus(true);
        rt.frame(0.05);
        assert_eq!(rt.state.selected, None, "coming back lands on home");
        assert_eq!(lists(&rt).len(), before + 1, "and reads what closed meanwhile");
        click(&mut rt, "row-lead-lead-docs");
        assert_eq!(rt.state.selected, None, "the focusing click is swallowed");
        click(&mut rt, "row-lead-lead-docs");
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-docs".into())), "the next click isn't");

        away(&mut rt, AWAY);
        assert_eq!(rt.state.selected, None);
        step(&mut rt, 0.35);
        click(&mut rt, "row-lead-lead-docs");
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-docs".into())), "a click after 300ms isn't swallowed");

        away(&mut rt, AWAY);
        typed(&mut rt, "j");
        assert_eq!(rt.state.selected, Some(Target::Question(41)), "keys are never swallowed");

        let mut rt = runtime(None);
        away(&mut rt, AWAY);
        click(&mut rt, "row-lead-lead-docs");
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-docs".into())), "nothing dropped, nothing swallowed");
    }

    #[test]
    fn a_screen_lock_counts_as_away_though_the_window_stays_focused() {
        let mut rt = runtime(Some(Target::Lead("lead-vera".into())));
        let clock = rt.state.clock;
        rt.state.power(rune::PowerEvent::ScreenLocked, clock, false);
        step(&mut rt, AWAY + 5.0);
        assert!(marks(&rt).is_empty(), "nothing counts as seen behind a locked screen");
        let clock = rt.state.clock;
        rt.state.power(rune::PowerEvent::ScreenUnlocked, clock, false);
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.selected, None, "unlocking after three minutes is coming back");
    }

    #[test]
    fn a_press_before_the_focus_that_drops_is_swallowed_too() {
        let mut rt = runtime(Some(Target::Lead("lead-vera".into())));
        rt.window_focus(false);
        step(&mut rt, AWAY + 1.0);
        let (x, y) = rt.find("row-lead-lead-docs").unwrap();
        rt.pointer_down(x, y);
        rt.window_focus(true);
        rt.pointer_up(x, y);
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.selected, None);
    }

    #[test]
    fn coming_back_keeps_a_draft_and_toasts_one_whose_lead_closed() {
        let mut rt = runtime(Some(Target::Question(57)));
        typed(&mut rt, "a");
        typed(&mut rt, "Ten minutes.");
        away(&mut rt, AWAY + 10.0);
        assert_eq!(rt.state.selected, Some(Target::Question(57)), "an unsent draft keeps its sheet");
        assert_eq!(rt.state.dock.answer.text, "Ten minutes.");

        let mut rt = runtime(Some(Target::Question(41)));
        typed(&mut rt, "e");
        rt.window_focus(false);
        step(&mut rt, AWAY);
        rt.window_focus(true);
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.selected, Some(Target::Question(41)), "so does an open edit");

        let mut rt = runtime(Some(Target::Lead("lead-decay".into())));
        typed(&mut rt, "a");
        typed(&mut rt, "Pin the toolchain and retry.");
        rt.window_focus(false);
        let closed = json!({"session_id": "lead-decay", "chief_session_id": "chief-topics", "handle": "eucoin-decay",
            "display_state": "closed", "closed_by": "chief", "closed_at": fixture::NOW});
        let event = crate::api::Event { kind: "lead.changed".into(), key: "lead:lead-decay".into(), data: closed, ..Default::default() };
        feed(&mut rt, vec![Update::Stream("chief".into(), crate::wire::StreamMsg::Event(event))]);
        step(&mut rt, AWAY);
        rt.window_focus(true);
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.selected, None, "a draft whose lead closed can't keep it");
        assert_eq!(
            rt.state.actions.notice().map(|t| t.text()).as_deref(),
            Some("@eucoin-decay closed while you were away; your unsent draft went with it: Pin the toolchain and retry.")
        );
    }

    #[test]
    fn home_reads_the_chiefs_closed_leads_on_launch_each_minute_on_home_and_when_one_closes() {
        let mut rt = runtime(None);
        let reads = lists(&rt);
        assert_eq!(reads.len(), 1, "read once the hosts settle");
        assert_eq!(reads[0].socket, "/tmp/anvil-fixture/chief.sock");
        let since = crate::chief::midnight(fixture::NOW) - DAY;
        assert_eq!(reads[0].params, json!({"chief_session_id": "chief-topics", "include_closed": true, "closed_since": since}));
        step(&mut rt, HOME_EVERY + 1.0);
        assert_eq!(lists(&rt).len(), 2, "every minute while home shows");
        click(&mut rt, "row-lead-lead-docs");
        step(&mut rt, HOME_EVERY + 1.0);
        assert_eq!(lists(&rt).len(), 2, "not while a sheet shows");
        let closed = json!({"session_id": "lead-sse", "chief_session_id": "chief-topics", "handle": "anvil-serve-sse",
            "label": "serve: SSE event stream for the GUI", "display_state": "closed", "closed_by": "chief",
            "closed_at": fixture::NOW, "last_activity_at": fixture::NOW, "unseen": true});
        let event = crate::api::Event { kind: "lead.changed".into(), key: "lead:lead-sse".into(), data: closed, ..Default::default() };
        feed(&mut rt, vec![Update::Stream("chief".into(), crate::wire::StreamMsg::Event(event))]);
        rt.frame(1.0 / 60.0);
        assert_eq!(lists(&rt).len(), 3, "when a lead closes");
        let order: Vec<String> = rt.state.home.lines().iter().map(|l| l.handle.clone()).collect();
        assert_eq!(order, ["anvil-serve-sse", "muninn-sync", "dad-hero"], "new lines at the top");

        away(&mut rt, AWAY);
        let last = lists(&rt).pop().unwrap();
        assert_eq!(last.params["closed_since"], json!(fixture::BACK_AT), "from the previous coming back after one");
        feed(&mut rt, vec![Update::Home(Ok(vec![]))]);
        assert!(rt.state.home.lines().is_empty());
        assert!(texts(&rt).iter().any(|t| t == "Nothing new"));
    }

    #[test]
    fn home_lines_count_as_seen_after_a_second_and_stay_until_the_next_coming_back() {
        let mut rt = runtime(None);
        assert!(texts(&rt).iter().any(|t| t == "Since you last looked"));
        for want in ["@muninn-sync", "finished; the chief closed it", "Fix muninn sync dropping repos on slow fetches", "18m", "@dad-hero"]
        {
            assert!(texts(&rt).iter().any(|t| t == want), "missing {want}: {:?}", texts(&rt));
        }
        assert!(!texts(&rt).iter().any(|t| t == "@my-close" || t == "@old-close"), "only the chief's, and only what's new");
        step(&mut rt, 1.1);
        let mut seen = marks(&rt);
        seen.sort();
        assert_eq!(seen, ["lead-hero", "lead-muninn"]);
        let viewed: Vec<Lead> = fixture::closed_leads()
            .into_iter()
            .map(|mut l| {
                l.unseen = false;
                l.closed_at = fixture::BACK_AT - 1;
                l
            })
            .collect();
        feed(&mut rt, vec![Update::Home(Ok(viewed.clone()))]);
        assert_eq!(rt.state.home.lines().len(), 2, "seen this look, still listed");
        away(&mut rt, AWAY);
        feed(&mut rt, vec![Update::Home(Ok(viewed))]);
        assert!(rt.state.home.lines().is_empty(), "gone after the next coming back");
    }

    #[test]
    fn a_home_line_opens_its_leads_result_read_only() {
        let mut rt = runtime(None);
        click(&mut rt, "home-lead-muninn");
        assert_eq!(rt.state.selected, Some(Target::Closed("lead-muninn".into())));
        assert!(rt.find("focus-closed").is_some());
        assert!(rt.find("dock").is_none(), "no dock actions on a closed lead");
        for want in [
            "Closed by the chief",
            "Fix muninn sync dropping repos on slow fetches",
            "Cost $2.01",
            "#435 open",
            "Everything in the brief is covered.",
        ] {
            assert!(texts(&rt).iter().any(|t| t == want), "missing {want}: {:?}", texts(&rt));
        }
        typed(&mut rt, "y");
        typed(&mut rt, "x");
        assert!(rt.state.actions.pending().is_empty(), "keys send nothing from it");
        step(&mut rt, 1.1);
        assert_eq!(marks(&rt), ["lead-muninn"]);
        assert!(rt.state.home.look.contains("lead-muninn"));
        rt.key(KeyEvent { key: Key::Escape, mods: Mods::default() });
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.selected, None);
    }

    #[test]
    fn each_sheet_keeps_its_scroll() {
        let mut rt = crate::app::hooks(App::new(spec())).headless_runtime((1440.0, 420.0), Env::new(true, 2.0));
        rt.state.select(Some(Target::Closed("lead-muninn".into())));
        rt.frame(0.0);
        rt.frame(0.1);
        let key = "focus-scroll-closed-lead-muninn";
        let (x, y) = rt.find(key).unwrap();
        rt.pointer_move(x, y);
        rt.wheel(x, y, -200.0);
        for _ in 0..30 {
            rt.frame(1.0 / 60.0);
        }
        let scrolled = rt.scroll_offset_f64(key).unwrap().1;
        assert!(scrolled > 50.0, "scrolled {scrolled}");
        click(&mut rt, "wordmark");
        rt.frame(0.1);
        click(&mut rt, "home-lead-muninn");
        rt.frame(0.1);
        let back = rt.scroll_offset_f64(key).unwrap().1;
        assert!((back - scrolled).abs() < 1.0, "back at {back}, left at {scrolled}");
    }
}
