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
    stop: Arc<AtomicBool>,
    conn: Arc<Mutex<Option<UnixStream>>>,
}

impl Follow {
    fn new(scope: String) -> Follow {
        Follow { scope, stop: Arc::new(AtomicBool::new(false)), conn: Arc::new(Mutex::new(None)) }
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
}

/// Where the selected lead's session stream comes from: a thread live, or a log tests read.
pub enum Sessions {
    Live { updates: Sender<Update>, waker: Waker },
    Capture { opened: Vec<String>, closed: Vec<String> },
}

impl Sessions {
    /// Follows `stream`'s session scope on the endpoint at `socket` from `since`. The thread
    /// filters and decodes what it reads (see [`transcript::news`] and [`chat::chief_news`]) and
    /// sends only that, as [`Update::Session`] or [`Update::Chief`].
    pub fn open(&mut self, socket: &str, stream: Stream, since: Option<String>) -> Follow {
        let follow = Follow::new(stream.scope());
        match self {
            Sessions::Capture { opened, .. } => opened.push(stream.scope()),
            Sessions::Live { updates, waker } => {
                let mut client = Client::new(socket, actions::client_id()).with_scopes(stream.scope());
                client.conn = Some(follow.conn.clone());
                let (updates, waker, stop) = (updates.clone(), waker.clone(), follow.stop.clone());
                let _ = std::thread::Builder::new().name("anvil-gui-session".into()).spawn(move || {
                    let mut snapshots = 0;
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
