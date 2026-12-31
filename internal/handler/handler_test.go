package handler

import (
	"bytes"
	"fmt"
	stdimage "image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"faviconsvc/internal/cache"
	"faviconsvc/internal/icons"
	"faviconsvc/internal/image"
	"faviconsvc/internal/webtest"
)

const red = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1 1"><rect width="1" height="1" fill="#dc1e1e"/></svg>`

// newHandler returns a handler with an internet where a.com has an icon and
// b.com has none.
func newHandler(t testing.TB, change ...func(*Config)) (*Handler, *webtest.Web) {
	t.Helper()
	web := webtest.New(t)
	web.Files("a.com", map[string]string{"/": "<html>", "/favicon.ico": red})
	web.Files("b.com", map[string]string{"/": "<html>"})
	disk, err := cache.OpenDisk(t.TempDir(), 48*time.Hour, 0)
	if err != nil {
		t.Fatal(err)
	}
	c := Config{
		Icons:         icons.New(icons.Config{TTL: 24 * time.Hour, Memory: 1 << 20, Disk: disk, Web: web.Client}),
		BrowserMaxAge: 24 * time.Hour,
		CDNMaxAge:     48 * time.Hour,
		ETag:          true,
	}
	for _, f := range change {
		f(&c)
	}
	return New(c), web
}

