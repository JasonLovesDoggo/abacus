//! Hinted glyph advances, ported from github.com/golang/freetype/truetype.
//!
//! Badge widths come from the advance of each glyph after the font's own
//! hinting program has run, so matching the Go server's SVGs byte for byte
//! needs the same interpreter with the same rounding. Only what affects
//! advances is here; there is no rasterizer.

use std::collections::HashMap;

pub type Res<T> = Result<T, &'static str>;

const OUT_OF_RANGE: &str = "point out of range";
const UNDERFLOW: &str = "stack underflow";
const OVERFLOW: &str = "stack overflow";
const NO_DATA: &str = "insufficient data";

const ON_CURVE: u32 = 0x01;
const X_SHORT: u32 = 0x02;
const Y_SHORT: u32 = 0x04;
const REPEAT: u32 = 0x08;
const X_SAME: u32 = 0x10;
const Y_SAME: u32 = 0x20;
const TOUCHED_X: u32 = 0x40;
const TOUCHED_Y: u32 = 0x80;

const CURRENT: usize = 0;
const UNHINTED: usize = 1;
const FONT_UNITS: usize = 2;

#[derive(Clone, Copy, Default)]
struct Point {
    x: i32,
    y: i32,
    flags: u32,
}

fn u16_at(b: &[u8], i: usize) -> Res<u16> {
    match b.get(i..i + 2) {
        Some(s) => Ok(u16::from_be_bytes([s[0], s[1]])),
        None => Err("unexpected end of font data"),
    }
}

fn i16_at(b: &[u8], i: usize) -> Res<i32> {
    Ok(u16_at(b, i)? as i16 as i32)
}

fn u32_at(b: &[u8], i: usize) -> Res<u32> {
    Ok((u16_at(b, i)? as u32) << 16 | u16_at(b, i + 2)? as u32)
}

struct Segment {
    start: u32,
    end: u32,
    delta: u32,
    offset: u32,
}

pub struct Font {
    units_per_em: i32,
    long_loca: bool,
    ascent: i32,
    descent: i32,
    n_glyph: usize,
    n_hmetric: usize,
    max_twilight: usize,
    max_storage: usize,
    max_stack: usize,
    segments: Vec<Segment>,
    cmap_indexes: &'static [u8],
    cvt: &'static [u8],
    fpgm: &'static [u8],
    glyf: &'static [u8],
    hdmx: &'static [u8],
    hmtx: &'static [u8],
    loca: &'static [u8],
    os2: &'static [u8],
    prep: &'static [u8],
    vmtx: &'static [u8],
}

impl Font {
    pub fn parse(ttf: &'static [u8]) -> Res<Font> {
        let mut tables: HashMap<&[u8], &'static [u8]> = HashMap::new();
        for i in 0..u16_at(ttf, 4)? as usize {
            let x = 12 + 16 * i;
            let (off, len) = (u32_at(ttf, x + 8)? as usize, u32_at(ttf, x + 12)? as usize);
            let data = ttf.get(off..off + len).ok_or("bad table offset")?;

            tables.insert(&ttf[x..x + 4], data);
        }

        let table = |name: &[u8]| tables.get(name).copied().unwrap_or(&[]);
        let (head, hhea, maxp, cmap) = (table(b"head"), table(b"hhea"), table(b"maxp"), table(b"cmap"));

        let mut font = Font {
            units_per_em: u16_at(head, 18)? as i32,
            long_loca: u16_at(head, 50)? == 1,
            ascent: i16_at(hhea, 4)?,
            descent: i16_at(hhea, 6)?,
            n_glyph: u16_at(maxp, 4)? as usize,
            n_hmetric: u16_at(hhea, 34)? as usize,
            max_twilight: u16_at(maxp, 16)? as usize,
            max_storage: u16_at(maxp, 18)? as usize,
            max_stack: u16_at(maxp, 24)? as usize,
            segments: Vec::new(),
            cmap_indexes: &[],
            cvt: table(b"cvt "),
            fpgm: table(b"fpgm"),
            glyf: table(b"glyf"),
            hdmx: table(b"hdmx"),
            hmtx: table(b"hmtx"),
            loca: table(b"loca"),
            os2: table(b"OS/2"),
            prep: table(b"prep"),
            vmtx: table(b"vmtx"),
        };
        font.parse_cmap(cmap)?;

        Ok(font)
    }

    /// Picks the subtable the way Go does: Unicode platform first, then
    /// Microsoft UCS-4, UCS-2 and symbol encodings.
    fn parse_cmap(&mut self, cmap: &'static [u8]) -> Res<()> {
        let mut best: Option<usize> = None;
        for i in 0..u16_at(cmap, 2)? as usize {
            let at = 4 + 8 * i;
            match u32_at(cmap, at)? {
                0x0000_0003 | 0x0000_0004 => {
                    best = Some(at);
                    break;
                }
                0x0003_0000 | 0x0003_0001 | 0x0003_000a => best = Some(at),
                _ => {}
            }
        }

        let base = u32_at(cmap, best.ok_or("no usable cmap")? + 4)? as usize;
        match u16_at(cmap, base)? {
            4 => {
                let n = u16_at(cmap, base + 6)? as usize / 2;
                let (ends, starts) = (base + 14, base + 16 + 2 * n);
                let (deltas, offsets) = (starts + 2 * n, starts + 4 * n);

                for i in 0..n {
                    self.segments.push(Segment {
                        end: u16_at(cmap, ends + 2 * i)? as u32,
                        start: u16_at(cmap, starts + 2 * i)? as u32,
                        delta: u16_at(cmap, deltas + 2 * i)? as u32,
                        offset: u16_at(cmap, offsets + 2 * i)? as u32,
                    });
                }

                self.cmap_indexes = cmap.get(offsets + 2 * n..).unwrap_or(&[]);

                Ok(())
            }
            12 => {
                for i in 0..u32_at(cmap, base + 12)? as usize {
                    let at = base + 16 + 12 * i;
                    let start = u32_at(cmap, at)?;

                    self.segments.push(Segment {
                        start,
                        end: u32_at(cmap, at + 4)?,
                        delta: u32_at(cmap, at + 8)?.wrapping_sub(start),
                        offset: 0,
                    });
                }

                Ok(())
            }
            _ => Err("unsupported cmap format"),
        }
    }

    fn index(&self, c: u32) -> usize {
        let (mut i, mut j) = (0, self.segments.len());
        while i < j {
            let h = i + (j - i) / 2;
            let s = &self.segments[h];
            if c < s.start {
                j = h;
            } else if s.end < c {
                i = h + 1;
            } else if s.offset == 0 {
                return c.wrapping_add(s.delta) as u16 as usize;
            } else {
                let at = s.offset as i64 + 2 * (h as i64 - self.segments.len() as i64 + (c - s.start) as i64);
                return usize::try_from(at).ok().and_then(|at| u16_at(self.cmap_indexes, at).ok()).unwrap_or(0)
                    as usize;
            }
        }

        0
    }

    fn scale(&self, x: i32) -> i32 {
        let half = self.units_per_em / 2;
        let x = if x >= 0 { x.wrapping_add(half) } else { x.wrapping_sub(half) };

        x / self.units_per_em
    }

    fn hmetric(&self, i: usize) -> Res<(i32, i32)> {
        if i >= self.n_glyph {
            return Ok((0, 0));
        }

        if i >= self.n_hmetric {
            let p = 4 * (self.n_hmetric - 1);
            let bearing = i16_at(self.hmtx, p + 2 * (i - self.n_hmetric) + 4)?;

            return Ok((u16_at(self.hmtx, p)? as i32, bearing));
        }

        Ok((u16_at(self.hmtx, 4 * i)? as i32, i16_at(self.hmtx, 4 * i + 2)?))
    }

