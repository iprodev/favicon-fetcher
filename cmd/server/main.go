// The server answers requests for the icons of websites.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	"faviconsvc/internal/cache"
	"faviconsvc/internal/fetch"
	"faviconsvc/internal/handler"
	"faviconsvc/internal/icons"
	"faviconsvc/pkg/logger"
	"faviconsvc/pkg/metrics"
	"faviconsvc/pkg/ratelimit"
)

// Version is set by the release build.
var Version = "dev"

// options are the settings from the command line.
type options struct {
	addr            string
	port            int
	cacheDir        string
	cacheTTL        time.Duration
	memoryCache     int
	browserMaxAge   time.Duration
	cdnMaxAge       time.Duration
	etag            bool
	janitorInterval time.Duration
	maxCacheSize    int64
	logLevel        string
	limits          ratelimit.Config
	trustedProxies  string
	version         bool
}

func main() {
	o, err := parse(os.Args[1:], os.Getenv, os.Stderr)
	switch {
	case errors.Is(err, flag.ErrHelp):
		return
	case err != nil:
		os.Exit(2)
	case o.version:
		fmt.Println(Version)
		return
	}
	logger.SetLevel(logger.ParseLevel(o.logLevel))
	if limit := memoryLimit("/"); limit > 0 && os.Getenv("GOMEMLIMIT") == "" {
		// Otherwise the server could be stopped because of garbage. The rest is
		// for the program itself.
		debug.SetMemoryLimit(limit / 5 * 4)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, o); err != nil {
		logger.Error("%v", err)
		os.Exit(1)
	}
}

// parse reads the command line. Messages about mistakes go to output.
func parse(args []string, env func(string) string, output io.Writer) (*options, error) {
	o := &options{}
	f := flag.NewFlagSet("favicon-server", flag.ContinueOnError)
	f.SetOutput(output)
	f.StringVar(&o.addr, "addr", "", "listen address, e.g. ':9090' or '0.0.0.0:9090'")
	f.IntVar(&o.port, "port", 0, "port number (alternative to -addr, also in the variable PORT; default 9090)")
	f.StringVar(&o.cacheDir, "cache-dir", orElse(env("CACHE_DIR"), "./cache"), "directory for the disk cache (also in the variable CACHE_DIR)")
	f.DurationVar(&o.cacheTTL, "cache-ttl", 24*time.Hour, "time after which a website is asked whether its icon has changed")
	f.IntVar(&o.memoryCache, "memory-cache-bytes", 8<<20, "size of the memory cache for icons (0=disabled)")
	f.DurationVar(&o.browserMaxAge, "browser-max-age", 0, "Cache-Control: max-age (default=cache-ttl)")
	f.DurationVar(&o.cdnMaxAge, "cdn-smax-age", 0, "Cache-Control: s-maxage (default=browser-max-age)")
	f.BoolVar(&o.etag, "etag", true, "enable ETag/If-None-Match")
	f.DurationVar(&o.janitorInterval, "janitor-interval", 30*time.Minute, "how often to remove unused files from the cache (0=never)")
	f.Int64Var(&o.maxCacheSize, "max-cache-size-bytes", 0, "size of the disk cache (0=unlimited)")
	f.StringVar(&o.logLevel, "log-level", "info", "log level (debug, info, warn, error)")
	f.IntVar(&o.limits.Rate, "rate-limit", 0, "requests per second, all visitors together (0=unlimited)")
	f.IntVar(&o.limits.Burst, "rate-limit-burst", 0, "how many of them may come at once (0=auto: rate*2)")
	f.IntVar(&o.limits.IPRate, "ip-rate-limit", 0, "requests per second for each IP address (0=unlimited)")
	f.IntVar(&o.limits.IPBurst, "ip-rate-limit-burst", 0, "how many of them may come at once (0=auto: rate*2)")
	f.StringVar(&o.trustedProxies, "trusted-proxies", "private", "proxies whose X-Forwarded-For is believed: 'private' for this machine and private networks, 'none', or addresses and networks such as '10.0.0.0/8,203.0.113.7'")
	f.BoolVar(&o.version, "version", false, "show the version and exit")
	if err := f.Parse(args); err != nil {
		return nil, err
	}

	var err error
	switch {
	case f.NArg() > 0:
		err = fmt.Errorf("unexpected argument %q", f.Arg(0))
	case o.trustedProxies != "private":
		o.limits.TrustedProxies, err = parseProxies(o.trustedProxies)
	}
	if err != nil {
		fmt.Fprintln(output, err)
		return nil, err
	}

	if o.addr == "" {
		o.addr = ":" + orElse(env("PORT"), "9090")
		if o.port != 0 {
			o.addr = ":" + strconv.Itoa(o.port)
		}
	}
	if o.browserMaxAge <= 0 {
		o.browserMaxAge = o.cacheTTL
	}
	if o.cdnMaxAge <= 0 {
		o.cdnMaxAge = o.browserMaxAge
	}
	return o, nil
}

