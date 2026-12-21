//! Links in rendered Markdown: web links open in the browser, a known lead's handle (`@handle`,
//! or the handle as inline code) opens that lead's sheet, closed leads included, and an absolute
//! or `~/` path to something that exists opens in its default app (Brodie's Markdown editor for
//! `.md`), since the GUI isn't a document reader. Unknown handles and missing paths stay text.

use std::collections::BTreeMap;
use std::hash::{Hash, Hasher};
use std::ops::Range;
use std::path::{Component, Path, PathBuf};
use std::rc::Rc;

use rune::Tx;
use rune_kit::TextLink;

use crate::app::State;
use crate::model::Target;

pub const LEAD: &str = "lead:";
/// A path link's destination: the expanded absolute path after it, not percent-encoded.
pub const FILE: &str = "file://";

/// Extensions a link opens in their default app: documents, data, images, mockups and source
/// files, whose apps show them rather than run, install or import them. Anything else is shown
/// in Finder, since what "open" does there depends on whatever app claims the type.
#[rustfmt::skip]
const OPENS: &[&str] = &[
    "md", "markdown", "mdx", "txt", "text", "rst", "adoc", "org", "pdf", "rtf",
    "json", "jsonl", "yaml", "yml", "toml", "csv", "tsv", "log", "xml", "diff", "patch", "mmd", "mermaid",
    "docx", "xlsx", "pptx", "pages", "numbers", "ipynb",
    "png", "jpg", "jpeg", "gif", "webp", "heic", "svg", "html", "htm",
    "go", "rs", "tsx", "js", "css", "sql", "proto", "swift", "c", "h", "cc", "cpp", "java", "kt",
];

/// Folder extensions macOS treats as one item (apps, installers, plug-ins), revealed rather
/// than opened; a folder with `Contents/` counts too.
#[rustfmt::skip]
const PACKAGES: &[&str] = &[
    "app", "pkg", "mpkg", "bundle", "framework", "plugin", "kext", "appex", "xpc", "saver", "qlgenerator", "mdimporter",
    "prefpane", "wdgt", "osax", "scptd", "workflow", "action", "photoslibrary", "sparsebundle", "xcodeproj", "xcworkspace",
    "playground", "xcarchive",
];

/// Places a path link never goes: system folders, whose paths in prose are commands and
/// devices rather than documents, and network mounts, whose stat can hang the window.
const SKIPPED: &[&str] = &["/usr/", "/bin/", "/sbin/", "/dev/", "/etc/", "/system/", "/private/etc/", "/volumes/", "/net/", "/network/"];

/// Under home, cloud folders (File Provider and iCloud Drive), whose not-yet-downloaded files
/// can stall a stat on the provider.
const SKIPPED_HOME: &[&str] = &["Library/CloudStorage/", "Library/Mobile Documents/"];

/// How many following words a path may take in across single spaces (`Application Support`).
const SPACED_WORDS: usize = 4;

#[derive(Clone, Debug, Default, PartialEq)]
pub struct Handles {
    pub by_handle: BTreeMap<String, String>,
    pub version: u64,
}

impl Handles {
    pub fn new(pairs: impl IntoIterator<Item = (String, String)>) -> Handles {
        let mut by_handle = BTreeMap::new();
        for (handle, id) in pairs {
            let handle = handle.trim_start_matches('@').to_string();
            if !handle.is_empty() {
                by_handle.entry(handle).or_insert(id);
            }
        }
        let mut hasher = std::collections::hash_map::DefaultHasher::new();
        by_handle.hash(&mut hasher);
        Handles { by_handle, version: hasher.finish() }
    }

    fn target(&self, handle: &str) -> Option<String> {
        self.by_handle.get(handle).map(|id| format!("{LEAD}{id}"))
    }
}

fn handle_char(c: char) -> bool {
    c.is_ascii_alphanumeric() || c == '-' || c == '_' || c == '.'
}

