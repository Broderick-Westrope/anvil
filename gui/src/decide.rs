//! What the decision dock's buttons and keys do: each answer becomes a held send (see
//! `actions`), the row leaves the queue and the cursor lands on the next thing that needs Brodie.

use std::collections::BTreeSet;

use rune::{Key, KeyEvent, TextEdit, Tx};
use serde_json::{Value, json};

use crate::actions::{self, Call, Hold, Ink, SendKind};
use crate::api::DisplayState;
use crate::app::{Mode, State};
use crate::model::{self, Target};
use crate::palette::Overlay;

impl State {
    /// Selects `target` with a fresh dock; selecting what is already selected keeps its dock.
    /// The new selection's side effects wait for it to hold (see `focus::DWELL`).
    pub fn select(&mut self, target: Option<Target>) {
        if self.selected == target {
            return;
        }
        let home = target.is_none();
        let remounts = home != self.selected.is_none();
        self.selected = target.clone();
        self.opened_page = None;
        self.chosen_at = self.clock;
        self.seen.restart();
        if remounts {
            self.home.visible.clear();
            self.unread.visible.clear();
        }
        if home {
            self.set_chief_open(false);
            self.new_look();
        }
        self.dock = target.as_ref().and_then(|t| self.parked.remove(t)).unwrap_or_default();
        if let Some(Target::Closed(id)) = &target {
            self.settle(id);
        }
    }

    /// Opens `target`'s sheet from a click or a jump: the chief slides out so the sheet shows.
    /// (`j`, `k` and `n` move under the chief and leave it in.)
    pub fn open_row(&mut self, target: Target) {
        self.set_chief_open(false);
        self.select(Some(target));
    }

    /// The selected question's dock mode: without a proposal the field is always open.
    pub fn question_mode(&self, proposal: &str) -> Mode {
        if proposal.is_empty() { Mode::Own } else { self.dock.mode }
    }

    pub fn hidden(&self) -> BTreeSet<Target> {
        let mut hidden = self.actions.hidden();
        if let Some(chat) = &self.chief_pane.chat {
            hidden.extend(actions::queued_answers(&chat.waiting()));
        }
        hidden
    }

    /// The queue as it shows now: sends held or in flight are left out.
    pub fn groups(&self) -> Vec<model::Group> {
        let mut groups = model::queue(&self.model, &self.hidden());
        self.mark_unseen_asks(&mut groups);
        groups.extend(self.handled_group());
        groups
    }

    /// Keeps the selection on something that still shows. Nothing selected is home, which
    /// stays; a closed lead opened from home stays while home holds it; a row that leaves the
    /// queue lands the cursor where `land` puts it. A row that leaves while the window is in the
    /// background takes any unsent draft with it, which is toasted when Brodie comes back.
    pub fn ensure_cursor(&mut self) {
        let groups = self.groups();
        let rows = model::order(&groups);
        let keep = match &self.selected {
            None => true,
            Some(Target::Closed(id)) => self.home.lead(id).is_some(),
            Some(Target::Lead(id)) if self.opened_page.as_deref() == Some(id.as_str()) => self.model.lead(id).is_some(),
            Some(target) => rows.contains(target),
        };
        if !keep && let Some(gone) = self.selected.clone() {
            if !self.present()
                && let Some(draft) = self.draft().filter(|d| !d.is_empty())
            {
                let handle = self
                    .last_groups
                    .iter()
                    .flat_map(|g| g.items.iter())
                    .find(|item| item.target == gone)
                    .map(|item| item.handle.clone())
                    .unwrap_or_else(|| self.handle_of(&gone));
                self.lost_draft = Some((handle, draft));
            }
            let next = match gone {
                Target::Closed(_) => None,
                gone => model::land(&self.last_groups, &groups, &gone),
            };
            self.select(next);
        }
        self.last_groups = groups;
    }