// get sends a request. The headers are pairs of names and values.
func get(t testing.TB, h http.Handler, query string, headers ...string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/favicons?"+query, nil)
	for i := 0; i < len(headers); i += 2 {
		r.Header.Add(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// sizeOf returns the size of a PNG icon and whether it is the red one of a.com.
func sizeOf(t testing.TB, body []byte) (size int, isRed bool) {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("not a PNG: %v", err)
	}
	b := img.Bounds()
	if b.Dx() != b.Dy() || b.Min != (stdimage.Point{}) {
		t.Errorf("the icon is not square: %v", b)
	}
	r, g, _, a := img.At(b.Dx()/2, b.Dy()/2).RGBA()
	return b.Dx(), r>>8 == 0xdc && g>>8 == 0x1e && a>>8 == 0xff
}

func TestParameters(t *testing.T) {
	h, _ := newHandler(t)
	tests := []struct {
		query string
		size  int
		red   bool
	}{
		{"url=https://a.com/", 32, true},
		{"url=a.com", 32, true},
		{"url=" + url.QueryEscape("https://a.com/?x=1&y=2#z"), 32, true},
		{"url=%20A.COM.%20", 32, true},
		{"domain=a.com", 32, true},
		{"domain=https://a.com/", 32, true},
		{"url=&domain=a.com", 32, true},
		{"url=a.com&domain=b.com", 32, true},
		{"url=a.com&sz=64", 64, true},
		{"url=a.com&size=64", 64, true},
		{"url=a.com&sz=48&size=64", 48, true},
		{"url=a.com&sz=&size=64", 64, true},
		{"url=a.com&sz=big&size=64", 64, true},
		{"url=a.com&sz=1", 16, true},
		{"url=a.com&sz=-5", 16, true},
		{"url=a.com&sz=1000", 256, true},
		{"url=a.com&sz=99999999999999999999", 32, true},
		{"url=a.com&sz=32px", 32, true},
		{"url=b.com&sz=48", 48, false},

		// None of these is a website.
		{"", 32, false},
		{"sz=100", 100, false},
		{"url=", 32, false},
		{"url=localhost", 32, false},
		{"url=127.0.0.1", 32, false},
		{"url=http://10.0.0.1:8080/x", 32, false},
		{"url=http://[::1]/", 32, false},
		{"url=http://2130706433/", 32, false},
		{"url=file:///etc/passwd", 32, false},
		{"url=javascript:alert(1)", 32, false},
		{"url=//", 32, false},
		{"url=https://", 32, false},
		{"url=%00", 32, false},
		{"url=%zz", 32, false},
		{"url=a.com%0d%0aX-Evil:%201", 32, false},
		{"url=" + strings.Repeat("a", 5000) + ".com", 32, false},
		{"%%%&&&===;;;", 32, false},
	}
	for _, tt := range tests {
		w := get(t, h, tt.query)
		if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "image/png" {
			t.Errorf("%.80q: status %d, %s", tt.query, w.Code, w.Header().Get("Content-Type"))
			continue
		}
		if size, red := sizeOf(t, w.Body.Bytes()); size != tt.size || red != tt.red {
			t.Errorf("%.80q: %d pixels, icon of the website: %v; want %d, %v", tt.query, size, red, tt.size, tt.red)
		}
	}
}

func TestPickKind(t *testing.T) {
	const (
		chrome  = "image/avif,image/webp,image/apng,image/svg+xml,image/*,*/*;q=0.8"
		firefox = "image/avif,image/webp,image/png,image/svg+xml,image/*;q=0.8,*/*;q=0.5"
		old     = "image/webp,image/apng,image/*,*/*;q=0.8"
	)
	avif := image.WebP // without AVIF, the next best
	avifOnly := image.PNG
	if image.HasAVIF {
		avif, avifOnly = image.AVIF, image.AVIF
	}
	for _, tt := range []struct {
		accept string
		size   int
		want   image.Kind
	}{
		{"", 32, image.PNG}, {"", 256, image.PNG}, {"*/*", 256, image.PNG}, {"image/*", 256, image.PNG}, {"text/html", 256, image.PNG},
		{chrome, 16, image.PNG}, {chrome, 32, image.PNG}, {chrome, 63, image.PNG}, {chrome, 64, avif}, {chrome, 256, avif},
		{firefox, 32, image.PNG}, {firefox, 64, avif},
		{old, 32, image.PNG}, {old, 64, image.WebP},
		{"image/webp", 32, image.WebP}, {"image/webp", 128, image.WebP},
		{"image/avif", 32, avifOnly}, {"image/avif", 128, avifOnly},
		{"image/avif, image/webp", 32, avif},
		{"IMAGE/AVIF , Image/WebP;q=0.9", 32, avif},
		{"image/avif;q=0,image/webp,*/*", 64, image.WebP},
		{"image/avif;q=0.0, image/webp;q=0.000, */*", 64, image.PNG},
		{"image/webp;q=0", 64, image.PNG},
		{"image/avif;level=1;q=0,*/*", 64, image.PNG},
		{"image/webp;q=nonsense", 64, image.WebP},
		{",;,;q=0,,", 64, image.PNG},
	} {
		if got := pickKind(tt.accept, tt.size); got != tt.want {
			t.Errorf("%q at %d pixels: %s, want %s", tt.accept, tt.size, got.Type(), tt.want.Type())
		}
	}
}

// In v1.0.5 a build without AVIF sent WebP files as image/avif the second time.
func TestContentTypeMatchesTheFile(t *testing.T) {
	h, _ := newHandler(t)
	for _, accept := range []string{"image/avif", "image/avif,image/webp", "image/webp", "*/*"} {
		for _, page := range []string{"a.com", "b.com", ""} {
			for range 2 {
				w := get(t, h, "sz=64&url="+page, "Accept", accept)
				if got, want := w.Header().Get("Content-Type"), image.Detect(w.Body.Bytes()).Type(); got != want {
					t.Errorf("%s, %q: a file of type %s was sent as %s", accept, page, want, got)
				}
			}
		}
	}
}

func TestCachingHeaders(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, web := newHandler(t)
		web.Site("down.com", nil)
		web.Refuse("down.com", webtest.ErrRefused)
		check := func(name, query, cacheControl, surrogate string, maxAge time.Duration, modified bool) {
			t.Helper()
			w := get(t, h, query)
			for header, want := range map[string]string{
				"Cache-Control":     cacheControl,
				"Surrogate-Control": surrogate,
				"Expires":           time.Now().Add(maxAge).UTC().Format(http.TimeFormat),
				"Vary":              "Accept",
				"Content-Length":    fmt.Sprint(w.Body.Len()),
			} {
				if got := w.Header().Values(header); len(got) != 1 || got[0] != want {
					t.Errorf("%s: %s is %q, want %q", name, header, got, want)
				}
			}
			if tag := w.Header().Get("ETag"); len(tag) != 34 {
				t.Errorf("%s: the ETag is %q", name, tag)
			}
			if got := w.Header().Get("Last-Modified"); (got != "") != modified {
				t.Errorf("%s: Last-Modified is %q", name, got)
			}
		}
		const short = "public, max-age=300, s-maxage=300"
		check("icon", "url=a.com", "public, max-age=86400, s-maxage=172800, immutable", "max-age=172800", 24*time.Hour, true)
		check("no icon", "url=b.com", "public, max-age=3600, s-maxage=3600", "max-age=3600", time.Hour, false)
		check("not a website", "url=localhost", "public, max-age=3600, s-maxage=3600", "max-age=3600", time.Hour, false)
		// In v1.0.5 this was kept for a day as well.
		check("website is down", "url=down.com", short, "max-age=300", 5*time.Minute, false)

		time.Sleep(25 * time.Hour)
		check("old icon", "url=a.com", short, "max-age=300", 5*time.Minute, true)
		synctest.Wait()
	})
}

// Settings below the limits for special cases win.
func TestShortMaxAge(t *testing.T) {
	h, _ := newHandler(t, func(c *Config) { c.BrowserMaxAge, c.CDNMaxAge = time.Minute, 2*time.Minute })
	for query, want := range map[string]string{
		"url=a.com": "public, max-age=60, s-maxage=120, immutable",
		"url=b.com": "public, max-age=60, s-maxage=120",
	} {
		if got := get(t, h, query).Header().Get("Cache-Control"); got != want {
			t.Errorf("%s: got %q, want %q", query, got, want)
		}
	}
}

