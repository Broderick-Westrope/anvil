//! Finds the Anvil endpoints that are alive, as `liveEndpoints` and `hosts.List` do in Anvil's
//! `internal/workspace/apiclient`: a host is alive while some process holds its lock
//! (`run/host-<key>.lock`, or `locks/chief.lock` for the chief host), never because its
//! endpoint file exists. An older `--listen` window's `<pid>.json` counts while its socket
//! accepts a connection.

use std::fs::{self, File, TryLockError};
use std::os::unix::net::UnixStream;
use std::path::{Path, PathBuf};

use crate::api::Endpoint;

const CHIEF_KEY: &str = "chief";

/// Anvil's global data dir: `ANVIL_GLOBAL_DATA`, else `$XDG_DATA_HOME/anvil`, else
/// `~/.local/share/anvil` (`config.GlobalDataDir`).
pub fn data_dir() -> PathBuf {
    if let Some(dir) = std::env::var_os("ANVIL_GLOBAL_DATA").filter(|dir| !dir.is_empty()) {
        return PathBuf::from(dir);
    }
    if let Some(dir) = std::env::var_os("XDG_DATA_HOME").filter(|dir| !dir.is_empty()) {
        return PathBuf::from(dir).join("anvil");
    }
    let home = std::env::var_os("HOME").map(PathBuf::from).unwrap_or_default();
    home.join(".local").join("share").join("anvil")
}

fn lock_path(data_dir: &Path, key: &str) -> PathBuf {
    if key == CHIEF_KEY { data_dir.join("locks").join("chief.lock") } else { data_dir.join("run").join(format!("host-{key}.lock")) }
}

/// Whether another open file holds a lock on `path`. Like Anvil's `hosts.Running`, it takes a
/// shared lock for a moment; unlike it, it never creates the file.
pub fn lock_held(path: &Path) -> bool {
    let Ok(file) = File::open(path) else { return false };
    match file.try_lock_shared() {
        Ok(()) => {
            let _ = file.unlock();
            false
        }
        Err(TryLockError::WouldBlock) => true,
        Err(TryLockError::Error(_)) => false,
    }
}

/// Every live endpoint in `<data_dir>/run`, sorted by working dir then key.
pub fn live_endpoints(data_dir: &Path) -> Vec<Endpoint> {
    let run = data_dir.join("run");
    let Ok(entries) = fs::read_dir(&run) else { return Vec::new() };
    let mut out = Vec::new();
    for entry in entries.flatten() {
        let name = entry.file_name();
        let Some(stem) = name.to_str().and_then(|name| name.strip_suffix(".json")) else { continue };
        let Ok(raw) = fs::read(entry.path()) else { continue };
        let Ok(endpoint) = serde_json::from_slice::<Endpoint>(&raw) else { continue };
        let alive = if endpoint.key.is_empty() {
            UnixStream::connect(&endpoint.socket).is_ok()
        } else {
            endpoint.key == stem && lock_held(&lock_path(data_dir, &endpoint.key))
        };
        if alive {
            out.push(endpoint);
        }
    }
    out.sort_by(|a, b| a.working_dir.cmp(&b.working_dir).then_with(|| a.key.cmp(&b.key)));
    out
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::os::unix::net::UnixListener;

    fn write_endpoint(run: &Path, name: &str, json: &str) {
        fs::write(run.join(format!("{name}.json")), json).unwrap();
    }

    #[test]
    fn only_hosts_holding_their_lock_and_windows_with_a_live_socket_count() {
        let data = tempfile::tempdir().unwrap();
        let run = data.path().join("run");
        fs::create_dir_all(&run).unwrap();
        fs::create_dir_all(data.path().join("locks")).unwrap();

        write_endpoint(&run, "aaa", r#"{"key":"aaa","pid":1,"socket":"/x","working_dir":"/b"}"#);
        let held = File::create(run.join("host-aaa.lock")).unwrap();
        held.lock().unwrap();

        write_endpoint(&run, "chief", r#"{"key":"chief","pid":2,"socket":"/y","working_dir":"/a","chief_session_ids":["c1"]}"#);
        let chief = File::create(data.path().join("locks/chief.lock")).unwrap();
        chief.lock().unwrap();

        write_endpoint(&run, "dead", r#"{"key":"dead","pid":3,"socket":"/z","working_dir":"/c"}"#);
        File::create(run.join("host-dead.lock")).unwrap();
        write_endpoint(&run, "renamed", r#"{"key":"aaa","pid":4,"socket":"/x","working_dir":"/d"}"#);

        let socket = run.join("55.sock");
        let _listener = UnixListener::bind(&socket).unwrap();
        write_endpoint(&run, "55", &format!(r#"{{"pid":55,"socket":"{}","working_dir":"/e"}}"#, socket.display()));
        write_endpoint(&run, "66", r#"{"pid":66,"socket":"/nowhere.sock","working_dir":"/f"}"#);

        let ids: Vec<String> = live_endpoints(data.path()).iter().map(Endpoint::id).collect();
        assert_eq!(ids, ["chief", "aaa", "pid:55"]);

        drop(held);
        let ids: Vec<String> = live_endpoints(data.path()).iter().map(Endpoint::id).collect();
        assert_eq!(ids, ["chief", "pid:55"]);
    }
}