    /// How rows and toasts name who an item is from.
    pub fn handle_of(&self, target: &Target) -> String {
        model::queue(&self.model, &Default::default())
            .iter()
            .flat_map(|g| g.items.iter())
            .find(|item| &item.target == target)
            .map(|item| item.handle.clone())
            .or_else(|| match target {
                Target::Lead(id) => self.model.lead(id).map(|lead| model::at_handle(&lead.handle)),
                Target::Closed(id) => self.home.lead(id).map(|lead| model::at_handle(&lead.handle)),
                Target::Question(id) => self.model.question(*id).map(|q| model::question_handle(&self.model, q)),
                _ => None,
            })
            .unwrap_or_default()
    }

    fn selected_question(&self) -> Option<(i64, String)> {
        match &self.selected {
            Some(Target::Question(id)) => {
                self.model.question(*id).filter(|q| q.answer_sent_at == 0).map(|q| (q.question_id, q.proposal.clone()))
            }
            _ => None,
        }
    }

    fn selected_permission(&self) -> Option<String> {
        match &self.selected {
            Some(Target::Permission(id)) if self.model.permission(id).is_some() => Some(id.clone()),
            _ => None,
        }
    }

    /// `y`: accept the proposal, allow a permission once, retry a failed lead, or close a done or
    /// waiting one.
    pub fn accept(&mut self, tx: &mut Tx) {
        if let Some((_, proposal)) = self.selected_question() {
            if self.question_mode(&proposal) == Mode::Proposal {
                self.send_answer(tx);
            }
        } else if self.selected_permission().is_some() {
            self.allow(tx);
        } else if let Some(state) = self.selected_lead().map(|lead| lead.display_state) {
            match state {
                DisplayState::Error => self.retry(tx),
                DisplayState::Done | DisplayState::Waiting => self.close_lead(tx),
                _ => {}
            }
        }
    }

    /// `e`: open the proposal in the field.
    pub fn edit(&mut self) {
        if let Some((_, proposal)) = self.selected_question().filter(|(_, p)| !p.is_empty()) {
            self.dock.mode = Mode::Edit;
            self.dock.answer = TextEdit::new(proposal);
            self.dock.answer.focused = true;
        }
    }

    /// `a`: open an empty field for an answer of Brodie's own.
    pub fn write_own(&mut self) {
        if let Some((_, proposal)) = self.selected_question() {
            if self.question_mode(&proposal) != Mode::Own {
                self.dock.mode = Mode::Own;
                self.dock.answer = TextEdit::new("");
            }
            self.dock.answer.focused = true;
        }
    }

    /// `esc`: back to the proposal, out of a lead's box, or out of the follow-up field.
    pub fn back(&mut self, tx: &mut Tx) {
        self.close_box();
        if let Some((_, proposal)) = self.selected_question()
            && !proposal.is_empty()
        {
            self.dock.mode = Mode::Proposal;
            self.dock.answer = TextEdit::default();
        }
        tx.blur();
    }

    /// `⌘↵` or Accept: send the field's text, or the proposal when no field is open.
    pub fn send_answer(&mut self, tx: &mut Tx) {
        let Some((id, proposal)) = self.selected_question() else { return };
        let mode = self.question_mode(&proposal);
        let text = match mode {
            Mode::Proposal => proposal.clone(),
            _ => crate::compose::sendable(&self.dock.answer.text),
        };
        if text.is_empty() {
            self.actions.say("Write an answer first", tx.clock());
            self.dock.answer.focused = true;
            return;
        }
        let target = Target::Question(id);
        let (who, reader) = match self.ask(&target) {
            Some(_) => ("the chief".to_string(), "the chief"),
            None => (self.handle_of(&target), "the lead"),
        };
        let mut parts =
            vec![("Sent to ".into(), Ink::Plain), (who, Ink::Strong), (format!(" · held 5s before {reader} reads it"), Ink::Quiet)];
        match mode {
            Mode::Edit if text != proposal.trim() => parts.push((" · edited".into(), Ink::Quiet)),
            Mode::Own => parts.push((" · own".into(), Ink::Quiet)),
            _ => {}
        }
        self.dispatch(target, "question.answer", json!({"id": id, "text": text}), parts, tx);
    }

    /// `y` on a permission.
    pub fn allow(&mut self, tx: &mut Tx) {
        let Some(id) = self.selected_permission() else { return };
        let target = Target::Permission(id.clone());
        let who = self.handle_of(&target);
        let parts =
            vec![("Allowed once for ".into(), Ink::Plain), (who, Ink::Strong), (" · held 5s before the lead reads it".into(), Ink::Quiet)];
        self.dispatch(target, "permission.answer", json!({"id": id, "decision": "allow_once"}), parts, tx);
    }

