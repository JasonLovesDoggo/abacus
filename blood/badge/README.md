# Abacus badges

This package has no host capabilities. The caller reads the ten trusted TTFs
in `assets/fonts` in ASCII filename order. Pass their bytes to
`badge.Badges.new(move fonts)` as a `Vec<Vec<u8>>`. Keep the renderer for
subsequent requests.

```blood
let b = badge.Badges.new(move fonts)?
let p = badge.Params { text: .Some("views"), font: .Some("arial") }
let svg = b.render(p, count)?
b.render_into(p, next_count, mut svg)?
```

Both render methods and the constructor fail with `badge.Error { text: str }`.
The result is `std.bytes.Bytes`. The `render_into` method clears the supplied
buffer and reuses its capacity. The six optional string parameters are
`bgcolor`, `textcolor`, `text`, `style`, `fontsize` and `font`. Omission
selects the Go default. An empty string is an explicit value. For arbitrary
query bytes, set `raw_text: .Some(move bytes)` with a `Vec<u8>`. It takes
precedence over `text`. Keep the response as bytes to preserve malformed UTF-8.

The route exposes nine font names. The tenth file, Verdana_Italic.ttf, is
loaded but the Go route maps an unknown font name to Verdana. Styles, hex
validation, template whitespace and escaping follow Go. Sizes above 512
fall back to 11 to bound the work. For NaN, Go uses the face's default
size of 12 and the generator's initial padding, and writes NaN in the SVG.

## Widths

The interpreter reads the original font tables and runs the font, control
value and glyph programs, including compound outlines. Only the hinted
advance is needed. No glyph is rasterized. The fixed 16,384-entry cache
distinguishes the font, 26.6 scale, character and first position in a run.
The latter matters because Go resets the twilight points between glyphs.
Non-ASCII characters mapping to the same glyph share an entry. A collision
replaces one entry. Every lookup verifies the full key. On a hint error
the renderer tries the question mark glyph, then zero. This also lets
Blood handle inputs that panic inside Go, such as Arial Bold at 3.01 with
label `&` and count 0. Font bytes themselves must come from this repository.

## Reproduce the checks

From the repository root, with Go 1.25, Python 3 and Blood 0.0.23 available,
run the following. The oracle calls `utils.GenerateBadge` directly with a Gin
test context. It starts no server. The matrix covers 9 fonts × 14 sizes ×
6 styles × 5 label/count pairs. The other suites exercise randomized queries,
Unicode blocks, long labels and unusual numeric inputs. Only the small fixture
belongs in Git.

```sh
export PATH="$HOME/.blood/bin:$PATH" BLOOD_JOBS=3 TESTING=true
tmp=$(mktemp -d)
go build -p 3 -o "$tmp/oracle" blood/badge/testdata/oracle.go
python3 blood/badge/testdata/cases.py small | "$tmp/oracle" > blood/badge/testdata/go.bin
for set in matrix 15000 glyphs edges; do
    python3 blood/badge/testdata/cases.py "$set" | GOMAXPROCS=2 "$tmp/oracle" > "$tmp/$set.bin"
done
cat "$tmp"/matrix.bin "$tmp"/15000.bin "$tmp"/glyphs.bin "$tmp"/edges.bin blood/badge/testdata/go.bin > "$tmp/all.bin"
cd blood/badge
blood check
blood lint
blood test --show-output
BADGE_CASES="$tmp/all.bin" blood test --release --show-output -k 'Go SVG'
blood test --release -k 'arbitrary query' --seeds 256
```

Each binary record contains a little-endian i64 count, six length-prefixed
fields in oracle order, a status byte and a length-prefixed reply. Lengths
are little-endian u32 with 0xffffffff for absent. A status of 0 means SVG,
1 means validation error and 2 means Go panicked. The test still renders
those last cases and reports them separately from byte comparisons.
Run test commands sequentially because Blood records one active test run
per workspace.

## Performance

From this directory run `python3 measure.py`. It builds a temporary release
consumer with the same capability-free package. Five interleaved rounds use
process CPU time (user plus system via wait4) and peak RSS from the child.
The load scenario includes reading the ten files and constructing the
renderer 50 times. Each render scenario changes the count 250,000 times
and checks for zero heap allocations after warming the glyphs. The timing
includes process startup, reading the fonts and warmup. The separate
`blood bench --samples 5 --warmup-ms 30 --min-ms 30` measures SVG writing
alone because Blood benchmarks cannot read the fonts.

## Credits

The font loader, glyph handling and interpreter adapt golang/freetype
revision e2365dfdc4a0. Copyright 2010, 2012 The Freetype-Go Authors.
Portions of this software are copyright © 1996–2006 The FreeType Project
(www.freetype.org). All rights reserved. See [the FreeType license](FTL.txt).