    fn vmetric(&self, i: usize, y_max: i32) -> Res<(i32, i32)> {
        if i >= self.n_glyph {
            return Ok((0, 0));
        }

        if 4 * i + 4 <= self.vmtx.len() {
            return Ok((u16_at(self.vmtx, 4 * i)? as i32, i16_at(self.vmtx, 4 * i + 2)?));
        }

        if self.os2.len() >= 72 {
            let (asc, desc) = (i16_at(self.os2, 68)?, i16_at(self.os2, 70)?);
            return Ok((asc - desc, asc - y_max));
        }

        Ok((self.units_per_em, 0))
    }

    /// Ascent and descent in 26.6 fixed point.
    pub fn metrics(&self, scale: i32) -> (i32, i32) {
        let em = self.units_per_em as f64;
        let ceil = |v: i32| (scale as f64 * v as f64 / em).ceil() as i32;

        (ceil(self.ascent), ceil(-self.descent))
    }

    /// The hinted advance of `c`, in 26.6 fixed point.
    ///
    /// Go keeps one hinter per text run and clears the twilight zone before
    /// every glyph, but runs the font's prep program only once. So the first
    /// glyph of a run sees the twilight points prep set up and later ones do
    /// not, and the two can differ in width.
    pub fn advance(&self, scale: i32, c: u32, first: bool) -> Res<i32> {
        let index = self.index(c);
        let mut hinter = Hinter::new(self, scale)?;

        if !first {
            hinter.reset_twilight();
        }

        let mut glyph = Glyph {
            font: self,
            scale,
            hinter,
            points: Vec::new(),
            ends: Vec::new(),
            phantom: [Point::default(); 4],
            metrics_set: false,
        };
        glyph.load(0, index, true)?;

        let mut advance = glyph.phantom[1].x.wrapping_sub(glyph.phantom[0].x);

        if self.hdmx.len() >= 8 {
            let n = u32_at(self.hdmx, 4)? as usize;
            if n > 3 + index {
                for row in self.hdmx[8..].chunks_exact(n) {
                    if row[0] as i32 == scale >> 6 {
                        advance = (row[2 + index] as i32) << 6;
                        break;
                    }
                }
            }
        }

        Ok(advance.wrapping_add(32) & !63)
    }
}

struct Glyph<'a> {
    font: &'a Font,
    scale: i32,
    hinter: Hinter<'a>,
    points: Vec<Point>,
    ends: Vec<usize>,
    phantom: [Point; 4],
    metrics_set: bool,
}

