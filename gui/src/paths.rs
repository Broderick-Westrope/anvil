//! Paths in text an agent wrote: which ones link (absolute and `~/` paths to things that
//! exist, outside system folders and mounts) and how a link opens them, by the TUI's rule for
//! `o` (`openTypes` in `internal/ui/model/file_open.go`).

use std::io::Read;
use std::ops::Range;
use std::path::{Component, Path, PathBuf};

use rune_kit::TextLink;

/// A path link's destination: the expanded absolute path after it, with `%` written `%25` so
/// `path_of` can decode a written `file://` link and a generated one alike.
pub const FILE: &str = "file://";

#[derive(Clone, Copy, Debug, PartialEq)]
enum Sniff {
    Text,
    Png,
    Jpeg,
    Gif,
    Webp,
    Html,
}

#[rustfmt::skip]
const OPEN_TYPES: &[(&str, Sniff)] = &[
    ("txt", Sniff::Text), ("md", Sniff::Text), ("markdown", Sniff::Text), ("log", Sniff::Text),
    ("json", Sniff::Text), ("jsonl", Sniff::Text), ("yaml", Sniff::Text), ("yml", Sniff::Text),
    ("toml", Sniff::Text), ("go", Sniff::Text), ("mod", Sniff::Text), ("sum", Sniff::Text),
    ("rs", Sniff::Text), ("c", Sniff::Text), ("h", Sniff::Text), ("cc", Sniff::Text),
    ("cpp", Sniff::Text), ("hpp", Sniff::Text), ("java", Sniff::Text), ("kt", Sniff::Text),
    ("swift", Sniff::Text), ("ts", Sniff::Text), ("tsx", Sniff::Text), ("css", Sniff::Text),
    ("scss", Sniff::Text), ("sql", Sniff::Text), ("proto", Sniff::Text), ("diff", Sniff::Text),
    ("patch", Sniff::Text), ("tf", Sniff::Text),
    ("png", Sniff::Png), ("jpg", Sniff::Jpeg), ("jpeg", Sniff::Jpeg), ("gif", Sniff::Gif), ("webp", Sniff::Webp),
    ("html", Sniff::Html), ("htm", Sniff::Html),
];

const NEVER_LINKED: &[&str] = &["/usr", "/bin", "/sbin", "/dev", "/etc", "/system", "/private/etc", "/volumes", "/net", "/network"];

const CLOUD_SYNCED_HOME_DIRS: &[&str] = &["Library/CloudStorage", "Library/Mobile Documents"];

const MAX_WORDS_ACROSS_SPACES: usize = 8;

/// What Go's `http.DetectContentType` reads as HTML or XML after leading whitespace, which the
/// TUI's sniff turns away from a text type. All but `<?xml` read as HTML, which `.html` needs.
const NOT_PLAIN_TAGS: &[&str] = &[
    "<!doctype html",
    "<html",
    "<head",
    "<script",
    "<iframe",
    "<h1",
    "<div",
    "<font",
    "<table",
    "<a",
    "<style",
    "<title",
    "<b",
    "<body",
    "<br",
    "<p",
    "<!--",
    "<?xml",
];

/// What it reads as some other type from the first byte: documents, images, audio, fonts and
/// archives.
#[rustfmt::skip]
const NOT_PLAIN_MAGIC: &[&[u8]] = &[
    b"%PDF-", b"%!PS-Adobe-", b"GIF87a", b"GIF89a", b"\x89PNG\r\n\x1a\n", b"\xFF\xD8\xFF", b"BM", b"ID3", b"OggS\x00",
    b"MThd\x00\x00\x00\x06", b"wOFF", b"wOF2", b"OTTO", b"ttcf", b"\x00\x01\x00\x00", b"\x00\x00\x01\x00", b"PK\x03\x04",
    b"\x1f\x8b", b"Rar!", b"7z\xBC\xAF",
];

pub fn home() -> PathBuf {
    std::env::var_os("HOME").map(PathBuf::from).unwrap_or_default()
}

