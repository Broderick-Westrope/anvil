//! HTTP/1.1 over Anvil's Unix socket, hand-rolled because the GUI needs only three requests:
//! `GET /v1/info`, `POST /v1/call/{method}` and the `GET /v1/events` SSE stream. [`follow`]
//! keeps one stream open, reconnecting with the last cursor so the server can resume it or
//! send `resync` and a fresh snapshot (serve contract §1, §7).

use std::fmt;
use std::io::{self, BufRead, BufReader, Read, Write};
use std::os::unix::net::UnixStream;
use std::path::PathBuf;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use serde::de::DeserializeOwned;
use serde_json::Value;

use crate::api::{Event, Info, PROTOCOL, Snapshot};

/// Longer than the server's 15s `head` heartbeat, so a silent stream counts as lost.
const STREAM_TIMEOUT: Duration = Duration::from_secs(40);
const CALL_TIMEOUT: Duration = Duration::from_secs(10);
const FIRST_RETRY: Duration = Duration::from_millis(250);
const MAX_RETRY: Duration = Duration::from_secs(5);

#[derive(Debug)]
pub enum WireError {
    Io(io::Error),
    Status(u16, String),
    Call { reason: String, message: String },
    Decode(String),
}

impl fmt::Display for WireError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            WireError::Io(err) => write!(f, "{err}"),
            WireError::Status(code, body) => write!(f, "HTTP {code}: {}", body.trim()),
            WireError::Call { reason, message } => write!(f, "{reason}: {message}"),
            WireError::Decode(err) => write!(f, "bad response: {err}"),
        }
    }
}

impl From<io::Error> for WireError {
    fn from(err: io::Error) -> Self {
        WireError::Io(err)
    }
}

/// One endpoint's socket, the client ID this GUI sends on every request, and the scopes its
/// event stream follows (comma-separated; `global` unless set). With `conn` set, each request
/// leaves a handle to its connection there, so another thread can shut it down at once.
#[derive(Clone, Debug)]
pub struct Client {
    pub socket: PathBuf,
    pub client_id: String,
    pub scopes: String,
    pub conn: Option<Arc<Mutex<Option<UnixStream>>>>,
}

impl Client {
    pub fn new(socket: impl Into<PathBuf>, client_id: impl Into<String>) -> Client {
        Client { socket: socket.into(), client_id: client_id.into(), scopes: "global".into(), conn: None }
    }

    /// The same client, following `scopes` instead.
    pub fn with_scopes(mut self, scopes: impl Into<String>) -> Client {
        self.scopes = scopes.into();
        self
    }

    pub fn info(&self) -> Result<Info, WireError> {
        let body = read_all(ok(self.request("GET", "/v1/info", None, CALL_TIMEOUT)?)?)?;
        serde_json::from_slice(&body).map_err(|err| WireError::Decode(err.to_string()))
    }

    /// `POST /v1/call/{method}`; the result on success, the contract's reason otherwise.
    pub fn call<T: DeserializeOwned>(&self, method: &str, params: &Value) -> Result<T, WireError> {
        let payload = serde_json::to_vec(params).map_err(|err| WireError::Decode(err.to_string()))?;
        let (status, body) = self.request("POST", &format!("/v1/call/{method}"), Some(&payload), CALL_TIMEOUT)?;
        let body = read_all(body)?;
        let Ok(reply) = serde_json::from_slice::<Value>(&body) else {
            return Err(WireError::Status(status, String::from_utf8_lossy(&body).into_owned()));
        };
        if let Some(err) = reply.get("error").filter(|err| !err.is_null()) {
            let field = |name: &str| err.get(name).and_then(Value::as_str).unwrap_or_default().to_string();
            return Err(WireError::Call { reason: field("reason"), message: field("message") });
        }
        serde_json::from_value(reply.get("result").cloned().unwrap_or(Value::Null)).map_err(|err| WireError::Decode(err.to_string()))
    }

    /// Opens the event stream for the client's scopes, resuming after `since` when given.
    pub fn events(&self, since: Option<&str>) -> Result<Events, WireError> {
        let mut path = format!("/v1/events?client={}&scopes={}", encode(&self.client_id), encode(&self.scopes));
        if let Some(cursor) = since {
            path.push_str("&since=");
            path.push_str(&encode(cursor));
        }
        let body = ok(self.request("GET", &path, None, STREAM_TIMEOUT)?)?;
        Ok(Events { reader: BufReader::new(body), parser: SseParser::default() })
    }