impl Glyph<'_> {
    fn load(&mut self, depth: u32, i: usize, use_metrics: bool) -> Res<()> {
        if depth >= 32 {
            return Err("excessive compound glyph recursion");
        }

        let font = self.font;
        let (g0, g1) = if font.long_loca {
            (u32_at(font.loca, 4 * i)?, u32_at(font.loca, 4 * i + 4)?)
        } else {
            (2 * u16_at(font.loca, 2 * i)? as u32, 2 * u16_at(font.loca, 2 * i + 2)? as u32)
        };

        let (mut glyf, mut contours, mut x_min, mut y_max): (&'static [u8], _, _, _) = (&[], 0, 0, 0);
        if g0 + 10 <= g1 {
            glyf = font.glyf.get(g0 as usize..g1 as usize).ok_or("bad glyph offset")?;
            contours = i16_at(glyf, 0)?;
            x_min = i16_at(glyf, 2)?;

            y_max = i16_at(glyf, 8)?;
        }

        let (width, left) = font.hmetric(i)?;
        let (height, top) = font.vmetric(i, y_max)?;
        let pt = |x, y| Point { x, y, flags: 0 };
        self.phantom = [
            pt(x_min - left, 0),
            pt(x_min - left + width, 0),
            pt(width / 2, y_max + top),
            pt(width / 2, y_max + top - height),
        ];

        if glyf.is_empty() {
            let n = self.points.len();
            self.add_phantoms(n, n, true, true);
            self.take_phantoms(true);

            return Ok(());
        }

        if contours < 0 {
            if contours != -1 {
                return Err("negative number of contours");
            }

            self.load_compound(depth, glyf, use_metrics)?;
        } else {
            let (np0, ne0) = (self.points.len(), self.ends.len());
            let program = self.load_simple(glyf, contours as usize)?;
            let (in_units, unhinted) = self.add_phantoms(np0, np0, true, true);
            if !program.is_empty() {
                let current = self.points.split_off(np0);
                let hinted =
                    self.hinter.run_glyph(program, current, unhinted, in_units, &self.ends[ne0..])?;

                self.points.extend(hinted);
            }

            self.take_phantoms(use_metrics);

            if np0 != 0 {
                for e in &mut self.ends[ne0..] {
                    *e += np0;
                }
            }
        }

        if use_metrics {
            self.metrics_set = true;
        }

        Ok(())
    }

    fn take_phantoms(&mut self, keep: bool) {
        let n = self.points.len() - 4;

        if keep {
            self.phantom.copy_from_slice(&self.points[n..]);
        }

        self.points.truncate(n);
    }

    fn load_simple(&mut self, glyf: &'static [u8], contours: usize) -> Res<&'static [u8]> {
        let mut at = 10;
        for _ in 0..contours {
            self.ends.push(1 + u16_at(glyf, at)? as usize);
            at += 2;
        }

        let len = u16_at(glyf, at)? as usize;
        at += 2;

        let program = glyf.get(at..at + len).ok_or(NO_DATA)?;
        at += len;

        if contours == 0 {
            return Ok(program);
        }

        let np0 = self.points.len();
        let np1 = np0 + self.ends[self.ends.len() - 1];
        let byte = |at: &mut usize| -> Res<i32> {
            let b = *glyf.get(*at).ok_or(NO_DATA)?;
            *at += 1;
            Ok(b as i32)
        };
        while self.points.len() < np1 {
            let flags = byte(&mut at)? as u32;
            let repeat = if flags & REPEAT != 0 { byte(&mut at)? } else { 0 };
            for _ in 0..=repeat {
                self.points.push(Point { flags, ..Default::default() });
            }
        }

        self.points.truncate(np1);

        for (short, same) in [(X_SHORT, X_SAME), (Y_SHORT, Y_SAME)] {
            let mut v = 0i16;
            for p in &mut self.points[np0..np1] {
                if p.flags & short != 0 {
                    let d = byte(&mut at)? as i16;
                    v = if p.flags & same == 0 { v.wrapping_sub(d) } else { v.wrapping_add(d) };
                } else if p.flags & same == 0 {
                    v = v.wrapping_add(i16_at(glyf, at)? as i16);
                    at += 2;
                }

                if short == X_SHORT { p.x = v as i32 } else { p.y = v as i32 }
            }
        }

        Ok(program)
    }

    fn load_compound(&mut self, depth: u32, glyf: &'static [u8], use_metrics: bool) -> Res<()> {
        const WORDS: u16 = 1;
        const XY_VALUES: u16 = 1 << 1;
        const ROUND_XY: u16 = 1 << 2;
        const ONE_SCALE: u16 = 1 << 3;
        const MORE: u16 = 1 << 5;
        const XY_SCALE: u16 = 1 << 6;
        const TWO_BY_TWO: u16 = 1 << 7;
        const USE_MY_METRICS: u16 = 1 << 9;

        let (np0, ne0) = (self.points.len(), self.ends.len());
        let mut at = 10;
        loop {
            let flags = u16_at(glyf, at)?;
            let component = u16_at(glyf, at + 2)? as usize;
            let (mut dx, mut dy);

            if flags & WORDS != 0 {
                (dx, dy) = (i16_at(glyf, at + 4)?, i16_at(glyf, at + 6)?);
                at += 8;
            } else {
                let pair = u16_at(glyf, at + 4)?.to_be_bytes();
                (dx, dy) = (pair[0] as i8 as i32, pair[1] as i8 as i32);

                at += 6;
            }

            if flags & XY_VALUES == 0 {
                return Err("compound glyph transform vector");
            }

            let mut transform = None;

            if flags & ONE_SCALE != 0 {
                let s = i16_at(glyf, at)?;
                transform = Some([s, 0, 0, s]);

                at += 2;
            } else if flags & XY_SCALE != 0 {
                transform = Some([i16_at(glyf, at)?, 0, 0, i16_at(glyf, at + 2)?]);
                at += 4;
            } else if flags & TWO_BY_TWO != 0 {
                transform = Some([
                    i16_at(glyf, at)?,
                    i16_at(glyf, at + 2)?,
                    i16_at(glyf, at + 4)?,
                    i16_at(glyf, at + 6)?,
                ]);
                at += 8;
            }

            let saved = self.phantom;
            let from = self.points.len();
            self.load(depth + 1, component, use_metrics && flags & USE_MY_METRICS != 0)?;

            if flags & USE_MY_METRICS == 0 {
                self.phantom = saved;
            }

            if let Some(t) = transform {
                let mul = |a: i32, b: i32| ((a as i64 * b as i64 + (1 << 13)) >> 14) as i32;

                for p in &mut self.points[from..] {
                    (p.x, p.y) = (
                        mul(p.x, t[0]).wrapping_add(mul(p.y, t[2])),
                        mul(p.x, t[1]).wrapping_add(mul(p.y, t[3])),
                    );
                }
            }

            dx = self.font.scale(self.scale.wrapping_mul(dx));
            dy = self.font.scale(self.scale.wrapping_mul(dy));

            if flags & ROUND_XY != 0 {
                dx = dx.wrapping_add(32) & !63;
                dy = dy.wrapping_add(32) & !63;
            }

            for p in &mut self.points[from..] {
                p.x = p.x.wrapping_add(dx);
                p.y = p.y.wrapping_add(dy);
            }

            if flags & MORE == 0 {
                break;
            }
        }

        let mut program: &[u8] = &[];

        if at + 2 <= glyf.len() {
            let len = u16_at(glyf, at)? as usize;
            program = glyf.get(at + 2..at + 2 + len).ok_or(NO_DATA)?;
        }

        let np1 = self.points.len();
        self.add_phantoms(np0, np1, false, !program.is_empty());

        for p in &mut self.points[np0..] {
            p.flags &= !(TOUCHED_X | TOUCHED_Y);
        }

        if !program.is_empty() {
            let current = self.points.split_off(np0);
            let ends: Vec<usize> = self.ends[ne0..].iter().map(|e| e - np0).collect();
            let hinted = self.hinter.run_glyph(program, current.clone(), current.clone(), current, &ends)?;

            self.points.extend(hinted);
        }

        let keep = !self.metrics_set;
        self.take_phantoms(keep);

        Ok(())
    }

    /// Appends the phantom points, scales them (and, for a simple glyph, its
    /// outline) and rounds them to the grid. Returns the font-unit and
    /// unhinted copies the hinter needs for a simple glyph.
    fn add_phantoms(
        &mut self,
        np0: usize,
        np1: usize,
        simple: bool,
        adjust: bool,
    ) -> (Vec<Point>, Vec<Point>) {
        self.points.extend(self.phantom);

        let in_units = if simple { self.points[np1..].to_vec() } else { Vec::new() };

        for p in &mut self.points[np1..] {
            p.x = self.font.scale(self.scale.wrapping_mul(p.x));
            p.y = self.font.scale(self.scale.wrapping_mul(p.y));
        }

        let n = self.points.len();

        if adjust {
            let x = self.points[n - 4].x;
            let dx = (x.wrapping_add(32) & !63).wrapping_sub(x);
            for p in &mut self.points[np0..] {
                p.x = p.x.wrapping_add(dx);
            }
        }

        let unhinted = if simple { self.points[np1..].to_vec() } else { Vec::new() };
        self.points[n - 3].x = self.points[n - 3].x.wrapping_add(32) & !63;
        self.points[n - 1].y = self.points[n - 1].y.wrapping_add(32) & !63;

        (in_units, unhinted)
    }
}

type Vector = [i16; 2];
const X_AXIS: Vector = [0x4000, 0];
const Y_AXIS: Vector = [0, 0x4000];

#[derive(Clone, Default)]
struct GraphicsState {
    pv: Vector,
    fv: Vector,
    dv: Vector,
    rp: [i32; 3],
    zp: [i32; 3],
    cut_in: i32,
    width_cut_in: i32,
    single_width: i32,
    delta_base: i32,
    delta_shift: i32,
    min_dist: i32,
    loop_count: i32,
    period: i32,
    phase: i32,
    threshold: i32,
    super45: bool,
    auto_flip: bool,
}

impl GraphicsState {
    fn initial() -> Self {
        GraphicsState {
            pv: X_AXIS,
            fv: X_AXIS,
            dv: X_AXIS,
            zp: [1; 3],
            cut_in: (17 << 6) / 16,
            delta_base: 9,
            delta_shift: 3,
            min_dist: 1 << 6,
            loop_count: 1,
            period: 1 << 6,
            threshold: 1 << 5,
            auto_flip: true,
            ..Default::default()
        }
    }

    fn rounding(&mut self, period: i32, phase: i32, threshold: i32) {
        (self.period, self.phase, self.threshold, self.super45) = (period, phase, threshold, false);
    }

    fn round(&self, x: i32) -> i32 {
        if self.period == 0 {
            return x;
        }

        let snap = |v: i32| {
            let v = v.wrapping_sub(self.phase).wrapping_add(self.threshold);
            if self.super45 { v / self.period * self.period } else { v & -self.period }
        };

        if x >= 0 {
            let r = snap(x);
            (if x != 0 && r < 0 { 0 } else { r }).wrapping_add(self.phase)
        } else {
            (-snap(x.wrapping_neg()).max(0)).wrapping_sub(self.phase)
        }
    }
}

struct Hinter<'a> {
    font: &'a Font,
    scale: i32,
    stack: Vec<i32>,
    store: Vec<i32>,
    functions: HashMap<i32, &'static [u8]>,
    gs: GraphicsState,
    default_gs: GraphicsState,
    /// `zones[0]` is the twilight zone and `zones[1]` the glyph; each holds
    /// the current, unhinted and font-unit points.
    zones: [[Vec<Point>; 3]; 2],
    ends: Vec<usize>,
    cvt: Vec<i32>,
}

impl<'a> Hinter<'a> {
    fn new(font: &'a Font, scale: i32) -> Res<Self> {
        let mut h = Hinter {
            font,
            scale,
            stack: vec![0; (font.max_stack + 255) & !255],
            store: vec![0; (font.max_storage + 15) & !15],
            functions: HashMap::new(),
            gs: GraphicsState::default(),
            default_gs: GraphicsState::default(),
            zones: Default::default(),
            ends: Vec::new(),
            cvt: font
                .cvt
                .chunks_exact(2)
                .map(|b| font.scale(scale.wrapping_mul(i16::from_be_bytes([b[0], b[1]]) as i32)))
                .collect(),
        };
        h.reset_twilight();
        h.run(font.fpgm)?;
        h.default_gs = GraphicsState::initial();

        if !font.prep.is_empty() {
            h.run(font.prep)?;

            // The CVT program may not change these.
            let initial = GraphicsState::initial();

            h.default_gs = GraphicsState {
                pv: initial.pv,
                fv: initial.fv,
                dv: initial.dv,
                rp: initial.rp,
                zp: initial.zp,
                loop_count: initial.loop_count,
                ..h.gs.clone()
            };
        }

        Ok(h)
    }

    fn reset_twilight(&mut self) {
        for points in &mut self.zones[0] {
            points.clear();
            points.resize(self.font.max_twilight + 4, Point::default());
        }
    }

    fn run_glyph(
        &mut self,
        program: &'static [u8],
        current: Vec<Point>,
        unhinted: Vec<Point>,
        in_units: Vec<Point>,
        ends: &[usize],
    ) -> Res<Vec<Point>> {
        self.zones[1] = [current, unhinted, in_units];
        self.ends = ends.to_vec();
        self.run(program)?;

        Ok(std::mem::take(&mut self.zones[1][CURRENT]))
    }

