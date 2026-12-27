package utils

import (
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
	"pkg.jsn.cam/abacus/lib"

	"pkg.jsn.cam/abacus/lib/badge"
)

// generators holds one badge generator per font in lib.FontMap. They are loaded
// on first use. A failure is not remembered, so the next badge tries again.
var (
	generatorsMu sync.Mutex
	generators   = make(map[string]*badge.Generator)
)

// generatorFor returns the generator for a font, or for Verdana if the font is
// unknown.
func generatorFor(font string) (*badge.Generator, error) {
	key := font

	if _, ok := lib.FontMap[font]; !ok {
		key = "verdana" // user input must not become a map key
	}

	generatorsMu.Lock()
	defer generatorsMu.Unlock()

	if generator, ok := generators[key]; ok {
		return generator, nil
	}

	path, _, err := lib.GetFontFilePath(key)
	if err != nil {
		return nil, fmt.Errorf("font error: failed to find font '%s': %w", font, err)
	}

	generator, err := badge.NewGenerator(path)
	if err != nil {
		return nil, fmt.Errorf("badge generator error: failed to initialize badge generator: %w", err)
	}

	generators[key] = generator

	return generator, nil
}

func GenerateBadge(c *gin.Context, count int64) ([]byte, error) {
	bgColor := c.DefaultQuery("bgcolor", "007ec6")
	textColor := c.DefaultQuery("textcolor", "fff")
	text := c.DefaultQuery("text", "counter")
	style := strings.ToLower(c.DefaultQuery("style", "flat"))
	fontSizeStr := c.DefaultQuery("fontsize", "11")
	font := strings.ToLower(c.DefaultQuery("font", "verdana"))

	// Validate and parse background color
	bgColor, err := badge.ValidateColor(bgColor)
	if err != nil {
		return nil, err // Return validation error directly
	}

	// Validate and parse text color
	textColor, err = badge.ValidateColor(textColor)
	if err != nil {
		return nil, err // Return validation error directly
	}

	// Parse font size
	fontSize, err := strconv.ParseFloat(fontSizeStr, 64)
	if err != nil || fontSize <= 3 {
		fontSize = 11 // Fallback to default if invalid
	}

	generator, err := generatorFor(font)
	if err != nil {
		log.Printf("Error: Failed to get badge generator: %v", err)
		return nil, err
	}

	if badge.IsSimpleStyle(style) {
		text = "" // simple styles only show the count
	}
	switch style {
	case "flat", "flat-square", "plastic", "flat-simple", "flat-square-simple", "plastic-simple":
	default:
		fallback := "flat"

		if badge.IsSimpleStyle(style) {
			fallback = "flat-simple"
		}

		log.Printf("Unknown badge style '%s', defaulting to %s", style, fallback)
		style = fallback
	}

	return generator.Generate(badge.Params{
		LeftText:  text,
		RightText: strconv.FormatInt(count, 10),
		Color:     bgColor,
		TextColor: textColor,
		FontSize:  fontSize,
	}, style)
}
