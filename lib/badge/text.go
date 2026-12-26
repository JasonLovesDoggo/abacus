package badge

import (
	"math"
	"sync/atomic"
	"unicode/utf8"

	"github.com/golang/freetype/truetype"
	"golang.org/x/image/font"
	"golang.org/x/image/math/fixed"
)

const (
	dpi = 72

	// maxCachedSizes bounds the memory a font can use, because font sizes come
	// from the query string. One size takes about half a kilobyte.
	maxCachedSizes = 32
)

// sizeMetrics is what is needed to measure text in one font at one size.
type sizeMetrics struct {
	scale   fixed.Int26_6
	ascent  float64
	descent float64

	// advances holds the width of each ASCII character plus one, or zero if it
	// is not known yet. Widths are filled in as they are needed because freetype
	// panics on some characters at small sizes, and the others must still work.
	advances [utf8.RuneSelf]atomic.Int32
}

// metricsFor returns the metrics for a font size, from the cache if possible.
// Sizes are cached by scale: NaN would never be found by its own value.
func (g *Generator) metricsFor(fontSize float64) *sizeMetrics {
	if math.IsNaN(fontSize) {
		fontSize = 12 // what truetype.NewFace does
	}
	scale := fixed.Int26_6(0.5 + (fontSize * dpi * 64 / 72))

	g.mu.Lock()
	defer g.mu.Unlock()
	if m, ok := g.sizes[scale]; ok {
		return m
	}
	if len(g.sizes) >= maxCachedSizes {
		// Drop any one size. If it was a common one, its next badge adds it back.
		for old := range g.sizes {
			delete(g.sizes, old)
			break
		}
	}
	m := &sizeMetrics{
		scale:   scale,
		ascent:  g.scaleUp(g.ascent, scale),
		descent: g.scaleUp(g.descent, scale),
	}
	g.sizes[scale] = m
	return m
}

// scaleUp converts font units to pixels, rounded like truetype's Face.Metrics.
func (g *Generator) scaleUp(units float64, scale fixed.Int26_6) float64 {
	return float64(fixed.Int26_6(math.Ceil(float64(scale)*units/float64(g.font.FUnitsPerEm())))) / 64
}

// textWidth returns the width of text in pixels. It adds up the advances that a
// truetype.Face would give, without creating one: NewFace allocates bitmaps for
// 512 glyphs, which grow with the square of the font size and can exhaust
// memory.
func (g *Generator) textWidth(m *sizeMetrics, text string) float64 {
	var width fixed.Int26_6
	var glyph *truetype.GlyphBuf // only created for widths that are not cached
	cacheable := true
	for _, r := range text {
		if r < utf8.RuneSelf {
			if cached := m.advances[r].Load(); cached != 0 {
				width += fixed.Int26_6(cached - 1)
				continue
			}
		}
		if glyph == nil {
			glyph = new(truetype.GlyphBuf)
		}
		if glyph.Load(g.font, m.scale, g.font.Index(r), font.HintingFull) != nil {
			// At some scales, like those of overflowing font sizes, the font's
			// setup program fails. The first glyph of every text then fails too,
			// but later ones load, so widths depend on their place in the text.
			cacheable = false
			if glyph.Load(g.font, m.scale, g.font.Index('?'), font.HintingFull) != nil {
				continue
			}
		}
		width += glyph.AdvanceWidth
		if cacheable && r < utf8.RuneSelf {
			m.advances[r].Store(int32(glyph.AdvanceWidth) + 1)
		}
	}
	return float64(width) / 64
}