func parseProxies(list string) ([]netip.Prefix, error) {
	proxies, err := ratelimit.ParseProxies(list)
	if err != nil {
		return nil, fmt.Errorf("-trusted-proxies: %w", err)
	}
	return proxies, nil
}

func orElse(value, otherwise string) string {
	if value == "" {
		return otherwise
	}
	return value
}

// memoryLimit returns the memory that the server may use according to the
// control groups of Linux, which Docker, Kubernetes and systemd set. Without a
// limit it returns 0. Root is the directory where proc and sys are.
func memoryLimit(root string) (limit int64) {
	read := func(file string) {
		content, err := os.ReadFile(filepath.Join(root, file))
		if err != nil {
			return
		}
		// Without a limit this is the word max or a huge number.
		n, err := strconv.ParseInt(strings.TrimSpace(string(content)), 10, 64)
		if err == nil && n < 1<<50 && (limit == 0 || n < limit) {
			limit = n
		}
	}
	groups, _ := os.ReadFile(filepath.Join(root, "proc/self/cgroup"))
	for line := range strings.Lines(string(groups)) {
		group, ok := strings.CutPrefix(strings.TrimSpace(line), "0::")
		for ok {
			group = path.Join("/", group)
			read("sys/fs/cgroup" + group + "/memory.max")
			ok = group != "/"
			group = path.Dir(group) // the groups around it have limits, too
		}
	}
	read("sys/fs/cgroup/memory/memory.limit_in_bytes") // the older version
	return limit
}

// run serves icons until ctx ends.
func run(ctx context.Context, o *options) error {
	disk, err := cache.OpenDisk(o.cacheDir, 2*o.cacheTTL, o.maxCacheSize)
	if err != nil {
		return fmt.Errorf("cannot use the cache directory: %w", err)
	}
	if o.janitorInterval > 0 {
		go disk.CleanEvery(ctx, o.janitorInterval)
	}
	web := fetch.New(fetch.Options{})
	defer web.Close()
	service := icons.New(icons.Config{TTL: o.cacheTTL, Memory: o.memoryCache, Disk: disk, Web: web})

	server := &http.Server{
		Addr:              o.addr,
		Handler:           routes(o, service),
		ErrorLog:          log.New(logger.Writer(logger.WARN), "", 0),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       2 * time.Minute, // longer than proxies keep them
		MaxHeaderBytes:    32 << 10,
	}
	stopped := make(chan error, 1)
	go func() { stopped <- server.ListenAndServe() }()

	shown := o.addr
	if strings.HasPrefix(shown, ":") {
		shown = "localhost" + shown
	}
	logger.Info("Favicon service %s on http://%s", Version, shown)
	logger.Info("Cache: %s, websites are checked every %v", o.cacheDir, o.cacheTTL)
	if l := o.limits; l.Rate > 0 || l.IPRate > 0 {
		logger.Info("Limits per second: %d requests in total, %d for each IP address (0=unlimited)", l.Rate, l.IPRate)
	}

	select {
	case err := <-stopped:
		return err
	case <-ctx.Done():
	}
	logger.Info("Shutting down")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if server.Shutdown(ctx) != nil {
		_ = server.Close() // some visitors are still waiting for a website
	}
	return nil
}

// routes returns the handler for all requests.
func routes(o *options, service *icons.Service) http.Handler {
	favicons := handler.New(handler.Config{
		Icons:         service,
		BrowserMaxAge: o.browserMaxAge,
		CDNMaxAge:     o.cdnMaxAge,
		ETag:          o.etag,
	})
	mux := http.NewServeMux()
	mux.Handle("/favicons", metrics.Track("/favicons", ratelimit.New(o.limits).Middleware(favicons)))
	mux.Handle("/health", metrics.Track("/health", http.HandlerFunc(health)))
	mux.Handle("/metrics", metrics.Track("/metrics", metrics.Handler(Version)))
	mux.Handle("/", metrics.Track("other", http.NotFoundHandler()))
	return logRequests(mux)
}

func health(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"status":"ok"}`)
}

func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !logger.Enabled(logger.INFO) {
			next.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		rec := metrics.Record(w)
		next.ServeHTTP(rec, r)
		logger.Info("%s %s %d %v", r.Method, r.RequestURI, rec.Status, time.Since(start))
	})
}
