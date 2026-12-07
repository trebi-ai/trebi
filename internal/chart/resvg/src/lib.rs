//! Renders an SVG document to a PNG. The host loads fonts with add_font and
//! reads the PNG at result_ptr after render returns its length.

use std::sync::Arc;

use resvg::{tiny_skia, usvg};

struct State {
    fonts: Arc<usvg::fontdb::Database>,
    result: Vec<u8>,
}

static mut STATE: Option<State> = None;

#[allow(static_mut_refs)] // one wasm instance runs one call at a time
fn state() -> &'static mut State {
    unsafe {
        STATE.get_or_insert_with(|| State { fonts: Arc::new(font_database()), result: Vec::new() })
    }
}

/// Maps each generic family to Inter. usvg falls back to serif when no family
/// of a text matches, so every text resolves to a loaded face.
fn font_database() -> usvg::fontdb::Database {
    let mut db = usvg::fontdb::Database::new();
    db.set_serif_family("Inter");
    db.set_sans_serif_family("Inter");
    db.set_monospace_family("Inter");
    db.set_cursive_family("Inter");
    db.set_fantasy_family("Inter");
    db
}

#[no_mangle]
pub extern "C" fn alloc(len: usize) -> *mut u8 {
    let mut buf = Vec::<u8>::with_capacity(len);
    let ptr = buf.as_mut_ptr();
    std::mem::forget(buf);
    ptr
}

/// # Safety
/// ptr and len come from alloc.
#[no_mangle]
pub unsafe extern "C" fn dealloc(ptr: *mut u8, len: usize) {
    drop(Vec::from_raw_parts(ptr, 0, len));
}

/// # Safety
/// ptr and len name a buffer that the host wrote.
#[no_mangle]
pub unsafe extern "C" fn add_font(ptr: *const u8, len: usize) -> u32 {
    let data = std::slice::from_raw_parts(ptr, len).to_vec();
    let db = Arc::make_mut(&mut state().fonts);
    let before = db.len();
    db.load_font_data(data);
    (db.len() - before) as u32
}

/// Renders the SVG at scale and keeps the PNG. Returns the PNG length, or a
/// negative code: -1 parse, -2 size, -3 encode.
///
/// # Safety
/// ptr and len name a buffer that the host wrote.
#[no_mangle]
pub unsafe extern "C" fn render(ptr: *const u8, len: usize, scale: f32) -> i32 {
    let s = state();
    s.result.clear();
    let data = std::slice::from_raw_parts(ptr, len);
    let opt = usvg::Options {
        font_family: "Inter".to_string(),
        fontdb: Arc::clone(&s.fonts),
        ..usvg::Options::default()
    };
    let tree = match usvg::Tree::from_data(data, &opt) {
        Ok(t) => t,
        Err(_) => return -1,
    };
    let size = tree.size().to_int_size().scale_by(scale);
    let Some(size) = size else { return -2 };
    let Some(mut pixmap) = tiny_skia::Pixmap::new(size.width(), size.height()) else { return -2 };
    resvg::render(&tree, tiny_skia::Transform::from_scale(scale, scale), &mut pixmap.as_mut());
    match pixmap.encode_png() {
        Ok(png) => {
            s.result = png;
            s.result.len() as i32
        }
        Err(_) => -3,
    }
}

#[no_mangle]
pub extern "C" fn result_ptr() -> *const u8 {
    state().result.as_ptr()
}
