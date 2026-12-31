//! Draws an SVG icon on a transparent square.
//!
//! The host calls [`alloc`], copies the file in, then calls [`render`]. A panic
//! aborts the WebAssembly instance; the host sees that and throws it away.

use std::cell::RefCell;

use resvg::usvg::{self, roxmltree};
use resvg::{tiny_skia, tiny_skia::Transform};

/// Icons nest a few levels deep. This stops files made to exhaust the stack.
const MAX_DEPTH: u32 = 200;

thread_local! {
    /// The last bitmap. It stays alive until the next call so that the host can copy it.
    static BITMAP: RefCell<Vec<u8>> = const { RefCell::new(Vec::new()) };
}

/// Returns a buffer of exactly `len` bytes, which the next call to [`render`] frees.
#[unsafe(no_mangle)]
pub extern "C" fn alloc(len: usize) -> *mut u8 {
    Box::into_raw(vec![0u8; len].into_boxed_slice()).cast()
}

/// Draws the SVG in `ptr[..len]` and returns `size * size` pixels of
/// premultiplied RGBA, or null if the file is not a usable SVG.
///
/// # Safety
///
/// `ptr` must come from `alloc(len)` and must not be used again.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn render(ptr: *mut u8, len: usize, size: u32) -> *const u8 {
    let file = unsafe { Box::from_raw(std::ptr::slice_from_raw_parts_mut(ptr, len)) };
    let pixels = draw(&file, size).map(tiny_skia::Pixmap::take);
    BITMAP.with_borrow_mut(|bitmap| {
        *bitmap = pixels.unwrap_or_default();
        if bitmap.is_empty() { std::ptr::null() } else { bitmap.as_ptr() }
    })
}

fn draw(file: &[u8], size: u32) -> Option<tiny_skia::Pixmap> {
    let text = std::str::from_utf8(file).ok()?;
    let parsing = roxmltree::ParsingOptions { allow_dtd: true, ..Default::default() };
    let xml = roxmltree::Document::parse_with_options(text, parsing).ok()?;

    let mut options = usvg::Options { max_depth: MAX_DEPTH, ..Default::default() };
    // `currentColor` would be black. Dark gray also shows on dark pages.
    if xml.root_element().attribute("color").is_none() {
        options.style_sheet = Some("svg{color:#333333}".into());
    }
    // Pictures inside the file are fine; anything else, such as a path on this
    // machine, is not.
    let resolvers = usvg::Resolvers {
        image_href: usvg::ImageHrefResolver {
            resolve_data: usvg::ImageHrefResolver::default_data_resolver(),
            resolve_string: Box::new(|_, _, _| None),
        },
        ..Default::default()
    };
    let tree = usvg::Tree::from_xmltree(&xml, &options, &resolvers).ok()?;

    // Fit the drawing into the square without changing its shape.
    let (width, height, side) = (tree.size().width(), tree.size().height(), size as f32);
    let scale = (side / width).min(side / height);
    let place = Transform::from_row(
        scale,
        0.0,
        0.0,
        scale,
        (side - width * scale) / 2.0,
        (side - height * scale) / 2.0,
    );
    let mut canvas = tiny_skia::Pixmap::new(size, size)?;
    resvg::render(&tree, place, &mut canvas.as_mut());
    Some(canvas)
}
