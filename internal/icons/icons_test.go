package icons

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	stdimage "image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"faviconsvc/internal/cache"
	"faviconsvc/internal/image"
	"faviconsvc/internal/security"
	"faviconsvc/internal/webtest"
	"faviconsvc/pkg/logger"
)

const day = 24 * time.Hour

func TestMain(m *testing.M) {
	logger.SetLevel(logger.ERROR) // some tests take the disk away
	os.Exit(m.Run())
}

var (
	red  = color.NRGBA{220, 30, 30, 255}
	blue = color.NRGBA{30, 60, 220, 255}
	grey = color.NRGBA{} // stands for the default icon
)

func pngFile(size int, c color.NRGBA) string {
	img := stdimage.NewNRGBA(stdimage.Rect(0, 0, size, size))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = c.R, c.G, c.B, c.A
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		panic(err)
	}
	return b.String()
}

func svgFile(c color.NRGBA) string {
	return fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1 1"><rect width="1" height="1" fill="#%02x%02x%02x"/></svg>`, c.R, c.G, c.B)
}

// icoFile puts PNG pictures into an ICO file.
func icoFile(pictures ...string) string {
	header := []byte{0, 0, 1, 0, byte(len(pictures)), 0}
	offset := 6 + 16*len(pictures)
	var data string
	for _, p := range pictures {
		n := len(p)
		header = append(header, p[19], p[23], 0, 0, 1, 0, 32, 0,
			byte(n), byte(n>>8), byte(n>>16), 0, byte(offset), byte(offset>>8), byte(offset>>16), 0)
		data += p
		offset += n
	}
	return string(header) + data
}

// world is a service with an internet of its own.
type world struct {
	*Service
	t   testing.TB
	web *webtest.Web
	dir string
}

func newWorld(t testing.TB) *world {
	w := &world{t: t, web: webtest.New(t), dir: t.TempDir()}
	w.restart()
	return w
}

// restart replaces the service by a new one with the same cache directory.
func (w *world) restart() {
	w.t.Helper()
	disk, err := cache.OpenDisk(w.dir, 2*day, 0)
	if err != nil {
		w.t.Fatal(err)
	}
	if w.Service != nil {
		w.rest.Stop()
	}
	w.Service = New(Config{TTL: day, Memory: 1 << 20, Disk: disk, Web: w.web.Client})
	w.t.Cleanup(func() { w.rest.Stop() })
}

func address(t testing.TB, page string) *url.URL {
	t.Helper()
	u, err := security.NormalizeURL(page)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func (w *world) get(page string, size int, kind image.Kind) Icon {
	w.t.Helper()
	return w.Get(w.t.Context(), address(w.t, page), size, kind)
}

// want checks the answer for a page: its state and the color in the middle.
func (w *world) want(page string, size int, state State, c color.NRGBA) Icon {
	w.t.Helper()
	icon := w.get(page, size, image.PNG)
	if icon.State != state {
		w.t.Errorf("%s: the state is %v, want %v", page, icon.State, state)
	}
	if got := colorOf(w.t, icon, size); got != c {
		w.t.Errorf("%s at %d pixels: the color is %v, want %v", page, size, got, c)
	}
	return icon
}

// colorOf returns the color in the middle, or no color for the default icon.
func colorOf(t testing.TB, icon Icon, size int) color.NRGBA {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(icon.Body))
	if err != nil {
		t.Fatalf("not a PNG: %v", err)
	}
	if b := img.Bounds(); b.Dx() != size || b.Dy() != size {
		t.Errorf("the icon has %v pixels, want %d", b, size)
	}
	if icon.isDefault() {
		return color.NRGBA{}
	}
	return color.NRGBAModel.Convert(img.At(size/2, size/2)).(color.NRGBA)
}

// details describes an icon without its content.
func details(icon Icon) string {
	icon.Body = nil
	return fmt.Sprintf("%+v", icon)
}

// asked compares the requests that websites have received with a list of
// addresses, separated by spaces.
func (w *world) asked(want string) {
	w.t.Helper()
	if got := strings.Join(w.web.Requests(), " "); got != want {
		w.t.Errorf("requests:\n got  %s\n want %s", got, want)
	}
}