    /// `x` on a permission.
    pub fn deny(&mut self, tx: &mut Tx) {
        let Some(id) = self.selected_permission() else { return };
        let target = Target::Permission(id.clone());
        let who = self.handle_of(&target);
        let parts = vec![("Denied. ".into(), Ink::Plain), (who, Ink::Strong), (" will pick another route · held 5s".into(), Ink::Quiet)];
        self.dispatch(target, "permission.answer", json!({"id": id, "decision": "deny"}), parts, tx);
    }

    /// `f`: into the follow-up field.
    pub fn focus_followup(&mut self) {
        if self.selected_permission().is_some() {
            self.dock.followup.focused = true;
        }
    }

    /// The follow-up field's send: a deny with the question as the reason, so the lead answers
    /// and asks again.
    pub fn send_followup(&mut self, tx: &mut Tx) {
        let Some(id) = self.selected_permission() else { return };
        let target = Target::Permission(id.clone());
        let who = self.handle_of(&target);
        let reason = self.dock.followup.text.trim().to_string();
        if reason.is_empty() {
            self.actions.say(format!("Write a question for {who} first"), tx.clock());
            self.dock.followup.focused = true;
            return;
        }
        let parts = vec![("Sent to ".into(), Ink::Plain), (who, Ink::Strong), (" as a deny with your question".into(), Ink::Plain)];
        self.dispatch(target, "permission.answer", json!({"id": id, "decision": "deny", "reason": reason}), parts, tx);
    }

    /// `z`: take back the held send, putting its row, selection and dock back. When another row
    /// is selected and holds a draft, the selection and draft stay, and the send's dock waits for
    /// its row to be selected.
    pub fn undo(&mut self, tx: &mut Tx) {
        let Some(action) = self.actions.undo(tx.clock()) else { return };
        if self.selected.as_ref() != Some(&action.origin) && self.draft().is_some() {
            self.parked.insert(action.origin, action.dock);
            return;
        }
        self.selected = Some(action.origin);
        self.dock = action.dock;
    }

    pub(crate) fn next_needing(&mut self, groups: &[model::Group], tx: &mut Tx) {
        match model::next_needing(groups, self.selected.as_ref()) {
            None => self.actions.say("Nothing needs you", tx.clock()),
            Some(next) if self.selected.as_ref() == Some(&next) => self.actions.say("That is the only one that needs you", tx.clock()),
            next => self.select(next),
        }
    }

    /// An answer: held, its row leaving the queue and the cursor landing on the next thing that
    /// needs Brodie.
    fn dispatch(&mut self, target: Target, method: &str, params: Value, parts: Vec<(String, Ink)>, tx: &mut Tx) {
        self.hold_send(target, method, params, parts, true, SendKind::Answer, &[], tx);
    }

    /// Holds a send to the endpoint that holds `target`. When it `hides` its row the cursor lands
    /// elsewhere; otherwise it stays on the row. A lead send names the states it assumes in
    /// `expect`, and is dropped when it comes due if the lead has moved on.
    #[allow(clippy::too_many_arguments)]
    pub(crate) fn hold_send(
        &mut self,
        target: Target,
        method: &str,
        params: Value,
        parts: Vec<(String, Ink)>,
        hides: bool,
        kind: SendKind,
        expect: &'static [DisplayState],
        tx: &mut Tx,
    ) {
        let Some(socket) = self.model.socket_for(&target) else {
            self.actions.say("No running host holds this any more", tx.clock());
            return;
        };
        let before = model::queue(&self.model, &self.hidden());
        let mut dock = std::mem::take(&mut self.dock);
        self.dock.open_specialists = dock.open_specialists.clone();
        self.dock.trace_all = dock.trace_all;
        dock.answer.focused = false;
        dock.followup.focused = false;
        dock.steer.focused = false;
        let call = Call { socket, method: method.into(), params };
        let handle = self.handle_of(&target);
        let state = match &target {
            Target::Lead(id) => self.model.lead(id).map(|lead| lead.display_state),
            _ => None,
        };
        let ask = self.model.is_ask(&target);
        let its_page = |id: &String| self.page_lead().is_some_and(|lead| &lead.session_id == id);
        let origin = match (&self.selected, &target) {
            (Some(question @ Target::Question(_)), Target::Lead(id)) if its_page(id) => question.clone(),
            _ => target.clone(),
        };
        let hold = Hold { target: target.clone(), origin, handle, call, parts, dock, hides, kind, expect, state, ask };
        self.actions.hold(hold, tx.clock());
        if hides {
            let after = model::queue(&self.model, &self.hidden());
            self.select(model::land(&before, &after, &target));
        }
        tx.blur();
    }

