//! What the decision dock's buttons and keys do: each answer becomes a held send (see
//! `actions`), the row leaves the queue and the cursor lands on the next thing that needs Brodie.

use rune::{Key, KeyEvent, TextEdit, Tx};
use serde_json::{Value, json};

use crate::actions::{Call, Ink};
use crate::app::{Dock, Mode, State};
use crate::model::{self, Target};

impl State {
    /// Selects `target` with a fresh dock; selecting what is already selected keeps its dock.
    pub fn select(&mut self, target: Option<Target>) {
        if self.selected == target {
            return;
        }
        self.selected = target;
        self.dock = Dock::default();
    }

    /// The selected question's dock mode: without a proposal the field is always open.
    pub fn question_mode(&self, proposal: &str) -> Mode {
        if proposal.is_empty() { Mode::Own } else { self.dock.mode }
    }

    /// The queue as it shows now: sends held or in flight are left out.
    pub fn groups(&self) -> Vec<model::Group> {
        model::queue(&self.model, &self.actions.hidden())
    }

    /// Keeps a row selected, as the mock's `ensureCursor`: the first row when nothing is, and
    /// where `land` puts the cursor when the selected row leaves the queue.
    pub fn ensure_cursor(&mut self) {
        let groups = self.groups();
        let rows = model::order(&groups);
        let keep = self.selected.as_ref().is_some_and(|t| rows.contains(t));
        if !keep {
            let next = match &self.selected {
                Some(gone) => model::land(&self.last_groups, &groups, gone),
                None => rows.first().cloned(),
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

    /// `y`: accept the proposal, or allow a permission once.
    pub fn accept(&mut self, tx: &mut Tx) {
        if let Some((_, proposal)) = self.selected_question() {
            if self.question_mode(&proposal) == Mode::Proposal {
                self.send_answer(tx);
            }
        } else if self.selected_permission().is_some() {
            self.allow(tx);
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

    /// `esc`: back to the proposal, or out of the follow-up field.
    pub fn back(&mut self, tx: &mut Tx) {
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
            Mode::Edit | Mode::Own => self.dock.answer.text.trim().to_string(),
        };
        if text.is_empty() {
            self.actions.say("Write an answer first", tx.clock());
            self.dock.answer.focused = true;
            return;
        }
        let target = Target::Question(id);
        let who = self.handle_of(&target);
        let mut parts =
            vec![("Sent to ".into(), Ink::Plain), (who, Ink::Strong), (" · held 5s before the lead reads it".into(), Ink::Quiet)];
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

    /// `z`: take back the held send, putting its row, selection and dock back.
    pub fn undo(&mut self, tx: &mut Tx) {
        if let Some(action) = self.actions.undo(tx.clock()) {
            self.selected = Some(action.target);
            self.dock = action.dock;
        }
    }

    fn next_needing(&mut self, groups: &[model::Group], tx: &mut Tx) {
        match model::next_needing(groups, self.selected.as_ref()) {
            None => self.actions.say("Nothing needs you", tx.clock()),
            Some(next) if self.selected.as_ref() == Some(&next) => self.actions.say("That is the only one that needs you", tx.clock()),
            next => self.select(next),
        }
    }

    fn dispatch(&mut self, target: Target, method: &str, params: Value, parts: Vec<(String, Ink)>, tx: &mut Tx) {
        let Some(socket) = self.model.socket_for(&target) else {
            self.actions.say("No running host holds this any more", tx.clock());
            return;
        };
        let before = model::queue(&self.model, &self.actions.hidden());
        let mut dock = std::mem::take(&mut self.dock);
        dock.answer.focused = false;
        dock.followup.focused = false;
        let call = Call { socket, method: method.into(), params };
        let handle = self.handle_of(&target);
        self.actions.hold(target.clone(), handle, call, parts, dock, tx.clock());
        let after = model::queue(&self.model, &self.actions.hidden());
        self.select(model::land(&before, &after, &target));
        tx.blur();
    }

    /// The window's keys. With a text field focused only `esc` and `⌘↵` act; the field keeps the
    /// rest. A held key repeats only to move the cursor, so holding `y` answers one row, not every
    /// row it lands on.
    pub fn key(&mut self, ev: &KeyEvent, tx: &mut Tx) -> bool {
        if tx.key_repeat() && !repeatable(&ev.key) {
            return false;
        }
        if ev.key == Key::Escape && self.cost_open {
            self.cost_open = false;
            return true;
        }
        if ev.key == Key::Escape {
            self.back(tx);
            return true;
        }
        if ev.key == Key::Enter && ev.mods.cmd {
            let field_open = self.selected_question().is_some_and(|(_, proposal)| self.question_mode(&proposal) != Mode::Proposal);
            match &self.selected {
                Some(Target::Question(_)) if field_open => self.send_answer(tx),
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
        match typed {
            "j" => self.select(model::step(&groups, self.selected.as_ref(), true)),
            "k" => self.select(model::step(&groups, self.selected.as_ref(), false)),
            "n" => self.next_needing(&groups, tx),
            "\\" => {}
            "y" => self.accept(tx),
            "e" => self.edit(),
            "a" => self.write_own(),
            "x" => self.deny(tx),
            "f" => self.focus_followup(),
            "z" => self.undo(tx),
            _ => return false,
        }
        true
    }
}

/// Whether a key acts again while held: only cursor moves do.
pub fn repeatable(key: &Key) -> bool {
    match key {
        Key::Up | Key::Down => true,
        Key::Text(typed) => typed == "j" || typed == "k",
        _ => false,
    }
}
