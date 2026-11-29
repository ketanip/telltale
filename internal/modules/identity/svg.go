package identity

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
)

// SVG sanitising for branding images (D25). The approach is an allowlist: only known drawing elements are
// kept (an unknown element is dropped with everything inside it), event handlers and external references are
// removed, and the document is re-serialised from tokens so nothing the parser did not understand survives.
// What is removed: script, style, foreignObject, animation (animate, set, …), iframe/embed/object/image, any
// on* attribute, href/xlink:href that is not a same-document "#id" link, url(...) that is not url(#id),
// javascript:/vbscript:/data: values anywhere, DOCTYPE/entities, processing instructions, comments and
// editor namespaces (inkscape, sodipodi, …). Serve the result with `Content-Security-Policy: default-src
// 'none'; style-src 'unsafe-inline'` and `X-Content-Type-Options: nosniff` as a second line of defence.

const (
	svgNS   = "http://www.w3.org/2000/svg"
	xlinkNS = "http://www.w3.org/1999/xlink"
)

var svgElements = map[string]bool{
	"svg": true, "g": true, "path": true, "rect": true, "circle": true, "ellipse": true, "line": true,
	"polyline": true, "polygon": true, "text": true, "tspan": true, "textPath": true, "defs": true,
	"linearGradient": true, "radialGradient": true, "stop": true, "clipPath": true, "mask": true, "title": true,
	"desc": true, "use": true, "symbol": true, "pattern": true, "marker": true, "filter": true,
	"feGaussianBlur": true, "feOffset": true, "feBlend": true, "feColorMatrix": true, "feComposite": true,
	"feFlood": true, "feMerge": true, "feMergeNode": true, "feMorphology": true, "feDropShadow": true,
}

const (
	maxSVGDepth    = 64
	maxSVGElements = 20000
)

// ErrBadImage is returned for an image that is not an accepted PNG, ICO or SVG.
var ErrBadImage = errors.New("identity: image must be PNG, ICO or SVG")

// SanitizeSVG parses an SVG document and returns a cleaned copy. It fails for anything that is not
// well-formed UTF-8 XML with an <svg> root.
func SanitizeSVG(in []byte) ([]byte, error) {
	d := xml.NewDecoder(bytes.NewReader(in))
	d.Strict = true
	var out bytes.Buffer
	var stack []string // open kept elements, raw names
	skip := 0          // depth inside a dropped element
	root := false
	elements := 0
	for {
		tok, err := d.RawToken()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: SVG is not valid XML: %v", ErrBadImage, err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			elements++
			if elements > maxSVGElements || len(stack)+skip >= maxSVGDepth {
				return nil, fmt.Errorf("%w: SVG is too complex", ErrBadImage)
			}
			name := rawName(t.Name)
			if !root {
				if t.Name.Space != "" || t.Name.Local != "svg" {
					return nil, fmt.Errorf("%w: the root element must be <svg>", ErrBadImage)
				}
				root = true
			}
			if skip > 0 || t.Name.Space != "" || !svgElements[t.Name.Local] {
				skip++
				continue
			}
			out.WriteByte('<')
			out.WriteString(name)
			hasNS := false
			for _, a := range t.Attr {
				if !keepSVGAttr(a) {
					continue
				}
				if a.Name.Space == "" && a.Name.Local == "xmlns" {
					hasNS = true
				}
				out.WriteByte(' ')
				out.WriteString(rawName(a.Name))
				out.WriteString(`="`)
				_ = xml.EscapeText(&out, []byte(a.Value))
				out.WriteByte('"')
			}
			if len(stack) == 0 && !hasNS {
				out.WriteString(` xmlns="` + svgNS + `"`)
			}
			out.WriteByte('>')
			stack = append(stack, name)
		case xml.EndElement:
			if skip > 0 {
				skip--
				continue
			}
			if len(stack) == 0 || stack[len(stack)-1] != rawName(t.Name) {
				return nil, fmt.Errorf("%w: SVG has mismatched tags", ErrBadImage)
			}
			out.WriteString("</" + stack[len(stack)-1] + ">")
			stack = stack[:len(stack)-1]
		case xml.CharData:
			if skip > 0 || len(stack) == 0 {
				continue
			}
			_ = xml.EscapeText(&out, t)
		case xml.Comment, xml.ProcInst, xml.Directive:
			// dropped: comments, <?xml …?>, <!DOCTYPE …> (with any entity declarations)
		}
	}
	if !root || len(stack) != 0 || skip != 0 {
		return nil, fmt.Errorf("%w: SVG is incomplete", ErrBadImage)
	}
	return out.Bytes(), nil
}

func rawName(n xml.Name) string {
	if n.Space == "" {
		return n.Local
	}
	return n.Space + ":" + n.Local
}

// keepSVGAttr decides one attribute. RawToken leaves prefixes untranslated, so Name.Space is the prefix.
func keepSVGAttr(a xml.Attr) bool {
	local := strings.ToLower(a.Name.Local)
	val := compactLower(a.Value)
	switch a.Name.Space {
	case "":
		if local == "xmlns" {
			return a.Value == svgNS
		}
		if strings.HasPrefix(local, "on") {
			return false
		}
	case "xmlns":
		return local == "xlink" && a.Value == xlinkNS
	case "xlink":
		if local != "href" && local != "title" {
			return false
		}
	case "xml":
		return local == "space" || local == "lang"
	default:
		return false // editor and unknown namespaces
	}
	if local == "href" && !strings.HasPrefix(val, "#") {
		return false
	}
	for _, bad := range []string{"javascript:", "vbscript:", "data:", "@import", "expression(", "behavior:", "-moz-binding"} {
		if strings.Contains(val, bad) {
			return false
		}
	}
	// Every url(...) must point inside the document: url(#id), optionally quoted.
	for rest := val; ; {
		i := strings.Index(rest, "url(")
		if i < 0 {
			break
		}
		rest = strings.TrimLeft(rest[i+4:], `"'`)
		if !strings.HasPrefix(rest, "#") {
			return false
		}
	}
	return true
}

// compactLower lower-cases s and removes whitespace and control characters, so "java\tscript:" and
// "JaVaScRiPt :" are recognised.
func compactLower(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return -1
		}
		return unicode.ToLower(r)
	}, s)
}
