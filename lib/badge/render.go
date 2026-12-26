package badge

import (
	"html/template"
	"strconv"
	"strings"
)

// field is a value that the templates in template.go refer to by name.
type field int

const (
	noField field = iota

	// Numbers
	fieldTotalWidth
	fieldHeight
	fieldRadius
	fieldLeftWidth
	fieldRightWidth
	fieldFontSize
	fieldLeftTextX
	fieldRightTextX
	fieldCenterX
	fieldTextY
	fieldShadowTextY

	// Texts
	fieldColor
	fieldTextColor
	fieldFontFamily
	fieldLeftText
	fieldRightText

	numFields
	firstText = fieldColor
)

var fieldsByName = map[string]field{
	"TotalWidth":  fieldTotalWidth,
	"Height":      fieldHeight,
	"Radius":      fieldRadius,
	"LeftWidth":   fieldLeftWidth,
	"RightWidth":  fieldRightWidth,
	"FontSize":    fieldFontSize,
	"LeftTextX":   fieldLeftTextX,
	"RightTextX":  fieldRightTextX,
	"CenterX":     fieldCenterX,
	"TextY":       fieldTextY,
	"ShadowTextY": fieldShadowTextY,
	"Color":       fieldColor,
	"TextColor":   fieldTextColor,
	"FontFamily":  fieldFontFamily,
	"LeftText":    fieldLeftText,
	"RightText":   fieldRightText,
}

// templateSources maps each badge style to its template.
var templateSources = map[string]string{
	"flat":               templateFlatStyle,
	"flat-square":        templateFlatSquareStyle,
	"plastic":            templatePlasticStyle,
	"flat-simple":        templateFlatSimpleStyle,
	"flat-square-simple": templateFlatSquareSimpleStyle,
	"plastic-simple":     templatePlasticSimpleStyle,
}

// Executing an html/template takes hundreds of allocations. The badge templates
// only insert values, so they are compiled once into the text between those
// values. Whether there is a left text is the only condition they can test.
var (
	templatesWithLeftText    = compileAll(true)
	templatesWithoutLeftText = compileAll(false)
)

func templateFor(style string, hasLeftText bool) (compiledTemplate, bool) {
	templates := templatesWithoutLeftText
	if hasLeftText {
		templates = templatesWithLeftText
	}
	t, ok := templates[style]
	return t, ok
}

// compiledTemplate is a template as a list of literal texts, each followed by
// the value of a field.
type compiledTemplate []segment

type segment struct {
	literal string
	field   field // noField at the end of the template
}

func compileAll(hasLeftText bool) map[string]compiledTemplate {
	compiled := make(map[string]compiledTemplate, len(templateSources))
	for style, source := range templateSources {
		compiled[style] = compile(source, hasLeftText)
	}
	return compiled
}

// compile executes a template once with a marked field name in place of each
// value, and splits the output at the marks. It panics if the template is
// invalid or uses an unknown field.
func compile(source string, hasLeftText bool) compiledTemplate {
	const mark = "@@"
	names := make(map[string]string, len(fieldsByName))
	for name := range fieldsByName {
		names[name] = mark + name + mark
	}
	if !hasLeftText {
		names["LeftText"] = ""
	}
	var out strings.Builder
	tmpl := template.Must(template.New("badge").Option("missingkey=error").Parse(source))
	if err := tmpl.Execute(&out, names); err != nil {
		panic(err)
	}

	// The parts are literal, name, literal, name, ..., literal.
	parts := strings.Split(out.String(), mark)
	var compiled compiledTemplate
	for i := 0; i+1 < len(parts); i += 2 {
		f, ok := fieldsByName[parts[i+1]]
		if !ok {
			panic("badge template contains " + mark)
		}
		compiled = append(compiled, segment{literal: parts[i], field: f})
	}
	return append(compiled, segment{literal: parts[len(parts)-1]})
}

// escaper escapes the same characters as html/template does in text and in
// quoted attributes.
var escaper = strings.NewReplacer(
	"\x00", "\uFFFD",
	`"`, "&#34;",
	"&", "&amp;",
	"'", "&#39;",
	"+", "&#43;",
	"<", "&lt;",
	">", "&gt;",
)

// render fills in the template. It gives the same bytes as executing the
// original with html/template.
func (t compiledTemplate) render(numbers *[numFields]float64, texts *[numFields]string) []byte {
	// Format each value once, as most are used several times. The array is large
	// enough for all but long texts, and stays on the stack.
	var array [512]byte
	buf := array[:0]
	var values [numFields][]byte
	for f := noField + 1; f < numFields; f++ {
		start := len(buf)
		if f < firstText {
			buf = appendNumber(buf, numbers[f])
		} else {
			buf = append(buf, escaper.Replace(texts[f])...)
		}
		values[f] = buf[start:]
	}

	size := 0
	for _, s := range t {
		size += len(s.literal) + len(values[s.field])
	}
	svg := make([]byte, 0, size)
	for _, s := range t {
		svg = append(svg, s.literal...)
		svg = append(svg, values[s.field]...)
	}
	return svg
}

// appendNumber formats a number like html/template, which also escapes the plus
// sign of an exponent.
func appendNumber(dst []byte, number float64) []byte {
	var array [32]byte
	for _, c := range strconv.AppendFloat(array[:0], number, 'g', -1, 64) {
		if c == '+' {
			dst = append(dst, "&#43;"...)
		} else {
			dst = append(dst, c)
		}
	}
	return dst
}