pub fn mentions(run: &str, handles: &Handles) -> Vec<TextLink> {
    let mut out = Vec::new();
    for (at, _) in run.match_indices('@') {
        if run[..at].chars().next_back().is_some_and(handle_char) {
            continue;
        }
        let rest = &run[at + 1..];
        let end = rest.find(|c: char| !handle_char(c)).unwrap_or(rest.len());
        let handle = rest[..end].trim_end_matches(['.', '-']);
        if let Some(target) = handles.target(handle) {
            out.push(TextLink::new(at..at + 1 + handle.len(), target));
        }
    }
    out
}

pub fn code(code: &str, handles: &Handles) -> Option<String> {
    handles.target(code.trim().trim_start_matches('@'))
}

/// `source` with each `~/` that starts a word escaped as `\~/`, outside code fences and inline
/// code: the Markdown parser strikes text through between two single `~`, which would eat the
/// tilde of `(~/a.md) and (~/b.md)` before `paths` sees it.
pub fn escape_home_tildes(source: &str) -> String {
    let mut out = String::with_capacity(source.len());
    let mut fence: Option<&str> = None;
    for line in source.split_inclusive('\n') {
        let opener = line.trim_start();
        let marker = ["```", "~~~"].into_iter().find(|m| opener.starts_with(m));
        match (fence, marker) {
            (None, Some(m)) => fence = Some(m),
            (Some(open), Some(m)) if open == m => fence = None,
            _ => {}
        }
        if fence.is_some() || marker.is_some() {
            out.push_str(line);
            continue;
        }
        let mut code: Option<usize> = None;
        let mut prev: Option<char> = None;
        let mut chars = line.char_indices().peekable();
        while let Some((at, c)) = chars.next() {
            if c == '`' {
                let mut run = 1;
                while chars.peek().is_some_and(|&(_, n)| n == '`') {
                    chars.next();
                    run += 1;
                }
                let closes_later = || {
                    let fence = "`".repeat(run);
                    line[at + run..].match_indices(&fence).any(|(i, _)| {
                        let after = at + run + i + run;
                        !line[after..].starts_with('`') && !line[..at + run + i].ends_with('`')
                    })
                };
                code = match code {
                    None if closes_later() => Some(run),
                    Some(open) if open == run => None,
                    other => other,
                };
                out.push_str(&"`".repeat(run));
                prev = Some('`');
                continue;
            }
            let starts_word = prev.is_none_or(|p| !(p.is_alphanumeric() || p == '\\' || p == '~'));
            if c == '~' && code.is_none() && starts_word && line[at..].starts_with("~/") {
                out.push('\\');
            }
            out.push(c);
            prev = Some(c);
        }
    }
    out
}

/// The home folder `~/` stands for: `HOME`, which launchd sets for the installed app too.
pub fn home() -> PathBuf {
    std::env::var_os("HOME").map(PathBuf::from).unwrap_or_default()
}

/// The absolute path `path` names (absolute or `~/`), when a link may go there: not a system
/// folder or network mount, and not a bare top-level folder like `/tmp` or `~/` itself.
fn expand(path: &str, home: &Path) -> Option<PathBuf> {
    let written_home = path.starts_with("~/");
    let path = match path.strip_prefix("~/") {
        Some(_) if home.as_os_str().is_empty() => return None,
        Some(rest) => home.join(rest),
        None if path.starts_with('/') => PathBuf::from(path),
        None => return None,
    };
    let path = lexical(&path);
    let shown = path.to_string_lossy().to_lowercase();
    let cloud = SKIPPED_HOME.iter().any(|dir| shown.starts_with(&home.join(dir).to_string_lossy().to_lowercase()));
    let normal = |p: &Path| p.components().filter(|c| matches!(c, Component::Normal(_))).count();
    let deep_enough = if written_home { normal(&path) > normal(home) } else { normal(&path) >= 2 };
    let skipped = cloud || SKIPPED.iter().any(|skip| shown.starts_with(skip));
    (deep_enough && !skipped).then_some(path)
}