func TestFindsTheIcon(t *testing.T) {
	type files = map[string]string
	link := func(attributes string) string { return `<link rel="icon" ` + attributes + `>` }
	tests := []struct {
		name  string
		sites map[string]files
		page  string
		size  int
		want  color.NRGBA
	}{
		{"named by the page", map[string]files{"a.com": {"/": link(`href=/i.png`), "/i.png": pngFile(32, red), "/favicon.ico": icoFile(pngFile(48, blue))}}, "a.com", 32, red},
		{"favicon.ico", map[string]files{"a.com": {"/": "<html>", "/favicon.ico": icoFile(pngFile(16, blue), pngFile(32, red))}}, "a.com", 32, red},
		{"favicon.ico that is a PNG", map[string]files{"a.com": {"/": "<html>", "/favicon.ico": pngFile(32, red)}}, "a.com", 32, red},
		{"favicon.ico that is an SVG", map[string]files{"a.com": {"/": "<html>", "/favicon.ico": svgFile(red)}}, "a.com", 32, red},
		{"SVG with a version", map[string]files{"a.com": {"/": link(`href=/i.svg?v=2`), "/i.svg?v=2": svgFile(red)}}, "a.com", 32, red},
		{"SVG without extension", map[string]files{"a.com": {"/": link(`href=/icon`), "/icon": svgFile(red)}}, "a.com", 32, red},
		{"SVG after a comment", map[string]files{"a.com": {"/": link(`href=/i.svg`), "/i.svg": "<?xml version='1.0'?><!-- made by a tool -->\n" + svgFile(red)}}, "a.com", 32, red},
		{"SVG before PNG", map[string]files{"a.com": {"/": link(`sizes=32x32 href=/i.png`) + link(`href=/i.svg`), "/i.png": pngFile(32, blue), "/i.svg": svgFile(red)}}, "a.com", 32, red},
		{"part of the page", map[string]files{"a.com": {"/": link(`href="data:image/png;base64,` + base64.StdEncoding.EncodeToString([]byte(pngFile(32, red))) + `"`)}}, "a.com", 32, red},
		{"broken icon first", map[string]files{"a.com": {"/": link(`href=/good.png`) + link(`href=/broken.png`), "/broken.png": "not a picture", "/good.png": pngFile(32, red)}}, "a.com", 32, red},
		{"missing icon first", map[string]files{"a.com": {"/": link(`href=/good.png`) + link(`href=/missing.png`), "/good.png": pngFile(32, red)}}, "a.com", 32, red},
		{"page instead of icon first", map[string]files{"a.com": {"/": link(`href=/good.png`) + link(`href=/page.png`), "/page.png": "<!doctype html><html>not found", "/good.png": pngFile(32, red)}}, "a.com", 32, red},
		{"blank icon first", map[string]files{"a.com": {"/": link(`href=/good.png`) + link(`href=/blank.png`), "/blank.png": pngFile(32, color.NRGBA{}), "/good.png": pngFile(32, red)}}, "a.com", 32, red},
		{"all icons broken", map[string]files{"a.com": {"/": link(`href=/1.png`) + link(`href=/2.png`) + link(`href=/3.png`), "/favicon.ico": pngFile(32, red)}}, "a.com", 32, red},
		{"favicon.ico larger than the named icon", map[string]files{"a.com": {"/": link(`sizes=16x16 href=/i.png`), "/i.png": pngFile(16, blue), "/favicon.ico": icoFile(pngFile(48, red))}}, "a.com", 32, red},
		{"too small, but all there is", map[string]files{"a.com": {"/": link(`href=/i.png`), "/i.png": pngFile(16, red)}}, "a.com", 64, red},
		{"small size", map[string]files{"a.com": {"/": link(`sizes=16x16 href=/16.png`) + link(`sizes=192x192 href=/192.png`), "/16.png": pngFile(16, red), "/192.png": pngFile(192, blue)}}, "a.com", 16, red},
		{"large size", map[string]files{"a.com": {"/": link(`sizes=16x16 href=/16.png`) + link(`sizes=192x192 href=/192.png`), "/16.png": pngFile(16, blue), "/192.png": pngFile(192, red)}}, "a.com", 128, red},
		{"home screen icon and favicon.ico, small", map[string]files{"a.com": {"/": `<link rel=apple-touch-icon href=/t.png>`, "/t.png": pngFile(180, blue), "/favicon.ico": icoFile(pngFile(32, red))}}, "a.com", 32, red},
		{"home screen icon and favicon.ico, large", map[string]files{"a.com": {"/": `<link rel=apple-touch-icon href=/t.png>`, "/t.png": pngFile(180, red), "/favicon.ico": icoFile(pngFile(32, blue))}}, "a.com", 128, red},
		{"home screen icon alone", map[string]files{"a.com": {"/": `<link rel=apple-touch-icon href=/t.png>`, "/t.png": pngFile(180, red)}}, "a.com", 32, red},
		{"dark icon last", map[string]files{"a.com": {"/": link(`href=/l.png`) + link(`media="(prefers-color-scheme: dark)" href=/d.svg`), "/l.png": pngFile(16, red), "/d.svg": svgFile(blue)}}, "a.com", 32, red},

		{"page without icon", map[string]files{"a.com": {"/x": "<html>", "/": link(`href=/i.png`), "/i.png": pngFile(32, red), "/favicon.ico": pngFile(32, blue)}}, "a.com/x", 32, red},
		{"page that is gone", map[string]files{"a.com": {"/": link(`href=/i.png`), "/i.png": pngFile(32, red)}}, "a.com/gone", 32, red},
		{"page with its own icon", map[string]files{"a.com": {"/x": link(`href=/x.png`), "/": link(`href=/i.png`), "/i.png": pngFile(32, blue), "/x.png": pngFile(32, red)}}, "a.com/x", 32, red},

		{"subdomain with a small icon", map[string]files{"app.a.com": {"/": "<html>", "/favicon.ico": pngFile(16, red)}, "a.com": {"/": link(`href=/i.png`), "/i.png": pngFile(256, blue)}}, "app.a.com", 32, red},
		{"subdomain without icon", map[string]files{"app.a.com": {"/": "<html>"}, "a.com": {"/": link(`href=/i.png`), "/i.png": pngFile(32, red)}}, "app.a.com", 32, red},
		{"subdomain that does not exist", map[string]files{"a.com": {"/": link(`href=/i.png`), "/i.png": pngFile(32, red)}}, "old.a.com", 32, red},
		{"deep subdomain", map[string]files{"x.y.a.co.uk": {"/": "<html>"}, "a.co.uk": {"/": "<html>", "/favicon.ico": pngFile(32, red)}}, "x.y.a.co.uk", 32, red},
		{"website of one user of many", map[string]files{"someone.github.io": {"/": "<html>"}, "github.io": {"/": "<html>", "/favicon.ico": pngFile(32, blue)}}, "someone.github.io", 32, grey},

		{"international name", map[string]files{"xn--mgbh0fb.xn--mgba3a4f16a": {"/": link(`href=/i.png`), "/i.png": pngFile(32, red)}}, "مثال.ایران", 32, red},
		{"no icon at all", map[string]files{"a.com": {"/": "<html>"}}, "a.com", 32, grey},
		{"nothing there", nil, "a.com", 32, grey},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld(t)
			for host, files := range tt.sites {
				w.web.Files(host, files)
			}
			state := Found
			if tt.want == grey {
				state = Missing
			}
			w.want(tt.page, tt.size, state, tt.want)
			if tt.name == "website of one user of many" {
				for _, r := range w.web.Requests() {
					if strings.Contains(r, "/github.io") {
						t.Errorf("asked %s", r)
					}
				}
			}
		})
	}
}

