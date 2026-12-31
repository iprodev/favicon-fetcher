package svg

import (
	"bytes"
	"encoding/xml"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
)

// The engine has no text support, because that would double its size, and icons
// only use text for a letter or two. So <text> is turned into the outlines of
// its letters here, in the Go fonts. They have Latin, Greek and Cyrillic
// letters, but no emoji.

var (
	regular = sync.OnceValue(func() *sfnt.Font { return mustParse(goregular.TTF) })
	bold    = sync.OnceValue(func() *sfnt.Font { return mustParse(gobold.TTF) })
)

func mustParse(ttf []byte) *sfnt.Font {
	f, err := sfnt.Parse(ttf)
	if err != nil {
		panic(err) // the fonts are part of the program
	}
	return f
}

// textStyle is the part of a style that decides where letters go.
type textStyle struct {
	size     float64
	bold     bool
	anchor   string
	baseline string
}

// span is a run of letters with one style.
type span struct {
	groups []string // attributes of the <text> and <tspan> elements around it
	path   []byte
}

type outliner struct {
	width, height float64 // of the drawing, for lengths in percent
	rules         []cssRule
	buf           sfnt.Buffer

	// Letters are placed from left to right and moved together afterwards,
	// because text-anchor needs their total width.
	x, y, advance float64
	anchor        string
	spans         []span
	groups        []string
	afterSpace    bool
	missing       bool // a character is not in the fonts
	out           bytes.Buffer
}

// outlineText replaces text by paths. It reports false if it cannot.
func outlineText(file []byte) ([]byte, bool) {
	o := &outliner{width: 100, height: 100}
	d := xml.NewDecoder(bytes.NewReader(file))
	d.Strict = false

	styles := []textStyle{{size: 16}}
	copied, inCSS := 0, false
	for {
		start := int(d.InputOffset())
		token, err := d.RawToken()
		if err == io.EOF && len(styles) == 1 {
			o.out.Write(file[copied:])
			return o.out.Bytes(), !o.missing
		}
		if err != nil {
			return nil, false
		}
		switch t := token.(type) {
		case xml.StartElement:
			if len(styles) == 1 {
				o.setViewport(t)
			}
			style, attrs := o.styleOf(t, styles[len(styles)-1])
			styles = append(styles, style)
			inCSS = t.Name.Local == "style"
			if t.Name.Local == "text" && len(o.groups) == 0 {
				o.out.Write(file[copied:start])
				o.x, o.y, o.afterSpace = 0, 0, true
			} else if len(o.groups) == 0 {
				continue
			}
			o.groups = append(o.groups, attrs)
			o.move(t, style)
		case xml.EndElement:
			if len(styles) == 1 {
				return nil, false
			}
			styles, inCSS = styles[:len(styles)-1], false
			if n := len(o.groups); n > 0 {
				o.groups = o.groups[:n-1]
				if n == 1 {
					o.flush()
					copied = int(d.InputOffset())
				}
			}
		case xml.CharData:
			if inCSS {
				o.rules = append(o.rules, parseCSS(string(t))...)
			} else if len(o.groups) > 0 {
				o.write(string(t), styles[len(styles)-1])
			}
		}
	}
}

func (o *outliner) setViewport(root xml.StartElement) {
	if box := strings.FieldsFunc(attr(root, "viewBox"), isSeparator); len(box) == 4 {
		o.width, o.height = length(box[2], 0, 0), length(box[3], 0, 0)
		return
	}
	if w, h := length(attr(root, "width"), 16, 100), length(attr(root, "height"), 16, 100); w > 0 && h > 0 {
		o.width, o.height = w, h
	}
}

func isSeparator(r rune) bool { return r == ',' || unicode.IsSpace(r) }

