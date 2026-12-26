package badge

import (
	"bytes"
	"fmt"
	"html/template"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/golang/freetype/truetype"
	"golang.org/x/image/font"
	"golang.org/x/image/math/fixed"
)

func shippedFonts(t *testing.T) map[string]*Generator {
	t.Helper()
	paths, err := filepath.Glob("../../assets/fonts/*.ttf")
	if err != nil || len(paths) == 0 {
		t.Fatalf("no fonts found: %v", err)
	}
	fonts := make(map[string]*Generator)
	for _, path := range paths {
		if fonts[filepath.Base(path)], err = NewGenerator(path); err != nil {
			t.Fatal(err)
		}
	}
	return fonts
}

// htmlTemplateBadge renders a badge the plain way: it measures every glyph
// again and executes the html/template.
func htmlTemplateBadge(t *testing.T, g *Generator, p Params, style string) []byte {
	size, paddingH, paddingV := p.FontSize, p.FontSize*0.75, p.FontSize*0.45
	if math.IsNaN(size) {
		size, paddingH, paddingV = 12, 8, 5
	}
	scale := fixed.Int26_6(0.5 + (size * 72 * 64 / 72))
	width := func(text string) float64 {
		var glyph truetype.GlyphBuf
		var sum fixed.Int26_6
		for _, r := range text {
			err := glyph.Load(g.font, scale, g.font.Index(r), font.HintingFull)
			if err != nil { // the hinter fails on some glyphs at small sizes
				err = glyph.Load(g.font, scale, g.font.Index('?'), font.HintingFull)
			}
			if err == nil {
				sum += glyph.AdvanceWidth
			}
		}
		return float64(sum) / 64
	}
	pixels := func(units float64) float64 {
		return float64(fixed.Int26_6(math.Ceil(float64(scale)*units/float64(g.font.FUnitsPerEm())))) / 64
	}
	ascent, textHeight := pixels(g.ascent), pixels(g.ascent)+pixels(g.descent)
	left, right := width(p.LeftText)+(paddingH*2), width(p.RightText)+(paddingH*2)
	height := textHeight*1.2 + (paddingV * 2)
	textY := paddingV + ascent + ((height - paddingV*2 - textHeight) / 2)
	radius := height * 0.15
	if radius < 2 {
		radius = 2
	} else if radius > 5 {
		radius = 5
	}

	var out bytes.Buffer
	err := template.Must(template.New("").Option("missingkey=error").Parse(templateSources[style])).Execute(&out, map[string]any{
		"LeftText": p.LeftText, "RightText": p.RightText,
		"Color": p.Color, "TextColor": p.TextColor,
		"FontFamily": g.fontFamily, "FontSize": p.FontSize,
		"LeftWidth": left, "RightWidth": right, "TotalWidth": left + right,
		"Height": height, "Radius": radius,
		"TextY": textY, "ShadowTextY": textY - 1,
		"LeftTextX": left / 2, "RightTextX": left + (right / 2), "CenterX": right / 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestGenerateMatchesHTMLTemplate(t *testing.T) {
	texts := []string{
		"counter", "", " ", `a<b> & "c" 'd'+e`, "&amp;&#43;", "</text><script>", "nul\x00tab\tnl\n",
		"žluťoučký Привет", "訪問 👋 e\u0301 \u202e", "bad\xff\xc3utf8", "\ufdd0\uffff", "@@LeftText@@ {{.Color}}",
		strings.Repeat("long text ", 60),
	}
	counts := []int64{0, 7, 42, 1234567, -1, -987654321, math.MaxInt64, math.MinInt64}
	// At the smallest sizes freetype's hinter panics on some glyphs, which must
	// not affect badges without those glyphs.
	sizes := []float64{3.01, 4, 5.5, 7.3, 11, 11.3, 13.333333333333334, 20, 64, 1000, 123456, 1e6, 1e21, 1e300, math.NaN(), math.Inf(1)}

	render := func(f func() []byte) (out string) {
		defer func() {
			if r := recover(); r != nil {
				out = fmt.Sprint("panic: ", r)
			}
		}()
		return string(f())
	}
	styles := slices.Sorted(maps.Keys(templateSources))
	for name, g := range shippedFonts(t) {
		for i := range len(texts) * len(sizes) {
			style := styles[i%len(styles)]
			p := Params{
				LeftText:  texts[i%len(texts)],
				RightText: strconv.FormatInt(counts[i%len(counts)], 10),
				Color:     "#007ec6",
				TextColor: "#FFF",
				FontSize:  sizes[i/len(texts)],
			}
			want := render(func() []byte { return htmlTemplateBadge(t, g, p, style) })
			got := render(func() []byte {
				svg, err := g.Generate(p, style)
				if err != nil {
					t.Error(err)
				}
				return svg
			})
			if got != want {
				t.Errorf("%s, %s, %+v:\ngot  %q\nwant %q", name, style, p, got, want)
			}
		}
	}
}

func TestSizeCacheIsBounded(t *testing.T) {
	g, err := NewGenerator("../../assets/fonts/Verdana.ttf")
	if err != nil {
		t.Fatal(err)
	}
	for i := range 10 * maxCachedSizes {
		g.metricsFor(20 + float64(i))
		g.metricsFor(math.NaN())
		if len(g.sizes) > maxCachedSizes {
			t.Fatalf("%d sizes cached, want at most %d", len(g.sizes), maxCachedSizes)
		}
	}
	if m := g.metricsFor(11); g.metricsFor(11) != m {
		t.Error("a common size is not cached once the cache has been filled with odd ones")
	}
}
