//! The chief pane's live side: whether it is open (remembered across launches), following the
//! chief's session while the pane is open or a lead needs its receipts, sending to the chief,
//! `c` discuss, and the Chief handled fold.

use rune::{TextEdit, Tx};
use serde_json::json;

use crate::actions::{Call, Read};
use crate::api::{Question, TurnTicket};
use crate::app::{Attach, State};
use crate::chat::{ABOUT, Chat, ChiefNews, Line};
use crate::live::Stream;
use crate::model::{self, Group, GroupKind, Item, Kind, Target};
use crate::transcript::{self, SessionNews};

/// The app's ID, for its preferences file.
const APP_ID: &str = "io.github.broderick-westrope.anvil";
const CHIEF_OPEN: &str = "chief_open";
/// Seconds between reads of the Chief handled fold while it is open.
pub const HANDLED_EVERY: f64 = 60.0;

/// Whether the chief pane was open when the app last quit; open the first time.
pub fn remembered_open() -> bool {
    rune::prefs::Prefs::open(APP_ID).get(CHIEF_OPEN).unwrap_or(true)
}

/// Remembers the pane's state off the UI thread, which never touches files.
fn remember_open(open: bool) {
    let _ = std::thread::Builder::new().name("anvil-gui-prefs".into()).spawn(move || {
        let _ = rune::prefs::Prefs::open(APP_ID).set(CHIEF_OPEN, &open);
    });
}