// move applies the x, y, dx and dy attributes, of which it uses the first value.
func (o *outliner) move(t xml.StartElement, s textStyle) {
	first := func(name string) string {
		if v := strings.FieldsFunc(attr(t, name), isSeparator); len(v) > 0 {
			return v[0]
		}
		return ""
	}
	x, y := first("x"), first("y")
	if x != "" || y != "" {
		o.flush()
	}
	if x != "" {
		o.x = length(x, s.size, o.width)
	}
	if y != "" {
		o.y = length(y, s.size, o.height)
	}
	o.advance += length(first("dx"), s.size, o.width)
	o.y += length(first("dy"), s.size, o.height)
}

// write places the letters of s.
func (o *outliner) write(s string, style textStyle) {
	f := regular()
	if style.bold {
		f = bold()
	}
	em := fixed.Int26_6(f.UnitsPerEm())
	scale := style.size / float64(em)
	base := o.y + scale*baseline(f, &o.buf, style.baseline)
	if len(o.spans) == 0 {
		o.anchor = style.anchor
	}

	var path []byte
	for _, r := range s {
		if unicode.IsSpace(r) {
			if o.afterSpace {
				continue
			}
			r = ' '
		}
		o.afterSpace = r == ' '
		glyph, err := f.GlyphIndex(&o.buf, r)
		if err != nil || glyph == 0 {
			o.missing = true
			continue
		}
		outline, err := f.LoadGlyph(&o.buf, glyph, em, nil)
		if err == nil {
			path = appendOutline(path, outline, o.x+o.advance, base, scale)
		}
		if width, err := f.GlyphAdvance(&o.buf, glyph, em, font.HintingNone); err == nil {
			o.advance += scale * float64(width)
		}
	}
	if len(path) > 0 {
		o.spans = append(o.spans, span{slices.Clone(o.groups), path})
	}
}

// baseline returns how far below the given y the letters stand, in font units.
func baseline(f *sfnt.Font, buf *sfnt.Buffer, name string) float64 {
	m, err := f.Metrics(buf, fixed.Int26_6(f.UnitsPerEm()), font.HintingNone)
	if err != nil {
		return 0
	}
	switch name {
	case "middle":
		return float64(m.XHeight) / 2
	case "central":
		return float64(m.Ascent-m.Descent) / 2
	case "hanging":
		return float64(m.CapHeight)
	case "text-before-edge", "text-top":
		return float64(m.Ascent)
	case "text-after-edge", "text-bottom", "ideographic":
		return -float64(m.Descent)
	}
	return 0
}

func appendOutline(path []byte, outline sfnt.Segments, x, y, scale float64) []byte {
	for _, s := range outline {
		path = append(path, "MLQC"[s.Op])
		for i := range []int{1, 1, 2, 3}[s.Op] {
			path = strconv.AppendFloat(append(path, ' '), x+scale*float64(s.Args[i].X), 'g', 6, 64)
			path = strconv.AppendFloat(append(path, ' '), y+scale*float64(s.Args[i].Y), 'g', 6, 64)
		}
	}
	return path
}

// flush writes the letters placed so far, moved as text-anchor says.
func (o *outliner) flush() {
	shift := 0.0
	switch o.anchor {
	case "middle":
		shift = -o.advance / 2
	case "end":
		shift = -o.advance
	}
	for _, s := range o.spans {
		for _, attrs := range s.groups {
			o.out.WriteString("<g" + attrs + ">")
		}
		o.out.WriteString(`<path transform="translate(` + strconv.FormatFloat(shift, 'g', 6, 64) + `)" d="`)
		o.out.Write(s.path)
		o.out.WriteString(`"/>` + strings.Repeat("</g>", len(s.groups)))
	}
	o.spans, o.x, o.advance = nil, o.x+o.advance, 0
}

