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
    /// The mock's `--hover`: a faint ink wash.
    pub hover: Color,
    /// The mock's `--field`: the composer's ground.
    pub field: Color,
    /// The mock's `--band`: the tint behind Brodie's messages in the chief pane.
    pub band: Color,
    /// The mock's `--sel`: the palette's highlighted entry and the search button's hover.
    pub sel: Color,
    /// The mock's `--scrim`: behind the palette and the keys overlay.
    pub scrim: Color,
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
        hover: rgb(0xece9e1).alpha(0.055),
        field: rgb(0x1c2024),
        band: rgb(0xece9e1).alpha(0.08),
        sel: rgb(0xece9e1).alpha(0.10),
        scrim: rgb(0x050607).alpha(0.72),
    }
}

/// The narrowest the queue column gets under large text, in view points: the top bar's wordmark,
/// search and cost (`ui::bar_fit`'s ~175pt) beside the traffic lights, and a row's handle
/// beside its 44pt age, still fit.
pub const QUEUE_MIN: f32 = 240.0;
/// The narrowest the chief's overlay gets under large text, in view points, so a reply still
/// reads as lines rather than a few words each, and the composer keeps its buttons; it covers
/// the sheet only while open.
pub const CHIEF_MIN: f32 = 280.0;

/// The queue column's width in view points for a window `width` view points wide at `zoom`: the
/// mock's breakpoints set it in window points, so it keeps its window size as the text zooms,
/// down to `QUEUE_MIN`.
pub fn queue_width(width: f32, zoom: f32) -> f32 {
    (queue_window_width(width * zoom) / zoom).max(QUEUE_MIN)
}

fn queue_window_width(width: f32) -> f32 {
    if width >= 1800.0 {
        336.0
    } else if width < 1360.0 {
        288.0
    } else {
        316.0
    }
}

/// The chief pane's width in view points for a window `width` view points wide at `zoom`, as
/// `queue_width` does it, down to `CHIEF_MIN`.
pub fn chief_width(width: f32, zoom: f32) -> f32 {
    (chief_window_width(width * zoom) / zoom).max(CHIEF_MIN)
}

fn chief_window_width(width: f32) -> f32 {
    if width >= 1800.0 {
        420.0
    } else if width < 1360.0 {
        340.0
    } else {
        380.0
    }
}

/// A sheet's reading column at its widest, shared with its dock so the buttons end where the
/// text does: the mock's `.fin` and `.fbar .in` measure.
pub const SHEET_MEASURE: f32 = 720.0;
/// Home's conversation column at its widest, the mock's `.dhome` measure.
pub const HOME_MEASURE: f32 = 760.0;
/// A sheet's and its dock's side padding around the column, as the mock's `.fscroll`, in window
/// points (`sheet_gutter`).
pub const SHEET_GUTTER: f32 = 56.0;

/// The collapsed chief rail's width in window points (`rail_width`).
pub const RAIL_WIDTH: f32 = 44.0;

/// `SHEET_GUTTER` in view points at `zoom`, so the gutters don't grow with the text.
pub fn sheet_gutter(zoom: f32) -> f32 {
    SHEET_GUTTER / zoom
}

/// `RAIL_WIDTH` in view points at `zoom`.
pub fn rail_width(zoom: f32) -> f32 {
    RAIL_WIDTH / zoom
}
/// The top bar's height, which is also the window's titlebar band.
pub const TOP_BAR: f32 = 48.0;

pub const PULSE: &[(f32, f32)] = &[(0.0, 1.0), (0.5, 0.3), (1.0, 1.0)];

/// The mock's fonts, bundled (SIL Open Font Licence; the licences are beside them in
/// `assets/fonts/`): Newsreader for prose, Instrument Sans for the interface, JetBrains Mono for
/// code.
pub static FONTS: &[&[u8]] = &[
    include_bytes!("../assets/fonts/Newsreader-Regular.ttf"),
    include_bytes!("../assets/fonts/Newsreader-Medium.ttf"),
    include_bytes!("../assets/fonts/Newsreader-SemiBold.ttf"),
    include_bytes!("../assets/fonts/Newsreader-Italic.ttf"),
    include_bytes!("../assets/fonts/InstrumentSans-Regular.ttf"),
    include_bytes!("../assets/fonts/InstrumentSans-Medium.ttf"),
    include_bytes!("../assets/fonts/InstrumentSans-SemiBold.ttf"),
    include_bytes!("../assets/fonts/JetBrainsMono-Regular.ttf"),
    include_bytes!("../assets/fonts/JetBrainsMono-Medium.ttf"),
];

/// The app's sans and mono slots, which text without a family of its own (Markdown, fields)
/// takes.
pub const FAMILIES: (&str, &str) = ("Instrument Sans", "JetBrains Mono");

