package discovery

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

func mustURL(t testing.TB, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func parse(t testing.TB, page, address string) []Icon {
	t.Helper()
	icons, err := Parse(strings.NewReader(page), mustURL(t, address))
	if err != nil {
		t.Error(err)
	}
	return icons
}

func TestParse(t *testing.T) {
	const at = "https://www.example.com/en/page.html"
	tests := []struct {
		name, page string
		want       []Icon
	}{
		{"nothing", `<html><head><title>x</title></head><body></body></html>`, nil},
		{"simple", `<head><link rel="icon" href="/a.png"></head>`, []Icon{{URL: "https://www.example.com/a.png"}}},
		{"relative to the page", `<link rel=icon href=a.png>`, []Icon{{URL: "https://www.example.com/en/a.png"}}},
		{"other host", `<link rel=icon href="//cdn.example.net/a.png?b=1&amp;c=2#d">`, []Icon{{URL: "https://cdn.example.net/a.png?b=1&c=2"}}},
		{"base", `<base href="https://cdn.example.net/x/"><link rel=icon href=a.png>`, []Icon{{URL: "https://cdn.example.net/x/a.png"}}},
		{"only the first base counts, wherever it is", `<link rel=icon href=a.png><base target=_top><base href="/1/"><base href="/2/">`, []Icon{{URL: "https://www.example.com/1/a.png"}}},
		{"capitals and spaces", `<LINK REL=" Shortcut  ICON " HREF=" /a.ico " SIZES="16X16 48X48">`, []Icon{{URL: "https://www.example.com/a.ico", Size: 48}}},
		{"drawing by type", `<link rel=icon type="image/svg+xml" href="/icon">`, []Icon{{URL: "https://www.example.com/icon", Vector: true}}},
		{"drawing by name, with a version", `<link rel=icon href="/icon.svg?v=2" sizes=any>`, []Icon{{URL: "https://www.example.com/icon.svg?v=2", Vector: true}}},
		{"home screen", `<link rel="apple-touch-icon-precomposed" sizes="180x180" href="/t.png">`, []Icon{{URL: "https://www.example.com/t.png", Size: 180, Touch: true}}},
		{"both kinds at once", `<link rel="apple-touch-icon icon" href="/t.png">`, []Icon{{URL: "https://www.example.com/t.png"}}},
		{"dark pages", `<link rel=icon href=/d.png media="(prefers-color-scheme: dark)"><link rel=icon href=/l.png media="(prefers-color-scheme:light)">`, []Icon{{URL: "https://www.example.com/d.png", Dark: true}, {URL: "https://www.example.com/l.png"}}},
		{"the same address twice", `<link rel=apple-touch-icon sizes=57x57 href=/a.png><link rel=icon sizes=32x32 href=/a.png>`, []Icon{{URL: "https://www.example.com/a.png", Size: 57}}},
		{"inline", `<link rel=icon href="data:image/svg+xml,<svg/>">`, []Icon{{URL: "data:image/svg+xml,<svg/>", Vector: true}}},
		{"not icons", `<link rel=stylesheet href=/a.css><link rel=mask-icon href=/m.svg><link rel=icon><link href=/x.png><link rel=icon href="">`, nil},
		{"unusable addresses", `<link rel=icon href="javascript:x"><link rel=icon href="blob:x"><link rel=icon href="ftp://a.b/c"><link rel=icon href="http://%zz/">`, nil},
		{"inside a script or comment", `<script>"<link rel=icon href=/a.png>"</script><!-- <link rel=icon href=/b.png> --><link rel=icon href=/c.png>`, []Icon{{URL: "https://www.example.com/c.png"}}},
		{"in the body, if the head has none", `<head></head><body><link rel=icon href=/a.png>`, []Icon{{URL: "https://www.example.com/a.png"}}},
		{"not in the body, if the head has one", `<head><link rel=icon href=/a.png></head><body><link rel=icon href=/b.png>`, []Icon{{URL: "https://www.example.com/a.png"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := parse(t, tt.page, at); !reflect.DeepEqual(got, tt.want) && len(got)+len(tt.want) > 0 {
				t.Errorf("got  %+v\nwant %+v", got, tt.want)
			}
		})
	}
}

// The body of a page can be large. It must not be downloaded for nothing.
func TestParseStopsAfterTheHead(t *testing.T) {
	for _, end := range []string{"</head>", "<body>"} {
		read := 0
		head := `<head><link rel=icon href=/a.png>` + end
		page := io.MultiReader(strings.NewReader(head), readerFunc(func(p []byte) (int, error) {
			read += len(p)
			for i := range p {
				p[i] = ' '
			}
			return len(p), nil
		}))
		if icons, err := Parse(page, mustURL(t, "https://a.com/")); len(icons) != 1 || err != nil {
			t.Fatalf("%d icons, %v; want 1", len(icons), err)
		}
		if read > 0 {
			t.Errorf("read %d bytes after %s", read, end)
		}
	}
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

func TestParseKeepsWhatItHasOnError(t *testing.T) {
	cutOff := errors.New("cut off")
	page := io.MultiReader(strings.NewReader(`<link rel=icon href=/a.png>`), readerFunc(func([]byte) (int, error) { return 0, cutOff }))
	if icons, err := Parse(page, mustURL(t, "https://a.com/")); len(icons) != 1 || !errors.Is(err, cutOff) {
		t.Errorf("%d icons, %v; want 1 and the error", len(icons), err)
	}

	// A script of several megabytes is where a page ends for us.
	page = strings.NewReader(`<link rel=icon href=/a.png><script>` + strings.Repeat("x", 2<<20) + `</script><link rel=icon href=/b.png>`)
	if icons, err := Parse(page, mustURL(t, "https://a.com/")); len(icons) != 1 || err != nil {
		t.Errorf("%d icons, %v; want 1", len(icons), err)
	}
}

// In v1.0.5 a page with 3000 icons made the server send 3000 requests.
func TestParseLimitsIcons(t *testing.T) {
	var page strings.Builder
	for i := range 3000 {
		fmt.Fprintf(&page, `<link rel=icon href="//victim.example/%d.png"><link rel=icon href="data:,%d">`, i, i)
	}
	icons := parse(t, page.String(), "https://a.com/")
	inline := 0
	for _, icon := range icons {
		if isInline(icon.URL) {
			inline++
		}
	}
	if len(icons) != maxIcons || inline != maxInline {
		t.Errorf("%d icons, %d of them inline; want %d and %d", len(icons), inline, maxIcons, maxInline)
	}
}

func TestInline(t *testing.T) {
	for address, want := range map[string]string{
		"data:image/svg+xml,<svg width='100%' height=\"100%\"/>": `<svg width='100%' height="100%"/>`,
		"data:image/svg+xml,%3Csvg%20a=%22%C3%A9%22/%3E":         `<svg a="é"/>`,
		"DATA:image/svg+xml;charset=utf-8,<svg/>":                `<svg/>`,
		"data:image/png;base64,aWNvbg==":                         "icon",
		"data:image/png;base64,aWNvbg":                           "icon",
		"data:image/png;Base64 ,aWNv\n  bg%3D%3D":                "icon",
		"data:,":                          "",
		"data:":                           "",
		"data:image/png;base64,":          "",
		"data:image/svg+xml,100%":         "100%",
		"data:image/svg+xml,50%zz,%4a%4B": "50%zz,JK",
	} {
		got, ok := Icon{URL: address}.Inline()
		if !ok || string(got) != want {
			t.Errorf("%q: got %q, %v; want %q", address, got, ok, want)
		}
	}
	if _, ok := (Icon{URL: "https://a.com/data:,"}).Inline(); ok {
		t.Error("an ordinary address was taken for an inline icon")
	}
	if icons := parse(t, `<link rel=icon href="data:,`+strings.Repeat("x", maxInlineSize)+`"><link rel=icon href=/a.png>`, "https://a.com/"); len(icons) != 1 {
		t.Errorf("got %d icons, want 1: the inline one is too large", len(icons))
	}
}

func TestRank(t *testing.T) {
	icon := func(url string, size int) Icon { return Icon{URL: url, Size: size} }
	touch := func(url string, size int) Icon { return Icon{URL: url, Size: size, Touch: true} }
	full := []Icon{icon("16.png", 16), icon("32.png", 32), icon("192.png", 192), icon("512.png", 512), touch("180.png", 180), icon("x.ico", 0)}

	tests := []struct {
		name  string
		icons []Icon
		size  int
		want  string
	}{
		{"the size itself", full, 32, "32.png x.ico 192.png 180.png 512.png 16.png"},
		{"the next larger one", full, 33, "x.ico 192.png 180.png 512.png 32.png 16.png"},
		{"unknown before home screen", full, 64, "x.ico 192.png 180.png 512.png 32.png 16.png"},
		{"small", full, 16, "16.png 32.png x.ico 192.png 180.png 512.png"},
		{"large", full, 256, "512.png 192.png 180.png x.ico 32.png 16.png"},
		{"a drawing first", append([]Icon{{URL: "a.svg", Vector: true}}, full...), 32, "a.svg 32.png x.ico 192.png 180.png 512.png 16.png"},
		{"dark last", []Icon{{URL: "dark.svg", Vector: true, Dark: true}, icon("16.png", 16)}, 32, "16.png dark.svg"},
		{"home screen instead of scaling up", []Icon{icon("32.png", 32), touch("t.png", 0)}, 64, "t.png 32.png"},
		{"home screen instead of something huge", []Icon{icon("1024.png", 1024), touch("t.png", 0)}, 64, "t.png 1024.png"},
		{"the last of equal ones", []Icon{icon("a.png", 32), icon("b.png", 32)}, 32, "b.png a.png"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			for _, i := range Rank(tt.icons, tt.size) {
				got = append(got, i.URL)
			}
			if s := strings.Join(got, " "); s != tt.want {
				t.Errorf("got  %s\nwant %s", s, tt.want)
			}
		})
	}
}

func TestParent(t *testing.T) {
	for host, want := range map[string]string{
		"docker.com": "", "www.docker.com": "", "app.docker.com": "docker.com", "a.b.docker.com": "docker.com",
		"example.co.uk": "", "app.example.co.uk": "example.co.uk", "example.com.au": "", "example.co.ir": "",
		"someone.github.io": "", "myapp.pages.dev": "", "docs.someone.github.io": "someone.github.io",
		"com": "", "93.184.216.34": "", "xn--mgbh0fb.xn--mgba3a4f16a": "",
	} {
		if got := Parent(host); got != want {
			t.Errorf("Parent(%s) = %q, want %q", host, got, want)
		}
	}
}

func FuzzParse(f *testing.F) {
	f.Add(`<base href=/x><link rel="shortcut icon" sizes="1x2 any" href="a.svg?b#c" type=svg media=dark>`)
	base := mustURL(f, "https://a.com/")
	f.Fuzz(func(t *testing.T, page string) {
		icons, _ := Parse(strings.NewReader(page), base)
		for _, icon := range Rank(icons, 32) {
			if _, inline := icon.Inline(); !inline && !strings.HasPrefix(icon.URL, "http") {
				t.Errorf("address %q", icon.URL)
			}
		}
	})
}

func BenchmarkParse(b *testing.B) {
	page := `<!doctype html><html><head><meta charset=utf-8>` + strings.Repeat(`<meta name=description content="some text about this page">`, 20) +
		`<script>` + strings.Repeat("var x = 1;", 500) + `</script><link rel=icon href=/a.png></head>` + strings.Repeat("<p>text</p>", 5000)
	base := mustURL(b, "https://a.com/")
	b.ReportAllocs()
	for b.Loop() {
		if icons, _ := Parse(strings.NewReader(page), base); len(icons) != 1 {
			b.Fatal("icon not found")
		}
	}
}
