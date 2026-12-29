//! The chief's live side: following its session whenever a chief runs (home draws its
//! conversation, the wordmark counts unread replies, a lead's sheet reads steer receipts from
//! its scope), sliding it over a sheet, sending to it, `c` discuss, and the Chief handled fold.

use std::collections::BTreeSet;

use rune::{TextEdit, Tx};
use serde_json::json;

use crate::actions::{Call, Read};
use crate::api::{DisplayState, Question, TurnTicket};
use crate::app::{Attach, State};
use crate::attachments::{self, Attachment};
use crate::chat::{self, ABOUT, Chat, ChiefNews, Line};
use crate::live::{Follow, Sessions, Stream};
use crate::model::{self, Group, GroupKind, Item, Kind, Target};
use crate::time::midnight;
use crate::transcript::{self, SessionNews};

/// Seconds a leaf not yet seen may wait for its message before the branch is read
/// again: the leaf usually moves just before its `message.created` arrives.
const LEAF_SETTLE: f64 = 1.0;
/// How long to wait before reading the branch again after each failed read, seconds.
const LIST_BACKOFF: [f64; 4] = [2.0, 5.0, 15.0, 60.0];

/// Where reading the chief's branch stands: the leaf last read, a read in flight, failures and
/// when to try again, a leaf not yet seen (and since when), and a resync that forces a read.
#[derive(Clone, Debug, Default)]
pub struct ChiefSync {
    pub listed: Option<String>,
    pub listing: bool,
    pub failures: usize,
    pub retry_at: f64,
    pub unseen: Option<(String, f64)>,
    pub force: bool,
}

/// The chief's conversation pane, held for one chief: its conversation, the stream that feeds
/// it, where reading its branch stands, and streamed text not yet painted, which following
/// another chief starts again; and the compaction folds open, by message ID, which stay, so a
/// chief that comes back finds its folds as they were.
#[derive(Default)]
pub struct ChiefPane {
    pub chat: Option<Chat>,
    follower: Option<Follow>,
    pub sync: ChiefSync,
    pub compactions_open: BTreeSet<String>,
    /// The chief's reply has streamed text not yet painted.
    stream_dirty: bool,
}

/// When streamed text paints: [`ChiefPane::stream_paint`].
#[derive(Clone, Copy, Debug, PartialEq)]
pub enum StreamPaint {
    /// Nothing streamed waits.
    Idle,
    Now,
    /// Too soon after the last paint: at this clock time.
    At(f64),
}

impl ChiefPane {
    /// The conversation and its branch reads, if they are `chief`'s: news and replies for a
    /// chief that has gone are dropped.
    fn held(&mut self, chief: &str) -> Option<(&mut Chat, &mut ChiefSync)> {
        let chat = self.chat.as_mut().filter(|chat| chat.chief == chief)?;
        Some((chat, &mut self.sync))
    }

    /// Follows `chief`: drops what was held for another chief (closing its stream), opens the
    /// stream on the socket `socket_of` finds unless one is open, and gives back the
    /// conversation and its branch reads.
    fn follow(&mut self, chief: &str, socket_of: impl FnOnce() -> Option<String>, sessions: &mut Sessions) -> (&Chat, &mut ChiefSync) {
        if self.chat.as_ref().is_some_and(|chat| chat.chief != chief) {
            self.unfollow(sessions);
            let compactions_open = std::mem::take(&mut self.compactions_open);
            *self = ChiefPane { compactions_open, ..ChiefPane::default() };
        }
        if self.follower.is_none()
            && let Some(socket) = socket_of()
        {
            self.follower = Some(sessions.open(&socket, Stream::Chief(chief.to_string()), None));
        }
        (self.chat.get_or_insert_with(|| Chat::new(chief)), &mut self.sync)
    }

    /// The chief's reply streamed text, which paints with [`ChiefPane::stream_paint`].
    fn streamed(&mut self) {
        self.stream_dirty = true;
    }

    /// When streamed text paints, the window having last painted at `painted_at`: at most once a
    /// `chat::STREAM_FRAME`. `Now` counts it painted.
    pub fn stream_paint(&mut self, clock: f64, painted_at: f64) -> StreamPaint {
        if !self.stream_dirty {
            return StreamPaint::Idle;
        }
        if clock - painted_at < chat::STREAM_FRAME {
            return StreamPaint::At(painted_at + chat::STREAM_FRAME);
        }
        self.stream_dirty = false;
        StreamPaint::Now
    }

    /// Closes the stream and forgets a read in flight; the conversation stays.
    fn unfollow(&mut self, sessions: &mut Sessions) {
        if let Some(follow) = self.follower.take() {
            sessions.close(follow);
        }
        self.sync.listing = false;
    }
}

/// Seconds between reads of the Chief handled fold while it is open, or while closed after a
/// question changes.
pub const HANDLED_EVERY: f64 = 60.0;
/// The soonest the open fold reads again after a question changes, seconds.
const HANDLED_SOON: f64 = 10.0;
/// How many questions a fold read asks for.
const HANDLED_LIMIT: i64 = 200;
/// How far before midnight the read asks from, ms: `since` filters on when a question was
/// asked, and one asked yesterday may have been handled today.
const ASKED_BEFORE: i64 = 48 * 3_600_000;

/// The Chief handled fold: whether it is open, its questions, and when they were last read.
#[derive(Clone, Debug, Default)]
pub struct HandledFold {
    pub open: bool,
    pub questions: Vec<Question>,
    /// When `question.list` was last asked for, on the window clock.
    asked: Option<f64>,
    /// A question changed (or the fold opened) since the last read.
    stale: bool,
}

impl HandledFold {
    /// Opens or closes the fold; opening reads it again (at most every 10s).
    pub fn toggle(&mut self) {
        self.open = !self.open;
        if self.open {
            self.stale = true;
        }
    }

    /// A question changed, so the fold reads again.
    pub fn changed(&mut self) {
        self.stale = true;
    }

    /// Whether a read is due at `clock`: the first, then again after a question changes (or the
    /// fold opens) at most every 10s while open and every minute while closed, and every minute
    /// while open regardless.
    fn due(&self, clock: f64) -> bool {
        match self.asked {
            None => true,
            Some(at) if self.open => (self.stale && clock - at >= HANDLED_SOON) || clock - at >= HANDLED_EVERY,
            Some(at) => self.stale && clock - at >= HANDLED_EVERY,
        }
    }

    fn asked_at(&mut self, clock: f64) {
        self.asked = Some(clock);
        self.stale = false;
    }

    /// When the fold next needs a read, if one is waiting.
    pub fn next_read(&self) -> Option<f64> {
        let at = self.asked?;
        if self.open {
            Some(if self.stale { at + HANDLED_SOON } else { at + HANDLED_EVERY })
        } else {
            self.stale.then_some(at + HANDLED_EVERY)
        }
    }

    pub fn question(&self, id: i64) -> Option<&Question> {
        self.questions.iter().find(|q| q.question_id == id)
    }
}

/// The questions the chief answered or dismissed itself today (resolved since local midnight
/// before `now`), newest first.
pub fn handled_only(list: Vec<Question>, now: i64) -> Vec<Question> {
    let today = midnight(now);
    let mut out: Vec<Question> = list
        .into_iter()
        .filter(|q| q.chief.as_ref().is_some_and(|c| c.verdict == "answered" || c.verdict == "dismissed") && q.resolved_at >= today)
        .collect();
    out.sort_by(|a, b| b.resolved_at.cmp(&a.resolved_at).then_with(|| b.question_id.cmp(&a.question_id)));
    out
}

