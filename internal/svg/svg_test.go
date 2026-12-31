package svg

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const redSquare = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><rect width="10" height="10" fill="#f00"/></svg>`

func render(t testing.TB, file string, size int) *image.RGBA {
	t.Helper()
	img, err := Render(context.Background(), []byte(file), size)
	if err != nil {
		t.Fatalf("Render: %v\n%.200s", err, file)
	}
	return img
}

func near(a, b color.RGBA, tolerance int) bool {
	diff := func(x, y uint8) bool { d := int(x) - int(y); return d <= tolerance && -d <= tolerance }
	return diff(a.R, b.R) && diff(a.G, b.G) && diff(a.B, b.B) && diff(a.A, b.A)
}

func wantPixel(t *testing.T, img *image.RGBA, x, y int, want color.RGBA) {
	t.Helper()
	if got := img.RGBAAt(x, y); !near(got, want, 3) {
		t.Errorf("pixel %d,%d is %v, want %v", x, y, got, want)
	}
}

var (
	red         = color.RGBA{255, 0, 0, 255}
	blue        = color.RGBA{0, 0, 255, 255}
	transparent = color.RGBA{}
)

func TestRender(t *testing.T) {
	grey := color.RGBA{0x33, 0x33, 0x33, 255}
	wrapped := func(attrs, body string) string {
		return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10" ` + attrs + `>` + body + `</svg>`
	}
	square := func(attrs string) string { return `<rect width="10" height="10" ` + attrs + `/>` }

	tests := []struct {
		name, file string
		want       color.RGBA
	}{
		{"plain", redSquare, red},
		{"size without a viewBox", `<svg xmlns="http://www.w3.org/2000/svg" width="10" height="10"><rect width="10" height="10" fill="red"/></svg>`, red},
		{"no namespace", `<svg viewBox="0 0 10 10"><rect width="10" height="10" fill="red"/></svg>`, red},
		{"no xlink namespace", wrapped("", `<defs>`+square(`id="a" fill="red"`)+`</defs><use xlink:href="#a"/>`), red},
		{"namespace prefix", `<x:svg xmlns:x="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><x:rect width="10" height="10" fill="red"/></x:svg>`, red},
		{"byte order mark and blank lines", "\ufeff\n\n" + redSquare, red},
		{"declaration, comment and doctype", "<?xml version=\"1.0\"?>\n<!-- a > b -->\n<!DOCTYPE svg PUBLIC \"-//W3C//DTD SVG 1.1//EN\" \"x\">\n" + redSquare, red},
		{"entities, as Illustrator writes them", `<!DOCTYPE svg [<!ENTITY ns "http://www.w3.org/2000/svg">]>` + strings.Replace(redSquare, "http://www.w3.org/2000/svg", "&ns;", 1), red},
		{"broken text encoding in a comment", strings.Replace(redSquare, "<rect", "<!-- caf\xe9 --><rect", 1), red},
		{"currentColor", wrapped("", square(`fill="currentColor"`)), grey},
		{"currentColor with a color of its own", wrapped(`color="red"`, square(`fill="currentColor"`)), red},
		{"display-p3 color from Figma", wrapped("", square(`style="fill:#863bff;fill:color(display-p3 .5252 .23 1);fill-opacity:1"`)), color.RGBA{145, 53, 255, 255}},
		{"srgb color function", wrapped("", square(`fill="color(srgb 100% 0 0)"`)), red},
		{"variable", wrapped("", `<style>:root{--a:red;--b:blue}@media (prefers-color-scheme: dark){:root{--a:blue;--b:red}}</style>`+square(`fill="var(--a)"`)), red},
		{"variable for dark pages first", wrapped("", `<style>@media (prefers-color-scheme: dark) { :root { --a: blue } .x { fill: blue } } :root { --a: red }</style>`+square(`fill="var(--a)"`)), red},
		{"variable in a rule", wrapped("", `<style>:root{ --main-color : #f00 }rect{fill:var( --main-color )}</style>`+square("")), red},
		{"variable in a style", wrapped(`style="--a:red"`, square(`style="fill:var(--a)"`)), red},
		{"variable with another one inside", wrapped("", `<style>:root{--a:var(--b);--b:red}</style>`+square(`fill="var(--a)"`)), red},
		{"variable that is not set", wrapped("", square(`fill="var(--a, rgb(255, 0, 0))"`)), red},
		{"variable that is not set, twice", wrapped("", square(`fill="var(--a, var(--b, red))"`)), red},
		{"dark mode rule is not used", wrapped("", `<style>rect{fill:red}@media (prefers-color-scheme:dark){rect{fill:#fff}}</style>`+square("")), red},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wantPixel(t, render(t, tt.file, 32), 16, 16, tt.want)
		})
	}
}

