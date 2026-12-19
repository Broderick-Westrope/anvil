//! The blend mockup's dark palette and type (`tooling/mockups/gui-poc-2026-12-16/visual/blend.md`
//! in the topics hub), and its stroke icons.

use rune::tok::{Family, TextStyle};
use rune::{Color, Icon};

/// `0xrrggbb` in sRGB to Rune's linear-light colour.
pub fn rgb(hex: u32) -> Color {
    let channel = |shift: u32| {
        let encoded = ((hex >> shift) & 0xff) as f32 / 255.0;
        if encoded <= 0.04045 { encoded / 12.92 } else { ((encoded + 0.055) / 1.055).powf(2.4) }
    };
    Color { r: channel(16), g: channel(8), b: channel(0), a: 1.0 }
}

/// The dark palette: a dark frame against a lifted sheet, warm paper-white ink, a periwinkle
/// accent for what needs Brodie.
#[derive(Clone, Copy, Debug)]
pub struct Palette {
    pub side: Color,
    pub page: Color,
    pub wash: Color,
    pub ink: Color,
    pub ink2: Color,
    pub ink3: Color,
    pub ink4: Color,
    pub line: Color,
    pub accent: Color,
    pub ok: Color,
    pub bad: Color,
    pub merged: Color,
}

pub fn palette() -> Palette {
    Palette {
        side: rgb(0x090b0d),
        page: rgb(0x181b1f),
        wash: rgb(0x20242a),
        ink: rgb(0xece9e1),
        ink2: rgb(0xc0beb6),
        ink3: rgb(0x92959b),
        ink4: rgb(0x6a6e74),
        line: rgb(0x2c3036),
        accent: rgb(0x8cabf7),
        ok: rgb(0x74c09e),
        bad: rgb(0xe58b80),
        merged: rgb(0xa99ad8),
    }
}

pub const QUEUE_WIDTH: f32 = 316.0;
pub const LEADS_WIDTH: f32 = 360.0;

/// The mockup's serif is Newsreader with Iowan Old Style, Charter and Georgia behind it; macOS
/// ships the last three.
pub const SERIF: Family = Family::Named("Newsreader, Iowan Old Style, Charter, Georgia");

pub const fn sans(size: f32, weight: f32) -> TextStyle {
    TextStyle::new(size, weight)
}

pub const fn serif(size: f32, weight: f32) -> TextStyle {
    TextStyle::new(size, weight).family(SERIF)
}

pub const fn mono(size: f32) -> TextStyle {
    TextStyle::new(size, 400.0).family(Family::SystemMono)
}

macro_rules! stroke_icon {
    ($name:ident, $id:literal, $body:literal) => {
        pub static $name: Icon = Icon::svg(
            $id,
            concat!(
                r#"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round">"#,
                $body,
                "</svg>"
            ),
        );
    };
}

stroke_icon!(
    HELP,
    "anvil-help",
    r#"<circle cx="8" cy="8" r="6"/><path d="M6.3 6.4a1.8 1.8 0 0 1 3.5.6c0 1.2-1.8 1.5-1.8 2.6M8 11.5v.01"/>"#
);
stroke_icon!(SHIELD, "anvil-shield", r#"<path d="M8 2l5 1.8v3.9c0 3-2 5-5 6.3-3-1.3-5-3.3-5-6.3V3.8z"/>"#);
stroke_icon!(X_CIRCLE, "anvil-x-circle", r#"<circle cx="8" cy="8" r="6"/><path d="M5.9 5.9l4.2 4.2M10.1 5.9l-4.2 4.2"/>"#);
stroke_icon!(DONE, "anvil-done", r#"<circle cx="8" cy="8" r="6"/><path d="M5.4 8.2l1.8 1.8 3.4-3.7"/>"#);
stroke_icon!(DOT, "anvil-dot", r#"<circle cx="8" cy="8" r="2.5" fill="currentColor" stroke="none"/>"#);
stroke_icon!(RING, "anvil-ring", r#"<circle cx="8" cy="8" r="4.5"/>"#);
stroke_icon!(
    PR,
    "anvil-pr",
    r#"<circle cx="4" cy="3.5" r="1.75"/><circle cx="4" cy="12.5" r="1.75"/><circle cx="12" cy="12.5" r="1.75"/><path d="M4 5.25v5.5M12 10.75V6.5A2.5 2.5 0 0 0 9.5 4H8M10 2L8 4l2 2"/>"#
);
stroke_icon!(
    PR_DRAFT,
    "anvil-pr-draft",
    r#"<g stroke-dasharray="2.6 1.2"><circle cx="4" cy="3.5" r="1.75"/><circle cx="4" cy="12.5" r="1.75"/><circle cx="12" cy="12.5" r="1.75"/></g><path d="M4 5.6v4.8M12 10.6V6.8" stroke-dasharray="1.8 1.4"/>"#
);
stroke_icon!(
    PR_MERGED,
    "anvil-pr-merged",
    r#"<circle cx="4" cy="3.5" r="1.75"/><circle cx="4" cy="12.5" r="1.75"/><circle cx="12" cy="9.25" r="1.75"/><path d="M4 5.25v5.5M5.6 4.7C9.5 5.4 12 5.6 12 7.5"/>"#
);
stroke_icon!(
    PR_CLOSED,
    "anvil-pr-closed",
    r#"<circle cx="4" cy="3.5" r="1.75"/><circle cx="4" cy="12.5" r="1.75"/><circle cx="12" cy="12.5" r="1.75"/><path d="M4 5.25v5.5M12 10.75V6.5M9.7 2.7l4.6 4.6M14.3 2.7L9.7 7.3"/>"#
);
stroke_icon!(
    BRANCH,
    "anvil-branch",
    r#"<circle cx="4" cy="3.5" r="1.75"/><circle cx="4" cy="12.5" r="1.75"/><circle cx="12" cy="5.5" r="1.75"/><path d="M4 5.25v5.5M12 7.25C12 10.5 4 8.8 4 10.75"/>"#
);
stroke_icon!(SEND, "anvil-send", r#"<path d="M8 13V3.5M4 7l4-4 4 4"/>"#);