/// `path` with `.` and `..` resolved by name alone, so a skipped folder can't be reached
/// through `..` without the filesystem being asked.
fn lexical(path: &Path) -> PathBuf {
    let mut out = PathBuf::new();
    for part in path.components() {
        match part {
            Component::CurDir => {}
            Component::ParentDir => {
                out.pop();
            }
            other => out.push(other),
        }
    }
    out
}

/// The file `written` (absolute or `~/`) names, if it exists: the path itself, or the path
/// before a `:line`, `:line:col` or `:from-to` suffix.
pub fn existing(written: &str, home: &Path) -> Option<PathBuf> {
    if let Some(path) = expand(written, home).filter(|p| p.exists()) {
        return Some(path);
    }
    let (before, suffix) = written.rsplit_once(':')?;
    let (before, suffix) = match before.rsplit_once(':') {
        Some((path, line)) if line.bytes().all(|b| b.is_ascii_digit()) && !line.is_empty() => (path, suffix),
        _ => (before, suffix),
    };
    let numbers = suffix.split('-').all(|n| !n.is_empty() && n.bytes().all(|b| b.is_ascii_digit()));
    if !numbers {
        return None;
    }
    expand(before, home).filter(|p| p.exists())
}

fn path_target(path: &Path) -> String {
    format!("{FILE}{}", path.display())
}

fn breaks_path(c: char) -> bool {
    c.is_whitespace() || "\"'`<>()[]{}|,".contains(c)
}

fn opens_path(run: &str, at: usize) -> bool {
    let rest = &run[at..];
    let starts = if rest.starts_with("~/") {
        true
    } else {
        rest.starts_with('/') && rest[1..].chars().next().is_some_and(|c| c != '/' && !breaks_path(c))
    };
    starts && run[..at].chars().next_back().is_none_or(|c| c.is_whitespace() || "([{<\"'*_".contains(c))
}

/// Absolute and `~/` paths in plain text that name something that exists, each linked to
/// `FILE` and its expanded path, as `find_paths` finds them.
pub fn paths(run: &str, home: &Path) -> Vec<TextLink> {
    find_paths(run, home).into_iter().map(|(range, path)| TextLink::new(range, path_target(&path))).collect()
}

/// Where absolute and `~/` paths to something that exists sit in `run`, and what each names.
/// A path may run on across single spaces when the longer one exists, and a `:line` suffix
/// stays in its range.
pub fn find_paths(run: &str, home: &Path) -> Vec<(Range<usize>, PathBuf)> {
    let mut out = Vec::new();
    let mut from = 0;
    while let Some(at) = run[from..].find(['/', '~']).map(|i| from + i) {
        from = at + 1;
        if !opens_path(run, at) {
            continue;
        }
        let word_end = |start: usize| run[start..].find(breaks_path).map_or(run.len(), |i| start + i);
        let mut ends = vec![word_end(at)];
        while ends.len() <= SPACED_WORDS {
            let end = *ends.last().unwrap_or(&at);
            let next = &run[end..];
            if !next.starts_with(' ') || next[1..].chars().next().is_none_or(breaks_path) {
                break;
            }
            ends.push(word_end(end + 1));
        }
        let hit = ends.iter().rev().find_map(|&end| {
            let written = run[at..end].trim_end_matches(['.', ':', ';', '!', '?', '*', '_']);
            existing(written, home).map(|path| (at + written.len(), path))
        });
        if let Some((end, path)) = hit {
            out.push((at..end, path));
            from = end;
        }
    }
    out
}

/// Inline code that is a whole path to something that exists, as `paths` links it.
pub fn code_path(code: &str, home: &Path) -> Option<String> {
    let code = code.trim();
    if !(code.starts_with('/') || code.starts_with("~/")) {
        return None;
    }
    existing(code, home).map(|path| path_target(&path))
}

#[derive(Clone, Copy, Debug, PartialEq)]
pub enum Opening {
    Open,
    /// Shown in Finder, not opened: a program, script, installer or app bundle.
    Reveal,
}

