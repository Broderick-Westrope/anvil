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
    BackgroundTask, Endpoint, Event, Info, InstanceState, Lead, LeadChange, LeadUsage, Permission, PermissionResolved, Question, Snapshot,
    UsageSummary,
};
use crate::wire::StreamMsg;

/// What the background threads tell the UI.
#[derive(Clone, Debug)]
pub enum Update {
    /// The live endpoints, all of them, after a discovery scan.
    Hosts(Vec<Endpoint>),
    /// News from one endpoint's stream, by endpoint ID.
    Stream(String, StreamMsg),
    /// A held send's call came back: its result, or the server's refusal as text.
    Sent { id: u64, result: Result<Value, String> },
    /// `message.list` for a lead's session came back, slimmed on the worker: its messages and
    /// cursor, or none when the read failed.
    Messages { lead: String, seq: Option<String>, messages: Option<Vec<crate::transcript::SlimMessage>> },
    /// News from the selected lead's session stream, filtered and decoded on its thread.
    Session { lead: String, news: crate::transcript::SessionNews },
    /// The chief's branch ending at `leaf` came back, filtered on the worker: the lines the
    /// conversation keeps and every message ID on it, or none when the read failed.
    ChiefLines { chief: String, leaf: String, lines: Option<(Vec<crate::chat::Line>, Vec<String>)> },
    /// News from the chief's session stream, filtered and decoded on its thread.
    Chief { chief: String, news: crate::chat::ChiefNews },
    /// `turn.submit` to the chief came back.
    Turned { local: String, prompt: String, files: Vec<crate::attachments::Attachment>, result: Result<crate::api::TurnTicket, String> },
    /// `question.list` for the Chief handled fold came back.
    Handled(Result<Vec<Question>, String>),
    /// `lead.list` with the closed leads home lists came back.
    Home(Result<Vec<Lead>, String>),
    /// `lead.list` with the last month's closed leads came back, for mentions to link to.
    Known(Result<Vec<Lead>, String>),
    /// `lead.mark_viewed` for a lead at an activity time came back; `failed` holds the reason
    /// when it didn't go through (the contract's `reason`, else the error).
    Viewed { activity: (String, i64), failed: Option<String> },
    /// A `client.presence` report came back, with the reason when it failed.
    ChiefPresence(Option<String>),
    /// Today's cost, from `usage.summary`.
    Usage(UsageSummary),
    /// `lead.list` with closed leads, read to name cost rows nothing else names.
    CostNames(Result<Vec<Lead>, String>),
    /// A link handed to the system didn't open, and why.
    NotOpened(String),
    /// A notification was clicked, by its id.
    Opened(String),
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
    /// Today's cost, once a `usage.summary` has come back.
    pub usage: Option<UsageSummary>,
    /// How many times an open lead has left as closed (a `lead.changed` saying so, or a snapshot
    /// without it), so home knows to read its closed leads again.
    pub closes: u64,
    /// Closed leads `lead.changed` has brought since home last took them.
    pub closed_news: Vec<Lead>,
    /// Names for cost rows the summary and the open leads don't name.
    pub cost_names: CostNames,
}

/// Lead names read from `lead.list` for the cost popover, by session ID, and when they were
/// last asked for.
#[derive(Clone, Debug, Default)]
pub struct CostNames {
    /// Handle and label by lead session ID.
    pub names: BTreeMap<String, (String, String)>,
    /// The unnamed IDs every read so far asked about: only a new one reads again.
    pub tried: BTreeSet<String>,
    /// When the last read was asked, on the window clock.
    pub asked: Option<f64>,
}