    fn request(&self, method: &str, path: &str, body: Option<&[u8]>, timeout: Duration) -> Result<(u16, Body), WireError> {
        let mut stream = UnixStream::connect(&self.socket)?;
        if let Some(conn) = &self.conn
            && let (Ok(mut held), Ok(handle)) = (conn.lock(), stream.try_clone())
        {
            *held = Some(handle);
        }
        stream.set_read_timeout(Some(timeout))?;
        stream.set_write_timeout(Some(CALL_TIMEOUT))?;
        let mut head = format!(
            "{method} {path} HTTP/1.1\r\nHost: anvil\r\nX-Anvil-Client: {}\r\nConnection: close\r\nAccept: */*\r\n",
            self.client_id
        );
        if let Some(body) = body {
            head.push_str(&format!("Content-Type: application/json\r\nContent-Length: {}\r\n", body.len()));
        }
        head.push_str("\r\n");
        stream.write_all(head.as_bytes())?;
        if let Some(body) = body {
            stream.write_all(body)?;
        }
        let mut reader = BufReader::new(stream);
        let (status, framing) = read_head(&mut reader)?;
        Ok((status, Body { reader, framing }))
    }
}

fn ok((status, body): (u16, Body)) -> Result<Body, WireError> {
    if (200..300).contains(&status) {
        return Ok(body);
    }
    let text = read_all(body).map(|raw| String::from_utf8_lossy(&raw).into_owned()).unwrap_or_default();
    Err(WireError::Status(status, text))
}

/// Percent-encodes a query value; cursors are opaque, so nothing about them is assumed.
fn encode(value: &str) -> String {
    let mut out = String::new();
    for byte in value.bytes() {
        if byte.is_ascii_alphanumeric() || b"-._~".contains(&byte) {
            out.push(byte as char);
        } else {
            out.push_str(&format!("%{byte:02X}"));
        }
    }
    out
}

#[derive(Clone, Copy, Debug)]
enum Framing {
    Length(u64),
    Chunked { left: u64, done: bool },
    UntilClose,
}

fn read_head(reader: &mut impl BufRead) -> io::Result<(u16, Framing)> {
    let mut line = String::new();
    reader.read_line(&mut line)?;
    let status = line
        .split_whitespace()
        .nth(1)
        .and_then(|code| code.parse().ok())
        .ok_or_else(|| io::Error::new(io::ErrorKind::InvalidData, format!("bad status line {line:?}")))?;
    let mut framing = Framing::UntilClose;
    loop {
        line.clear();
        if reader.read_line(&mut line)? == 0 {
            return Err(io::ErrorKind::UnexpectedEof.into());
        }
        let header = line.trim_end();
        if header.is_empty() {
            return Ok((status, framing));
        }
        let Some((name, value)) = header.split_once(':') else { continue };
        let (name, value) = (name.trim().to_ascii_lowercase(), value.trim());
        if name == "transfer-encoding" && value.to_ascii_lowercase().contains("chunked") {
            framing = Framing::Chunked { left: 0, done: false };
        } else if name == "content-length" && !matches!(framing, Framing::Chunked { .. }) {
            framing = Framing::Length(value.parse().map_err(|_| io::Error::new(io::ErrorKind::InvalidData, "bad content-length"))?);
        }
    }
}

/// A response body, de-chunked.
pub struct Body {
    reader: BufReader<UnixStream>,
    framing: Framing,
}

impl Read for Body {
    fn read(&mut self, buf: &mut [u8]) -> io::Result<usize> {
        match &mut self.framing {
            Framing::UntilClose => self.reader.read(buf),
            Framing::Length(left) => {
                if *left == 0 {
                    return Ok(0);
                }
                let want = buf.len().min(*left as usize);
                let got = self.reader.read(&mut buf[..want])?;
                *left -= got as u64;
                Ok(got)
            }
            Framing::Chunked { left, done } => {
                if *done {
                    return Ok(0);
                }
                if *left == 0 {
                    let mut size = String::new();
                    self.reader.read_line(&mut size)?;
                    if size.trim().is_empty() {
                        // The CRLF that ends the previous chunk.
                        size.clear();
                        self.reader.read_line(&mut size)?;
                    }
                    let hex = size.trim().split(';').next().unwrap_or_default();
                    let parsed = u64::from_str_radix(hex, 16)
                        .map_err(|_| io::Error::new(io::ErrorKind::InvalidData, format!("bad chunk size {size:?}")))?;
                    if parsed == 0 {
                        *done = true;
                        return Ok(0);
                    }
                    *left = parsed;
                }
                let want = buf.len().min(*left as usize);
                let got = self.reader.read(&mut buf[..want])?;
                if got == 0 {
                    return Err(io::ErrorKind::UnexpectedEof.into());
                }
                *left -= got as u64;
                Ok(got)
            }
        }
    }
}