/// The questions the chief answered or dismissed itself, newest first.
pub fn handled_only(list: Vec<Question>) -> Vec<Question> {
    let mut out: Vec<Question> =
        list.into_iter().filter(|q| q.chief.as_ref().is_some_and(|c| c.verdict == "answered" || c.verdict == "dismissed")).collect();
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
    /// Opens or closes the chief pane (`\`).
    pub fn toggle_chief(&mut self) {
        self.set_chief_open(!self.chief_open);
    }

    pub fn set_chief_open(&mut self, open: bool) {
        if self.chief_open == open {
            return;
        }
        self.chief_open = open;
        if self.data_dir.is_some() {
            remember_open(open);
        }
    }

    /// Follows the chief's session while the pane is open or a lead's sheet needs its receipts:
    /// reads its messages, then opens its stream from their cursor. Closing the pane stops the
    /// stream and keeps the conversation.
    pub fn follow_chief(&mut self) {
        let chief = self.model.chief();
        if let (Some(chief), Some(chat)) = (&chief, &self.chat)
            && &chat.chief != chief
        {
            self.unfollow_chief();
            self.chat = None;
        }
        let wanted = self.chief_open || self.transcript.is_some();
        let Some(chief) = chief.filter(|_| wanted) else {
            self.unfollow_chief();
            return;
        };
        if self.chat.is_none() {
            self.chat = Some(Chat::new(&chief));
        }
        if self.chief_follower.is_some() || self.chief_listing {
            return;
        }
        let Some(socket) = self.model.chief_socket(&chief) else { return };
        let call = Call { socket, method: "message.list".into(), params: json!({"session_id": chief}) };
        self.actions.read(call, Read::ChiefMessages(chief));
        self.chief_listing = true;
    }

    fn unfollow_chief(&mut self) {
        if let Some(follow) = self.chief_follower.take() {
            self.sessions.close(follow);
        }
        self.chief_listing = false;
    }

    /// The chief's messages came back: take them and open its stream from their cursor.
    pub fn chief_lines(&mut self, chief: &str, seq: Option<String>, lines: Option<Vec<Line>>) -> bool {
        self.chief_listing = false;
        let Some(chat) = self.chat.as_mut().filter(|chat| chat.chief == chief) else { return false };
        if let Some(lines) = lines {
            chat.set_lines(lines);
        }
        let wanted = self.chief_open || self.transcript.is_some();
        if wanted
            && self.chief_follower.is_none()
            && let Some(socket) = self.model.chief_socket(chief)
        {
            self.chief_follower = Some(self.sessions.open(&socket, Stream::Chief(chief.to_string()), seq));
        }
        true
    }

    /// News from the chief's stream. Streamed text waits for the next paint (at most thirty a
    /// second); lead calls feed the selected lead's steer receipts.
    pub fn chief_news(&mut self, chief: &str, news: ChiefNews) -> bool {
        let Some(chat) = self.chat.as_mut().filter(|chat| chat.chief == chief) else { return false };
        let streamed = matches!(news, ChiefNews::Append(_));
        let (changed, calls, relist) = chat.apply(news);
        let mut visible = changed && !streamed;
        if streamed && changed {
            self.stream_dirty = true;
        }
        for call in calls {
            let Some(t) = self.transcript.as_mut().filter(|t| t.lead == call.session_id) else { continue };
            let applied = t.apply(SessionNews::Call(call));
            if let Some(call) = applied.lead_call {
                let before = self.receipts.clone();
                transcript::deliver(&mut self.receipts, &call);
                visible |= before != self.receipts;
            }
        }
        if relist && let Some(socket) = self.model.chief_socket(chief) {
            self.actions.read(
                Call { socket, method: "message.list".into(), params: json!({"session_id": chief}) },
                Read::ChiefMessages(chief.to_string()),
            );
        }
        visible
    }

    /// Enter in the composer: sends to the chief at once (no hold), showing the prompt now.
    pub fn send_chief(&mut self, tx: &mut Tx) {
        let text = self.composer.text.trim().to_string();
        if text.is_empty() {
            return;
        }
        let Some((chief, socket)) = self.model.chief().and_then(|chief| self.model.chief_socket(&chief).map(|socket| (chief, socket)))
        else {
            self.actions.say("No chief is running", tx.clock());
            return;
        };
        let quote = self.attach.take().map(|attach| attach.quote());
        let prompt = match &quote {
            Some(quote) => format!("{ABOUT}{quote}\n\n{text}"),
            None => text.clone(),
        };
        let at = self.wall();
        let chat = self.chat.get_or_insert_with(|| Chat::new(&chief));
        let local = chat.push_pending(&text, quote, at);
        let call = Call { socket, method: "turn.submit".into(), params: json!({"session_id": chief, "prompt": prompt}) };
        self.actions.read(call, Read::Turn { local, prompt });
        self.composer = TextEdit::default();
        self.composer.focused = true;
    }

    /// `turn.submit` came back: a queued prompt moves under the composer; a refusal takes the
    /// prompt back into the composer and says why.
    pub fn turned(&mut self, local: &str, prompt: &str, result: Result<TurnTicket, String>) -> bool {
        let Some(chat) = self.chat.as_mut() else { return false };
        match result {
            Ok(ticket) if ticket.disposition == "queued" => chat.queue_pending(local, prompt),
            Ok(_) => {}
            Err(why) => {
                let text = chat.lines.iter().find(|line| line.id == local).map(Line::text).unwrap_or_default();
                chat.drop_pending(local);
                if self.composer.text.trim().is_empty() {
                    self.composer = TextEdit::new(text);
                }
                self.actions.say(format!("Not sent to the chief: {why}"), self.clock);
            }
        }
        true
    }

    /// What `c` attaches for the selected row: its handle, kind word and snippet.
    pub fn attachment(&self) -> Option<Attach> {
        let target = self.selected.as_ref()?;
        let handle = self.handle_of(target);
        let (kind, snippet) = match target {
            Target::Question(id) => ("question".to_string(), first_line(&self.model.question(*id)?.body)),
            Target::Permission(id) => {
                let p = self.model.permission(id)?;
                ("permission".to_string(), if p.input.is_empty() { first_line(&p.description) } else { first_line(&p.input) })
            }
            Target::Lead(id) => {
                let lead = self.model.lead(id)?;
                match lead.display_state.as_str() {
                    "error" => ("error".to_string(), model::headline(lead)),
                    state => (state.to_string(), model::label(lead)),
                }
            }
            Target::Handled(id) => {
                let q = self.handled.iter().find(|q| q.question_id == *id)?;
                let handle = format!("@{}", q.handle.trim_start_matches('@'));
                return Some(Attach {
                    handle,
                    kind: "chief handled".into(),
                    snippet: format!("{} → {}", first_line(&q.body), handled_answer(q)),
                });
            }
        };
        Some(Attach { handle, kind, snippet })
    }

    /// `c`: opens the pane, attaches the selected item and puts the cursor in the composer.
    pub fn discuss(&mut self) {
        self.set_chief_open(true);
        self.attach = self.attachment();
        self.composer.focused = true;
    }

    /// Reads the fold's questions once the hosts have answered, again whenever a question
    /// changes, and every minute while the fold is open.
    pub fn ask_handled(&mut self, clock: f64) {
        let due = match self.handled_asked {
            None => true,
            Some(at) => self.handled_open && clock - at >= HANDLED_EVERY,
        };
        if !due || !self.model.settled() {
            return;
        }
        let Some((chief, socket)) = self.model.chief().and_then(|chief| self.model.chief_socket(&chief).map(|socket| (chief, socket)))
        else {
            return;
        };
        let since = midnight(self.now);
        let call = Call { socket, method: "question.list".into(), params: json!({"chief_session_id": chief, "since": since}) };
        self.actions.read(call, Read::Handled);
        self.handled_asked = Some(clock);
    }

    /// Opens or closes the fold; opening reads it again.
    pub fn toggle_handled(&mut self) {
        self.handled_open = !self.handled_open;
        if self.handled_open {
            self.handled_asked = None;
        }
    }

    /// The fold's rows while it is open, as a group the cursor moves through after the rest.
    pub fn handled_group(&self) -> Option<Group> {
        self.handled_open.then(|| Group {
            kind: GroupKind::Handled,
            items: self
                .handled
                .iter()
                .map(|q| {
                    let mut item = Item::new(
                        Target::Handled(q.question_id),
                        Kind::Handled,
                        format!("@{}", q.handle.trim_start_matches('@')),
                        first_line(&q.body),
                        q.resolved_at,
                    );
                    item.status = handled_answer(q);
                    item
                })
                .collect(),
        })
    }
}

