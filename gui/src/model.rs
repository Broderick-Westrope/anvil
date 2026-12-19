//! Everything the GUI knows, merged from every endpoint, and the views derived from it as pure
//! functions. Merging follows the v1 contract §12: leads, questions, permissions and background
//! tasks merge by key across endpoints, the newer `updated_at` wins where an entity has one, and
//! a `removed: true` value deletes its key. The GUI is built around one chief, but nothing walls
//! more off: chiefs come from every endpoint's `chief_session_ids`, and writes about a question go
//! to whichever endpoint holds its chief.

use std::collections::{BTreeMap, BTreeSet};

use serde::de::DeserializeOwned;
use serde_json::Value;

use crate::api::{
    BackgroundTask, Endpoint, Event, Info, InstanceState, Lead, LeadChange, Permission, PermissionResolved, Question, Snapshot,
};
use crate::wire::StreamMsg;

/// What the background threads tell the UI.
#[derive(Clone, Debug)]
pub enum Update {
    /// The live endpoints, all of them, after a discovery scan.
    Hosts(Vec<Endpoint>),
    /// News from one endpoint's stream, by endpoint ID.
    Stream(String, StreamMsg),
    /// A chief session's title, read with `session.get`.
    ChiefTitle { session_id: String, title: String },
    /// A held send's call came back: the result, or the server's refusal as text.
    Sent { id: u64, result: Result<(), String> },
}

#[derive(Clone, Debug, Default, PartialEq)]
pub enum Conn {
    #[default]
    Connecting,
    Live,
    Lost(String),
    Refused(String),
}

/// One endpoint as the GUI sees it.
#[derive(Clone, Debug, Default)]
pub struct Host {
    pub endpoint: Endpoint,
    pub info: Option<Info>,
    pub instance: Option<InstanceState>,
    pub conn: Conn,
    /// A snapshot has arrived since the stream opened.
    pub synced: bool,
}

impl Host {
    /// The chief sessions this endpoint says it holds, from its run file, `info` and `instance`.
    pub fn chief_ids(&self) -> Vec<String> {
        let mut ids = self.endpoint.chief_session_ids.clone();
        ids.extend(self.info.iter().flat_map(|info| info.instance.chief_session_ids.iter().cloned()));
        ids.extend(self.instance.iter().flat_map(|inst| inst.chief_session_ids.iter().cloned()));
        ids.sort();
        ids.dedup();
        ids
    }
}

#[derive(Clone, Debug, PartialEq)]
pub enum Entity {
    Lead(Lead),
    Question(Question),
    Permission(Permission),
    Background(BackgroundTask),
}

#[derive(Clone, Debug)]
struct Entry {
    /// The endpoint whose copy this is; its snapshot or departure can drop it.
    source: String,
    updated_at: Option<i64>,
    entity: Entity,
}

#[derive(Clone, Debug, Default)]
pub struct Model {
    pub hosts: BTreeMap<String, Host>,
    /// Discovery has reported at least once.
    pub scanned: bool,
    entities: BTreeMap<String, Entry>,
    titles: BTreeMap<String, String>,
}

impl Model {
    pub fn apply(&mut self, update: Update) {
        match update {
            Update::Hosts(endpoints) => self.set_hosts(endpoints),
            Update::Stream(id, msg) => self.apply_stream(&id, msg),
            Update::ChiefTitle { session_id, title } => {
                self.titles.insert(session_id, title);
            }
            Update::Sent { .. } => {}
        }
    }

    /// Replaces the endpoint list; an endpoint that left takes its entities with it.
    pub fn set_hosts(&mut self, endpoints: Vec<Endpoint>) {
        self.scanned = true;
        let mut next = BTreeMap::new();
        for endpoint in endpoints {
            let id = endpoint.id();
            let mut host = self.hosts.remove(&id).unwrap_or_default();
            host.endpoint = endpoint;
            next.insert(id, host);
        }
        let gone: Vec<String> = self.hosts.keys().cloned().collect();
        self.hosts = next;
        self.entities.retain(|_, entry| !gone.contains(&entry.source));
    }

    pub fn apply_stream(&mut self, id: &str, msg: StreamMsg) {
        let Some(host) = self.hosts.get_mut(id) else { return };
        match msg {
            StreamMsg::Connected(info) => {
                host.info = Some(info);
                host.conn = Conn::Live;
            }
            StreamMsg::Resumed => host.conn = Conn::Live,
            StreamMsg::Lost(why) => host.conn = Conn::Lost(why),
            StreamMsg::Refused(why) => host.conn = Conn::Refused(why),
            StreamMsg::Snapshot(snapshot) => {
                host.conn = Conn::Live;
                host.synced = true;
                self.apply_snapshot(id, snapshot);
            }
            StreamMsg::Event(event) => self.apply_event(id, event),
        }
    }

