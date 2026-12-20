//! What the decision dock's buttons and keys do: each answer becomes a held send (see
//! `actions`), the row leaves the queue and the cursor lands on the next thing that needs Brodie.

use rune::{Key, KeyEvent, TextEdit, Tx};
use serde_json::{Value, json};

use crate::actions::{Call, Hold, Ink, SendKind};
use crate::app::{Dock, Mode, State};
use crate::model::{self, Target};

impl State {
    /// Selects `target` with a fresh dock; selecting what is already selected keeps its dock.
    /// The new selection's side effects wait for it to hold (see `focus::DWELL`).
    pub fn select(&mut self, target: Option<Target>) {
        if self.selected == target {
            return;
        }
        self.selected = target;
        self.chosen_at = self.clock;
        self.seen.restart();
        self.home.visible.clear();
        self.dock = Dock::default();
    }

    /// The selected question's dock mode: without a proposal the field is always open.
    pub fn question_mode(&self, proposal: &str) -> Mode {
        if proposal.is_empty() { Mode::Own } else { self.dock.mode }
    }

    /// The queue as it shows now: sends held or in flight are left out.
    pub fn groups(&self) -> Vec<model::Group> {
        let mut groups = model::queue(&self.model, &self.actions.hidden());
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
                Target::Lead(id) => self.model.lead(id).map(|lead| format!("@{}", lead.handle.trim_start_matches('@'))),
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

    /// `y`: accept the proposal, allow a permission once, retry a failed lead, or close a done
    /// one.
    pub fn accept(&mut self, tx: &mut Tx) {
        if let Some((_, proposal)) = self.selected_question() {
            if self.question_mode(&proposal) == Mode::Proposal {
                self.send_answer(tx);
            }
        } else if self.selected_permission().is_some() {
            self.allow(tx);
        } else if let Some(state) = self.selected_lead().map(|lead| lead.display_state.clone()) {
            match state.as_str() {
                "error" => self.retry(tx),
                "done" => self.close_lead(tx),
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
            _ => self.dock.answer.text.trim().to_string(),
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
        expect: &'static [&'static str],
        tx: &mut Tx,
    ) {
        let Some(socket) = self.model.socket_for(&target) else {
            self.actions.say("No running host holds this any more", tx.clock());
            return;
        };
        let before = model::queue(&self.model, &self.actions.hidden());
        let mut dock = std::mem::take(&mut self.dock);
        dock.answer.focused = false;
        dock.followup.focused = false;
        dock.steer.focused = false;
        let call = Call { socket, method: method.into(), params };
        let handle = self.handle_of(&target);
        let state = match &target {
            Target::Lead(id) => self.model.lead(id).map(|lead| lead.display_state.clone()),
            _ => None,
        };
        self.actions.hold(Hold { target: target.clone(), handle, call, parts, dock, hides, kind, expect, state }, tx.clock());
        if hides {
            let after = model::queue(&self.model, &self.actions.hidden());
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
        if ev.key == Key::Escape && self.cost_open {
            self.cost_open = false;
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
        if ev.key == Key::Enter && ev.mods.cmd {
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
        match typed {
            "j" => self.select(model::step(&groups, self.selected.as_ref(), true)),
            "k" => self.select(model::step(&groups, self.selected.as_ref(), false)),
            "n" => self.next_needing(&groups, tx),
            "\\" => self.toggle_chief(),
            "c" => self.discuss(),
            "y" => self.accept(tx),
            "e" => self.edit(),
            "a" if self.selected_lead().is_some() => self.open_steer(),
            "a" => self.write_own(),
            "x" if self.selected_lead().is_some() => self.stop(tx),
            "x" => self.deny(tx),
            "r" => match self.selected_lead().map(|lead| lead.display_state.clone()).as_deref() {
                Some("interrupted") => self.resume(tx),
                Some("done") => self.request_changes(),
                _ => return false,
            },
            "f" => self.focus_followup(),
            "o" if self.reviewing() => self.open_pr(None, tx),
            "D" if self.reviewing() => self.open_revu(None, tx),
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
