//! Home, the resting state (topics hub, `tooling/mockups/gui-poc-2026-12-16/visual/HOME.md`):
//! whether Brodie is present, when a sheet on screen counts as seen, the "Since you last looked"
//! lines, and coming back to the window. The rules are pure here; `State` drives them from the
//! focus and power hooks, input and `poll`.

use std::collections::{BTreeMap, BTreeSet};

use rune::PressActivation;
use serde_json::json;

use crate::actions::{Call, Read};
use crate::api::{DisplayState, Lead};
use crate::app::{Mode, State};
use crate::model::Target;

/// Wall ms away (unfocused, locked, asleep or switched out) after which being back is coming
/// back. Wall time, since the window clock stops while the machine sleeps.
pub const AWAY: i64 = 180_000;
/// Wall ms without input after which a focused window has nobody at it.
pub const IDLE: i64 = 600_000;
/// Seconds a sheet must be on screen while present to count as seen (window clock).
pub const SEEN: f64 = 1.0;
/// Seconds after a drop to home in which a press the platform can't place is taken for the
/// focusing click, and swallowed (window clock).
pub const SWALLOW: f64 = 0.3;
/// Seconds before a failed `lead.mark_viewed` is tried again (window clock).
pub const RETRY: f64 = 30.0;
/// The toast for the first `forbidden` mark in a run: the host takes this window for an agent.
pub const FORBIDDEN: &str = "The host refused this window's writes (forbidden), so nothing is marked seen.";
/// How far back the closed-lead catalogue for mentions reaches, ms.
const KNOWN_FOR: i64 = 30 * 86_400_000;
/// Seconds between reads of the closed leads while home shows.
pub const HOME_EVERY: f64 = 60.0;
const DAY: i64 = 86_400_000;

/// Whether Brodie can be at the window, and his last input in it, in wall ms. The window is
/// here while it is focused, the screen unlocked, the machine awake and the session active; on
/// macOS a window often stays key through a lock or sleep, so each counts as leaving. It starts
/// unfocused, and the first focus isn't coming back.
#[derive(Clone, Debug, Default)]
pub struct Presence {
    pub focused: bool,
    pub locked: bool,
    pub asleep: bool,
    pub inactive: bool,
    /// When the window last stopped being here; none before it first was.
    pub away_since: Option<i64>,
    pub input_at: i64,
}

impl Presence {
    pub fn here(&self) -> bool {
        self.focused && !self.locked && !self.asleep && !self.inactive
    }

    /// Here, with keyboard or mouse input in the last [`IDLE`].
    pub fn present(&self, now: i64) -> bool {
        self.here() && now - self.input_at < IDLE
    }

    /// When a present window stops being present, if it is now.
    pub fn idle_at(&self, now: i64) -> Option<i64> {
        self.present(now).then_some(self.input_at + IDLE)
    }

    /// A key, press, move or wheel at `now`; input while away doesn't count.
    pub fn input(&mut self, now: i64) {
        if self.here() && now > self.input_at {
            self.input_at = now;
        }
    }

    /// Applies a change; true when it ends an away period of [`AWAY`] or more, whichever of
    /// focus, unlock, wake or the session ends it. Coming back counts as input.
    fn change(&mut self, now: i64, apply: impl FnOnce(&mut Presence)) -> bool {
        let was = self.here();
        apply(self);
        match (was, self.here()) {
            (true, false) => self.away_since = Some(now),
            (false, true) => {
                if let Some(since) = self.away_since {
                    self.input_at = self.input_at.max(now);
                    return now - since >= AWAY;
                }
            }
            _ => {}
        }
        false
    }

    pub fn focus(&mut self, focused: bool, now: i64) -> bool {
        self.change(now, |p| p.focused = focused)
    }

    pub fn lock(&mut self, locked: bool, now: i64) -> bool {
        self.change(now, |p| p.locked = locked)
    }

    pub fn sleep(&mut self, asleep: bool, now: i64) -> bool {
        self.change(now, |p| p.asleep = asleep)
    }

    pub fn session(&mut self, inactive: bool, now: i64) -> bool {
        self.change(now, |p| p.inactive = inactive)
    }
}

/// Whether a press after a drop to home is the click that focused the window: the platform's
/// word when it has one (so a click after Cmd-Tab isn't swallowed), else within [`SWALLOW`].
pub fn swallows(activation: Option<PressActivation>, clock: f64, until: f64) -> bool {
    match activation {
        Some(PressActivation::Activating) => true,
        Some(PressActivation::Ordinary) => false,
        Some(PressActivation::Unknown) | None => clock <= until,
    }
}

/// The pointer press a drop to home swallows: until when the focusing click is swallowed, and
/// whether the press being handled is the swallowed one, for its click's handler.
#[derive(Clone, Debug, Default)]
pub struct Swallow {
    until: Option<f64>,
    swallowed: bool,
}

impl Swallow {
    /// A drop to home: swallows the focusing click until `until`, or the press already held.
    fn arm(&mut self, until: f64, pressing: bool) {
        self.until = Some(until);
        self.swallowed = pressing;
    }

    /// The window lost focus, so the click that focuses it again isn't the one a drop swallows.
    fn disarm(&mut self) {
        self.until = None;
    }

    /// Swallows nothing: a notification click opened an item.
    pub fn cancel(&mut self) {
        *self = Swallow::default();
    }

    /// Whether a drop is waiting for the focusing click.
    #[cfg(test)]
    pub fn waiting(&self) -> bool {
        self.until.is_some()
    }

    /// A pointer press: the swallowed one when it is the focusing click (see [`swallows`]).
    fn press(&mut self, activation: Option<PressActivation>, clock: f64) {
        if let Some(until) = self.until.take()
            && swallows(activation, clock, until)
        {
            self.swallowed = true;
        }
    }

    /// Whether the click being handled is the swallowed one.
    fn take(&mut self) -> bool {
        std::mem::take(&mut self.swallowed)
    }

    /// The pointer is up, so no press is being swallowed.
    pub fn released(&mut self) {
        self.swallowed = false;
    }
}

/// A lead at one activity time: what `lead.mark_viewed` is sent for, once.
pub type Activity = (String, i64);

/// The time a lead's activity is keyed by: `last_activity_at`, or for an older host that
/// doesn't send it, `finished_at`.
pub fn activity_at(lead: &Lead) -> i64 {
    lead.last_activity_at.max(lead.finished_at)
}

/// The second a sheet has been on screen while present, and the marks sent.
#[derive(Clone, Debug, Default)]
pub struct Seen {
    watch: Option<(Vec<Activity>, f64)>,
    sent: BTreeSet<Activity>,
    /// Leads whose mark failed, and when they may be tried again.
    retry_at: BTreeMap<String, f64>,
}

impl Seen {
    /// Starts the second again: a new selection, coming back, or leaving.
    pub fn restart(&mut self) {
        self.watch = None;
    }