func TestRedirects(t *testing.T) {
	w := newWorld(t)
	w.web.Site("a.com", func(rw http.ResponseWriter, r *http.Request) {
		http.Redirect(rw, r, "https://www.b.com/en/", http.StatusFound)
	})
	files := map[string]string{"/en/": `<link rel=icon href="img/i.png">`, "/en/img/i.png": pngFile(32, red)}
	w.web.Files("www.b.com", files)
	w.want("a.com", 32, Found, red)

	// Without a named icon it is the one of the website at the end.
	w = newWorld(t)
	w.web.Site("a.com", func(rw http.ResponseWriter, r *http.Request) {
		http.Redirect(rw, r, "https://www.b.com/en/", http.StatusFound)
	})
	w.web.Files("www.b.com", map[string]string{"/en/": "<html>", "/favicon.ico": pngFile(32, red)})
	w.want("a.com", 32, Found, red)
}

func TestSchemes(t *testing.T) {
	files := map[string]string{"/": `<link rel=icon href=/i.png>`, "/i.png": pngFile(32, red)}

	w := newWorld(t)
	w.web.Files("a.com", files)
	w.web.Refuse("a.com:443", webtest.ErrRefused)
	w.want("a.com", 32, Found, red)
	w.asked("http://a.com/ http://a.com/i.png")

	w.web.Files("b.com", files)
	w.web.Refuse("b.com:80", webtest.ErrRefused)
	w.want("http://b.com", 32, Found, red)
	w.asked("https://b.com/ https://b.com/i.png")
}

