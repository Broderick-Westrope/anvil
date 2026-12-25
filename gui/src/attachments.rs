//! Images and files going to the chief with a prompt: each an `api.Attachment` on
//! `turn.submit`'s `input`, content base64 as Go encodes `[]byte`. The server inlines text
//! attachments in the prompt and sends images as image parts.

use std::io::Read;
use std::path::{Path, PathBuf};
use std::sync::Arc;

use rune::{ClipboardContent, Image, ImageCache, Tx, Waker};
use serde_json::{Value, json};

use crate::app::State;

/// The TUI's `common.MaxAttachmentSize`.
pub const MAX_BYTES: usize = 5 * 1024 * 1024;
/// Text attachments together. They are stored with the prompt before the provider sees it and
/// sent again every turn, so text past the model's window would fail every later turn of the
/// chief's session.
pub const MAX_TEXT_BYTES: usize = 256 * 1024;
/// All of a prompt's attachments together. The stored prompt reaches every attached client as
/// one event, base64 a third larger, and a host-client TUI drops its stream on an event over
/// 16 MiB (`apiclient.maxEvent`).
pub const MAX_TOTAL: usize = 10 * 1024 * 1024;
/// More would be a folder's worth of files, too many to check before sending.
pub const MAX_ITEMS: usize = 10;
/// A chip's thumbnail side, in points.
pub const THUMB: f32 = 40.0;

const IMAGE_EXTENSIONS: [&str; 5] = ["png", "jpg", "jpeg", "gif", "webp"];
const OTHER_IMAGES: [&str; 6] = ["heic", "heif", "tif", "tiff", "bmp", "avif"];

#[derive(Clone, PartialEq)]
pub struct Attachment {
    /// The file's path, or its name for a pasted image (the TUI's `paste_N.png`).
    pub path: String,
    pub name: String,
    pub mime: String,
    pub content: Arc<[u8]>,
}

impl std::fmt::Debug for Attachment {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("Attachment").field("path", &self.path).field("mime", &self.mime).field("bytes", &self.content.len()).finish()
    }
}

impl Attachment {
    pub fn is_image(&self) -> bool {
        self.mime.starts_with("image/")
    }

    /// The attachment as `turn.submit` takes it.
    pub fn wire(&self) -> Value {
        json!({"file_path": self.path, "file_name": self.name, "mime_type": self.mime, "content": base64(&self.content)})
    }
}

/// What the composer holds to send with the next prompt, each with an ID for its chip's key
/// and, for an image, a thumbnail. It owns the limits: `paste` and `attach` refuse with the
/// reason to show.
#[derive(Default)]
pub struct Tray {
    pub items: Vec<Held>,
    next: u64,
    images: Option<ImageCache>,
}

pub struct Held {
    pub id: u64,
    pub file: Attachment,
    pub thumb: Option<Image>,
}

impl Tray {
    /// Thumbnails decode off the UI thread and wake the window when ready.
    pub fn set_waker(&mut self, waker: Waker) {
        self.images = Some(ImageCache::new(waker));
    }

    /// An image on the clipboard, which Rune hands over as PNG, named after the pasted images
    /// held.
    pub fn paste(&mut self, png: &[u8]) -> Result<(), String> {
        if png.len() > MAX_BYTES {
            return Err("The image is over 5 MB: paste a smaller one, or copy its file in Finder".into());
        }
        self.has_room("the image", png.len(), false)?;
        let next = self.items.iter().filter_map(|held| paste_index(&held.file.name)).max().unwrap_or(0) + 1;
        let name = format!("paste_{next}.png");
        self.add(Attachment { path: name.clone(), name, mime: "image/png".into(), content: png.into() });
        Ok(())
    }