fn first_line(text: &str) -> String {
    text.lines().map(str::trim).find(|line| !line.is_empty()).unwrap_or_default().to_string()
}

/// A handled question's answer as the fold writes it: the chief's answer, or `dismissed`.
pub fn handled_answer(q: &Question) -> String {
    if q.chief.as_ref().is_some_and(|c| c.verdict == "dismissed") || q.state == "dismissed" {
        "dismissed".to_string()
    } else {
        first_line(&q.answer)
    }
}

impl State {
    pub fn toggle_chief(&mut self) {
        self.set_chief_open(!self.chief_open);
    }

    pub fn set_chief_open(&mut self, open: bool) {
        let open = open && self.selected.is_some();
        if self.chief_open == open {
            return;
        }
        self.chief_open = open;
        self.seen.restart();
        self.unread.visible.clear();
        self.home.visible.clear();
        if open {
            self.new_look();
        }
    }

    pub fn follow_chief(&mut self) {
        let Some(chief) = self.model.chief() else {
            self.chief_pane.unfollow(&mut self.sessions);
            return;
        };
        let model = &self.model;
        let (chat, sync) = self.chief_pane.follow(&chief, || model.chief_socket(&chief), &mut self.sessions);
        let Some(leaf) = chat.leaf.clone().filter(|_| !sync.listing && self.clock >= sync.retry_at) else { return };
        if sync.listed.as_ref() == Some(&leaf) && !sync.force {
            return;
        }
        if !sync.force && !chat.lines.is_empty() && chat.holds(&leaf) {
            sync.listed = Some(leaf);
            return;
        }
        if !sync.force && !chat.lines.is_empty() {
            match &sync.unseen {
                Some((held, at)) if *held == leaf && self.clock - at >= LEAF_SETTLE => {}
                Some((held, _)) if *held == leaf => return,
                _ => {
                    sync.unseen = Some((leaf, self.clock));
                    return;
                }
            }
        }
        let Some(socket) = self.model.chief_socket(&chief) else { return };
        let call = Call { socket, method: "message.branch_path".into(), params: json!({"session_id": chief, "leaf_id": leaf}) };
        self.actions.read(call, Read::ChiefMessages { chief, leaf });
        sync.listing = true;
    }

    /// The branch came back: take it; a failed read tries again after 2s, 5s, 15s, then every
    /// minute.
    pub fn chief_lines(&mut self, chief: &str, leaf: &str, lines: Option<(Vec<Line>, Vec<String>)>) -> bool {
        let Some((chat, sync)) = self.chief_pane.held(chief) else { return false };
        sync.listing = false;
        let Some((lines, ids)) = lines else {
            sync.retry_at = self.clock + LIST_BACKOFF[sync.failures.min(LIST_BACKOFF.len() - 1)];
            sync.failures += 1;
            return false;
        };
        chat.set_lines(lines, ids);
        *sync = ChiefSync { listed: Some(leaf.to_string()), ..ChiefSync::default() };
        true
    }

    /// When the chief side next needs a look: a read's retry, or an unseen leaf settling.
    pub fn chief_due(&self) -> Option<f64> {
        let sync = &self.chief_pane.sync;
        let retry = (sync.retry_at > self.clock).then_some(sync.retry_at);
        let leaf = sync.unseen.as_ref().map(|(_, at)| at + LEAF_SETTLE);
        retry.into_iter().chain(leaf).min_by(f64::total_cmp)
    }

    /// News from the chief's stream. Streamed text waits for the next paint (at most thirty a
    /// second); lead calls feed the selected lead's steer receipts.
    pub fn chief_news(&mut self, chief: &str, news: ChiefNews) -> bool {
        let Some((chat, _)) = self.chief_pane.held(chief) else { return false };
        let streamed = matches!(news, ChiefNews::Append(_));
        let was_streaming = chat.streaming();
        let (changed, calls, relist) = chat.apply(news);
        let mut visible = (changed && !streamed) || (streamed && !was_streaming && chat.streaming());
        if streamed && changed && self.chief_shown() {
            self.chief_pane.streamed();
        }
        for call in calls {
            self.timeline_call(&call);
            let Some(t) = self.followed.of_mut(&call.session_id) else { continue };
            let applied = t.apply(SessionNews::Call(call));
            visible |= applied.visible;
            if let Some(call) = applied.lead_call {
                let before = self.receipts.clone();
                transcript::deliver(&mut self.receipts, &call);
                visible |= before != self.receipts;
            }
        }
        if relist {
            self.chief_pane.sync.force = true;
        }
        visible
    }

    /// ⌘Enter in the composer: sends to the chief at once (no hold), with what the tray holds,
    /// showing the prompt now.
    pub fn send_chief(&mut self, tx: &mut Tx) {
        let text = crate::compose::sendable(&self.composer.text);
        if text.is_empty() {
            if !self.tray.items.is_empty() {
                self.actions.say("Write a message to go with the attachments", tx.clock());
            }
            return;
        }
        let Some((chief, socket)) = self.model.chief().and_then(|chief| self.model.chief_socket(&chief).map(|socket| (chief, socket)))
        else {
            self.actions.say("No chief is running", tx.clock());
            return;
        };
        let queued: usize = self.chief_pane.chat.as_ref().map_or(0, |chat| chat.queued.iter().map(|queued| queued.bytes).sum());
        if !self.tray.items.is_empty() && queued + self.tray.bytes() > attachments::MAX_TOTAL {
            self.actions.say("Queued prompts already hold attachments: send this once they start", tx.clock());
            return;
        }
        let prompt = match self.attach.take() {
            Some(attach) => format!("{ABOUT}{}\n\n{text}", attach.quote()),
            None => text.clone(),
        };
        let (quote, shown) = chat::split_quote(&prompt);
        let files = self.tray.take();
        let mut params = json!({"session_id": chief, "prompt": prompt});
        if !files.is_empty() {
            let wire: Vec<_> = files.iter().map(Attachment::wire).collect();
            params["input"] = json!({"text": prompt, "attachments": wire});
        }
        let at = self.wall();
        self.read_all();
        let chat = self.chief_pane.chat.get_or_insert_with(|| Chat::new(&chief));
        let local = chat.push_pending(&shown, quote, files.iter().map(|file| file.name.clone()).collect(), at);
        let call = Call { socket, method: "turn.submit".into(), params };
        self.actions.read(call, Read::Turn { local, prompt, files });
        self.composer = TextEdit::default();
        self.composer.focused = true;
        tx.scroll_into_view("chief-end");
    }