    /// A snapshot replaces everything this endpoint said before.
    pub fn apply_snapshot(&mut self, id: &str, snapshot: Snapshot) {
        self.entities.retain(|_, entry| entry.source != id);
        let Some(global) = snapshot.scopes.get("global") else { return };
        if let Some(host) = self.hosts.get_mut(id) {
            if let Some(info) = &global.info {
                host.info = Some(info.clone());
            }
            if let Some(instance) = &global.instance {
                host.instance = Some(instance.clone());
            }
        }
        for lead in &global.leads {
            self.put_lead(id, lead.clone());
        }
        let mut permissions = global.pending_permissions.clone();
        permissions.extend(global.pending_permission.clone());
        for permission in permissions {
            self.upsert(id, format!("permission:{}", permission.id), None, Entity::Permission(permission));
        }
        for task in &global.background_tasks {
            if !task.removed {
                self.upsert(id, format!("bg:{}", task.call_id), None, Entity::Background(task.clone()));
            }
        }
    }

    pub fn apply_event(&mut self, id: &str, event: Event) {
        if !self.hosts.contains_key(id) {
            return;
        }
        if event.data.get("removed").and_then(Value::as_bool) == Some(true) && !event.key.is_empty() {
            self.entities.remove(&event.key);
            return;
        }
        match event.kind.as_str() {
            "lead.changed" => {
                if let Some(lead) = decode::<Lead>(&event.data) {
                    self.put_lead(id, lead);
                }
            }
            "lead_question.changed" => {
                if let Some(question) = decode::<Question>(&event.data) {
                    self.put_question(id, question);
                }
            }
            "permission.requested" | "permission.reviewed" => {
                if let Some(permission) = decode::<Permission>(&event.data) {
                    self.upsert(id, format!("permission:{}", permission.id), None, Entity::Permission(permission));
                }
            }
            "permission.resolved" => {
                if event.key.starts_with("permission:") {
                    self.entities.remove(&event.key);
                } else if let Some(resolved) = decode::<PermissionResolved>(&event.data) {
                    self.entities.retain(|_, entry| match &entry.entity {
                        Entity::Permission(p) => {
                            !((!resolved.request_id.is_empty() && p.id == resolved.request_id)
                                || (!resolved.tool_call_id.is_empty() && p.tool_call_id == resolved.tool_call_id))
                        }
                        _ => true,
                    });
                }
            }
            "background_task.changed" => {
                if let Some(task) = decode::<BackgroundTask>(&event.data) {
                    self.upsert(id, format!("bg:{}", task.call_id), None, Entity::Background(task));
                }
            }
            "instance.changed" => {
                if let (Some(instance), Some(host)) = (decode::<InstanceState>(&event.data), self.hosts.get_mut(id)) {
                    host.instance = Some(instance);
                }
            }
            _ => {}
        }
    }

    fn put_lead(&mut self, source: &str, lead: Lead) {
        for question in &lead.questions {
            self.put_question(source, question.clone());
        }
        let key = format!("lead:{}", lead.session_id);
        if lead.display_state == "closed" {
            self.entities.remove(&key);
        } else {
            self.upsert(source, key, None, Entity::Lead(lead));
        }
    }

    fn put_question(&mut self, source: &str, question: Question) {
        let updated_at = Some(question.updated_at).filter(|at| *at > 0);
        self.upsert(source, format!("question:{}", question.question_id), updated_at, Entity::Question(question));
    }

    /// Stores `entity` under `key` unless the copy held is newer by `updated_at`.
    fn upsert(&mut self, source: &str, key: String, updated_at: Option<i64>, entity: Entity) {
        if let (Some(held), Some(new)) = (self.entities.get(&key).and_then(|entry| entry.updated_at), updated_at)
            && new < held
        {
            return;
        }
        self.entities.insert(key, Entry { source: source.to_string(), updated_at, entity });
    }

    /// Every host has answered: with a snapshot, or by refusing its protocol.
    pub fn settled(&self) -> bool {
        self.scanned && self.hosts.values().all(|host| host.synced || matches!(host.conn, Conn::Refused(_)))
    }

    pub fn leads(&self) -> impl Iterator<Item = &Lead> {
        self.entities.values().filter_map(|entry| if let Entity::Lead(lead) = &entry.entity { Some(lead) } else { None })
    }

    pub fn questions(&self) -> impl Iterator<Item = &Question> {
        self.entities.values().filter_map(|entry| if let Entity::Question(q) = &entry.entity { Some(q) } else { None })
    }

    pub fn permissions(&self) -> impl Iterator<Item = &Permission> {
        self.entities.values().filter_map(|entry| if let Entity::Permission(p) = &entry.entity { Some(p) } else { None })
    }

    pub fn background_tasks(&self) -> impl Iterator<Item = &BackgroundTask> {
        self.entities.values().filter_map(|entry| if let Entity::Background(t) = &entry.entity { Some(t) } else { None })
    }