/// Which lines of `source` are code: inside or on a fenced block's fences (closed only by the
/// same character, at least as many), or an indented block after a blank line. A list item's
/// indented continuation stays prose.
pub fn code_lines(source: &str) -> Vec<bool> {
    let mut out = Vec::new();
    let mut fence: Option<(char, usize)> = None;
    let mut indented = false;
    let mut after_blank = true;
    for line in source.lines() {
        let opener = line.trim_start();
        let run = |c: char| opener.chars().take_while(|&x| x == c).count();
        let marker = ['`', '~'].into_iter().map(|c| (c, run(c))).find(|&(_, n)| n >= 3);
        let blank = line.trim().is_empty();
        let code = match (fence, marker) {
            (None, Some(m)) => {
                fence = Some(m);
                true
            }
            (Some((c, n)), Some((mc, mn))) if c == mc && mn >= n && opener[mn..].trim().is_empty() => {
                fence = None;
                true
            }
            (Some(_), _) => true,
            (None, None) => {
                let deep = line.starts_with("    ") || line.starts_with('\t');
                indented = deep && !blank && (indented || after_blank);
                indented
            }
        };
        after_blank = blank;
        out.push(code);
    }
    out
}

fn breaks_path(c: char) -> bool {
    c.is_whitespace() || "\"`<>()[]{}|,".contains(c)
}

fn starts_path(text: &str, at: usize) -> bool {
    let rest = &text[at..];
    let shaped = rest.starts_with("~/") || (rest.starts_with('/') && rest[1..].chars().next().is_some_and(|c| c != '/' && !breaks_path(c)));
    shaped && text[..at].chars().next_back().is_none_or(|c| c.is_whitespace() || "([{<\"'*_".contains(c))
}

/// `source` with each `~/` that starts a path escaped as `\~/`, outside code: the Markdown
/// parser strikes text through between two single `~`, which would eat the tilde of
/// `(~/a.md) and (~/b.md)` before `paths` sees it.
pub fn escape_home_tildes(source: &str) -> String {
    let in_code = code_lines(source);
    let mut out = String::with_capacity(source.len());
    for (at, line) in source.split_inclusive('\n').enumerate() {
        if in_code.get(at).copied().unwrap_or(false) {
            out.push_str(line);
        } else {
            out.push_str(&escape_line(line));
        }
    }
    out
}

fn escape_line(line: &str) -> String {
    let mut out = String::with_capacity(line.len());
    let mut code: Option<usize> = None;
    let mut chars = line.char_indices().peekable();
    while let Some((at, c)) = chars.next() {
        if c == '`' {
            let mut run = 1;
            while chars.peek().is_some_and(|&(_, n)| n == '`') {
                chars.next();
                run += 1;
            }
            code = match code {
                None if closing_run(line, at + run, run).is_some() => Some(run),
                Some(open) if open == run => None,
                other => other,
            };
            out.push_str(&"`".repeat(run));
            continue;
        }
        if c == '~' && code.is_none() && line[at..].starts_with("~/") && starts_path(line, at) {
            out.push('\\');
        }
        out.push(c);
    }
    out
}

/// The end of the first run of exactly `run` backticks after `from` on `line`, which closes an
/// inline code span; without one, the opening run is literal text.
pub(crate) fn closing_run(line: &str, from: usize, run: usize) -> Option<usize> {
    let bytes = line.as_bytes();
    let mut at = from;
    while at < bytes.len() {
        if bytes[at] != b'`' {
            at += 1;
            continue;
        }
        let start = at;
        while at < bytes.len() && bytes[at] == b'`' {
            at += 1;
        }
        if at - start == run {
            return Some(at);
        }
    }
    None
}

fn under(path: &str, dir: &str) -> bool {
    path == dir || path.strip_prefix(dir).is_some_and(|rest| rest.starts_with('/'))
}