// Some websites break off or keep programs waiting, but only for pages.
func TestLostPage(t *testing.T) {
	for _, problem := range []string{"cut off", "no answer"} {
		t.Run(problem, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newWorld(t)
				w.web.Site("a.com", func(rw http.ResponseWriter, r *http.Request) {
					switch {
					case r.URL.Path == "/favicon.ico":
						_, _ = io.WriteString(rw, pngFile(32, red))
					case problem == "no answer":
						<-r.Context().Done()
					default:
						panic(http.ErrAbortHandler)
					}
				})
				start := time.Now()
				w.want("a.com", 32, Found, red)
				if wait := time.Since(start); wait > 7*time.Second {
					t.Errorf("the visitor waited %v", wait)
				}
				w.asked("https://a.com/ https://a.com/favicon.ico")
			})
		})
	}
}

// If one has to sign in elsewhere, the page there has the icon of another service.
func TestSignIn(t *testing.T) {
	const icon = `<html><link rel=icon sizes=192x192 href=/i.png>`
	for _, tt := range []struct {
		to   string
		size int
		want color.NRGBA
	}{
		{"https://accounts.a.com/v3?x=1", 32, red},
		{"https://accounts.a.com/v3?x=1", 128, red}, // scaled up, but the right one
		{"https://www.b.com/en/Login", 32, red},
		{"https://www.b.com/oauth2/start", 32, red},
		{"https://www.a.com/docs", 32, blue},
		{"https://www.b.com/authors/login-tips", 32, blue},
		{"https://docs.a.com/login", 32, blue}, // the same website
	} {
		w := newWorld(t)
		target, err := url.Parse(tt.to)
		if err != nil {
			t.Fatal(err)
		}
		w.web.Files(target.Host, map[string]string{target.RequestURI(): icon, "/i.png": pngFile(192, blue)})
		w.web.Site("docs.a.com", func(rw http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/favicon.ico":
				_, _ = io.WriteString(rw, pngFile(32, red))
			case "/login":
				_, _ = io.WriteString(rw, icon)
			case "/i.png":
				_, _ = io.WriteString(rw, pngFile(192, blue))
			default:
				http.Redirect(rw, r, tt.to, http.StatusFound)
			}
		})
		if got := colorOf(t, w.get("docs.a.com", tt.size, image.PNG), tt.size); got != tt.want {
			t.Errorf("%s at %d pixels: the color is %v, want %v", tt.to, tt.size, got, tt.want)
		}
	}
}

// A website that sends errors to programs may still have an icon.
func TestForbiddenPage(t *testing.T) {
	w := newWorld(t)
	w.web.Site("a.com", func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/favicon.ico" {
			http.Error(rw, "no robots", http.StatusForbidden)
			return
		}
		_, _ = io.WriteString(rw, pngFile(32, red))
	})
	w.want("a.com", 32, Found, red)
}

func TestFewRequests(t *testing.T) {
	w := newWorld(t)
	w.web.Files("a.com", map[string]string{
		"/":        `<link rel=icon sizes=32x32 href=/32.png><link rel=icon sizes=192x192 href=/192.png><link rel=apple-touch-icon href=/t.png>`,
		"/32.png":  pngFile(32, red),
		"/192.png": pngFile(192, blue),
	})
	w.want("a.com", 32, Found, red)
	w.asked("https://a.com/ https://a.com/32.png")

	w.want("a.com", 32, Found, red) // again
	w.want("a.com", 16, Found, red) // the same file is large enough
	w.want("a.com", 24, Found, red)
	w.get("a.com", 32, image.WebP)
	w.asked("")

	w.want("a.com", 180, Found, blue) // needs the other file, but not the page
	w.asked("https://a.com/192.png")
	w.restart()
	w.want("a.com", 180, Found, blue)
	w.want("a.com", 100, Found, blue)
	w.asked("")

	// Another page with the same icon.
	w.web.Files("a.com", map[string]string{"/x": `<link rel=icon href=/32.png>`})
	w.want("a.com/x", 32, Found, red)
	w.asked("https://a.com/x")
}

func TestFormats(t *testing.T) {
	w := newWorld(t)
	w.web.Files("a.com", map[string]string{"/": "<html>", "/favicon.ico": pngFile(64, red)})
	kinds := []image.Kind{image.PNG, image.WebP}
	if image.HasAVIF {
		kinds = append(kinds, image.AVIF)
	}
	for _, kind := range kinds {
		for _, page := range []string{"a.com", "nowhere.com"} {
			first := w.get(page, 64, kind)
			for range 2 {
				if got := image.Detect(first.Body); got != kind || first.Kind != kind {
					t.Errorf("%s: got a %s file with the type %s, want %s", page, got.Type(), first.Kind.Type(), kind.Type())
				}
				w.restart() // the second time from disk
				first = w.get(page, 64, kind)
			}
		}
	}
}