    /// `turn.submit` came back: a queued prompt moves under the composer; a refusal takes the
    /// prompt as sent (a `c` quote as its text) and its attachments back into the composer and
    /// says why.
    pub fn turned(&mut self, local: &str, prompt: &str, files: Vec<Attachment>, result: Result<TurnTicket, String>) -> bool {
        let Some(chat) = self.chief_pane.chat.as_mut() else { return false };
        match result {
            Ok(ticket) if ticket.disposition == "queued" => {
                chat.queue_pending(local, prompt, files.iter().map(|file| file.content.len()).sum())
            }
            Ok(_) => {}
            Err(why) => {
                chat.drop_pending(local);
                let restore = self.composer.text.trim().is_empty() && self.tray.items.is_empty() && self.attach.is_none();
                let mut said = format!("Not sent to the chief: {why}");
                if restore {
                    self.composer = TextEdit::new(prompt);
                    self.tray.restore(files);
                } else {
                    said.push_str(" (not put back: the composer holds a new draft or attachments)");
                }
                self.actions.say(said, self.clock);
            }
        }
        true
    }

    /// What `c` attaches for the selected row: its handle, kind word and snippet.
    pub fn attachment(&self) -> Option<Attach> {
        self.attachment_for(self.selected.as_ref()?)
    }

    /// The line a quote from `target`'s sheet is headed with, `About @handle (kind):`: its `c`
    /// handle and kind, a finished or closed lead's quote being from its report and a question's
    /// naming its ID (and whether it's closed, since the chief can't answer it then). None when the
    /// item has no `@handle` to name, such as a permission whose lead has gone.
    pub fn quote_heading(&self, target: &Target) -> Option<String> {
        let attach = self.attachment_for(target)?;
        let kind = match target {
            Target::Lead(_) if attach.kind == DisplayState::Done.as_str() => "report".to_string(),
            Target::Closed(_) => "report".to_string(),
            Target::Question(id) if self.ask(target).is_none() => {
                format!("{}question q{id}", if self.model.awaits_answer(target) { "" } else { "closed " })
            }
            Target::Handled(id) => format!("chief handled q{id}"),
            _ => attach.kind,
        };
        (attach.handle.starts_with('@') && attach.handle.len() > 1).then(|| chat::sheet_heading(&attach.handle, &kind))
    }

    fn attachment_for(&self, target: &Target) -> Option<Attach> {
        let handle = self.handle_of(target);
        if let Some(q) = self.ask(target) {
            let snippet = crate::model::question_title(&q.body).0;
            return Some(Attach { handle: model::at_handle(model::CHIEF_HANDLE), kind: format!("ask q{}", q.question_id), snippet });
        }
        let (kind, snippet) = match target {
            Target::Question(id) => ("question".to_string(), crate::model::question_title(&self.model.question(*id)?.body).0),
            Target::Permission(id) => {
                let p = self.model.permission(id)?;
                let chiefs = self.model.chief().is_some_and(|chief| p.session_id == chief);
                let handle = if chiefs && !handle.starts_with('@') { model::at_handle(model::CHIEF_HANDLE) } else { handle };
                let snippet = if p.input.is_empty() { first_line(&p.description) } else { first_line(&p.input) };
                return Some(Attach { handle, kind: "permission".into(), snippet });
            }
            Target::Lead(id) => {
                let lead = self.model.lead(id)?;
                match lead.display_state {
                    DisplayState::Error => ("error".to_string(), model::headline(lead)),
                    state => (state.as_str().to_string(), model::label(lead)),
                }
            }
            Target::Closed(id) => ("closed".to_string(), model::label(self.home.lead(id)?)),
            Target::Handled(id) => {
                let q = self.handled.question(*id)?;
                let handle = model::at_handle(&q.handle);
                return Some(Attach {
                    handle,
                    kind: "chief handled".into(),
                    snippet: format!("{} → {}", crate::model::question_title(&q.body).0, handled_answer(q)),
                });
            }
        };
        Some(Attach { handle, kind, snippet })
    }

    pub fn discuss(&mut self) {
        self.set_chief_open(true);
        self.attach = self.attachment();
        self.composer.focused = true;
    }

    /// Reads the fold's questions once the hosts have answered and whenever the fold says a read
    /// is due (its count shows while closed).
    pub fn ask_handled(&mut self, clock: f64) {
        if !self.handled.due(clock) || !self.model.settled() {
            return;
        }
        let Some((chief, socket)) = self.model.chief().and_then(|chief| self.model.chief_socket(&chief).map(|socket| (chief, socket)))
        else {
            return;
        };
        let since = midnight(self.now) - ASKED_BEFORE;
        let params = json!({"chief_session_id": chief, "since": since, "limit": HANDLED_LIMIT});
        self.actions.read(Call { socket, method: "question.list".into(), params }, Read::Handled);
        self.handled.asked_at(clock);
    }

    /// `question.list` came back; a refusal says why in the notice slot.
    pub fn handled_arrived(&mut self, result: Result<Vec<Question>, String>) -> bool {
        match result {
            Ok(list) => self.handled.questions = handled_only(list, self.now),
            Err(why) => self.actions.say(format!("Couldn't read the Chief handled questions: {why}"), self.clock),
        }
        true
    }

    /// The fold's rows while it is open, as a group the cursor moves through after the rest.
    pub fn handled_group(&self) -> Option<Group> {
        self.handled.open.then(|| Group {
            kind: GroupKind::Handled,
            items: self
                .handled
                .questions
                .iter()
                .map(|q| {
                    let mut item = Item::new(
                        Target::Handled(q.question_id),
                        Kind::Handled,
                        model::at_handle(&q.handle),
                        crate::model::question_title(&q.body).0,
                        q.resolved_at,
                    );
                    item.status = crate::model::plain_inline(&handled_answer(q));
                    item
                })
                .collect(),
        })
    }
}

#[cfg(test)]
mod tests {
    use std::sync::mpsc;

    use rune::{App, ClipboardContent, Env, Key, KeyEvent, Mods};
    use serde_json::json;

    use super::*;
    use crate::app::spec;
    use crate::chat::{ChiefNews, Role};
    use crate::live::Sessions;
    use crate::model::Update;
    use crate::palette::Overlay;
    use crate::wire::StreamMsg;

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

    fn typed(rt: &mut rune::Runtime<State>, keys: &str) {
        press(rt, Key::Text(keys.into()), Mods::default());
    }

    fn texts(rt: &rune::Runtime<State>) -> Vec<String> {
        rt.elements().into_iter().filter_map(|e| e.text).collect()
    }

    fn feed(rt: &mut rune::Runtime<State>, updates: Vec<Update>) {
        let (tx, inbox) = mpsc::channel();
        rt.state.inbox = Some(inbox);
        for update in updates {
            tx.send(update).unwrap();
        }
        rt.frame(1.0 / 60.0);
    }

    fn calls(rt: &rune::Runtime<State>, method: &str) -> Vec<Call> {
        rt.state.actions.reads().iter().filter(|c| c.method == method).cloned().collect()
    }

    fn streams(rt: &rune::Runtime<State>) -> (Vec<String>, usize) {
        match &rt.state.sessions {
            Sessions::Capture { opened, closed, .. } => (opened.clone(), closed.len()),
            Sessions::Live { .. } => unreachable!(),
        }
    }

