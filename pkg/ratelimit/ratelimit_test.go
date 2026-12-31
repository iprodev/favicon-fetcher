package ratelimit

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"
)

// clock is a time that only moves when a test says so.
type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newLimiter(c Config) (*Limiter, *clock) {
	l := New(c)
	k := &clock{l.now()}
	l.now = k.now
	return l, k
}

var (
	alice = netip.MustParseAddr("203.0.113.7")
	bob   = netip.MustParseAddr("198.51.100.9")
)

func allowed(l *Limiter, visitor netip.Addr, requests int) (n int) {
	for range requests {
		if ok, _ := l.Allow(visitor); ok {
			n++
		}
	}
	return n
}

func TestNoLimit(t *testing.T) {
	l := New(Config{})
	if l != nil {
		t.Fatal("a limiter without limits")
	}
	called := false
	l.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true })).ServeHTTP(nil, nil)
	if !called {
		t.Error("the request was not answered")
	}
}

func TestBurstAndRate(t *testing.T) {
	for name, c := range map[string]Config{
		"for each visitor": {IPRate: 10, IPBurst: 25},
		"for all":          {Rate: 10, Burst: 25},
	} {
		t.Run(name, func(t *testing.T) {
			l, k := newLimiter(c)
			if n := allowed(l, alice, 100); n != 25 {
				t.Errorf("%d requests at once, want 25", n)
			}
			k.t = k.t.Add(time.Second)
			if n := allowed(l, alice, 100); n != 10 {
				t.Errorf("%d requests a second later, want 10", n)
			}
			k.t = k.t.Add(time.Hour)
			if n := allowed(l, alice, 100); n != 25 {
				t.Errorf("%d requests after a long time, want 25", n)
			}
		})
	}
	l, _ := newLimiter(Config{IPRate: 5})
	if n := allowed(l, alice, 100); n != 10 {
		t.Errorf("default burst is %d, want twice the rate", n)
	}
}

func TestWait(t *testing.T) {
	l, k := newLimiter(Config{IPRate: 2, IPBurst: 1})
	allowed(l, alice, 1)
	_, wait := l.Allow(alice)
	if wait != 500*time.Millisecond {
		t.Errorf("wait is %v, want 500ms", wait)
	}
	k.t = k.t.Add(wait)
	if ok, _ := l.Allow(alice); !ok {
		t.Error("refused after waiting as long as asked")
	}
}

// In v1.0.5 one visitor over the limit used up what all visitors share.
func TestOneVisitorCannotBlockOthers(t *testing.T) {
	l, _ := newLimiter(Config{Rate: 100, Burst: 200, IPRate: 10, IPBurst: 20})
	if n := allowed(l, alice, 1000); n != 20 {
		t.Errorf("%d requests of one visitor, want 20", n)
	}
	if n := allowed(l, bob, 10); n != 10 {
		t.Errorf("%d of 10 requests of another visitor, want all", n)
	}
}

func TestVisitorsAreForgotten(t *testing.T) {
	l, k := newLimiter(Config{IPRate: 10, IPBurst: 20})
	for i := range 5000 {
		l.Allow(netip.AddrFrom4([4]byte{8, 8, byte(i >> 8), byte(i)}))
	}
	k.t = k.t.Add(3 * time.Second)
	l.Allow(alice)
	if n := len(l.visitor); n != 1 {
		t.Errorf("%d visitors in memory, want 1", n)
	}
}

func TestIPv6NetworkIsOneVisitor(t *testing.T) {
	l, _ := newLimiter(Config{IPRate: 1, IPBurst: 5})
	n := 0
	for i := range 100 {
		n += allowed(l, netip.MustParseAddr(fmt.Sprintf("2a00:1450:4001:801::%x", i)), 1)
	}
	if n != 5 {
		t.Errorf("%d requests from one network, want 5", n)
	}
}