    /// A file from Finder or a pasted path: an image or a UTF-8 text file within the limits,
    /// sized before it's read.
    pub fn attach(&mut self, path: &Path) -> Result<(), String> {
        let name = path.file_name().map_or_else(|| path.display().to_string(), |n| n.to_string_lossy().into_owned());
        let refuse = |why: &str| Err(format!("Can't attach {name}: {why}"));
        let meta = match std::fs::metadata(path) {
            Ok(meta) => meta,
            Err(err) => return refuse(&err.to_string()),
        };
        if meta.is_dir() {
            return refuse("it's a folder");
        }
        if !meta.is_file() {
            return refuse("it isn't a regular file");
        }
        let size = usize::try_from(meta.len()).unwrap_or(usize::MAX);
        if size > MAX_BYTES {
            return refuse("it's over 5 MB");
        }
        self.has_room(&name, size, false)?;
        let mut content = Vec::with_capacity(size);
        let read = std::fs::File::open(path).and_then(|file| file.take(MAX_BYTES as u64 + 1).read_to_end(&mut content));
        if let Err(err) = read {
            return refuse(&err.to_string());
        }
        if content.len() > MAX_BYTES {
            return refuse("it's over 5 MB");
        }
        let image = path.extension().is_some_and(|ext| OTHER_IMAGES.contains(&ext.to_string_lossy().to_lowercase().as_str()));
        let mime = match sniff(&content) {
            Ok(_) | Err(_) if image => return refuse("images attach as PNG, JPEG, GIF or WebP"),
            Ok(mime) => mime,
            Err(why) => return refuse(why),
        };
        let text = mime.starts_with("text/");
        if text && content.len() > MAX_TEXT_BYTES {
            return refuse("it's over 256 KB of text");
        }
        self.has_room(&name, content.len(), text)?;
        self.add(Attachment { path: path.display().to_string(), name, mime: mime.into(), content: content.into() });
        Ok(())
    }

    /// Puts a refused send's attachments back, into an empty tray.
    pub fn restore(&mut self, files: Vec<Attachment>) {
        for file in files {
            self.add(file);
        }
    }

    pub fn remove(&mut self, id: u64) {
        self.items.retain(|held| held.id != id);
    }

    pub fn bytes(&self) -> usize {
        self.items.iter().map(|held| held.file.content.len()).sum()
    }

    pub fn take(&mut self) -> Vec<Attachment> {
        self.items.drain(..).map(|held| held.file).collect()
    }

    fn has_room(&self, what: &str, bytes: usize, text: bool) -> Result<(), String> {
        let held_text: usize =
            self.items.iter().filter(|held| held.file.mime.starts_with("text/")).map(|held| held.file.content.len()).sum();
        if self.items.len() >= MAX_ITEMS {
            return Err(format!("Can't attach {what}: a message takes {MAX_ITEMS} attachments at most"));
        }
        if self.bytes() + bytes > MAX_TOTAL {
            return Err(format!("Can't attach {what}: attachments would pass 10 MB in all"));
        }
        if text && held_text + bytes > MAX_TEXT_BYTES {
            return Err(format!("Can't attach {what}: text attachments would pass 256 KB in all"));
        }
        Ok(())
    }

    fn add(&mut self, file: Attachment) {
        let thumb = file.is_image().then(|| {
            let images = self.images.get_or_insert_with(|| ImageCache::new(Arc::new(|| {})));
            images.load_scaled(file.content.clone(), THUMB, 2.0)
        });
        self.next += 1;
        self.items.push(Held { id: self.next, file, thumb });
    }
}

