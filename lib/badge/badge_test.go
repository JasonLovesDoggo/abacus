package badge

import (
	"encoding/xml"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/golang/freetype/truetype"
	"golang.org/x/image/font"
	"golang.org/x/image/math/fixed"
	"pkg.jsn.cam/abacus/lib"
)

func TestColorValidation(t *testing.T) {
	tests := []struct {
		color    string
		isValid  bool
		expected string
	}{
		{"007ec6", true, "#007ec6"},  // No # prefix, valid
		{"#007ec6", true, "#007ec6"}, // With # prefix, valid
		{"fff", true, "#fff"},        // Short form, no #, valid
		{"#fff", true, "#fff"},       // Short form, with #, valid
		{"#123456", true, "#123456"}, // Regular hex
		{"#f00", true, "#f00"},       // Short form red
		{"red", false, ""},           // Named color, invalid
		{"blue", false, ""},          // Named color, invalid
		{"", false, ""},              // Empty string
		{"#ff", false, ""},           // Too short
		{"#fffffff", false, ""},      // Too long
		{"123zzz", false, ""},        // Invalid characters
	}

	for _, test := range tests {
		formatted, err := ValidateColor(test.color)
		if test.isValid && err != nil {
			t.Errorf("ValidateColor(%s) returned error for valid color: %v", test.color, err)
		}
		if !test.isValid && err == nil {
			t.Errorf("ValidateColor(%s) did not return error for invalid color", test.color)
		}
		if test.isValid && formatted != test.expected {
			t.Errorf("ValidateColor(%s) produced %s, expected %s", test.color, formatted, test.expected)
		}
	}
}

// TestFontExistence verifies that all fonts referenced in the utility exist
func TestFontExistence(t *testing.T) {
	// Get current working directory
	execDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("Failed to get working directory: %v", err)
	}

	projectDir := filepath.Dir(filepath.Dir(execDir))

	// Check if the fonts directory exists
	fontsDir := filepath.Join(projectDir, "assets", "fonts")
	if _, err := os.Stat(fontsDir); os.IsNotExist(err) {
		t.Skip("Fonts directory doesn't exist, skipping font existence test")
		return
	}

	// Check each font file
	var missingFonts []string
	for fontName, fontFile := range lib.FontMap {
		fontPath := filepath.Join(fontsDir, fontFile.FileName)
		if _, err := os.Stat(fontPath); os.IsNotExist(err) {
			missingFonts = append(missingFonts, fontName+" ("+fontFile.FileName+")")
		}
	}

	if len(missingFonts) > 0 {
		t.Errorf("The following fonts are missing: %s", strings.Join(missingFonts, ", "))
	}
}

// TestColorErrorMessages tests the improved error messages for invalid colors
func TestColorErrorMessages(t *testing.T) {
	// Path to a test font
	wd, _ := os.Getwd()
	fontPath := filepath.Join(wd, "testdata", "Verdana.ttf")

	// Skip if font doesn't exist
	if _, err := os.Stat(fontPath); os.IsNotExist(err) {
		t.Skip("Test font not found, skipping test")
	}

	generator, err := NewGenerator(fontPath)
	if err != nil {
		t.Fatalf("Failed to create generator: %v", err)
	}

	// Test with invalid background color
	_, err = generator.Generate(Params{LeftText: "test", RightText: "123", Color: "xyz", TextColor: "fff"}, "flat")
	if err == nil {
		t.Error("Expected error for invalid background color but got none")
	} else {
		// Check that the error message includes the invalid color
		if !strings.Contains(err.Error(), "'xyz'") {
			t.Errorf("Error message doesn't mention the invalid color: %v", err)
		}
	}

	// Test with invalid text color
	_, err = generator.Generate(Params{LeftText: "test", RightText: "123", Color: "007ec6", TextColor: "xyz"}, "flat")
	if err == nil {
		t.Error("Expected error for invalid text color but got none")
	} else {
		// Check that the error message includes the invalid color
		if !strings.Contains(err.Error(), "'xyz'") {
			t.Errorf("Error message doesn't mention the invalid color: %v", err)
		}
	}
}

