//! SVG badges, byte for byte the same as the Go server's html/template output.

use std::cell::RefCell;
use std::fmt::Write;

use ahash::AHashMap;

use crate::truetype::Font;

/// Bounds the width cache. Font sizes come from the query string, so without a
/// limit distinct sizes would grow memory forever.
const MAX_CACHED_WIDTHS: usize = 16 * 1024;
/// Larger sizes fall back to the default, like any other invalid size.
const MAX_FONT_SIZE: f64 = 512.0;

struct Face {
    name: &'static str,
    family: &'static str,
    data: &'static [u8],
}

macro_rules! face {
    ($name:literal, $file:literal, $family:literal) => {
        Face { name: $name, family: $family, data: include_bytes!(concat!("../../assets/fonts/", $file)) }
    };
}

static FACES: [Face; 9] = [
    face!("verdana", "Verdana.ttf", "Verdana,DejaVu Sans,sans-serif"),
    face!("verdana-bold", "Verdana_Bold.ttf", "Verdana Bold,DejaVu Sans,sans-serif"),
    face!("verdana-bold-italic", "Verdana_Bold_Italic.ttf", "Verdana Bold Italic,DejaVu Sans,sans-serif"),
    face!("arial", "Arial.ttf", "Arial,Helvetica,sans-serif"),
    face!("arial-bold", "Arial_Bold.ttf", "Arial Bold,Helvetica,sans-serif"),
    face!("arial-italic", "Arial_Italic.ttf", "Arial Italic,Helvetica,sans-serif"),
    face!("arial-bold-italic", "Arial_Bold_Italic.ttf", "Arial Bold Italic,Helvetica,sans-serif"),
    face!("courier-new", "Courier_New.ttf", "Courier New,Courier,monospace"),
    // Go's family lookup spells this file "JetbrainsMono.ttf" and misses, so
    // clients see the generic fallback. Kept, since it is what they get today.
    face!("jetbrains-mono", "JetBrainsMono.ttf", "JetBrainsMono,DejaVu Sans,Verdana,Geneva,sans-serif"),
];

type WidthKey = (u8, i32, u32, bool);

#[derive(Default)]
pub struct Badges {
    fonts: RefCell<[Option<&'static Font>; FACES.len()]>,
    widths: RefCell<AHashMap<WidthKey, i32>>,
}

/// Query parameters; `None` means absent, which is not the same as empty.
#[derive(Default)]
pub struct Params<'a> {
    pub bgcolor: Option<&'a str>,
    pub textcolor: Option<&'a str>,
    pub text: Option<&'a str>,
    pub style: Option<&'a str>,
    pub fontsize: Option<&'a str>,
    pub font: Option<&'a str>,
}

impl Badges {
    pub fn render(&self, params: &Params, count: i64) -> Result<String, String> {
        let color = hex_color(params.bgcolor.unwrap_or("007ec6"))?;
        let text_color = hex_color(params.textcolor.unwrap_or("fff"))?;
        let size = params
            .fontsize
            .and_then(|s| s.parse::<f64>().ok())
            .filter(|s| *s > 3.0 && *s <= MAX_FONT_SIZE)
            .unwrap_or(11.0);
        let style = params.style.unwrap_or("flat").to_lowercase();
        let wanted = params.font.unwrap_or("verdana").to_lowercase();
        let face = FACES.iter().position(|f| f.name == wanted).unwrap_or(0);

        let simple = style.ends_with("-simple");
        let look = match style.strip_suffix("-simple").unwrap_or(&style) {
            "plastic" => Look::Plastic,
            "flat-square" => Look::Square,
            _ => Look::Flat,
        };

        let left = if simple { "" } else { params.text.unwrap_or("counter") };
        let right = itoa::Buffer::new().format(count).to_owned();

        let font = self.font(face)?;
        let scale = (0.5 + size * 72.0 * 64.0 / 72.0) as i32;
        let (ascent, descent) = font.metrics(scale);
        let (ascent, descent) = (ascent as f64 / 64.0, descent as f64 / 64.0);
        let (pad_h, pad_v) = (size * 0.75, size * 0.45);
        let text_height = ascent + descent;
        let left_width = self.width(font, face, scale, left) + pad_h * 2.0;
        let right_width = self.width(font, face, scale, &right) + pad_h * 2.0;
        let height = text_height * 1.2 + pad_v * 2.0;
        let y = pad_v + ascent + (height - pad_v * 2.0 - text_height) / 2.0;

        let badge = Badge {
            look,
            simple,
            color,
            text_color,
            family: FACES[face].family,
            size,
            left: escape(left),
            right,
            left_width,
            right_width,
            height,
            y,
        };
        let mut svg = String::with_capacity(1600);
        badge.write(&mut svg).map_err(|e| e.to_string())?;

        Ok(svg)
    }

    fn font(&self, face: usize) -> Result<&'static Font, String> {
        let slot = &mut self.fonts.borrow_mut()[face];
        if let Some(font) = slot {
            return Ok(font);
        }

        // One small leak per face, at most nine for the life of the process.
        let font: &'static Font = Box::leak(Box::new(Font::parse(FACES[face].data)?));
        *slot = Some(font);

