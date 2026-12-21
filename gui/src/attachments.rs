//! Images and files going to the chief with a prompt, as the TUI sends them: each an
//! `api.Attachment` on `turn.submit`'s `input`, content base64 as Go encodes `[]byte`. Text files
//! go inline in the prompt and images as image parts (the server's doing); the TUI's limit of
//! 5 MB a file holds here too.

use std::path::{Path, PathBuf};
use std::sync::Arc;

use rune::{Image, ImageCache, Waker};
use serde_json::{Value, json};

/// The TUI's `common.MaxAttachmentSize`.
pub const MAX_BYTES: usize = 5 * 1024 * 1024;
/// A text file goes inline into the prompt, which is stored before the provider sees it and
/// sent again every turn: one larger than the model's window would fail every later turn of the
/// chief's session. The TUI attaches text only by `@` completion; here it's one drop away.
pub const MAX_TEXT_BYTES: usize = 256 * 1024;
/// All of a prompt's attachments together: base64 grows them by a third, and the server reads
/// at most 32 MiB of a call.
pub const MAX_TOTAL: usize = 20 * 1024 * 1024;

const IMAGE_EXTENSIONS: [&str; 5] = ["png", "jpg", "jpeg", "gif", "webp"];
/// Images the server can't fit, refused with the formats that do attach.
const OTHER_IMAGES: [&str; 6] = ["heic", "heif", "tif", "tiff", "bmp", "avif"];

#[derive(Clone, Debug, PartialEq)]
pub struct Attachment {
    /// The file's path, or its name for a pasted image (the TUI's `paste_N.png`).
    pub path: String,
    pub name: String,
    pub mime: String,
    pub content: Arc<[u8]>,
}

impl Attachment {
    pub fn is_image(&self) -> bool {
        self.mime.starts_with("image/")
    }

    pub fn is_text(&self) -> bool {
        self.mime.starts_with("text/")
    }

    /// The attachment as `turn.submit` takes it.
    pub fn wire(&self) -> Value {
        json!({"file_path": self.path, "file_name": self.name, "mime_type": self.mime, "content": base64(&self.content)})
    }
}

/// An image on the clipboard, which Rune hands over as PNG, named after the pasted images
/// already held, in the `room` they leave.
pub fn pasted_image(png: &[u8], held: &[Attachment], room: usize) -> Result<Attachment, String> {
    if png.len() > MAX_BYTES {
        return Err("The image is over 5 MB: paste a smaller one, such as an area screenshot".into());
    }
    if png.len() > room {
        return Err("Can't attach the image: attachments would pass 20 MB in all".into());
    }
    let next = held.iter().filter_map(|a| paste_index(&a.name)).max().unwrap_or(0) + 1;
    let name = format!("paste_{next}.png");
    Ok(Attachment { path: name.clone(), name, mime: "image/png".into(), content: png.into() })
}

/// A file from Finder or a pasted path: an image or a text file, under the size limits and
/// in the `room` the held attachments leave. Sizes are checked before reading.
pub fn from_file(path: &Path, room: usize) -> Result<Attachment, String> {
    let name = path.file_name().map_or_else(|| path.display().to_string(), |n| n.to_string_lossy().into_owned());
    let meta = std::fs::metadata(path).map_err(|err| format!("Can't attach {name}: {err}"))?;
    if meta.is_dir() {
        return Err(format!("Can't attach {name}: it's a folder"));
    }
    if meta.len() > MAX_BYTES as u64 {
        return Err(format!("Can't attach {name}: it's over 5 MB"));
    }
    if meta.len() > room as u64 {
        return Err(format!("Can't attach {name}: attachments would pass 20 MB in all"));
    }
    let content = std::fs::read(path).map_err(|err| format!("Can't attach {name}: {err}"))?;
    let Some(mime) = sniff(&content) else {
        let image = path.extension().is_some_and(|ext| OTHER_IMAGES.contains(&ext.to_string_lossy().to_lowercase().as_str()));
        if image {
            return Err(format!("Can't attach {name}: images attach as PNG, JPEG, GIF or WebP"));
        }
        return Err(format!("Can't attach {name}: only images and text files attach"));
    };
    if mime.starts_with("text/") && content.len() > MAX_TEXT_BYTES {
        return Err(format!("Can't attach {name}: text files attach up to 256 KB"));
    }
    Ok(Attachment { path: path.display().to_string(), name, mime: mime.into(), content: content.into() })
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

/// The MIME type of an image the server can fit, or of UTF-8 text; none for anything else.
fn sniff(content: &[u8]) -> Option<&'static str> {
    let image = [
        (&b"\x89PNG\r\n\x1a\n"[..], "image/png"),
        (&b"\xff\xd8\xff"[..], "image/jpeg"),
        (&b"GIF87a"[..], "image/gif"),
        (&b"GIF89a"[..], "image/gif"),
    ];
    if let Some((_, mime)) = image.iter().find(|(magic, _)| content.starts_with(magic)) {
        return Some(mime);
    }
    if content.len() >= 12 && &content[..4] == b"RIFF" && &content[8..12] == b"WEBP" {
        return Some("image/webp");
    }
    if !content.contains(&0) && std::str::from_utf8(content).is_ok() {
        return Some("text/plain; charset=utf-8");
    }
    None
}