/// How a link opens `path` (already resolved past symlinks): a folder without an extension
/// (not a bundle) or a file whose extension is in `OPENS` opens; anything else is shown in
/// Finder.
pub fn how_to_open(path: &Path) -> Opening {
    let ext = path.extension().map(|e| e.to_string_lossy().to_ascii_lowercase());
    if path.is_dir() {
        let package = ext.as_deref().is_some_and(|e| PACKAGES.contains(&e)) || path.join("Contents").is_dir();
        return if package { Opening::Reveal } else { Opening::Open };
    }
    match path.extension() {
        Some(ext) if path.is_file() && OPENS.contains(&ext.to_string_lossy().to_ascii_lowercase().as_str()) => Opening::Open,
        _ => Opening::Reveal,
    }
}

#[derive(Clone, Debug, PartialEq)]
pub enum Destination {
    Web(String),
    Lead(String),
    File(PathBuf),
    Refused,
}

pub fn follow(url: &str, home: &Path) -> Destination {
    if let Some(id) = url.strip_prefix(LEAD) {
        return Destination::Lead(id.to_string());
    }
    let lower = url.to_ascii_lowercase();
    if lower.starts_with("https://") || lower.starts_with("http://") {
        return Destination::Web(url.to_string());
    }
    let written = match url.strip_prefix(FILE) {
        Some(rest) => percent_decoded(rest),
        None => url.to_string(),
    };
    match existing(&written, home) {
        Some(path) => Destination::File(path),
        None => Destination::Refused,
    }
}

/// `%XX` escapes decoded, as a written `file://` link may carry them; anything malformed is
/// kept as written.
fn percent_decoded(text: &str) -> String {
    let bytes = text.as_bytes();
    let mut out = Vec::with_capacity(bytes.len());
    let mut at = 0;
    while at < bytes.len() {
        let hex = bytes.get(at + 1..at + 3).and_then(|h| std::str::from_utf8(h).ok()).and_then(|h| u8::from_str_radix(h, 16).ok());
        match (bytes[at], hex) {
            (b'%', Some(byte)) => {
                out.push(byte);
                at += 3;
            }
            (byte, _) => {
                out.push(byte);
                at += 1;
            }
        }
    }
    String::from_utf8(out).unwrap_or_else(|_| text.to_string())
}

pub fn file_name(path: &Path) -> String {
    path.file_name().map_or_else(|| path.display().to_string(), |n| n.to_string_lossy().into_owned())
}

pub type Shared = Rc<Handles>;

impl State {
    pub fn handles(&self) -> Shared {
        self.handles.clone()
    }

    pub fn index_handles(&mut self) {
        let open = self.model.leads().map(|l| (l.handle.clone(), l.session_id.clone()));
        let closed = self.home.leads.iter().chain(&self.home.known).map(|l| (l.handle.clone(), l.session_id.clone()));
        let fresh = Handles::new(open.chain(closed).collect::<Vec<_>>());
        if fresh != *self.handles {
            self.handles = Rc::new(fresh);
        }
    }

    pub fn follow_link(&mut self, url: &str, tx: &mut Tx) {
        match follow(url, &home()) {
            Destination::Web(url) => {
                let opened = tx.open_url_then(&url, |s: &mut State, result, tx: &mut Tx| {
                    if let Err(why) = result {
                        s.actions.say(format!("Couldn't open the link: {why}"), tx.clock());
                    }
                });
                if let Err(why) = opened {
                    self.actions.say(format!("Couldn't open {url}: {why}"), tx.clock());
                }
            }
            Destination::Lead(id) => self.open_lead(&id),
            Destination::File(path) => self.open_file(&path, tx.clock()),
            Destination::Refused if url.starts_with(FILE) => {
                self.actions.say(format!("{} isn't there any more", file_name(Path::new(&url[FILE.len()..]))), self.clock)
            }
            Destination::Refused => self.actions.say(format!("Can't open {url}"), self.clock),
        }
    }