impl Model {
    pub fn apply(&mut self, update: Update) {
        match update {
            Update::Hosts(endpoints) => self.set_hosts(endpoints),
            Update::Stream(id, msg) => self.apply_stream(&id, msg),
            Update::Sent { .. }
            | Update::Messages { .. }
            | Update::Session { .. }
            | Update::ChiefLines { .. }
            | Update::Chief { .. }
            | Update::Turned { .. }
            | Update::Handled(_)
            | Update::Home(_)
            | Update::Known(_)
            | Update::Viewed { .. }
            | Update::ChiefPresence(_)
            | Update::NotOpened(_)
            | Update::Opened(_) => {}
            Update::Usage(summary) => self.usage = Some(summary),
            Update::CostNames(Ok(leads)) => {
                for lead in leads.into_iter().filter(|l| !l.handle.is_empty()) {
                    let text = [&lead.label, &lead.title].into_iter().find(|t| !t.is_empty()).cloned().unwrap_or_default();
                    self.cost_names.names.insert(lead.session_id, (lead.handle, text));
                }
            }
            Update::CostNames(Err(_)) => {}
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
        let held: Vec<String> = self
            .entities
            .iter()
            .filter(|(_, entry)| entry.source == id && matches!(entry.entity, Entity::Lead(_)))
            .map(|(key, _)| key.clone())
            .collect();
        self.entities.retain(|_, entry| entry.source != id);
        let Some(global) = snapshot.scopes.get("global") else { return };
        let open: BTreeSet<String> =
            global.leads.iter().filter(|l| l.display_state != "closed").map(|l| format!("lead:{}", l.session_id)).collect();
        if held.iter().any(|key| !open.contains(key)) {
            self.closes += 1;
        }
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
        for ask in &global.asks {
            self.put_question(id, ask.clone());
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
                    if lead.display_state == "closed" {
                        if self.lead(&lead.session_id).is_some() {
                            self.closes += 1;
                        }
                        self.closed_news.push(lead.clone());
                    }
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

    /// The socket a write about `target` goes to: for a permission the endpoint that published
    /// it, for a question or a lead the endpoint holding its chief.
    pub fn socket_for(&self, target: &Target) -> Option<String> {
        let endpoint_id = match target {
            Target::Permission(id) => self.entities.get(&format!("permission:{id}")).map(|entry| entry.source.clone())?,
            Target::Question(id) => {
                let chief = &self.question(*id)?.chief_id;
                self.hosts.iter().find(|(_, host)| host.chief_ids().contains(chief)).map(|(id, _)| id.clone())?
            }
            Target::Lead(id) => {
                let chief = &self.lead(id)?.chief_session_id;
                self.hosts.iter().find(|(_, host)| host.chief_ids().contains(chief)).map(|(id, _)| id.clone())?
            }
            Target::Handled(_) | Target::Closed(_) => return None,
        };
        self.hosts.get(&endpoint_id).map(|host| host.endpoint.socket.clone())
    }

    /// Whether a send about `target` still makes sense: a question or permission that waits for
    /// an answer, or a lead that is still open.
    pub fn still_open(&self, target: &Target) -> bool {
        match target {
            Target::Lead(id) => self.lead(id).is_some(),
            Target::Closed(_) => false,
            _ => self.awaits_answer(target),
        }
    }

    #[cfg(test)]
    pub fn forget_question(&mut self, id: i64) {
        self.entities.remove(&format!("question:{id}"));
    }

    pub fn is_ask(&self, target: &Target) -> bool {
        matches!(target, Target::Question(id) if self.question(*id).is_some_and(Question::is_ask))
    }

    /// The endpoint to read today's cost from: the chief host when it has a snapshot, else any
    /// host that has one.
    pub fn usage_socket(&self) -> Option<String> {
        let synced = || self.hosts.values().filter(|h| h.synced);
        synced().find(|h| !h.chief_ids().is_empty()).or_else(|| synced().next()).map(|h| h.endpoint.socket.clone())
    }

    /// Whether a permission prompt comes from the chief's work: its session, or the session tree
    /// it belongs to, is a chief or a lead. Ordinary windows' prompts are theirs to answer.
    pub fn in_chiefs_work(&self, p: &Permission) -> bool {
        let ours =
            |id: &str| !id.is_empty() && (self.lead(id).is_some() || self.hosts.values().any(|h| h.chief_ids().iter().any(|c| c == id)));
        ours(&p.session_id) || ours(&p.root_session_id)
    }

    /// `target` still waits for Brodie's answer: a pending permission, or an open or proposed
    /// question with no answer sent.
    pub fn awaits_answer(&self, target: &Target) -> bool {
        match target {
            Target::Permission(id) => self.permission(id).is_some(),
            Target::Question(id) => {
                self.question(*id).is_some_and(|q| (q.state == "open" || q.state == "proposed") && q.answer_sent_at == 0)
            }
            Target::Lead(_) | Target::Handled(_) | Target::Closed(_) => false,
        }
    }

    /// The chief: the first chief session any host lists. Its endpoint is looked up per call.
    pub fn chief(&self) -> Option<String> {
        self.hosts.values().flat_map(Host::chief_ids).next()
    }

    /// The summary's leads nothing names yet, as (chief, lead session ID): no handle in the
    /// summary, not open, and not read from `lead.list`.
    pub fn unnamed_cost_leads(&self) -> Vec<(String, String)> {
        let Some(usage) = &self.usage else { return Vec::new() };
        usage
            .chiefs
            .iter()
            .flat_map(|chief| chief.leads.iter().map(move |lead| (chief, lead)))
            .filter(|(_, lead)| cost_name(self, lead).is_none())
            .map(|(chief, lead)| (chief.chief_session_id.clone(), lead.session_id.clone()))
            .collect()
    }

    /// The endpoint holding `chief`.
    pub fn chief_socket(&self, chief: &str) -> Option<String> {
        self.hosts.values().find(|host| host.chief_ids().iter().any(|id| id == chief)).map(|host| host.endpoint.socket.clone())
    }
}

fn decode<T: DeserializeOwned>(data: &Value) -> Option<T> {
    serde_json::from_value(data.clone()).ok()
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
    /// A question the chief handled, in the Chief handled fold.
    Handled(i64),
    /// A lead the chief closed itself, opened from home.
    Closed(String),
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Kind {
    Question,
    Ask,
    Permission,
    Failed,
    Review,
    Working,
    /// A lead waiting on its own background jobs, which wake it.
    Waiting,
    Idle,
    Stopped,
    Handled,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum GroupKind {
    NeedsYou,
    ToReview,
    Working,
    Stopped,
    /// The Chief handled fold's rows, while it is open.
    Handled,
}

impl GroupKind {
    pub fn title(self) -> &'static str {
        match self {
            GroupKind::NeedsYou => "Needs you",
            GroupKind::ToReview => "To review",
            GroupKind::Working => "Working",
            GroupKind::Stopped => "Stopped",
            GroupKind::Handled => "Chief handled",
        }
    }
}

/// A done lead's changes as its review row's glyph shows them: one change's PR state, or
/// several.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum ChangeLook {
    Open,
    Draft,
    Merged,
    Closed,
    Local,
    Several,
}

impl ChangeLook {
    pub fn of(changes: &[LeadChange]) -> ChangeLook {
        let [change] = changes else { return ChangeLook::Several };
        ChangeLook::of_change(change)
    }

    /// One change's PR state: its PR's, or local without one.
    pub fn of_change(change: &LeadChange) -> ChangeLook {
        change.pr.as_ref().map_or(ChangeLook::Local, ChangeLook::of_pr)
    }

    pub fn of_pr(pr: &crate::api::PullRequest) -> ChangeLook {
        match pr.state.as_str() {
            "merged" => ChangeLook::Merged,
            "closed" => ChangeLook::Closed,
            _ if pr.draft => ChangeLook::Draft,
            _ => ChangeLook::Open,
        }
    }
}

/// One queue row, ready to draw.
#[derive(Clone, Debug, PartialEq)]
pub struct Item {
    pub target: Target,
    pub kind: Kind,
    pub handle: String,
    pub meta: String,
    /// The row's status line: the question's title, a permission's description, a failure, what a
    /// waiting lead waits on, a done lead's [`done_status`], or "idle"; empty for a working or
    /// stopped lead, or a waiting one that doesn't say on what.
    pub text: String,
    /// The asking or listed lead's label, for the row's tooltip; the sheet shows it as its title.
    pub label: String,
    /// A permission's command, shown after "Wants to run".
    pub command: String,
    /// A working, idle or stopped lead's tool or state, shown before its label in the row's tooltip;
    /// a handled question's answer.
    pub status: String,
    /// A done lead's change count and glyph.
    pub changes: usize,
    pub look: ChangeLook,
    pub since: i64,
    pub unseen: bool,
}

impl Item {
    pub fn new(target: Target, kind: Kind, handle: String, text: String, since: i64) -> Item {
        Item {
            target,
            kind,
            handle,
            meta: String::new(),
            text,
            label: String::new(),
            command: String::new(),
            status: String::new(),
            changes: 0,
            look: ChangeLook::Several,
            since,
            unseen: false,
        }
    }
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

fn question_handle(model: &Model, q: &Question) -> String {
    handle(&q.handle, model.lead(&q.lead_id).map_or(q.lead_id.as_str(), |l| l.handle.as_str()))
}

pub const CHIEF_HANDLE: &str = "chief";

/// The attention queue, in the mock's sections: open and proposed questions, pending
/// permissions and failed leads need Brodie (an answered question leaves, and its lead shows as
/// any other); done leads wait for review; working, waiting and idle leads, then stopped ones,
/// show last. A lead shows once: while it has a question or permission in the queue, that row stands for it. Oldest first
/// (working leads by when they started). Needs you is always there, even empty. Rows in
/// `hidden` (sends held or in flight) are left out.
pub fn queue(model: &Model, hidden: &BTreeSet<Target>) -> Vec<Group> {
    let mut asks: Vec<(String, Item)> = Vec::new();
    for q in model.questions() {
        if q.is_ask() && (q.state == "open" || q.state == "proposed") {
            let mut item =
                Item::new(Target::Question(q.question_id), Kind::Ask, CHIEF_HANDLE.into(), question_title(&q.body).0, q.created_at);
            item.meta = format!("q{}", q.question_id);
            asks.push((String::new(), item));
        } else if (q.state == "open" || q.state == "proposed") && q.answer_sent_at == 0 {
            let mut item = Item::new(
                Target::Question(q.question_id),
                Kind::Question,
                question_handle(model, q),
                question_title(&q.body).0,
                q.created_at,
            );
            item.unseen = model.lead(&q.lead_id).is_some_and(|l| l.unseen);
            item.label = model.lead(&q.lead_id).map(label).unwrap_or_default();
            asks.push((q.lead_id.clone(), item));
        }
    }
    for p in model.permissions().filter(|p| model.in_chiefs_work(p)) {
        let lead = model.lead(&p.session_id).or_else(|| model.lead(&p.root_session_id));
        let text = if p.description.is_empty() { format!("{} wants permission", p.tool_name) } else { first_line(&p.description) };
        let who = lead.map_or_else(|| "Chief".to_string(), |l| handle(&l.handle, &l.session_id));
        let mut item = Item::new(Target::Permission(p.id.clone()), Kind::Permission, who, text, p.created_at);
        item.command = first_line(&p.input);
        item.unseen = lead.is_some_and(|l| l.unseen);
        item.label = lead.map(label).unwrap_or_default();
        asks.push((lead.map(|l| l.session_id.clone()).unwrap_or_default(), item));
    }
    asks.retain(|(_, item)| !hidden.contains(&item.target));
    let busy: BTreeSet<String> = asks.iter().map(|(lead, _)| lead.clone()).filter(|id| !id.is_empty()).collect();

    let mut needs: Vec<Item> = asks.into_iter().map(|(_, item)| item).collect();
    let mut review = Vec::new();
    let mut working = Vec::new();
    let mut stopped = Vec::new();
    for lead in model.leads() {
        if busy.contains(&lead.session_id) {
            continue;
        }
        let row = |kind: Kind, since: i64| {
            let mut item =
                Item::new(Target::Lead(lead.session_id.clone()), kind, handle(&lead.handle, &lead.session_id), String::new(), since);
            item.label = label(lead);
            item.unseen = lead.unseen;
            item
        };
        match lead.display_state.as_str() {
            "error" => {
                let mut item = row(Kind::Failed, lead.state_since);
                item.text = failed_status(lead);
                needs.push(item);
            }
            "done" => {
                let mut item = row(Kind::Review, lead.state_since);
                item.text = done_status(lead);
                item.changes = lead.changes.len();
                item.look = ChangeLook::of(&lead.changes);
                review.push(item);
            }
            "working" => {
                let mut item = row(Kind::Working, lead.created_at);
                item.status =
                    lead.current_activity.as_ref().map(|a| crate::readable::activity(&a.tool, &a.description)).unwrap_or_default();
                working.push(item);
            }
            "waiting" => {
                let mut item = row(Kind::Waiting, lead.created_at);
                item.text = waiting_status(&lead.waiting_on);
                item.status = if lead.waiting_on.is_empty() { "waiting".into() } else { format!("waiting on {}", lead.waiting_on) };
                working.push(item);
            }
            "idle" => {
                let mut item = row(Kind::Idle, lead.created_at);
                item.text = "idle".into();
                item.status = "idle".into();
                working.push(item);
            }
            "interrupted" => {
                let mut item = row(Kind::Stopped, lead.state_since);
                item.status = "stopped".into();
                stopped.push(item);
            }
            _ => {}
        }
    }

    let mut groups = Vec::new();
    for (kind, mut items) in
        [(GroupKind::NeedsYou, needs), (GroupKind::ToReview, review), (GroupKind::Working, working), (GroupKind::Stopped, stopped)]
    {
        items.retain(|item| !hidden.contains(&item.target));
        if items.is_empty() && kind != GroupKind::NeedsYou {
            continue;
        }
        items.sort_by(|a, b| a.since.cmp(&b.since).then_with(|| a.handle.cmp(&b.handle)));
        groups.push(Group { kind, items });
    }
    groups
}

/// One row of the cost popover.
#[derive(Clone, Debug, PartialEq)]
pub struct CostRow {
    pub name: String,
    pub label: String,
    pub cost: f64,
    /// The lead isn't open any more (the model doesn't hold it), as the mock's `.cr.closed`.
    pub closed: bool,
    /// Nothing names the lead: the row reads "unknown lead" and its short ID.
    pub unknown: bool,
}

/// Today's cost as the top bar and its popover show it: the total (every chief's `cost`), the
/// chiefs' own cost, and each lead, dearest first.
#[derive(Clone, Debug, PartialEq)]
pub struct CostToday {
    pub total: f64,
    pub chief: f64,
    pub leads: Vec<CostRow>,
}

/// A cost row's handle and label: the summary's, else the open lead's, else what `lead.list`
/// said; none when nothing names it.
fn cost_name(model: &Model, lead: &LeadUsage) -> Option<(String, String)> {
    let open = model.lead(&lead.session_id);
    let read = model.cost_names.names.get(&lead.session_id);
    let name = [Some(lead.handle.as_str()), open.map(|l| l.handle.as_str()), read.map(|(h, _)| h.as_str())]
        .into_iter()
        .flatten()
        .find(|h| !h.is_empty())?;
    let text = [Some(lead.label.as_str()), open.map(|l| l.label.as_str()), open.map(|l| l.title.as_str()), read.map(|(_, l)| l.as_str())]
        .into_iter()
        .flatten()
        .find(|l| !l.is_empty())
        .unwrap_or_default();
    Some((handle(name, name), text.to_string()))
}

/// What tells apart a lead nothing names: a lead's session ID is `<chief message>$$<tool call>`,
/// and leads started from one chief message share the first part, so the end of the tool call's.
fn distinct_id(id: &str) -> &str {
    match id.split_once("$$") {
        Some((_, call)) => call.char_indices().rev().nth(7).map_or(call, |(at, _)| &call[at..]),
        None => short(id),
    }
}

pub fn cost_today(model: &Model) -> Option<CostToday> {
    let usage = model.usage.as_ref()?;
    let mut leads: Vec<CostRow> = usage
        .chiefs
        .iter()
        .flat_map(|chief| &chief.leads)
        .map(|lead| {
            let closed = model.lead(&lead.session_id).is_none();
            match cost_name(model, lead) {
                Some((name, label)) => CostRow { name, label, cost: lead.cost, closed, unknown: false },
                None => CostRow {
                    name: "unknown lead".into(),
                    label: distinct_id(&lead.session_id).to_string(),
                    cost: lead.cost,
                    closed,
                    unknown: true,
                },
            }
        })
        .collect();
    leads.sort_by(|a, b| b.cost.total_cmp(&a.cost).then_with(|| a.name.cmp(&b.name)));
    Some(CostToday { total: usage.chiefs.iter().map(|c| c.cost).sum(), chief: usage.chiefs.iter().map(|c| c.own_cost).sum(), leads })
}

/// How many items need Brodie, for the window title.
pub fn needs_count(groups: &[Group]) -> usize {
    needing(groups).len()
}

/// Every row's target, in the order the queue shows them.
pub fn order(groups: &[Group]) -> Vec<Target> {
    groups.iter().flat_map(|g| g.items.iter().map(|item| item.target.clone())).collect()
}

fn needing(groups: &[Group]) -> Vec<Target> {
    groups.iter().filter(|g| g.kind == GroupKind::NeedsYou).flat_map(|g| g.items.iter().map(|item| item.target.clone())).collect()
}

/// The row after (or before) `selected`; from home (nothing in the queue selected) `j` starts at
/// the first row and `k` at the last.
pub fn step(groups: &[Group], selected: Option<&Target>, forward: bool) -> Option<Target> {
    let rows = order(groups);
    let Some(at) = selected.and_then(|t| rows.iter().position(|row| row == t)) else {
        return if forward { rows.first().cloned() } else { rows.last().cloned() };
    };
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

/// A failed lead's headline: the first line of what its last call returned, else its label.
pub fn headline(lead: &Lead) -> String {
    let line = first_line(&lead.result);
    if line.is_empty() { label(lead) } else { line }
}

/// A failed row's status: "Failed: " and the first line of what its last call returned, without
/// inline Markdown.
fn failed_status(lead: &Lead) -> String {
    let line = plain_inline(&first_line(&lead.result));
    if line.is_empty() { "Failed".into() } else { format!("Failed: {line}") }
}

/// A waiting row's status: what it waits on, without the `job: ` or `jobs: ` prefix; empty when
/// it doesn't say.
fn waiting_status(waiting_on: &str) -> String {
    let on = waiting_on.trim();
    let on = on.strip_prefix("jobs:").or_else(|| on.strip_prefix("job:")).map_or(on, str::trim_start);
    if on.is_empty() { String::new() } else { format!("Waiting on {on}") }
}

/// The most characters of a report's first line a done row shows before it uses the PR's state.
pub const REPORT_MAX: usize = 48;

/// A done lead's row status. Once every PR is decided (merged, closed, or approved with checks
/// passing), the first one approved and owed a merge, else the last; a PR whose lookup failed is
/// never decided. Otherwise its report's first line when it fits in [`REPORT_MAX`], else the
/// state of its first undecided PR, else "Done".
pub fn done_status(lead: &Lead) -> String {
    let prs: Vec<&crate::api::PullRequest> = lead.changes.iter().filter_map(|change| change.pr.as_ref()).collect();
    let looked_up = lead.changes.iter().all(|change| change.pr_error.is_empty());
    let mut decided: Vec<(&crate::api::PullRequest, String)> = prs.iter().map_while(|pr| decided_pr(pr).map(|s| (*pr, s))).collect();
    if looked_up && decided.len() == prs.len() {
        let owed = decided.iter().position(|(pr, _)| ChangeLook::of_pr(pr) == ChangeLook::Open);
        if let Some((_, status)) = owed.or(decided.len().checked_sub(1)).map(|at| decided.swap_remove(at)) {
            return status;
        }
    }
    let line = report_line(&first_line(&lead.result));
    if !line.is_empty() && line.chars().count() <= REPORT_MAX {
        return line;
    }
    let undecided = prs.into_iter().find(|pr| decided_pr(pr).is_none());
    undecided.map_or_else(|| "Done".to_string(), pr_status)
}

/// A PR's state when nothing is left but merging it, or it's over.
fn decided_pr(pr: &crate::api::PullRequest) -> Option<String> {
    let n = pr.number;
    match ChangeLook::of_pr(pr) {
        ChangeLook::Merged => Some(format!("PR #{n} merged")),
        ChangeLook::Closed => Some(format!("PR #{n} closed")),
        ChangeLook::Open
            if pr.review_decision == "approved" && crate::review::Checks::of_pr(pr) == Some(crate::review::Checks::Passing) =>
        {
            Some(format!("PR #{n} approved · merge"))
        }
        _ => None,
    }
}

/// An undecided PR's state: draft, its review decision and its checks.
fn pr_status(pr: &crate::api::PullRequest) -> String {
    let decision = match pr.review_decision.as_str() {
        "review_required" => Some("review required"),
        "changes_requested" => Some("changes requested"),
        "approved" => Some("approved"),
        _ => None,
    };
    let words: Vec<&str> =
        pr.draft.then_some("draft").into_iter().chain(decision).chain(crate::review::Checks::of_pr(pr).map(|c| c.words())).collect();
    if words.is_empty() { format!("PR #{} open", pr.number) } else { format!("PR #{} · {}", pr.number, words.join(" · ")) }
}

/// A lead's `@handle`, as its row shows it.
pub fn lead_handle(lead: &Lead) -> String {
    handle(&lead.handle, &lead.session_id)
}

pub fn label(lead: &Lead) -> String {
    [&lead.label, &lead.title].into_iter().find(|text| !text.is_empty()).cloned().unwrap_or_else(|| short(&lead.session_id).to_string())
}

fn first_line(text: &str) -> String {
    text.lines().map(str::trim).find(|line| !line.is_empty()).unwrap_or_default().to_string()
}

/// The most characters a question's title takes before it is cut at a word with an ellipsis.
pub const TITLE_MAX: usize = 160;

/// A question as its sheet shows it: a title, and the rest as Markdown. The title is the first
/// line's question (up to its first `?`), else its first sentence, else the line, whichever is
/// the first to fit in [`TITLE_MAX`] once its inline Markdown markers are gone; punctuation inside
/// inline code doesn't count. When none fits, the title is the first sentence cut at a word with
/// an ellipsis and the rest is the whole body, so nothing is lost.
pub fn question_title(body: &str) -> (String, String) {
    let body = body.trim();
    let (line, after) = match body.split_once('\n') {
        Some((line, after)) => (line.trim_end(), after),
        None => (body, ""),
    };
    let ends = title_ends(line);
    let fits = ends.iter().copied().find(|&end| plain_inline(&line[..end]).chars().count() <= TITLE_MAX);
    let Some(end) = fits else {
        let shortest = ends.iter().copied().min().unwrap_or(line.len());
        return (clip_words(&plain_inline(&line[..shortest]), TITLE_MAX), body.to_string());
    };
    let tail = line[end..].trim();
    let rest = match (tail.is_empty(), after.trim().is_empty()) {
        (true, _) => after.trim().to_string(),
        (false, true) => tail.to_string(),
        (false, false) => format!("{tail}\n{}", after.trim_end()),
    };
    (plain_inline(&line[..end]), rest)
}

/// Where a title may end in `line`, in order of preference: after its first `?`, after its first
/// sentence, and the line's end. Punctuation inside inline code is skipped.
fn title_ends(line: &str) -> Vec<usize> {
    let mut code = false;
    let (mut question, mut sentence) = (None, None);
    let bytes = line.as_bytes();
    for (at, ch) in line.char_indices() {
        match ch {
            '`' => code = !code,
            '?' if !code && question.is_none() => question = Some(at + 1),
            '.' | '!' if !code && sentence.is_none() && bytes.get(at + 1).is_none_or(|b| *b == b' ') => sentence = Some(at + 1),
            _ => {}
        }
    }
    question.into_iter().chain(sentence).chain([line.len()]).collect()
}

/// `text` without inline Markdown's markers: code spans' backticks and strong emphasis.
pub fn plain_inline(text: &str) -> String {
    text.replace('`', "").replace("**", "").replace("__", "").trim().to_string()
}

/// A report's first line as a row reads it: link and image text kept, bare and `<…>` URLs
/// dropped, code spans' backticks, emphasis and heading marks gone, spaces collapsed. Emphasis
/// touching a word character outside its markers (`__init__.py`, `a*b*`) stays as written.
fn report_line(text: &str) -> String {
    use rune_markdown::{Event, LinkType, Options, Parser, Tag};
    let mut out = String::new();
    let mut skip = 0usize;
    for (event, range) in Parser::new_ext(text, Options::ENABLE_AUTOLINKS).into_offset_iter() {
        if skip > 0 {
            match event {
                Event::Start(_) => skip += 1,
                Event::End(_) => skip -= 1,
                _ => {}
            }
            continue;
        }
        match event {
            Event::Start(Tag::Link { link_type: LinkType::Autolink | LinkType::Email, .. }) => skip = 1,
            Event::Start(Tag::Emphasis | Tag::Strong) if in_a_word(text, range.clone()) => {
                out.push_str(&text[range]);
                skip = 1;
            }
            Event::Text(t) | Event::Code(t) => out.push_str(&t),
            Event::SoftBreak | Event::HardBreak => out.push(' '),
            _ => {}
        }
    }
    out.split_whitespace().collect::<Vec<_>>().join(" ")
}

/// Whether the text at `range` touches a letter or digit just outside it, or a `.` before one.
fn in_a_word(text: &str, range: std::ops::Range<usize>) -> bool {
    let before = text[..range.start].chars().next_back();
    let mut after = text[range.end..].chars();
    let next = after.next();
    let word = |c: Option<char>| c.is_some_and(char::is_alphanumeric);
    word(before) || word(next) || (next == Some('.') && word(after.next()))
}

/// `text` cut to at most `max` characters at a word, with an ellipsis.
fn clip_words(text: &str, max: usize) -> String {
    if text.chars().count() <= max {
        return text.to_string();
    }
    let cut: String = text.chars().take(max.saturating_sub(1)).collect();
    let cut = cut.rsplit_once(char::is_whitespace).map_or(cut.as_str(), |(head, _)| head);
    format!("{}…", cut.trim_end_matches(|c: char| c.is_whitespace() || ",;:".contains(c)))
}

/// How long ago `since` (Unix ms) was, as the mock writes it: `<1m`, `52m`, `1h14`, and
/// hours past a day (`26h03`), then days from 100 hours (`4d`, `99d+` past 99 days) so the queue's
/// age column always holds it.
pub fn age(now: i64, since: i64) -> String {
    if since <= 0 {
        return String::new();
    }
    let minutes = (now - since).max(0) / 60_000;
    match minutes {
        0 => "<1m".to_string(),
        1..=59 => format!("{minutes}m"),
        60..6000 => format!("{}h{:02}", minutes / 60, minutes % 60),
        _ if minutes / 1440 > 99 => "99d+".to_string(),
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
        model.set_hosts(vec![endpoint("chief", "/dev/topics", &["c-topics"]), endpoint("tidepool", "/dev/tidepool", &["c-tidepool"])]);
        model
    }

    #[test]
    fn a_question_keeps_its_newest_copy_across_endpoints() {
        let mut model = two_hosts();
        let q = |state: &str, at: i64| json!({"question_id": 9, "lead_id": "l1", "chief_id": "c-topics", "state": state, "updated_at": at});
        model.apply_event("chief", event("lead_question.changed", "question:9", q("open", 100)));
        model.apply_event("tidepool", event("lead_question.changed", "question:9", q("answered", 300)));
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
    fn a_lead_leaving_as_closed_counts_a_close_and_keeps_its_closed_copy() {
        let mut model = two_hosts();
        let lead =
            |id: &str, state: &str| json!({"session_id": id, "chief_session_id": "c-topics", "display_state": state, "closed_by": "chief"});
        model.apply_event("chief", event("lead.changed", "lead:l1", lead("l1", "done")));
        assert_eq!(model.closes, 0);
        model.apply_event("chief", event("lead.changed", "lead:l1", lead("l1", "closed")));
        assert_eq!(model.closes, 1);
        assert_eq!(model.closed_news.iter().map(|l| (l.session_id.as_str(), l.closed_by.as_str())).collect::<Vec<_>>(), [("l1", "chief")]);
        model.apply_event("chief", event("lead.changed", "lead:l1", lead("l1", "closed")));
        assert_eq!(model.closes, 1, "a closed lead republished (marked viewed) isn't another close");
        assert_eq!(model.closed_news.len(), 2, "but its new copy still reaches home");

        model.apply_event("chief", event("lead.changed", "lead:l2", lead("l2", "working")));
        model.apply_snapshot(
            "chief",
            snapshot(json!({"leads": [{"session_id": "l3", "chief_session_id": "c-topics", "display_state": "working"}]})),
        );
        assert_eq!(model.closes, 2, "a snapshot without an open lead counts as a close");
        model.apply_snapshot(
            "chief",
            snapshot(json!({"leads": [{"session_id": "l3", "chief_session_id": "c-topics", "display_state": "working"}]})),
        );
        assert_eq!(model.closes, 2);
    }

    #[test]
    fn an_ask_row_carries_its_leads_unseen() {
        let model = crate::fixture::model();
        let mut model = model;
        model.apply_event(
            "chief",
            event(
                "lead.changed",
                "lead:lead-alerts",
                json!({"session_id": "lead-alerts", "chief_session_id": "chief-topics", "handle": "studio-alerts", "display_state": "working", "unseen": true, "last_activity_at": 5}),
            ),
        );
        let groups = queue(&model, &BTreeSet::new());
        let row = |t: Target| groups.iter().flat_map(|g| &g.items).find(|i| i.target == t).cloned().unwrap();
        assert!(row(Target::Question(57)).unseen, "a question asked counts as its lead's activity");
        assert!(!row(Target::Question(41)).unseen);
    }

    #[test]
    fn chief_asks_show_in_needs_you_as_the_chief_and_leave_once_resolved() {
        let mut model = two_hosts();
        let ask = |id: i64, state: &str, body: &str, at: i64| {
            json!({"question_id": id, "lead_id": "c-topics", "chief_id": "c-topics", "state": state, "body": body,
                "created_at": at, "notified_at": at, "updated_at": at})
        };
        model.apply_snapshot(
            "chief",
            snapshot(
                json!({"leads": [], "asks": [ask(61, "proposed", "Point ferry at v0.1.1?\n\nThe workflow cut it this morning.", 10)]}),
            ),
        );
        model.apply_event("chief", event("lead_question.changed", "question:62", ask(62, "open", "Start a lead on TLY-88?", 20)));
        let needs = |model: &Model| queue(model, &BTreeSet::new()).into_iter().find(|g| g.kind == GroupKind::NeedsYou).unwrap().items;
        let rows = needs(&model);
        assert_eq!(
            rows.iter().map(|i| (i.kind, i.handle.as_str(), i.meta.as_str(), i.text.as_str())).collect::<Vec<_>>(),
            [(Kind::Ask, "chief", "q61", "Point ferry at v0.1.1?"), (Kind::Ask, "chief", "q62", "Start a lead on TLY-88?")]
        );
        assert_eq!(model.socket_for(&Target::Question(61)), model.chief_socket("c-topics"), "writes go to the chief's host");

        model.apply_event("chief", event("lead_question.changed", "question:61", ask(61, "dismissed", "Point ferry at v0.1.1?", 30)));
        model.apply_event("chief", event("lead_question.changed", "question:62", ask(62, "answered", "Start a lead on TLY-88?", 40)));
        assert!(needs(&model).is_empty(), "an ask leaving open or proposed leaves the queue");

        let mut older = two_hosts();
        older.apply_snapshot("chief", snapshot(json!({"leads": []})));
        assert!(needs(&older).is_empty(), "an older host sends no asks");
    }

    #[test]
    fn a_snapshot_replaces_only_its_own_endpoints_entities() {
        let mut model = two_hosts();
        model.apply_event(
            "chief",
            event("lead.changed", "lead:a", json!({"session_id": "a", "chief_session_id": "c-topics", "display_state": "working"})),
        );
        model.apply_event(
            "tidepool",
            event("lead.changed", "lead:b", json!({"session_id": "b", "chief_session_id": "c-tidepool", "display_state": "working"})),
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
        model.apply_event("tidepool", event("lead.changed", "lead:b", json!({"session_id": "b", "chief_session_id": "c-tidepool"})));
        model.set_hosts(vec![endpoint("chief", "/dev/topics", &["c-topics"])]);
        assert_eq!(model.leads().count(), 0);
        model.apply_event("tidepool", event("lead.changed", "lead:b", json!({"session_id": "b"})));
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
                (GroupKind::ToReview, vec![(Kind::Review, "@finished".into())]),
                (GroupKind::Working, vec![(Kind::Idle, "@quiet".into())]),
                (GroupKind::Stopped, vec![(Kind::Stopped, "@stopped".into())]),
            ]
        );
        assert_eq!(groups[0].items[1].text, "Cap at 5?");
        assert_eq!(groups[3].items[0].status, "stopped");
        assert!(!order(&groups).contains(&Target::Question(3)), "an answered question leaves the queue");

        for id in [1, 2] {
            model.apply_event("chief", question(id, "answered", 0, 1));
        }
        let groups = queue(&model, &BTreeSet::new());
        assert!(groups[2].items.iter().any(|i| i.handle == "@asker" && i.kind == Kind::Working), "its lead shows as working");
    }

    #[test]
    fn needs_you_always_shows_and_a_lead_shows_once() {
        let mut model = two_hosts();
        let groups = queue(&model, &BTreeSet::new());
        assert_eq!(groups, vec![Group { kind: GroupKind::NeedsYou, items: Vec::new() }]);

        let lead = |id: &str, state: &str, created: i64| {
            let activity = if id == "late" { json!({"tool": "bash", "description": "Build GUI binary"}) } else { json!({"tool": "bash"}) };
            event(
                "lead.changed",
                &format!("lead:{id}"),
                json!({"session_id": id, "handle": id, "display_state": state, "created_at": created, "state_since": 900,
                    "current_activity": activity}),
            )
        };
        model.apply_event("chief", lead("late", "working", 300));
        model.apply_event("chief", lead("early", "working", 100));
        model.apply_event("chief", lead("resting", "idle", 200));
        model.apply_event("chief", lead("asking", "working", 50));
        model.apply_event(
            "chief",
            event(
                "lead.changed",
                "lead:watching",
                json!({"session_id": "watching", "handle": "watching", "display_state": "waiting", "created_at": 250,
                    "state_since": 900, "waiting_on": "job: Watch #409/#410"}),
            ),
        );
        model.apply_event(
            "chief",
            event("permission.requested", "permission:p", json!({"id": "p", "session_id": "asking", "input": "make test\nmore"})),
        );
        let groups = queue(&model, &BTreeSet::new());
        let working: Vec<(String, Kind, i64, String)> =
            groups[1].items.iter().map(|i| (i.handle.clone(), i.kind, i.since, i.status.clone())).collect();
        assert_eq!(
            working,
            [
                ("@early".into(), Kind::Working, 100, "Running a command".into()),
                ("@resting".into(), Kind::Idle, 200, "idle".into()),
                ("@watching".into(), Kind::Waiting, 250, "waiting on job: Watch #409/#410".into()),
                ("@late".into(), Kind::Working, 300, "Build GUI binary".into())
            ]
        );
        assert_eq!(groups[0].items[0].command, "make test");

        let held = queue(&model, &BTreeSet::from([Target::Permission("p".into())]));
        assert!(order(&held).contains(&Target::Lead("asking".into())), "while its permission is held the lead shows as working");
    }

    #[test]
    fn each_row_shows_one_status_line_and_keeps_its_label() {
        let mut model = two_hosts();
        let lead = |id: &str, extra: Value| {
            let mut data = json!({"session_id": id, "handle": id, "label": format!("{id} label"), "chief_session_id": "c-topics"});
            data.as_object_mut().unwrap().extend(extra.as_object().unwrap().clone());
            event("lead.changed", &format!("lead:{id}"), data)
        };
        for e in [
            lead("broke", json!({"display_state": "error", "result": "\npush rejected\nmore"})),
            lead("silent", json!({"display_state": "error"})),
            lead("finished", json!({"display_state": "done", "result": "Needs your merge OK"})),
            lead("watching", json!({"display_state": "waiting", "waiting_on": "job: #427 review"})),
            lead("waits", json!({"display_state": "waiting"})),
            lead("quiet", json!({"display_state": "idle"})),
            lead("busy", json!({"display_state": "working", "current_activity": {"tool": "bash"}})),
            lead("asker", json!({"display_state": "working"})),
        ] {
            model.apply_event("chief", e);
        }
        model.apply_event(
            "chief",
            event(
                "lead_question.changed",
                "question:1",
                json!({"question_id": 1, "lead_id": "asker", "chief_id": "c-topics", "state": "open",
                    "body": "Close TLY-1432 yourself? It duplicates TLY-1431.", "updated_at": 1}),
            ),
        );
        let rows: BTreeMap<String, (String, String)> =
            queue(&model, &BTreeSet::new()).into_iter().flat_map(|g| g.items).map(|item| (item.handle, (item.text, item.label))).collect();
        let row = |handle: &str| rows[handle].clone();
        assert_eq!(row("@asker"), ("Close TLY-1432 yourself?".into(), "asker label".into()));
        assert_eq!(row("@broke"), ("Failed: push rejected".into(), "broke label".into()));
        assert_eq!(row("@silent").0, "Failed");
        assert_eq!(row("@finished"), ("Needs your merge OK".into(), "finished label".into()));
        assert_eq!(row("@watching").0, "Waiting on #427 review");
        assert_eq!(row("@waits").0, "");
        assert_eq!(row("@quiet").0, "idle");
        assert_eq!(row("@busy"), (String::new(), "busy label".into()));
    }

    #[test]
    fn a_waiting_status_drops_the_job_or_jobs_prefix() {
        assert_eq!(waiting_status("job: #427 review"), "Waiting on #427 review");
        assert_eq!(waiting_status("jobs: #427 review; e2e run"), "Waiting on #427 review; e2e run");
        assert_eq!(waiting_status("  "), "");
    }

    #[test]
    fn a_failed_status_drops_inline_markdown() {
        let lead: Lead = serde_json::from_value(
            json!({"session_id": "f", "display_state": "error", "result": "**Push** of `main` rejected, see https://ci.io/1\nmore"}),
        )
        .unwrap();
        assert_eq!(failed_status(&lead), "Failed: Push of main rejected, see https://ci.io/1");
    }

    #[test]
    fn a_decided_lead_owing_a_merge_says_so_over_a_later_merged_pr() {
        let approved = json!({"number": 409, "state": "open", "review_decision": "approved", "checks": "success"});
        let merged = json!({"number": 410, "state": "merged"});
        assert_eq!(done_status(&done_lead("Short report", &[approved, merged])), "PR #409 approved · merge");
    }

    #[test]
    fn an_undecided_pr_after_an_approved_one_is_the_fallback() {
        let approved = json!({"number": 409, "state": "open", "review_decision": "approved", "checks": "success"});
        let waiting = json!({"number": 410, "state": "open", "review_decision": "review_required"});
        let long = "x".repeat(REPORT_MAX + 1);
        assert_eq!(done_status(&done_lead(&long, &[approved.clone(), waiting.clone()])), "PR #410 · review required");
        assert_eq!(done_status(&done_lead("Short report", &[approved, waiting])), "Short report");
    }

    #[test]
    fn a_failed_pr_lookup_keeps_a_lead_from_reading_as_decided() {
        let lead = |result: &str| -> Lead {
            serde_json::from_value(json!({"session_id": "d", "display_state": "done", "result": result, "changes": [
                {"repo": "r", "branch": "a", "pr": {"number": 409, "state": "merged"}},
                {"repo": "r", "branch": "b", "pr_error": "gh: not logged in"}
            ]}))
            .unwrap()
        };
        assert_eq!(done_status(&lead("Short report")), "Short report");
        assert_eq!(done_status(&lead(&"x".repeat(REPORT_MAX + 1))), "Done");
    }

    fn done_lead(result: &str, prs: &[Value]) -> Lead {
        let changes: Vec<Value> = prs.iter().map(|pr| json!({"repo": "r", "branch": "b", "pr": pr})).collect();
        serde_json::from_value(json!({"session_id": "d", "display_state": "done", "result": result, "changes": changes})).unwrap()
    }

    #[test]
    fn a_done_lead_whose_pr_merged_says_so_over_its_report() {
        let lead = done_lead("Short report", &[json!({"number": 409, "state": "merged"})]);
        assert_eq!(done_status(&lead), "PR #409 merged");
        let lead = done_lead("Short report", &[json!({"number": 409, "state": "closed"})]);
        assert_eq!(done_status(&lead), "PR #409 closed");
    }

    #[test]
    fn a_done_lead_whose_pr_is_approved_and_green_asks_for_the_merge() {
        let pr = json!({"number": 409, "state": "open", "review_decision": "approved", "checks": "success"});
        assert_eq!(done_status(&done_lead("Short report", &[pr])), "PR #409 approved · merge");
    }

    #[test]
    fn a_done_lead_shows_its_reports_first_line_when_short() {
        let pr = json!({"number": 409, "state": "open", "review_decision": "review_required"});
        assert_eq!(done_status(&done_lead("\nNeeds your **merge** OK\n\nDetail.", &[pr])), "Needs your merge OK");
    }

    #[test]
    fn a_reports_first_line_loses_links_urls_emphasis_and_heading_marks_before_the_count() {
        let report = "Opened [PR #412](https://github.com/o/r/pull/412), needs your merge";
        assert_eq!(done_status(&done_lead(report, &[])), "Opened PR #412, needs your merge");
        assert_eq!(report_line("## Fixed *the* _retry_ loop, see https://x.io/a/b"), "Fixed the retry loop, see");
        assert_eq!(report_line("Opened <https://x.io/a> for **you**"), "Opened for you");
        assert_eq!(report_line("Kept `*.go` and snake_case and 5 * 3"), "Kept *.go and snake_case and 5 * 3");
        assert_eq!(report_line("#409 merged"), "#409 merged");
    }

    #[test]
    fn a_reports_first_line_keeps_identifiers_globs_alt_text_and_link_text() {
        assert_eq!(report_line("Fixed __init__.py and *.go files"), "Fixed __init__.py and *.go files");
        assert_eq!(report_line("Kept *.go and a*b and 5 * 3"), "Kept *.go and a*b and 5 * 3");
        assert_eq!(report_line("See ![the chart](x.png) now"), "See the chart now");
        assert_eq!(report_line("Read [Foo](https://en.wiki/Foo_(bar)) first"), "Read Foo first");
    }

    #[test]
    fn a_question_title_and_other_status_lines_keep_urls() {
        assert_eq!(question_title("Is https://x.io/a_b up? It 502s."), ("Is https://x.io/a_b up?".to_string(), "It 502s.".to_string()));
        assert_eq!(plain_inline("See **https://x.io/a_b**"), "See https://x.io/a_b");
    }

    #[test]
    fn the_report_cutoff_counts_characters_not_bytes() {
        let fits = "é".repeat(REPORT_MAX);
        assert_eq!(done_status(&done_lead(&fits, &[])), fits);
        assert_eq!(done_status(&done_lead(&"é".repeat(REPORT_MAX + 1), &[])), "Done");
    }

    #[test]
    fn a_done_lead_with_a_long_report_shows_its_first_prs_state() {
        let long = "x".repeat(REPORT_MAX + 1);
        let pr = |extra: Value| {
            let mut pr = json!({"number": 409, "state": "open"});
            pr.as_object_mut().unwrap().extend(extra.as_object().unwrap().clone());
            pr
        };
        let status = |prs: &[Value]| done_status(&done_lead(&long, prs));
        assert_eq!(
            status(&[pr(json!({"review_decision": "review_required"})), json!({"number": 410, "state": "merged"})]),
            "PR #409 · review required"
        );
        assert_eq!(
            status(&[pr(json!({"review_decision": "changes_requested", "checks": "failure"}))]),
            "PR #409 · changes requested · checks failing"
        );
        assert_eq!(status(&[pr(json!({"draft": true}))]), "PR #409 · draft");
        assert_eq!(status(&[pr(json!({}))]), "PR #409 open");
        assert_eq!(status(&[]), "Done");
        assert_eq!(done_status(&done_lead("", &[])), "Done");
    }

    #[test]
    fn a_decided_pr_wins_only_when_every_pr_is_decided() {
        let merged = json!({"number": 409, "state": "merged"});
        let open = json!({"number": 410, "state": "open", "review_decision": "review_required"});
        let long = "x".repeat(REPORT_MAX + 1);
        assert_eq!(done_status(&done_lead(&long, &[merged.clone(), open.clone()])), "PR #410 · review required");
        assert_eq!(done_status(&done_lead("Short report", &[merged.clone(), open])), "Short report");
        let closed = json!({"number": 411, "state": "closed"});
        assert_eq!(done_status(&done_lead("Short report", &[merged, closed])), "PR #411 closed");
    }

    #[test]
    fn a_done_leads_glyph_follows_its_changes() {
        let change = |pr: Value| -> LeadChange { serde_json::from_value(json!({"repo": "r", "branch": "b", "pr": pr})).unwrap() };
        let look = |changes: &[LeadChange]| ChangeLook::of(changes);
        assert_eq!(look(&[change(json!({"number": 1, "state": "open"}))]), ChangeLook::Open);
        assert_eq!(look(&[change(json!({"number": 1, "state": "open", "draft": true}))]), ChangeLook::Draft);
        assert_eq!(look(&[change(json!({"number": 1, "state": "merged"}))]), ChangeLook::Merged);
        assert_eq!(look(&[change(json!({"number": 1, "state": "closed"}))]), ChangeLook::Closed);
        assert_eq!(look(&[change(Value::Null)]), ChangeLook::Local);
        assert_eq!(look(&[change(Value::Null), change(Value::Null)]), ChangeLook::Several);
    }

    #[test]
    fn permissions_age_and_sort_by_when_they_were_shown() {
        let mut model = two_hosts();
        let ask = |id: &str, at: i64| {
            event(
                "permission.requested",
                &format!("permission:{id}"),
                json!({"id": id, "session_id": "c-topics", "tool_name": "bash", "created_at": at}),
            )
        };
        model.apply_event("chief", ask("late", 300));
        model.apply_event("tidepool", ask("early", 100));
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
        let mut tidepool = endpoint("9f2c1a", "/dev/tidepool", &[]);
        tidepool.socket = "/run/9f2c1a.sock".into();
        model.set_hosts(vec![chief, tidepool]);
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
    fn only_prompts_from_the_chiefs_work_show() {
        let mut model = two_hosts();
        model.apply_event("chief", event("lead.changed", "lead:l", json!({"session_id": "l", "handle": "l", "display_state": "working"})));
        let ask = |id: &str, session: &str, root: &str| {
            event("permission.requested", &format!("permission:{id}"), json!({"id": id, "session_id": session, "root_session_id": root}))
        };
        model.apply_event("tidepool", ask("lead", "l", ""));
        model.apply_event("tidepool", ask("sub", "sub-1", "l"));
        model.apply_event("tidepool", ask("chief", "c-topics", ""));
        model.apply_event("tidepool", ask("chief-sub", "sub-2", "c-tidepool"));
        model.apply_event("tidepool", ask("window", "ses-9", "ses-9"));
        let shown: BTreeSet<Target> = order(&queue(&model, &BTreeSet::new())).into_iter().collect();
        let want: BTreeSet<Target> = ["lead", "sub", "chief", "chief-sub"].into_iter().map(|id| Target::Permission(id.into())).collect();
        assert_eq!(shown, want);
        assert!(model.permission("window").is_some(), "kept, just not shown");

        let fixture = queue(&crate::fixture::model(), &BTreeSet::new());
        assert!(!order(&fixture).contains(&Target::Permission("perm-2".into())));
    }

    #[test]
    fn todays_cost_totals_the_chiefs_and_lists_leads_dearest_first() {
        let mut model = crate::fixture::model();
        let today = cost_today(&model).expect("fixture usage");
        assert!((today.total - 14.12).abs() < 1e-9);
        assert!((today.chief - 3.18).abs() < 1e-9);
        let rows: Vec<(&str, &str, bool, bool)> =
            today.leads.iter().map(|r| (r.name.as_str(), r.label.as_str(), r.closed, r.unknown)).collect();
        assert_eq!(
            rows,
            [
                ("@anvil-serve-sse", "serve: SSE event stream for the GUI", false, false),
                ("@decay-backfill", "Backfill decay for November", true, false),
                ("@tally-lint", "Add lint rules for deploy-gate owners", false, false),
                ("@pipeline-retry", "Stop flaky e2e tests blocking the deploy gate", false, false),
                ("@cycle-time", "Chart cycle time per tally repo", false, false),
                ("unknown lead", "abe2ac90", true, true),
            ],
            "a closed lead is named from the summary; only one nothing names is unknown"
        );
        model.apply(Update::Usage(
            serde_json::from_value(json!({"chiefs": [{"cost": 2.0, "own_cost": 0.5}, {"cost": 1.5, "own_cost": 1.5}]})).unwrap(),
        ));
        let today = cost_today(&model).unwrap();
        assert_eq!((today.total, today.chief, today.leads.len()), (3.5, 2.0, 0));
        assert!(cost_today(&Model::default()).is_none());
    }

    #[test]
    fn leads_nothing_names_read_apart_and_lead_list_names_closed_ones() {
        let mut model = Model::default();
        model.apply(Update::Usage(
            serde_json::from_value(json!({"from": 1, "to": 2, "chiefs": [{"chief_session_id": "chief", "cost": 3.0, "leads": [
                {"session_id": "ae6e32a9-chief-msg$$toolu_01Kq7wXyZabcdefg", "cost": 2.0},
                {"session_id": "ae6e32a9-chief-msg$$toolu_01Kq7wXyZhijklmn", "cost": 1.0},
                {"session_id": "short$$abc", "cost": 0.5}
            ]}]}))
            .unwrap(),
        ));
        let rows = |model: &Model| cost_today(model).unwrap().leads.into_iter().map(|r| (r.name, r.label, r.unknown)).collect::<Vec<_>>();
        let unknown = |label: &str| ("unknown lead".to_string(), label.to_string(), true);
        assert_eq!(rows(&model), [unknown("Zabcdefg"), unknown("Zhijklmn"), unknown("abc")], "the tool call's end, not the shared prefix");
        assert_eq!(model.unnamed_cost_leads().len(), 3);

        model.apply(Update::CostNames(Ok(serde_json::from_value(json!([
            {"session_id": "ae6e32a9-chief-msg$$toolu_01Kq7wXyZhijklmn", "handle": "decay-backfill", "title": "Backfill decay", "display_state": "closed"},
            {"session_id": "ae6e32a9-chief-msg$$toolu_01Kq7wXyZabcdefg", "handle": "", "label": "no handle"}
        ]))
        .unwrap())));
        assert_eq!(
            rows(&model),
            [unknown("Zabcdefg"), ("@decay-backfill".into(), "Backfill decay".into(), false), unknown("abc")],
            "a closed lead lead.list names reads by its handle and title"
        );
        assert_eq!(
            model.unnamed_cost_leads(),
            [("chief".to_string(), "ae6e32a9-chief-msg$$toolu_01Kq7wXyZabcdefg".to_string()), ("chief".into(), "short$$abc".into())]
        );
        model.apply(Update::CostNames(Err("refused".into())));
        assert_eq!(rows(&model)[1].0, "@decay-backfill", "a failed read forgets nothing");
    }

    #[test]
    fn hidden_rows_leave_the_queue() {
        let model = crate::fixture::model();
        let all = order(&queue(&model, &BTreeSet::new()));
        let hidden = BTreeSet::from([Target::Question(41), Target::Permission("perm-1".into())]);
        let left = order(&queue(&model, &hidden));
        assert!(left.iter().all(|t| !hidden.contains(t)));
        assert!(!all.contains(&Target::Lead("lead-retry".into())));
        assert!(left.contains(&Target::Lead("lead-retry".into())) && left.contains(&Target::Lead("lead-flaky".into())));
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
                Target::Permission("perm-3".into())
            ]
        );
        let rows = order(&groups);
        assert_eq!(step(&groups, None, true), Some(rows[0].clone()));
        assert_eq!(step(&groups, None, false), rows.last().cloned(), "k from home starts at the last row");
        assert_eq!(step(&groups, Some(&rows[0]), true), Some(rows[1].clone()));
        assert_eq!(step(&groups, Some(&rows[0]), false), Some(rows[0].clone()));
        assert_eq!(step(&groups, rows.last(), true), rows.last().cloned());
        assert_eq!(next_needing(&groups, None), Some(Target::Question(41)));
        assert_eq!(next_needing(&groups, Some(&Target::Question(57))), Some(Target::Lead("lead-decay".into())));
        assert_eq!(next_needing(&groups, Some(&Target::Permission("perm-3".into()))), Some(Target::Question(41)));
        assert_eq!(next_needing(&groups, Some(&Target::Lead("lead-lint".into()))), Some(Target::Question(41)));
    }

    #[test]
    fn after_an_action_the_cursor_lands_on_the_next_thing_that_needs_brodie() {
        let model = crate::fixture::model();
        let before = queue(&model, &BTreeSet::new());
        let without = |t: Target| queue(&model, &BTreeSet::from([t]));
        let acted = Target::Question(57);
        assert_eq!(land(&before, &without(acted.clone()), &acted), Some(Target::Lead("lead-decay".into())));
        let last = Target::Permission("perm-3".into());
        assert_eq!(land(&before, &without(last.clone()), &last), Some(Target::Question(41)), "wraps to the oldest");

        let alone = BTreeSet::from([Target::Question(41), Target::Question(57), Target::Lead("lead-decay".into())]);
        let mut hidden = alone.clone();
        hidden.insert(Target::Permission("perm-1".into()));
        let before = queue(&model, &alone);
        let acted = Target::Permission("perm-1".into());
        assert_eq!(land(&before, &queue(&model, &hidden), &acted), Some(Target::Permission("perm-3".into())));
        hidden.insert(Target::Permission("perm-3".into()));
        let rows = order(&queue(&model, &hidden));
        let before = queue(&model, &{
            let mut h = hidden.clone();
            h.remove(&Target::Permission("perm-3".into()));
            h
        });
        let acted = Target::Permission("perm-3".into());
        assert_eq!(land(&before, &queue(&model, &hidden), &acted), Some(rows[0].clone()), "no needs left: the row after it");
    }

    #[test]
    fn chiefs_come_from_run_files_info_and_instance() {
        let mut model = two_hosts();
        model.apply_stream(
            "tidepool",
            StreamMsg::Connected(
                serde_json::from_value(
                    json!({"protocol": 1, "instance": {"working_dir": "/dev/tidepool", "chief_session_ids": ["c-tidepool-2"]}}),
                )
                .unwrap(),
            ),
        );
        model.apply_event("chief", event("instance.changed", "instance", json!({"chief_session_ids": ["c-topics-2"]})));
        let mut ids: Vec<String> = model.hosts.values().flat_map(Host::chief_ids).collect();
        ids.sort();
        assert_eq!(ids, ["c-tidepool", "c-tidepool-2", "c-topics", "c-topics-2"]);
    }

    #[test]
    fn the_model_settles_once_every_host_has_a_snapshot() {
        let mut model = Model::default();
        assert!(!model.settled());
        model = two_hosts();
        model.apply_stream("chief", StreamMsg::Snapshot(snapshot(json!({}))));
        assert!(!model.settled());
        model.apply_stream("tidepool", StreamMsg::Refused("speaks protocol 2".into()));
        assert!(model.settled());
    }

    #[test]
    fn a_question_title_is_its_first_question_or_sentence() {
        let long = "I looked at `gates/runner.go` and the retry loop retries any non-zero exit with no cap, which is why 41 runs retried more than 3 times last month. Should the cap be 5 attempts, or a 10-minute time box? Either bounds a stuck gate; the cap bounds cost and the box bounds the wait, and I can write either today once you pick. I'd also like to know whether 503 should count as retryable, since the docs only cover 429 and `ErrRateLimited`.";
        let (title, rest) = question_title(long);
        assert_eq!(
            title,
            "I looked at gates/runner.go and the retry loop retries any non-zero exit with no cap, which is why 41 runs retried more than 3 times last month."
        );
        assert!(
            rest.starts_with("Should the cap be 5 attempts"),
            "the question's start fits in no title, so the first sentence leads: {rest}"
        );
        assert!(rest.ends_with("`ErrRateLimited`."), "nothing lost");

        let (title, rest) = question_title("Cap retries at 5, or time-box the loop? I read `runner.go` first.\n\n- one\n- two");
        assert_eq!(title, "Cap retries at 5, or time-box the loop?");
        assert_eq!(rest, "I read `runner.go` first.\n\n- one\n- two");

        let (title, rest) = question_title("Run `go test ./...?` first. Then pick one");
        assert_eq!(title, "Run go test ./...? first.", "punctuation inside code doesn't end the title");
        assert_eq!(rest, "Then pick one");

        let (title, rest) = question_title("Pick a branch name for the notes file\nIt goes under `docs/`.");
        assert_eq!(title, "Pick a branch name for the notes file", "no ? or sentence: the line");
        assert_eq!(rest, "It goes under `docs/`.");

        let word = "word ".repeat(60);
        let (title, rest) = question_title(&word);
        assert!(title.ends_with('…') && title.chars().count() <= TITLE_MAX, "{title}");
        assert_eq!(rest, word.trim(), "a cut title keeps the whole body below");
        assert_eq!(question_title("**Warn** or fail?"), ("Warn or fail?".to_string(), String::new()));
    }

    #[test]
    fn the_queue_row_uses_the_question_title() {
        let mut model = two_hosts();
        model.apply_stream(
            "chief",
            StreamMsg::Snapshot(snapshot(
                json!({"leads": [{"session_id": "l1", "chief_session_id": "c", "handle": "h", "display_state": "working",
                "questions": [{"question_id": 7, "lead_id": "l1", "chief_id": "c", "state": "open",
                    "body": "Should `notes.md` live in docs? I made the branch already."}]}]}),
            )),
        );
        let groups = queue(&model, &BTreeSet::new());
        assert_eq!(groups[0].items[0].text, "Should notes.md live in docs?");
    }

    #[test]
    fn ages_read_as_the_mock_writes_them() {
        let min = 60_000;
        assert_eq!(age(10 * min, 0), "");
        assert_eq!(age(1_000 + 30_000, 1_000), "<1m");
        assert_eq!(age(1_000, 5_000), "<1m");
        assert_eq!(age(52 * min + 1, 1), "52m");
        assert_eq!(age(74 * min + 1, 1), "1h14");
        assert_eq!(age((26 * 60 + 3) * min + 1, 1), "26h03");
        assert_eq!(age((99 * 60 + 59) * min + 1, 1), "99h59");
        assert_eq!(age(100 * 60 * min + 1, 1), "4d");
        assert_eq!(age(99 * 24 * 60 * min + 1, 1), "99d");
        assert_eq!(age(400 * 24 * 60 * min + 1, 1), "99d+");
    }
}