    /// The window's keys. With a text field focused only `esc` and `⌘↵` act; the field keeps the
    /// rest. A held key repeats only to move the cursor, so holding `y` answers one row, not every
    /// row it lands on.
    pub fn key(&mut self, ev: &KeyEvent, tx: &mut Tx) -> bool {
        if tx.key_repeat() && !repeatable(&ev.key) {
            return false;
        }
        if self.overlays.is_open(Overlay::Palette) {
            if ev.key == Key::Escape {
                self.close_palette();
            }
            return true;
        }
        if self.overlays.is_open(Overlay::Settings) {
            return self.settings_key(ev, tx);
        }
        if self.overlays.is_open(Overlay::Keys) {
            if ev.key == Key::Escape || ev.key == Key::Text("?".into()) {
                self.overlays.close(Overlay::Keys);
            }
            return true;
        }
        if ev.key == Key::Escape && self.overlays.is_open(Overlay::Cost) {
            self.overlays.close(Overlay::Cost);
            return true;
        }
        if ev.key == Key::Escape && self.chief_open {
            self.set_chief_open(false);
            return true;
        }
        if ev.key == Key::Escape && tx.text_selection().is_some() {
            tx.clear_text_selection();
            return true;
        }
        if ev.key == Key::Escape {
            if self.dock.mode != Mode::Proposal {
                self.back(tx);
            } else if self.selected.is_some() {
                self.go_home();
                tx.blur();
            } else {
                return false;
            }
            return true;
        }
        if crate::compose::is_send(ev) && !self.chief_open {
            let field_open = self.selected_question().is_some_and(|(_, proposal)| self.question_mode(&proposal) != Mode::Proposal);
            let feedback_open = self.dock.mode == Mode::Feedback;
            let steer_typed = !self.dock.steer.text.trim().is_empty();
            match &self.selected {
                Some(Target::Question(_)) if field_open => self.send_answer(tx),
                Some(Target::Lead(_)) if feedback_open => self.send_feedback(tx),
                Some(Target::Lead(_)) if steer_typed => self.send_steer(tx),
                Some(Target::Permission(_)) if !self.dock.followup.text.trim().is_empty() => self.send_followup(tx),
                _ => return false,
            }
            return true;
        }
        if tx.text_focused() || ev.mods.cmd || ev.mods.ctrl || ev.mods.alt {
            return false;
        }
        let groups = self.groups();
        let typed = match &ev.key {
            Key::Down => "j",
            Key::Up => "k",
            Key::Text(typed) => typed.as_str(),
            _ => return false,
        };
        if self.chief_open && !acts_over_the_chief(typed) {
            return false;
        }
        match typed {
            "j" => self.select(model::step(&groups, self.selected.as_ref(), true)),
            "k" => self.select(model::step(&groups, self.selected.as_ref(), false)),
            "n" => self.next_needing(&groups, tx),
            "\\" if self.selected.is_some() => self.toggle_chief(),
            "c" => self.discuss(),
            "y" => self.accept(tx),
            "e" => self.edit(),
            "a" if self.selected_lead().is_some() => self.open_steer(),
            "a" => self.write_own(),
            "x" if self.selected_lead().is_some() => self.stop(tx),
            "x" if self.selected_ask().is_some() => self.dismiss_ask(tx),
            "x" => self.deny(tx),
            "r" => match self.selected_lead().map(|lead| lead.display_state) {
                Some(DisplayState::Interrupted) => self.resume(tx),
                Some(DisplayState::Done) => self.request_changes(),
                _ => return false,
            },
            "f" => self.focus_followup(),
            "o" if self.reviewing() => self.open_pr(None, tx),
            "D" if self.reviewing() => self.open_revu(None, tx),
            "z" => self.undo(tx),
            "?" => self.open_keys(),
            _ => return false,
        }
        true
    }
}

