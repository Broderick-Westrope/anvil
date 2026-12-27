//! The background side: a supervisor (a `rune::task::serve` service) rescans the run dir every
//! second and keeps one stream thread per live endpoint. Everything they learn goes down one
//! channel to the UI thread, which `AppSpec::poll` drains after the waker fires.

use std::collections::BTreeMap;
use std::net::Shutdown;
use std::ops::ControlFlow;
use std::os::unix::net::UnixStream;
use std::path::PathBuf;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::mpsc::{self, Sender};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use rune::Waker;

use crate::actions;
use crate::api::Endpoint;
use crate::chat;
use crate::discovery;
use crate::model::Update;
use crate::transcript;
use crate::wire::{self, Client};

const SCAN_EVERY: Duration = Duration::from_secs(1);

/// Starts discovery and streaming for `data_dir`; updates go to `updates`.
pub fn start(data_dir: PathBuf, updates: Sender<Update>, waker: Waker) {
    let (scans, scan_rx) = mpsc::channel::<()>();
    let mut supervisor = Supervisor { data_dir, updates, waker, client_id: actions::client_id(), streams: BTreeMap::new(), last: None };
    let served = rune::task::serve("anvil-gui-hosts", scan_rx, move |()| {
        supervisor.scan();
        ControlFlow::Continue(())
    });
    if served.is_ok() {
        let _ = std::thread::Builder::new().name("anvil-gui-scan-timer".into()).spawn(move || {
            while scans.send(()).is_ok() {
                std::thread::sleep(SCAN_EVERY);
            }
        });
    }
}

struct HostStream {
    socket: String,
    stop: Arc<AtomicBool>,
}

struct Supervisor {
    data_dir: PathBuf,
    updates: Sender<Update>,
    waker: Waker,
    client_id: String,
    streams: BTreeMap<String, HostStream>,
    last: Option<Vec<Endpoint>>,
}

impl Supervisor {
    fn scan(&mut self) {
        let endpoints = discovery::live_endpoints(&self.data_dir);
        if self.last.as_ref() == Some(&endpoints) {
            return;
        }
        let _ = self.updates.send(Update::Hosts(endpoints.clone()));
        (self.waker)();

        let live: BTreeMap<String, &Endpoint> = endpoints.iter().map(|e| (e.id(), e)).collect();
        self.streams.retain(|id, stream| {
            let keep = live.get(id).is_some_and(|e| e.socket == stream.socket);
            if !keep {
                stream.stop.store(true, Ordering::Relaxed);
            }
            keep
        });
        for (id, endpoint) in live {
            if self.streams.contains_key(&id) {
                continue;
            }
            let stop = Arc::new(AtomicBool::new(false));
            self.streams.insert(id.clone(), HostStream { socket: endpoint.socket.clone(), stop: stop.clone() });
            let client = Client::new(&endpoint.socket, &self.client_id);
            let (updates, waker) = (self.updates.clone(), self.waker.clone());
            let _ =
                std::thread::Builder::new().name(format!("anvil-gui-stream-{id}")).spawn(move || stream(id, client, stop, updates, waker));
        }
        self.last = Some(endpoints);
    }
}

fn stream(id: String, client: Client, stop: Arc<AtomicBool>, updates: Sender<Update>, waker: Waker) {
    wire::follow(&client, &stop, &mut |msg| {
        if !stop.load(Ordering::Relaxed) {
            let _ = updates.send(Update::Stream(id.clone(), msg));
            waker();
        }
    });
}

/// A followed session stream: stopping it sets its flag and shuts its connection down, so the
/// thread ends at once rather than at the next event or heartbeat.
pub struct Follow {
    /// The scope it follows.
    pub scope: String,
    /// Whether it opened from a cursor, so it misses nothing after it.
    pub cursor: bool,
    stop: Arc<AtomicBool>,
    conn: Arc<Mutex<Option<UnixStream>>>,
}

impl Follow {
    fn new(scope: String, cursor: bool) -> Follow {
        Follow { scope, cursor, stop: Arc::new(AtomicBool::new(false)), conn: Arc::new(Mutex::new(None)) }
    }

    pub fn stop(&self) {
        self.stop.store(true, Ordering::Relaxed);
        if let Ok(conn) = self.conn.lock()
            && let Some(stream) = conn.as_ref()
        {
            let _ = stream.shutdown(Shutdown::Both);
        }
    }
}

/// A session stream the GUI follows: the selected lead's, or the chief's (for its pane, and for
/// the lead calls steer receipts read).
#[derive(Clone, Debug, PartialEq)]
pub enum Stream {
    Lead(String),
    Chief(String),
}

impl Stream {
    pub fn scope(&self) -> String {
        match self {
            Stream::Lead(id) | Stream::Chief(id) => format!("session:{id}"),
        }
    }

    /// The scopes its stream subscribes to. The chief's adds `project`, where the server records
    /// `session.updated`, which carries its todo list (Brodie's Today).
    pub fn scopes(&self) -> String {
        match self {
            Stream::Lead(_) => self.scope(),
            Stream::Chief(_) => format!("{},project", self.scope()),
        }
    }
}