fn read_all(mut body: Body) -> io::Result<Vec<u8>> {
    let mut out = Vec::new();
    body.read_to_end(&mut out)?;
    Ok(out)
}

/// An SSE frame: `id`, `event` and the joined `data` lines.
#[derive(Clone, Debug, Default, PartialEq)]
pub struct Frame {
    pub id: String,
    pub event: String,
    pub data: String,
}

/// Turns `text/event-stream` lines into frames; a blank line ends a frame.
#[derive(Debug, Default)]
pub struct SseParser {
    frame: Frame,
    has_data: bool,
}

impl SseParser {
    pub fn line(&mut self, line: &str) -> Option<Frame> {
        let line = line.strip_suffix('\n').unwrap_or(line);
        let line = line.strip_suffix('\r').unwrap_or(line);
        if line.is_empty() {
            if !self.has_data {
                self.frame = Frame::default();
                return None;
            }
            self.has_data = false;
            return Some(std::mem::take(&mut self.frame));
        }
        if line.starts_with(':') {
            return None;
        }
        let (field, value) = line.split_once(':').unwrap_or((line, ""));
        let value = value.strip_prefix(' ').unwrap_or(value);
        match field {
            "id" => self.frame.id = value.to_string(),
            "event" => self.frame.event = value.to_string(),
            "data" => {
                if self.has_data {
                    self.frame.data.push('\n');
                }
                self.frame.data.push_str(value);
                self.has_data = true;
            }
            _ => {}
        }
        None
    }
}

/// An open event stream, yielding decoded envelopes.
pub struct Events {
    reader: BufReader<Body>,
    parser: SseParser,
}

impl Iterator for Events {
    type Item = Result<Event, WireError>;

    fn next(&mut self) -> Option<Self::Item> {
        let mut line = String::new();
        loop {
            line.clear();
            match self.reader.read_line(&mut line) {
                Ok(0) => return None,
                Ok(_) => {}
                Err(err) => return Some(Err(err.into())),
            }
            if let Some(frame) = self.parser.line(&line) {
                let mut event: Event = match serde_json::from_str(&frame.data) {
                    Ok(event) => event,
                    Err(err) => return Some(Err(WireError::Decode(err.to_string()))),
                };
                if event.seq.is_empty() {
                    event.seq = frame.id;
                }
                if event.kind.is_empty() {
                    event.kind = frame.event;
                }
                return Some(Ok(event));
            }
        }
    }
}

/// What [`follow`] reports about one endpoint.
#[derive(Clone, Debug, PartialEq)]
pub enum StreamMsg {
    /// `GET /v1/info` answered with a protocol this client speaks.
    Connected(Info),
    /// A snapshot, which replaces everything the stream said before.
    Snapshot(Snapshot),
    /// The server kept the cursor: state already held stays valid.
    Resumed,
    Event(Event),
    /// The stream ended or couldn't open; [`follow`] retries.
    Lost(String),
    /// The server speaks a protocol this client doesn't (v1 design §14).
    Refused(String),
}

/// Keeps `client`'s event stream open until `stop` is set, passing every message to `sink`.
/// After a drop it reconnects with backoff from 250ms to 5s, resuming from the last cursor.
pub fn follow(client: &Client, stop: &AtomicBool, sink: &mut dyn FnMut(StreamMsg)) {
    follow_from(client, stop, None, sink);
}

