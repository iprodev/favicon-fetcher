package metrics

import (
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// read returns all series of the page, and fails if the page breaks the rules of
// the format.
func read(t testing.TB, version string) map[string]float64 {
	t.Helper()
	rec := httptest.NewRecorder()
	Handler(version)(rec, nil)
	if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/plain; version=0.0.4") {
		t.Errorf("Content-Type is %q", got)
	}
	sample := regexp.MustCompile(`^([a-z_]+)(\{(?:[a-z_]+="(?:[^"\\\n]|\\["\\n])*",?)+\})? (\S+)$`)
	series, types, family := map[string]float64{}, map[string]string{}, ""
	for line := range strings.Lines(rec.Body.String()) {
		line = strings.TrimSuffix(line, "\n")
		if rest, ok := strings.CutPrefix(line, "# TYPE "); ok {
			name, kind, _ := strings.Cut(rest, " ")
			if types[name] != "" {
				t.Errorf("%s occurs twice", name)
			}
			types[name], family = kind, name
			continue
		}
		if strings.HasPrefix(line, "# HELP ") {
			continue
		}
		m := sample.FindStringSubmatch(line)
		if m == nil {
			t.Errorf("not a valid line: %q", line)
			continue
		}
		name := m[1]
		if types[family] == "histogram" {
			name = strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(name, "_bucket"), "_sum"), "_count")
		}
		if name != family {
			t.Errorf("%s is below %s", m[1], family)
		}
		if kind := types[family]; kind == "counter" != strings.HasSuffix(family, "_total") {
			t.Errorf("%s is a %s", family, kind)
		}
		value, err := strconv.ParseFloat(m[3], 64)
		if err != nil {
			t.Errorf("%q: %v", line, err)
		}
		if _, ok := series[m[1]+m[2]]; ok {
			t.Errorf("%s occurs twice", m[1]+m[2])
		}
		series[m[1]+m[2]] = value
	}
	return series
}

func TestRequests(t *testing.T) {
	h := Track("/favicons", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/slow":
			time.Sleep(30 * time.Millisecond)
		case "/missing":
			http.NotFound(w, r)
		case "/busy":
			if got := read(t, "")["favicon_requests_in_flight"]; got != 1 {
				t.Errorf("%g requests in flight, want 1", got)
			}
		case "/broken":
			panic(http.ErrAbortHandler)
		}
	}))
	before := read(t, "")
	for _, path := range []string{"/", "/slow", "/missing", "/busy", "/broken"} {
		func() {
			defer func() { _ = recover() }()
			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
		}()
	}
	after := read(t, "")

	const duration = "favicon_request_duration_milliseconds"
	for name, want := range map[string]float64{
		"favicon_requests_total":                                          5,
		"favicon_requests_in_flight":                                      0,
		`favicon_requests_by_status_total{status="OK",code="200"}`:        4,
		`favicon_requests_by_status_total{status="Not Found",code="404"}`: 1,
		duration + `_count{path="/favicons"}`:                             5,
		duration + `_bucket{path="/favicons",le="+Inf"}`:                  5,
	} {
		if got := after[name] - before[name]; got != want {
			t.Errorf("%s rose by %g, want %g", name, got, want)
		}
	}
	if sum := after[duration+`_sum{path="/favicons"}`]; sum < 30 || sum > 5000 {
		t.Errorf("the requests took %g ms in total", sum)
	}
	last := -1.0
	for _, le := range []string{"1", "5", "10", "25", "50", "100", "250", "500", "1000", "2500", "5000", "+Inf"} {
		n, ok := after[fmt.Sprintf("%s_bucket{path=%q,le=%q}", duration, "/favicons", le)]
		if !ok || n < last {
			t.Errorf("bucket %s has %g requests after %g", le, n, last)
		}
		last = n
	}
}

