package badge

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/golang/freetype/truetype"
	"golang.org/x/image/math/fixed"
)

const (
	defaultFontSize = 11
	lineSpacing     = 1.2
)

// Generator renders badges in one font, at any size. It is safe for concurrent
// use.
type Generator struct {
	font       *truetype.Font
	fontFamily string
	ascent     float64 // in font units
	descent    float64 // in font units

	mu    sync.Mutex
	sizes map[fixed.Int26_6]*sizeMetrics // by scale, at most maxCachedSizes
}

// Params contains the parameters for badge generation
type Params struct {
	LeftText   string
	RightText  string
	Color      string
	TextColor  string  // white if empty
	FontSize   float64 // in points, 11 if not positive
	FontFamily string  // the family of the generator's font if empty
}

// Map of known font files to their proper CSS family names
var fontFamilyMap = map[string]string{
	"Verdana.ttf":             "Verdana,DejaVu Sans,sans-serif",
	"Verdana_Bold.ttf":        "Verdana Bold,DejaVu Sans,sans-serif",
	"Verdana_Bold_Italic.ttf": "Verdana Bold Italic,DejaVu Sans,sans-serif",
	"Arial.ttf":               "Arial,Helvetica,sans-serif",
	"Arial_Bold.ttf":          "Arial Bold,Helvetica,sans-serif",
	"Arial_Italic.ttf":        "Arial Italic,Helvetica,sans-serif",
	"Arial_Bold_Italic.ttf":   "Arial Bold Italic,Helvetica,sans-serif",
	"Courier_New.ttf":         "Courier New,Courier,monospace",
	"JetbrainsMono.ttf":       "JetBrains Mono,Courier New,monospace",
}

// NewGenerator loads the font at fontPath and creates a badge generator for it
func NewGenerator(fontPath string) (*Generator, error) {
	fontData, err := os.ReadFile(fontPath)
	if err != nil {
		return nil, fmt.Errorf("unable to read font file: %w", err)
	}
	ttfFont, err := truetype.Parse(fontData)
	if err != nil {
		return nil, fmt.Errorf("unable to parse font: %w", err)
	}

	// The font's ascent and descent are only exposed through a Face. At a scale
	// of one font unit per 1/64 pixel, Metrics returns them unchanged.
	metrics := truetype.NewFace(ttfFont, &truetype.Options{
		Size:              float64(ttfFont.FUnitsPerEm()) / 64,
		DPI:               dpi,
		GlyphCacheEntries: 1,
	}).Metrics()

	return &Generator{
		font:       ttfFont,
		fontFamily: determineFontFamily(fontPath),
		ascent:     float64(metrics.Ascent),
		descent:    float64(metrics.Descent),
		sizes:      make(map[fixed.Int26_6]*sizeMetrics),
	}, nil
}

// determineFontFamily gets the font family name from the font file path
func determineFontFamily(fontPath string) string {
	// Extract font name from path
	filename := filepath.Base(fontPath)

	if family, exists := fontFamilyMap[filename]; exists {
		return family
	}

	// Default fallback: strip extension and use as family with fallbacks
	baseName := strings.TrimSuffix(filename, filepath.Ext(filename))
	return baseName + ",DejaVu Sans,Verdana,Geneva,sans-serif"
}

// Generate creates a badge with the given parameters and style
func (g *Generator) Generate(params Params, style string) ([]byte, error) {
	color, err := ValidateColor(params.Color)
	if err != nil {
		return nil, fmt.Errorf("invalid background color: %w", err)
	}
	textColor := "#fff"
	if params.TextColor != "" {
		textColor, err = ValidateColor(params.TextColor)
		if err != nil {
			return nil, fmt.Errorf("invalid text color: %w", err)
		}
	}
	tmpl, exists := templates[style]
	if !exists {
		return nil, fmt.Errorf("unknown badge style: %s", style)
	}
	fontFamily := params.FontFamily
	if fontFamily == "" {
		fontFamily = g.fontFamily
	}
	fontSize := params.FontSize
	if fontSize <= 0 {
		fontSize = defaultFontSize
	}

	// Padding grows with the text to keep the badge's proportions
	paddingH, paddingV := fontSize*0.75, fontSize*0.45
	if math.IsNaN(fontSize) {
		paddingH, paddingV = 8, 5
	}

	metrics := g.metricsFor(fontSize)
	textHeight := metrics.ascent + metrics.descent
	leftWidth := g.textWidth(metrics, params.LeftText) + (paddingH * 2)
	rightWidth := g.textWidth(metrics, params.RightText) + (paddingH * 2)
	// float64() keeps Go from fusing the multiplication into the addition, which
	// gives other last digits on some CPUs.
	height := float64(textHeight*lineSpacing) + (paddingV * 2)
	textY := paddingV + metrics.ascent + ((height - paddingV*2 - textHeight) / 2) // vertically centered

	return tmpl.render(map[string]string{
		"LeftText":    escaper.Replace(params.LeftText),
		"RightText":   escaper.Replace(params.RightText),
		"Color":       color,
		"TextColor":   textColor,
		"FontFamily":  escaper.Replace(fontFamily),
		"FontSize":    formatNumber(fontSize),
		"LeftWidth":   formatNumber(leftWidth),
		"RightWidth":  formatNumber(rightWidth),
		"TotalWidth":  formatNumber(leftWidth + rightWidth),
		"Height":      formatNumber(height),
		"Radius":      formatNumber(min(max(height*0.15, 2), 5)), // in proportion to the height
		"TextY":       formatNumber(textY),
		"ShadowTextY": formatNumber(textY - 1),
		"LeftTextX":   formatNumber(leftWidth / 2),
		"RightTextX":  formatNumber(leftWidth + (rightWidth / 2)),
		"CenterX":     formatNumber(rightWidth / 2),
	}), nil
}