/// [`follow`], starting after `since` (a cursor such as `message.list`'s `seq`) when given.
pub fn follow_from(client: &Client, stop: &AtomicBool, since: Option<String>, sink: &mut dyn FnMut(StreamMsg)) {
    let mut cursor = since;
    let mut wait = FIRST_RETRY;
    while !stop.load(Ordering::Relaxed) {
        match client.info() {
            Ok(info) if info.protocol != PROTOCOL => {
                sink(StreamMsg::Refused(format!("speaks protocol {}, this GUI speaks {PROTOCOL}; update one of them", info.protocol)));
                pause(stop, MAX_RETRY);
                continue;
            }
            Ok(info) => sink(StreamMsg::Connected(info)),
            Err(err) => {
                sink(StreamMsg::Lost(err.to_string()));
                pause(stop, wait);
                wait = (wait * 2).min(MAX_RETRY);
                continue;
            }
        }
        let lost = match client.events(cursor.as_deref()) {
            Ok(events) => {
                let mut lost = "the stream ended".to_string();
                for event in events {
                    if stop.load(Ordering::Relaxed) {
                        return;
                    }
                    let event = match event {
                        Ok(event) => event,
                        Err(err) => {
                            lost = err.to_string();
                            break;
                        }
                    };
                    wait = FIRST_RETRY;
                    if !event.seq.is_empty() {
                        cursor = Some(event.seq.clone());
                    }
                    match event.kind.as_str() {
                        "snapshot" => match serde_json::from_value(event.data) {
                            Ok(snapshot) => sink(StreamMsg::Snapshot(snapshot)),
                            Err(err) => {
                                lost = format!("bad snapshot: {err}");
                                cursor = None;
                                break;
                            }
                        },
                        "resumed" => sink(StreamMsg::Resumed),
                        "resync" | "head" => {}
                        _ => sink(StreamMsg::Event(event)),
                    }
                }
                lost
            }
            Err(err) => err.to_string(),
        };
        if stop.load(Ordering::Relaxed) {
            return;
        }
        sink(StreamMsg::Lost(lost));
        pause(stop, wait);
        wait = (wait * 2).min(MAX_RETRY);
    }
}

fn pause(stop: &AtomicBool, wait: Duration) {
    let step = Duration::from_millis(50);
    let mut waited = Duration::ZERO;
    while waited < wait && !stop.load(Ordering::Relaxed) {
        std::thread::sleep(step);
        waited += step;
    }
}

#[cfg(test)]
pub(crate) mod fake {
    use std::io::{BufRead, BufReader, Read, Write};
    use std::os::unix::net::UnixListener;
    use std::path::PathBuf;
    use std::sync::mpsc;

    fn chunked(body: &str) -> String {
        // Two chunks, to cover a frame split across chunk boundaries.
        let (a, b) = body.split_at(body.len() / 2);
        format!("{:x}\r\n{a}\r\n{:x}\r\n{b}\r\n0\r\n\r\n", a.len(), b.len())
    }

    /// Serves one scripted response per connection and reports each request line.
    pub fn fake_server(responses: Vec<String>) -> (tempfile::TempDir, PathBuf, mpsc::Receiver<String>) {
        let dir = tempfile::tempdir().unwrap();
        let socket = dir.path().join("anvil.sock");
        let listener = UnixListener::bind(&socket).unwrap();
        let (tx, rx) = mpsc::channel();
        std::thread::spawn(move || {
            for response in responses {
                let Ok((stream, _)) = listener.accept() else { return };
                let mut reader = BufReader::new(stream.try_clone().unwrap());
                let mut first = String::new();
                reader.read_line(&mut first).unwrap();
                let mut line = String::new();
                let mut length = 0;
                while reader.read_line(&mut line).unwrap() > 2 {
                    if let Some(value) = line.to_ascii_lowercase().strip_prefix("content-length:") {
                        length = value.trim().parse().unwrap_or(0);
                    }
                    line.clear();
                }
                let mut body = vec![0; length];
                reader.read_exact(&mut body).unwrap();
                tx.send(first.trim().to_string()).unwrap();
                (&stream).write_all(response.as_bytes()).unwrap();
            }
        });
        (dir, socket, rx)
    }

    pub fn info_response() -> String {
        let body = r#"{"protocol":1,"build_id":"b","version":"v","pid":7,"epoch":"e1","head":"e1.0","instance":{"working_dir":"/w","chief_session_ids":["c1"]}}"#;
        format!("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: {}\r\n\r\n{body}", body.len())
    }

    pub fn events_response(body: &str) -> String {
        format!("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n{}", chunked(body))
    }
}

#[cfg(test)]
mod tests {
    use super::fake::*;
    use super::*;
    use std::sync::Arc;
    use std::sync::mpsc;

    #[test]
    fn sse_frames_join_data_lines_and_skip_comments() {
        let mut parser = SseParser::default();
        let mut frames = Vec::new();
        for line in [": hello\n", "id: 1.4\n", "event: head\n", "data: {\"a\":\n", "data: 1}\n", "\n", "\n", "data: x\r\n", "\r\n"] {
            frames.extend(parser.line(line));
        }
        assert_eq!(
            frames,
            vec![
                Frame { id: "1.4".into(), event: "head".into(), data: "{\"a\":\n1}".into() },
                Frame { id: String::new(), event: String::new(), data: "x".into() },
            ]
        );
    }