    #[test]
    fn backslash_the_rail_and_the_close_button_slide_the_chief_over_a_sheet() {
        let mut rt = runtime(Some(Target::Question(41)));
        assert!(rt.find("chief-rail").is_some() && rt.find("chief-pane").is_none());
        assert!(!texts(&rt).iter().any(|t| t.contains("in the queue under Working")), "the sheet holds the main area");
        typed(&mut rt, "\\");
        assert!(rt.find("chief-pane").is_some(), "slid in over the sheet");
        assert!(rt.find("focus-title").is_some(), "the sheet stays under it");
        assert!(texts(&rt).iter().any(|t| t.contains("in the queue under Working")), "{:?}", texts(&rt));
        rt.click("chief-close");
        rt.frame(1.0 / 60.0);
        assert!(!rt.state.chief_open);
        rt.click("chief-rail");
        rt.frame(1.0 / 60.0);
        assert!(rt.state.chief_open);
        press(&mut rt, Key::Escape, Mods::default());
        assert!(!rt.state.chief_open, "esc slides it out");
        assert!(rt.state.selected.is_some(), "and keeps the sheet");
        typed(&mut rt, "\\");
        rt.state.go_home();
        rt.frame(1.0);
        assert!(!rt.state.chief_open && rt.find("chief-pane").is_none() && rt.find("chief-rail").is_none(), "home is the conversation");
        assert!(rt.find("chief-home").is_some());
        typed(&mut rt, "\\");
        assert!(!rt.state.chief_open, "nothing slides in on home");
    }

    fn chief(news: ChiefNews) -> Update {
        Update::Chief { chief: "chief-topics".into(), news }
    }

    fn snapshot(leaf: &str) -> ChiefNews {
        ChiefNews::Snapshot { calls: vec![], busy: None, queue: None, leaf: Some(leaf.into()), todos: None, again: false }
    }

    #[test]
    fn the_pane_follows_the_chief_and_reads_the_branch_its_leaf_ends() {
        let mut rt = runtime(Some(Target::Permission("perm-1".into())));
        assert_eq!(streams(&rt), (vec!["session:chief-topics".to_string()], 0), "followed whatever is selected: the rail counts");
        assert!(calls(&rt, "message.branch_path").is_empty(), "the leaf isn't known yet");

        feed(&mut rt, vec![chief(snapshot("c9"))]);
        assert!(calls(&rt, "message.branch_path").is_empty(), "a leaf not yet seen gets a moment for its message");
        rt.frame(1.1);
        rt.frame(1.0 / 60.0);
        let reads = calls(&rt, "message.branch_path");
        assert_eq!(reads.len(), 1);
        assert_eq!(reads[0].params, json!({"session_id": "chief-topics", "leaf_id": "c9"}));

        feed(&mut rt, vec![Update::ChiefLines { chief: "chief-topics".into(), leaf: "c9".into(), lines: None }]);
        rt.frame(1.0);
        assert_eq!(calls(&rt, "message.branch_path").len(), 1, "a failed read waits 2s");
        rt.frame(1.1);
        rt.frame(1.0 / 60.0);
        assert_eq!(calls(&rt, "message.branch_path").len(), 2);
        feed(&mut rt, vec![Update::ChiefLines { chief: "chief-topics".into(), leaf: "c9".into(), lines: None }]);
        rt.frame(4.0);
        assert_eq!(calls(&rt, "message.branch_path").len(), 2, "then 5s");
        rt.frame(1.1);
        rt.frame(1.0 / 60.0);
        assert_eq!(calls(&rt, "message.branch_path").len(), 3);

        let line = Line {
            id: "c9".into(),
            role: Role::Chief,
            parts: vec![(0, "Done.".into())],
            quote: None,
            at: 0,
            pending: false,
            finish: String::new(),
            files: Vec::new(),
            compacted: None,
        };
        feed(
            &mut rt,
            vec![Update::ChiefLines {
                chief: "chief-topics".into(),
                leaf: "c9".into(),
                lines: Some((vec![line], vec!["c8".into(), "c9".into()])),
            }],
        );
        feed(&mut rt, vec![chief(ChiefNews::Session { leaf: Some("c8".into()), todos: Vec::new() })]);
        rt.frame(2.0);
        assert_eq!(calls(&rt, "message.branch_path").len(), 3, "a leaf the pane holds needs no read");

        typed(&mut rt, "\\");
        typed(&mut rt, "\\");
        assert_eq!(streams(&rt).1, 0, "sliding the chief in and out keeps the stream");
        assert!(rt.state.chief_pane.chat.is_some());
    }

    fn chiefs_become(rt: &mut rune::Runtime<State>, ids: &[&str]) {
        for host in rt.state.model.hosts.values_mut() {
            host.endpoint.chief_session_ids = ids.iter().map(|id| id.to_string()).collect();
            host.info = None;
            host.instance = None;
        }
        rt.frame(0.1);
    }

    #[test]
    fn following_another_chief_starts_the_pane_again_and_closes_the_old_stream() {
        let mut rt = runtime(None);
        assert_eq!(streams(&rt), (vec!["session:chief-topics".to_string()], 0));
        rt.state.chief_pane.compactions_open.insert("c0".into());
        rt.state.chief_pane.sync = ChiefSync { listed: Some("c9".into()), failures: 2, ..ChiefSync::default() };

        chiefs_become(&mut rt, &["chief-new"]);
        assert_eq!(streams(&rt), (vec!["session:chief-topics".to_string(), "session:chief-new".to_string()], 1));
        let pane = &rt.state.chief_pane;
        assert_eq!(pane.chat.as_ref().map(|chat| chat.chief.as_str()), Some("chief-new"));
        assert!(pane.chat.as_ref().is_some_and(|chat| chat.lines.is_empty()), "the old chief's conversation goes");
        assert!(pane.sync.listed.is_none() && pane.sync.failures == 0, "and so do its reads");
        assert!(pane.compactions_open.contains("c0"), "folds stay open by message ID, for a chief that comes back");

        rt.state.chief_pane.sync.listing = true;
        assert!(!rt.state.chief_lines("chief-topics", "c9", None), "a reply for the chief that went is dropped");
        assert!(rt.state.chief_pane.sync.listing && rt.state.chief_pane.sync.failures == 0, "without touching the new chief's read");

        chiefs_become(&mut rt, &[]);
        assert_eq!(streams(&rt).1, 2, "no chief running: its stream closes");
        assert!(!rt.state.chief_pane.sync.listing, "and its read is forgotten");
        assert_eq!(rt.state.chief_pane.chat.as_ref().map(|chat| chat.chief.as_str()), Some("chief-new"), "the conversation stays");
    }

    #[test]
    fn streamed_text_paints_at_most_once_a_frame() {
        let mut pane = ChiefPane::default();
        assert_eq!(pane.stream_paint(10.0, 9.0), StreamPaint::Idle, "nothing streamed");
        pane.streamed();
        let painted = 10.0 - chat::STREAM_FRAME / 2.0;
        assert_eq!(pane.stream_paint(10.0, painted), StreamPaint::At(painted + chat::STREAM_FRAME));
        assert!(pane.stream_dirty, "waits for the frame");
        assert_eq!(pane.stream_paint(10.0, 9.0), StreamPaint::Now);
        assert!(!pane.stream_dirty);
    }

    #[test]
    fn the_chiefs_messages_are_read_while_a_sheet_shows() {
        let mut rt = runtime(Some(Target::Lead("lead-gate".into())));
        rt.frame(crate::focus::DWELL + 0.1);
        assert_eq!(streams(&rt).0, vec!["session:chief-topics".to_string()]);
        feed(&mut rt, vec![chief(snapshot("c9"))]);
        rt.frame(1.1);
        rt.frame(1.0 / 60.0);
        assert_eq!(calls(&rt, "message.branch_path").len(), 1, "read for the rail's unread count");
        typed(&mut rt, "\\");
        typed(&mut rt, "\\");
        assert_eq!(streams(&rt), (vec!["session:chief-topics".to_string()], 0), "toggling the pane keeps the stream the lead needs");
    }