// In v1.0.5 each path that a visitor made up became a line that stayed for ever,
// and a quotation mark in it could add lines of any kind.
func TestSeriesDoNotGrow(t *testing.T) {
	h := Track("other", http.NotFoundHandler())
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	before := slices.Sorted(maps.Keys(read(t, "")))
	for i := range 1000 {
		path := fmt.Sprintf("/%d%%22%%7D%%201%%0Afavicon_up%%201", i)
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
	}
	if after := slices.Sorted(maps.Keys(read(t, ""))); !slices.Equal(before, after) {
		t.Errorf("%d series became %d", len(before), len(after))
	}
}

func TestLabelsAreEscaped(t *testing.T) {
	series := read(t, "1.0\"} 5\nevil 1\\")
	if got := series[`favicon_build_info{version="1.0\"} 5\nevil 1\\"}`]; got != 1 {
		t.Errorf("got %v", series)
	}
}

// In v1.0.5 these numbers were always 0.
func TestCounters(t *testing.T) {
	before := read(t, "")
	MemoryHits.Add(6)
	DiskHits.Add(3)
	CacheMisses.Add(1)
	IconFetches.Add(4)
	IconFetchErrors.Add(2)
	UnusableIcons.Add(1)
	LimitedByIP.Add(5)
	LimitedGlobally.Add(7)
	CandidatesFound.Add(10)
	CandidatesProcessed.Add(8)
	CacheEvictions.Add(2)
	CacheSize.Set(12345)
	after := read(t, "")
	for name, want := range map[string]float64{
		"favicon_cache_hits_total":                               9,
		`favicon_cache_hits_by_tier_total{tier="memory"}`:        6,
		`favicon_cache_hits_by_tier_total{tier="disk"}`:          3,
		"favicon_cache_misses_total":                             1,
		"favicon_icon_fetches_total":                             4,
		"favicon_icon_fetch_errors_total":                        2,
		"favicon_errors_total":                                   15,
		`favicon_errors_by_type_total{type="rate_limit_ip"}`:     5,
		`favicon_errors_by_type_total{type="rate_limit_global"}`: 7,
		`favicon_errors_by_type_total{type="icon_fetch"}`:        2,
		`favicon_errors_by_type_total{type="icon_unusable"}`:     1,
		"favicon_candidates_found_total":                         10,
		"favicon_candidates_processed_total":                     8,
		"favicon_cache_evictions_total":                          2,
	} {
		if got := after[name] - before[name]; got != want {
			t.Errorf("%s rose by %g, want %g", name, got, want)
		}
	}
	if got := after["favicon_cache_size_bytes"]; got != 12345 {
		t.Errorf("the cache size is %g", got)
	}
	hits, misses := after["favicon_cache_hits_total"], after["favicon_cache_misses_total"]
	if got := after["favicon_cache_hit_rate"]; got < hits/(hits+misses)-0.001 || got > hits/(hits+misses)+0.001 {
		t.Errorf("the hit rate is %g", got)
	}
	if after["favicon_uptime_seconds"] < before["favicon_uptime_seconds"] {
		t.Error("the uptime went backwards")
	}
}

func TestRecorder(t *testing.T) {
	w := httptest.NewRecorder()
	rec := Record(w)
	if Record(rec) != rec {
		t.Error("a recorder was wrapped again")
	}
	_, _ = io.WriteString(rec, "x")
	if rec.Status != http.StatusOK {
		t.Errorf("status %d, want 200", rec.Status)
	}
	if err := http.NewResponseController(rec).Flush(); err != nil || !w.Flushed {
		t.Errorf("the original writer cannot be reached: %v", err)
	}
}

func TestConcurrent(t *testing.T) {
	h := Track("/favicons", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	before := read(t, "")["favicon_requests_total"]
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 200 {
				h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
			}
			read(t, "")
		})
	}
	wg.Wait()
	if got := read(t, "")["favicon_requests_total"] - before; got != 1600 {
		t.Errorf("counted %g requests, want 1600", got)
	}
}

func BenchmarkTrack(b *testing.B) {
	h := Track("/favicons", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	w, r := httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil)
	b.ReportAllocs()
	for b.Loop() {
		h.ServeHTTP(w, r)
	}
}
