//! The background side: a supervisor (a `rune::task::serve` service) rescans the run dir every
//! second and keeps one stream thread per live endpoint. Everything they learn goes down one
//! channel to the UI thread, which `AppSpec::poll` drains after the waker fires.

use std::collections::BTreeMap;
use std::ops::ControlFlow;
use std::path::PathBuf;
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::mpsc::{self, Sender};
use std::time::Duration;

use rune::Waker;

use crate::actions;
use crate::api::Endpoint;
use crate::discovery;
use crate::model::Update;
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

struct Stream {
    socket: String,
    stop: Arc<AtomicBool>,
}

struct Supervisor {
    data_dir: PathBuf,
    updates: Sender<Update>,
    waker: Waker,
    client_id: String,
    streams: BTreeMap<String, Stream>,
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
            self.streams.insert(id.clone(), Stream { socket: endpoint.socket.clone(), stop: stop.clone() });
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

/// Follows `scopes` on the endpoint at `socket` for the selected lead's sheet; news comes back
/// as [`Update::Session`] for `lead`. Setting the returned flag stops it.
pub fn follow_session(socket: &str, scopes: String, lead: String, updates: Sender<Update>, waker: Waker) -> Arc<AtomicBool> {
    let stop = Arc::new(AtomicBool::new(false));
    let client = Client::new(socket, actions::client_id()).with_scopes(scopes);
    let flag = stop.clone();
    let _ = std::thread::Builder::new().name("anvil-gui-session".into()).spawn(move || {
        wire::follow(&client, &flag, &mut |msg| {
            if !flag.load(Ordering::Relaxed) && updates.send(Update::Session { lead: lead.clone(), msg }).is_ok() {
                waker();
            }
        });
    });
    stop
}