// In v1.0.5 a page could make the server send as many requests as it liked, to
// any website.
func TestFloodOfIcons(t *testing.T) {
	w := newWorld(t)
	var page strings.Builder
	for i := range 3000 {
		fmt.Fprintf(&page, `<link rel=icon href="https://victim.com/%d.png">`, i)
	}
	w.web.Files("a.com", map[string]string{"/": page.String()})
	w.web.Files("victim.com", nil)
	w.want("a.com", 32, Missing, grey)
	if n := len(w.web.Requests()); n > 8 {
		t.Errorf("%d requests for one page", n)
	}
	for size := 16; size <= 256; size++ {
		w.get("a.com", size, image.PNG)
	}
	if n := len(w.web.Requests()); n > 40 {
		t.Errorf("%d more requests for all sizes", n)
	}
}

// In v1.0.5 some broken drawings were enough to lose all drawings, and then the
// default icon, until the next start.
func TestBrokenDrawings(t *testing.T) {
	w := newWorld(t)
	broken := []string{
		`<svg xmlns="http://www.w3.org/2000/svg"><rect width="1e30" height="-1"/></svg>`,
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 0 0"/>`,
		`<svg`, `<svg xmlns="http://www.w3.org/2000/svg"><g>`,
	}
	for i := range 200 {
		w.web.Files(fmt.Sprintf("broken%d.com", i), map[string]string{"/": "<html>", "/favicon.ico": broken[i%len(broken)]})
		w.want(fmt.Sprintf("broken%d.com", i), 32, Missing, grey)
	}
	w.web.Files("a.com", map[string]string{"/": "<html>", "/favicon.ico": svgFile(red)})
	w.want("a.com", 32, Found, red)
}

func TestMissingIsRemembered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.web.Files("a.com", map[string]string{"/": "<html>"})
		w.want("a.com", 32, Missing, grey)
		w.asked("https://a.com/ https://a.com/favicon.ico")
		for range 3 {
			w.want("a.com", 32, Missing, grey)
			w.want("a.com", 64, Missing, grey)
			w.restart()
			time.Sleep(time.Hour)
		}
		w.asked("")

		// The website gets an icon. That is noticed within hours.
		w.web.Files("a.com", map[string]string{"/": `<link rel=icon href=/i.png>`, "/i.png": pngFile(32, red)})
		time.Sleep(3 * time.Hour)
		w.want("a.com", 32, Found, red)
	})
}

func TestNamesThatDoNotExist(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.want("nowhere.com", 32, Missing, grey)
		dials := w.web.Dials()
		w.want("nowhere.com", 32, Missing, grey)
		w.restart()
		w.want("nowhere.com", 32, Missing, grey)
		if n := w.web.Dials() - dials; n != 0 || dials != 1 {
			t.Errorf("looked up the name %d times, and %d times later", dials, n)
		}
	})
}

// In v1.0.5 the default icon stayed for a day if a website had a problem for a
// moment.
func TestTemporaryFailure(t *testing.T) {
	for _, problem := range []string{"status 503", "status 429", "no connection", "no answer", "cut off"} {
		t.Run(problem, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newWorld(t)
				w.web.Site("a.com", func(rw http.ResponseWriter, r *http.Request) {
					switch problem {
					case "status 503":
						rw.WriteHeader(http.StatusServiceUnavailable)
					case "status 429":
						rw.WriteHeader(http.StatusTooManyRequests)
					case "no answer":
						<-r.Context().Done()
					case "cut off":
						_, _ = io.WriteString(rw, "<html>")
						panic(http.ErrAbortHandler)
					}
				})
				if problem == "no connection" {
					w.web.Refuse("a.com", webtest.ErrRefused)
				}
				start := time.Now()
				icon := w.want("a.com", 32, Failed, grey)
				if wait := time.Since(start); wait > maxVisit {
					t.Errorf("the visitor waited %v", wait)
				}
				if again := time.Until(icon.Until); again > 5*time.Minute || again <= 0 {
					t.Errorf("tries again after %v", again)
				}
				w.web.Requests()
				w.want("a.com", 32, Failed, grey)
				w.asked("") // not at once

				w.web.Refuse("a.com", nil)
				w.web.Files("a.com", map[string]string{"/": `<link rel=icon href=/i.png>`, "/i.png": pngFile(32, red)})
				time.Sleep(5 * time.Minute)
				w.want("a.com", 32, Found, red)
			})
		})
	}
}