func TestRenderGradient(t *testing.T) {
	img := render(t, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64">
  <defs><linearGradient id="g" x1="0%" y1="0%" x2="100%" y2="0%">
    <stop offset="0%" style="stop-color:#f00"/><stop offset="100%" style="stop-color:#00f"/>
  </linearGradient></defs>
  <rect width="64" height="64" fill="url(#g)"/></svg>`, 64)
	left, right := img.RGBAAt(2, 32), img.RGBAAt(61, 32)
	if left.R < 200 || left.B > 60 || right.B < 200 || right.R > 60 {
		t.Errorf("gradient runs from %v to %v, want red to blue", left, right)
	}
}

func TestRenderKeepsShape(t *testing.T) {
	img := render(t, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 200 50"><rect width="200" height="50" fill="#f00"/></svg>`, 64)
	wantPixel(t, img, 32, 4, transparent)
	wantPixel(t, img, 1, 32, red)
	wantPixel(t, img, 62, 32, red)
	wantPixel(t, img, 32, 59, transparent)
}

// Tools that turn a PNG into an SVG icon write files like this one.
func TestRenderEmbeddedPicture(t *testing.T) {
	var file bytes.Buffer
	picture := image.NewNRGBA(image.Rect(0, 0, 20, 20))
	for i := range picture.Pix {
		picture.Pix[i] = []byte{0, 0, 255, 255}[i%4]
	}
	if err := png.Encode(&file, picture); err != nil {
		t.Fatal(err)
	}
	img := render(t, fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" viewBox="0 0 20 20"><image width="20" height="20" xlink:href="data:image/png;base64,%s"/></svg>`,
		base64.StdEncoding.EncodeToString(file.Bytes())), 32)
	wantPixel(t, img, 16, 16, blue)
}