/// The absolute path `written` names (absolute or `~/`), kept as written for the filesystem to
/// resolve, when a link may go there. The checks read it with `.` and `..` resolved by name, so
/// `..` can't reach a skipped folder.
fn linkable_path(written: &str, home: &Path) -> Option<PathBuf> {
    let path = match written.strip_prefix("~/") {
        Some(_) if home.as_os_str().is_empty() => return None,
        Some(rest) => home.join(rest),
        None if written.starts_with('/') => PathBuf::from(written),
        None => return None,
    };
    let named = lexical(&path);
    let shown = named.to_string_lossy().to_lowercase();
    let home_shown = home.to_string_lossy().to_lowercase();
    let cloud = CLOUD_SYNCED_HOME_DIRS.iter().any(|dir| under(&shown, &format!("{home_shown}/{}", dir.to_lowercase())));
    let system = NEVER_LINKED.iter().any(|dir| under(&shown, dir));
    let bare = home.starts_with(&named) || named.components().filter(|c| matches!(c, Component::Normal(_))).count() < 2;
    (!cloud && !system && !bare).then_some(path)
}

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

pub fn existing(written: &str, home: &Path) -> Option<PathBuf> {
    if let Some(path) = linkable_path(written, home).filter(|p| p.exists()) {
        return Some(path);
    }
    let (before, suffix) = written.rsplit_once(':')?;
    let digits = |n: &str| !n.is_empty() && n.bytes().all(|b| b.is_ascii_digit());
    let before = match before.rsplit_once(':') {
        Some((path, line)) if digits(line) => path,
        _ => before,
    };
    if !suffix.split('-').all(digits) {
        return None;
    }
    linkable_path(before, home).filter(|p| p.exists())
}

pub fn path_target(path: &Path) -> String {
    format!("{FILE}{}", path.display().to_string().replace('%', "%25"))
}

pub fn path_of(url: &str) -> Option<String> {
    url.strip_prefix(FILE).map(percent_decoded)
}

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

pub fn paths(run: &str, home: &Path) -> Vec<TextLink> {
    find_paths(run, home).into_iter().map(|(range, path)| TextLink::new(range, path_target(&path))).collect()
}

pub fn find_paths(run: &str, home: &Path) -> Vec<(Range<usize>, PathBuf)> {
    let mut out = Vec::new();
    let mut from = 0;
    while let Some(at) = run[from..].find(['/', '~']).map(|i| from + i) {
        from = at + 1;
        if !starts_path(run, at) {
            continue;
        }
        let word_end = |start: usize| run[start..].find(breaks_path).map_or(run.len(), |i| start + i);
        let mut ends = vec![word_end(at)];
        while ends.len() <= MAX_WORDS_ACROSS_SPACES {
            let end = *ends.last().unwrap_or(&at);
            let next = &run[end..];
            if !next.starts_with(' ') || next[1..].chars().next().is_none_or(breaks_path) {
                break;
            }
            ends.push(word_end(end + 1));
        }
        let hit = ends.iter().rev().find_map(|&end| {
            let whole = &run[at..end];
            let trimmed = whole.trim_end_matches(['.', ':', ';', '!', '?', '*', '_', '\'']);
            [whole, trimmed].into_iter().find_map(|written| existing(written, home).map(|path| (at + written.len(), path)))
        });
        if let Some((end, path)) = hit {
            out.push((at..end, path));
            from = end;
        }
    }
    out
}

pub fn code_path(code: &str, home: &Path) -> Option<String> {
    let code = code.trim();
    if !starts_path(code, 0) {
        return None;
    }
    existing(code, home).map(|path| path_target(&path))
}

#[derive(Clone, Copy, Debug, PartialEq)]
pub enum Opening {
    Open,
    Reveal,
}

pub fn how_to_open(real: &Path) -> Opening {
    if !real.is_file() {
        return Opening::Reveal;
    }
    let ext = real.extension().map(|e| e.to_string_lossy().to_ascii_lowercase()).unwrap_or_default();
    let Some(&(_, want)) = OPEN_TYPES.iter().find(|(e, _)| *e == ext) else {
        return Opening::Reveal;
    };
    if executable(real) || !sniffs_as(real, want) { Opening::Reveal } else { Opening::Open }
}