/// Where the selected lead's session stream comes from: a thread live, or a log tests read.
pub enum Sessions {
    Live { updates: Sender<Update>, waker: Waker },
    Capture { opened: Vec<String>, closed: Vec<String>, since: Vec<Option<String>> },
}

impl Sessions {
    /// Follows `stream`'s [`Stream::scopes`] on the endpoint at `socket` from `since`. The thread
    /// filters and decodes what it reads (see [`transcript::news`] and [`chat::chief_news`]) and
    /// sends only that, as [`Update::Session`] or [`Update::Chief`].
    pub fn open(&mut self, socket: &str, stream: Stream, since: Option<String>) -> Follow {
        let follow = Follow::new(stream.scope(), since.is_some());
        match self {
            Sessions::Capture { opened, since: cursors, .. } => {
                opened.push(stream.scope());
                cursors.push(since);
            }
            Sessions::Live { updates, waker } => {
                let mut client = Client::new(socket, actions::client_id()).with_scopes(stream.scopes());
                client.conn = Some(follow.conn.clone());
                let (updates, waker, stop) = (updates.clone(), waker.clone(), follow.stop.clone());
                let _ = std::thread::Builder::new().name("anvil-gui-session".into()).spawn(move || {
                    let mut snapshots = usize::from(since.is_some());
                    wire::follow_from(&client, &stop, since, &mut |msg| {
                        if stop.load(Ordering::Relaxed) {
                            return;
                        }
                        let update = match &stream {
                            Stream::Lead(lead) => {
                                transcript::news(lead, msg, &mut snapshots).map(|news| Update::Session { lead: lead.clone(), news })
                            }
                            Stream::Chief(chief) => {
                                chat::chief_news(chief, msg, &mut snapshots).map(|news| Update::Chief { chief: chief.clone(), news })
                            }
                        };
                        if let Some(update) = update
                            && updates.send(update).is_ok()
                        {
                            waker();
                        }
                    });
                });
            }
        }
        follow
    }

    pub fn close(&mut self, follow: Follow) {
        follow.stop();
        if let Sessions::Capture { closed, .. } = self {
            closed.push(follow.scope.clone());
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::chat::ChiefNews;
    use crate::transcript::SessionNews;
    use crate::wire::fake::{events_response, fake_server, info_response};

    fn frame(seq: &str, kind: &str, scope: &str, data: &str) -> String {
        format!(
            "id: {seq}\nevent: {kind}\ndata: {{\"seq\":\"{seq}\",\"type\":\"{kind}\",\"class\":\"state\",\"scope\":\"{scope}\",\"data\":{data}}}\n\n"
        )
    }

    #[test]
    fn the_chief_stream_hears_its_todos_change_in_the_project_scope() {
        let body = [
            frame("e1.5", "snapshot", "", r#"{"seq":"e1.5","scopes":{"session:c1":{"session":{"id":"c1","todos":[]}},"project":{}}}"#),
            frame("e1.6", "session.updated", "project", r#"{"id":"other","todos":[{"content":"Not ours","status":"pending"}]}"#),
            frame("e1.7", "session.updated", "project", r#"{"id":"c1","todos":[{"content":"Review #412","status":"in_progress"}]}"#),
        ]
        .concat();
        let (_dir, socket, requests) = fake_server(vec![info_response(), events_response(&body)]);
        let (tx, rx) = mpsc::channel();
        let mut sessions = Sessions::Live { updates: tx, waker: Arc::new(|| {}) };
        let follow = sessions.open(socket.to_str().unwrap(), Stream::Chief("c1".into()), None);

        let mut todos = None;
        while todos.is_none() {
            if let Update::Chief { news: ChiefNews::Session { todos: got, .. }, .. } =
                rx.recv_timeout(Duration::from_secs(5)).expect("the chief's stream stalled")
            {
                todos = Some(got);
            }
        }
        sessions.close(follow);

        let todos = todos.unwrap();
        assert_eq!(todos.len(), 1);
        assert_eq!(todos[0].content, "Review #412", "only the chief's session updates its Today");
        let lines: Vec<String> = requests.try_iter().collect();
        assert!(
            lines[1].ends_with("&scopes=session%3Ac1%2Cproject HTTP/1.1"),
            "the server records session.updated in the project scope: {}",
            lines[1]
        );
    }

    #[test]
    fn a_snapshot_on_a_stream_opened_from_a_cursor_is_a_resync() {
        let body = [
            frame("e1.9", "resync", "", "{}"),
            frame("e1.9", "snapshot", "", r#"{"seq":"e1.9","scopes":{"session:lead-a":{}}}"#),
        ]
        .concat();
        let (_dir, socket, _requests) = fake_server(vec![info_response(), events_response(&body)]);
        let (tx, rx) = mpsc::channel();
        let mut sessions = Sessions::Live { updates: tx, waker: Arc::new(|| {}) };
        let follow = sessions.open(socket.to_str().unwrap(), Stream::Lead("lead-a".into()), Some("e1.4".into()));

        let again = loop {
            if let Update::Session { news: SessionNews::Snapshot { again, .. }, .. } =
                rx.recv_timeout(Duration::from_secs(5)).expect("the lead's stream stalled")
            {
                break again;
            }
        };
        sessions.close(follow);

        assert!(again, "the timeline reads its window again");
    }
}