// A good icon that fails for a moment must not be replaced by a worse one for a day.
func TestTemporaryFailureOfTheIcon(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		var fails atomic.Bool
		fails.Store(true)
		w.web.Site("a.com", func(rw http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/":
				_, _ = io.WriteString(rw, `<html><link rel=icon href=/i.svg>`)
			case "/i.svg":
				if fails.Load() {
					rw.WriteHeader(http.StatusBadGateway)
					return
				}
				_, _ = io.WriteString(rw, svgFile(red))
			case "/favicon.ico":
				_, _ = io.WriteString(rw, pngFile(32, blue))
			}
		})
		w.want("a.com", 32, Found, blue)
		fails.Store(false)
		time.Sleep(6 * time.Minute)
		w.want("a.com", 32, Stale, blue)
		synctest.Wait()
		w.want("a.com", 32, Found, red)
	})
}

func TestRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		var icon atomic.Value
		icon.Store(pngFile(32, red))
		var unchanged, sent atomic.Int64
		w.web.Site("a.com", func(rw http.ResponseWriter, r *http.Request) {
			file := `<html><link rel=icon href=/i.png>`
			if r.URL.Path == "/i.png" {
				file = icon.Load().(string)
			}
			tag := `"` + cache.Name(file) + `"`
			rw.Header().Set("ETag", tag)
			if r.Header.Get("If-None-Match") == tag {
				unchanged.Add(1)
				rw.WriteHeader(http.StatusNotModified)
				return
			}
			sent.Add(1)
			_, _ = io.WriteString(rw, file)
		})
		first := w.want("a.com", 32, Found, red)

		// Within a day, nobody asks.
		time.Sleep(23 * time.Hour)
		w.want("a.com", 32, Found, red)
		w.web.Requests()

		// After a day, the visitor gets the old icon at once, while the website is
		// asked whether it has changed.
		time.Sleep(2 * time.Hour)
		start := time.Now()
		w.want("a.com", 32, Stale, red)
		if wait := time.Since(start); wait != 0 {
			t.Errorf("waited %v for an icon that is there", wait)
		}
		synctest.Wait()
		w.asked("https://a.com/ https://a.com/i.png")
		if unchanged.Load() != 2 || sent.Load() != 2 {
			t.Errorf("%d answers without and %d with a file", unchanged.Load(), sent.Load())
		}
		again := w.want("a.com", 32, Found, red)
		if again.ETag != first.ETag || !again.Modified.Equal(first.Modified) || !again.Until.After(first.Until) {
			t.Errorf("before %s\nafter  %s", details(first), details(again))
		}
		if &again.Body[0] != &first.Body[0] {
			t.Error("the same icon was made again")
		}

		// Now it changes.
		icon.Store(pngFile(32, blue))
		time.Sleep(25 * time.Hour)
		w.restart()
		w.want("a.com", 32, Stale, red)
		synctest.Wait()
		changed := w.want("a.com", 32, Found, blue)
		if changed.ETag == first.ETag || !changed.Modified.After(first.Modified) {
			t.Errorf("before %s\nafter  %s", details(first), details(changed))
		}
	})
}

// A website that is gone keeps its icon for a week.
func TestOldIconIsBetterThanNone(t *testing.T) {
	for _, problem := range []string{"gone", "no icon any more", "no connection"} {
		t.Run(problem, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newWorld(t)
				w.web.Files("a.com", map[string]string{"/": `<link rel=icon href=/i.png>`, "/i.png": pngFile(32, red)})
				w.want("a.com", 32, Found, red)
				switch problem {
				case "gone":
					w.web.Site("a.com", http.NotFound)
				case "no icon any more":
					w.web.Files("a.com", map[string]string{"/": "<html>"})
				case "no connection":
					w.web.Refuse("a.com", webtest.ErrRefused)
				}
				time.Sleep(day)
				for range 6 {
					w.want("a.com", 32, Stale, red)
					time.Sleep(day)
				}
				time.Sleep(10 * day)
				if icon := w.get("a.com", 32, image.PNG); !icon.isDefault() {
					t.Errorf("the state is %v after two weeks", icon.State)
				}

				w.web.Refuse("a.com", nil)
				w.web.Files("a.com", map[string]string{"/": `<link rel=icon href=/i.png>`, "/i.png": pngFile(32, blue)})
				time.Sleep(day)
				w.want("a.com", 32, Found, blue)
			})
		})
	}
}

// In v1.0.5 every request started with a question to the DNS server, so without
// it even stored icons were gone.
func TestStoredIconsNeedNoNetwork(t *testing.T) {
	w := newWorld(t)
	w.web.Files("a.com", map[string]string{"/": "<html>", "/favicon.ico": pngFile(32, red)})
	w.want("a.com", 32, Found, red)
	dials := w.web.Dials()
	w.want("a.com", 32, Found, red)
	w.restart()
	w.want("a.com", 32, Found, red)
	if n := w.web.Dials() - dials; n != 0 {
		t.Errorf("%d connections for a stored icon", n)
	}
}

func TestManyVisitorsAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.web.Site("a.com", func(rw http.ResponseWriter, r *http.Request) {
			time.Sleep(time.Second)
			if r.URL.Path == "/favicon.ico" {
				_, _ = io.WriteString(rw, pngFile(32, red))
			}
		})
		first, leave := context.WithCancel(t.Context())
		var wg sync.WaitGroup
		wg.Go(func() { w.Get(first, address(t, "a.com"), 32, image.PNG) })
		synctest.Wait()
		for range 100 {
			wg.Go(func() { w.want("a.com", 32, Found, red) })
		}
		synctest.Wait()
		leave() // the others still get the icon
		wg.Wait()
		w.asked("https://a.com/ https://a.com/favicon.ico")
	})
}

func TestVisitorsDoNotWaitForever(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.web.Site("slow.com", func(rw http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(rw, "<html><head>")
			rw.(http.Flusher).Flush()
			<-r.Context().Done()
		})
		start := time.Now()
		w.want("slow.com", 32, Failed, grey)
		if wait := time.Since(start); wait > maxVisit {
			t.Errorf("the first visitor waited %v", wait)
		}

		time.Sleep(time.Hour)
		start = time.Now()
		w.want("slow.com", 32, Failed, grey)
		if wait := time.Since(start); wait > maxSecondVisit {
			t.Errorf("a later visitor waited %v", wait)
		}
	})
}

func TestDownloadsAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		var now, most atomic.Int64
		for i := range 200 {
			w.web.Site(fmt.Sprintf("site%d.com", i), func(rw http.ResponseWriter, r *http.Request) {
				most.Store(max(most.Load(), now.Add(1)))
				time.Sleep(100 * time.Millisecond)
				now.Add(-1)
				_, _ = io.WriteString(rw, pngFile(32, red))
			})
		}
		var wg sync.WaitGroup
		for i := range 200 {
			wg.Go(func() { w.get(fmt.Sprintf("site%d.com", i), 32, image.PNG) })
		}
		wg.Wait()
		if most.Load() != maxDownloads {
			t.Errorf("%d downloads at once, want %d", most.Load(), maxDownloads)
		}

		// Old icons are checked a few at a time, and nobody waits for that.
		time.Sleep(25 * time.Hour)
		most.Store(0)
		start := time.Now()
		for i := range 200 {
			w.get(fmt.Sprintf("site%d.com", i), 32, image.PNG)
		}
		if wait := time.Since(start); wait != 0 {
			t.Errorf("waited %v for old icons", wait)
		}
		time.Sleep(time.Minute)
		if most.Load() != maxRefreshes {
			t.Errorf("%d checks at once, want %d", most.Load(), maxRefreshes)
		}
	})
}

// If there is too much to do, a website that was never asked must not be marked
// as broken for long.
func TestTooBusy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		for range maxDownloads {
			w.downloads <- struct{}{}
		}
		w.web.Files("a.com", map[string]string{"/": "<html>", "/favicon.ico": pngFile(32, red)})
		icon := w.want("a.com", 32, Failed, grey)
		if again := time.Until(icon.Until); again > busyTime {
			t.Errorf("tries again after %v", again)
		}
		for range maxDownloads {
			<-w.downloads
		}
		time.Sleep(busyTime)
		w.want("a.com", 32, Found, red)
	})
}