    pub fn lead(&self, session_id: &str) -> Option<&Lead> {
        match self.entities.get(&format!("lead:{session_id}")).map(|entry| &entry.entity) {
            Some(Entity::Lead(lead)) => Some(lead),
            _ => None,
        }
    }

    pub fn question(&self, id: i64) -> Option<&Question> {
        match self.entities.get(&format!("question:{id}")).map(|entry| &entry.entity) {
            Some(Entity::Question(q)) => Some(q),
            _ => None,
        }
    }

    pub fn permission(&self, id: &str) -> Option<&Permission> {
        match self.entities.get(&format!("permission:{id}")).map(|entry| &entry.entity) {
            Some(Entity::Permission(p)) => Some(p),
            _ => None,
        }
    }

    /// Every chief some endpoint holds, by session ID.
    pub fn chiefs(&self) -> BTreeMap<String, Chief> {
        let mut out = BTreeMap::new();
        for (endpoint_id, host) in &self.hosts {
            for id in host.chief_ids() {
                out.entry(id.clone()).or_insert_with(|| Chief {
                    title: self.titles.get(&id).cloned().unwrap_or_default(),
                    session_id: id,
                    endpoint_id: Some(endpoint_id.clone()),
                    working_dir: host.endpoint.working_dir.clone(),
                });
            }
        }
        out
    }

    /// The socket a write about `target` goes to: for a permission the endpoint that published
    /// it, for a question the endpoint holding its chief.
    pub fn socket_for(&self, target: &Target) -> Option<String> {
        let endpoint_id = match target {
            Target::Permission(id) => self.entities.get(&format!("permission:{id}")).map(|entry| entry.source.clone())?,
            Target::Question(id) => {
                let chief = &self.question(*id)?.chief_id;
                self.hosts.iter().find(|(_, host)| host.chief_ids().contains(chief)).map(|(id, _)| id.clone())?
            }
            Target::Lead(_) => return None,
        };
        self.hosts.get(&endpoint_id).map(|host| host.endpoint.socket.clone())
    }

    /// `target` still waits for Brodie's answer: a pending permission, or an open or proposed
    /// question with no answer sent.
    pub fn awaits_answer(&self, target: &Target) -> bool {
        match target {
            Target::Permission(id) => self.permission(id).is_some(),
            Target::Question(id) => {
                self.question(*id).is_some_and(|q| (q.state == "open" || q.state == "proposed") && q.answer_sent_at == 0)
            }
            Target::Lead(_) => false,
        }
    }
}

fn decode<T: DeserializeOwned>(data: &Value) -> Option<T> {
    serde_json::from_value(data.clone()).ok()
}

#[derive(Clone, Debug, PartialEq)]
pub struct Chief {
    pub session_id: String,
    /// The endpoint holding it; none when only a lead names it.
    pub endpoint_id: Option<String>,
    pub working_dir: String,
    pub title: String,
}

fn short(id: &str) -> &str {
    id.get(..8).unwrap_or(id)
}

