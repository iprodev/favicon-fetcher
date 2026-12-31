// Package metrics counts what the server does and shows it to Prometheus.
//
// The set of series is fixed, so visitors cannot make it grow.
package metrics

import (
	"bytes"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Value is a number that can be changed from many goroutines.
type Value struct{ n atomic.Int64 }

// Add adds n.
func (v *Value) Add(n int64) { v.n.Add(n) }

// Set replaces the number.
func (v *Value) Set(n int64) { v.n.Store(n) }

// Get returns the number.
func (v *Value) Get() int64 { return v.n.Load() }

// The numbers that other packages change.
var (
	// MemoryHits and DiskHits count icons served without visiting a website.
	MemoryHits, DiskHits Value
	// CacheMisses counts requests that had to wait for a website.
	CacheMisses    Value
	CacheSize      Value
	CacheEvictions Value

	// IconFetches counts downloads of icons, IconFetchErrors those that failed.
	IconFetches, IconFetchErrors Value
	// CandidatesFound counts icons named by pages, CandidatesProcessed those tried.
	CandidatesFound, CandidatesProcessed Value

	LimitedByIP, LimitedGlobally Value
	// UnusableIcons counts files that could not be decoded.
	UnusableIcons Value
)

var (
	started  = time.Now()
	inFlight Value
	statuses [600]Value
)

// limits are the upper bounds of the duration buckets, in milliseconds.
var limits = [...]float64{1, 5, 10, 25, 50, 100, 250, 500, 1000, 2500, 5000}

type histogram struct {
	path    string
	buckets [len(limits) + 1]Value
	micros  Value
}

var (
	histogramsMu sync.Mutex
	histograms   []*histogram
)

func histogramFor(path string) *histogram {
	histogramsMu.Lock()
	defer histogramsMu.Unlock()
	for _, h := range histograms {
		if h.path == path {
			return h
		}
	}
	h := &histogram{path: path}
	histograms = append(histograms, h)
	return h
}

// Track counts the requests that a handler answers, under a fixed name.
func Track(path string, next http.Handler) http.Handler {
	h := histogramFor(path)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		inFlight.Add(1)
		rec := Record(w)
		defer func() {
			inFlight.Add(-1)
			took := time.Since(start)
			h.micros.Add(took.Microseconds())
			i := 0
			for ms := float64(took) / float64(time.Millisecond); i < len(limits) && ms > limits[i]; {
				i++
			}
			h.buckets[i].Add(1)
			if rec.Status > 0 && rec.Status < len(statuses) {
				statuses[rec.Status].Add(1)
			}
		}()
		next.ServeHTTP(rec, r)
	})
}

// Recorder remembers the status of a response.
type Recorder struct {
	http.ResponseWriter
	Status int
}

// Record returns a Recorder for w, which is w itself if it already is one.
func Record(w http.ResponseWriter) *Recorder {
	if rec, ok := w.(*Recorder); ok {
		return rec
	}
	return &Recorder{ResponseWriter: w, Status: http.StatusOK}
}

// WriteHeader implements http.ResponseWriter.
func (r *Recorder) WriteHeader(status int) {
	r.Status = status
	r.ResponseWriter.WriteHeader(status)
}

// Unwrap lets http.ResponseController reach the original writer.
func (r *Recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// Handler shows all numbers in the text format of Prometheus.
func Handler(version string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		var b bytes.Buffer
		write(&b, version)
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = w.Write(b.Bytes())
	}
}

var escape = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

