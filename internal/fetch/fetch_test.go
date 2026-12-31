package fetch_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"faviconsvc/internal/fetch"
	"faviconsvc/internal/security"
	"faviconsvc/internal/webtest"
)

func TestIcon(t *testing.T) {
	pattern := func(n int) []byte { return bytes.Repeat([]byte("\x89icon data"), n/10+1)[:n] }
	send := func(data []byte, length bool) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			if length {
				w.Header().Set("Content-Length", fmt.Sprint(len(data)))
			} else {
				w.(http.Flusher).Flush()
			}
			_, _ = w.Write(data)
		}
	}
	web := webtest.New(t)
	for _, size := range []int{0, 1, 511, 512, 513, 256 << 10, 256<<10 + 1, 1 << 20, fetch.MaxIcon} {
		for _, length := range []bool{true, false} {
			web.Site("a.com", send(pattern(size), length))
			for _, address := range []string{"http://a.com/i", "https://a.com/i"} {
				got, _, err := web.Client.Icon(t.Context(), address, fetch.Version{})
				if err != nil || !bytes.Equal(got, pattern(size)) {
					t.Errorf("%s, %d bytes, length stated: %v: got %d bytes, %v", address, size, length, len(got), err)
				}
			}
		}
	}
	for _, length := range []bool{true, false} {
		web.Site("a.com", send(pattern(fetch.MaxIcon+1), length))
		if _, _, err := web.Client.Icon(t.Context(), "https://a.com/i", fetch.Version{}); !errors.Is(err, fetch.ErrTooLarge) {
			t.Errorf("too large, length stated: %v: got %v", length, err)
		}
	}
}

func TestIconCompressed(t *testing.T) {
	web := webtest.New(t)
	web.Site("a.com", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept-Encoding") != "gzip" {
			t.Errorf("Accept-Encoding is %q", r.Header.Get("Accept-Encoding"))
		}
		w.Header().Set("Content-Encoding", "gzip")
		z := gzip.NewWriter(w)
		size := 1000
		if r.URL.Path == "/bomb" {
			size = 200 << 20
		}
		_, _ = io.CopyN(z, zeros{}, int64(size))
		_ = z.Close()
	})
	if file, _, err := web.Client.Icon(t.Context(), "https://a.com/i", fetch.Version{}); err != nil || len(file) != 1000 {
		t.Errorf("got %d bytes, %v", len(file), err)
	}
	if _, _, err := web.Client.Icon(t.Context(), "https://a.com/bomb", fetch.Version{}); !errors.Is(err, fetch.ErrTooLarge) {
		t.Errorf("a file that unpacks to 200 MB: %v", err)
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// A file that is cut off must not be stored as if it were complete.
func TestIconCutOff(t *testing.T) {
	web := webtest.New(t)
	for _, size := range []int{100, 100 << 10, 1 << 20} {
		web.Site("a.com", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", fmt.Sprint(size))
			_, _ = w.Write(make([]byte, size-1))
			panic(http.ErrAbortHandler)
		})
		file, _, err := web.Client.Icon(t.Context(), "http://a.com/i", fetch.Version{})
		if err == nil || !fetch.Temporary(err) {
			t.Errorf("%d bytes: got %d bytes, %v; want a temporary error", size, len(file), err)
		}
	}
}

// Many websites answer with a page and status 200 when there is no icon.
func TestIconIsPage(t *testing.T) {
	web := webtest.New(t)
	var sent atomic.Int64
	for _, start := range []string{"<!DOCTYPE html>", "\xef\xbb\xbf\n <html lang=en>", "<HEAD>", "<script>"} {
		web.Site("a.com", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, start)
			for range 100 {
				n, err := w.Write(bytes.Repeat([]byte("page"), 8<<10))
				if err != nil {
					return
				}
				sent.Add(int64(n))
			}
		})
		if _, _, err := web.Client.Icon(t.Context(), "https://a.com/i", fetch.Version{}); !errors.Is(err, fetch.ErrNotIcon) {
			t.Errorf("%q: %v", start, err)
		}
	}
	if sent.Load() > 4*1<<20 {
		t.Errorf("read %d bytes of pages", sent.Load())
	}
}