/// The keys overlay's groups, each key with what it does: every key `State::key` handles (a test
/// checks it), plus `⌘K`, which the window's key capture hears.
pub const KEYMAP: &[(&str, &[(&str, &str)])] = &[
    (
        "Move",
        &[("j k", "up and down the queue"), ("n", "next that needs you"), ("esc", "slide the chief out, drop a selection, or go home")],
    ),
    (
        "Decide",
        &[
            ("y", "accept, allow, retry or close"),
            ("e", "edit the proposal"),
            ("a", "answer, or steer the lead"),
            ("f", "follow up on a permission"),
            ("⌘↵", "send"),
            ("x", "deny, dismiss, stop or close"),
            ("z", "undo, for 5 seconds"),
        ],
    ),
    (
        "Writing",
        &[
            ("Enter", "new line, or next list item"),
            ("Tab ⇧Tab", "nest or un-nest a list item"),
            ("⌘B ⌘I ⌘E", "bold, italic, code"),
            ("⌘K", "link the selection"),
        ],
    ),
    ("Review", &[("D", "review in Revu"), ("r", "request changes, or resume"), ("o", "open the PR")]),
    (
        "Chief and app",
        &[("c", "discuss this item with the chief"), ("\\", "show or hide the chief"), ("⌘K", "search and commands"), ("?", "this list")],
    ),
    ("View", &[("⌘= ⌘-", "increase or decrease text size"), ("⌘0", "reset text size"), ("⌘,", "settings")]),
];

impl State {
    /// `?`: the keys overlay. Nothing counts as seen while it is open.
    pub fn open_keys(&mut self) {
        self.overlays.open(Overlay::Keys);
    }
}

fn acts_over_the_chief(typed: &str) -> bool {
    matches!(typed, "j" | "k" | "n" | "\\" | "c" | "z" | "?")
}

/// Whether a key acts again while held: only cursor moves do.
pub fn repeatable(key: &Key) -> bool {
    match key {
        Key::Up | Key::Down => true,
        Key::Text(typed) => typed == "j" || typed == "k",
        _ => false,
    }
}

#[cfg(test)]
mod tests {
    use std::collections::BTreeSet;

    use rune::{App, Env, Mods};

    use super::*;
    use crate::app::spec;
    use crate::palette::Overlay;

    /// Every printable key `State::key` acts on in some state: home and each kind of row.
    fn handled_keys() -> BTreeSet<String> {
        let states = [
            None,
            Some(Target::Question(41)),
            Some(Target::Question(57)),
            Some(Target::Permission("perm-1".into())),
            Some(Target::Lead("lead-decay".into())),
            Some(Target::Lead("lead-gate".into())),
            Some(Target::Lead("lead-docs".into())),
            Some(Target::Lead("lead-prune".into())),
            Some(Target::Lead("lead-lint".into())),
        ];
        let mut handled = BTreeSet::new();
        for c in (b'!'..=b'~').map(char::from) {
            for selected in &states {
                let mut s = State::fixture();
                s.select(selected.clone());
                s.dock.answer.focused = false;
                let ev = KeyEvent { key: Key::Text(c.to_string()), mods: Mods::default() };
                if s.key(&ev, &mut Tx::default()) {
                    handled.insert(c.to_string());
                }
            }
        }
        handled
    }