impl State {
    /// ⌘V in the composer: files copied in Finder, an image (a screenshot), or text that is
    /// only paths to images go in the tray; anything else pastes as text. Rich text keeps
    /// pasting as text even when its source offered a picture of it too, unless the text is
    /// only the image's URL (a browser's Copy Image).
    pub fn paste_composer(&mut self, content: &ClipboardContent, tx: &mut Tx) -> bool {
        if !content.files().is_empty() {
            self.attach_paths(content.files(), tx);
            return true;
        }
        let text = content.text().trim();
        let rich = content.html().is_some() || content.rtf().is_some();
        let copied_image = content.html().is_some_and(|html| html.contains("<img"));
        let only_url = copied_image && text.starts_with("http") && !text.contains(char::is_whitespace);
        if let Some(image) = content.image()
            && (text.is_empty() || !rich || only_url)
        {
            if let Err(why) = self.tray.paste(image.png()) {
                self.actions.say(why, tx.clock());
            }
            return true;
        }
        let paths = image_paths(content.text());
        if paths.is_empty() {
            return false;
        }
        self.attach_paths(&paths, tx);
        true
    }

    /// ⌘V with no field focused while the composer shows (home, or the chief over a sheet): it
    /// goes to the composer as if that had focus, so a screenshot pastes straight after
    /// switching to the app.
    pub fn paste_unfocused(&mut self, content: &ClipboardContent, tx: &mut Tx) {
        if !self.composer_shown() {
            return;
        }
        self.composer.focused = true;
        if !self.paste_composer(content, tx) && !content.text().is_empty() {
            self.composer.paste(content.text());
        }
    }

    /// Files dropped anywhere on the window from Finder, while the composer shows.
    pub fn drop_files(&mut self, paths: &[PathBuf], tx: &mut Tx) {
        if !self.chief_shown() {
            self.actions.say("Open the chief (\\) to attach files", tx.clock());
            return;
        }
        if self.overlays.any_open() {
            return;
        }
        self.attach_paths(paths, tx);
        self.composer.focused = true;
    }

    fn composer_shown(&self) -> bool {
        self.chief_shown() && !self.overlays.any_open()
    }

    fn attach_paths(&mut self, paths: &[PathBuf], tx: &mut Tx) {
        let mut refused = Vec::new();
        for path in paths {
            if let Err(why) = self.tray.attach(path) {
                refused.push(why);
            }
        }
        if let Some(first) = refused.first() {
            let said = match refused.len() - 1 {
                0 => first.clone(),
                more => format!("{first} (and {more} more)"),
            };
            self.actions.say(said, tx.clock());
        }
    }
}

/// Pasted text that is only paths to images that exist, one per line, as the TUI attaches
/// them (a terminal's `\ ` escapes undone). Any other text pastes as text.
pub fn image_paths(text: &str) -> Vec<PathBuf> {
    let mut paths = Vec::new();
    for line in text.lines().map(str::trim).filter(|line| !line.is_empty()) {
        let path = PathBuf::from(line.replace("\\ ", " "));
        let image = path.extension().is_some_and(|ext| IMAGE_EXTENSIONS.contains(&ext.to_string_lossy().to_lowercase().as_str()));
        if !path.is_absolute() || !image || !path.is_file() {
            return Vec::new();
        }
        paths.push(path);
    }
    paths
}

/// The MIME type an attachment goes as, or why it can't go.
fn sniff(content: &[u8]) -> Result<&'static str, &'static str> {
    let image = [
        (&b"\x89PNG\r\n\x1a\n"[..], "image/png"),
        (&b"\xff\xd8\xff"[..], "image/jpeg"),
        (&b"GIF87a"[..], "image/gif"),
        (&b"GIF89a"[..], "image/gif"),
    ];
    if let Some((_, mime)) = image.iter().find(|(magic, _)| content.starts_with(magic)) {
        return Ok(mime);
    }
    if content.len() >= 12 && &content[..4] == b"RIFF" && &content[8..12] == b"WEBP" {
        return Ok("image/webp");
    }
    let document = [&b"%PDF-"[..], b"%!PS-Adobe-"].iter().any(|magic| content.starts_with(magic));
    if document || content.contains(&0) {
        return Err("only images and text files attach");
    }
    if std::str::from_utf8(content).is_err() {
        return Err("it isn't UTF-8 text");
    }
    Ok("text/plain; charset=utf-8")
}

