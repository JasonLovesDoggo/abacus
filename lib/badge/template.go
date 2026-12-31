package badge

import "html/template"

var templates = map[string]*template.Template{
	"flat":               parse(templateFlatStyle),
	"flat-square":        parse(templateFlatSquareStyle),
	"plastic":            parse(templatePlasticStyle),
	"flat-simple":        parse(templateFlatSimpleStyle),
	"flat-square-simple": parse(templateFlatSquareSimpleStyle),
	"plastic-simple":     parse(templatePlasticSimpleStyle),
}

func parse(text string) *template.Template {
	return template.Must(template.New("badge").Funcs(template.FuncMap{"calcRadius": calcRadius}).Parse(text))
}

// calcRadius makes the corner radius 15% of the height, between 2 and 5.
func calcRadius(height float64) float64 {
	return min(max(height*0.15, 2), 5)
}

// Templates for different badge styles
const (
	// templateFlatStyle is the SVG template for flat style badges
	templateFlatStyle = `
<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" width="{{.TotalWidth}}" height="{{.Height}}">
  <linearGradient id="smooth" x2="0" y2="100%">
    <stop offset="0" stop-color="#bbb" stop-opacity=".1"/>
    <stop offset="1" stop-opacity=".1"/>
  </linearGradient>
  <mask id="round">
    <rect width="{{.TotalWidth}}" height="{{.Height}}" rx="{{calcRadius .Height}}" fill="#fff"/>
  </mask>
  <g mask="url(#round)">
    <rect width="{{.LeftWidth}}" height="{{.Height}}" fill="#555"/>
    <rect x="{{.LeftWidth}}" width="{{.RightWidth}}" height="{{.Height}}" fill="{{.Color}}"/>
    <rect width="{{.TotalWidth}}" height="{{.Height}}" fill="url(#smooth)"/>
  </g>
  <g fill="{{.TextColor}}" text-anchor="middle" font-family="{{.FontFamily}}" font-size="{{.FontSize}}">
    {{if ne .LeftText ""}}
      <text x="{{.LeftTextX}}" y="{{.ShadowTextY}}" fill="#010101" fill-opacity=".3">{{.LeftText}}</text>
      <text x="{{.LeftTextX}}" y="{{.TextY}}">{{.LeftText}}</text>
    {{end}}
    <text x="{{.RightTextX}}" y="{{.ShadowTextY}}" fill="#010101" fill-opacity=".3">{{.RightText}}</text>
    <text x="{{.RightTextX}}" y="{{.TextY}}">{{.RightText}}</text>
  </g>
</svg>
`

	// templateFlatSquareStyle is the SVG template for flat-square style badges
	templateFlatSquareStyle = `
<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" width="{{.TotalWidth}}" height="{{.Height}}">
  <g>
    <rect width="{{.LeftWidth}}" height="{{.Height}}" fill="#555"/>
    <rect x="{{.LeftWidth}}" width="{{.RightWidth}}" height="{{.Height}}" fill="{{.Color}}"/>
  </g>
  <g fill="{{.TextColor}}" text-anchor="middle" font-family="{{.FontFamily}}" font-size="{{.FontSize}}">
    {{if ne .LeftText ""}}
      <text x="{{.LeftTextX}}" y="{{.TextY}}">{{.LeftText}}</text>
    {{end}}
    <text x="{{.RightTextX}}" y="{{.TextY}}">{{.RightText}}</text>
  </g>
</svg>
`

	// templatePlasticStyle is the SVG template for plastic style badges
	templatePlasticStyle = `
<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" width="{{.TotalWidth}}" height="{{.Height}}">
  <linearGradient id="gradient" x2="0" y2="100%">
    <stop offset="0%" stop-color="#fff" stop-opacity=".7"/>
    <stop offset="100%" stop-opacity=".1"/>
  </linearGradient>
  <mask id="round">
    <rect width="{{.TotalWidth}}" height="{{.Height}}" rx="{{calcRadius .Height}}" fill="#fff"/>
  </mask>
  <g mask="url(#round)">
    <rect width="{{.LeftWidth}}" height="{{.Height}}" fill="#555"/>
    <rect x="{{.LeftWidth}}" width="{{.RightWidth}}" height="{{.Height}}" fill="{{.Color}}"/>
    <rect width="{{.TotalWidth}}" height="{{.Height}}" fill="url(#gradient)"/>
  </g>
  <g fill="{{.TextColor}}" text-anchor="middle" font-family="{{.FontFamily}}" font-size="{{.FontSize}}">
    {{if ne .LeftText ""}}
      <text x="{{.LeftTextX}}" y="{{.ShadowTextY}}" fill="#010101" fill-opacity=".3">{{.LeftText}}</text>
      <text x="{{.LeftTextX}}" y="{{.TextY}}">{{.LeftText}}</text>
    {{end}}
    <text x="{{.RightTextX}}" y="{{.ShadowTextY}}" fill="#010101" fill-opacity=".3">{{.RightText}}</text>
    <text x="{{.RightTextX}}" y="{{.TextY}}">{{.RightText}}</text>
  </g>
</svg>
`

	// templateFlatSimpleStyle is the SVG template for flat-simple style badges
	templateFlatSimpleStyle = `
<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" width="{{.RightWidth}}" height="{{.Height}}">
  <linearGradient id="smooth" x2="0" y2="100%">
    <stop offset="0" stop-color="#bbb" stop-opacity=".1"/>
    <stop offset="1" stop-opacity=".1"/>
  </linearGradient>
  <mask id="round">
    <rect width="{{.RightWidth}}" height="{{.Height}}" rx="{{calcRadius .Height}}" fill="#fff"/>
  </mask>
  <g mask="url(#round)">
    <rect width="{{.RightWidth}}" height="{{.Height}}" fill="{{.Color}}"/>
    <rect width="{{.RightWidth}}" height="{{.Height}}" fill="url(#smooth)"/>
  </g>
  <g fill="{{.TextColor}}" text-anchor="middle" font-family="{{.FontFamily}}" font-size="{{.FontSize}}">
    <text x="{{.CenterX}}" y="{{.ShadowTextY}}" fill="#010101" fill-opacity=".3">{{.RightText}}</text>
    <text x="{{.CenterX}}" y="{{.TextY}}">{{.RightText}}</text>
  </g>
</svg>
`

	// templateFlatSquareSimpleStyle is the SVG template for flat-square-simple style badges
	templateFlatSquareSimpleStyle = `
<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" width="{{.RightWidth}}" height="{{.Height}}">
  <g>
    <rect width="{{.RightWidth}}" height="{{.Height}}" fill="{{.Color}}"/>
  </g>
  <g fill="{{.TextColor}}" text-anchor="middle" font-family="{{.FontFamily}}" font-size="{{.FontSize}}">
    <text x="{{.CenterX}}" y="{{.TextY}}">{{.RightText}}</text>
  </g>
</svg>
`

	// templatePlasticSimpleStyle is the SVG template for plastic-simple style badges
	templatePlasticSimpleStyle = `
<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" width="{{.RightWidth}}" height="{{.Height}}">
  <linearGradient id="gradient" x2="0" y2="100%">
    <stop offset="0%" stop-color="#fff" stop-opacity=".7"/>
    <stop offset="100%" stop-opacity=".1"/>
  </linearGradient>
  <mask id="round">
    <rect width="{{.RightWidth}}" height="{{.Height}}" rx="{{calcRadius .Height}}" fill="#fff"/>
  </mask>
  <g mask="url(#round)">
    <rect width="{{.RightWidth}}" height="{{.Height}}" fill="{{.Color}}"/>
    <rect width="{{.RightWidth}}" height="{{.Height}}" fill="url(#gradient)"/>
  </g>
  <g fill="{{.TextColor}}" text-anchor="middle" font-family="{{.FontFamily}}" font-size="{{.FontSize}}">
    <text x="{{.CenterX}}" y="{{.ShadowTextY}}" fill="#010101" fill-opacity=".3">{{.RightText}}</text>
    <text x="{{.CenterX}}" y="{{.TextY}}">{{.RightText}}</text>
  </g>
</svg>
`
)