    fn zone(&self, pointer: usize) -> Res<usize> {
        match self.gs.zp[pointer] {
            z @ 0..=1 => Ok(z as usize),
            _ => Err("bad zone pointer"),
        }
    }

    fn point(&self, pointer: usize, kind: usize, i: i32) -> Res<Point> {
        let points = &self.zones[self.zone(pointer)?][kind];
        usize::try_from(i).ok().and_then(|i| points.get(i)).copied().ok_or(OUT_OF_RANGE)
    }

    fn point_mut(&mut self, pointer: usize, kind: usize, i: i32) -> Res<&mut Point> {
        let zone = self.zone(pointer)?;
        let points = &mut self.zones[zone][kind];

        usize::try_from(i).ok().and_then(|i| points.get_mut(i)).ok_or(OUT_OF_RANGE)
    }

    fn cvt_at(&self, i: i32) -> i32 {
        usize::try_from(i).ok().and_then(|i| self.cvt.get(i)).copied().unwrap_or(0)
    }

    fn set_cvt(&mut self, i: i32, v: i32) {
        if let Some(slot) = usize::try_from(i).ok().and_then(|i| self.cvt.get_mut(i)) {
            *slot = v;
        }
    }

    /// Moves a current point along the freedom vector.
    fn shift(&mut self, pointer: usize, i: i32, distance: i32, touch: bool) -> Res<()> {
        let (fv, pv) = (self.gs.fv, self.gs.pv);
        let p = self.point_mut(pointer, CURRENT, i)?;
        if fv[0] == 0x4000 && pv[0] == 0x4000 {
            p.x = p.x.wrapping_add(distance);
            p.flags |= if touch { TOUCHED_X } else { 0 };

            return Ok(());
        }

        if fv[1] == 0x4000 && pv[1] == 0x4000 {
            p.y = p.y.wrapping_add(distance);
            p.flags |= if touch { TOUCHED_Y } else { 0 };

            return Ok(());
        }

        let (fx, fy) = (fv[0] as i64, fv[1] as i64);
        let dot = (fx * pv[0] as i64 + fy * pv[1] as i64) >> 14;
        if fx != 0 {
            p.x = p.x.wrapping_add(mul_div(fx, distance as i64, dot)? as i32);
            p.flags |= if touch { TOUCHED_X } else { 0 };
        }

        if fy != 0 {
            p.y = p.y.wrapping_add(mul_div(fy, distance as i64, dot)? as i32);
            p.flags |= if touch { TOUCHED_Y } else { 0 };
        }

        Ok(())
    }

    /// The distance between two points, measured along `v`.
    fn between(&self, a: Point, b: Point, v: Vector) -> i32 {
        dot(a.x.wrapping_sub(b.x), a.y.wrapping_sub(b.y), v)
    }

    fn displacement(&self, use_zp1: bool) -> Res<(usize, i32, i32)> {
        let (pointer, i) = if use_zp1 { (1, self.gs.rp[2]) } else { (0, self.gs.rp[1]) };
        let (p, q) = (self.point(pointer, CURRENT, i)?, self.point(pointer, UNHINTED, i)?);

        Ok((pointer, i, self.between(p, q, self.gs.pv)))
    }

    /// Takes `loop_count` point numbers off the stack and resets the count.
    fn looped(&mut self, top: &mut usize) -> Res<Vec<i32>> {
        let n = std::mem::replace(&mut self.gs.loop_count, 1) as usize;
        if *top < n {
            return Err(UNDERFLOW);
        }
        *top -= n;

        Ok(self.stack[*top..*top + n].iter().rev().copied().collect())
    }

    fn min_distance(&self, old: i32, distance: i32) -> i32 {
        if old >= 0 { distance.max(self.gs.min_dist) } else { distance.min(-self.gs.min_dist) }
    }

    fn single_width(&self, distance: i32) -> i32 {
        if distance.wrapping_sub(self.gs.single_width).wrapping_abs() < self.gs.width_cut_in {
            if distance >= 0 { self.gs.single_width } else { -self.gs.single_width }
        } else {
            distance
        }
    }