fn executable(path: &Path) -> bool {
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        std::fs::metadata(path).is_ok_and(|m| m.permissions().mode() & 0o111 != 0)
    }
    #[cfg(not(unix))]
    {
        let _ = path;
        false
    }
}

fn sniffs_as(path: &Path, want: Sniff) -> bool {
    let mut head = Vec::with_capacity(512);
    let Ok(file) = std::fs::File::open(path) else { return false };
    if file.take(512).read_to_end(&mut head).is_err() {
        return false;
    }
    match want {
        Sniff::Png => head.starts_with(b"\x89PNG\r\n\x1a\n"),
        Sniff::Jpeg => head.starts_with(b"\xFF\xD8\xFF"),
        Sniff::Gif => head.starts_with(b"GIF87a") || head.starts_with(b"GIF89a"),
        Sniff::Webp => head.len() >= 14 && head.starts_with(b"RIFF") && &head[8..14] == b"WEBPVP",
        Sniff::Text => plain_text(&head),
        Sniff::Html => leading_tag(&head).is_some_and(|tag| tag != "<?xml"),
    }
}

fn plain_text(head: &[u8]) -> bool {
    if head.starts_with(b"\xFE\xFF") || head.starts_with(b"\xFF\xFE") {
        return true;
    }
    let riff = |kind: &[u8]| head.get(8..8 + kind.len()) == Some(kind);
    let container =
        (head.starts_with(b"RIFF") && (riff(b"WEBPVP") || riff(b"WAVE") || riff(b"AVI "))) || (head.starts_with(b"FORM") && riff(b"AIFF"));
    if container || NOT_PLAIN_MAGIC.iter().any(|magic| head.starts_with(magic)) {
        return false;
    }
    let binary = |b: &u8| matches!(b, 0x00..=0x08 | 0x0B | 0x0E..=0x1A | 0x1C..=0x1F);
    if head.iter().any(binary) {
        return false;
    }
    leading_tag(head).is_none()
}

/// The `NOT_PLAIN_TAGS` entry `head` starts with after whitespace, as Go's sniff matches it.
fn leading_tag(head: &[u8]) -> Option<&'static str> {
    let start = head.iter().position(|b| !b" \t\n\x0c\r".contains(b)).unwrap_or(head.len());
    let lead = String::from_utf8_lossy(&head[start..]).to_lowercase();
    NOT_PLAIN_TAGS
        .iter()
        .copied()
        .find(|tag| lead.strip_prefix(tag).is_some_and(|rest| tag.starts_with("<?") || rest.starts_with([' ', '>'])))
}

pub fn file_name(path: &Path) -> String {
    path.file_name().map_or_else(|| path.display().to_string(), |n| n.to_string_lossy().into_owned())
}

#[cfg(test)]
mod tests {
    use super::*;

    fn home_with(files: &[&str]) -> tempfile::TempDir {
        let home = tempfile::tempdir().unwrap();
        for file in files {
            let path = home.path().join(file);
            std::fs::create_dir_all(path.parent().unwrap()).unwrap();
            std::fs::write(path, "x").unwrap();
        }
        home
    }

    #[test]
    fn links_never_go_to_system_folders_mounts_cloud_folders_or_bare_folders() {
        let home = home_with(&["Library/CloudStorage/GoogleDrive/x.md", "Library/Mobile Documents/com~apple~CloudDocs/x.md", "ok/x.md"]);
        let at = |written: &str| existing(written, home.path());
        assert!(at("/usr/bin/env").is_none(), "system folders");
        let climb = format!("{}/ok/{}usr/bin/env", home.path().display(), "../".repeat(30));
        assert!(Path::new(&climb).exists() && at(&climb).is_none(), "nor through ..");
        assert!(at("~/Library/CloudStorage/GoogleDrive/x.md").is_none());
        assert!(at("~/Library/CloudStorage").is_none(), "the cloud folder itself");
        assert!(at("~/Library/Mobile Documents/com~apple~CloudDocs/x.md").is_none());
        assert!(at("/tmp").is_none() && at("~/").is_none(), "bare folders");
        assert!(at(&home.path().display().to_string()).is_none(), "home written in full is bare too");
        assert!(at("~/ok/x.md").is_some());
    }