func write(b *bytes.Buffer, version string) {
	family := func(name, kind, help string) {
		fmt.Fprintf(b, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, kind)
	}
	single := func(name, kind, help string, value any) {
		family(name, kind, help)
		fmt.Fprintf(b, "%s %v\n", name, value)
	}
	labeled := func(name, label, value string, n int64) {
		fmt.Fprintf(b, "%s{%s=\"%s\"} %d\n", name, label, escape.Replace(value), n)
	}

	family("favicon_build_info", "gauge", "Version of the server.")
	labeled("favicon_build_info", "version", version, 1)
	single("favicon_uptime_seconds", "gauge", "Time since the start.", strconv.FormatFloat(time.Since(started).Seconds(), 'f', 3, 64))

	histogramsMu.Lock()
	histograms := histograms
	histogramsMu.Unlock()
	var requests int64
	for _, h := range histograms {
		for i := range h.buckets {
			requests += h.buckets[i].Get()
		}
	}
	single("favicon_requests_total", "counter", "Requests answered.", requests)
	single("favicon_requests_in_flight", "gauge", "Requests being answered.", inFlight.Get())

	const duration = "favicon_request_duration_milliseconds"
	family(duration, "histogram", "Time to answer a request.")
	for _, h := range histograms {
		path := escape.Replace(h.path)
		var count int64
		for i := range h.buckets {
			count += h.buckets[i].Get()
			le := "+Inf"
			if i < len(limits) {
				le = strconv.FormatFloat(limits[i], 'g', -1, 64)
			}
			fmt.Fprintf(b, "%s_bucket{path=\"%s\",le=\"%s\"} %d\n", duration, path, le, count)
		}
		fmt.Fprintf(b, "%s_sum{path=\"%s\"} %g\n", duration, path, float64(h.micros.Get())/1000)
		fmt.Fprintf(b, "%s_count{path=\"%s\"} %d\n", duration, path, count)
	}

	family("favicon_requests_by_status_total", "counter", "Requests answered, by status.")
	for code := range statuses {
		if n := statuses[code].Get(); n > 0 {
			fmt.Fprintf(b, "favicon_requests_by_status_total{status=\"%s\",code=\"%d\"} %d\n", http.StatusText(code), code, n)
		}
	}

	memory, disk, misses := MemoryHits.Get(), DiskHits.Get(), CacheMisses.Get()
	single("favicon_cache_hits_total", "counter", "Icons served without visiting a website.", memory+disk)
	family("favicon_cache_hits_by_tier_total", "counter", "The same, by where the icon was.")
	labeled("favicon_cache_hits_by_tier_total", "tier", "memory", memory)
	labeled("favicon_cache_hits_by_tier_total", "tier", "disk", disk)
	single("favicon_cache_misses_total", "counter", "Requests that waited for a website.", misses)
	rate := 0.0
	if all := memory + disk + misses; all > 0 {
		rate = float64(memory+disk) / float64(all)
	}
	single("favicon_cache_hit_rate", "gauge", "Part of the icons served without visiting a website.", strconv.FormatFloat(rate, 'f', 4, 64))
	single("favicon_cache_size_bytes", "gauge", "Size of the cache on disk at the last cleaning.", CacheSize.Get())
	single("favicon_cache_evictions_total", "counter", "Files removed from the cache on disk.", CacheEvictions.Get())

	ip, global, unusable, failed := LimitedByIP.Get(), LimitedGlobally.Get(), UnusableIcons.Get(), IconFetchErrors.Get()
	single("favicon_errors_total", "counter", "Errors of any type.", ip+global+unusable+failed)
	family("favicon_errors_by_type_total", "counter", "Errors by type.")
	labeled("favicon_errors_by_type_total", "type", "rate_limit_ip", ip)
	labeled("favicon_errors_by_type_total", "type", "rate_limit_global", global)
	labeled("favicon_errors_by_type_total", "type", "icon_fetch", failed)
	labeled("favicon_errors_by_type_total", "type", "icon_unusable", unusable)

	single("favicon_icon_fetches_total", "counter", "Icons downloaded.", IconFetches.Get())
	single("favicon_icon_fetch_errors_total", "counter", "Icons that could not be downloaded.", failed)
	single("favicon_candidates_found_total", "counter", "Icons named by web pages.", CandidatesFound.Get())
	single("favicon_candidates_processed_total", "counter", "Icons that were tried.", CandidatesProcessed.Get())
}
