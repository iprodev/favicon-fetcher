// Package handler answers HTTP requests for icons.
package handler

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"faviconsvc/internal/icons"
	"faviconsvc/internal/image"
	"faviconsvc/internal/security"
	"faviconsvc/pkg/logger"
)

const (
	defaultSize = 32
	minSize     = 16
	// avifSize is the size from which AVIF and WebP are worth the work. Below
	// it, a PNG is as small or almost as small, and it takes far less time to
	// make and to show.
	avifSize = 64
)

// Config has the parts and settings of a Handler.
type Config struct {
	Icons *icons.Service
	// BrowserMaxAge is how long browsers keep an icon, CDNMaxAge how long
	// proxies and CDNs do.
	BrowserMaxAge time.Duration
	CDNMaxAge     time.Duration
	// ETag lets browsers ask whether an icon has changed.
	ETag bool
}

// Handler answers with the icon of the website that the request names. If it
// has none, it answers with a default icon.
//
// The website is in the parameter url or domain, the size in sz or size.
type Handler struct {
	icons *icons.Service
	etag  bool
	// caching has the headers for each state of an icon.
	caching [4]caching
}

// caching is how long an answer is kept elsewhere, ready for use in headers.
type caching struct {
	maxAge           time.Duration
	cacheControl     []string
	surrogateControl []string
}

// New returns a Handler.
func New(c Config) *Handler {
	h := &Handler{icons: c.Icons, etag: c.ETag}
	limit := func(most time.Duration, extra string) caching {
		browser, cdn := min(c.BrowserMaxAge, most), min(c.CDNMaxAge, most)
		return caching{
			maxAge:           browser,
			cacheControl:     []string{fmt.Sprintf("public, max-age=%d, s-maxage=%d%s", seconds(browser), seconds(cdn), extra)},
			surrogateControl: []string{fmt.Sprintf("max-age=%d", seconds(cdn))},
		}
	}
	h.caching = [...]caching{
		icons.Found:   limit(max(c.BrowserMaxAge, c.CDNMaxAge), ", immutable"),
		icons.Stale:   limit(5*time.Minute, ""),
		icons.Missing: limit(time.Hour, ""),
		icons.Failed:  limit(5*time.Minute, ""),
	}
	return h
}

func seconds(d time.Duration) int { return int(d / time.Second) }

// ServeHTTP implements http.Handler.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	query := r.URL.Query()
	size := parseSize(query.Get("sz"), query.Get("size"))
	kind := pickKind(r.Header.Get("Accept"), size)

	page := strings.TrimSpace(query.Get("url"))
	if page == "" {
		page = strings.TrimSpace(query.Get("domain"))
	}
	address, err := security.NormalizeURL(page)
	if err != nil {
		if page != "" {
			logger.Debug("%s: %v", page, err)
		}
		h.send(w, r, h.icons.Default(size, kind, icons.Missing))
		return
	}
	h.send(w, r, h.icons.Get(r.Context(), address, size, kind))
}

// parseSize returns the first size that is a number, within the limits.
func parseSize(params ...string) int {
	for _, s := range params {
		if size, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
			return min(max(size, minSize), image.MaxSize)
		}
	}
	return defaultSize
}

// pickKind chooses the format of the answer.
func pickKind(accept string, size int) image.Kind {
	png, webp, avif := accept == "", false, false
	for part := range strings.SplitSeq(accept, ",") {
		mediaType, params, _ := strings.Cut(part, ";")
		if refused(params) {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(mediaType)) {
		case "image/avif":
			avif = image.HasAVIF
		case "image/webp":
			webp = true
		case "image/png", "image/*", "*/*":
			png = true
		}
	}
	switch {
	case png && size < avifSize:
		return image.PNG
	case avif:
		return image.AVIF
	case webp:
		return image.WebP
	}
	return image.PNG
}

// refused reports whether the parameters of a media type have a weight of 0,
// which means "not this one".
func refused(params string) bool {
	for param := range strings.SplitSeq(params, ";") {
		name, value, _ := strings.Cut(strings.TrimSpace(param), "=")
		if strings.EqualFold(name, "q") {
			weight, err := strconv.ParseFloat(value, 64)
			return err == nil && weight == 0
		}
	}
	return false
}

var varyAccept = []string{"Accept"}

func (h *Handler) send(w http.ResponseWriter, r *http.Request, icon icons.Icon) {
	caching := &h.caching[icon.State]
	header := w.Header()
	header["Vary"] = varyAccept
	header["Cache-Control"] = caching.cacheControl
	header["Surrogate-Control"] = caching.surrogateControl
	header.Set("Expires", httpTime(time.Now().Add(caching.maxAge)))
	if h.etag {
		header["Etag"] = []string{icon.ETag}
	}
	if !icon.Modified.IsZero() {
		header.Set("Last-Modified", httpTime(icon.Modified))
	}
	if h.unchanged(r, icon) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	header.Set("Content-Type", icon.Kind.Type())
	header.Set("Content-Length", strconv.Itoa(len(icon.Body)))
	_, _ = w.Write(icon.Body)
}

func httpTime(t time.Time) string { return t.UTC().Format(http.TimeFormat) }

// unchanged reports whether the browser already has this icon.
func (h *Handler) unchanged(r *http.Request, icon icons.Icon) bool {
	if tags := r.Header.Values("If-None-Match"); len(tags) > 0 && h.etag {
		for _, list := range tags {
			for tag := range strings.SplitSeq(list, ",") {
				// Proxies that compress an answer add a W.
				tag = strings.TrimPrefix(strings.TrimSpace(tag), "W/")
				if tag == icon.ETag || tag == "*" {
					return true
				}
			}
		}
		return false
	}
	date := r.Header.Get("If-Modified-Since")
	if date == "" || icon.Modified.IsZero() {
		return false
	}
	since, err := http.ParseTime(date)
	return err == nil && !icon.Modified.Truncate(time.Second).After(since)
}