    /// Opens `path` in its default app, or shows it in Finder when opening would run it.
    /// A symlink is judged and opened by what it points at, so `notes.md` can't stand in for an
    /// app.
    pub fn open_file(&mut self, path: &Path, clock: f64) {
        let name = file_name(path);
        let Ok(real) = std::fs::canonicalize(path) else {
            self.actions.say(format!("{name} isn't there any more"), clock);
            return;
        };
        let how = how_to_open(&real);
        if !self.actions.open_file(&real, how == Opening::Reveal) {
            self.actions.say(format!("Couldn't open {name}"), clock);
        } else if how == Opening::Reveal {
            self.actions.say(format!("Showing {name} in Finder rather than opening it"), clock);
        }
    }

    pub fn open_lead(&mut self, id: &str) {
        let row = self
            .groups()
            .into_iter()
            .flat_map(|g| g.items)
            .map(|item| item.target)
            .filter(|t| !matches!(t, Target::Handled(_)))
            .find(|t| self.lead_of(t).is_some_and(|l| l.session_id == id));
        let target = match row {
            Some(target) => target,
            None if self.home.lead(id).is_some() => Target::Closed(id.to_string()),
            None => {
                self.actions.say("That lead isn't open here", self.clock);
                return;
            }
        };
        self.open_row(target);
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn handles() -> Handles {
        Handles::new([("gui-v1-single-chief".to_string(), "s1".to_string()), ("@tally-lint".to_string(), "s2".to_string())])
    }

    #[test]
    fn only_known_handles_link() {
        let h = handles();
        let hits = mentions("Ask @gui-v1-single-chief. Then @nobody, or mail a@tally-lint and @tally-lint-", &h);
        assert_eq!(hits, [TextLink::new(4..24, "lead:s1"), TextLink::new(65..76, "lead:s2")]);
        assert!(mentions("@unknown and plain words", &h).is_empty());
        assert_eq!(code("tally-lint", &h).as_deref(), Some("lead:s2"));
        assert_eq!(code("@gui-v1-single-chief", &h).as_deref(), Some("lead:s1"));
        assert_eq!(code("cargo test", &h), None);
    }

    #[test]
    fn links_open_the_web_a_lead_or_a_file_and_nothing_else() {
        let home = tempfile::tempdir().unwrap();
        let doc = home.path().join("plan.md");
        std::fs::write(&doc, "# Plan").unwrap();
        let at = |url: &str| follow(url, home.path());
        assert_eq!(at("https://github.com/x/y/pull/1"), Destination::Web("https://github.com/x/y/pull/1".into()));
        assert_eq!(at("lead:s1"), Destination::Lead("s1".into()));
        let file = format!("{FILE}{}", doc.display());
        assert_eq!(at(&file), Destination::File(doc.clone()));
        assert_eq!(at(&doc.display().to_string()), Destination::File(doc.clone()), "a written link to a path");
        assert_eq!(at("~/plan.md"), Destination::File(doc.clone()));
        let spaced = home.path().join("My Docs/plan.md");
        std::fs::create_dir_all(spaced.parent().unwrap()).unwrap();
        std::fs::write(&spaced, "x").unwrap();
        let encoded = format!("{FILE}{}", spaced.display()).replace(' ', "%20");
        assert_eq!(at(&encoded), Destination::File(spaced), "a written file:// link may be percent-encoded");
        assert_eq!(at(&format!("{FILE}{}/gone.md", home.path().display())), Destination::Refused, "a file that isn't there");
        assert_eq!(at(&format!("{}:12", doc.display())), Destination::File(doc.clone()), "a line suffix");
        assert_eq!(at("/usr/bin/open"), Destination::Refused, "system folders never link");
        for skipped in
            ["/volumes/nas/x.md", "~/Library/CloudStorage/GoogleDrive/x.md", "~/Library/Mobile Documents/com~apple~CloudDocs/x.md"]
        {
            assert_eq!(expand(skipped, home.path()), None, "{skipped}");
        }
        assert_eq!(at("/Users/../usr/bin/open"), Destination::Refused, "nor through ..");
        assert_eq!(at("/tmp"), Destination::Refused, "a bare top-level folder isn't a document");
        assert_eq!(at("~/"), Destination::Refused);
        assert_eq!(at("javascript:alert(1)"), Destination::Refused);
        assert_eq!(at("mailto:a@b.c?body=x"), Destination::Refused, "a lead's text never drafts mail");
    }

    fn home_with(files: &[&str]) -> tempfile::TempDir {
        let home = tempfile::tempdir().unwrap();
        for file in files {
            let path = home.path().join(file);
            std::fs::create_dir_all(path.parent().unwrap()).unwrap();
            std::fs::write(path, "x").unwrap();
        }
        home
    }

    fn link(run: &str, written: &str, target: String) -> TextLink {
        let at = run.find(written).unwrap();
        TextLink::new(at..at + written.len(), target)
    }

    #[test]
    fn absolute_and_home_paths_that_exist_link_to_the_file() {
        let home = home_with(&["days/2026-12-21.md", "plans/design.md", "Application Support/wt/notes.md"]);
        let root = home.path().display().to_string();
        let run = format!(
            "Plan at {root}/days/2026-12-21.md, design (~/plans/design.md). Missing: {root}/gone.md and ~/nope. Route /v1/call/x, url https://a.b/c, a/b/c.md."
        );
        let want = [
            link(&run, &format!("{root}/days/2026-12-21.md"), format!("{FILE}{root}/days/2026-12-21.md")),
            link(&run, "~/plans/design.md", format!("{FILE}{root}/plans/design.md")),
        ];
        assert_eq!(paths(&run, home.path()), want);
    }

    #[test]
    fn a_path_keeps_its_spaces_and_line_suffix_when_the_file_is_there() {
        let home = home_with(&["Application Support/wt/notes.md"]);
        let root = home.path().display().to_string();
        let run = format!("See {root}/Application Support/wt/notes.md:12 now");
        let want =
            link(&run, &format!("{root}/Application Support/wt/notes.md:12"), format!("{FILE}{root}/Application Support/wt/notes.md"));
        assert_eq!(paths(&run, home.path()), [want]);
        let code = format!("{root}/Application Support/wt/notes.md");
        assert_eq!(code_path(&code, home.path()), Some(format!("{FILE}{code}")));
        assert_eq!(code_path("cargo test", home.path()), None);
        assert_eq!(code_path("/v1/call/{method}", home.path()), None);
    }

    #[test]
    fn home_tildes_are_escaped_outside_code() {
        assert_eq!(escape_home_tildes("a (~/x.md) and (~/y.md)"), "a (\\~/x.md) and (\\~/y.md)");
        assert_eq!(escape_home_tildes("`~/x.md` and ~~gone~~ and a~/b"), "`~/x.md` and ~~gone~~ and a~/b");
        assert_eq!(escape_home_tildes("```\n~/x.md\n```\n~/y.md"), "```\n~/x.md\n```\n\\~/y.md");
        assert_eq!(escape_home_tildes("a stray ` then (~/x.md)"), "a stray ` then (\\~/x.md)", "an unclosed backtick is literal");
    }

    #[cfg(unix)]
    #[test]
    fn only_documents_and_folders_open_and_the_rest_is_revealed() {
        use std::os::unix::fs::PermissionsExt;
        let home = home_with(&["run.sh", "notes.md", "tool", "cert.p12", "x.code-workspace"]);
        let tool = home.path().join("tool");
        std::fs::set_permissions(&tool, std::fs::Permissions::from_mode(0o755)).unwrap();
        std::fs::create_dir_all(home.path().join("Thing.app")).unwrap();
        assert_eq!(how_to_open(&home.path().join("notes.md")), Opening::Open);
        assert_eq!(how_to_open(home.path()), Opening::Open, "a folder opens in Finder");
        assert_eq!(how_to_open(&tool), Opening::Reveal);
        let loose = home.path().join("notes.md");
        std::fs::set_permissions(&loose, std::fs::Permissions::from_mode(0o755)).unwrap();
        assert_eq!(how_to_open(&loose), Opening::Open, "a document with the exec bit still opens by its extension");
        assert_eq!(how_to_open(&home.path().join("run.sh")), Opening::Reveal);
        assert_eq!(how_to_open(&home.path().join("Thing.app")), Opening::Reveal);
        std::fs::create_dir_all(home.path().join("me.github.io")).unwrap();
        assert_eq!(how_to_open(&home.path().join("me.github.io")), Opening::Open, "a dotted folder isn't a package");
        std::fs::create_dir_all(home.path().join("Odd.thing/Contents")).unwrap();
        assert_eq!(how_to_open(&home.path().join("Odd.thing")), Opening::Reveal, "a folder with Contents/ is");
        assert_eq!(how_to_open(&home.path().join("cert.p12")), Opening::Reveal, "an unknown type is never opened");
        assert_eq!(how_to_open(&home.path().join("x.code-workspace")), Opening::Reveal);
    }
}

#[cfg(test)]
mod headless {
    use std::sync::mpsc;