    /// What is on screen and unseen, or none while nobody is looking (not present, or an overlay
    /// covers the sheet). Returns the leads to mark viewed now: those unseen on screen for
    /// [`SEEN`], each once per activity time (a failed mark waits [`RETRY`]). A new activity
    /// time on screen starts the second again; so does anything leaving or joining what is on
    /// screen.
    pub fn tick(&mut self, looking: Option<Vec<Activity>>, clock: f64) -> Vec<Activity> {
        let Some(mut on_screen) = looking else {
            self.watch = None;
            return Vec::new();
        };
        on_screen.retain(|a| !self.sent.contains(a) && self.retry_at.get(&a.0).is_none_or(|at| clock >= *at));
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

    /// A mark sent outside the second (Brodie acted on the lead).
    pub fn sent(&mut self, activity: Activity) -> bool {
        self.sent.insert(activity)
    }

    /// A mark failed: it is tried again once on screen after [`RETRY`].
    pub fn failed(&mut self, activity: &Activity, clock: f64) {
        self.sent.remove(activity);
        self.retry_at.insert(activity.0.clone(), clock + RETRY);
    }

    /// Forgets leads that no longer exist.
    pub fn prune(&mut self, exists: impl Fn(&str) -> bool) {
        self.sent.retain(|(id, _)| exists(id));
        self.retry_at.retain(|id, _| exists(id));
    }

    /// When the second running now ends, or a failed mark may go again.
    pub fn due(&self, clock: f64) -> Option<f64> {
        let watch = self.watch.as_ref().map(|(_, since)| since + SEEN);
        let retry = self.retry_at.values().copied().filter(|at| *at > clock).reduce(f64::min);
        watch.into_iter().chain(retry).reduce(f64::min)
    }
}

/// Home's data: the chief's closed leads, what this look has seen, which lines show in the
/// viewport, and what Brodie settled.
#[derive(Clone, Debug, Default)]
pub struct Home {
    pub leads: Vec<Lead>,
    /// Leads marked seen since the last coming back: they stay listed until the next one.
    pub look: BTreeSet<String>,
    /// Leads Brodie settled (opened, or marked seen from home), at the activity time he
    /// settled: they leave the list until they do something newer.
    pub settled: BTreeMap<String, i64>,
    /// Lines on screen in home's viewport now; only they count as seen.
    pub visible: BTreeSet<String>,
    /// When `lead.list` was last asked, on the window clock; none to ask once the hosts settle.
    pub asked: Option<f64>,
    /// A read is wanted now: coming back, or a lead closed.
    pub stale: bool,
    /// The model's `closes` home has read since.
    pub closes: u64,
    pub known: Vec<Lead>,
    pub known_stale: bool,
    pub known_retry_at: f64,
}

impl Home {
    /// Coming back: a new look, and a read of what closed meanwhile.
    pub fn came_back(&mut self) {
        self.look.clear();
        self.stale = true;
        self.known_stale = true;
    }

    /// Takes a closed lead's newer copy (from `lead.list` or a `lead.changed`).
    pub fn put(&mut self, lead: Lead) {
        match self.leads.iter_mut().find(|l| l.session_id == lead.session_id) {
            Some(held) => *held = lead,
            None => self.leads.push(lead),
        }
    }

    pub fn lead(&self, id: &str) -> Option<&Lead> {
        self.leads.iter().chain(&self.known).find(|l| l.session_id == id)
    }

    pub fn lines(&self) -> Vec<&Lead> {
        lines(&self.leads, &self.look, &self.settled)
    }
}

/// "Since you last looked": leads the chief closed itself that are unseen or were seen this
/// look, and that Brodie hasn't settled since their latest activity, newest first. A lead he
/// saw before the chief closed it isn't new, however recently it closed.
pub fn lines<'a>(leads: &'a [Lead], look: &BTreeSet<String>, settled: &BTreeMap<String, i64>) -> Vec<&'a Lead> {
    let mut out: Vec<&Lead> = leads
        .iter()
        .filter(|l| l.display_state == DisplayState::Closed && l.closed_by == "chief")
        .filter(|l| l.unseen || look.contains(&l.session_id))
        .filter(|l| settled.get(&l.session_id).is_none_or(|at| activity_at(l) > *at))
        .collect();
    out.sort_by(|a, b| closed_time(b).cmp(&closed_time(a)).then_with(|| a.session_id.cmp(&b.session_id)));
    out
}

/// When a home line's lead closed, for its order and age.
pub fn closed_time(lead: &Lead) -> i64 {
    if lead.closed_at > 0 { lead.closed_at } else { lead.last_activity_at }
}

/// Where the closed-lead read starts, Unix ms: a day before local midnight. `lines` picks
/// what is new from that.
pub fn window_start(now: i64) -> i64 {
    crate::time::midnight(now) - DAY
}

impl State {
    /// The wall clock presence runs on, Unix ms: the real one live; for a fixture, its clock
    /// moved on by the window clock and by `slept` (sleep the window clock didn't see).
    pub fn presence_wall(&self) -> i64 {
        if self.data_dir.is_some() { crate::app::now_ms() } else { self.now + (self.clock * 1000.0) as i64 + self.slept }
    }

    /// Brodie is at the window: here, with input in the last ten minutes.
    pub fn present(&self) -> bool {
        self.presence.present(self.presence_wall())
    }

    /// Input at window clock `clock`.
    pub fn input(&mut self, clock: f64) {
        self.clock = self.clock.max(clock);
        let now = self.presence_wall();
        self.presence.input(now);
    }

    /// The selected row's sheet doesn't skip its dot unless Brodie is looking at it.
    pub fn shows_dot(&self, target: &Target, unseen: bool) -> bool {
        unseen && !(self.selected.as_ref() == Some(target) && self.present())
    }

    /// Home: nothing selected.
    pub fn go_home(&mut self) {
        self.select(None);
    }

    /// The focus hook. Any focus toasts a draft lost while away; ending an away period of
    /// [`AWAY`] or more is coming back.
    pub fn window_focus(&mut self, focused: bool, clock: f64, pressing: bool) {
        self.clock = self.clock.max(clock);
        self.seen.restart();
        if !focused {
            self.swallow.disarm();
        }
        let back = self.presence.focus(focused, self.presence_wall());
        if focused {
            self.toast_lost_draft();
            self.look_at_files_again();
        }
        if back {
            self.came_back(pressing);
        }
    }

    /// The power hook: a screen lock, sleep or switched-out session is away like a blur, and
    /// whichever of unlock, wake or the session coming back ends a long enough away period is
    /// coming back. A dark wake (Power Nap) doesn't end sleep.
    pub fn power(&mut self, event: rune::PowerEvent, clock: f64, pressing: bool) {
        self.clock = self.clock.max(clock);
        let now = self.presence_wall();
        let back = match event {
            rune::PowerEvent::ScreenLocked => self.presence.lock(true, now),
            rune::PowerEvent::ScreenUnlocked => self.presence.lock(false, now),
            rune::PowerEvent::WillSleep => self.presence.sleep(true, now),
            rune::PowerEvent::DidWake { user: true } => self.presence.sleep(false, now),
            rune::PowerEvent::SessionInactive => self.presence.session(true, now),
            rune::PowerEvent::SessionActive => self.presence.session(false, now),
            _ => return,
        };
        self.seen.restart();
        if back {
            self.toast_lost_draft();
            self.came_back(pressing);
        }
    }

    fn toast_lost_draft(&mut self) {
        if let Some((handle, draft)) = self.lost_draft.take() {
            let text = format!("{handle} closed while you were away; your unsent draft went with it: {}", short(&draft));
            self.actions.say(text, self.clock);
        }
    }