func TestRenderText(t *testing.T) {
	// ink returns the box around the red pixels of a 100 pixel drawing.
	ink := func(t *testing.T, body string) image.Rectangle {
		t.Helper()
		img := render(t, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100">`+body+`</svg>`, 100)
		var box image.Rectangle
		for y := range 100 {
			for x := range 100 {
				if c := img.RGBAAt(x, y); c.A > 128 && c.R > 128 && c.G < 100 {
					box = box.Union(image.Rect(x, y, x+1, y+1))
				}
			}
		}
		return box
	}
	about := func(got, want image.Rectangle) bool {
		d := got.Min.Sub(want.Min)
		e := got.Max.Sub(want.Max)
		return max(d.X, -d.X, d.Y, -d.Y, e.X, -e.X, e.Y, -e.Y) <= 4
	}
	const style = `font-size="50" font-weight="bold" fill="red"`

	tests := []struct {
		name, body string
		want       image.Rectangle
	}{
		{"on the baseline", `<text x="10" y="60" ` + style + `>H</text>`, image.Rect(14, 24, 43, 60)},
		{"centered", `<text x="50" y="50" text-anchor="middle" dominant-baseline="central" ` + style + `>H</text>`, image.Rect(35, 32, 65, 68)},
		{"percent and em", `<text x="50%" y="1.2em" text-anchor="middle" ` + style + `>H</text>`, image.Rect(35, 24, 65, 60)},
		{"to the right edge", `<text x="100" y="60" text-anchor="end" ` + style + `>H</text>`, image.Rect(66, 24, 96, 60)},
		{"style attribute", `<text x="10" y="60" style="font:bold 50px Arial;fill:red">H</text>`, image.Rect(14, 24, 43, 60)},
		{"style sheet", `<style>.a{font-size:50px;font-weight:700}text{fill:red}</style><text class="a" x="10" y="60">H</text>`, image.Rect(14, 24, 43, 60)},
		{"style of a group", `<g ` + style + `><text x="10" y="60">H</text></g>`, image.Rect(14, 24, 43, 60)},
		{"tspan", `<text x="10" y="60" font-size="50"><tspan fill="red" font-weight="bold">H</tspan></text>`, image.Rect(14, 24, 43, 60)},
		{"white space", "<text x=\"50\" y=\"60\" text-anchor=\"middle\" " + style + ">\n  H\n</text>", image.Rect(29, 24, 59, 60)},
		{"transform", `<text transform="translate(10 60)" ` + style + `>H</text>`, image.Rect(14, 24, 43, 60)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ink(t, tt.body); !about(got, tt.want) {
				t.Errorf("letter is at %v, want about %v", got, tt.want)
			}
		})
	}

	// An icon that would lose its emoji is not an icon. The next candidate is.
	_, err := Render(context.Background(), []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100"><text y=".9em" font-size="90">🚀</text></svg>`), 32)
	if !errors.Is(err, ErrInvalid) {
		t.Errorf("emoji: error is %v, want ErrInvalid", err)
	}
}

func TestRenderCannotReadFiles(t *testing.T) {
	dir := t.TempDir()
	secret := filepath.Join(dir, "secret.svg")
	if err := os.WriteFile(secret, []byte(redSquare), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	for _, path := range []string{"secret.svg", "./secret.svg", secret, "file://" + secret} {
		for _, attr := range []string{"href", "xlink:href"} {
			img := render(t, fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" viewBox="0 0 10 10"><image width="10" height="10" %s="%s"/></svg>`, attr, path), 16)
			wantPixel(t, img, 8, 8, transparent)
		}
	}
}

func TestRenderInvalid(t *testing.T) {
	for _, file := range []string{
		"", "<", "<svg", "<svg ", "<svg>", "<svg/", "hello", `{"a":1}`, "<html><body><svg></svg></body></html>", "<!DOCTYPE html><svg></svg>",
		"<!DOCTYPE", "<!DOCTYPE svg [", "<!-- never closed", "<?xml", "\x89PNG\r\n\x1a\n",
		`<svg xmlns="http://www.w3.org/2000/svg"><rect`,
		`<svg xmlns="http://www.w3.org/2000/svg" width="0" height="0"/>`,
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 -5 5"><g></svg>`,
		redSquare[:len(redSquare)-8],
		redSquare + strings.Repeat(" ", maxFile),
	} {
		if img, err := Render(context.Background(), []byte(file), 32); !errors.Is(err, ErrInvalid) || img != nil {
			t.Errorf("%.40q: got image %v, error %v; want ErrInvalid", file, img != nil, err)
		}
	}
}

// In v1.0.5 about 1200 broken files stopped every later SVG, and the default
// icon with it, until the server was restarted.
func TestBrokenFilesDoNotStopTheEngine(t *testing.T) {
	for i := range 5000 {
		file := fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d 9"><rect`, i)
		if _, err := Render(context.Background(), []byte(file), 32); !errors.Is(err, ErrInvalid) {
			t.Fatalf("broken file %d: %v", i, err)
		}
	}
	wantPixel(t, render(t, redSquare, 32), 16, 16, red)
}

// hostile returns files made to use up time, memory or the stack.
func hostile() map[string]string {
	const head = `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" viewBox="0 0 10 10">`
	files := map[string]string{}

	var use strings.Builder
	use.WriteString(head + `<defs><rect id="a0" width="1" height="1"/>`)
	for i := 1; i <= 12; i++ {
		fmt.Fprintf(&use, `<g id="a%d">%s</g>`, i, strings.Repeat(fmt.Sprintf(`<use xlink:href="#a%d"/>`, i-1), 10))
	}
	files["ten to the power of twelve copies"] = use.String() + `</defs><use xlink:href="#a12"/></svg>`

	files["variables that grow"] = head + `<style>:root{--a:` + strings.Repeat("var(--b)", 20) + `;--b:` + strings.Repeat("var(--a)", 20) + `}</style>` + strings.Repeat(`<g fill="var(--a)"/>`, 40000) + `</svg>`
	files["many variables"] = head + `<style>` + strings.Repeat("--a:var(--a);@media dark{", 38000) + `</style></svg>`

	files["100000 nested groups"] = head + strings.Repeat("<g>", 100000) + strings.Repeat("</g>", 100000) + `</svg>`
	files["100000 open groups"] = head + strings.Repeat("<g>", 100000)
	files["nested svg"] = strings.Repeat(head, 5000) + strings.Repeat("</svg>", 5000)

	for _, kind := range []string{"mask", "clipPath", "pattern", "marker", "filter"} {
		var chain strings.Builder
		chain.WriteString(head + `<defs>`)
		attr := map[string]string{"mask": "mask", "clipPath": "clip-path", "pattern": "fill", "marker": "marker-mid", "filter": "filter"}[kind]
		for i := range 4000 {
			fmt.Fprintf(&chain, `<%s id="m%d" width="1" height="1" markerWidth="1" markerHeight="1"><path d="M0 0L5 5L9 0L9 9" %s="url(#m%d)"/></%s>`, kind, i, attr, i+1, kind)
		}
		files["long chain of "+kind] = chain.String() + `</defs><path d="M0 0L5 5L9 0L9 9" ` + attr + `="url(#m0)"/></svg>`
		files["branching "+kind] = branching(head, kind, attr)
	}
	files["a pattern that uses itself"] = head + `<defs><pattern id="p" width="1" height="1"><rect width="9" height="9" fill="url(#p)"/></pattern></defs><rect width="9" height="9" fill="url(#p)"/></svg>`
	files["use that uses itself"] = head + `<g id="a"><use xlink:href="#a"/></g></svg>`

	files["endless noise"] = head + `<filter id="f"><feTurbulence baseFrequency="9" numOctaves="2000000000"/></filter><rect width="10" height="10" filter="url(#f)"/></svg>`
	files["20000 filter steps"] = head + `<filter id="f">` + strings.Repeat(`<feMorphology operator="dilate" radius="5"/><feGaussianBlur stdDeviation="3"/>`, 10000) + `</filter><rect width="10" height="10" filter="url(#f)"/></svg>`
	files["huge convolution"] = head + `<filter id="f"><feConvolveMatrix order="1000" kernelMatrix="` + strings.Repeat("1 ", 100000) + `"/></filter><rect width="10" height="10" filter="url(#f)"/></svg>`
	files["layers"] = head + strings.Repeat(`<g opacity=".5"><rect width="10" height="10"/>`, 190) + strings.Repeat("</g>", 190) + `</svg>`
	files["thick dashes"] = head + `<path d="M0 0L1e9 1e9" stroke="red" stroke-width="1" stroke-dasharray="1e-9"/></svg>`
	files["huge size"] = `<svg xmlns="http://www.w3.org/2000/svg" width="1e30" height="1e30"><rect width="100%" height="100%"/></svg>`
	files["tiny size"] = `<svg xmlns="http://www.w3.org/2000/svg" width="1e-30" height="1e-30"><rect width="100%" height="100%"/></svg>`
	files["entities"] = `<!DOCTYPE svg [<!ENTITY a "aaaaaaaaaa">` + func() string {
		var b strings.Builder
		for c := 'b'; c <= 'l'; c++ {
			fmt.Fprintf(&b, `<!ENTITY %c "%s">`, c, strings.Repeat(fmt.Sprintf("&%c;", c-1), 10))
		}
		return b.String()
	}() + `]><svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 9 9"><desc>&l;</desc></svg>`
	files["a million points"] = head + `<path fill="red" stroke="blue" d="M0 0` + strings.Repeat("l9 9-9 0", 120000) + `"/></svg>`
	files["picture bomb"] = head + `<image width="10" height="10" xlink:href="data:image/png;base64,` + base64.StdEncoding.EncodeToString(bigPNG(12000)) + `"/></svg>`
	return files
}

func branching(head, kind, attr string) string {
	var b strings.Builder
	b.WriteString(head + `<defs>`)
	for i := range 30 {
		shape := fmt.Sprintf(`<path d="M0 0L5 5L9 0L9 9" %s="url(#m%d)"/>`, attr, i+1)
		fmt.Fprintf(&b, `<%s id="m%d" width="1" height="1" markerWidth="1" markerHeight="1">%s</%s>`, kind, i, strings.Repeat(shape, 10), kind)
	}
	return b.String() + `</defs><path d="M0 0L5 5L9 0L9 9" ` + attr + `="url(#m0)"/></svg>`
}

// bigPNG returns a small file that unpacks to side*side pixels.
func bigPNG(side int) []byte {
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, side, side))); err != nil {
		panic(err)
	}
	return b.Bytes()
}