func TestNotModified(t *testing.T) {
	const modified = "Wed, 21 Oct 2026 07:28:00 GMT"
	web := webtest.New(t)
	web.Site("a.com", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"v2"`)
		w.Header().Set("Last-Modified", modified)
		if r.Header.Get("If-None-Match") == `"v2"` || r.Header.Get("If-Modified-Since") == modified {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = io.WriteString(w, "<html>new")
	})
	want := fetch.Version{ETag: `"v2"`, Modified: modified}

	page, err := web.Client.Page(t.Context(), "https://a.com/", fetch.Version{ETag: `"v1"`})
	if err != nil || page.Version != want {
		t.Fatalf("got %+v, %v", page, err)
	}
	_ = page.Body.Close()
	for _, known := range []fetch.Version{want, {ETag: `"v2"`}, {Modified: modified}} {
		if _, err := web.Client.Page(t.Context(), "https://a.com/", known); !errors.Is(err, fetch.ErrNotModified) {
			t.Errorf("page: %v", err)
		}
		if _, version, err := web.Client.Icon(t.Context(), "https://a.com/i", known); !errors.Is(err, fetch.ErrNotModified) || version != known {
			t.Errorf("icon: %v, %v", version, err)
		}
	}

	// A website that says so without being asked has a fault.
	web.Site("b.com", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotModified) })
	if _, _, err := web.Client.Icon(t.Context(), "https://b.com/i", fetch.Version{}); errors.Is(err, fetch.ErrNotModified) || err == nil {
		t.Errorf("unexpected 304: %v", err)
	}
}

func TestErrors(t *testing.T) {
	type kind struct{ reached, exists, temporary bool }
	web := webtest.New(t)
	web.Site("a.com", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/lost":
			panic(http.ErrAbortHandler)
		case "/loop":
			http.Redirect(w, r, "/loop", http.StatusFound)
		case "/to-private":
			http.Redirect(w, r, "https://private.com/", http.StatusFound)
		case "/to-nowhere":
			http.Redirect(w, r, "https://nowhere.com/", http.StatusFound)
		case "/page":
			_, _ = io.WriteString(w, "<html>")
		default:
			var status int
			_, _ = fmt.Sscanf(r.URL.Path, "/%d", &status)
			w.WriteHeader(status)
		}
	})
	web.Site("down.com", nil)
	web.Refuse("down.com", webtest.ErrRefused)
	web.Refuse("private.com", fmt.Errorf("%w: 10.0.0.1", security.ErrNotPublic))
	web.Refuse("dns.com", &net.DNSError{Err: "server misbehaving", IsTemporary: true})

	for address, want := range map[string]kind{
		"https://a.com/200":        {true, true, false},
		"https://a.com/403":        {true, true, false},
		"https://a.com/404":        {true, true, false},
		"https://a.com/408":        {true, true, true},
		"https://a.com/429":        {true, true, true},
		"https://a.com/500":        {true, true, true},
		"https://a.com/503":        {true, true, true},
		"https://a.com/lost":       {true, true, true},
		"http://a.com/lost":        {true, true, true},
		"https://a.com/loop":       {true, true, false},
		"https://a.com/to-private": {true, true, false},
		"https://a.com/to-nowhere": {true, true, false},
		"https://down.com/":        {false, true, true},
		"https://nowhere.com/":     {false, false, false},
		"https://private.com/":     {false, false, false},
		"https://dns.com/":         {false, false, true},
	} {
		_, _, err := web.Client.Icon(t.Context(), address, fetch.Version{})
		if got := (kind{fetch.Reached(err), fetch.Exists(err), fetch.Temporary(err)}); got != want {
			t.Errorf("%s: got %+v, want %+v (%v)", address, got, want, err)
		}
	}
	if _, _, err := web.Client.Icon(t.Context(), "https://a.com/page", fetch.Version{}); !errors.Is(err, fetch.ErrNotIcon) || fetch.Temporary(err) {
		t.Errorf("a page instead of an icon: %v", err)
	}
}

func TestBadCertificate(t *testing.T) {
	server := httptest.NewTLSServer(http.NotFoundHandler())
	defer server.Close()
	server.Config.ErrorLog = nil
	client := fetch.New(fetch.Options{Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, network, server.Listener.Addr().String())
	}})
	defer client.Close()
	_, _, err := client.Icon(t.Context(), "https://a.com/i", fetch.Version{})
	if err == nil || fetch.Reached(err) || !fetch.Exists(err) || fetch.Temporary(err) {
		t.Errorf("got %v", err)
	}
}

func TestRedirects(t *testing.T) {
	web := webtest.New(t)
	web.Site("a.com", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			http.Redirect(w, r, "https://www.b.com/en/start?x=1", http.StatusFound)
		case "/loop":
			http.Redirect(w, r, "/loop", http.StatusFound)
		case "/file":
			http.Redirect(w, r, "file:///etc/passwd", http.StatusFound)
		}
	})
	web.Site("www.b.com", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "<html>") })

	page, err := web.Client.Page(t.Context(), "http://a.com/", fetch.Version{})
	if err != nil {
		t.Fatal(err)
	}
	_ = page.Body.Close()
	if got := page.URL.String(); got != "https://www.b.com/en/start?x=1" {
		t.Errorf("address is %s", got)
	}
	web.Requests()
	if _, err := web.Client.Page(t.Context(), "https://a.com/loop", fetch.Version{}); err == nil {
		t.Error("followed an endless redirect")
	}
	if n := len(web.Requests()); n > 10 {
		t.Errorf("%d requests for an endless redirect", n)
	}
	if _, err := web.Client.Page(t.Context(), "https://a.com/file", fetch.Version{}); err == nil {
		t.Error("followed a redirect to a file")
	}
}

func TestPage(t *testing.T) {
	web := webtest.New(t)
	web.Site("a.com", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", r.URL.Query().Get("type"))
		_, _ = io.CopyN(w, zeros{}, 3<<20)
	})
	for kind, want := range map[string]int{
		"text/html; charset=utf-8": fetch.MaxPage,
		"application/xhtml+xml":    fetch.MaxPage,
		"":                         fetch.MaxPage,
		"application/pdf":          0,
		"image/png":                0,
	} {
		page, err := web.Client.Page(t.Context(), "https://a.com/?type="+strings.ReplaceAll(kind, "+", "%2b"), fetch.Version{})
		if err != nil {
			t.Fatal(err)
		}
		if n, err := io.Copy(io.Discard, page.Body); int(n) != want || err != nil {
			t.Errorf("%q: read %d bytes, %v; want %d", kind, n, err, want)
		}
		_ = page.Body.Close()
	}
}

// The icon should come through the connection of the page.
func TestConnectionIsUsedAgain(t *testing.T) {
	for _, scheme := range []string{"http", "https"} {
		synctest.Test(t, func(t *testing.T) {
			web := webtest.New(t)
			web.Site("a.com", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, "<html>"+strings.Repeat("text ", 10<<10))
			})
			page, err := web.Client.Page(t.Context(), scheme+"://a.com/", fetch.Version{})
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.CopyN(io.Discard, page.Body, 100)
			_ = page.Body.Close()
			for range 3 {
				synctest.Wait() // the connection becomes free
				_, _, _ = web.Client.Icon(t.Context(), scheme+"://a.com/i", fetch.Version{})
			}
			if n := web.Dials(); n != 1 {
				t.Errorf("%s: %d connections for a page and 3 icons", scheme, n)
			}
		})
	}
}

func TestSlowPageIsLeft(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		web := webtest.New(t)
		web.Site("a.com", func(w http.ResponseWriter, r *http.Request) {
			for r.Context().Err() == nil {
				_, _ = io.WriteString(w, "<html>")
				w.(http.Flusher).Flush()
				time.Sleep(time.Second)
			}
		})
		start := time.Now()
		page, err := web.Client.Page(t.Context(), "http://a.com/", fetch.Version{})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.CopyN(io.Discard, page.Body, 6)
		_ = page.Body.Close()
		if took := time.Since(start); took > time.Second {
			t.Errorf("waited %v for the rest of a page", took)
		}
	})
}

// In v1.0.5 connections stayed open for as long as the other side wanted.
func TestIdleConnectionsAreClosed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var open atomic.Int64
		web := webtest.New(t)
		client := fetch.New(fetch.Options{Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := web.Dial(ctx, network, address)
			if err != nil {
				return nil, err
			}
			open.Add(1)
			return &counted{Conn: conn, open: &open}, nil
		}})
		for i := range 100 {
			host := fmt.Sprintf("site%d.com", i)
			web.Files(host, map[string]string{"/i": "icon"})
			if _, _, err := client.Icon(t.Context(), "http://"+host+"/i", fetch.Version{}); err != nil {
				t.Fatal(err)
			}
		}
		if n := open.Load(); n > 64 {
			t.Errorf("%d connections are open", n)
		}
		time.Sleep(11 * time.Second)
		synctest.Wait()
		if n := open.Load(); n != 0 {
			t.Errorf("%d connections are open after a while", n)
		}
	})
}

type counted struct {
	net.Conn
	open   *atomic.Int64
	closed atomic.Bool
}

func (c *counted) Close() error {
	if !c.closed.Swap(true) {
		c.open.Add(-1)
	}
	return c.Conn.Close()
}

func TestSilentWebsite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		web := webtest.New(t)
		web.Site("a.com", func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
		start := time.Now()
		_, _, err := web.Client.Icon(t.Context(), "https://a.com/i", fetch.Version{})
		if !fetch.Temporary(err) || !fetch.Reached(err) {
			t.Errorf("got %v", err)
		}
		if took := time.Since(start); took > 10*time.Second {
			t.Errorf("waited %v", took)
		}
	})
}

// Large files are read a few at a time. Small ones do not have to wait for them.
func TestFewLargeFilesAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		web := webtest.New(t)
		var large atomic.Int64
		release := make(chan struct{})
		web.Files("a.com", map[string]string{"/small": "icon"})
		done := make(chan error)
		for i := range 10 {
			web.Site(fmt.Sprintf("large%d.com", i), func(w http.ResponseWriter, _ *http.Request) {
				for range 2 << 10 {
					_, _ = w.Write(make([]byte, 1<<10))
				}
				large.Add(1)
				<-release
			})
			go func() {
				_, _, err := web.Client.Icon(t.Context(), fmt.Sprintf("http://large%d.com/large", i), fetch.Version{})
				done <- err
			}()
		}
		synctest.Wait()
		if n := large.Load(); n != 4 {
			t.Errorf("%d large files are read at once, want 4", n)
		}
		if _, _, err := web.Client.Icon(t.Context(), "https://a.com/small", fetch.Version{}); err != nil {
			t.Errorf("small file: %v", err)
		}
		close(release)
		for range 10 {
			if err := <-done; err != nil {
				t.Error(err)
			}
		}
	})
}

// Without test options, nothing on this machine or in its network can be reached,
// not even through a redirect.
func TestPrivateAddresses(t *testing.T) {
	reached := false
	private := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	defer private.Close()
	client := fetch.New(fetch.Options{})
	defer client.Close()
	port := private.URL[strings.LastIndex(private.URL, ":"):]
	for _, host := range []string{"127.0.0.1", "localhost", "[::ffff:127.0.0.1]", "10.0.0.1", "169.254.169.254", "0.0.0.0"} {
		if _, err := client.Page(t.Context(), "http://"+host+port+"/", fetch.Version{}); !errors.Is(err, security.ErrNotPublic) {
			t.Errorf("%s: %v", host, err)
		}
	}
	if reached {
		t.Error("a private address was reached")
	}

	// The first address is public in this test, the second is not.
	server := httptest.NewServer(http.RedirectHandler(private.URL, http.StatusFound))
	defer server.Close()
	dialer := net.Dialer{Control: security.DialControl}
	client = fetch.New(fetch.Options{Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
		if address == "a.com:80" {
			return new(net.Dialer).DialContext(ctx, network, server.Listener.Addr().String())
		}
		return dialer.DialContext(ctx, network, address)
	}})
	defer client.Close()
	if _, err := client.Page(t.Context(), "http://a.com/", fetch.Version{}); !errors.Is(err, security.ErrNotPublic) {
		t.Errorf("redirect: %v", err)
	}
	if reached {
		t.Error("a private address was reached through a redirect")
	}
}

func TestProxy(t *testing.T) {
	var asked []string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.String())
		_, _ = io.WriteString(w, "icon")
	}))
	defer proxy.Close()
	for _, name := range []string{"HTTP_PROXY", "http_proxy"} {
		t.Setenv(name, proxy.URL)
	}
	for _, name := range []string{"NO_PROXY", "no_proxy", "HTTPS_PROXY", "https_proxy", "REQUEST_METHOD"} {
		t.Setenv(name, "")
	}
	client := fetch.New(fetch.Options{})
	defer client.Close()
	if file, _, err := client.Icon(t.Context(), "http://93.184.216.34/i", fetch.Version{}); err != nil || string(file) != "icon" {
		t.Errorf("got %q, %v", file, err)
	}
	if _, _, err := client.Icon(t.Context(), "http://10.0.0.1/i", fetch.Version{}); !errors.Is(err, security.ErrNotPublic) {
		t.Errorf("a private address through the proxy: %v", err)
	}
	if got := strings.Join(asked, " "); got != "http://93.184.216.34/i" {
		t.Errorf("the proxy was asked for %s", got)
	}
}