/// Local midnight before `now`, Unix ms.
pub fn midnight(now: i64) -> i64 {
    let at = rune::time::LocalTime::at(now);
    now - i64::from(at.hour * 3600 + at.minute * 60 + at.second) * 1000 - now.rem_euclid(1000)
}

#[cfg(test)]
mod tests {
    use std::sync::mpsc;

    use rune::{App, Env, Key, KeyEvent, Mods};
    use serde_json::json;

    use super::*;
    use crate::app::spec;
    use crate::chat::ChiefNews;
    use crate::live::Sessions;
    use crate::model::Update;
    use crate::wire::StreamMsg;

    fn runtime(selected: Option<Target>) -> rune::Runtime<State> {
        let mut rt = App::new(spec()).headless_runtime((1440.0, 900.0), Env::new(true, 2.0));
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
            Sessions::Capture { opened, closed } => (opened.clone(), *closed),
            Sessions::Live { .. } => unreachable!(),
        }
    }

    #[test]
    fn backslash_the_rail_and_the_close_button_toggle_the_pane() {
        let mut rt = runtime(Some(Target::Question(41)));
        assert!(rt.find("chief-rail").is_some() && rt.find("chief-pane").is_none());
        typed(&mut rt, "\\");
        assert!(rt.find("chief-pane").is_some() && rt.find("chief-rail").is_none());
        assert!(texts(&rt).iter().any(|t| t.contains("in the queue under Working")), "{:?}", texts(&rt));
        rt.click("chief-close");
        rt.frame(1.0 / 60.0);
        assert!(!rt.state.chief_open);
        rt.click("chief-rail");
        rt.frame(1.0 / 60.0);
        assert!(rt.state.chief_open);
    }

    #[test]
    fn the_pane_reads_the_chiefs_messages_then_follows_its_session_until_it_closes() {
        let mut rt = runtime(Some(Target::Question(41)));
        assert!(calls(&rt, "message.list").is_empty(), "closed, with no lead selected: nothing followed");
        typed(&mut rt, "\\");
        let list = calls(&rt, "message.list");
        assert_eq!(list.len(), 1);
        assert_eq!(
            (list[0].socket.as_str(), list[0].params.clone()),
            ("/tmp/anvil-fixture/chief.sock", json!({"session_id": "chief-topics"}))
        );
        feed(&mut rt, vec![Update::ChiefLines { chief: "chief-topics".into(), seq: Some("e1.60".into()), lines: None }]);
        assert_eq!(streams(&rt), (vec!["session:chief-topics".to_string()], 0));
        typed(&mut rt, "\\");
        assert_eq!(streams(&rt).1, 1, "closing the pane stops the stream");
        assert!(rt.state.chat.is_some(), "and keeps the conversation");
    }

    #[test]
    fn enter_sends_to_the_chief_at_once_and_a_queued_prompt_shows_under_the_composer() {
        let mut rt = runtime(Some(Target::Question(41)));
        typed(&mut rt, "\\");
        rt.click("composer-field");
        rt.frame(1.0 / 60.0);
        typed(&mut rt, "j");
        assert_eq!(rt.state.selected, Some(Target::Question(41)), "typing in the composer never moves the queue");
        typed(&mut rt, "ust a thought");
        press(&mut rt, Key::Enter, Mods::default());
        let sent = calls(&rt, "turn.submit");
        assert_eq!(sent.len(), 1, "sent straight away, no hold");
        assert_eq!(sent[0].params, json!({"session_id": "chief-topics", "prompt": "just a thought"}));
        assert!(rt.state.actions.pending().is_empty());
        assert!(texts(&rt).iter().any(|t| t == "just a thought"), "shown at once");
        let local = rt.state.chat.as_ref().unwrap().lines.back().unwrap().id.clone();
        let ticket = TurnTicket { turn_id: "t9".into(), disposition: "queued".into() };
        feed(&mut rt, vec![Update::Turned { local: local.clone(), prompt: "just a thought".into(), result: Ok(ticket) }]);
        assert!(texts(&rt).iter().any(|t| t == "Queued just a thought"));

        typed(&mut rt, "again");
        press(&mut rt, Key::Enter, Mods::default());
        let local = rt.state.chat.as_ref().unwrap().lines.back().unwrap().id.clone();
        feed(&mut rt, vec![Update::Turned { local, prompt: "again".into(), result: Err("busy: try later".into()) }]);
        assert_eq!(rt.state.actions.notice().map(|t| t.text()).as_deref(), Some("Not sent to the chief: busy: try later"));
        assert_eq!(rt.state.composer.text, "again", "the prompt comes back to the composer");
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
        press(&mut rt, Key::Enter, Mods::default());
        let prompt = calls(&rt, "turn.submit")[0].params["prompt"].as_str().unwrap().to_string();
        assert_eq!(
            prompt,
            "About @pipeline-retry (question): Cap retries at 5, or time-box the retry loop to 10 minutes?\n\nWould 503s ever need more?"
        );
        assert!(rt.state.attach.is_none() && rt.find("chief-chip").is_none());
        let line = rt.state.chat.as_ref().unwrap().lines.back().unwrap().clone();
        assert_eq!(line.text(), "Would 503s ever need more?");
        assert!(line.quote.as_deref().is_some_and(|q| q.starts_with("@pipeline-retry (question)")));

        let mut rt = runtime(Some(Target::Lead("lead-decay".into())));
        typed(&mut rt, "c");
        assert_eq!(
            rt.state.attach.as_ref().map(Attach::quote).as_deref(),
            Some("@eucoin-decay (error): go test ./bank/decay/... failed to build")
        );
        rt.click("chief-chip-remove");
        rt.frame(1.0 / 60.0);
        assert!(rt.state.attach.is_none());
    }

    #[test]
    fn streamed_text_repaints_at_most_thirty_times_a_second() {
        let mut rt = runtime(Some(Target::Question(41)));
        typed(&mut rt, "\\");
        let reply = Line { id: "r9".into(), you: false, parts: vec![], quote: None, at: 0, pending: false };
        feed(&mut rt, vec![Update::Chief { chief: "chief-topics".into(), news: ChiefNews::Line(reply) }]);
        rt.frame(0.1);
        let append = |offset: usize, text: &str| Update::Chief {
            chief: "chief-topics".into(),
            news: ChiefNews::Append(crate::api::PartAppend { message_id: "r9".into(), part: 0, offset, text: text.into() }),
        };
        feed(&mut rt, vec![append(0, "Hel"), append(3, "lo")]);
        assert!(!rt.state.stream_dirty, "the first frame of a stream paints");
        assert!(texts(&rt).iter().any(|t| t == "Hello"));
        let (tx, inbox) = mpsc::channel();
        rt.state.inbox = Some(inbox);
        tx.send(append(5, " there")).unwrap();
        rt.frame(0.005);
        assert!(rt.state.stream_dirty, "too soon after the last paint: waits");
        let wait = rt.wake_deadline().unwrap() - rt.state.clock;
        assert!(wait <= crate::chat::STREAM_FRAME + 1e-6);
        rt.frame(crate::chat::STREAM_FRAME);
        assert!(!rt.state.stream_dirty);
        assert!(texts(&rt).iter().any(|t| t == "Hello there"));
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
        let last = reads.last().expect("read on open");
        assert_eq!(last.params["chief_session_id"], "chief-topics");
        assert!(last.params["since"].as_i64().unwrap() <= crate::fixture::NOW);
        rt.click("row-handled-33");
        rt.frame(1.0 / 60.0);
        assert!(rt.find("focus-handled").is_some());
        let shown = texts(&rt);
        for want in ["Handled by the chief", "Warn or error on a missing gate owner?", "Warn until 15 Jan, then error."] {
            assert!(shown.iter().any(|t| t == want), "missing {want}: {shown:?}");
        }
        typed(&mut rt, "j");
        assert_eq!(rt.state.selected, Some(Target::Handled(31)), "j moves through the fold's rows");

        let before = calls(&rt, "question.list").len();
        let changed = crate::api::Event {
            kind: "lead_question.changed".into(),
            key: "question:57".into(),
            data: json!({"question_id": 57, "lead_id": "lead-triage", "chief_id": "chief-topics", "state": "answered", "updated_at": i64::MAX}),
            ..Default::default()
        };
        feed(&mut rt, vec![Update::Stream("chief".into(), StreamMsg::Event(changed))]);
        assert_eq!(calls(&rt, "question.list").len(), before + 1, "a question changing reads the fold again");
    }

    #[test]
    fn the_fold_keeps_only_what_the_chief_answered_or_dismissed_newest_first() {
        let handled = handled_only(crate::fixture::handled_questions());
        let ids: Vec<i64> = handled.iter().map(|q| q.question_id).collect();
        assert_eq!(ids, [35, 33, 31]);
        assert_eq!(handled_answer(&handled[0]), "dismissed");
        assert_eq!(handled_answer(&handled[1]), "Warn until 15 Jan, then error.");
        let now = crate::fixture::NOW;
        assert!(midnight(now) <= now && now - midnight(now) < 86_400_000);
    }
}