/// What a queue or list row points at.
#[derive(Clone, Debug, PartialEq, Eq, PartialOrd, Ord)]
pub enum Target {
    Question(i64),
    Permission(String),
    Lead(String),
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Kind {
    Question,
    Permission,
    Failed,
    Review,
    WaitingOnLead,
    Working,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum GroupKind {
    NeedsYou,
    ToReview,
    WaitingOnLead,
    Working,
}

impl GroupKind {
    pub fn title(self) -> &'static str {
        match self {
            GroupKind::NeedsYou => "Needs you",
            GroupKind::ToReview => "To review",
            GroupKind::WaitingOnLead => "Waiting on lead",
            GroupKind::Working => "Working",
        }
    }
}

/// One queue row, ready to draw.
#[derive(Clone, Debug, PartialEq)]
pub struct Item {
    pub target: Target,
    pub kind: Kind,
    pub handle: String,
    /// The question, the failure or the lead's label.
    pub text: String,
    /// The change state beside the handle (`PR #412`, `local`), for leads with changes.
    pub badge: String,
    pub since: i64,
    pub unseen: bool,
}

#[derive(Clone, Debug, PartialEq)]
pub struct Group {
    pub kind: GroupKind,
    pub items: Vec<Item>,
}

fn handle(raw: &str, fallback: &str) -> String {
    let name = if raw.is_empty() { fallback } else { raw };
    if name.starts_with('@') { name.to_string() } else { format!("@{name}") }
}

/// The attention queue (v1 design §2): open and proposed questions, pending permissions and
/// failed leads need Brodie; finished or unseen leads wait for review; questions he answered
/// wait on their lead until it reads the answer; working leads show last. Oldest first. Rows in
/// `hidden` (sends held or in flight) are left out.
pub fn queue(model: &Model, hidden: &BTreeSet<Target>) -> Vec<Group> {
    let mut needs = Vec::new();
    let mut review = Vec::new();
    let mut waiting = Vec::new();
    let mut working = Vec::new();

    for q in model.questions() {
        if q.state != "open" && q.state != "proposed" {
            continue;
        }
        let lead = model.lead(&q.lead_id);
        let item = Item {
            target: Target::Question(q.question_id),
            kind: if q.answer_sent_at > 0 { Kind::WaitingOnLead } else { Kind::Question },
            handle: handle(&q.handle, lead.map_or(q.lead_id.as_str(), |l| l.handle.as_str())),
            text: first_line(&q.body),
            badge: String::new(),
            since: q.created_at,
            unseen: false,
        };
        if q.answer_sent_at > 0 { waiting.push(item) } else { needs.push(item) }
    }
    for p in model.permissions() {
        let lead = model.lead(&p.session_id).or_else(|| model.lead(&p.root_session_id));
        needs.push(Item {
            target: Target::Permission(p.id.clone()),
            kind: Kind::Permission,
            handle: lead.map_or_else(|| p.tool_name.clone(), |l| handle(&l.handle, &l.session_id)),
            text: if p.description.is_empty() { format!("{} wants permission", p.tool_name) } else { first_line(&p.description) },
            badge: String::new(),
            since: p.created_at,
            unseen: false,
        });
    }
    for lead in model.leads() {
        let row = |kind: Kind, text: String| Item {
            target: Target::Lead(lead.session_id.clone()),
            kind,
            handle: handle(&lead.handle, &lead.session_id),
            text,
            badge: lead.changes.first().map(badge).unwrap_or_default(),
            since: lead.state_since,
            unseen: lead.unseen,
        };
        match lead.display_state.as_str() {
            "error" => needs.push(row(Kind::Failed, label(lead))),
            "working" => working.push(row(Kind::Working, activity(lead))),
            "done" => review.push(row(Kind::Review, label(lead))),
            _ if lead.unseen => review.push(row(Kind::Review, label(lead))),
            _ => {}
        }
    }

    let mut groups = Vec::new();
    for (kind, mut items) in
        [(GroupKind::NeedsYou, needs), (GroupKind::ToReview, review), (GroupKind::WaitingOnLead, waiting), (GroupKind::Working, working)]
    {
        items.retain(|item| !hidden.contains(&item.target));
        if items.is_empty() {
            continue;
        }
        items.sort_by(|a, b| a.since.cmp(&b.since).then_with(|| a.handle.cmp(&b.handle)));
        groups.push(Group { kind, items });
    }
    groups
}

/// Every row's target, in the order the queue shows them.
pub fn order(groups: &[Group]) -> Vec<Target> {
    groups.iter().flat_map(|g| g.items.iter().map(|item| item.target.clone())).collect()
}

fn needing(groups: &[Group]) -> Vec<Target> {
    groups.iter().filter(|g| g.kind == GroupKind::NeedsYou).flat_map(|g| g.items.iter().map(|item| item.target.clone())).collect()
}

/// The row after (or before) `selected`; the first row when nothing in the queue is selected.
pub fn step(groups: &[Group], selected: Option<&Target>, forward: bool) -> Option<Target> {
    let rows = order(groups);
    let Some(at) = selected.and_then(|t| rows.iter().position(|row| row == t)) else { return rows.first().cloned() };
    let next = if forward { (at + 1).min(rows.len() - 1) } else { at.saturating_sub(1) };
    rows.get(next).cloned()
}

/// The next item in Needs you after `selected`, wrapping; the oldest when `selected` isn't one.
pub fn next_needing(groups: &[Group], selected: Option<&Target>) -> Option<Target> {
    let needs = needing(groups);
    match selected.and_then(|t| needs.iter().position(|row| row == t)) {
        Some(at) => needs.get((at + 1) % needs.len()).cloned(),
        None => needs.first().cloned(),
    }
}

/// Where the cursor lands once `acted` leaves the queue (`before` with it, `after` without, as
/// the mock's `land`): the next item that needs Brodie, wrapping, else the row after it, else the
/// row before, else the first row.
pub fn land(before: &[Group], after: &[Group], acted: &Target) -> Option<Target> {
    let now = order(after);
    let needs_before = needing(before);
    if let Some(at) = needs_before.iter().position(|t| t == acted)
        && let Some(next) = needs_before[at + 1..].iter().find(|t| now.contains(t)).cloned().or_else(|| needing(after).first().cloned())
    {
        return Some(next);
    }
    let rows = order(before);
    let at = rows.iter().position(|t| t == acted).unwrap_or(0);
    rows[at..]
        .iter()
        .find(|t| *t != acted && now.contains(t))
        .or_else(|| rows[..at].iter().rev().find(|t| now.contains(t)))
        .cloned()
        .or_else(|| now.first().cloned())
}

pub fn label(lead: &Lead) -> String {
    [&lead.label, &lead.title].into_iter().find(|text| !text.is_empty()).cloned().unwrap_or_else(|| short(&lead.session_id).to_string())
}

pub fn activity(lead: &Lead) -> String {
    match &lead.current_activity {
        Some(activity) if !activity.tool.is_empty() => format!("{} · {}", activity.tool, label(lead)),
        _ => label(lead),
    }
}

fn first_line(text: &str) -> String {
    text.lines().map(str::trim).find(|line| !line.is_empty()).unwrap_or_default().to_string()
}

/// A change's state in a word or two, as queue rows show it.
pub fn badge(change: &LeadChange) -> String {
    match &change.pr {
        Some(pr) if pr.state == "merged" => format!("#{} merged", pr.number),
        Some(pr) if pr.state == "closed" => format!("#{} closed", pr.number),
        Some(pr) if pr.draft => format!("#{} draft", pr.number),
        Some(pr) => format!("PR #{}", pr.number),
        None if change.on_default_branch => change.branch.clone(),
        None => "local".to_string(),
    }
}

/// A change in one line: repo, branch against base, and what isn't pushed or committed.
pub fn change_summary(change: &LeadChange) -> String {
    let repo = change.repo.rsplit('/').find(|part| !part.is_empty()).unwrap_or(&change.repo);
    let mut parts = vec![if change.base.is_empty() {
        format!("{repo} {}", change.branch)
    } else {
        format!("{repo} {} → {}", change.branch, change.base)
    }];
    if let Some(ahead) = change.ahead.filter(|n| *n > 0) {
        parts.push(format!("{ahead} commit{}", if ahead == 1 { "" } else { "s" }));
    }
    if let Some(unpushed) = change.unpushed.filter(|n| *n > 0) {
        parts.push(format!("↑{unpushed}"));
    }
    if change.uncommitted > 0 {
        parts.push(format!("{} uncommitted", change.uncommitted));
    }
    if change.on_default_branch {
        parts.push("default branch".to_string());
    }
    parts.join(" · ")
}

/// One lead in the lead list.
#[derive(Clone, Debug, PartialEq)]
pub struct LeadRow {
    pub session_id: String,
    pub handle: String,
    pub label: String,
    pub state: String,
    pub activity: String,
    pub changes: Vec<String>,
    pub since: i64,
    pub unseen: bool,
}

/// Every lead, in handle order.
pub fn lead_rows(model: &Model) -> Vec<LeadRow> {
    let mut rows: Vec<LeadRow> = model
        .leads()
        .map(|lead| LeadRow {
            session_id: lead.session_id.clone(),
            handle: handle(&lead.handle, &lead.session_id),
            label: label(lead),
            state: lead.display_state.clone(),
            activity: lead.current_activity.as_ref().map(|a| a.tool.clone()).unwrap_or_default(),
            changes: lead.changes.iter().map(|change| format!("{} · {}", badge(change), change_summary(change))).collect(),
            since: lead.state_since,
            unseen: lead.unseen,
        })
        .collect();
    rows.sort_by(|a, b| a.handle.cmp(&b.handle).then_with(|| a.session_id.cmp(&b.session_id)));
    rows
}

/// How long ago `since` (Unix ms) was, in the queue's short form.
pub fn age(now: i64, since: i64) -> String {
    if since <= 0 || now <= since {
        return String::new();
    }
    let minutes = (now - since) / 60_000;
    match minutes {
        0 => "now".to_string(),
        1..=59 => format!("{minutes}m"),
        60..=1439 => format!("{}h", minutes / 60),
        _ => format!("{}d", minutes / 1440),
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn endpoint(key: &str, dir: &str, chiefs: &[&str]) -> Endpoint {
        Endpoint {
            key: key.into(),
            working_dir: dir.into(),
            chief_session_ids: chiefs.iter().map(|c| c.to_string()).collect(),
            ..Endpoint::default()
        }
    }

    fn event(kind: &str, key: &str, data: Value) -> Event {
        Event { kind: kind.into(), key: key.into(), class: "state".into(), scope: "global".into(), data, ..Event::default() }
    }

    fn snapshot(global: Value) -> Snapshot {
        serde_json::from_value(json!({"seq": "e.1", "scopes": {"global": global}})).unwrap()
    }

    fn two_hosts() -> Model {
        let mut model = Model::default();
        model.set_hosts(vec![endpoint("chief", "/dev/topics", &["c-topics"]), endpoint("bank", "/dev/topics/bank", &["c-bank"])]);
        model
    }

    #[test]
    fn a_question_keeps_its_newest_copy_across_endpoints() {
        let mut model = two_hosts();
        let q = |state: &str, at: i64| json!({"question_id": 9, "lead_id": "l1", "chief_id": "c-topics", "state": state, "updated_at": at});
        model.apply_event("chief", event("lead_question.changed", "question:9", q("open", 100)));
        model.apply_event("bank", event("lead_question.changed", "question:9", q("answered", 300)));
        model.apply_event("chief", event("lead_question.changed", "question:9", q("proposed", 200)));
        assert_eq!(model.question(9).unwrap().state, "answered");
        model.apply_event("chief", event("lead_question.changed", "question:9", q("dismissed", 300)));
        assert_eq!(model.question(9).unwrap().state, "dismissed", "an equal updated_at is the later publish");
    }

    #[test]
    fn removed_values_and_closed_leads_delete_their_keys() {
        let mut model = two_hosts();
        model.apply_event("chief", event("background_task.changed", "bg:t1", json!({"call_id": "t1", "handle": "scout"})));
        model.apply_event("chief", event("lead.changed", "lead:l1", json!({"session_id": "l1", "display_state": "done"})));
        assert_eq!(model.background_tasks().count(), 1);
        assert!(model.lead("l1").is_some());

        model.apply_event("chief", event("background_task.changed", "bg:t1", json!({"call_id": "t1", "removed": true})));
        model.apply_event("chief", event("lead.changed", "lead:l1", json!({"session_id": "l1", "display_state": "closed"})));
        assert_eq!(model.background_tasks().count(), 0);
        assert!(model.lead("l1").is_none());
    }

    #[test]
    fn a_snapshot_replaces_only_its_own_endpoints_entities() {
        let mut model = two_hosts();
        model.apply_event(
            "chief",
            event("lead.changed", "lead:a", json!({"session_id": "a", "chief_session_id": "c-topics", "display_state": "working"})),
        );
        model.apply_event(
            "bank",
            event("lead.changed", "lead:b", json!({"session_id": "b", "chief_session_id": "c-bank", "display_state": "working"})),
        );
        model.apply_snapshot(
            "chief",
            snapshot(json!({"leads": [{"session_id": "c", "chief_session_id": "c-topics", "display_state": "done",
                "questions": [{"question_id": 1, "lead_id": "c", "chief_id": "c-topics", "state": "open", "updated_at": 5}]}],
                "pending_permissions": [{"id": "p1", "tool_name": "bash", "session_id": "c"}]})),
        );
        let mut ids: Vec<&str> = model.leads().map(|l| l.session_id.as_str()).collect();
        ids.sort();
        assert_eq!(ids, ["b", "c"]);
        assert_eq!(model.question(1).unwrap().state, "open");
        assert!(model.permission("p1").is_some());

        model.apply_event("chief", event("permission.resolved", "", json!({"tool_call_id": "", "request_id": "p1", "outcome": "granted"})));
        assert!(model.permission("p1").is_none());
    }

    #[test]
    fn an_endpoint_that_leaves_takes_its_entities_and_events_for_it_are_ignored() {
        let mut model = two_hosts();
        model.apply_event("bank", event("lead.changed", "lead:b", json!({"session_id": "b", "chief_session_id": "c-bank"})));
        model.set_hosts(vec![endpoint("chief", "/dev/topics", &["c-topics"])]);
        assert_eq!(model.leads().count(), 0);
        model.apply_event("bank", event("lead.changed", "lead:b", json!({"session_id": "b"})));
        assert_eq!(model.leads().count(), 0);
    }

    #[test]
    fn the_queue_groups_by_what_needs_brodie() {
        let mut model = two_hosts();
        let lead = |id: &str, state: &str, since: i64, unseen: bool| {
            event(
                "lead.changed",
                &format!("lead:{id}"),
                json!({"session_id": id, "handle": id, "label": format!("{id} label"), "chief_session_id": "c-topics",
                    "display_state": state, "state_since": since, "unseen": unseen}),
            )
        };
        for e in [
            lead("busy", "working", 10, false),
            lead("broke", "error", 20, false),
            lead("finished", "done", 30, true),
            lead("stopped", "interrupted", 40, true),
            lead("quiet", "idle", 50, false),
            lead("asker", "working", 60, false),
        ] {
            model.apply_event("chief", e);
        }
        let question = |id: i64, state: &str, sent: i64, created: i64| {
            event(
                "lead_question.changed",
                &format!("question:{id}"),
                json!({"question_id": id, "lead_id": "asker", "chief_id": "c-topics", "state": state, "body": "Cap at 5?\nMore.",
                    "answer_sent_at": sent, "created_at": created, "updated_at": 1}),
            )
        };
        for e in [question(1, "open", 0, 5), question(2, "proposed", 0, 15), question(3, "open", 99, 1), question(4, "answered", 0, 1)] {
            model.apply_event("chief", e);
        }
        model.apply_event(
            "chief",
            event(
                "permission.requested",
                "permission:p",
                json!({"id": "p", "session_id": "busy", "tool_name": "bash", "description": "Run make"}),
            ),
        );

        let groups = queue(&model, &BTreeSet::new());
        let shape: Vec<(GroupKind, Vec<(Kind, String)>)> =
            groups.iter().map(|g| (g.kind, g.items.iter().map(|i| (i.kind, i.handle.clone())).collect())).collect();
        assert_eq!(
            shape,
            vec![
                (
                    GroupKind::NeedsYou,
                    vec![
                        (Kind::Permission, "@busy".into()),
                        (Kind::Question, "@asker".into()),
                        (Kind::Question, "@asker".into()),
                        (Kind::Failed, "@broke".into())
                    ]
                ),
                (GroupKind::ToReview, vec![(Kind::Review, "@finished".into()), (Kind::Review, "@stopped".into())]),
                (GroupKind::WaitingOnLead, vec![(Kind::WaitingOnLead, "@asker".into())]),
                (GroupKind::Working, vec![(Kind::Working, "@busy".into()), (Kind::Working, "@asker".into())]),
            ]
        );
        assert_eq!(groups[0].items[1].text, "Cap at 5?");
    }

    #[test]
    fn leads_list_flat_by_handle_across_endpoints() {
        let mut model = two_hosts();
        let lead = |id: &str, chief: &str| {
            event(
                "lead.changed",
                &format!("lead:{id}"),
                json!({"session_id": id, "handle": id, "chief_session_id": chief, "display_state": "working"}),
            )
        };
        model.apply_event("chief", lead("t2", "c-topics"));
        model.apply_event("chief", lead("t1", "c-topics"));
        model.apply_event("bank", lead("b1", "c-bank"));
        model.apply_event("bank", lead("orphan", "c-gone"));
        let handles: Vec<String> = lead_rows(&model).into_iter().map(|row| row.handle).collect();
        assert_eq!(handles, ["@b1", "@orphan", "@t1", "@t2"]);
    }

    #[test]
    fn permissions_age_and_sort_by_when_they_were_shown() {
        let mut model = two_hosts();
        let ask = |id: &str, at: i64| {
            event("permission.requested", &format!("permission:{id}"), json!({"id": id, "tool_name": "bash", "created_at": at}))
        };
        model.apply_event("chief", ask("late", 300));
        model.apply_event("bank", ask("early", 100));
        model.apply_event(
            "chief",
            event(
                "lead_question.changed",
                "question:1",
                json!({"question_id": 1, "lead_id": "l", "chief_id": "c-topics", "state": "open", "created_at": 200, "updated_at": 1}),
            ),
        );
        let needs = &queue(&model, &BTreeSet::new())[0];
        let order: Vec<(Target, i64)> = needs.items.iter().map(|i| (i.target.clone(), i.since)).collect();
        assert_eq!(
            order,
            [(Target::Permission("early".into()), 100), (Target::Question(1), 200), (Target::Permission("late".into()), 300)]
        );
        assert_eq!(age(100 + 3 * 60_000, needs.items[0].since), "3m");
    }

    #[test]
    fn a_resolved_permission_drops_by_key_or_by_request() {
        let mut model = two_hosts();
        for id in ["p1", "p2", "p3"] {
            model.apply_event(
                "chief",
                event("permission.requested", &format!("permission:{id}"), json!({"id": id, "tool_call_id": format!("call-{id}")})),
            );
        }
        model.apply_event("chief", event("permission.resolved", "permission:p1", json!({"outcome": "granted"})));
        assert!(model.permission("p1").is_none());
        model.apply_event("chief", event("permission.resolved", "", json!({"tool_call_id": "call-p2", "outcome": "denied"})));
        assert!(model.permission("p2").is_none());
        assert!(model.permission("p3").is_some());
    }

    #[test]
    fn writes_route_to_the_publishing_endpoint_or_the_questions_chief() {
        let mut model = Model::default();
        let mut chief = endpoint("chief", "/dev/topics", &["c-topics"]);
        chief.socket = "/run/chief.sock".into();
        let mut bank = endpoint("9f2c1a", "/dev/topics/bank", &[]);
        bank.socket = "/run/9f2c1a.sock".into();
        model.set_hosts(vec![chief, bank]);
        model.apply_event("9f2c1a", event("permission.requested", "permission:p", json!({"id": "p", "tool_name": "bash"})));
        model.apply_event(
            "9f2c1a",
            event(
                "lead_question.changed",
                "question:4",
                json!({"question_id": 4, "lead_id": "l", "chief_id": "c-topics", "state": "open", "updated_at": 1}),
            ),
        );
        model.apply_event(
            "9f2c1a",
            event("lead_question.changed", "question:5", json!({"question_id": 5, "chief_id": "c-gone", "state": "open", "updated_at": 1})),
        );
        assert_eq!(model.socket_for(&Target::Permission("p".into())).as_deref(), Some("/run/9f2c1a.sock"));
        assert_eq!(model.socket_for(&Target::Question(4)).as_deref(), Some("/run/chief.sock"));
        assert_eq!(model.socket_for(&Target::Question(5)), None);
        assert_eq!(model.socket_for(&Target::Permission("gone".into())), None);
    }

    #[test]
    fn hidden_rows_leave_the_queue() {
        let model = crate::fixture::model();
        let all = order(&queue(&model, &BTreeSet::new()));
        let hidden = BTreeSet::from([Target::Question(41), Target::Permission("perm-1".into())]);
        let left = order(&queue(&model, &hidden));
        assert_eq!(left.len(), all.len() - 2);
        assert!(left.iter().all(|t| !hidden.contains(t)));
    }

    #[test]
    fn the_cursor_moves_through_rows_and_jumps_to_what_needs_brodie() {
        let groups = queue(&crate::fixture::model(), &BTreeSet::new());
        let needs: Vec<Target> = groups[0].items.iter().map(|i| i.target.clone()).collect();
        assert_eq!(
            needs,
            [
                Target::Question(41),
                Target::Question(57),
                Target::Lead("lead-decay".into()),
                Target::Permission("perm-1".into()),
                Target::Permission("perm-2".into())
            ]
        );
        let rows = order(&groups);
        assert_eq!(step(&groups, None, true), Some(rows[0].clone()));
        assert_eq!(step(&groups, Some(&rows[0]), true), Some(rows[1].clone()));
        assert_eq!(step(&groups, Some(&rows[0]), false), Some(rows[0].clone()));
        assert_eq!(step(&groups, rows.last(), true), rows.last().cloned());
        assert_eq!(next_needing(&groups, None), Some(Target::Question(41)));
        assert_eq!(next_needing(&groups, Some(&Target::Question(57))), Some(Target::Lead("lead-decay".into())));
        assert_eq!(next_needing(&groups, Some(&Target::Permission("perm-2".into()))), Some(Target::Question(41)));
        assert_eq!(next_needing(&groups, Some(&Target::Lead("lead-vera".into()))), Some(Target::Question(41)));
    }

    #[test]
    fn after_an_action_the_cursor_lands_on_the_next_thing_that_needs_brodie() {
        let model = crate::fixture::model();
        let before = queue(&model, &BTreeSet::new());
        let without = |t: Target| queue(&model, &BTreeSet::from([t]));
        let acted = Target::Question(57);
        assert_eq!(land(&before, &without(acted.clone()), &acted), Some(Target::Lead("lead-decay".into())));
        let last = Target::Permission("perm-2".into());
        assert_eq!(land(&before, &without(last.clone()), &last), Some(Target::Question(41)), "wraps to the oldest");

        let alone = BTreeSet::from([Target::Question(41), Target::Question(57), Target::Lead("lead-decay".into())]);
        let mut hidden = alone.clone();
        hidden.insert(Target::Permission("perm-1".into()));
        let before = queue(&model, &alone);
        let acted = Target::Permission("perm-1".into());
        assert_eq!(land(&before, &queue(&model, &hidden), &acted), Some(Target::Permission("perm-2".into())));
        hidden.insert(Target::Permission("perm-2".into()));
        let rows = order(&queue(&model, &hidden));
        let before = queue(&model, &{
            let mut h = hidden.clone();
            h.remove(&Target::Permission("perm-2".into()));
            h
        });
        let acted = Target::Permission("perm-2".into());
        assert_eq!(land(&before, &queue(&model, &hidden), &acted), Some(rows[0].clone()), "no needs left: the row after it");
    }

    #[test]
    fn chiefs_come_from_run_files_info_and_instance() {
        let mut model = two_hosts();
        model.apply_stream(
            "bank",
            StreamMsg::Connected(
                serde_json::from_value(
                    json!({"protocol": 1, "instance": {"working_dir": "/dev/topics/bank", "chief_session_ids": ["c-bank-2"]}}),
                )
                .unwrap(),
            ),
        );
        model.apply_event("chief", event("instance.changed", "instance", json!({"chief_session_ids": ["c-topics-2"]})));
        let ids: Vec<String> = model.chiefs().into_keys().collect();
        assert_eq!(ids, ["c-bank", "c-bank-2", "c-topics", "c-topics-2"]);
    }

    #[test]
    fn the_model_settles_once_every_host_has_a_snapshot() {
        let mut model = Model::default();
        assert!(!model.settled());
        model = two_hosts();
        model.apply_stream("chief", StreamMsg::Snapshot(snapshot(json!({}))));
        assert!(!model.settled());
        model.apply_stream("bank", StreamMsg::Refused("speaks protocol 2".into()));
        assert!(model.settled());
    }

    #[test]
    fn changes_read_as_one_line() {
        let change: LeadChange =
            serde_json::from_value(json!({"repo": "/r/anvil", "branch": "feat/x", "base": "main", "ahead": 3, "unpushed": 1,
            "uncommitted": 2, "pr": {"number": 231, "state": "open", "draft": true}}))
            .unwrap();
        assert_eq!(badge(&change), "#231 draft");
        assert_eq!(change_summary(&change), "anvil feat/x → main · 3 commits · ↑1 · 2 uncommitted");
        assert_eq!(age(10 * 60_000, 0), "");
        assert_eq!(age(3 * 3_600_000, 1), "2h");
    }
}