    use rune::{App, Env};
    use serde_json::json;

    use crate::app::{State, spec};
    use crate::chat::{ChiefNews, Line, Role};
    use crate::model::{Target, Update};

    fn runtime() -> rune::Runtime<State> {
        let mut rt = crate::app::hooks(App::new(spec())).headless_runtime((1440.0, 900.0), Env::new(true, 2.0));
        rt.window_focus(true);
        rt.frame(0.0);
        rt
    }

    fn say(rt: &mut rune::Runtime<State>, id: &str, role: Role, text: &str) {
        let (tx, inbox) = mpsc::channel();
        rt.state.inbox = Some(inbox);
        let line = Line {
            id: id.into(),
            role,
            parts: vec![(0, text.into())],
            quote: None,
            at: crate::fixture::NOW,
            pending: false,
            finish: "end_turn".into(),
        };
        tx.send(Update::Chief { chief: "chief-topics".into(), news: ChiefNews::Line(line) }).unwrap();
        rt.frame(1.0 / 60.0);
        rt.update(|_: &mut State, tx: &mut rune::Tx| tx.scroll_into_view("chief-end"));
        for _ in 0..30 {
            rt.frame(1.0 / 60.0);
        }
    }

    fn links(rt: &rune::Runtime<State>) -> Vec<String> {
        rt.elements().into_iter().filter(|e| e.role == "link").filter_map(|e| e.key).collect()
    }