// styleOf returns the style of an element and the attributes that its letters keep.
func (o *outliner) styleOf(t xml.StartElement, parent textStyle) (textStyle, string) {
	s := parent
	s.baseline = strings.TrimSpace(s.baseline)
	var attrs, tagRules strings.Builder
	for _, a := range t.Attr {
		s.set(a.Name.Local, a.Value, parent)
		switch a.Name.Local {
		case "x", "y", "dx", "dy", "rotate", "id", "style", "textLength", "lengthAdjust":
		default:
			if a.Name.Space == "" {
				writeAttr(&attrs, a.Name.Local, a.Value)
			}
		}
	}
	for _, r := range o.rules {
		if r.matches(t) {
			for _, p := range properties(r.style) {
				s.set(p[0], p[1], parent)
			}
			if r.selector == t.Name.Local {
				tagRules.WriteString(r.style + ";")
			}
		}
	}
	for _, p := range properties(attr(t, "style")) {
		s.set(p[0], p[1], parent)
	}
	if style := tagRules.String() + attr(t, "style"); style != "" {
		writeAttr(&attrs, "style", style)
	}
	return s, attrs.String()
}

func writeAttr(b *strings.Builder, name, value string) {
	b.WriteString(" " + name + `="`)
	_ = xml.EscapeText(b, []byte(value))
	b.WriteString(`"`)
}

var fontSize = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`[\d.]+(px|pt|em|rem|%)`) })

func (s *textStyle) set(name, value string, parent textStyle) {
	value = strings.TrimSpace(value)
	switch name {
	case "font-size":
		if v := length(value, parent.size, parent.size); v > 0 {
			s.size = v
		}
	case "font-weight":
		s.bold = isBold(value)
	case "font":
		s.bold = slices.ContainsFunc(strings.Fields(value), isBold)
		if v := length(fontSize().FindString(value), parent.size, parent.size); v > 0 {
			s.size = v
		}
	case "text-anchor":
		s.anchor = value
	case "dominant-baseline", "alignment-baseline":
		s.baseline = value
	}
}

func isBold(weight string) bool {
	n, _ := strconv.Atoi(weight)
	return weight == "bold" || weight == "bolder" || n >= 600
}

// length reads a CSS length. A percentage is a part of whole.
func length(s string, em, whole float64) float64 {
	unit := 1.0
	for _, u := range []struct {
		name string
		size float64
	}{{"px", 1}, {"pt", 4.0 / 3}, {"rem", 16}, {"em", em}, {"%", whole / 100}} {
		if rest, ok := strings.CutSuffix(strings.TrimSpace(s), u.name); ok {
			s, unit = rest, u.size
			break
		}
	}
	v, _ := strconv.ParseFloat(strings.TrimSpace(s), 64)
	return v * unit
}

func attr(t xml.StartElement, name string) string {
	for _, a := range t.Attr {
		if a.Name.Local == name && a.Name.Space == "" {
			return a.Value
		}
	}
	return ""
}

// cssRule is a rule with a simple selector, such as text, .label or #a.
type cssRule struct{ selector, style string }

var cssRules = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`([^{}]+)\{([^{}]*)\}`) })

func parseCSS(css string) (rules []cssRule) {
	for _, m := range cssRules().FindAllStringSubmatch(css, -1) {
		for selector := range strings.SplitSeq(m[1], ",") {
			rules = append(rules, cssRule{strings.TrimSpace(selector), strings.TrimSpace(m[2])})
		}
	}
	return rules
}

func (r cssRule) matches(t xml.StartElement) bool {
	name := strings.TrimPrefix(r.selector, t.Name.Local)
	if class, ok := strings.CutPrefix(name, "."); ok {
		return slices.Contains(strings.Fields(attr(t, "class")), class)
	}
	if id, ok := strings.CutPrefix(name, "#"); ok {
		return id == attr(t, "id")
	}
	return r.selector == t.Name.Local || r.selector == "*"
}

func properties(style string) (list [][2]string) {
	for p := range strings.SplitSeq(style, ";") {
		if name, value, ok := strings.Cut(p, ":"); ok {
			list = append(list, [2]string{strings.TrimSpace(name), strings.TrimSpace(value)})
		}
	}
	return list
}