func TestNotModified(t *testing.T) {
	h, _ := newHandler(t)
	first := get(t, h, "url=a.com")
	tag, modified := first.Header().Get("ETag"), first.Header().Get("Last-Modified")
	earlier := time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat)
	later := time.Now().Add(time.Hour).UTC().Format(http.TimeFormat)
	for _, tt := range []struct {
		name    string
		headers []string
		want    int
	}{
		{"the tag", []string{"If-None-Match", tag}, 304},
		{"a weak tag", []string{"If-None-Match", "W/" + tag}, 304},
		{"a list", []string{"If-None-Match", `"x", W/"y",` + tag}, 304},
		{"two headers", []string{"If-None-Match", `"x"`, "If-None-Match", tag}, 304},
		{"any tag", []string{"If-None-Match", "*"}, 304},
		{"another tag", []string{"If-None-Match", `"x"`}, 200},
		{"part of the tag", []string{"If-None-Match", tag[1 : len(tag)-1]}, 200},
		{"the date", []string{"If-Modified-Since", modified}, 304},
		{"a later date", []string{"If-Modified-Since", later}, 304},
		{"an earlier date", []string{"If-Modified-Since", earlier}, 200},
		{"no date", []string{"If-Modified-Since", "yesterday"}, 200},
		{"the date with another tag", []string{"If-None-Match", `"x"`, "If-Modified-Since", modified}, 200},
	} {
		w := get(t, h, "url=a.com", tt.headers...)
		if w.Code != tt.want {
			t.Errorf("%s: status %d, want %d", tt.name, w.Code, tt.want)
		}
		if w.Code != http.StatusNotModified {
			continue
		}
		if w.Body.Len() > 0 || w.Header().Get("Content-Type") != "" || w.Header().Get("Content-Length") != "" {
			t.Errorf("%s: sent a body or its headers", tt.name)
		}
		if w.Header().Get("ETag") != tag || w.Header().Get("Cache-Control") == "" || w.Header().Get("Vary") == "" {
			t.Errorf("%s: headers are missing: %v", tt.name, w.Header())
		}
	}

	// The default icon has no date, so a date cannot say that it is still the same.
	if w := get(t, h, "url=b.com", "If-Modified-Since", later); w.Code != http.StatusOK {
		t.Errorf("default icon: status %d", w.Code)
	}
	if w := get(t, h, "url=b.com", "If-None-Match", tag); w.Code != http.StatusOK {
		t.Errorf("default icon with the tag of another icon: status %d", w.Code)
	}
}

func TestWithoutETag(t *testing.T) {
	h, _ := newHandler(t, func(c *Config) { c.ETag = false })
	w := get(t, h, "url=a.com", "If-None-Match", "*")
	if w.Code != http.StatusOK || w.Header().Get("ETag") != "" {
		t.Errorf("status %d, headers %v", w.Code, w.Header())
	}
}

func TestMethods(t *testing.T) {
	h, _ := newHandler(t)
	server := httptest.NewServer(h)
	defer server.Close()
	for method, want := range map[string]int{"GET": 200, "HEAD": 200, "POST": 405, "DELETE": 405, "OPTIONS": 405} {
		r, err := http.NewRequest(method, server.URL+"/favicons?url=a.com", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := server.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s: status %d, want %d", method, resp.StatusCode, want)
		}
		if want == 200 && resp.ContentLength <= 0 {
			t.Errorf("%s: Content-Length is %d", method, resp.ContentLength)
		}
		if want == 405 && resp.Header.Get("Allow") != "GET, HEAD" {
			t.Errorf("%s: Allow is %q", method, resp.Header.Get("Allow"))
		}
	}
}

func FuzzHandler(f *testing.F) {
	h, _ := newHandler(f)
	f.Add("url=a.com&sz=32", "image/avif,*/*;q=0.8", `"x"`)
	f.Fuzz(func(t *testing.T, query, accept, tag string) {
		r := httptest.NewRequest(http.MethodGet, "/favicons", nil)
		r.URL.RawQuery = query
		r.Header.Set("Accept", accept)
		r.Header.Set("If-None-Match", tag)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusOK && w.Code != http.StatusNotModified {
			t.Errorf("status %d", w.Code)
		}
		if w.Code == http.StatusOK && image.Detect(w.Body.Bytes()).Type() != w.Header().Get("Content-Type") {
			t.Errorf("sent as %s", w.Header().Get("Content-Type"))
		}
	})
}

func BenchmarkHandler(b *testing.B) {
	h, _ := newHandler(b)
	r := httptest.NewRequest(http.MethodGet, "/favicons?url=https%3A%2F%2Fa.com%2F&sz=32", nil)
	r.Header.Set("Accept", "image/avif,image/webp,image/apng,image/svg+xml,image/*,*/*;q=0.8")
	b.ReportAllocs()
	for b.Loop() {
		h.ServeHTTP(httptest.NewRecorder(), r)
	}
}