func TestGenerateEscapesBadgeText(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("Failed to get working directory: %v", err)
	}

	generator, err := NewGenerator(filepath.Join(wd, "testdata", "Verdana.ttf"))
	if err != nil {
		t.Fatalf("Failed to create generator: %v", err)
	}

	const (
		leftText  = `</text><script id="left">left</script><text>`
		rightText = `</text><script id="right">right</script><text>`
	)

	styles := []string{
		"flat",
		"flat-square",
		"plastic",
		"flat-simple",
		"flat-square-simple",
		"plastic-simple",
	}

	for _, style := range styles {
		t.Run(style, func(t *testing.T) {
			params := Params{
				LeftText:  leftText,
				RightText: rightText,
				Color:     "#007ec6",
				TextColor: "#fff",
				FontSize:  11,
			}
			if IsSimpleStyle(style) {
				params.LeftText = ""
			}

			svg, err := generator.Generate(params, style)
			if err != nil {
				t.Fatalf("Failed to generate %s badge: %v", style, err)
			}

			textValues := svgTextValues(t, svg)

			if !IsSimpleStyle(style) && !textValues[leftText] {
				t.Errorf("Left text was not rendered literally: %s", svg)
			}
			if !textValues[rightText] {
				t.Errorf("Right text was not rendered literally: %s", svg)
			}
		})
	}
}

func svgTextValues(t *testing.T, svg []byte) map[string]bool {
	t.Helper()

	values := make(map[string]bool)
	decoder := xml.NewDecoder(strings.NewReader(string(svg)))
	var value strings.Builder
	inText := false

	for {
		token, err := decoder.Token()
		if err == io.EOF {
			return values
		}
		if err != nil {
			t.Fatalf("Generated badge is invalid XML: %v", err)
		}

		switch token := token.(type) {
		case xml.StartElement:
			if token.Name.Local == "script" {
				t.Fatal("Generated badge contains an injected script element")
			}
			if token.Name.Local == "text" {
				inText = true
				value.Reset()
			}
		case xml.CharData:
			if inText {
				value.Write(token)
			}
		case xml.EndElement:
			if token.Name.Local == "text" {
				values[value.String()] = true
				inText = false
			}
		}
	}
}

// faceMetrics measures text with a truetype.Face.
func faceMetrics(g *Generator, size float64, text string) (width, ascent, descent float64) {
	face := truetype.NewFace(g.font, &truetype.Options{Size: size, DPI: dpi, Hinting: font.HintingFull})
	var sum fixed.Int26_6
	for _, r := range text {
		adv, ok := face.GlyphAdvance(r)
		if !ok {
			adv, _ = face.GlyphAdvance('?')
		}

		sum += adv
	}

	m := face.Metrics()

	return float64(sum) / 64, float64(m.Ascent) / 64, float64(m.Descent) / 64
}

func TestTextMetricsMatchFace(t *testing.T) {
	var ascii strings.Builder
	for r := ' '; r <= '~'; r++ {
		ascii.WriteRune(r)
	}

	texts := []string{"", "counter", "1234567", ascii.String(), "žluťoučký Привет 訪問 👋 e\u0301", "bad\xff\xc3utf8\x00"}

	fonts, err := filepath.Glob("../../assets/fonts/*.ttf")
	if err != nil || len(fonts) == 0 {
		t.Fatalf("no fonts found: %v", err)
	}

	for _, path := range fonts {
		g, err := NewGenerator(path)
		if err != nil {
			t.Fatal(err)
		}

		// Below 8pt freetype's hinter panics on some glyphs of some fonts.
		for _, size := range []float64{8, 9.5, 10, 11, 12, 13.37, 14, 16, 20, 24, 30, 48, 72, math.NaN()} {
			for _, text := range texts {
				m := g.metricsFor(size)
				width, ascent, descent := faceMetrics(g, size, text)
				if got := g.textWidth(m, text); got != width || m.ascent != ascent || m.descent != descent {
					t.Errorf("%s at %vpt, %q: got %v %v %v, want %v %v %v",
						filepath.Base(path), size, text,
						got, m.ascent, m.descent,
						width, ascent, descent)
				}
			}
		}
	}
}

func TestLargeFontSizeAllocation(t *testing.T) {
	// Measuring with a Face allocates over 200 MB here, and runs out of memory
	// at larger sizes.
	g, err := NewGenerator("../../assets/fonts/Verdana.ttf")
	if err != nil {
		t.Fatal(err)
	}

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err = g.Generate(Params{LeftText: "counter", RightText: "1234567", Color: "007ec6", FontSize: 300}, "flat")
	runtime.ReadMemStats(&after)

	if err != nil {
		t.Fatal(err)
	}

	if got := after.TotalAlloc - before.TotalAlloc; got > 1<<20 {
		t.Errorf("a 300pt badge allocated %d bytes, want at most 1 MiB", got)
	}
}