    fn click(rt: &mut rune::Runtime<State>, key: &str) {
        let (x, y) = rt.find(key).unwrap_or_else(|| panic!("no link {key}: {:?}", links(rt)));
        rt.pointer_move(x, y);
        rt.frame(1.0 / 60.0);
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(1.0 / 60.0);
    }

    #[test]
    fn web_links_open_in_the_browser_and_known_handles_open_their_lead() {
        let mut rt = runtime();
        say(
            &mut rt,
            "x1",
            Role::Chief,
            "See https://github.com/o/r/pull/9 and [Linear](https://linear.app/t/ENG-1). @tally-lint is done, `gate-owners` runs, @nobody and `cargo test` are text.",
        );
        let found: Vec<String> =
            rt.elements().into_iter().filter(|e| e.role == "link" && e.path.contains("chief-line-x1/")).filter_map(|e| e.key).collect();
        for want in ["https://github.com/o/r/pull/9", "https://linear.app/t/ENG-1", "lead:lead-lint", "lead:lead-gate"] {
            assert!(found.iter().any(|k| k == want), "missing {want}: {found:?}");
        }
        assert_eq!(found.iter().filter(|k| k.starts_with("lead:")).count(), 2, "unknown handles and other code stay text: {found:?}");
        click(&mut rt, "https://github.com/o/r/pull/9");
        assert_eq!(rt.take_url_requests(), ["https://github.com/o/r/pull/9"]);
        click(&mut rt, "lead:lead-lint");
        assert_eq!(rt.state.selected, Some(Target::Lead("lead-lint".into())));
    }