    /// Coming back: a new look, a read of what closed meanwhile, and the selection drops to home
    /// unless the selected sheet holds an unsent draft or an open edit, or a notification click
    /// just opened it. After a drop the click that focused the window is swallowed (one already
    /// held, when the press came first, too).
    fn came_back(&mut self, pressing: bool) {
        self.home.came_back();
        self.new_look();
        if self.selected.is_some() && self.draft().is_none() && !self.opening() {
            self.go_home();
            self.swallow.arm(self.clock + SWALLOW, pressing);
        }
    }

    /// A pointer press anywhere in the window, before its target hears it: input, and the press
    /// a drop swallows when it is the focusing click (see [`swallows`]).
    pub fn pointer_down(&mut self, clock: f64, activation: Option<PressActivation>) {
        self.input(clock);
        self.swallow.press(activation, clock);
    }

    /// Whether the click being handled is the swallowed one; a press handler acts only when not.
    pub fn take_swallowed(&mut self) -> bool {
        self.swallow.take()
    }

    /// The selected sheet's unsent draft, or the open edit (an empty draft), if any.
    pub fn draft(&self) -> Option<String> {
        let d = &self.dock;
        let typed = [&d.answer.text, &d.followup.text, &d.steer.text].into_iter().map(|t| t.trim()).find(|t| !t.is_empty());
        match typed {
            Some(text) => Some(text.to_string()),
            None if d.mode != Mode::Proposal => Some(String::new()),
            None => None,
        }
    }

    /// The lead behind `target`: the lead itself, a closed one home holds, or the lead that asked
    /// a question or permission.
    pub(crate) fn lead_of(&self, target: &Target) -> Option<&Lead> {
        match target {
            Target::Closed(id) => self.home.lead(id),
            Target::Lead(id) => self.model.lead(id),
            Target::Question(id) => self.model.question(*id).and_then(|q| self.model.lead(&q.lead_id)),
            Target::Permission(id) => {
                self.model.permission(id).and_then(|p| self.model.lead(&p.session_id).or_else(|| self.model.lead(&p.root_session_id)))
            }
            Target::Handled(_) => None,
        }
    }

    /// The lead whose page the selection shows: an open or closed lead's, or the asker's of a
    /// lead's question, whose sheet is that lead's page with the question on it.
    pub(crate) fn page_lead(&self) -> Option<&Lead> {
        match self.selected.as_ref()? {
            target @ (Target::Lead(_) | Target::Closed(_)) => self.lead_of(target),
            Target::Question(id) => self.model.question(*id).filter(|q| !q.is_ask()).and_then(|q| self.model.lead(&q.lead_id)),
            Target::Permission(_) | Target::Handled(_) => None,
        }
    }

    /// What is on screen and unseen: the selected sheet's lead, or, while the conversation shows
    /// (home, or the chief over a sheet), its unseen "Since you last looked" lines in view.
    fn on_screen(&self) -> Vec<Activity> {
        let target = match &self.selected {
            Some(target) if !self.chief_open => target,
            _ => {
                let shown = self.home.lines().into_iter().filter(|l| self.home.visible.contains(&l.session_id));
                let settled = self.home.leads.iter().filter(|l| self.home.settled.get(&l.session_id) == Some(&activity_at(l)));
                return shown.chain(settled).filter(|l| l.unseen).map(|l| (l.session_id.clone(), activity_at(l))).collect();
            }
        };
        if let Some(q) = self.ask(target) {
            return self.ask_on_screen(q);
        }
        self.lead_of(target).filter(|l| l.unseen).map(|l| vec![(l.session_id.clone(), activity_at(l))]).unwrap_or_default()
    }

    /// Sends `lead.mark_viewed` for `id`; a closed lead joins this look, so it stays listed
    /// until the next coming back. False when it couldn't go (the lead or its chief's host
    /// is gone).
    fn send_viewed(&mut self, id: &str, at: i64) -> bool {
        let (lead, closed) = match self.model.lead(id) {
            Some(lead) => (lead, false),
            None => match self.home.lead(id) {
                Some(lead) => (lead, true),
                None => return false,
            },
        };
        let Some(socket) = self.model.chief_socket(&lead.chief_session_id) else { return false };
        let call = Call { socket, method: "lead.mark_viewed".into(), params: json!({"session_id": id}) };
        self.actions.read(call, Read::MarkViewed((id.to_string(), at)));
        if closed {
            self.home.look.insert(id.to_string());
        }
        true
    }

    /// Sends a mark, or when it can't go, tries it again after [`RETRY`] like a failed one.
    fn send_or_retry(&mut self, activity: Activity) {
        if !self.send_viewed(&activity.0, activity.1) {
            self.seen.failed(&activity, self.clock);
        }
    }

    /// Marks viewed what has been on screen unseen for a second while Brodie is present and no
    /// overlay covers it, once per activity time.
    pub fn mark_viewed(&mut self) {
        let (model, home) = (&self.model, &self.home);
        self.seen.prune(|id| model.lead(id).is_some() || home.lead(id).is_some() || crate::asks::seen_ask(id).is_some());
        let looking = (self.present() && !self.overlays.any_open()).then(|| self.on_screen());
        for activity in self.seen.tick(looking, self.clock) {
            match crate::asks::seen_ask(&activity.0) {
                Some(ask) => self.see_ask(ask),
                None => self.send_or_retry(activity),
            }
        }
    }

    /// Brodie's own action on `target` went out: it never leaves its lead dotted.
    pub fn acted_on(&mut self, target: &Target) {
        if let Some(id) = self.ask(target).map(|q| q.question_id) {
            self.see_ask(id);
            return;
        }
        let Some(activity) = self.lead_of(target).filter(|l| l.unseen).map(|l| (l.session_id.clone(), activity_at(l))) else {
            return;
        };
        if self.seen.sent(activity.clone()) {
            self.send_or_retry(activity);
        }
    }

    /// Settles a closed lead home holds: it leaves "Since you last looked" until it does
    /// something newer, and is marked viewed if it wasn't. Opening it, or Mark seen, does this.
    pub fn settle(&mut self, id: &str) {
        let Some((id, at, unseen)) = self.home.lead(id).map(|l| (l.session_id.clone(), activity_at(l), l.unseen)) else { return };
        self.home.settled.insert(id.clone(), at);
        if unseen && self.seen.sent((id.clone(), at)) {
            self.send_or_retry((id.clone(), at));
        }
        self.home.look.remove(&id);
    }

    /// Mark all seen: settles every line home lists now.
    pub fn settle_all(&mut self) {
        let ids: Vec<String> = self.home.lines().iter().map(|l| l.session_id.clone()).collect();
        for id in ids {
            self.settle(&id);
        }
    }

    /// A `lead.mark_viewed` came back; a failure is tried again later. The first `forbidden`
    /// in a run is toasted, since otherwise nothing says why dots never clear.
    pub fn viewed_arrived(&mut self, activity: (String, i64), failed: Option<String>) -> bool {
        let Some(reason) = failed else { return false };
        self.seen.failed(&activity, self.clock);
        if reason == "forbidden" && !self.told_forbidden {
            self.told_forbidden = true;
            self.actions.say(FORBIDDEN, self.clock);
            return true;
        }
        false
    }

