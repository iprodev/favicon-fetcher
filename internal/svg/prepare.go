package svg

import (
	"bytes"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// Is reports whether the file is an SVG document, going by its content.
func Is(file []byte) bool {
	return root(file) >= 0
}

// root returns the position of the <svg tag that starts the document, or -1.
func root(file []byte) int {
	rest := bytes.TrimPrefix(file, []byte("\ufeff"))
	for {
		rest = bytes.TrimLeft(rest, " \t\r\n")
		end := -1
		switch {
		case bytes.HasPrefix(rest, []byte("<?")):
			end = after(rest, "?>")
		case bytes.HasPrefix(rest, []byte("<!--")):
			end = after(rest, "-->")
		case len(rest) >= 9 && bytes.EqualFold(rest[:9], []byte("<!doctype")):
			if isName(bytes.TrimLeft(rest[9:], " \t\r\n")) {
				end = doctypeEnd(rest)
			}
		case bytes.HasPrefix(rest, []byte("<")) && isName(rest[1:]):
			return len(file) - len(rest)
		}
		if end < 0 {
			return -1
		}
		rest = rest[end:]
	}
}

// after returns the position right after mark, or -1.
func after(b []byte, mark string) int {
	i := bytes.Index(b, []byte(mark))
	if i < 0 {
		return -1
	}
	return i + len(mark)
}

// doctypeEnd returns the end of a doctype, which can hold declarations between
// square brackets.
func doctypeEnd(b []byte) int {
	end := after(b, ">")
	if open := bytes.IndexByte(b, '['); open < 0 || open > end {
		return end
	}
	closing := bytes.IndexByte(b, ']')
	if closing < 0 {
		return -1
	}
	if end = after(b[closing:], ">"); end < 0 {
		return -1
	}
	return closing + end
}

// isName reports whether b starts with the name svg, or with a prefix as in svg:svg.
func isName(b []byte) bool {
	end := bytes.IndexAny(b, " \t\r\n/>[")
	if end < 0 {
		return false
	}
	name := string(b[:end])
	return name == "svg" || strings.HasSuffix(name, ":svg")
}

// prepare makes small repairs that browsers make and the engine does not. It
// reports false if the file cannot be drawn.
func prepare(file []byte) ([]byte, bool) {
	file = bytes.TrimLeft(bytes.TrimPrefix(file, []byte("\ufeff")), " \t\r\n")
	file = bytes.ToValidUTF8(file, []byte("?"))
	if root(file) < 0 {
		return nil, false
	}
	file = declareNamespaces(file)
	if bytes.Contains(file, []byte("var(")) {
		if file = replaceVariables(file); len(file) > maxFile {
			return nil, false
		}
	}
	if bytes.Contains(file, []byte("color(")) {
		file = plainColors(file)
	}
	if bytes.Contains(file, []byte("<text")) {
		return outlineText(file)
	}
	return file, true
}

// declareNamespaces adds the namespaces that a file copied out of a web page
// usually lacks.
func declareNamespaces(file []byte) []byte {
	start := root(file)
	tag := file[start:]
	if end := bytes.IndexByte(tag, '>'); end >= 0 {
		tag = tag[:end]
	}
	var add string
	if bytes.HasPrefix(tag, []byte("<svg")) && !bytes.Contains(tag, []byte("xmlns=")) {
		add = ` xmlns="http://www.w3.org/2000/svg"`
	}
	if bytes.Contains(file, []byte("xlink:")) && !bytes.Contains(file, []byte("xmlns:xlink")) {
		add += ` xmlns:xlink="http://www.w3.org/1999/xlink"`
	}
	if add == "" {
		return file
	}
	name := start + bytes.IndexAny(tag, " \t\r\n/>")
	if name < start {
		name = start + len(tag)
	}
	return bytes.Join([][]byte{file[:name], []byte(add), file[name:]}, nil)
}

var (
	variable    = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`(--[\w-]+)\s*:\s*([^;{}<>"'&]+)`) })
	variableUse = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`var\(\s*(--[\w-]+)\s*(?:,((?:[^()]|\([^()]*\))*))?\)`)
	})
	darkMediaRule = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`@media[^{}]*dark[^{}]*\{(?:[^{}]*\{[^{}]*\})*[^{}]*\}`)
	})
)

// replaceVariables puts the values of CSS variables in their places. Icons that
// look different on light and on dark pages often use them, and the engine
// would draw everything black.
func replaceVariables(file []byte) []byte {
	values := map[string][]byte{}
	for _, m := range variable().FindAllSubmatch(darkMediaRule().ReplaceAll(file, nil), -1) {
		// Later values are for other themes. Long ones are not colors.
		if name := string(m[1]); values[name] == nil && len(m[2]) < 200 {
			values[name] = m[2]
		}
	}
	// A value can have variables, too.
	for i := 0; i < 5 && len(file) <= maxFile && bytes.Contains(file, []byte("var(")); i++ {
		file = variableUse().ReplaceAllFunc(file, func(use []byte) []byte {
			m := variableUse().FindSubmatch(use)
			if value, ok := values[string(m[1])]; ok {
				return value
			}
			return m[2]
		})
	}
	return file
}

var colorFunction = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`color\(\s*(display-p3|srgb)\s+([^\s/)]+)\s+([^\s/)]+)\s+([^\s/)]+)\s*(?:/\s*([^\s)]+)\s*)?\)`)
})

// plainColors turns color(display-p3 …), which Figma writes, into rgb(…). The
// engine would draw it black.
func plainColors(file []byte) []byte {
	return colorFunction().ReplaceAllFunc(file, func(match []byte) []byte {
		part := colorFunction().FindSubmatch(match)
		r, g, b := number(part[2]), number(part[3]), number(part[4])
		if string(part[1]) == "display-p3" {
			r, g, b = linear(r), linear(g), linear(b)
			r, g, b = curved(1.2249402*r-0.2249402*g),
				curved(-0.0420570*r+1.0420570*g),
				curved(-0.0196376*r-0.0786361*g+1.0982736*b)
		}
		out := fmt.Sprintf("rgb(%d,%d,%d", channel(r), channel(g), channel(b))
		if part[5] != nil {
			out = fmt.Sprintf("rgba%s,%g", out[3:], number(part[5]))
		}
		return []byte(out + ")")
	})
}

// number reads a CSS number or percentage. Anything else, such as none, is 0.
func number(b []byte) float64 {
	s, percent := strings.CutSuffix(string(b), "%")
	v, _ := strconv.ParseFloat(s, 64)
	if percent {
		v /= 100
	}
	return v
}

// linear and curved convert between sRGB values and amounts of light.
func linear(v float64) float64 {
	if v <= 0.04045 {
		return v / 12.92
	}
	return math.Pow((v+0.055)/1.055, 2.4)
}

func curved(v float64) float64 {
	if v <= 0.0031308 {
		return v * 12.92
	}
	return 1.055*math.Pow(v, 1/2.4) - 0.055
}

func channel(v float64) int {
	return int(math.Round(255 * min(max(v, 0), 1)))
}