    #[test]
    fn the_open_types_match_the_tuis() {
        let go = std::fs::read_to_string(concat!(env!("CARGO_MANIFEST_DIR"), "/../internal/ui/model/file_open.go")).unwrap();
        let map = &go[go.find("var openTypes = map[string]string{").unwrap()..];
        let map = &map[map.find('{').unwrap() + 1..map.find("\n}").unwrap()];
        let mut tui: Vec<(String, String)> = Vec::new();
        for pair in map.split(',').filter_map(|p| p.split_once(':')) {
            let unquote = |t: &str| t.trim().trim_matches('"').to_string();
            tui.push((unquote(pair.0).trim_start_matches('.').to_string(), unquote(pair.1)));
        }
        let mime = |sniff: Sniff| match sniff {
            Sniff::Text => "text/plain",
            Sniff::Png => "image/png",
            Sniff::Jpeg => "image/jpeg",
            Sniff::Gif => "image/gif",
            Sniff::Webp => "image/webp",
            Sniff::Html => "text/html",
        };
        let mut gui: Vec<(String, String)> = OPEN_TYPES.iter().map(|&(ext, sniff)| (ext.to_string(), mime(sniff).to_string())).collect();
        tui.sort();
        gui.sort();
        assert_eq!(gui, tui, "OPEN_TYPES mirrors openTypes in internal/ui/model/file_open.go");
    }

    #[test]
    fn a_line_suffix_is_read_past_only_when_it_is_numbers() {
        let home = home_with(&["a.md", "b:c/d.md"]);
        let root = home.path().display().to_string();
        let doc = home.path().join("a.md");
        for suffix in [":12", ":12:5", ":12-20"] {
            assert_eq!(existing(&format!("{root}/a.md{suffix}"), home.path()), Some(doc.clone()), "{suffix}");
        }
        for suffix in [":12:abc", ":", ":x"] {
            assert_eq!(existing(&format!("{root}/a.md{suffix}"), home.path()), None, "{suffix}");
        }
        assert_eq!(existing(&format!("{root}/b:c/d.md"), home.path()), Some(home.path().join("b:c/d.md")));
    }

    #[test]
    fn a_link_target_round_trips_a_percent_in_a_file_name() {
        let path = Path::new("/x/50%20off.md");
        assert_eq!(path_of(&path_target(path)).as_deref(), Some("/x/50%20off.md"));
        assert_eq!(path_of("file:///x/My%20Docs/a.md").as_deref(), Some("/x/My Docs/a.md"), "a written link");
    }

    fn link(run: &str, written: &str, target: String) -> TextLink {
        let at = run.find(written).unwrap();
        TextLink::new(at..at + written.len(), target)
    }

