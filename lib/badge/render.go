package badge

import (
	"regexp"
	"strconv"
	"strings"
)

// badgeTemplate is a template from template.go, split at its placeholders:
// text, name, text, name, ..., text. Executing it with html/template for every
// badge would take hundreds of allocations.
type badgeTemplate struct {
	withLeftText    []string
	withoutLeftText []string
}

var templates = map[string]badgeTemplate{
	"flat":               parseTemplate(templateFlatStyle),
	"flat-square":        parseTemplate(templateFlatSquareStyle),
	"plastic":            parseTemplate(templatePlasticStyle),
	"flat-simple":        parseTemplate(templateFlatSimpleStyle),
	"flat-square-simple": parseTemplate(templateFlatSquareSimpleStyle),
	"plastic-simple":     parseTemplate(templatePlasticSimpleStyle),
}

func parseTemplate(source string) badgeTemplate {
	leftText := regexp.MustCompile(`(?s){{if ne .LeftText ""}}(.*?){{end}}`)
	braces := regexp.MustCompile(`{{\.|}}`)

	return badgeTemplate{
		withLeftText:    braces.Split(leftText.ReplaceAllString(source, "$1"), -1),
		withoutLeftText: braces.Split(leftText.ReplaceAllString(source, ""), -1),
	}
}

// render fills in the placeholders. The values must be escaped already.
func (t badgeTemplate) render(values map[string]string) []byte {
	parts := t.withLeftText

	if values["LeftText"] == "" {
		parts = t.withoutLeftText
	}

	svg := make([]byte, 0, 2048)
	for i, part := range parts {
		if i%2 == 1 {
			part = values[part]
		}

		svg = append(svg, part...)
	}

	return svg
}

// escaper escapes what html/template escapes in text and in quoted attributes.
var escaper = strings.NewReplacer(
	"\x00", "\uFFFD",
	`"`, "&#34;",
	"&", "&amp;",
	"'", "&#39;",
	"+", "&#43;",
	"<", "&lt;",
	">", "&gt;",
)

func formatNumber(number float64) string {
	return escaper.Replace(strconv.FormatFloat(number, 'g', -1, 64)) // 1e+06 has a plus
}