        Ok(font)
    }

    fn width(&self, font: &Font, face: usize, scale: i32, text: &str) -> f64 {
        let mut widths = self.widths.borrow_mut();
        let mut total = 0i32;
        for (i, c) in text.chars().enumerate() {
            let key = (face as u8, scale, c as u32, i == 0);
            let advance = match widths.get(&key) {
                Some(w) => *w,
                None => {
                    if widths.len() >= MAX_CACHED_WIDTHS {
                        widths.clear();
                    }

                    let w = font
                        .advance(scale, c as u32, i == 0)
                        .or_else(|_| font.advance(scale, '?' as u32, false))
                        .unwrap_or(0);
                    widths.insert(key, w);

                    w
                }
            };

            total = total.wrapping_add(advance);
        }

        total as f64 / 64.0
    }
}

#[derive(Clone, Copy, PartialEq)]
enum Look {
    Flat,
    Square,
    Plastic,
}

struct Badge {
    look: Look,
    simple: bool,
    color: String,
    text_color: String,
    family: &'static str,
    size: f64,
    left: String,
    right: String,
    left_width: f64,
    right_width: f64,
    height: f64,
    y: f64,
}

impl Badge {
    fn write(&self, w: &mut String) -> std::fmt::Result {
        let Badge { color, text_color, family, size, left, right, left_width, right_width, height, .. } =
            self;
        let total = if self.simple { *right_width } else { left_width + right_width };
        let gradient = match self.look {
            Look::Flat => "smooth",
            Look::Plastic => "gradient",
            Look::Square => "",
        };

        write!(
            w,
            "\n<svg xmlns=\"http://www.w3.org/2000/svg\" xmlns:xlink=\"http://www.w3.org/1999/xlink\" \
             width=\"{total}\" height=\"{height}\">\n"
        )?;

        match self.look {
            Look::Flat => w.push_str(
                "  <linearGradient id=\"smooth\" x2=\"0\" y2=\"100%\">\n    \
                 <stop offset=\"0\" stop-color=\"#bbb\" stop-opacity=\".1\"/>\n    \
                 <stop offset=\"1\" stop-opacity=\".1\"/>\n  </linearGradient>\n",
            ),
            Look::Plastic => w.push_str(
                "  <linearGradient id=\"gradient\" x2=\"0\" y2=\"100%\">\n    \
                 <stop offset=\"0%\" stop-color=\"#fff\" stop-opacity=\".7\"/>\n    \
                 <stop offset=\"100%\" stop-opacity=\".1\"/>\n  </linearGradient>\n",
            ),
            Look::Square => {}
        }

        if self.look == Look::Square {
            w.push_str("  <g>\n");
        } else {
            let radius = (height * 0.15).clamp(2.0, 5.0);
            write!(
                w,
                "  <mask id=\"round\">\n    <rect width=\"{total}\" height=\"{height}\" rx=\"{radius}\" \
                 fill=\"#fff\"/>\n  </mask>\n  <g mask=\"url(#round)\">\n"
            )?;
        }

        if self.simple {
            writeln!(w, "    <rect width=\"{total}\" height=\"{height}\" fill=\"{color}\"/>")?;
        } else {
            write!(
                w,
                "    <rect width=\"{left_width}\" height=\"{height}\" fill=\"#555\"/>\n    \
                 <rect x=\"{left_width}\" width=\"{right_width}\" height=\"{height}\" fill=\"{color}\"/>\n"
            )?;
        }

        if self.look != Look::Square {
            writeln!(w, "    <rect width=\"{total}\" height=\"{height}\" fill=\"url(#{gradient})\"/>")?;
        }

        write!(
            w,
            "  </g>\n  <g fill=\"{text_color}\" text-anchor=\"middle\" font-family=\"{family}\" \
             font-size=\"{size}\">\n"
        )?;

        if self.simple {
            self.text(w, "    ", right_width / 2.0, right)?;
        } else {
            // The blank lines are what the Go template's {{if}} leaves behind.
            w.push_str("    ");

            if !left.is_empty() {
                w.push('\n');
                self.text(w, "      ", left_width / 2.0, left)?;

                w.push_str("    ");
            }

            w.push('\n');

            self.text(w, "    ", left_width + right_width / 2.0, right)?;
        }

        w.push_str("  </g>\n</svg>\n");

        Ok(())
    }

    fn text(&self, w: &mut String, indent: &str, x: f64, text: &str) -> std::fmt::Result {
        let y = self.y;

        if self.look != Look::Square {
            let shadow = y - 1.0;
            writeln!(
                w,
                "{indent}<text x=\"{x}\" y=\"{shadow}\" fill=\"#010101\" fill-opacity=\".3\">{text}</text>"
            )?;
        }

        writeln!(w, "{indent}<text x=\"{x}\" y=\"{y}\">{text}</text>")
    }
}

fn hex_color(raw: &str) -> Result<String, String> {
    if raw.is_empty() {
        return Err(
            "color cannot be empty (hint: If you are prefixing with a # symbol, remove it and try again)"
                .into(),
        );
    }

    let color = raw.trim();
    let digits = color.strip_prefix('#').unwrap_or(color);
    if matches!(digits.len(), 3 | 6) && digits.bytes().all(|b| b.is_ascii_hexdigit()) {
        Ok(format!("#{digits}"))
    } else {
        Err(format!("'{digits}' is not a valid hex color (should be like 'fff' or 'ff5500')"))
    }
}

/// Escapes text the way html/template does.
fn escape(s: &str) -> String {
    let mut out = String::with_capacity(s.len());
    for c in s.chars() {
        match c {
            '\0' => out.push('\u{fffd}'),
            '"' => out.push_str("&#34;"),
            '&' => out.push_str("&amp;"),
            '\'' => out.push_str("&#39;"),
            '+' => out.push_str("&#43;"),
            '<' => out.push_str("&lt;"),
            '>' => out.push_str("&gt;"),
            c => out.push(c),
        }
    }

    out
}