    #[test]
    fn query_values_are_percent_encoded() {
        assert_eq!(encode("e1.42"), "e1.42");
        assert_eq!(encode("a b&c=d"), "a%20b%26c%3Dd");
    }

    fn sse(event: &str, seq: &str, data: &str) -> String {
        let envelope = format!(r#"{{"seq":"{seq}","type":"{event}","class":"ordered","scope":"global","data":{data}}}"#);
        format!("id: {seq}\nevent: {event}\ndata: {envelope}\n\n")
    }

    #[test]
    fn calls_return_results_and_reasons() {
        let ok = r#"{"result":{"id":"c1","title":"Chief"},"seq":"e1.3"}"#;
        let refused = r#"{"error":{"reason":"not_found","message":"no such session"},"seq":"e1.3"}"#;
        let (_dir, socket, requests) = fake_server(vec![
            format!("HTTP/1.1 200 OK\r\nContent-Length: {}\r\n\r\n{ok}", ok.len()),
            format!("HTTP/1.1 404 Not Found\r\nContent-Length: {}\r\n\r\n{refused}", refused.len()),
        ]);
        let client = Client::new(&socket, "gui-test");
        let session: Value = client.call("session.get", &serde_json::json!({"id": "c1"})).unwrap();
        assert_eq!(session["title"], "Chief");
        assert_eq!(requests.recv().unwrap(), "POST /v1/call/session.get HTTP/1.1");
        match client.call::<Value>("session.get", &serde_json::json!({"id": "x"})) {
            Err(WireError::Call { reason, .. }) => assert_eq!(reason, "not_found"),
            other => panic!("got {other:?}"),
        }
    }

    #[test]
    fn follow_takes_a_snapshot_then_resumes_from_its_cursor() {
        let first = [
            sse("snapshot", "e1.5", r#"{"seq":"e1.5","scopes":{"global":{"leads":[{"session_id":"l1","handle":"one"}]}}}"#),
            sse("lead.changed", "e1.6", r#"{"session_id":"l1","handle":"one","display_state":"working"}"#),
        ]
        .concat();
        let second =
            [sse("resumed", "e1.6", "null"), sse("head", "e1.6", "null"), sse("lead_question.changed", "e1.7", r#"{"question_id":3}"#)]
                .concat();
        let (_dir, socket, requests) =
            fake_server(vec![info_response(), events_response(&first), info_response(), events_response(&second)]);

        let stop = Arc::new(AtomicBool::new(false));
        let (tx, rx) = mpsc::channel();
        let follower = {
            let stop = stop.clone();
            std::thread::spawn(move || follow(&Client::new(&socket, "gui-test"), &stop, &mut |msg| tx.send(msg).unwrap()))
        };
        let mut got = Vec::new();
        while got.len() < 7 {
            got.push(rx.recv_timeout(Duration::from_secs(5)).expect("follow stalled"));
        }
        stop.store(true, Ordering::Relaxed);
        follower.join().unwrap();

        assert!(matches!(&got[0], StreamMsg::Connected(info) if info.instance.chief_session_ids == ["c1"]));
        assert!(matches!(&got[1], StreamMsg::Snapshot(snap) if snap.scopes["global"].leads[0].handle == "one"));
        assert!(matches!(&got[2], StreamMsg::Event(e) if e.kind == "lead.changed" && e.seq == "e1.6"));
        assert_eq!(got[3], StreamMsg::Lost("the stream ended".into()));
        assert!(matches!(&got[4], StreamMsg::Connected(_)));
        assert_eq!(got[5], StreamMsg::Resumed);
        assert!(matches!(&got[6], StreamMsg::Event(e) if e.kind == "lead_question.changed"));

        let lines: Vec<String> = requests.try_iter().collect();
        assert_eq!(lines[1], "GET /v1/events?client=gui-test&scopes=global HTTP/1.1");
        assert_eq!(lines[3], "GET /v1/events?client=gui-test&scopes=global&since=e1.6 HTTP/1.1");
    }

    #[test]
    fn follow_refuses_another_protocol() {
        let body = r#"{"protocol":2}"#;
        let (_dir, socket, _requests) = fake_server(vec![format!("HTTP/1.1 200 OK\r\nContent-Length: {}\r\n\r\n{body}", body.len())]);
        let stop = AtomicBool::new(false);
        let mut got = None;
        follow(&Client::new(&socket, "gui-test"), &stop, &mut |msg| {
            got = Some(msg);
            stop.store(true, Ordering::Relaxed);
        });
        assert!(matches!(got, Some(StreamMsg::Refused(why)) if why.contains("protocol 2")));
    }
}
