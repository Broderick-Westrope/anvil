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

/// The window's focus and the last input in it, on the window clock (seconds).
#[derive(Clone, Debug)]
pub struct Presence {
    pub focused: bool,
    pub blurred_at: f64,
    pub input_at: f64,
}

impl Default for Presence {
    fn default() -> Presence {
        Presence { focused: true, blurred_at: 0.0, input_at: 0.0 }
    }
}

impl Presence {
    /// Focused, with keyboard or mouse input in the last [`IDLE`] seconds.
    pub fn present(&self, clock: f64) -> bool {
        self.focused && clock - self.input_at < IDLE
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
        if !self.presence.focus(clock) {
            return;
        }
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