fn paste_index(name: &str) -> Option<usize> {
    name.strip_prefix("paste_")?.strip_suffix(".png")?.parse().ok()
}

fn base64(bytes: &[u8]) -> String {
    const TABLE: &[u8; 64] = b"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
    let mut out = String::with_capacity(bytes.len().div_ceil(3) * 4);
    for chunk in bytes.chunks(3) {
        let triple = (chunk[0] as u32) << 16 | (*chunk.get(1).unwrap_or(&0) as u32) << 8 | *chunk.get(2).unwrap_or(&0) as u32;
        for at in 0..4 {
            if at <= chunk.len() {
                out.push(TABLE[(triple >> (18 - 6 * at) & 63) as usize] as char);
            } else {
                out.push('=');
            }
        }
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    const PNG: &[u8] = b"\x89PNG\r\n\x1a\n\0\0\0\rIHDR";

    fn names(tray: &Tray) -> Vec<&str> {
        tray.items.iter().map(|held| held.file.name.as_str()).collect()
    }

    fn text_file(dir: &Path, name: &str, bytes: usize) -> PathBuf {
        let path = dir.join(name);
        std::fs::write(&path, vec![b'a'; bytes]).unwrap();
        path
    }

    #[test]
    fn the_wire_form_is_go_s_attachment_with_base64_content() {
        let encoded = |bytes: &[u8]| {
            let file = Attachment { path: "p".into(), name: "n".into(), mime: "text/plain".into(), content: bytes.into() };
            file.wire()["content"].as_str().unwrap().to_string()
        };
        let file = Attachment { path: "/a/b.md".into(), name: "b.md".into(), mime: "text/plain".into(), content: b"foo".as_slice().into() };
        assert_eq!(file.wire(), json!({"file_path": "/a/b.md", "file_name": "b.md", "mime_type": "text/plain", "content": "Zm9v"}));
        assert_eq!(
            [encoded(b""), encoded(b"f"), encoded(b"fo"), encoded(b"foobar"), encoded(&[0xff, 0xfe, 0xfd])],
            ["", "Zg==", "Zm8=", "Zm9vYmFy", "//79"]
        );
    }

    #[test]
    fn pasted_images_are_numbered_after_the_held_ones() {
        let mut tray = Tray::default();
        tray.paste(PNG).unwrap();
        tray.paste(PNG).unwrap();
        assert_eq!(names(&tray), ["paste_1.png", "paste_2.png"]);
        assert_eq!((tray.items[0].file.path.as_str(), tray.items[0].file.mime.as_str()), ("paste_1.png", "image/png"));
        tray.remove(tray.items[0].id);
        tray.paste(PNG).unwrap();
        assert_eq!(names(&tray), ["paste_2.png", "paste_3.png"]);
        assert!(tray.paste(&vec![0u8; MAX_BYTES + 1]).unwrap_err().contains("over 5 MB"));
    }

    #[test]
    fn files_attach_as_images_or_text_and_nothing_else() {
        let dir = tempfile::tempdir().unwrap();
        let shot = dir.path().join("shot.png");
        std::fs::write(&shot, PNG).unwrap();
        let notes = text_file(dir.path(), "notes.md", 8);
        let binary = dir.path().join("app.bin");
        std::fs::write(&binary, [0u8, 1, 2, 3]).unwrap();
        let pdf = dir.path().join("spec.pdf");
        std::fs::write(&pdf, b"%PDF-1.4\n1 0 obj << >> endobj\n").unwrap();
        let heic = dir.path().join("photo.HEIC");
        std::fs::write(&heic, [0u8, 0, 0, 24, b'f', b't', b'y', b'p']).unwrap();

        let mut tray = Tray::default();
        tray.attach(&shot).unwrap();
        tray.attach(&notes).unwrap();
        assert_eq!(names(&tray), ["shot.png", "notes.md"]);
        assert_eq!(tray.items[0].file.path, shot.display().to_string());
        assert_eq!(tray.items[1].file.mime, "text/plain; charset=utf-8");
        assert!(tray.attach(&binary).unwrap_err().contains("only images and text files"));
        assert!(tray.attach(&pdf).unwrap_err().contains("only images and text files"), "an ASCII PDF isn't text");
        let bmi = dir.path().join("bmi.txt");
        std::fs::write(&bmi, "BMI: 25\n").unwrap();
        tray.attach(&bmi).unwrap();
        let latin = dir.path().join("prices.csv");
        std::fs::write(&latin, b"caf\xe9,3\n").unwrap();
        assert!(tray.attach(&latin).unwrap_err().contains("isn't UTF-8 text"));
        assert!(tray.attach(&text_file(dir.path(), "run.log", MAX_TEXT_BYTES + 1)).unwrap_err().contains("over 256 KB of text"));
        assert!(tray.attach(&heic).unwrap_err().contains("PNG, JPEG, GIF or WebP"));
        assert!(tray.attach(&text_file(dir.path(), "big.txt", MAX_BYTES + 1)).unwrap_err().contains("over 5 MB"));
        assert!(tray.attach(dir.path()).unwrap_err().contains("folder"));
        assert!(tray.attach(&dir.path().join("gone.png")).unwrap_err().starts_with("Can't attach gone.png"));
    }

    #[cfg(unix)]
    #[test]
    fn a_named_pipe_is_refused_without_reading_it() {
        let dir = tempfile::tempdir().unwrap();
        let fifo = dir.path().join("pipe");
        assert!(std::process::Command::new("mkfifo").arg(&fifo).status().unwrap().success());
        assert!(Tray::default().attach(&fifo).unwrap_err().contains("isn't a regular file"));
    }

    #[test]
    fn the_tray_holds_the_totals_and_frees_room_when_a_chip_goes() {
        let dir = tempfile::tempdir().unwrap();
        let mut tray = Tray::default();
        tray.attach(&text_file(dir.path(), "a.log", MAX_TEXT_BYTES - 10)).unwrap();
        assert_eq!(tray.bytes(), MAX_TEXT_BYTES - 10);
        assert!(tray.attach(&text_file(dir.path(), "b.log", 20)).unwrap_err().contains("256 KB in all"));
        tray.remove(tray.items[0].id);

        let mut png = PNG.to_vec();
        png.resize(MAX_BYTES, 0);
        tray.paste(&png).unwrap();
        tray.paste(&png).unwrap();
        assert!(tray.paste(PNG).unwrap_err().contains("10 MB in all"));
        assert!(tray.attach(&text_file(dir.path(), "c.md", 1)).unwrap_err().contains("10 MB in all"), "refused before reading");
        tray.remove(tray.items[1].id);
        tray.paste(PNG).unwrap();
        for _ in 2..MAX_ITEMS {
            tray.paste(PNG).unwrap();
        }
        assert!(tray.paste(PNG).unwrap_err().contains("10 attachments at most"));
    }

    #[test]
    fn pasted_text_attaches_only_when_every_line_is_an_image_that_exists() {
        let dir = tempfile::tempdir().unwrap();
        let spaced = dir.path().join("Screen Shot.png");
        std::fs::write(&spaced, PNG).unwrap();
        let notes = text_file(dir.path(), "notes.md", 1);
        let escaped = spaced.display().to_string().replace(' ', "\\ ");

        assert_eq!(image_paths(&format!("{escaped}\n")), vec![spaced.clone()]);
        assert!(image_paths(&format!("{}\n{}", spaced.display(), notes.display())).is_empty());
        assert!(image_paths("look at this").is_empty());
        assert!(image_paths("shot.png").is_empty());
        assert!(image_paths(&dir.path().join("gone.png").display().to_string()).is_empty());
    }
}