    #[test]
    fn the_keys_overlay_lists_exactly_the_keys_the_window_handles() {
        let listed: Vec<&str> = KEYMAP.iter().flat_map(|(_, keys)| keys.iter().flat_map(|(k, _)| k.split(' '))).collect();
        let printable: BTreeSet<String> = listed.iter().filter(|k| k.chars().count() == 1).map(|k| k.to_string()).collect();
        assert_eq!(printable, handled_keys());
        let named: BTreeSet<&str> = listed.iter().copied().filter(|k| k.chars().count() > 1).collect();
        let writing = ["Enter", "Tab", "⇧Tab", "⌘B", "⌘I", "⌘E"];
        let view = ["⌘=", "⌘-", "⌘0", "⌘,"];
        assert_eq!(
            named,
            BTreeSet::from_iter(["esc", "⌘↵", "⌘K"].into_iter().chain(writing).chain(view)),
            "each tested below or in compose"
        );

        let mut s = State::fixture();
        s.select(Some(Target::Question(41)));
        assert!(s.key(&KeyEvent { key: Key::Escape, mods: Mods::default() }, &mut Tx::default()), "esc goes home");
        assert_eq!(s.selected, None);
        s.select(Some(Target::Question(57)));
        s.dock.answer = TextEdit::new("Ten minutes.");
        let shifted = KeyEvent { key: Key::Enter, mods: Mods { cmd: true, shift: true, ..Mods::default() } };
        assert!(!s.key(&shifted, &mut Tx::default()), "⇧⌘↵ doesn't send");
        let send = KeyEvent { key: Key::Enter, mods: Mods { cmd: true, ..Mods::default() } };
        assert!(s.key(&send, &mut Tx::default()), "⌘↵ sends");
        let mut rt = crate::app::hooks(App::new(spec())).headless_runtime((1440.0, 900.0), Env::new(true, 2.0));
        rt.window_focus(true);
        rt.frame(0.0);
        rt.key(KeyEvent { key: Key::Command('k'), mods: Mods { cmd: true, ..Mods::default() } });
        rt.frame(1.0 / 60.0);
        assert!(rt.state.overlays.is_open(Overlay::Palette), "⌘K opens the palette");
        let cmd = Mods { cmd: true, ..Mods::default() };
        for (key, want) in [('=', 1.1), ('-', 1.0), ('=', 1.1), ('0', 1.0)] {
            rt.key(KeyEvent { key: Key::Command(key), mods: cmd });
            rt.frame(1.0 / 60.0);
            assert_eq!(rt.state.sizes.zoom(), want, "⌘{key}");
        }
    }

    #[test]
    fn question_mark_opens_the_keys_overlay_and_esc_or_question_mark_closes_it() {
        let mut rt = crate::app::hooks(App::new(spec())).headless_runtime((1440.0, 900.0), Env::new(true, 2.0));
        rt.window_focus(true);
        rt.state.select(Some(Target::Lead("lead-lint".into())));
        rt.frame(0.0);
        let press = |rt: &mut rune::Runtime<State>, key: Key| {
            rt.key(KeyEvent { key, mods: Mods::default() });
            rt.frame(1.0 / 60.0);
        };
        press(&mut rt, Key::Text("?".into()));
        assert!(rt.state.overlays.is_open(Overlay::Keys) && rt.find("keys").is_some());
        let texts: Vec<String> = rt.elements().into_iter().filter_map(|e| e.text).collect();
        for want in ["Keys", "Move", "Decide", "Review", "Chief and app", "j k", "⌘K", "follow up on a permission"] {
            assert!(texts.iter().any(|t| t == want), "missing {want}: {texts:?}");
        }
        press(&mut rt, Key::Text("y".into()));
        assert!(rt.state.actions.pending().is_empty(), "keys under the overlay don't act");
        rt.frame(1.5);
        assert!(!rt.state.actions.reads().iter().any(|c| c.method == "lead.mark_viewed"), "nothing is seen under it");
        press(&mut rt, Key::Text("?".into()));
        assert!(!rt.state.overlays.is_open(Overlay::Keys) && rt.find("keys").is_none());
        press(&mut rt, Key::Text("?".into()));
        press(&mut rt, Key::Escape);
        assert!(!rt.state.overlays.is_open(Overlay::Keys));
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-lint".into())), "esc only closes it");
        press(&mut rt, Key::Text("?".into()));
        rt.pointer_down(40.0, 860.0);
        rt.pointer_up(40.0, 860.0);
        rt.frame(1.0 / 60.0);
        assert!(!rt.state.overlays.is_open(Overlay::Keys), "a click outside closes it");
    }
}