    /// Reads the chief's closed leads once the hosts settle, on coming back, when a lead closes,
    /// and every minute while home shows.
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
        let params = json!({"chief_session_id": chief, "include_closed": true, "closed_since": window_start(self.wall())});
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
            Ok(list) => {
                self.home.leads = list.into_iter().filter(|l| l.display_state == DisplayState::Closed).collect();
                let leads = &self.home.leads;
                self.home.settled.retain(|id, _| leads.iter().any(|l| &l.session_id == id));
            }
            Err(why) => self.actions.say(format!("Couldn't read the closed leads: {why}"), self.clock),
        }
        true
    }

    /// Reads the chief's leads closed in the last month once the hosts settle and on coming
    /// back, so a mention of one links to it.
    pub fn ask_known(&mut self) {
        if !self.home.known_stale || !self.model.settled() || self.clock < self.home.known_retry_at {
            return;
        }
        let Some((chief, socket)) = self.model.chief().and_then(|chief| self.model.chief_socket(&chief).map(|socket| (chief, socket)))
        else {
            return;
        };
        let params = json!({"chief_session_id": chief, "include_closed": true, "closed_since": self.wall() - KNOWN_FOR});
        self.actions.read(Call { socket, method: "lead.list".into(), params }, Read::Known);
        self.home.known_stale = false;
    }

    /// The catalogue came back; a failed read is tried again after a minute.
    pub fn known_arrived(&mut self, result: Result<Vec<Lead>, String>) -> bool {
        let Ok(list) = result else {
            self.home.known_stale = true;
            self.home.known_retry_at = self.clock + 60.0;
            return false;
        };
        self.home.known = list.into_iter().filter(|l| l.display_state == DisplayState::Closed).collect();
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
            display_state: DisplayState::Closed,
            closed_by: by.into(),
            closed_at,
            last_activity_at: closed_at,
            unseen,
            ..Lead::default()
        }
    }

    #[test]
    fn present_means_here_with_input_in_the_last_ten_minutes() {
        let mut p = Presence::default();
        assert!(!p.present(0), "the window starts unfocused");
        assert!(!p.focus(true, 0), "the first focus isn't coming back");
        assert!(p.present(IDLE - 1));
        assert!(!p.present(IDLE), "ten minutes without input is nobody there");
        p.input(IDLE + 5);
        assert!(p.present(IDLE + 5));
        assert_eq!(p.idle_at(IDLE + 5), Some(2 * IDLE + 5));
        assert!(!p.focus(false, 700_000));
        p.input(710_000);
        assert_eq!(p.input_at, IDLE + 5, "input while away doesn't count");
        assert!(!p.focus(true, 710_000), "back after ten seconds isn't coming back");
        assert!(p.present(710_000) && p.input_at == 710_000, "coming back counts as input");
        p.focus(false, 800_000);
        assert!(!p.focus(true, 800_000 + AWAY - 1));
        p.focus(false, 1_000_000);
        assert!(p.focus(true, 1_000_000 + AWAY), "three minutes away and back is coming back");
        assert!(!p.focus(true, 2_000_000), "focus while focused isn't");
        assert_eq!(p.input_at, 1_000_000 + AWAY, "nor is it input");
    }

    #[test]
    fn a_lock_sleep_or_switched_session_is_away_each_on_its_own() {
        let mut p = Presence::default();
        p.focus(true, 0);
        p.lock(true, 1_000);
        assert!(!p.present(1_001), "a locked screen is nobody there, though the window stays key");
        assert!(!p.lock(false, 1_000 + AWAY - 1), "a short lock isn't coming back");
        assert!(p.present(1_000 + AWAY));

        p.sleep(true, 500_000);
        assert!(!p.present(500_001));
        assert!(p.sleep(false, 500_000 + 8 * 3_600_000), "waking from a night's sleep with no lock screen is coming back");
        assert!(p.present(500_000 + 8 * 3_600_000), "and sleep alone doesn't leave presence off");

        let t = 40_000_000;
        p.sleep(true, t);
        p.lock(true, t + 1);
        assert!(!p.sleep(false, t + AWAY), "still locked: not back yet");
        assert!(p.lock(false, t + AWAY + 5), "the unlock that ends the away period is coming back");

        p.session(true, t + 1_000_000);
        p.focus(false, t + 1_000_010);
        assert!(!p.session(false, t + 1_000_000 + AWAY), "the window is still unfocused");
        assert!(p.focus(true, t + 1_000_000 + AWAY + 1));
    }

    #[test]
    fn a_platform_activation_decides_the_swallow_before_the_timer() {
        assert!(swallows(Some(PressActivation::Activating), 9.0, 1.0), "the focusing click, however late");
        assert!(!swallows(Some(PressActivation::Ordinary), 0.1, 1.0), "a click after Cmd-Tab isn't");
        assert!(swallows(Some(PressActivation::Unknown), 1.0, 1.0));
        assert!(!swallows(None, 1.1, 1.0));
    }

    #[test]
    fn a_cancelled_swallow_lets_the_press_in_flight_through_too() {
        let mut swallow = Swallow::default();
        swallow.arm(1.0, true);
        swallow.cancel();
        assert!(!swallow.take(), "the press already held isn't swallowed");
        swallow.press(Some(PressActivation::Activating), 0.5);
        assert!(!swallow.take(), "nor is the focusing click");
    }

    #[test]
    fn a_failed_mark_is_tried_again_after_thirty_seconds_and_gone_leads_are_forgotten() {
        let mut seen = Seen::default();
        let a = || Some(vec![("l1".to_string(), 5)]);
        seen.tick(a(), 0.0);
        assert_eq!(seen.tick(a(), 1.0).len(), 1);
        seen.failed(&("l1".to_string(), 5), 1.0);
        assert!(seen.tick(a(), 2.0).is_empty() && seen.tick(a(), 20.0).is_empty(), "no tight loop");
        assert_eq!(seen.due(20.0), Some(1.0 + RETRY));
        assert!(seen.tick(a(), 31.0).is_empty());
        assert_eq!(seen.tick(a(), 32.0).len(), 1, "tried again once on screen after the wait");
        seen.prune(|_| false);
        assert!(seen.sent(("l1".to_string(), 5)), "a gone lead's marks are forgotten");
    }

    #[test]
    fn activity_falls_back_to_finished_at_on_older_hosts() {
        assert_eq!(activity_at(&Lead { finished_at: 7, ..Lead::default() }), 7);
        assert_eq!(activity_at(&Lead { finished_at: 7, last_activity_at: 9, ..Lead::default() }), 9);
    }

    #[test]
    fn a_sheet_counts_as_seen_after_a_second_on_screen_once_per_activity() {
        let mut seen = Seen::default();
        let a = |at: i64| Some(vec![("l1".to_string(), at)]);
        assert!(seen.tick(a(5), 0.0).is_empty());
        assert_eq!(seen.due(0.0), Some(SEEN));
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
    fn home_lists_only_leads_the_chief_closed_unseen_or_seen_this_look_newest_first() {
        let mut leads = vec![
            closed("old-seen", "chief", 100, false),
            closed("old-unseen", "chief", 200, true),
            closed("yours", "user", 900, true),
            closed("seen-then-closed", "chief", 1_100, false),
            closed("newest", "chief", 1_200, true),
            Lead { session_id: "open".into(), display_state: DisplayState::Done, unseen: true, ..Lead::default() },
        ];
        let mut look = BTreeSet::new();
        let mut settled = BTreeMap::new();
        let ids = |leads: &[Lead], look: &BTreeSet<String>, settled: &BTreeMap<String, i64>| {
            lines(leads, look, settled).iter().map(|l| l.session_id.clone()).collect::<Vec<_>>()
        };
        assert_eq!(ids(&leads, &look, &settled), ["newest", "old-unseen"], "a lead seen before its close isn't new, however recent");
        look.insert("old-seen".to_string());
        assert_eq!(ids(&leads, &look, &settled), ["newest", "old-unseen", "old-seen"], "seen this look stays until the next coming back");
        settled.insert("newest".to_string(), 1_200);
        settled.insert("old-seen".to_string(), 100);
        assert_eq!(ids(&leads, &look, &settled), ["old-unseen"], "settled leaves the list, unseen or not");
        leads[4] = Lead { last_activity_at: 1_300, ..closed("newest", "chief", 1_200, true) };
        assert_eq!(ids(&leads, &look, &settled), ["newest", "old-unseen"], "until it does something newer");
    }

    #[test]
    fn coming_back_clears_the_look_and_wants_a_read() {
        let mut home = Home::default();
        home.put(closed("a", "chief", 10, false));
        home.look.insert("a".into());
        assert_eq!(home.lines().len(), 1);
        home.came_back();
        assert!(home.stale && home.look.is_empty());
        assert!(home.lines().is_empty());
        home.put(Lead { unseen: true, ..closed("a", "chief", 10, true) });
        assert_eq!(home.leads.len(), 1, "a newer copy replaces the held one");
        assert_eq!(home.lines().len(), 1);
    }

    #[test]
    fn the_read_starts_a_day_before_midnight() {
        let now = crate::fixture::NOW;
        assert_eq!(window_start(now), crate::time::midnight(now) - DAY);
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

    const AWAY_S: f64 = AWAY as f64 / 1000.0;
    const IDLE_S: f64 = IDLE as f64 / 1000.0;

    fn runtime(selected: Option<Target>) -> rune::Runtime<State> {
        let mut rt = crate::app::hooks(App::new(spec())).headless_runtime((1440.0, 900.0), Env::new(true, 2.0));
        rt.window_focus(true);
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

    /// Home's `lead.list` reads, not the cost popover's, which read from the summary's start.
    fn lists(rt: &rune::Runtime<State>) -> Vec<Call> {
        let cost_from = rt.state.model.usage.as_ref().map(|u| u.from);
        rt.state
            .actions
            .reads()
            .iter()
            .filter(|c| c.method == "lead.list" && c.params["closed_since"].as_i64() != cost_from)
            .filter(|c| c.params["closed_since"].as_i64().is_some_and(|at| at >= window_start(rt.state.wall()) - 1))
            .cloned()
            .collect()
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

        rt.state.select(Some(Target::Lead("lead-lint".into())));
        rt.frame(1.0 / 60.0);
        click(&mut rt, "wordmark");
        assert_eq!(rt.state.selected, None, "the wordmark goes home");

        rt.state.select(Some(Target::Lead("lead-lint".into())));
        rt.frame(1.0 / 60.0);
        let (x, y) = rt.find("group-Needs you").unwrap();
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-lint".into())), "a group header isn't empty space");
        let scroll = rt.elements().into_iter().find(|e| e.key.as_deref() == Some("queue-scroll")).unwrap().rect;
        let (x, y) = (scroll[0] + 100.0, scroll[1] + scroll[3] - 4.0);
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.selected, None, "empty queue space goes home");

        rt.state.select(Some(Target::Lead("lead-lint".into())));
        rt.state.request_changes();
        rt.frame(1.0 / 60.0);
        rt.state.dock.steer.focused = false;
        let mut tx = rune::Tx::default();
        rt.state.key(&KeyEvent { key: Key::Escape, mods: Mods::default() }, &mut tx);
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-lint".into())), "esc closes an open box first");
        rt.state.key(&KeyEvent { key: Key::Escape, mods: Mods::default() }, &mut tx);
        assert_eq!(rt.state.selected, None, "then goes home");
    }

    #[test]
    fn a_lead_is_marked_viewed_after_a_second_while_present_never_unfocused_or_idle() {
        let mut rt = runtime(Some(Target::Lead("lead-lint".into())));
        step(&mut rt, 0.5);
        assert!(marks(&rt).is_empty(), "not within the second");
        step(&mut rt, 0.6);
        assert_eq!(marks(&rt), ["lead-lint"]);
        let call = rt.state.actions.reads().iter().find(|c| c.method == "lead.mark_viewed").cloned().unwrap();
        assert_eq!(call.socket, "/tmp/anvil-fixture/chief.sock");
        step(&mut rt, 30.0);
        assert_eq!(marks(&rt), ["lead-lint"], "once per activity time");

        let mut rt = runtime(Some(Target::Lead("lead-prune".into())));
        rt.window_focus(false);
        step(&mut rt, 5.0);
        assert!(marks(&rt).is_empty(), "never while the window is in the background");
        rt.state.go_home();
        rt.window_focus(true);
        step(&mut rt, IDLE_S + 1.0);
        let at_home = marks(&rt).len();
        rt.state.select(Some(Target::Lead("lead-prune".into())));
        step(&mut rt, 5.0);
        assert_eq!(marks(&rt).len(), at_home, "nor while nobody has touched it for ten minutes");
        typed(&mut rt, "q");
        step(&mut rt, 0.5);
        assert_eq!(marks(&rt).len(), at_home, "input starts the second");
        step(&mut rt, 1.0);
        assert_eq!(marks(&rt).last().map(String::as_str), Some("lead-prune"));

        let overlays: [fn(&mut State) -> &mut bool; 2] = [|s| &mut s.overlays.cost_open, |s| &mut s.overlays.settings_open];
        for overlay in overlays {
            let mut rt = runtime(Some(Target::Lead("lead-lint".into())));
            *overlay(&mut rt.state) = true;
            step(&mut rt, 3.0);
            assert!(marks(&rt).is_empty(), "nothing counts while an overlay covers the sheet");
            *overlay(&mut rt.state) = false;
            rt.frame(1.0 / 60.0);
            step(&mut rt, 0.9);
            assert!(marks(&rt).is_empty(), "the second starts again once it closes");
            step(&mut rt, 0.2);
            assert_eq!(marks(&rt), ["lead-lint"]);
        }
    }

    #[test]
    fn a_question_on_screen_marks_its_lead_viewed_and_the_selected_row_keeps_its_dot_until_seen() {
        let mut rt = runtime(None);
        let alerts = json!({"session_id": "lead-alerts", "chief_session_id": "chief-topics", "handle": "studio-alerts",
            "display_state": "idle", "unseen": true, "last_activity_at": fixture::NOW});
        let event = crate::api::Event { kind: "lead.changed".into(), key: "lead:lead-alerts".into(), data: alerts, ..Default::default() };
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
        assert_eq!(marks(&rt), ["lead-alerts"]);
    }

    #[test]
    fn coming_back_after_three_minutes_lands_on_home_and_swallows_the_focusing_click() {
        let mut rt = runtime(Some(Target::Lead("lead-lint".into())));
        away(&mut rt, 120.0);
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-lint".into())), "two minutes away isn't coming back");

        let before = lists(&rt).len();
        rt.window_focus(false);
        step(&mut rt, 120.0);
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-lint".into())), "idle or away never drops while away");
        step(&mut rt, 61.0);
        rt.window_focus(true);
        rt.frame(0.05);
        assert_eq!(rt.state.selected, None, "coming back lands on home");
        assert_eq!(lists(&rt).len(), before + 1, "and reads what closed meanwhile");
        click(&mut rt, "row-lead-lead-docs");
        assert_eq!(rt.state.selected, None, "the focusing click is swallowed");
        click(&mut rt, "row-lead-lead-docs");
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-docs".into())), "the next click isn't");

        away(&mut rt, AWAY_S);
        assert_eq!(rt.state.selected, None);
        step(&mut rt, 0.35);
        click(&mut rt, "row-lead-lead-docs");
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-docs".into())), "a click after 300ms isn't swallowed");

        away(&mut rt, AWAY_S);
        typed(&mut rt, "j");
        assert_eq!(rt.state.selected, Some(Target::Question(41)), "keys are never swallowed");

        let mut rt = runtime(None);
        away(&mut rt, AWAY_S);
        click(&mut rt, "row-lead-lead-docs");
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-docs".into())), "nothing dropped, nothing swallowed");
    }

    #[test]
    fn a_screen_lock_counts_as_away_though_the_window_stays_focused() {
        let mut rt = runtime(Some(Target::Lead("lead-lint".into())));
        let clock = rt.state.clock;
        rt.state.power(rune::PowerEvent::ScreenLocked, clock, false);
        step(&mut rt, AWAY_S + 5.0);
        assert!(marks(&rt).is_empty(), "nothing counts as seen behind a locked screen");
        let clock = rt.state.clock;
        rt.state.power(rune::PowerEvent::ScreenUnlocked, clock, false);
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.selected, None, "unlocking after three minutes is coming back");
    }

    #[test]
    fn a_nights_sleep_is_away_by_the_wall_clock_though_the_window_clock_barely_moves() {
        let mut rt = runtime(Some(Target::Lead("lead-lint".into())));
        let clock = rt.state.clock;
        rt.state.power(rune::PowerEvent::WillSleep, clock, false);
        rt.state.slept += 8 * 3_600_000;
        step(&mut rt, 20.0);
        let clock = rt.state.clock;
        rt.state.power(rune::PowerEvent::DidWake { user: true }, clock, false);
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.selected, None, "eight hours asleep is coming back, though the window clock moved 20s");
        assert!(rt.state.present(), "waking with no lock screen leaves Brodie present");

        let mut rt = runtime(Some(Target::Lead("lead-lint".into())));
        let clock = rt.state.clock;
        rt.state.power(rune::PowerEvent::WillSleep, clock, false);
        step(&mut rt, 20.0);
        let clock = rt.state.clock;
        rt.state.power(rune::PowerEvent::DidWake { user: false }, clock, false);
        assert!(!rt.state.present(), "a dark wake isn't Brodie");
        rt.state.power(rune::PowerEvent::DidWake { user: true }, clock, false);
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-lint".into())), "a short nap isn't coming back");
    }

    #[test]
    fn an_action_on_a_lead_marks_it_viewed_when_the_send_goes_out() {
        let mut rt = runtime(Some(Target::Lead("lead-lint".into())));
        rt.window_focus(false);
        let mut tx = rune::Tx::default();
        rt.state.close_lead(&mut tx);
        step(&mut rt, 2.0);
        assert!(marks(&rt).is_empty(), "not while the send is held");
        step(&mut rt, 4.0);
        assert_eq!(marks(&rt), ["lead-lint"], "Brodie's own action never leaves a dot, present or not");
        rt.window_focus(true);
        step(&mut rt, 2.0);
        assert_eq!(marks(&rt), ["lead-lint"], "and the second doesn't send it again");
    }

    #[test]
    fn a_failed_mark_is_sent_again_after_thirty_seconds() {
        let mut rt = runtime(Some(Target::Lead("lead-lint".into())));
        step(&mut rt, 0.5);
        step(&mut rt, 0.6);
        assert_eq!(marks(&rt).len(), 1);
        feed(&mut rt, vec![Update::Viewed { activity: ("lead-lint".into(), 0), failed: Some("not_found".into()) }]);
        assert!(rt.state.actions.notice().is_none(), "an ordinary failure is retried quietly");
        step(&mut rt, 10.0);
        assert_eq!(marks(&rt).len(), 1, "no tight loop");
        step(&mut rt, RETRY);
        step(&mut rt, 1.1);
        assert_eq!(marks(&rt).len(), 2, "tried again");
    }

    #[test]
    fn a_mark_that_cant_go_is_tried_again_after_thirty_seconds() {
        let mut rt = runtime(None);
        let orphaned: Vec<Lead> = fixture::closed_leads()
            .into_iter()
            .map(|mut l| {
                l.chief_session_id = "chief-gone".into();
                l
            })
            .collect();
        feed(&mut rt, vec![Update::Home(Ok(orphaned))]);
        step(&mut rt, 0.5);
        step(&mut rt, 1.0);
        assert!(marks(&rt).is_empty(), "no host holds their chief, so nothing went");
        feed(&mut rt, vec![Update::Home(Ok(fixture::closed_leads()))]);
        step(&mut rt, 10.0);
        assert!(marks(&rt).is_empty(), "waits like a failed mark");
        step(&mut rt, RETRY);
        step(&mut rt, 1.1);
        let mut seen = marks(&rt);
        seen.sort();
        assert_eq!(seen, ["lead-hero", "lead-tidepool"], "then goes, without a relaunch");
    }

    #[test]
    fn a_forbidden_mark_is_toasted_once_a_run_and_still_retried() {
        let mut rt = runtime(Some(Target::Lead("lead-lint".into())));
        step(&mut rt, 0.5);
        step(&mut rt, 0.6);
        assert_eq!(marks(&rt).len(), 1);
        let forbidden = || Update::Viewed { activity: ("lead-lint".into(), 0), failed: Some("forbidden".into()) };
        feed(&mut rt, vec![forbidden()]);
        assert_eq!(rt.state.actions.notice().map(|t| t.text()).as_deref(), Some(FORBIDDEN));
        step(&mut rt, RETRY);
        step(&mut rt, 1.1);
        assert_eq!(marks(&rt).len(), 2, "still tried again");
        assert!(rt.state.actions.notice().is_none());
        feed(&mut rt, vec![forbidden()]);
        assert!(rt.state.actions.notice().is_none(), "never toasted twice in a run");
    }

    #[test]
    fn only_home_lines_in_view_count_as_seen() {
        let mut rt = runtime(None);
        let many: Vec<Lead> = (0..30)
            .map(|i| Lead {
                session_id: format!("lead-{i:02}"),
                chief_session_id: "chief-topics".into(),
                handle: format!("close-{i:02}"),
                label: format!("Closed lead {i}"),
                display_state: DisplayState::Closed,
                closed_by: "chief".into(),
                closed_at: fixture::NOW - i * 60_000,
                last_activity_at: fixture::NOW - i * 60_000,
                unseen: true,
                ..Lead::default()
            })
            .collect();
        feed(&mut rt, vec![Update::Home(Ok(many))]);
        for _ in 0..8 {
            rt.frame(0.25);
        }
        let seen = marks(&rt);
        assert!(seen.contains(&"lead-00".to_string()), "{seen:?}");
        assert!(!seen.contains(&"lead-29".to_string()), "a line below the fold isn't seen: {seen:?}");
        let (x, y) = rt.find("chief-msgs").unwrap();
        rt.pointer_move(x, y);
        rt.wheel(x, y, -5000.0);
        for _ in 0..12 {
            rt.frame(0.25);
        }
        assert!(marks(&rt).contains(&"lead-29".to_string()), "until it scrolls into view");
    }

    #[test]
    fn the_selected_rows_dot_comes_back_when_brodie_goes_idle() {
        let mut rt = runtime(Some(Target::Lead("lead-lint".into())));
        rt.frame(1.0 / 60.0);
        assert!(rt.find("row-lead-lead-lint/new").is_none());
        rt.frame(IDLE_S + 1.0);
        assert!(rt.find("row-lead-lead-lint/new").is_some(), "repainted when presence flips");
    }

    #[test]
    fn a_draft_lost_during_a_short_blur_is_toasted_on_focus() {
        let mut rt = runtime(Some(Target::Lead("lead-decay".into())));
        typed(&mut rt, "a");
        typed(&mut rt, "Pin the toolchain.");
        rt.window_focus(false);
        let closed = json!({"session_id": "lead-decay", "chief_session_id": "chief-topics", "handle": "tide-decay",
            "display_state": "closed", "closed_by": "chief", "closed_at": fixture::NOW});
        let event = crate::api::Event { kind: "lead.changed".into(), key: "lead:lead-decay".into(), data: closed, ..Default::default() };
        feed(&mut rt, vec![Update::Stream("chief".into(), crate::wire::StreamMsg::Event(event))]);
        step(&mut rt, 10.0);
        rt.window_focus(true);
        rt.frame(1.0 / 60.0);
        assert_eq!(
            rt.state.actions.notice().map(|t| t.text()).as_deref(),
            Some("@tide-decay closed while you were away; your unsent draft went with it: Pin the toolchain.")
        );
        assert!(rt.state.lost_draft.is_none());
    }

    #[test]
    fn a_press_before_the_focus_that_drops_is_swallowed_too() {
        let mut rt = runtime(Some(Target::Lead("lead-lint".into())));
        rt.window_focus(false);
        step(&mut rt, AWAY_S + 1.0);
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
        away(&mut rt, AWAY_S + 10.0);
        assert_eq!(rt.state.selected, Some(Target::Question(57)), "an unsent draft keeps its sheet");
        assert_eq!(rt.state.dock.answer.text, "Ten minutes.");

        let mut rt = runtime(Some(Target::Question(41)));
        typed(&mut rt, "e");
        rt.window_focus(false);
        step(&mut rt, AWAY_S);
        rt.window_focus(true);
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.selected, Some(Target::Question(41)), "so does an open edit");

        let mut rt = runtime(Some(Target::Lead("lead-decay".into())));
        typed(&mut rt, "a");
        typed(&mut rt, "Pin the toolchain and retry.");
        rt.window_focus(false);
        let closed = json!({"session_id": "lead-decay", "chief_session_id": "chief-topics", "handle": "tide-decay",
            "display_state": "closed", "closed_by": "chief", "closed_at": fixture::NOW});
        let event = crate::api::Event { kind: "lead.changed".into(), key: "lead:lead-decay".into(), data: closed, ..Default::default() };
        feed(&mut rt, vec![Update::Stream("chief".into(), crate::wire::StreamMsg::Event(event))]);
        step(&mut rt, AWAY_S);
        rt.window_focus(true);
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.selected, None, "a draft whose lead closed can't keep it");
        assert_eq!(
            rt.state.actions.notice().map(|t| t.text()).as_deref(),
            Some("@tide-decay closed while you were away; your unsent draft went with it: Pin the toolchain and retry.")
        );
    }

    #[test]
    fn home_reads_the_chiefs_closed_leads_on_launch_each_minute_on_home_and_when_one_closes() {
        let mut rt = runtime(None);
        let reads = lists(&rt);
        assert_eq!(reads.len(), 1, "read once the hosts settle");
        assert_eq!(reads[0].socket, "/tmp/anvil-fixture/chief.sock");
        let since = crate::time::midnight(fixture::NOW) - DAY;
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
        assert_eq!(order, ["anvil-serve-sse", "tidepool-sync", "dad-hero"], "new lines at the top");

        away(&mut rt, AWAY_S);
        let last = lists(&rt).pop().unwrap();
        assert_eq!(last.params["closed_since"], json!(since), "always from a day before midnight");
        feed(&mut rt, vec![Update::Home(Ok(vec![]))]);
        assert!(rt.state.home.lines().is_empty());
        assert!(rt.find("home").is_none(), "the block hides when nothing is new");
    }

    #[test]
    fn home_lines_count_as_seen_after_a_second_and_stay_until_the_next_coming_back() {
        let mut rt = runtime(None);
        assert!(texts(&rt).iter().any(|t| t == "Since you last looked"));
        for want in
            ["@tidepool-sync", "finished; the chief closed it", "Fix tidepool sync dropping repos on slow fetches", "18m", "@dad-hero"]
        {
            assert!(texts(&rt).iter().any(|t| t == want), "missing {want}: {:?}", texts(&rt));
        }
        assert!(!texts(&rt).iter().any(|t| t == "@my-close" || t == "@old-close"), "only the chief's, and only what's new");
        rt.frame(0.25);
        assert!(marks(&rt).is_empty(), "not before a second on screen");
        for _ in 0..8 {
            rt.frame(0.25);
        }
        let mut seen = marks(&rt);
        seen.sort();
        assert_eq!(seen, ["lead-hero", "lead-tidepool"], "one mark for each line");
        let viewed = viewed_copies();
        feed(&mut rt, vec![Update::Home(Ok(viewed.clone()))]);
        assert_eq!(rt.state.home.lines().len(), 2, "seen this look, still listed");
        assert!(texts(&rt).iter().any(|t| t == "@tidepool-sync"));
        away(&mut rt, AWAY_S);
        feed(&mut rt, vec![Update::Home(Ok(viewed))]);
        assert!(rt.state.home.lines().is_empty(), "gone after the next coming back");
        assert!(rt.find("home").is_none(), "the block hides when nothing is new");
    }

    /// The fixture's closed leads as the server sends them once marked viewed.
    fn viewed_copies() -> Vec<Lead> {
        fixture::closed_leads()
            .into_iter()
            .map(|mut l| {
                l.unseen = false;
                l
            })
            .collect()
    }

    /// A runtime as at launch: home's look empty and its last coming back now.
    fn launched() -> rune::Runtime<State> {
        let mut rt = runtime(None);
        rt.state.home = Home::default();
        rt.frame(1.0 / 60.0);
        rt
    }

    #[test]
    fn a_relaunch_does_not_bring_back_what_was_seen() {
        let mut rt = launched();
        feed(&mut rt, vec![Update::Home(Ok(viewed_copies()))]);
        assert!(rt.state.home.lines().is_empty(), "closed before launch and seen");
        assert!(rt.find("home").is_none(), "{:?}", texts(&rt));

        let mut rt = runtime(None);
        for _ in 0..8 {
            rt.frame(0.25);
        }
        assert_eq!(marks(&rt).len(), 2);
        let answers = viewed_copies()
            .into_iter()
            .filter(|l| l.closed_by == "chief")
            .map(|l| {
                let key = format!("lead:{}", l.session_id);
                let data = json!({"session_id": l.session_id, "chief_session_id": l.chief_session_id, "handle": l.handle,
                    "label": l.label, "display_state": "closed", "closed_by": "chief", "closed_at": l.closed_at,
                    "last_activity_at": l.last_activity_at, "unseen": false});
                let event = crate::api::Event { kind: "lead.changed".into(), key, data, ..Default::default() };
                Update::Stream("chief".into(), crate::wire::StreamMsg::Event(event))
            })
            .collect();
        feed(&mut rt, answers);
        let list: Vec<Lead> = rt.state.home.leads.clone();
        assert!(list.iter().all(|l| !l.unseen || l.closed_by != "chief"), "the server's answer replaced the unseen copies");

        let mut rt = launched();
        feed(&mut rt, vec![Update::Home(Ok(list))]);
        assert!(rt.state.home.lines().is_empty(), "a new run built from the same list lists nothing");
        assert!(rt.find("home").is_none(), "the block hides when nothing is new");
    }

    #[test]
    fn looking_at_home_while_away_marks_nothing_and_the_lines_stay() {
        let shown = |rt: &rune::Runtime<State>| {
            assert_eq!(rt.state.home.lines().len(), 2);
            assert!(texts(rt).iter().any(|t| t == "@tidepool-sync"), "{:?}", texts(rt));
        };

        let mut rt = runtime(None);
        rt.window_focus(false);
        step(&mut rt, AWAY_S + 5.0);
        assert!(marks(&rt).is_empty(), "never while unfocused");
        rt.window_focus(true);
        rt.frame(1.0 / 60.0);
        shown(&rt);

        let mut rt = runtime(None);
        rt.state.home.leads.clear();
        rt.frame(IDLE_S + 1.0);
        assert!(!rt.state.present());
        feed(&mut rt, vec![Update::Home(Ok(fixture::closed_leads()))]);
        step(&mut rt, 5.0);
        assert!(marks(&rt).is_empty(), "never while nobody has touched it for ten minutes");
        shown(&rt);

        let mut rt = runtime(None);
        let clock = rt.state.clock;
        rt.state.power(rune::PowerEvent::ScreenLocked, clock, false);
        step(&mut rt, AWAY_S + 5.0);
        assert!(marks(&rt).is_empty(), "never behind a locked screen");
        let clock = rt.state.clock;
        rt.state.power(rune::PowerEvent::ScreenUnlocked, clock, false);
        rt.frame(1.0 / 60.0);
        shown(&rt);
    }

    #[test]
    fn a_home_line_opens_its_leads_result_read_only() {
        let mut rt = runtime(None);
        click(&mut rt, "home-lead-tidepool");
        assert_eq!(rt.state.selected, Some(Target::Closed("lead-tidepool".into())));
        assert!(rt.find("focus-closed").is_some());
        assert!(rt.find("dock").is_none(), "no dock actions on a closed lead");
        for want in
            ["Closed by the chief", "Fix tidepool sync dropping repos on slow fetches", "$2.01", "Everything in the brief is covered."]
        {
            assert!(texts(&rt).iter().any(|t| t == want), "missing {want}: {:?}", texts(&rt));
        }
        typed(&mut rt, "y");
        typed(&mut rt, "x");
        assert!(rt.state.actions.pending().is_empty(), "keys send nothing from it");
        assert_eq!(marks(&rt), ["lead-tidepool"], "opening it marks it seen at once");
        step(&mut rt, 1.1);
        assert_eq!(marks(&rt), ["lead-tidepool"], "once");
        rt.key(KeyEvent { key: Key::Escape, mods: Mods::default() });
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.selected, None);
        let left: Vec<&str> = rt.state.home.lines().iter().map(|l| l.handle.as_str()).collect();
        assert_eq!(left, ["dad-hero"], "the opened line is settled, the other stays");
    }

    #[test]
    fn mark_seen_settles_one_line_and_mark_all_seen_the_rest() {
        let mut rt = runtime(None);
        click(&mut rt, "home-lead-tidepool/settle");
        assert_eq!(rt.state.selected, None, "the check doesn't open the line");
        assert_eq!(marks(&rt), ["lead-tidepool"]);
        assert!(rt.find("home-lead-tidepool").is_none());
        assert!(rt.find("home-lead-hero").is_some());
        click(&mut rt, "home-settle-all");
        assert_eq!(marks(&rt), ["lead-tidepool", "lead-hero"]);
        assert!(rt.find("home").is_none(), "the block hides when nothing is new");
        step(&mut rt, 2.0);
        assert_eq!(marks(&rt).len(), 2, "nothing marked twice");
        feed(&mut rt, vec![Update::Home(Ok(viewed_copies()))]);
        assert!(rt.state.home.lines().is_empty(), "the server's seen copies stay settled");
    }

    #[test]
    fn a_settles_failed_mark_is_tried_again_though_the_line_is_gone() {
        let mut rt = runtime(None);
        click(&mut rt, "home-lead-tidepool/settle");
        assert_eq!(marks(&rt), ["lead-tidepool"]);
        rt.state.viewed_arrived(
            ("lead-tidepool".into(), activity_at(rt.state.home.lead("lead-tidepool").unwrap())),
            Some("unavailable".into()),
        );
        step(&mut rt, RETRY + 1.0);
        step(&mut rt, SEEN + 0.1);
        assert_eq!(marks(&rt).iter().filter(|m| *m == "lead-tidepool").count(), 2, "sent again after the retry wait");
        assert!(rt.find("home-lead-tidepool").is_none(), "still off the list");
    }

    #[test]
    fn mark_seen_clears_a_line_already_seen_this_look_without_another_mark() {
        let mut rt = runtime(None);
        for _ in 0..8 {
            rt.frame(0.25);
        }
        assert_eq!(marks(&rt).len(), 2);
        feed(&mut rt, vec![Update::Home(Ok(viewed_copies()))]);
        assert_eq!(rt.state.home.lines().len(), 2, "seen this look, still listed");
        click(&mut rt, "home-settle-all");
        assert_eq!(marks(&rt).len(), 2, "already seen: no new mark");
        assert!(rt.state.home.lines().is_empty());
    }

    #[test]
    fn a_lead_seen_before_the_chief_closed_it_never_lists_and_a_settled_one_lists_again_on_new_activity() {
        let mut rt = runtime(None);
        let mut leads = viewed_copies();
        let now = rt.state.wall();
        for lead in &mut leads {
            lead.closed_at = now;
        }
        feed(&mut rt, vec![Update::Home(Ok(leads.clone()))]);
        assert!(rt.state.home.lines().is_empty(), "closed while Brodie is here, but seen before: not new");

        let mut rt = runtime(None);
        click(&mut rt, "home-lead-tidepool/settle");
        let mut later = fixture::closed_leads();
        later[0].last_activity_at = now;
        feed(&mut rt, vec![Update::Home(Ok(later))]);
        assert!(rt.find("home-lead-tidepool").is_some(), "new activity after the settle lists it again");
    }

    #[test]
    fn each_sheet_keeps_its_scroll() {
        let mut rt = crate::app::hooks(App::new(spec())).headless_runtime((1440.0, 260.0), Env::new(true, 2.0));
        rt.state.select(Some(Target::Closed("lead-tidepool".into())));
        rt.frame(0.0);
        rt.frame(0.1);
        let key = "focus-scroll-closed-lead-tidepool";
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
        assert!(rt.find("chief-home").is_some());
        rt.update(|s: &mut State, _: &mut rune::Tx| s.select(Some(Target::Closed("lead-tidepool".into()))));
        rt.frame(0.1);
        rt.frame(0.1);
        let back = rt.scroll_offset_f64(key).unwrap().1;
        assert!((back - scrolled).abs() < 1.0, "back at {back}, left at {scrolled}");
    }
}