    #[test]
    fn cmd_enter_sends_to_the_chief_at_once_and_a_queued_prompt_shows_under_the_composer() {
        let mut rt = runtime(Some(Target::Question(41)));
        typed(&mut rt, "\\");
        rt.click("composer-field");
        rt.frame(1.0 / 60.0);
        typed(&mut rt, "j");
        assert_eq!(rt.state.selected, Some(Target::Question(41)), "typing in the composer never moves the queue");
        typed(&mut rt, "ust a thought");
        press(&mut rt, Key::Enter, Mods { cmd: true, ..Mods::default() });
        let sent = calls(&rt, "turn.submit");
        assert_eq!(sent.len(), 1, "sent straight away, no hold");
        assert_eq!(sent[0].params, json!({"session_id": "chief-topics", "prompt": "just a thought"}));
        assert!(rt.state.actions.pending().is_empty());
        assert!(texts(&rt).iter().any(|t| t == "just a thought"), "shown at once");
        let local = rt.state.chief_pane.chat.as_ref().unwrap().lines.back().unwrap().id.clone();
        let ticket = TurnTicket { turn_id: "t9".into(), disposition: "queued".into() };
        feed(
            &mut rt,
            vec![Update::Turned { local: local.clone(), prompt: "just a thought".into(), files: Vec::new(), result: Ok(ticket) }],
        );
        assert!(texts(&rt).iter().any(|t| t == "Queued just a thought"));

        typed(&mut rt, "again");
        press(&mut rt, Key::Enter, Mods { cmd: true, ..Mods::default() });
        let local = rt.state.chief_pane.chat.as_ref().unwrap().lines.back().unwrap().id.clone();
        feed(&mut rt, vec![Update::Turned { local, prompt: "again".into(), files: Vec::new(), result: Err("busy: try later".into()) }]);
        assert_eq!(rt.state.actions.notice().map(|t| t.text()).as_deref(), Some("Not sent to the chief: busy: try later"));
        assert_eq!(rt.state.composer.text, "again", "the prompt comes back to the composer");
    }

    #[test]
    fn enter_in_the_composer_adds_a_line_or_list_item_and_only_cmd_enter_sends() {
        let mut rt = runtime(None);
        rt.click("composer-field");
        rt.frame(1.0 / 60.0);
        assert!(texts(&rt).iter().any(|t| t == "⌘Enter sends · queues while the chief works"));
        typed(&mut rt, "Two things:");
        press(&mut rt, Key::Enter, Mods::default());
        assert!(calls(&rt, "turn.submit").is_empty(), "Enter never sends");
        assert_eq!(rt.state.composer.text, "Two things:\n", "outside a list Enter adds a line");
        typed(&mut rt, "- one");
        press(&mut rt, Key::Enter, Mods::default());
        typed(&mut rt, "two");
        press(&mut rt, Key::Enter, Mods::default());
        assert!(calls(&rt, "turn.submit").is_empty());
        assert_eq!(rt.state.composer.text, "Two things:\n- one\n- two\n- ", "Enter in a list makes the next item");
        press(&mut rt, Key::Enter, Mods::default());
        assert_eq!(rt.state.composer.text, "Two things:\n- one\n- two\n", "Enter on the empty item ends the list");
        typed(&mut rt, "- three");
        press(&mut rt, Key::Enter, Mods { cmd: true, ..Mods::default() });
        let sent = calls(&rt, "turn.submit");
        assert_eq!(sent.len(), 1, "⌘Enter sends from inside a list");
        assert_eq!(sent[0].params["prompt"], "Two things:\n- one\n- two\n- three");
    }

    #[test]
    fn the_whole_empty_composer_takes_a_click() {
        let rt = runtime(None);
        let field = rt.elements().into_iter().find(|e| e.key.as_deref() == Some("composer-field")).expect("the composer");
        assert!(field.rect[3] >= 2.0 * 24.8 - 0.5, "the field fills its two-line box: {:?}", field.rect);
    }

    #[test]
    fn format_keys_wrap_the_selection_and_cmd_k_links_it_rather_than_open_the_palette() {
        let mut rt = runtime(None);
        rt.click("composer-field");
        rt.frame(1.0 / 60.0);
        typed(&mut rt, "see docs");
        rt.state.composer.set_selection(4, 8);
        press(&mut rt, Key::Command('b'), Mods { cmd: true, ..Mods::default() });
        assert_eq!(rt.state.composer.text, "see **docs**");
        press(&mut rt, Key::Command('k'), Mods { cmd: true, ..Mods::default() });
        assert_eq!(rt.state.composer.text, "see **[docs]()**");
        assert!(!rt.state.overlays.is_open(Overlay::Palette), "a selection takes ⌘K");
        press(&mut rt, Key::Command('k'), Mods { cmd: true, ..Mods::default() });
        assert!(rt.state.overlays.is_open(Overlay::Palette), "with nothing selected ⌘K is the palette");
    }

    fn screenshot() -> ClipboardContent {
        ClipboardContent::new("").with_image(rune::ClipboardImage::from_rgba(1, 1, &[255, 0, 0, 255]).unwrap())
    }

    fn composing(rt: &mut rune::Runtime<State>) {
        rt.click("composer-field");
        rt.frame(1.0 / 60.0);
    }

    #[test]
    fn a_pasted_screenshot_goes_with_the_prompt_as_the_tui_sends_it() {
        let mut rt = runtime(None);
        composing(&mut rt);
        rt.paste_content(screenshot());
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.tray.items.len(), 1);
        assert!(rt.find("chief-tray/1/thumb").is_some(), "an image shows as a thumbnail");
        assert_eq!(rt.state.composer.text, "", "the image isn't pasted as text");

        typed(&mut rt, "what is this");
        press(&mut rt, Key::Enter, Mods { cmd: true, ..Mods::default() });
        let sent = calls(&rt, "turn.submit");
        let png = rune::ClipboardImage::from_rgba(1, 1, &[255, 0, 0, 255]).unwrap();
        let attachment =
            Attachment { path: "paste_1.png".into(), name: "paste_1.png".into(), mime: "image/png".into(), content: png.png().into() };
        assert_eq!(
            sent[0].params,
            json!({"session_id": "chief-topics", "prompt": "what is this",
                "input": {"text": "what is this", "attachments": [attachment.wire()]}})
        );
        assert_eq!(sent[0].params["input"]["attachments"][0]["file_name"], "paste_1.png");
        assert!(rt.state.tray.items.is_empty() && rt.find("chief-tray").is_none());
        let line = rt.state.chief_pane.chat.as_ref().unwrap().lines.back().unwrap().clone();
        assert_eq!(line.files, vec!["paste_1.png".to_string()]);
        assert!(texts(&rt).iter().any(|t| t == "Attached paste_1.png"));

        let local = line.id.clone();
        feed(
            &mut rt,
            vec![Update::Turned { local, prompt: "what is this".into(), files: vec![attachment.clone()], result: Err("busy".into()) }],
        );
        assert_eq!(rt.state.composer.text, "what is this");
        assert_eq!(rt.state.tray.items.len(), 1, "a refused prompt gets its attachments back");