// Whatever is wrong with the files of the cache, visitors get the right icon.
func TestDamagedCache(t *testing.T) {
	w := newWorld(t)
	w.web.Files("a.com", map[string]string{"/": `<link rel=icon href=/i.png>`, "/i.png": pngFile(32, red)})
	w.want("a.com", 32, Found, red)
	var paths []string
	err := filepath.WalkDir(w.dir, func(path string, d os.DirEntry, err error) error {
		if !d.IsDir() {
			paths = append(paths, path)
		}
		return err
	})
	if err != nil || len(paths) != 3 {
		t.Fatalf("the cache has the files %v, %v; want 3", paths, err)
	}
	for _, path := range paths {
		whole, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		answers := filepath.Join(w.dir, string(cache.Icons))
		stored := filepath.Dir(path) == answers
		flipped := slices.Clone(whole)
		flipped[len(flipped)-20] ^= 0x40
		for name, damaged := range map[string][]byte{
			"empty": {}, "zeros": make([]byte, len(whole)), "cut off": whole[:len(whole)-10], "half": whole[:len(whole)/2],
			"only text": bytes.SplitAfter(whole, []byte("\n"))[0], "one bit": flipped, "nonsense": []byte("\n\n{}"),
			"state": bytes.Replace(whole, []byte(`"state":0`), []byte(`"state":9`), 1),
		} {
			if !stored { // or nobody would look at the other files
				if err := os.RemoveAll(answers); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(path, damaged, 0o600); err != nil {
				t.Fatal(err)
			}
			w.restart()
			icon := w.want("a.com", 32, Found, red)
			if etag(icon.Body) != icon.ETag {
				t.Errorf("%s, %s: the icon does not match its tag", path, name)
			}
		}
	}
}

// If the setting changes, stored icons follow it.
func TestShorterTTL(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.web.Files("a.com", map[string]string{"/": `<link rel=icon href=/i.png>`, "/i.png": pngFile(32, red)})
		w.want("a.com", 32, Found, red)
		w.web.Files("a.com", map[string]string{"/": `<link rel=icon href=/i.png>`, "/i.png": pngFile(32, blue)})
		w.restart()
		w.ttl = time.Hour
		w.want("a.com", 32, Stale, red)
		synctest.Wait()
		if icon := w.want("a.com", 32, Found, blue); time.Until(icon.Until) > time.Hour {
			t.Errorf("the next check is in %v", time.Until(icon.Until))
		}
	})
}

func TestWithoutDisk(t *testing.T) {
	w := newWorld(t)
	if err := os.RemoveAll(w.dir); err != nil {
		t.Fatal(err)
	}
	w.web.Files("a.com", map[string]string{"/": `<link rel=icon href=/i.png>`, "/i.png": pngFile(32, red)})
	w.want("a.com", 32, Found, red)
	w.want("a.com", 32, Found, red)
	w.want("nowhere.com", 32, Missing, grey)
	w.asked("https://a.com/ https://a.com/i.png")
}

func TestDefault(t *testing.T) {
	w := newWorld(t)
	for _, size := range []int{16, 32, 256} {
		icon := w.Default(size, image.PNG, Failed)
		if icon.State != Failed || icon.Kind != image.PNG || icon.ETag != etag(icon.Body) || !icon.Modified.IsZero() {
			t.Errorf("%d pixels: %s", size, details(icon))
		}
		colorOf(t, icon, size)
		if again := w.Default(size, image.PNG, Missing); &again.Body[0] != &icon.Body[0] || again.State != Missing {
			t.Errorf("%d pixels: made again", size)
		}
	}
	w.memory = cache.NewMemory[key, Icon](0)
	if a, b := w.Default(32, image.PNG, Failed), w.Default(32, image.PNG, Failed); &a.Body[0] != &b.Body[0] {
		t.Error("made again because there is no memory cache")
	}
	w.memory = cache.NewMemory[key, Icon](1 << 20)

	// The answers of many websites without icon share it.
	before, _ := w.memory.Used()
	for i := range 100 {
		w.want(fmt.Sprintf("nowhere%d.com", i), 256, Missing, grey)
	}
	if count, size := w.memory.Used(); count-before != 100 || size > 100<<10 {
		t.Errorf("%d answers take %d bytes", count-before, size)
	}
}

// A page address is only one of many things that a private address can be behind.
func TestPrivateAddress(t *testing.T) {
	w := newWorld(t)
	for _, host := range []string{"intranet.a.com", "a.com"} {
		w.web.Refuse(host, fmt.Errorf("%w: 10.0.0.1", security.ErrNotPublic))
	}
	w.want("intranet.a.com", 32, Missing, grey)
	w.asked("")
}

func TestTTLOfZero(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.ttl = 0
		w.web.Files("a.com", map[string]string{"/": "<html>", "/favicon.ico": pngFile(32, red)})
		w.want("a.com", 32, Found, red)
		w.web.Files("a.com", map[string]string{"/": "<html>", "/favicon.ico": pngFile(32, blue)})
		w.want("a.com", 32, Stale, red)
		synctest.Wait()
		w.want("a.com", 32, Stale, blue)
		synctest.Wait()
	})
}

func BenchmarkGet(b *testing.B) {
	w := newWorld(b)
	w.web.Files("a.com", map[string]string{"/": "<html>", "/favicon.ico": pngFile(32, red)})
	page := address(b, "a.com")
	w.Get(b.Context(), page, 32, image.PNG)
	b.Run("Memory", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			w.Get(b.Context(), page, 32, image.PNG)
		}
	})
	b.Run("Disk", func(b *testing.B) {
		w.memory = cache.NewMemory[key, Icon](0)
		b.ReportAllocs()
		for b.Loop() {
			w.Get(b.Context(), page, 32, image.PNG)
		}
	})
}