/// Each family as the mock lists it, the bundled face first and the system's behind it.
pub const SERIF: Family = Family::Named("Newsreader, Iowan Old Style, Charter, Georgia");
pub const SANS: Family = Family::Named("Instrument Sans, SF Pro Text, Segoe UI");
pub const MONO: Family = Family::Named("JetBrains Mono, SF Mono, Menlo, Consolas");

pub const fn sans(size: f32, weight: f32) -> TextStyle {
    TextStyle::new(size, weight).family(SANS)
}

pub const fn serif(size: f32, weight: f32) -> TextStyle {
    TextStyle::new(size, weight).family(SERIF)
}

pub const fn mono(size: f32) -> TextStyle {
    TextStyle::new(size, 400.0).family(MONO)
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
stroke_icon!(
    CHAT,
    "anvil-chat",
    r#"<path d="M3 4.5A1.5 1.5 0 0 1 4.5 3h7A1.5 1.5 0 0 1 13 4.5v5a1.5 1.5 0 0 1-1.5 1.5H8l-3 2.5V11h-.5A1.5 1.5 0 0 1 3 9.5z"/>"#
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
stroke_icon!(CODE, "anvil-code", r#"<path d="M5.5 4L1.5 8l4 4M10.5 4l4 4-4 4"/>"#);
stroke_icon!(DOC, "anvil-doc", r#"<path d="M4 1.75h5l3 3v9.5H4z"/><path d="M9 1.75v3h3M6.25 8.5h3.5M6.25 11h3.5"/>"#);
stroke_icon!(EXT, "anvil-ext", r#"<path d="M6.5 3.5H4.5a1 1 0 0 0-1 1v7a1 1 0 0 0 1 1h7a1 1 0 0 0 1-1v-2M9.5 3h3.5v3.5M13 3L7.5 8.5"/>"#);
stroke_icon!(SEND, "anvil-send", r#"<path d="M8 13V3.5M4 7l4-4 4 4"/>"#);
stroke_icon!(ARROW, "anvil-arrow", r#"<path d="M3 8h10M9 4l4 4-4 4"/>"#);
stroke_icon!(X, "anvil-x", r#"<path d="M4.5 4.5l7 7M11.5 4.5l-7 7"/>"#);
stroke_icon!(RIGHT, "anvil-right", r#"<path d="M6 4l4 4-4 4"/>"#);
stroke_icon!(DOWN, "anvil-down", r#"<path d="M4 6l4 4 4-4"/>"#);
stroke_icon!(CHECK, "anvil-check", r#"<path d="M3.5 8.5l3 3 6-7"/>"#);
stroke_icon!(DASH, "anvil-dash", r#"<circle cx="8" cy="8" r="5" stroke-dasharray="2.2 2.6"/>"#);
stroke_icon!(CLOCK, "anvil-clock", r#"<circle cx="8" cy="8" r="5.5"/><path d="M8 5v3.2l2 1.3"/>"#);
stroke_icon!(STOP, "anvil-stop", r#"<rect x="4.5" y="4.5" width="7" height="7" rx="1.6" fill="currentColor" stroke="none"/>"#);
stroke_icon!(SEARCH, "anvil-search", r#"<circle cx="7" cy="7" r="4.5"/><path d="M10.5 10.5L14 14"/>"#);
stroke_icon!(STEER, "anvil-steer", r#"<path d="M2.5 8h8M7.5 4.5L11 8l-3.5 3.5M13.5 3v10"/>"#);
stroke_icon!(PANEL, "anvil-panel", r#"<rect x="2" y="3" width="12" height="10" rx="2.2"/><path d="M10 3.2v9.6"/>"#);

/// The wordmark's anvil: the app icon's mark (`macos/icon.swift`), so change both together.
pub static ANVIL: Icon = Icon::svg(
    "anvil-mark",
    r#"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0.25 1.25 14 14"><path d="M0.5 3H14V6H11.5Q10.5 6 10.5 7.5V9.5L12.5 11.5H13.5V13.5H3.5V11.5H4.5L6.5 9.5V7.5Q6.5 6.5 5 6.5Q2 6.5 0.5 3Z" fill="currentColor"/></svg>"#,
);

/// The inverted corners where the selected queue row meets the sheet, above and below it.
pub static JOIN_TOP: Icon = Icon::svg(
    "anvil-join-top",
    r#"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 12 12"><path d="M12 0V12H0A12 12 0 0 0 12 0Z" fill="currentColor"/></svg>"#,
);
pub static JOIN_BOTTOM: Icon = Icon::svg(
    "anvil-join-bottom",
    r#"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 12 12"><path d="M0 0H12V12A12 12 0 0 0 0 0Z" fill="currentColor"/></svg>"#,
);