func TestHostileFiles(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	for name, file := range hostile() {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			_, err := Render(context.Background(), []byte(file), 256)
			took := time.Since(start)
			var mem runtime.MemStats
			runtime.ReadMemStats(&mem)
			t.Logf("%6d KB file: %v, heap %d MB, error: %.80v", len(file)/1024, took.Round(time.Millisecond), mem.HeapInuse>>20, err)
			if took > timeLimit+3*time.Second {
				t.Errorf("took %v", took)
			}
			wantPixel(t, render(t, redSquare, 32), 16, 16, red)
		})
	}
}

func FuzzPrepare(f *testing.F) {
	for _, s := range []string{
		redSquare,
		`<svg><style>text{fill:red}</style><text x="5%" y="1em" dx="1 2" style="font:bold 2em x">a<tspan x="3">b</tspan>&amp;</text></svg>`,
		`<svg fill="color(display-p3 1 .5 20% / 50%)"/>`,
		"\ufeff<!DOCTYPE svg [<!ENTITY a \"b\">]><svg:svg/>",
		"<\xff\x00oCTYP\xe8\x03\x0000\x00:svg ", // no drawing any more after the text is repaired
		`<svg><style>:root{--a:red}@media dark{x{--a:blue}}</style><path fill="var(--a, var(--b, rgb(1,2,3)))"/></svg>`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(_ *testing.T, file []byte) {
		if Is(file) {
			prepare(file)
		}
	})
}

func BenchmarkRender(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Render(context.Background(), []byte(redSquare), 32); err != nil {
			b.Fatal(err)
		}
	}
}