func TestVisitorOf(t *testing.T) {
	cloud, err := ParseProxies("173.245.48.0/20, 2400:cb00::/32,192.0.2.4")
	if err != nil {
		t.Fatal(err)
	}
	none, err := ParseProxies("none")
	if err != nil || none == nil {
		t.Fatal("none must be an empty list, not a missing one")
	}
	tests := []struct {
		name      string
		proxies   []netip.Prefix
		peer      string
		forwarded []string
		realIP    string
		want      string
	}{
		{"direct", nil, "203.0.113.7:99", nil, "", "203.0.113.7"},
		{"direct, IPv6", nil, "[2a00::7]:99", nil, "", "2a00::7"},
		{"direct, with a made-up header", nil, "203.0.113.7:99", []string{"1.2.3.4"}, "1.2.3.4", "203.0.113.7"},
		{"nginx on this machine", nil, "127.0.0.1:99", []string{"203.0.113.7"}, "", "203.0.113.7"},
		{"nginx, visitor sent a made-up header", nil, "127.0.0.1:99", []string{"1.2.3.4, 203.0.113.7"}, "", "203.0.113.7"},
		{"the same as two headers", nil, "127.0.0.1:99", []string{"1.2.3.4", "203.0.113.7"}, "", "203.0.113.7"},
		{"two proxies", nil, "172.17.0.1:99", []string{"1.2.3.4, 203.0.113.7, 10.0.0.2"}, "", "203.0.113.7"},
		{"only X-Real-IP", nil, "127.0.0.1:99", nil, "203.0.113.7", "203.0.113.7"},
		{"nonsense in the header", nil, "127.0.0.1:99", []string{"x, 203.0.113.7, y"}, "", "127.0.0.1"},
		{"visitor on the same network", nil, "127.0.0.1:99", []string{"192.168.1.5"}, "", "192.168.1.5"},
		{"unknown proxy", none, "127.0.0.1:99", []string{"203.0.113.7"}, "", "127.0.0.1"},
		{"named proxy", cloud, "173.245.48.9:99", []string{"1.2.3.4, 203.0.113.7"}, "", "203.0.113.7"},
		{"named proxy, IPv4 as IPv6", cloud, "[::ffff:173.245.48.9]:99", []string{"203.0.113.7"}, "", "203.0.113.7"},
		{"broken peer address", nil, "@", nil, "", "invalid IP"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := New(Config{IPRate: 1, TrustedProxies: tt.proxies})
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.RemoteAddr = tt.peer
			for _, v := range tt.forwarded {
				r.Header.Add("X-Forwarded-For", v)
			}
			if tt.realIP != "" {
				r.Header.Set("X-Real-IP", tt.realIP)
			}
			if got := l.visitorOf(r).String(); got != tt.want {
				t.Errorf("visitor is %s, want %s", got, tt.want)
			}
		})
	}
}

func TestParseProxiesRefusesNonsense(t *testing.T) {
	for _, s := range []string{"x", "10.0.0.0/99", "1.2.3"} {
		if p, err := ParseProxies(s); err == nil {
			t.Errorf("ParseProxies(%q) = %v", s, p)
		}
	}
}

// In v1.0.5 a made-up header got around the limit completely.
func TestMiddleware(t *testing.T) {
	l, _ := newLimiter(Config{IPRate: 10, IPBurst: 20})
	h := l.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	answered := 0
	for i := range 500 {
		r := httptest.NewRequest(http.MethodGet, "/favicons", nil)
		r.RemoteAddr = "127.0.0.1:5555"
		r.Header.Set("X-Forwarded-For", fmt.Sprintf("1.2.%d.%d, 203.0.113.7", i/250, i%250))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		switch w.Code {
		case http.StatusNoContent:
			answered++
		case http.StatusTooManyRequests:
			if w.Header().Get("Retry-After") != "1" {
				t.Fatalf("Retry-After is %q, want 1", w.Header().Get("Retry-After"))
			}
		default:
			t.Fatalf("status %d", w.Code)
		}
	}
	if answered != 20 {
		t.Errorf("%d requests answered, want 20", answered)
	}
}

func BenchmarkAllow(b *testing.B) {
	l := New(Config{Rate: 1e9, IPRate: 1e9})
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			l.Allow(alice)
		}
	})
}
