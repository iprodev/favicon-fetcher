// Package ratelimit limits how many requests are answered, for each visitor and
// for all of them together. It uses token buckets: a bucket holds burst
// requests and is refilled at a steady rate.
package ratelimit

import (
	"fmt"
	"math"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"faviconsvc/pkg/metrics"
)

// Config sets the limits. A rate of 0 means no limit.
type Config struct {
	Rate    int // requests per second, all visitors together
	Burst   int // 0 means twice the rate
	IPRate  int // requests per second for each visitor
	IPBurst int // 0 means twice the rate

	// TrustedProxies lists the proxies in front of the server. Only they are
	// believed about where a request comes from. If it is nil, proxies on this
	// machine and on private networks are trusted.
	TrustedProxies []netip.Prefix
}

// Limiter decides which requests are answered.
type Limiter struct {
	proxies []netip.Prefix
	now     func() time.Time

	mu      sync.Mutex
	all     *bucket
	allSet  limit
	visitor map[netip.Addr]*bucket
	ipSet   limit
	cleaned time.Time
}

type limit struct{ rate, burst float64 }

type bucket struct {
	tokens float64
	filled time.Time
}

// New returns a limiter, or nil if there is nothing to limit.
func New(c Config) *Limiter {
	if c.Rate <= 0 && c.IPRate <= 0 {
		return nil
	}
	l := &Limiter{now: time.Now, proxies: c.TrustedProxies}
	if l.proxies == nil {
		l.proxies = privateNetworks
	}
	if c.Rate > 0 {
		l.allSet = newLimit(c.Rate, c.Burst)
		l.all = &bucket{l.allSet.burst, l.now()}
	}
	if c.IPRate > 0 {
		l.ipSet = newLimit(c.IPRate, c.IPBurst)
		l.visitor = map[netip.Addr]*bucket{}
	}
	return l
}

func newLimit(rate, burst int) limit {
	if burst <= 0 {
		burst = 2 * rate
	}
	return limit{float64(rate), float64(burst)}
}

// privateNetworks are the addresses that a proxy next to the server has.
var privateNetworks = mustParse("127.0.0.0/8", "::1/128", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7", "169.254.0.0/16", "fe80::/10")

func mustParse(list ...string) []netip.Prefix {
	prefixes, err := ParseProxies(strings.Join(list, ","))
	if err != nil {
		panic(err)
	}
	return prefixes
}

// ParseProxies reads a list of addresses and networks, separated by commas. The
// word none stands for an empty list.
func ParseProxies(list string) ([]netip.Prefix, error) {
	prefixes := []netip.Prefix{}
	for s := range strings.SplitSeq(list, ",") {
		if s = strings.TrimSpace(s); s == "" || s == "none" {
			continue
		}
		if addr, err := netip.ParseAddr(s); err == nil {
			prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
			continue
		}
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return nil, fmt.Errorf("%q is not an address or a network", s)
		}
		prefixes = append(prefixes, p.Masked())
	}
	return prefixes, nil
}

// Allow reports whether a request of a visitor may be answered. If not, it says
// how long to wait.
func (l *Limiter) Allow(visitor netip.Addr) (ok bool, wait time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()

	// A visitor who is over the limit must not use up what all share.
	if l.visitor != nil {
		l.clean(now)
		if visitor.Is6() {
			// One connection has a whole network of these.
			visitor = netip.PrefixFrom(visitor.WithZone(""), 64).Masked().Addr()
		}
		b := l.visitor[visitor]
		if b == nil {
			b = &bucket{l.ipSet.burst, now}
			l.visitor[visitor] = b
		}
		if wait := b.take(l.ipSet, now); wait > 0 {
			metrics.LimitedByIP.Add(1)
			return false, wait
		}
	}
	if l.all != nil {
		if wait := l.all.take(l.allSet, now); wait > 0 {
			metrics.LimitedGlobally.Add(1)
			return false, wait
		}
	}
	return true, 0
}

// take takes one token. If there is none, it returns how long until there is.
func (b *bucket) take(l limit, now time.Time) time.Duration {
	b.tokens = min(l.burst, b.tokens+l.rate*max(now.Sub(b.filled).Seconds(), 0))
	b.filled = now
	if b.tokens < 1 {
		return time.Duration((1 - b.tokens) / l.rate * float64(time.Second))
	}
	b.tokens--
	return 0
}

// clean forgets visitors whose bucket is full again, because that is the same
// as a new one. This keeps only visitors of the last few seconds in memory.
func (l *Limiter) clean(now time.Time) {
	full := time.Duration(l.ipSet.burst / l.ipSet.rate * float64(time.Second))
	if now.Sub(l.cleaned) < max(full, time.Second) {
		return
	}
	l.cleaned = now
	for ip, b := range l.visitor {
		if now.Sub(b.filled) >= full {
			delete(l.visitor, ip)
		}
	}
}

// Middleware answers requests that are over the limit with 429.
func (l *Limiter) Middleware(next http.Handler) http.Handler {
	if l == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ok, wait := l.Allow(l.visitorOf(r))
		if !ok {
			w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
			http.Error(w, "Rate limit exceeded", http.StatusTooManyRequests)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// visitorOf returns the address that a request comes from.
//
// Anyone can send an X-Forwarded-For header, and a proxy adds the address it
// sees at the end. So the list is read from the end, and only as far as it was
// written by trusted proxies.
func (l *Limiter) visitorOf(r *http.Request) netip.Addr {
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}
	}
	addr := peer.Addr().Unmap()
	if !l.trusted(addr) {
		return addr
	}
	forwarded := r.Header.Values("X-Forwarded-For")
	if len(forwarded) == 0 {
		if real, err := netip.ParseAddr(strings.TrimSpace(r.Header.Get("X-Real-Ip"))); err == nil {
			return real.Unmap()
		}
		return addr
	}
	for i := len(forwarded) - 1; i >= 0; i-- {
		for list := forwarded[i]; list != ""; {
			var last string
			if comma := strings.LastIndexByte(list, ','); comma >= 0 {
				list, last = list[:comma], list[comma+1:]
			} else {
				list, last = "", list
			}
			next, err := netip.ParseAddr(strings.TrimSpace(last))
			if err != nil {
				return addr
			}
			if addr = next.Unmap(); !l.trusted(addr) {
				return addr
			}
		}
	}
	return addr
}

func (l *Limiter) trusted(addr netip.Addr) bool {
	addr = addr.WithZone("")
	for _, p := range l.proxies {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}
