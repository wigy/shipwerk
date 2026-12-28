package manifest

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// MaxIcon bounds an icon's size in bytes.
const MaxIcon = 8 << 10

// IconGuide asks an agent that replies with JSON to draw the project's icon.
const IconGuide = `# Icon

The project has no icon yet. Add one more field to your JSON reply, "icon": an SVG document, as a string, that shows what the project is about at a glance.

- It is shown at 34 pixels: one bold, simple motif on a filled rounded square that covers the canvas (<rect width="64" height="64" rx="14" .../>), with few colours and strong contrast. No text or letters.
- Start with <svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64"> and stay under 3000 characters.
- Use only g, path, rect, circle, ellipse, line, polyline, polygon, defs, linearGradient, radialGradient and stop, with presentation attributes (fill, stroke and so on). No style, script, image, use, links or comments.
- Use single quotes for the SVG's attributes, so that they need no escaping in JSON.
`

var (
	iconElements = set("svg g path rect circle ellipse line polyline polygon defs linearGradient radialGradient stop title")
	iconAttrs    = set(`xmlns viewBox width height id x y x1 y1 x2 y2 cx cy r rx ry fx fy d points transform
		fill fill-opacity fill-rule clip-rule opacity stroke stroke-width stroke-linecap stroke-linejoin stroke-miterlimit
		stroke-dasharray stroke-dashoffset stroke-opacity offset stop-color stop-opacity gradientUnits gradientTransform spreadMethod`)
	iconURL = regexp.MustCompile(`(?i)url\s*\(`)
	localID = regexp.MustCompile(`^url\(#[A-Za-z][\w-]*\)$`)
)

func set(words string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(words) {
		m[w] = true
	}
	return m
}

// CleanIcon checks that svg is a drawing and nothing more (only shapes and
// gradients: no scripts, styles, links or outside resources) and returns it
// trimmed. An icon may come from an agent or from a repository.
func CleanIcon(svg string) (string, error) {
	lines := strings.Split(strings.ReplaceAll(strings.TrimSpace(svg), "\r\n", "\n"), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(strings.ReplaceAll(l, "\t", "  "), " ")
	}
	svg = strings.Join(lines, "\n")
	if svg == "" {
		return "", errors.New("the icon is empty")
	}
	if len(svg) > MaxIcon {
		return "", fmt.Errorf("the icon is larger than %d bytes", MaxIcon)
	}
	dec := xml.NewDecoder(strings.NewReader(svg))
	depth, shapes, roots := 0, 0, 0
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", fmt.Errorf("the icon is not valid XML: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			name := t.Name.Local
			if t.Name.Space != "http://www.w3.org/2000/svg" || !iconElements[name] {
				return "", fmt.Errorf("the icon has the element %q, which icons may not use", name)
			}
			if depth == 0 {
				roots++
				if name != "svg" || roots > 1 {
					return "", errors.New("the icon must be one svg element")
				}
				if !hasAttr(t, "viewBox") {
					return "", errors.New("the icon's svg element has no viewBox")
				}
			}
			for _, a := range t.Attr {
				if a.Name.Space != "" || !iconAttrs[a.Name.Local] {
					return "", fmt.Errorf("the icon has the attribute %q, which icons may not use", a.Name.Local)
				}
				if iconURL.MatchString(a.Value) && !localID.MatchString(a.Value) {
					return "", errors.New("the icon refers to something outside itself")
				}
			}
			switch name {
			case "path", "rect", "circle", "ellipse", "line", "polyline", "polygon":
				shapes++
			}
			depth++
		case xml.EndElement:
			depth--
		case xml.CharData:
			if depth == 0 && strings.TrimSpace(string(t)) != "" {
				return "", errors.New("the icon has text around its svg element")
			}
		case xml.Directive, xml.ProcInst:
			return "", errors.New("the icon must start with its svg element")
		}
	}
	if shapes == 0 {
		return "", errors.New("the icon draws nothing")
	}
	return svg, nil
}

func hasAttr(e xml.StartElement, name string) bool {
	for _, a := range e.Attr {
		if a.Name.Space == "" && a.Name.Local == name {
			return true
		}
	}
	return false
}
