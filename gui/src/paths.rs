//! Paths in text an agent wrote: finding absolute and `~/` paths to things that exist
//! (`find_paths`, `code_path`), where a link may never go (`SKIPPED`), and how one opens
//! (`how_to_open`: documents open in their default app, the rest is shown in Finder). The GUI
//! isn't a document reader, so a `.md` opens in Brodie's Markdown editor.

use std::ops::Range;
use std::path::{Component, Path, PathBuf};

use rune_kit::TextLink;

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

/// How a link opens `path` (already resolved past symlinks): a folder that isn't a package, or a
/// file whose extension is in `OPENS`, opens; anything else is shown in Finder.
pub fn how_to_open(path: &Path) -> Opening {
    let ext = path.extension().map(|e| e.to_string_lossy().to_ascii_lowercase()).unwrap_or_default();
    let opens = if path.is_dir() {
        !PACKAGES.contains(&ext.as_str()) && !path.join("Contents").is_dir()
    } else {
        path.is_file() && OPENS.contains(&ext.as_str())
    };
    if opens { Opening::Open } else { Opening::Reveal }
}

/// `%XX` escapes decoded, as a written `file://` link may carry them; anything malformed is
/// kept as written.
pub fn percent_decoded(text: &str) -> String {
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
        let home = tempfile::tempdir().unwrap();
        for skipped in [
            "/usr/bin/open",
            "/Users/../usr/bin/open",
            "/volumes/nas/x.md",
            "~/Library/CloudStorage/GoogleDrive/x.md",
            "~/Library/Mobile Documents/com~apple~CloudDocs/x.md",
            "/tmp",
            "~/",
        ] {
            assert_eq!(expand(skipped, home.path()), None, "{skipped}");
        }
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