    fn run(&mut self, mut program: &'static [u8]) -> Res<()> {
        self.gs = self.default_gs.clone();

        if program.len() > 50000 {
            return Err("too many instructions");
        }

        let (mut steps, mut pc, mut top) = (0, 0usize, 0usize);
        let mut calls: Vec<(&'static [u8], usize, i32)> = Vec::new();

        while pc < program.len() {
            steps += 1;
            if steps == 100_000 {
                return Err("too many steps");
            }

            let op = program[pc];
            if top < pops(op) {
                return Err(UNDERFLOW);
            }

            match op {
                0x00 | 0x01 => {
                    let v = if op == 0 { Y_AXIS } else { X_AXIS };
                    (self.gs.pv, self.gs.fv, self.gs.dv) = (v, v, v);
                }
                0x02 | 0x03 => {
                    let v = if op == 2 { Y_AXIS } else { X_AXIS };
                    (self.gs.pv, self.gs.dv) = (v, v);
                }
                0x04 | 0x05 => self.gs.fv = if op == 4 { Y_AXIS } else { X_AXIS },
                0x06..=0x09 => {
                    // SPVTL, SFVTL
                    top -= 2;

                    let p1 = self.point(0, CURRENT, self.stack[top])?;
                    let p2 = self.point(0, CURRENT, self.stack[top + 1])?;
                    let v = line(p1, p2, op & 1 != 0);

                    if op < 0x08 {
                        (self.gs.pv, self.gs.dv) = (v, v);
                    } else {
                        self.gs.fv = v;
                    }
                }
                0x0a | 0x0b => {
                    // SPVFS, SFVFS
                    top -= 2;
                    let v = normalize(self.stack[top] as i16, self.stack[top + 1] as i16);

                    if op == 0x0a {
                        (self.gs.pv, self.gs.dv) = (v, v);
                    } else {
                        self.gs.fv = v;
                    }
                }
                0x0c | 0x0d => {
                    // GPV, GFV
                    if top + 1 >= self.stack.len() {
                        return Err(OVERFLOW);
                    }

                    let v = if op == 0x0c { self.gs.pv } else { self.gs.fv };
                    self.stack[top] = v[0] as i32;
                    self.stack[top + 1] = v[1] as i32;

                    top += 2;
                }
                0x0e => self.gs.fv = self.gs.pv,
                0x0f => {
                    // ISECT
                    top -= 5;

                    let s = |i| self.stack[top + i];
                    let (a0, a1) = (self.point(1, CURRENT, s(1))?, self.point(1, CURRENT, s(2))?);
                    let (b0, b1) = (self.point(0, CURRENT, s(3))?, self.point(0, CURRENT, s(4))?);
                    let sub = |a: i32, b: i32| a.wrapping_sub(b) as i64;
                    let (dbx, dby) = (sub(b1.x, b0.x), sub(b1.y, b0.y));
                    let (dax, day) = (sub(a1.x, a0.x), sub(a1.y, a0.y));
                    let (dx, dy) = (sub(b0.x, a0.x), sub(b0.y, a0.y));
                    let disc = mul_div(dax, -dby, 0x40)? + mul_div(day, dbx, 0x40)?;
                    let dotp = mul_div(dax, dbx, 0x40)? + mul_div(day, dby, 0x40)?;
                    let i = s(0);
                    let (x, y) = if 19 * disc.abs() > dotp.abs() {
                        let val = mul_div(dx, -dby, 0x40)? + mul_div(dy, dbx, 0x40)?;
                        (
                            a0.x.wrapping_add(mul_div(val, dax, disc)? as i32),
                            a0.y.wrapping_add(mul_div(val, day, disc)? as i32),
                        )
                    } else {
                        let avg = |a: i32, b: i32, c: i32, d: i32| {
                            a.wrapping_add(b).wrapping_add(c).wrapping_add(d) / 4
                        };

                        (avg(a0.x, a1.x, b0.x, b1.x), avg(a0.y, a1.y, b0.y, b1.y))
                    };

                    let p = self.point_mut(2, CURRENT, i)?;
                    (p.x, p.y) = (x, y);

                    p.flags |= TOUCHED_X | TOUCHED_Y;
                }
                0x10..=0x12 => {
                    top -= 1;
                    self.gs.rp[(op - 0x10) as usize] = self.stack[top];
                }
                0x13..=0x15 => {
                    top -= 1;
                    self.gs.zp[(op - 0x13) as usize] = self.stack[top];
                }
                0x16 => {
                    top -= 1;
                    self.gs.zp = [self.stack[top]; 3];
                }
                0x17 => {
                    top -= 1;
                    if self.stack[top] < 0 {
                        return Err("invalid data");
                    }

                    self.gs.loop_count = self.stack[top];
                }
                0x18 => self.gs.rounding(1 << 6, 0, 1 << 5),
                0x19 => self.gs.rounding(1 << 6, 1 << 5, 1 << 5),
                0x1a => {
                    top -= 1;
                    self.gs.min_dist = self.stack[top];
                }
                0x1b => {
                    pc = skip_branch(program, pc, false)?;
                    continue;
                }
                0x1c => {
                    top -= 1;
                    pc = jump(pc, self.stack[top]);

                    continue;
                }
                0x1d => {
                    top -= 1;
                    self.gs.cut_in = self.stack[top];
                }
                0x1e => {
                    top -= 1;
                    self.gs.width_cut_in = self.stack[top];
                }
                0x1f => {
                    top -= 1;
                    self.gs.single_width = self.font.scale(self.scale.wrapping_mul(self.stack[top]));
                }
                0x20 => {
                    if top >= self.stack.len() {
                        return Err(OVERFLOW);
                    }

                    self.stack[top] = self.stack[top - 1];

                    top += 1;
                }
                0x21 => top -= 1,
                0x22 => top = 0,
                0x23 => self.stack.swap(top - 1, top - 2),
                0x24 => {
                    if top >= self.stack.len() {
                        return Err(OVERFLOW);
                    }

                    self.stack[top] = top as i32;

                    top += 1;
                }
                0x25 | 0x26 => {
                    // CINDEX, MINDEX
                    let x = self.stack[top - 1];
                    if x <= 0 || x as usize >= top {
                        return Err("invalid data");
                    }

                    let from = top - 1 - x as usize;
                    self.stack[top - 1] = self.stack[from];

                    if op == 0x26 {
                        self.stack.copy_within(from + 1..top, from);
                        top -= 1;
                    }
                }
                0x27 => {
                    // ALIGNPTS
                    top -= 2;

                    let (i, j) = (self.stack[top], self.stack[top + 1]);
                    let (p, q) = (self.point(1, CURRENT, i)?, self.point(0, CURRENT, j)?);
                    let d = self.between(q, p, self.gs.pv) / 2;
                    self.shift(1, i, d, true)?;

                    self.shift(0, j, -d, true)?;
                }
                0x29 => {
                    top -= 1;
                    let i = self.stack[top];

                    self.point_mut(0, CURRENT, i)?.flags &= !(TOUCHED_X | TOUCHED_Y);
                }
                0x2a | 0x2b => {
                    // LOOPCALL, CALL
                    if calls.len() >= 32 {
                        return Err("call stack overflow");
                    }

                    top -= 1;

                    let f = *self.functions.get(&self.stack[top]).ok_or("undefined function")?;
                    let mut count = 1;

                    if op == 0x2a {
                        top -= 1;
                        count = self.stack[top];
                    }

                    if count != 0 {
                        calls.push((program, pc, count));
                        (program, pc) = (f, 0);

                        continue;
                    }
                }
                0x2c => {
                    // FDEF: save everything up to and including the next ENDF.
                    let start = pc + 1;

                    loop {
                        pc += 1;
                        match program.get(pc) {
                            None => return Err("unbalanced FDEF"),
                            Some(0x2c) => return Err("nested FDEF"),
                            Some(0x2d) => break,
                            Some(_) => pc = skip_payload(program, pc)?,
                        }
                    }

                    top -= 1;

                    self.functions.insert(self.stack[top], &program[start..=pc]);
                }
                0x2d => {
                    let call = calls.last_mut().ok_or("call stack underflow")?;
                    call.2 = call.2.wrapping_sub(1);

                    if call.2 != 0 {
                        pc = 0;
                        continue;
                    }

                    (program, pc) = (call.0, call.1);

                    calls.pop();
                }
                0x2e | 0x2f => {
                    // MDAP
                    top -= 1;

                    let i = self.stack[top];
                    let p = self.point(0, CURRENT, i)?;
                    let mut distance = 0;

                    if op == 0x2f {
                        let d = dot(p.x, p.y, self.gs.pv);
                        distance = self.gs.round(d).wrapping_sub(d);
                    }

                    self.shift(0, i, distance, true)?;

                    (self.gs.rp[0], self.gs.rp[1]) = (i, i);
                }
                0x30 | 0x31 => self.iup(op == 0x30)?,
                0x32 | 0x33 => {
                    // SHP
                    if (top as i64) < self.gs.loop_count as i64 {
                        return Err(UNDERFLOW);
                    }

                    let (_, _, d) = self.displacement(op & 1 == 0)?;

                    for i in self.looped(&mut top)? {
                        self.shift(2, i, d, true)?;
                    }
                }
                0x34 | 0x35 => {
                    // SHC
                    top -= 1;

                    let (pointer, i, d) = self.displacement(op & 1 == 0)?;

                    if self.gs.zp[2] == 0 {
                        return Err("unimplemented SHC instruction");
                    }

                    let contour = self.stack[top];
                    if contour < 0 || self.ends.len() <= contour as usize {
                        return Err("contour out of range");
                    }

                    let contour = contour as usize;
                    let from = if contour > 0 { self.ends[contour - 1] } else { 0 };
                    let other_zone = self.gs.zp[pointer] != self.gs.zp[2];
                    for j in from as i32..self.ends[contour] as i32 {
                        if other_zone || j != i {
                            self.shift(2, j, d, true)?;
                        }
                    }
                }
                0x36 | 0x37 => {
                    // SHZ
                    top -= 1;

                    let (pointer, i, d) = self.displacement(op & 1 == 0)?;
                    let zone = self.zone(2)?;
                    let limit = self.zones[zone][CURRENT].len() as i32 - if zone == 1 { 4 } else { 0 };
                    for j in 0..limit {
                        if i != j || self.gs.zp[pointer] != self.gs.zp[2] {
                            self.shift(2, j, d, false)?;
                        }
                    }
                }
                0x38 => {
                    // SHPIX
                    top -= 1;
                    let d = self.stack[top];
                    for i in self.looped(&mut top)? {
                        self.shift(2, i, d, true)?;
                    }
                }
                0x39 => {
                    // IP
                    if (top as i64) < self.gs.loop_count as i64 {
                        return Err(UNDERFLOW);
                    }

                    let kind = if self.gs.zp.contains(&0) { UNHINTED } else { FONT_UNITS };
                    let rp = self.gs.rp;
                    let old = self.point(0, kind, rp[1])?;
                    let old_range = self.between(self.point(1, kind, rp[2])?, old, self.gs.dv);
                    let cur = self.point(0, CURRENT, rp[1])?;
                    let cur_range = self.between(self.point(1, CURRENT, rp[2])?, cur, self.gs.pv);

                    // Go holds pointers to both reference points, so it sees
                    // them move if they are themselves in the list.
                    for i in self.looped(&mut top)? {
                        let old = self.point(0, kind, rp[1])?;
                        let cur = self.point(0, CURRENT, rp[1])?;
                        let old_dist = self.between(self.point(2, kind, i)?, old, self.gs.dv);
                        let cur_dist = self.between(self.point(2, CURRENT, i)?, cur, self.gs.pv);
                        let new_dist = if old_dist == 0 {
                            0
                        } else if old_range != 0 {
                            mul_div(old_dist as i64, cur_range as i64, old_range as i64)? as i32
                        } else {
                            -old_dist
                        };

                        self.shift(2, i, new_dist.wrapping_sub(cur_dist), true)?;
                    }
                }
                0x3a | 0x3b => {
                    // MSIRP
                    top -= 2;

                    let (i, distance) = (self.stack[top], self.stack[top + 1]);
                    let reference = self.point(0, CURRENT, self.gs.rp[0])?;
                    let d = self.between(self.point(1, CURRENT, i)?, reference, self.gs.pv);

                    if op == 0x3b {
                        self.gs.rp[0] = i;
                    }

                    self.gs.rp[1] = self.gs.rp[0];
                    self.gs.rp[2] = i;

                    self.shift(1, i, distance.wrapping_sub(d), true)?;
                }
                0x3c => {
                    // ALIGNRP
                    if (top as i64) < self.gs.loop_count as i64 {
                        return Err(UNDERFLOW);
                    }

                    let rp0 = self.gs.rp[0];
                    self.point(0, CURRENT, rp0)?;

                    for i in self.looped(&mut top)? {
                        let reference = self.point(0, CURRENT, rp0)?;
                        let d = self.between(self.point(1, CURRENT, i)?, reference, self.gs.pv);

                        self.shift(1, i, d.wrapping_neg(), true)?;
                    }
                }
                0x3d => self.gs.rounding(1 << 5, 0, 1 << 4),
                0x3e | 0x3f => {
                    // MIAP
                    top -= 2;

                    let i = self.stack[top];
                    let mut distance = self.cvt_at(self.stack[top + 1]);

                    if self.gs.zp[0] == 0 {
                        let along = |f: i16| ((distance as i64 * f as i64) >> 14) as i32;
                        let (x, y) = (along(self.gs.fv[0]), along(self.gs.fv[1]));
                        let p = self.point_mut(0, UNHINTED, i)?;
                        (p.x, p.y) = (x, y);

                        let p = *p;
                        *self.point_mut(0, CURRENT, i)? = p;
                    }

                    let p = self.point(0, CURRENT, i)?;
                    let old = dot(p.x, p.y, self.gs.pv);

                    if op == 0x3f {
                        if distance.wrapping_sub(old).wrapping_abs() > self.gs.cut_in {
                            distance = old;
                        }

                        distance = self.gs.round(distance);
                    }

                    self.shift(0, i, distance.wrapping_sub(old), true)?;

                    (self.gs.rp[0], self.gs.rp[1]) = (i, i);
                }
                0x40 | 0x41 | 0xb0..=0xbf => {
                    // NPUSHB, NPUSHW, PUSHB, PUSHW
                    let (n, wide) = match op {
                        0x40 | 0x41 => {
                            pc += 1;
                            (*program.get(pc).ok_or(NO_DATA)? as usize, op == 0x41)
                        }
                        0xb0..=0xb7 => ((op - 0xaf) as usize, false),
                        _ => ((op - 0xb7) as usize, true),
                    };

                    pc += 1;
                    if top + n > self.stack.len() {
                        return Err(OVERFLOW);
                    }

                    let size = if wide { 2 * n } else { n };
                    let data = program.get(pc..pc + size).ok_or(NO_DATA)?;
                    let slots = &mut self.stack[top..top + n];

                    if wide {
                        for (slot, b) in slots.iter_mut().zip(data.chunks_exact(2)) {
                            *slot = i16::from_be_bytes([b[0], b[1]]) as i32;
                        }
                    } else {
                        for (slot, b) in slots.iter_mut().zip(data) {
                            *slot = *b as i32;
                        }
                    }

                    top += n;
                    pc += size;

                    continue;
                }
                0x42 | 0x43 => {
                    // WS, RS
                    let at = if op == 0x42 { top - 2 } else { top - 1 };
                    let slot = usize::try_from(self.stack[at])
                        .ok()
                        .and_then(|i| self.store.get_mut(i))
                        .ok_or("invalid data")?;

                    if op == 0x42 {
                        *slot = self.stack[top - 1];
                        top -= 2;
                    } else {
                        self.stack[at] = *slot;
                    }
                }
                0x44 => {
                    top -= 2;
                    self.set_cvt(self.stack[top], self.stack[top + 1]);
                }
                0x45 => self.stack[top - 1] = self.cvt_at(self.stack[top - 1]),
                0x46 | 0x47 => {
                    // GC
                    let (kind, v) = if op == 0x46 { (CURRENT, self.gs.pv) } else { (UNHINTED, self.gs.dv) };
                    let p = self.point(2, kind, self.stack[top - 1])?;

                    self.stack[top - 1] = dot(p.x, p.y, v);
                }
                0x48 => {
                    // SCFS
                    top -= 2;

                    let i = self.stack[top];
                    let p = self.point(2, CURRENT, i)?;
                    let d = self.stack[top + 1].wrapping_sub(dot(p.x, p.y, self.gs.pv));
                    self.shift(2, i, d, true)?;

                    if self.gs.zp[2] == 0 {
                        let p = self.point(2, CURRENT, i)?;
                        let q = self.point_mut(2, UNHINTED, i)?;

                        (q.x, q.y) = (p.x, p.y);
                    }
                }
                0x49 | 0x4a => {
                    // MD
                    top -= 1;

                    let (kind, v) = if op == 0x49 {
                        (CURRENT, self.gs.pv)
                    } else if self.gs.zp[0] == 0 || self.gs.zp[1] == 0 {
                        (UNHINTED, self.gs.dv)
                    } else {
                        (FONT_UNITS, self.gs.dv)
                    };

                    let p = self.point(0, kind, self.stack[top - 1])?;
                    let q = self.point(1, kind, self.stack[top])?;
                    let mut d = self.between(p, q, v);

                    if kind == FONT_UNITS {
                        d = d.wrapping_mul(self.scale) / self.font.units_per_em;
                    }

                    self.stack[top - 1] = d;
                }
                0x4b | 0x4c => {
                    // MPPEM, MPS
                    if top >= self.stack.len() {
                        return Err(OVERFLOW);
                    }

                    self.stack[top] = self.scale >> 6;

                    top += 1;
                }
                0x4d | 0x4e => self.gs.auto_flip = op == 0x4d,
                0x4f => {}
                0x50..=0x55 | 0x5a | 0x5b | 0x60 | 0x61 | 0x63 | 0x8b | 0x8c => {
                    // Two operands, one result.
                    top -= 1;
                    let (a, b) = (self.stack[top - 1], self.stack[top]);

                    self.stack[top - 1] = match op {
                        0x50 => (a < b) as i32,
                        0x51 => (a <= b) as i32,
                        0x52 => (a > b) as i32,
                        0x53 => (a >= b) as i32,
                        0x54 => (a == b) as i32,
                        0x55 => (a != b) as i32,
                        0x5a => (a != 0 && b != 0) as i32,
                        0x5b => (a | b != 0) as i32,
                        0x60 => a.wrapping_add(b),
                        0x61 => a.wrapping_sub(b),
                        0x63 => ((a as i64 * b as i64 + (1 << 5)) >> 6) as i32,
                        0x8b => a.max(b),
                        _ => a.min(b),
                    };
                }
                0x62 => {
                    top -= 1;
                    if self.stack[top] == 0 {
                        return Err("division by zero");
                    }

                    let (a, b) = (self.stack[top - 1] as i64, self.stack[top] as i64);

                    self.stack[top - 1] = ((a << 6) / b) as i32;
                }
                0x56 | 0x57 => {
                    // ODD, EVEN
                    let i = self.gs.round(self.stack[top - 1]) >> 6;
                    self.stack[top - 1] = (i & 1) ^ (op - 0x56) as i32;
                }
                0x58 => {
                    top -= 1;
                    if self.stack[top] == 0 {
                        pc = skip_branch(program, pc, true)?;
                        continue;
                    }
                }
                0x59 => {}
                0x5c => self.stack[top - 1] = (self.stack[top - 1] == 0) as i32,
                0x5e => {
                    top -= 1;
                    self.gs.delta_base = self.stack[top];
                }
                0x5f => {
                    top -= 1;
                    self.gs.delta_shift = self.stack[top];
                }
                0x64 => self.stack[top - 1] = self.stack[top - 1].wrapping_abs(),
                0x65 => self.stack[top - 1] = self.stack[top - 1].wrapping_neg(),
                0x66 => self.stack[top - 1] &= !63,
                0x67 => self.stack[top - 1] = self.stack[top - 1].wrapping_add(63) & !63,
                0x68..=0x6b => self.stack[top - 1] = self.gs.round(self.stack[top - 1]),
                0x6c..=0x6f => {}
                0x70 => {
                    top -= 2;
                    let v = self.font.scale(self.scale.wrapping_mul(self.stack[top + 1]));

                    self.set_cvt(self.stack[top], v);
                }
                0x5d | 0x71..=0x75 => self.delta(op, &mut top)?,
                0x76 | 0x77 => {
                    // SROUND, S45ROUND
                    top -= 1;

                    let v = self.stack[top];
                    let mut period: i32 = match (v >> 6) & 3 {
                        0 => 1 << 5,
                        2 => 1 << 7,
                        _ => 1 << 6,
                    };

                    self.gs.super45 = op == 0x77;

                    if self.gs.super45 {
                        period = period * 46341 / 65536;
                    }

                    self.gs.period = period;
                    self.gs.phase = period * ((v >> 4) & 3) / 4;

                    self.gs.threshold = match v & 0x0f {
                        0 => period - 1,
                        x => period * (x - 4) / 8,
                    };
                }
                0x78 | 0x79 => {
                    // JROT, JROF
                    top -= 2;
                    if (self.stack[top + 1] != 0) == (op == 0x78) {
                        pc = jump(pc, self.stack[top]);
                        continue;
                    }
                }
                0x7a => self.gs.rounding(0, 0, 0),
                0x7c => self.gs.rounding(1 << 6, 0, (1 << 6) - 1),
                0x7d => self.gs.rounding(1 << 6, 0, 0),
                0x7e | 0x7f | 0x85 | 0x8d => top -= 1,
                0x80 => {
                    // FLIPPT
                    for i in self.looped(&mut top)? {
                        let p = usize::try_from(i).ok().and_then(|i| self.zones[1][CURRENT].get_mut(i));
                        p.ok_or(OUT_OF_RANGE)?.flags ^= ON_CURVE;
                    }
                }
                0x81 | 0x82 => {
                    // FLIPRGON, FLIPRGOFF
                    top -= 2;

                    let (i, j) = (self.stack[top], self.stack[top + 1]);
                    let points = &mut self.zones[1][CURRENT];
                    let len = points.len() as i64;
                    if i < 0 || i as i64 >= len || j < 0 || j as i64 >= len {
                        return Err(OUT_OF_RANGE);
                    }

                    for i in i..=j {
                        let p = &mut points[i as usize];
                        p.flags = if op == 0x81 { p.flags | ON_CURVE } else { p.flags & !ON_CURVE };
                    }
                }
                0x86 | 0x87 => {
                    // SDPVTL
                    top -= 2;

                    let (i, j) = (self.stack[top], self.stack[top + 1]);
                    let turn = op & 1 != 0;
                    self.gs.dv = line(self.point(1, UNHINTED, i)?, self.point(2, UNHINTED, j)?, turn);

                    self.gs.pv = line(self.point(1, CURRENT, i)?, self.point(2, CURRENT, j)?, turn);
                }
                0x88 => {
                    // GETINFO: rasterizer version 35, with grayscale.
                    let ask = self.stack[top - 1];
                    self.stack[top - 1] =
                        if ask & 1 != 0 { 35 } else { 0 } | if ask & (1 << 5) != 0 { 1 << 12 } else { 0 };
                }
                0x8a => self.stack[top - 3..top].rotate_left(1),
                0x8e => top -= 2,
                0xc0..=0xdf => {
                    // MDRP
                    top -= 1;

                    let i = self.stack[top];
                    let rp0 = self.gs.rp[0];
                    let reference = self.point(0, CURRENT, rp0)?;
                    let p = self.point(1, CURRENT, i)?;
                    let mut old = if self.gs.zp[0] == 0 || self.gs.zp[1] == 0 {
                        self.between(self.point(1, UNHINTED, i)?, self.point(0, UNHINTED, rp0)?, self.gs.dv)
                    } else {
                        let d = self.between(
                            self.point(1, FONT_UNITS, i)?,
                            self.point(0, FONT_UNITS, rp0)?,
                            self.gs.dv,
                        );
                        self.font.scale(self.scale.wrapping_mul(d))
                    };

                    old = self.single_width(old);

                    let mut distance = if op & 0x04 != 0 { self.gs.round(old) } else { old };

                    if op & 0x08 != 0 {
                        distance = self.min_distance(old, distance);
                    }

                    self.gs.rp[1] = rp0;
                    self.gs.rp[2] = i;

                    if op & 0x10 != 0 {
                        self.gs.rp[0] = i;
                    }

                    let d = distance.wrapping_sub(self.between(p, reference, self.gs.pv));

                    self.shift(1, i, d, true)?;
                }
                0xe0..=0xff => {
                    // MIRP
                    top -= 2;

                    let i = self.stack[top];
                    let mut cvt = self.single_width(self.cvt_at(self.stack[top + 1]));

                    if self.gs.zp[1] == 0 {
                        return Err("unimplemented twilight point adjustment");
                    }

                    let rp0 = self.gs.rp[0];
                    let old =
                        self.between(self.point(1, UNHINTED, i)?, self.point(0, UNHINTED, rp0)?, self.gs.dv);
                    let cur =
                        self.between(self.point(1, CURRENT, i)?, self.point(0, CURRENT, rp0)?, self.gs.pv);
                    if self.gs.auto_flip && old ^ cvt < 0 {
                        cvt = -cvt;
                    }

                    let mut distance = cvt;

                    if op & 0x04 != 0 {
                        if self.gs.zp[0] == self.gs.zp[1]
                            && cvt.wrapping_sub(old).wrapping_abs() > self.gs.cut_in
                        {
                            distance = old;
                        }

                        distance = self.gs.round(distance);
                    }

                    if op & 0x08 != 0 {
                        distance = self.min_distance(old, distance);
                    }

                    self.gs.rp[1] = rp0;
                    self.gs.rp[2] = i;

                    if op & 0x10 != 0 {
                        self.gs.rp[0] = i;
                    }

                    self.shift(1, i, distance.wrapping_sub(cur), true)?;
                }
                _ => return Err("unrecognized instruction"),
            }

            pc += 1;
        }

        Ok(())
    }

    fn delta(&mut self, op: u8, top: &mut usize) -> Res<()> {
        *top -= 1;

        let n = self.stack[*top];
        if (*top as i64) < 2 * n as i64 {
            return Err(UNDERFLOW);
        }

        for _ in 0..n {
            *top -= 2;

            let (arg, target) = (self.stack[*top], self.stack[*top + 1]);
            let range = match op {
                0x71 | 0x74 => 16,
                0x72 | 0x75 => 32,
                _ => 0,
            };

            let ppem = ((arg & 0xf0) >> 4) + range + self.gs.delta_base;
            if self.scale.wrapping_add(1 << 5) >> 6 != ppem {
                continue;
            }

            let mut b = (arg & 0x0f) - 8;
            if b >= 0 {
                b += 1;
            }

            // Go: a shift of 32 or more gives a zero divisor and panics.
            let divisor = 1i32.checked_shl(self.gs.delta_shift as u32).ok_or("bad delta shift")?;
            b = b * 64 / divisor;

            if op >= 0x73 {
                let slot = usize::try_from(target).ok().and_then(|i| self.cvt.get_mut(i));
                let slot = slot.ok_or("index out of range")?;
                *slot = slot.wrapping_add(b);
            } else {
                self.shift(0, target, b, true)?;
            }
        }

        Ok(())
    }

    /// IUP: moves every untouched point to follow its touched neighbours.
    fn iup(&mut self, y: bool) -> Res<()> {
        let mask = if y { TOUCHED_Y } else { TOUCHED_X };
        let mut start = 0;
        for end in std::mem::take(&mut self.ends) {
            if end > self.zones[1][CURRENT].len() {
                return Err(OUT_OF_RANGE);
            }

            let touched: Vec<usize> =
                (start..end).filter(|&i| self.zones[1][CURRENT][i].flags & mask != 0).collect();
            if let (Some(&first), Some(&last)) = (touched.first(), touched.last()) {
                if first == last {
                    let [current, unhinted, _] = &mut self.zones[1];
                    let delta = axis(&current[first], y).wrapping_sub(axis(&unhinted[first], y));

                    for (i, p) in current.iter_mut().enumerate().take(end).skip(start) {
                        if i != first {
                            *axis_mut(p, y) = axis(p, y).wrapping_add(delta);
                        }
                    }
                } else {
                    for pair in touched.windows(2) {
                        self.interpolate(y, pair[0] + 1..pair[1], pair[0], pair[1])?;
                    }

                    self.interpolate(y, last + 1..end, last, first)?;

                    self.interpolate(y, start..first, last, first)?;
                }
            }

            self.ends.push(end);

            start = end;
        }

        Ok(())
    }

    fn interpolate(&mut self, y: bool, range: std::ops::Range<usize>, r1: usize, r2: usize) -> Res<()> {
        let [current, unhinted, in_units] = &mut self.zones[1];
        let (mut r1, mut r2) = (r1, r2);
        if axis(&in_units[r1], y) > axis(&in_units[r2], y) {
            (r1, r2) = (r2, r1);
        }

        let (ifu1, ifu2) = (axis(&in_units[r1], y), axis(&in_units[r2], y));
        let (unh1, unh2) = (axis(&unhinted[r1], y), axis(&unhinted[r2], y));
        let delta1 = axis(&current[r1], y).wrapping_sub(unh1);
        let delta2 = axis(&current[r2], y).wrapping_sub(unh2);
        let mut scale = None;
        for i in range {
            let xy = axis(&unhinted[i], y);
            *axis_mut(&mut current[i], y) = if xy <= unh1 {
                xy.wrapping_add(delta1)
            } else if ifu1 == ifu2 || xy >= unh2 {
                xy.wrapping_add(delta2)
            } else {
                let scale = match scale {
                    Some(s) => s,
                    None => {
                        let span = unh2.wrapping_add(delta2).wrapping_sub(unh1).wrapping_sub(delta1);
                        *scale.insert(mul_div(span as i64, 0x10000, (ifu2 - ifu1) as i64)?)
                    }
                };

                let n = axis(&in_units[i], y).wrapping_sub(ifu1) as i64 * scale;
                let n = if n >= 0 { n + 0x8000 } else { n - 0x8000 };

                unh1.wrapping_add(delta1).wrapping_add((n / 0x10000) as i32)
            };
        }

        Ok(())
    }
}

fn axis(p: &Point, y: bool) -> i32 {
    if y { p.y } else { p.x }
}

fn axis_mut(p: &mut Point, y: bool) -> &mut i32 {
    if y { &mut p.y } else { &mut p.x }
}

/// Negative targets end the program, as they fall out of Go's loop condition.
fn jump(pc: usize, by: i32) -> usize {
    usize::try_from(pc as i64 + by as i64).unwrap_or(usize::MAX)
}

/// From an IF, skips to just past its ELSE or EIF; from an ELSE, past its EIF.
fn skip_branch(program: &[u8], mut pc: usize, stop_at_else: bool) -> Res<usize> {
    let mut depth = 0;
    loop {
        pc += 1;
        match program.get(pc) {
            None => return Err("unbalanced IF or ELSE"),
            Some(0x58) => depth += 1,
            Some(0x1b) if depth == 0 && stop_at_else => return Ok(pc + 1),
            Some(0x1b) => {}
            Some(0x59) if depth == 0 => return Ok(pc + 1),
            Some(0x59) => depth -= 1,
            Some(_) => pc = skip_payload(program, pc)?,
        }
    }
}

/// Moves past the data that follows a push instruction.
fn skip_payload(program: &[u8], pc: usize) -> Res<usize> {
    let op = program[pc];
    Ok(match op {
        0x40 => pc + 1 + *program.get(pc + 1).ok_or(NO_DATA)? as usize,
        0x41 => pc + 1 + 2 * *program.get(pc + 1).ok_or(NO_DATA)? as usize,
        0xb0..=0xb7 => pc + (op - 0xaf) as usize,
        0xb8..=0xbf => pc + 2 * (op - 0xb7) as usize,
        _ => pc,
    })
}

/// How many stack elements an opcode needs.
fn pops(op: u8) -> usize {
    const LOW: [u8; 0x90] = [
        0, 0, 0, 0, 0, 0, 2, 2, 2, 2, 2, 2, 0, 0, 0, 5, 1, 1, 1, 1, 1, 1, 1, 1, 0, 0, 1, 0, 1, 1, 1,
        1, //
        1, 1, 0, 2, 0, 1, 1, 2, 0, 1, 2, 1, 1, 0, 1, 1, 0, 0, 0, 0, 1, 1, 1, 1, 1, 0, 2, 2, 0, 0, 2,
        2, //
        0, 0, 2, 1, 2, 1, 1, 1, 2, 2, 2, 0, 0, 0, 0, 0, 2, 2, 2, 2, 2, 2, 1, 1, 1, 0, 2, 2, 1, 1, 1,
        1, //
        2, 2, 2, 2, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 2, 1, 1, 1, 1, 1, 1, 1, 2, 2, 0, 0, 0, 0, 1,
        1, //
        0, 2, 2, 0, 0, 1, 2, 2, 1, 1, 3, 2, 2, 1, 2, 0,
    ];

    match op {
        0..=0x8f => LOW[op as usize] as usize,
        0x90..=0xbf => 0,
        0xc0..=0xdf => 1,
        _ => 2,
    }
}

/// The unit vector from `q` to `p`, optionally turned a quarter circle.
fn line(p: Point, q: Point, turn: bool) -> Vector {
    let (dx, dy) = (p.x.wrapping_sub(q.x) as i16, p.y.wrapping_sub(q.y) as i16);
    if dx == 0 && dy == 0 {
        X_AXIS
    } else if turn {
        normalize(dy.wrapping_neg(), dx)
    } else {
        normalize(dx, dy)
    }
}

fn normalize(x: i16, y: i16) -> Vector {
    let (x, y) = (x as f64, y as f64);
    let l = 16384.0 / x.hypot(y);
    let round = |v: f64| if v >= 0.0 { (v + 0.5) as i16 } else { (v - 0.5) as i16 };

    [round(x * l), round(y * l)]
}

/// x*y/z rounded to nearest, away from zero.
fn mul_div(x: i64, y: i64, z: i64) -> Res<i64> {
    let (mut xy, mut z) = (x.wrapping_mul(y), z);
    if z < 0 {
        (xy, z) = (-xy, -z);
    }

    if z == 0 {
        return Err("division by zero");
    }

    Ok(if xy >= 0 { (xy + z / 2) / z } else { (xy - z / 2) / z })
}

/// The dot product of (x, y) and q, with the rounding of C FreeType, which
/// works in 32-bit halves: ties round away from zero for negative results.
fn dot(x: i32, y: i32, q: Vector) -> i32 {
    let sum = x as i64 * q[0] as i64 + y as i64 * q[1] as i64;
    ((sum + (sum >> 63) + 0x2000) >> 14) as i32
}