/// What the composer holds to send with the next prompt, each with an ID for its chip's key
/// and, for an image, a thumbnail.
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

    pub fn files(&self) -> Vec<Attachment> {
        self.items.iter().map(|held| held.file.clone()).collect()
    }

    pub fn add(&mut self, file: Attachment) {
        let thumb = file.is_image().then(|| {
            let images = self.images.get_or_insert_with(|| ImageCache::new(Arc::new(|| {})));
            images.load_scaled(file.content.clone(), THUMB, 2.0)
        });
        self.next += 1;
        self.items.push(Held { id: self.next, file, thumb });
    }

    /// How many bytes more can go before the attachments pass `MAX_TOTAL`.
    pub fn room(&self) -> usize {
        MAX_TOTAL.saturating_sub(self.items.iter().map(|held| held.file.content.len()).sum())
    }

    pub fn remove(&mut self, id: u64) {
        self.items.retain(|held| held.id != id);
    }

    pub fn take(&mut self) -> Vec<Attachment> {
        self.items.drain(..).map(|held| held.file).collect()
    }
}

/// A chip's thumbnail side, in points.
pub const THUMB: f32 = 40.0;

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

    #[test]
    fn base64_matches_go_encoding_of_bytes() {
        assert_eq!(base64(b""), "");
        assert_eq!(base64(b"f"), "Zg==");
        assert_eq!(base64(b"fo"), "Zm8=");
        assert_eq!(base64(b"foo"), "Zm9v");
        assert_eq!(base64(b"foobar"), "Zm9vYmFy");
        assert_eq!(base64(&[0xff, 0xfe, 0xfd]), "//79");
    }

    #[test]
    fn pasted_images_are_numbered_after_the_held_ones() {
        let first = pasted_image(PNG, &[], MAX_TOTAL).unwrap();
        assert_eq!((first.name.as_str(), first.path.as_str(), first.mime.as_str()), ("paste_1.png", "paste_1.png", "image/png"));
        let second = pasted_image(PNG, std::slice::from_ref(&first), MAX_TOTAL).unwrap();
        assert_eq!(second.name, "paste_2.png");
        let after_removal = pasted_image(PNG, &[second], MAX_TOTAL).unwrap();
        assert_eq!(after_removal.name, "paste_3.png");
    }

    #[test]
    fn an_image_over_five_megabytes_is_refused() {
        let big = vec![0u8; MAX_BYTES + 1];
        assert!(pasted_image(&big, &[], MAX_TOTAL).unwrap_err().contains("over 5 MB"));
        assert!(pasted_image(PNG, &[], 4).unwrap_err().contains("20 MB in all"));
    }

    #[test]
    fn files_attach_as_images_or_text_and_nothing_else() {
        let dir = tempfile::tempdir().unwrap();
        let shot = dir.path().join("shot.png");
        std::fs::write(&shot, PNG).unwrap();
        let notes = dir.path().join("notes.md");
        std::fs::write(&notes, "# Notes\n").unwrap();
        let binary = dir.path().join("app.bin");
        std::fs::write(&binary, [0u8, 1, 2, 3]).unwrap();
        let big = dir.path().join("big.txt");
        std::fs::write(&big, vec![b'a'; MAX_BYTES + 1]).unwrap();
        let pdf = dir.path().join("spec.pdf");
        std::fs::write(&pdf, b"%PDF-1.7\n\xe2\xe3").unwrap();
        let log = dir.path().join("run.log");
        std::fs::write(&log, vec![b'a'; MAX_TEXT_BYTES + 1]).unwrap();
        let heic = dir.path().join("photo.HEIC");
        std::fs::write(&heic, [0u8, 0, 0, 24, b'f', b't', b'y', b'p']).unwrap();

        let image = from_file(&shot, MAX_TOTAL).unwrap();
        assert_eq!((image.name.as_str(), image.mime.as_str()), ("shot.png", "image/png"));
        assert_eq!(image.path, shot.display().to_string());
        assert!(from_file(&notes, MAX_TOTAL).unwrap().is_text());
        assert!(from_file(&binary, MAX_TOTAL).unwrap_err().contains("only images and text files"));
        assert!(from_file(&big, MAX_TOTAL).unwrap_err().contains("over 5 MB"));
        assert!(from_file(&pdf, MAX_TOTAL).unwrap_err().contains("only images and text files"));
        assert!(from_file(&log, MAX_TOTAL).unwrap_err().contains("up to 256 KB"));
        assert!(from_file(&heic, MAX_TOTAL).unwrap_err().contains("PNG, JPEG, GIF or WebP"));
        assert!(from_file(&shot, 4).unwrap_err().contains("20 MB in all"), "refused before reading");
        assert!(from_file(dir.path(), MAX_TOTAL).unwrap_err().contains("folder"));
        assert!(from_file(&dir.path().join("gone.png"), MAX_TOTAL).unwrap_err().starts_with("Can't attach gone.png"));
    }

    #[test]
    fn pasted_text_attaches_only_when_every_line_is_an_image_that_exists() {
        let dir = tempfile::tempdir().unwrap();
        let spaced = dir.path().join("Screen Shot.png");
        std::fs::write(&spaced, PNG).unwrap();
        let notes = dir.path().join("notes.md");
        std::fs::write(&notes, "x").unwrap();
        let escaped = spaced.display().to_string().replace(' ', "\\ ");

        assert_eq!(image_paths(&format!("{escaped}\n")), vec![spaced.clone()]);
        assert!(image_paths(&format!("{}\n{}", spaced.display(), notes.display())).is_empty());
        assert!(image_paths("look at this").is_empty());
        assert!(image_paths("shot.png").is_empty());
        assert!(image_paths(&dir.path().join("gone.png").display().to_string()).is_empty());
    }
}