    #[test]
    fn absolute_and_home_paths_that_exist_link_to_the_file() {
        let home = home_with(&["days/2026-12-21.md", "plans/design.md", "Bob's Notes.md"]);
        let root = home.path().display().to_string();
        let run = format!(
            "Plan at {root}/days/2026-12-21.md, design (~/plans/design.md), '~/Bob's Notes.md'. Missing: {root}/gone.md and ~/nope. Route /v1/call/x, url https://a.b/c, a/b/c.md."
        );
        let want = [
            link(&run, &format!("{root}/days/2026-12-21.md"), format!("{FILE}{root}/days/2026-12-21.md")),
            link(&run, "~/plans/design.md", format!("{FILE}{root}/plans/design.md")),
            link(&run, "~/Bob's Notes.md", format!("{FILE}{root}/Bob's Notes.md")),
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
        assert_eq!(escape_home_tildes("Run:\n\n    cat ~/x.md\n"), "Run:\n\n    cat ~/x.md\n", "an indented code block");
        assert_eq!(
            escape_home_tildes("````\n```\n~/x.md\n```\n````\n(~/y.md)"),
            "````\n```\n~/x.md\n```\n````\n(\\~/y.md)",
            "a longer fence"
        );
        assert_eq!(escape_home_tildes("see https://host/~/x"), "see https://host/~/x", "inside a URL");
    }

    #[cfg(unix)]
    #[test]
    fn only_text_source_images_and_html_open_and_the_rest_is_revealed() {
        use std::os::unix::fs::PermissionsExt;
        let home = home_with(&["run.sh", "notes.md", "tool", "cert.p12", "x.code-workspace", "doc.pdf", "pic.svg"]);
        let file = |name: &str| home.path().join(name);
        std::fs::write(file("page.md"), "<html><script>x</script></html>").unwrap();
        std::fs::write(file("pic.png"), b"\x89PNG\r\n\x1a\n....").unwrap();
        std::fs::write(file("fake.png"), "not an image").unwrap();
        std::fs::write(file("exec.md"), "# x").unwrap();
        std::fs::set_permissions(file("exec.md"), std::fs::Permissions::from_mode(0o755)).unwrap();
        std::fs::set_permissions(file("tool"), std::fs::Permissions::from_mode(0o755)).unwrap();
        for (name, head) in [("bmp.md", &b"BM25 notes"[..]), ("id3.txt", b"ID3 tag"), ("gif.md", b"GIF89a is a format")] {
            std::fs::write(file(name), head).unwrap();
        }
        std::fs::write(file("utf16.txt"), b"\xFF\xFEh\x00i\x00").unwrap();
        std::fs::write(file("mock.html"), "<!DOCTYPE html>\n<html><script>x</script></html>").unwrap();
        std::fs::write(file("page.HTM"), "  <html lang=\"en\"></html>").unwrap();
        std::fs::write(file("script.html"), "#!/bin/sh\nrm -rf ~\n").unwrap();
        std::fs::write(file("xml.html"), "<?xml version=\"1.0\"?><svg/>").unwrap();
        std::fs::write(file("exec.html"), "<html></html>").unwrap();
        std::fs::set_permissions(file("exec.html"), std::fs::Permissions::from_mode(0o755)).unwrap();
        std::os::unix::fs::symlink(file("run.sh"), file("link.html")).unwrap();
        std::os::unix::fs::symlink(file("mock.html"), file("to-mock.md")).unwrap();
        std::fs::create_dir_all(file("Thing.app")).unwrap();
        for name in ["notes.md", "pic.png", "utf16.txt", "mock.html", "page.HTM"] {
            assert_eq!(how_to_open(&file(name)), Opening::Open, "{name}");
        }
        let real = |name: &str| std::fs::canonicalize(file(name)).unwrap();
        assert_eq!(how_to_open(&real("link.html")), Opening::Reveal, "a symlink is judged by the script it points at");
        assert_eq!(how_to_open(&real("to-mock.md")), Opening::Open, "and by the HTML it points at");
        let fifo = file("pipe.md");
        assert!(std::process::Command::new("mkfifo").arg(&fifo).status().unwrap().success());
        assert_eq!(how_to_open(&fifo), Opening::Reveal, "a pipe is never opened, so the sniff can't block on it");
        assert_eq!(how_to_open(home.path()), Opening::Reveal, "a folder is shown in Finder");
        let revealed = [
            "run.sh",
            "tool",
            "cert.p12",
            "x.code-workspace",
            "doc.pdf",
            "pic.svg",
            "script.html",
            "xml.html",
            "exec.html",
            "page.md",
            "fake.png",
            "exec.md",
            "Thing.app",
            "bmp.md",
            "id3.txt",
            "gif.md",
        ];
        for name in revealed {
            assert_eq!(how_to_open(&file(name)), Opening::Reveal, "{name}");
        }
    }
}