        composing(&mut rt);
        typed(&mut rt, " again");
        press(&mut rt, Key::Enter, Mods { cmd: true, ..Mods::default() });
        let local = rt.state.chief_pane.chat.as_ref().unwrap().lines.back().unwrap().id.clone();
        let files = vec![attachment.clone()];
        typed(&mut rt, "a new draft");
        feed(&mut rt, vec![Update::Turned { local, prompt: "what is this again".into(), files, result: Err("busy".into()) }]);
        assert_eq!(rt.state.composer.text, "a new draft");
        assert!(rt.state.tray.items.is_empty(), "a refused prompt's attachments never join a new draft");
        assert_eq!(
            rt.state.actions.notice().map(|t| t.text()).as_deref(),
            Some("Not sent to the chief: busy (not put back: the composer holds a new draft or attachments)")
        );
    }

    #[test]
    fn a_browsers_copy_image_attaches_the_image_not_its_url() {
        let mut rt = runtime(None);
        composing(&mut rt);
        let copied = ClipboardContent::new("https://example.com/a.png")
            .with_html("<img src=\"https://example.com/a.png\">")
            .with_image(rune::ClipboardImage::from_rgba(1, 1, &[0, 0, 0, 255]).unwrap());
        rt.paste_content(copied);
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.tray.items.len(), 1);
        assert_eq!(rt.state.composer.text, "");
    }

    #[test]
    fn plain_text_still_pastes_as_text_and_rich_text_wins_over_its_picture() {
        let mut rt = runtime(None);
        composing(&mut rt);
        rt.paste_content(ClipboardContent::new("hello"));
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.composer.text, "hello");
        let rich = ClipboardContent::new(" there")
            .with_html("<b>there</b>")
            .with_image(rune::ClipboardImage::from_rgba(1, 1, &[0, 0, 0, 255]).unwrap());
        rt.paste_content(rich);
        rt.frame(1.0 / 60.0);
        assert!(rt.state.tray.items.is_empty());
        assert_eq!(rt.state.composer.text, "hello there");
        let cell = ClipboardContent::new(" https://example.com")
            .with_html("<table><tr><td>https://example.com</td></tr></table>")
            .with_image(rune::ClipboardImage::from_rgba(1, 1, &[0, 0, 0, 255]).unwrap());
        rt.paste_content(cell);
        rt.frame(1.0 / 60.0);
        assert!(rt.state.tray.items.is_empty(), "a copied cell holding a link pastes the link");
    }

    #[test]
    fn files_copied_or_dropped_attach_and_the_cross_removes_one() {
        let dir = tempfile::tempdir().unwrap();
        let notes = dir.path().join("notes.md");
        std::fs::write(&notes, "# Notes").unwrap();
        let binary = dir.path().join("app.bin");
        std::fs::write(&binary, [0u8, 1]).unwrap();
        let mut rt = runtime(None);
        composing(&mut rt);
        rt.paste_content(ClipboardContent::new("notes.md").with_files([notes.clone()]));
        rt.frame(1.0 / 60.0);
        assert!(texts(&rt).iter().any(|t| t == "notes.md"), "a file shows by name");
        assert_eq!(rt.state.composer.text, "");

        let (x, y) = rt.find("chief-msgs").unwrap();
        rt.drop_files(vec![binary.clone(), notes.clone()], Some((x, y)));
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.tray.items.len(), 2, "the binary is refused, the text file taken");
        assert_eq!(rt.state.actions.notice().map(|t| t.text()).as_deref(), Some("Can't attach app.bin: only images and text files attach"));
        rt.drop_files(vec![binary.clone(), dir.path().join("gone.md")], Some((x, y)));
        rt.frame(1.0 / 60.0);
        assert_eq!(
            rt.state.actions.notice().map(|t| t.text()).as_deref(),
            Some("Can't attach app.bin: only images and text files attach (and 1 more)")
        );

        rt.click("chief-tray/1/remove");
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.tray.items.iter().map(|held| held.id).collect::<Vec<_>>(), vec![2]);
    }

    #[test]
    fn a_paste_with_nothing_focused_goes_to_the_composer_where_it_shows() {
        let mut rt = runtime(None);
        assert!(!rt.state.composer.focused);
        rt.paste_content(screenshot());
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.tray.items.len(), 1, "home's composer takes it");
        assert!(rt.state.composer.focused);
        rt.state.composer.focused = false;
        rt.frame(1.0 / 60.0);
        rt.paste_content(ClipboardContent::new("and this"));
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.composer.text, "and this");

        let mut rt = runtime(Some(Target::Question(41)));
        rt.paste_content(screenshot());
        rt.frame(1.0 / 60.0);
        assert!(rt.state.tray.items.is_empty(), "a sheet with the chief closed shows no composer");
        let dir = tempfile::tempdir().unwrap();
        let notes = dir.path().join("notes.md");
        std::fs::write(&notes, "# Notes").unwrap();
        rt.drop_files(vec![notes], Some((700.0, 400.0)));
        rt.frame(1.0 / 60.0);
        assert!(rt.state.tray.items.is_empty(), "nor takes a drop");
        assert_eq!(rt.state.actions.notice().map(|t| t.text()).as_deref(), Some("Open the chief (\\) to attach files"));
        typed(&mut rt, "\\");
        rt.state.composer.focused = false;
        rt.frame(1.0 / 60.0);
        rt.paste_content(screenshot());
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.tray.items.len(), 1, "the overlay's composer takes it");
    }

    #[test]
    fn a_pasted_image_path_attaches_the_image() {
        let dir = tempfile::tempdir().unwrap();
        let shot = dir.path().join("Screen Shot.png");
        std::fs::write(&shot, crate::fixture::screenshot()).unwrap();
        let mut rt = runtime(None);
        composing(&mut rt);
        rt.paste_content(ClipboardContent::new(shot.display().to_string().replace(' ', "\\ ")));
        rt.frame(1.0 / 60.0);
        assert_eq!(rt.state.tray.items.iter().map(|held| held.file.name.as_str()).collect::<Vec<_>>(), ["Screen Shot.png"]);
        assert_eq!(rt.state.composer.text, "");
    }

    #[test]
    fn prompts_queued_with_attachments_hold_back_more_until_they_start() {
        let mut rt = runtime(None);
        let mut big = crate::fixture::screenshot();
        big.resize(attachments::MAX_BYTES, 0);
        for prompt in ["first", "second"] {
            composing(&mut rt);
            rt.state.tray.paste(&big).unwrap();
            typed(&mut rt, prompt);
            press(&mut rt, Key::Enter, Mods { cmd: true, ..Mods::default() });
            let local = rt.state.chief_pane.chat.as_ref().unwrap().lines.back().unwrap().id.clone();
            let files = vec![Attachment {
                path: "paste_1.png".into(),
                name: "paste_1.png".into(),
                mime: "image/png".into(),
                content: big.clone().into(),
            }];
            let ticket = TurnTicket { turn_id: "t".into(), disposition: "queued".into() };
            feed(&mut rt, vec![Update::Turned { local, prompt: prompt.into(), files, result: Ok(ticket) }]);
        }
        assert_eq!(
            rt.state.chief_pane.chat.as_ref().unwrap().queued.iter().map(|q| q.bytes).filter(|bytes| *bytes > 0).collect::<Vec<_>>(),
            [big.len(), big.len()]
        );
        composing(&mut rt);
        rt.state.tray.paste(&big[..16]).unwrap();
        typed(&mut rt, "third");
        press(&mut rt, Key::Enter, Mods { cmd: true, ..Mods::default() });
        assert_eq!(calls(&rt, "turn.submit").len(), 2, "every copy of the queue would carry all three");
        assert_eq!(
            rt.state.actions.notice().map(|t| t.text()).as_deref(),
            Some("Queued prompts already hold attachments: send this once they start")
        );
        assert_eq!((rt.state.composer.text.as_str(), rt.state.tray.items.len()), ("third", 1), "the draft stays");
    }

    #[test]
    fn attachments_alone_dont_send() {
        let mut rt = runtime(None);
        composing(&mut rt);
        rt.paste_content(screenshot());
        rt.frame(1.0 / 60.0);
        press(&mut rt, Key::Enter, Mods { cmd: true, ..Mods::default() });
        assert!(calls(&rt, "turn.submit").is_empty());
        assert_eq!(rt.state.actions.notice().map(|t| t.text()).as_deref(), Some("Write a message to go with the attachments"));
        assert_eq!(rt.state.tray.items.len(), 1);
    }

    #[test]
    fn c_discusses_the_selected_item_with_a_quote() {
        let mut rt = runtime(Some(Target::Question(41)));
        typed(&mut rt, "c");
        assert!(rt.state.chief_open && rt.state.composer.focused);
        assert!(rt.find("chief-chip").is_some());
        assert_eq!(
            rt.state.attach.as_ref().map(Attach::quote).as_deref(),
            Some("@pipeline-retry (question): Cap retries at 5, or time-box the retry loop to 10 minutes?")
        );
        typed(&mut rt, "Would 503s ever need more?");
        press(&mut rt, Key::Enter, Mods { cmd: true, ..Mods::default() });
        let prompt = calls(&rt, "turn.submit")[0].params["prompt"].as_str().unwrap().to_string();
        assert_eq!(
            prompt,
            "About @pipeline-retry (question): Cap retries at 5, or time-box the retry loop to 10 minutes?\n\nWould 503s ever need more?"
        );
        assert!(rt.state.attach.is_none() && rt.find("chief-chip").is_none());
        let line = rt.state.chief_pane.chat.as_ref().unwrap().lines.back().unwrap().clone();
        assert_eq!(line.text(), "Would 503s ever need more?");
        assert!(line.quote.as_deref().is_some_and(|q| q.starts_with("@pipeline-retry (question)")));

        let mut rt = runtime(Some(Target::Lead("lead-decay".into())));
        typed(&mut rt, "c");
        assert_eq!(
            rt.state.attach.as_ref().map(Attach::quote).as_deref(),
            Some("@tide-decay (error): go test ./tides/decay/... failed to build")
        );
        rt.click("chief-chip-remove");
        rt.frame(1.0 / 60.0);
        assert!(rt.state.attach.is_none());
    }

    #[test]
    fn streamed_text_repaints_at_most_thirty_times_a_second() {
        let mut rt = runtime(Some(Target::Question(41)));
        typed(&mut rt, "\\");
        let reply = Line {
            id: "r9".into(),
            role: Role::Chief,
            parts: vec![(0, String::new())],
            quote: None,
            at: 0,
            pending: false,
            finish: String::new(),
            files: Vec::new(),
            compacted: None,
        };
        feed(&mut rt, vec![Update::Chief { chief: "chief-topics".into(), news: ChiefNews::Line(reply) }]);
        rt.frame(0.1);
        let append = |offset: usize, text: &str| Update::Chief {
            chief: "chief-topics".into(),
            news: ChiefNews::Append(crate::api::PartAppend { message_id: "r9".into(), part: 0, offset, text: text.into() }),
        };
        feed(&mut rt, vec![append(0, "Hel"), append(3, "lo")]);
        assert!(!rt.state.chief_pane.stream_dirty, "the first frame of a stream paints");
        assert!(texts(&rt).iter().any(|t| t == "Hello"));
        let (tx, inbox) = mpsc::channel();
        rt.state.inbox = Some(inbox);
        tx.send(append(5, " there")).unwrap();
        rt.frame(0.005);
        assert!(rt.state.chief_pane.stream_dirty, "too soon after the last paint: waits");
        let wait = rt.wake_deadline().unwrap() - rt.state.clock;
        assert!(wait <= crate::chat::STREAM_FRAME + 1e-6);
        rt.frame(crate::chat::STREAM_FRAME);
        assert!(!rt.state.chief_pane.stream_dirty);
        assert!(texts(&rt).iter().any(|t| t == "Hello there"));
    }

    #[test]
    fn a_failed_compaction_says_nothing_was_compacted_and_why() {
        let mut rt = runtime(None);
        let failed = crate::chat::line(
            &serde_json::from_value(json!({"id": "k9", "role": "assistant", "session_id": "chief-topics", "message_type": "compaction",
                "parts": [{"type": "text", "data": {"text": "Half a summary"}}, {"type": "finish", "data": {"reason": "error", "message": "Summary failed, so nothing was compacted", "details": "overloaded_error: Overloaded"}}]}))
            .unwrap(),
        )
        .unwrap();
        feed(&mut rt, vec![Update::Chief { chief: "chief-topics".into(), news: ChiefNews::Line(failed) }]);
        let (x, y) = rt.find("chief-msgs").unwrap();
        rt.pointer_move(x, y);
        rt.wheel(x, y, 5000.0);
        rt.frame(1.0 / 60.0);
        let shown = texts(&rt);
        assert!(shown.iter().any(|t| t == "Summary failed, so nothing was compacted"), "{shown:?}");
        assert!(shown.iter().any(|t| t == "overloaded_error: Overloaded"), "the reason shows under it");
        assert!(!shown.iter().any(|t| t.contains("Half a summary")), "what streamed before the failure isn't shown");
    }

    #[test]
    fn a_compaction_shows_one_line_that_opens_to_its_summary() {
        let mut rt = runtime(None);
        let (x, y) = rt.find("chief-msgs").unwrap();
        rt.pointer_move(x, y);
        rt.wheel(x, y, 5000.0);
        rt.frame(1.0 / 60.0);
        let shown = texts(&rt);
        assert!(shown.iter().any(|t| t.starts_with("Context compacted: 631k → 58k, ")), "{shown:?}");
        assert!(rt.find("chief-compaction-c0/summary").is_none(), "closed until pressed");
        let head = rt.elements().into_iter().find(|e| e.key.as_deref() == Some("chief-compaction-c0/head")).unwrap();
        let (x, y) = (head.rect[0] + head.rect[2] / 2.0, head.rect[1] + head.rect[3] / 2.0);
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(1.0 / 60.0);
        assert!(rt.state.chief_pane.compactions_open.contains("c0"));
        assert!(rt.find("chief-compaction-c0/summary").is_some());
        assert!(texts(&rt).iter().any(|t| t.contains("started the day with six leads open")), "the summary renders as Markdown");
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(1.0 / 60.0);
        assert!(rt.find("chief-compaction-c0/summary").is_none(), "pressed again: closed");
    }

    #[test]
    fn the_chief_handled_fold_lists_todays_answers_and_opens_a_sheet() {
        let mut rt = runtime(Some(Target::Question(41)));
        assert!(texts(&rt).iter().any(|t| t == "Chief handled"));
        assert!(rt.find("row-handled-33").is_none(), "collapsed");
        rt.click("handled-fold");
        rt.frame(1.0 / 60.0);
        for key in ["row-handled-31", "row-handled-33", "row-handled-35"] {
            assert!(rt.find(key).is_some(), "missing {key}");
        }
        assert!(rt.find("row-handled-41").is_none(), "a proposal isn't handled");
        assert!(texts(&rt).iter().any(|t| t == "dismissed"));
        let reads = calls(&rt, "question.list");
        let last = reads.last().expect("read once the hosts answer");
        let since = midnight(crate::fixture::NOW) - 48 * 3_600_000;
        assert_eq!(last.params, json!({"chief_session_id": "chief-topics", "since": since, "limit": 200}));
        rt.click("row-handled-33");
        rt.frame(1.0 / 60.0);
        assert!(rt.find("focus-handled").is_some());
        let shown = texts(&rt);
        for want in ["Handled by the chief", "Warn or error on a missing gate owner?", "Warn until 15 Jan, then error."] {
            assert!(shown.iter().any(|t| t == want), "missing {want}: {shown:?}");
        }
        typed(&mut rt, "j");
        assert_eq!(rt.state.selected, Some(Target::Handled(31)), "j moves through the fold's rows");

        rt.frame(11.0);
        assert!(calls(&rt, "question.list").len() >= 2, "opening the fold read it again");
        rt.frame(11.0);
        let before = calls(&rt, "question.list").len();
        let changed = || {
            let data = json!({"question_id": 57, "lead_id": "lead-alerts", "chief_id": "chief-topics", "state": "answered", "updated_at": i64::MAX});
            Update::Stream(
                "chief".into(),
                StreamMsg::Event(crate::api::Event {
                    kind: "lead_question.changed".into(),
                    key: "question:57".into(),
                    data,
                    ..Default::default()
                }),
            )
        };
        feed(&mut rt, vec![changed()]);
        assert_eq!(calls(&rt, "question.list").len(), before + 1, "a question changing reads the open fold again");
        feed(&mut rt, vec![changed()]);
        rt.frame(5.0);
        assert_eq!(calls(&rt, "question.list").len(), before + 1, "but at most every 10s");
        rt.frame(5.1);
        rt.frame(1.0 / 60.0);
        assert_eq!(calls(&rt, "question.list").len(), before + 2);

        feed(&mut rt, vec![Update::Handled(Err("bad_request: limit is required".into()))]);
        assert_eq!(
            rt.state.actions.notice().map(|t| t.text()).as_deref(),
            Some("Couldn't read the Chief handled questions: bad_request: limit is required")
        );
    }

    #[test]
    fn the_conversation_draws_the_last_forty_entries_and_streams_only_while_shown() {
        let mut rt = runtime(Some(Target::Lead("lead-gate".into())));
        rt.frame(crate::focus::DWELL + 0.1);
        let reply = Line {
            id: "r9".into(),
            role: Role::Chief,
            parts: vec![(0, String::new())],
            quote: None,
            at: 0,
            pending: false,
            finish: String::new(),
            files: Vec::new(),
            compacted: None,
        };
        feed(&mut rt, vec![Update::Chief { chief: "chief-topics".into(), news: ChiefNews::Line(reply) }]);
        let append = crate::api::PartAppend { message_id: "r9".into(), part: 0, offset: 0, text: "Hi".into() };
        feed(&mut rt, vec![Update::Chief { chief: "chief-topics".into(), news: ChiefNews::Append(append) }]);
        assert!(!rt.state.chief_pane.stream_dirty, "a sheet without the chief over it doesn't repaint for streamed text");

        let mut rt = runtime(Some(Target::Question(41)));
        typed(&mut rt, "\\");
        let lines: Vec<Update> = (0..60)
            .map(|n| {
                let line = Line {
                    id: format!("x{n}"),
                    role: if n % 2 == 0 { Role::You } else { Role::Chief },
                    parts: vec![(0, format!("message {n}"))],
                    quote: None,
                    at: 0,
                    pending: false,
                    finish: String::new(),
                    files: Vec::new(),
                    compacted: None,
                };
                Update::Chief { chief: "chief-topics".into(), news: ChiefNews::Line(line) }
            })
            .collect();
        feed(&mut rt, lines);
        assert!(rt.find("chief-earlier").is_some());
        let drawn = rt
            .elements()
            .into_iter()
            .filter(|e| e.key.as_deref().is_some_and(|k| k.starts_with("chief-line-") && !k.contains('/')))
            .count();
        assert_eq!(drawn, 40);

        let prompt = Line {
            id: "y1".into(),
            role: Role::You,
            parts: vec![(0, "and?".into())],
            quote: None,
            at: 0,
            pending: false,
            finish: String::new(),
            files: Vec::new(),
            compacted: None,
        };
        feed(
            &mut rt,
            vec![
                Update::Chief { chief: "chief-topics".into(), news: ChiefNews::Line(prompt) },
                Update::Chief { chief: "chief-topics".into(), news: ChiefNews::Busy(true) },
            ],
        );
        assert!(rt.find("chief-think").is_some(), "dots while the chief works and nothing streams");
    }

    #[test]
    fn the_fold_keeps_only_what_the_chief_answered_or_dismissed_newest_first() {
        let handled = handled_only(crate::fixture::handled_questions(), crate::fixture::NOW);
        let ids: Vec<i64> = handled.iter().map(|q| q.question_id).collect();
        assert_eq!(ids, [35, 33, 31], "not the proposal, nor the one handled yesterday");
        assert_eq!(handled_answer(&handled[0]), "dismissed");
        assert_eq!(handled_answer(&handled[1]), "Warn until 15 Jan, then error.");
    }

    #[test]
    fn a_long_handled_question_shows_whole_with_its_reason_wrapped_and_its_answer_rendered() {
        let mut rt = crate::app::hooks(App::new(spec())).headless_runtime((1440.0, 900.0), Env::new(true, 2.0));
        rt.update(|s: &mut State, _: &mut Tx| {
            s.handled.questions.insert(0, crate::fixture::long_handled());
            s.handled.open = true;
            s.select(Some(Target::Handled(20)));
        });
        rt.frame(0.0);
        rt.frame(0.1);
        let all = texts(&rt).join("\n");
        assert!(all.contains("Should the lead list only the commands"), "{all}");
        assert!(all.contains("which means the GUI's copy goes stale whenever a command is added?"), "the whole question shows: {all}");
        assert!(all.contains("Option A keeps one list in the host"));
        assert!(all.contains("Why the chief settled it"));
        assert!(!all.contains("`TestOnly"), "inline code renders, on the sheet and the fold row: {all}");
        assert!(rt.find("handled-why/text").is_some());
        let clipped: Vec<_> = rt
            .overflow_warnings()
            .into_iter()
            .map(|w| format!("{w:?}"))
            .filter(|w| w.contains("handled") || w.contains("focus-title"))
            .collect();
        assert!(clipped.is_empty(), "{clipped:?}");
    }
}
