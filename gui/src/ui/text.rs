//! How text meets its box: every long-text site wraps anywhere or truncates on purpose, so a long
//! path, URL or hash never runs past its card.

use rune::El;

/// Wraps at spaces, and inside a word only when the word alone is wider than its column.
pub fn prose(el: El) -> El {
    el.wrap_anywhere().min_w(0.0)
}

/// [`prose`] that a `flex_wrap` row can narrow to its own width, rather than leaving it a line wide.
pub fn flowing(el: El) -> El {
    el.wrap_anywhere().shrink().min_w(0.0)
}

/// One line that fills the rest of its row and ends in an ellipsis when it doesn't fit.
pub fn clipped(el: El) -> El {
    el.truncate().grow(1.0).min_w(0.0)
}
