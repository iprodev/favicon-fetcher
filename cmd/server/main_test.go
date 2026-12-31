package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"faviconsvc/internal/cache"
	"faviconsvc/internal/icons"
	"faviconsvc/internal/webtest"
	"faviconsvc/pkg/logger"
)

func noEnv(string) string { return "" }

func TestParseDefaults(t *testing.T) {
	o, err := parse(nil, noEnv, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	want := options{
		addr: ":9090", cacheDir: "./cache", cacheTTL: 24 * time.Hour, memoryCache: 8 << 20,
		browserMaxAge: 24 * time.Hour, cdnMaxAge: 24 * time.Hour, etag: true,
		janitorInterval: 30 * time.Minute, logLevel: "info", trustedProxies: "private",
	}
	if fmt.Sprint(*o) != fmt.Sprint(want) {
		t.Errorf("got  %+v\nwant %+v", *o, want)
	}
}

// Every option of earlier versions still has to work.
func TestParse(t *testing.T) {
	o, err := parse(strings.Fields(`-addr 127.0.0.1:80 -cache-dir /c -cache-ttl 1h -browser-max-age 2h -cdn-smax-age 3h
		-etag=false -janitor-interval 0 -max-cache-size-bytes 1073741824 -log-level debug -rate-limit 100 -rate-limit-burst 200
		-ip-rate-limit 10 -ip-rate-limit-burst 20 -memory-cache-bytes 0 -trusted-proxies 203.0.113.7,2001:db8::/32`), noEnv, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if o.addr != "127.0.0.1:80" || o.cacheDir != "/c" || o.cacheTTL != time.Hour || o.browserMaxAge != 2*time.Hour || o.cdnMaxAge != 3*time.Hour ||
		o.etag || o.janitorInterval != 0 || o.maxCacheSize != 1<<30 || o.logLevel != "debug" || o.memoryCache != 0 {
		t.Errorf("got %+v", o)
	}
	if l := o.limits; l.Rate != 100 || l.Burst != 200 || l.IPRate != 10 || l.IPBurst != 20 ||
		!slices.Equal(l.TrustedProxies, []netip.Prefix{netip.MustParsePrefix("203.0.113.7/32"), netip.MustParsePrefix("2001:db8::/32")}) {
		t.Errorf("got the limits %+v", l)
	}
}

func TestParseAddress(t *testing.T) {
	env := func(name string) string { return map[string]string{"PORT": "1234", "CACHE_DIR": "/from/env"}[name] }
	for _, tt := range []struct {
		args, addr, dir string
		env             func(string) string
	}{
		{"", ":9090", "./cache", noEnv},
		{"-port 8080", ":8080", "./cache", noEnv},
		{"", ":1234", "/from/env", env},
		{"-port 8080 -cache-dir x", ":8080", "x", env},
		{"-port 8080 -addr [::1]:5", "[::1]:5", "/from/env", env},
	} {
		o, err := parse(strings.Fields(tt.args), tt.env, io.Discard)
		if err != nil || o.addr != tt.addr || o.cacheDir != tt.dir {
			t.Errorf("%q: got %+v, %v; want %s and %s", tt.args, o, err, tt.addr, tt.dir)
		}
	}
	if o, _ := parse([]string{"-cache-ttl", "2h"}, noEnv, io.Discard); o.browserMaxAge != 2*time.Hour || o.cdnMaxAge != 2*time.Hour {
		t.Errorf("max-age is %v and %v, want the TTL", o.browserMaxAge, o.cdnMaxAge)
	}
}

func TestParseMistakes(t *testing.T) {
	for args, want := range map[string]string{
		"-no-such-option":          "not defined",
		"-cache-ttl tomorrow":      "invalid value",
		"start":                    `unexpected argument "start"`,
		"-trusted-proxies 1.2.3":   `-trusted-proxies: "1.2.3" is not an address or a network`,
		"-trusted-proxies private": "",
		"-trusted-proxies none":    "",
	} {
		var output bytes.Buffer
		o, err := parse(strings.Fields(args), noEnv, &output)
		if (err != nil) != (want != "") || !strings.Contains(output.String(), want) {
			t.Errorf("%q: %v\n%s", args, err, output.String())
		}
		if args == "-trusted-proxies none" && (o.limits.TrustedProxies == nil || len(o.limits.TrustedProxies) != 0) {
			t.Errorf("none means %v", o.limits.TrustedProxies)
		}
	}
	var output bytes.Buffer
	if _, err := parse([]string{"-help"}, noEnv, &output); !errors.Is(err, flag.ErrHelp) || !strings.Contains(output.String(), "-max-cache-size-bytes") {
		t.Errorf("%v\n%s", err, output.String())
	}
}

func newRoutes(t *testing.T, args string) http.Handler {
	t.Helper()
	o, err := parse(strings.Fields(args), noEnv, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	web := webtest.New(t)
	disk, err := cache.OpenDisk(t.TempDir(), time.Hour, 0)
	if err != nil {
		t.Fatal(err)
	}
	return routes(o, icons.New(icons.Config{TTL: time.Hour, Memory: 1 << 20, Disk: disk, Web: web.Client}))
}

func get(h http.Handler, target string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
	return w
}

func TestRoutes(t *testing.T) {
	logger.SetOutput(io.Discard)
	defer logger.SetOutput(os.Stdout)
	h := newRoutes(t, "")
	for target, want := range map[string]string{
		"/health":            `200 application/json {"status":"ok"}`,
		"/favicons?sz=16":    "200 image/png \x89PNG",
		"/metrics":           "200 text/plain; version=0.0.4; charset=utf-8 # HELP favicon_build_info",
		"/":                  "404 text/plain; charset=utf-8 404",
		"/favicons/":         "404 text/plain; charset=utf-8 404",
		"/../../etc/passwd2": "307 ",
	} {
		w := get(h, target)
		if got := fmt.Sprintf("%d %s %s", w.Code, w.Header().Get("Content-Type"), w.Body); !strings.HasPrefix(got, want) {
			t.Errorf("%s: got %.90q, want %q", target, got, want)
		}
	}
}

// In v1.0.5 a busy server told Docker and Kubernetes that it was broken.
func TestOnlyIconsAreLimited(t *testing.T) {
	logger.SetOutput(io.Discard)
	defer logger.SetOutput(os.Stdout)
	h := newRoutes(t, "-rate-limit 1 -rate-limit-burst 3 -ip-rate-limit 1 -ip-rate-limit-burst 3")
	limited := 0
	for range 10 {
		if w := get(h, "/favicons"); w.Code == http.StatusTooManyRequests {
			limited++
			if w.Header().Get("Retry-After") != "1" {
				t.Errorf("Retry-After is %q", w.Header().Get("Retry-After"))
			}
		}
	}
	if limited < 6 {
		t.Errorf("%d of 10 requests were limited, want 7", limited)
	}
	for range 10 {
		for _, target := range []string{"/health", "/metrics"} {
			if w := get(h, target); w.Code != http.StatusOK {
				t.Fatalf("%s: status %d while others are limited", target, w.Code)
			}
		}
	}
}

func TestRequestsAreLogged(t *testing.T) {
	var output bytes.Buffer
	logger.SetOutput(&output)
	defer logger.SetOutput(os.Stdout)
	h := newRoutes(t, "")
	get(h, "/favicons?url=x%0a[2026]")
	get(h, "/nothing")
	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], "INFO: GET /favicons?url=x%0a[2026] 200 ") || !strings.Contains(lines[1], "GET /nothing 404 ") {
		t.Errorf("got %q", lines)
	}
	output.Reset()
	logger.SetLevel(logger.WARN)
	defer logger.SetLevel(logger.INFO)
	if w := get(h, "/health"); w.Code != http.StatusOK || output.Len() > 0 {
		t.Errorf("status %d, logged %q", w.Code, output.String())
	}
}

func TestMemoryLimit(t *testing.T) {
	const service = "0::/system.slice/favicon-server.service\n"
	for _, tt := range []struct {
		name  string
		files map[string]string
		want  int64
	}{
		{"no control groups", nil, 0},
		{"container", map[string]string{"proc/self/cgroup": "0::/\n", "sys/fs/cgroup/memory.max": "104857600\n"}, 100 << 20},
		{"container without limit", map[string]string{"proc/self/cgroup": "0::/\n", "sys/fs/cgroup/memory.max": "max\n"}, 0},
		{"service", map[string]string{"proc/self/cgroup": service, "sys/fs/cgroup/system.slice/favicon-server.service/memory.max": "2000000"}, 2000000},
		{"limit of the group around it", map[string]string{
			"proc/self/cgroup": service,
			"sys/fs/cgroup/system.slice/favicon-server.service/memory.max": "2000000",
			"sys/fs/cgroup/system.slice/memory.max":                        "1000000",
		}, 1000000},
		{"group outside of the container", map[string]string{"proc/self/cgroup": "0::/../../other\n", "sys/fs/cgroup/memory.max": "1000000"}, 1000000},
		{"older version", map[string]string{"proc/self/cgroup": "5:memory:/docker/1\n", "sys/fs/cgroup/memory/memory.limit_in_bytes": "1000000"}, 1000000},
		{"older version without limit", map[string]string{"sys/fs/cgroup/memory/memory.limit_in_bytes": "9223372036854771712"}, 0},
		{"nonsense", map[string]string{"proc/self/cgroup": "0::", "sys/fs/cgroup/memory.max": "?"}, 0},
	} {
		root := t.TempDir()
		for name, content := range tt.files {
			file := filepath.Join(root, name)
			if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if got := memoryLimit(root); got != tt.want {
			t.Errorf("%s: got %d, want %d", tt.name, got, tt.want)
		}
	}
}

func TestRun(t *testing.T) {
	logger.SetOutput(io.Discard)
	defer logger.SetOutput(os.Stdout)
	o, err := parse([]string{"-addr", "127.0.0.1:0", "-cache-dir", filepath.Join(t.TempDir(), "cache")}, noEnv, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err := run(ctx, o); err != nil {
		t.Errorf("a normal end returns %v", err)
	}

	o.addr = "256.0.0.1:x"
	if err := run(t.Context(), o); err == nil {
		t.Error("started with an impossible address")
	}
	o.cacheDir = os.Args[0]
	if err := run(t.Context(), o); err == nil || !strings.Contains(err.Error(), "cache directory") {
		t.Errorf("a file as the cache directory: %v", err)
	}
}