    #[test]
    fn a_path_that_exists_opens_in_its_app_and_a_program_is_shown_in_finder() {
        let dir = tempfile::tempdir().unwrap();
        let (doc, script) = (dir.path().join("plan.md"), dir.path().join("run.sh"));
        std::fs::write(&doc, "# Plan").unwrap();
        std::fs::write(&script, "echo").unwrap();
        let mut rt = runtime();
        let text = format!("Plan at {}, script `{}`, and /nowhere/at/all.md.", doc.display(), script.display());
        say(&mut rt, "x3", Role::Chief, &text);
        let (doc_link, script_link) = (format!("{}{}", super::FILE, doc.display()), format!("{}{}", super::FILE, script.display()));
        let found = links(&rt);
        assert!(found.contains(&doc_link) && found.contains(&script_link), "{found:?}");
        assert!(!found.iter().any(|k| k.contains("nowhere")), "a missing path stays text: {found:?}");
        click(&mut rt, &doc_link);
        click(&mut rt, &script_link);
        let real = |p: &std::path::Path| std::fs::canonicalize(p).unwrap().display().to_string();
        let want = [format!("/usr/bin/open -- {}", real(&doc)), format!("/usr/bin/open -R -- {}", real(&script))];
        assert_eq!(rt.state.actions.launched(), want, "the script is shown in Finder, not run");
        std::fs::remove_file(&doc).unwrap();
        click(&mut rt, &doc_link);
        assert_eq!(rt.state.actions.notice().map(|t| t.text()).as_deref(), Some("plan.md isn't there any more"));
        assert_eq!(rt.state.actions.launched().len(), 2);
    }

    #[test]
    fn home_paths_in_parentheses_link_rather_than_strike_through() {
        let dir = tempfile::tempdir_in(super::home()).unwrap();
        let name = dir.path().file_name().unwrap().to_string_lossy().into_owned();
        for doc in ["a.md", "b.md"] {
            std::fs::write(dir.path().join(doc), "x").unwrap();
        }
        let mut rt = runtime();
        say(&mut rt, "x4", Role::Chief, &format!("Design (~/{name}/a.md) and notes (~/{name}/b.md)."));
        let found = links(&rt);
        for doc in ["a.md", "b.md"] {
            let want = format!("{}{}", super::FILE, dir.path().join(doc).display());
            assert!(found.contains(&want), "missing {want}: {found:?}");
        }
    }

    #[cfg(unix)]
    #[test]
    fn a_symlink_is_judged_by_what_it_points_at() {
        let dir = tempfile::tempdir().unwrap();
        let (script, alias) = (dir.path().join("run.sh"), dir.path().join("notes.md"));
        std::fs::write(&script, "echo").unwrap();
        std::os::unix::fs::symlink(&script, &alias).unwrap();
        let mut rt = runtime();
        rt.state.open_file(&alias, 0.0);
        let real = std::fs::canonicalize(&script).unwrap();
        assert_eq!(rt.state.actions.launched(), [format!("/usr/bin/open -R -- {}", real.display())]);
        assert!(rt.take_url_requests().is_empty(), "files don't go through open_url");
    }

    #[test]
    fn a_closed_lead_from_the_last_month_opens_read_only() {
        let mut rt = runtime();
        let old: crate::api::Lead = serde_json::from_value(json!({"session_id": "lead-v1", "chief_session_id": "chief-topics",
            "handle": "gui-v1-single-chief", "label": "GUI v1", "display_state": "closed", "closed_by": "user", "closed_at": crate::fixture::NOW - 5 * 86_400_000})).unwrap();
        let (tx, inbox) = mpsc::channel();
        rt.state.inbox = Some(inbox);
        tx.send(Update::Known(Ok(vec![old]))).unwrap();
        rt.frame(1.0 / 60.0);
        say(&mut rt, "x2", Role::You, "> Did @gui-v1-single-chief land?\n\nIt did, I think.");
        assert!(!rt.elements().iter().filter_map(|e| e.text.clone()).any(|t| t.starts_with("> ")), "a quote renders, not raw");
        assert!(rt.elements().iter().filter_map(|e| e.text.clone()).any(|t| t.contains("Did @gui-v1-single-chief land?")));
        click(&mut rt, "lead:lead-v1");
        assert_eq!(rt.state.selected, Some(Target::Closed("lead-v1".into())));
    }
}
