use rune::{El, KeyEvent, LineFill, Span, TextEdit, TextHighlight, Tx, auto_grow};

use crate::app::State;
use crate::compose::{self, Style};
use crate::theme::Palette;

// Rune clips line fills to the auto_grow scroll viewport, so the field pads by
// their outset; callers pad that much less.
pub(super) const OUTSET: f32 = 8.0;

pub(super) type Pick = fn(&mut State) -> &mut TextEdit;

pub(super) fn markdown_field(field: El, edit: &TextEdit, pick: Pick, mono: f32, lines: (usize, usize), p: &Palette) -> El {
    let looks = compose::looks(&edit.text);
    let field =
        field
            .spans(looks.runs.iter().map(|(range, style)| span(range.start, range.end, *style, mono, p)).collect::<Vec<_>>())
            .text_highlights(looks.chips.iter().map(|range| TextHighlight::new(range.clone(), p.hover).pad(3.0).vpad(2.0).radius(5.0)))
            .line_fills(
                looks.blocks.iter().map(|range| LineFill::new(range.start, range.end).bg(p.hover).radius(8.0).outset(OUTSET, 0.0)).chain(
                    looks.quotes.iter().map(|range| LineFill::new(range.start, range.end).left_bar(2.0, p.ink4).outset(OUTSET, 0.0)),
                ),
            )
            .chain_on_input_key(move |s: &mut State, ev: &KeyEvent, _: &mut Tx| compose::key(pick(s), ev))
            .wrap_anywhere()
            .px(OUTSET);
    let line = field.text.as_ref().map_or(0.0, |text| text.style.line_px());
    let field = field.min_h(lines.0 as f32 * line);
    auto_grow(field, lines.0, lines.1)
}

fn span(start: usize, end: usize, style: Style, mono: f32, p: &Palette) -> Span {
    let out = Span::new(start, end);
    if style.fence {
        return out.mono().size(mono).color(p.ink3);
    }
    if style.block {
        return out.mono().size(mono).color(p.ink2);
    }
    if style.code {
        return out.mono().size(mono).color(if style.marker { p.ink3 } else { p.ink });
    }
    if style.marker {
        return out.color(p.ink3);
    }
    let mut out = out;
    if style.strong || style.heading > 0 {
        out = out.weight(600.0);
    }
    if style.emphasis {
        out = out.italic();
    }
    if style.link {
        out = out.underline(p.ink4);
    }
    if style.quote || style.heading >= 3 {
        out = out.color(p.ink2);
    }
    out
}
