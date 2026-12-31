package security

import (
	"errors"
	"net"
	"net/netip"
	"strings"
	"testing"
)

func TestIsPublic(t *testing.T) {
	public := []string{
		"8.8.8.8", "1.1.1.1", "93.184.216.34", "172.15.255.255", "172.32.0.1", "100.63.0.1", "100.128.0.1",
		"2606:4700::1111", "2a00:1450:4001::1", "::ffff:8.8.8.8", "64:ff9b::808:808", "2002:808:808::1",
	}
	private := []string{
		"127.0.0.1", "127.8.8.8", "10.0.0.1", "172.16.0.1", "172.31.255.255", "192.168.1.1", "169.254.169.254",
		"100.64.0.1", "0.0.0.0", "0.1.2.3", "224.0.0.1", "240.0.0.1", "255.255.255.255", "192.0.2.1",
		"198.18.0.1", "198.51.100.1", "203.0.113.1",
		"::1", "::", "fe80::1", "fe80::1%eth0", "fc00::1", "fd12::1", "ff02::1", "2001:db8::1", "fec0::1",
		// The same addresses, written as IPv6.
		"::ffff:127.0.0.1", "::ffff:10.0.0.1", "64:ff9b::7f00:1", "64:ff9b::a9fe:a9fe", "2002:7f00:1::1", "2002:a00:1::",
	}
	for _, s := range public {
		if !IsPublic(netip.MustParseAddr(s)) {
			t.Errorf("%s should be public", s)
		}
	}
	for _, s := range private {
		if IsPublic(netip.MustParseAddr(s)) {
			t.Errorf("%s should not be public", s)
		}
	}
	if IsBlockedIP(net.ParseIP("8.8.8.8")) || !IsBlockedIP(net.ParseIP("127.0.0.1")) || !IsBlockedIP(nil) {
		t.Error("IsBlockedIP disagrees with IsPublic")
	}
}

func TestDialControl(t *testing.T) {
	for address, ok := range map[string]bool{
		"93.184.216.34:443": true, "[2606:4700::1111]:80": true,
		"127.0.0.1:80": false, "[::1]:443": false, "[::ffff:10.0.0.1]:80": false, "nonsense": false,
	} {
		if err := DialControl("tcp", address, nil); (err == nil) != ok {
			t.Errorf("DialControl(%s) = %v", address, err)
		}
	}
	// The real thing: a name that leads to this machine.
	dialer := net.Dialer{Control: DialControl}
	if conn, err := dialer.Dial("tcp", "localhost:1"); !errors.Is(err, ErrNotPublic) {
		t.Errorf("dialing localhost: %v, %v", conn, err)
	}
}

func TestNormalizeURL(t *testing.T) {
	for in, want := range map[string]string{
		"example.com":                         "https://example.com/",
		" https://Example.COM ":               "https://example.com/",
		"//example.com/a":                     "https://example.com/a",
		"http://example.com:80/a?b=1#c":       "http://example.com/a?b=1",
		"https://example.com:443":             "https://example.com/",
		"https://example.com:8443/":           "https://example.com:8443/",
		"https://user:secret@example.com/":    "https://example.com/",
		"https://example.com./":               "https://example.com/",
		"https://my_site.example.com/":        "https://my_site.example.com/",
		"https://93.184.216.34/":              "https://93.184.216.34/",
		"https://[2606:4700:0:0::1111]/":      "https://[2606:4700::1111]/",
		"https://[2606:4700::1111]:8443/":     "https://[2606:4700::1111]:8443/",
		"https://münchen.de/":                 "https://xn--mnchen-3ya.de/",
		"مثال.ایران":                          "https://xn--mgbh0fb.xn--mgba3a4f16a/",
		"https://مثال。ایران/صفحه":             "https://xn--mgbh0fb.xn--mgba3a4f16a/%D8%B5%D9%81%D8%AD%D9%87",
		"HTTPS://XN--MGBH0FB.XN--MGBA3A4F16A": "https://xn--mgbh0fb.xn--mgba3a4f16a/",
	} {
		u, err := NormalizeURL(in)
		if err != nil {
			t.Errorf("NormalizeURL(%q): %v", in, err)
		} else if u.String() != want {
			t.Errorf("NormalizeURL(%q) = %s, want %s", in, u, want)
		}
	}
}

func TestNormalizeURLRefuses(t *testing.T) {
	for in, want := range map[string]error{
		"":                            ErrInvalidURL,
		"   ":                         ErrInvalidURL,
		"https://":                    ErrInvalidURL,
		"ftp://example.com":           ErrInvalidURL,
		"file:///etc/passwd":          ErrInvalidURL,
		"javascript://example.com/":   ErrInvalidURL,
		"intranet":                    ErrInvalidURL,
		"..":                          ErrInvalidURL,
		".example.com":                ErrInvalidURL,
		"a..example.com":              ErrInvalidURL,
		"https://https://example.com": ErrInvalidURL,
		"https://exa mple.com/":       ErrInvalidURL,
		"https://example.com/\n":      nil, // only space around it
		"https://example.com/\nx":     ErrInvalidURL,
		"https://a.com/" + strings.Repeat("x", maxURL): ErrInvalidURL,
		"localhost":                                ErrNotPublic,
		"http://LOCALHOST:8080":                    ErrNotPublic,
		"http://localhost./":                       ErrNotPublic,
		"http://a.localhost/":                      ErrNotPublic,
		"http://127.0.0.1":                         ErrNotPublic,
		"http://10.0.0.1":                          ErrNotPublic,
		"http://[::1]/":                            ErrNotPublic,
		"http://[fe80::1%25en0]/":                  ErrNotPublic,
		"http://169.254.169.254/latest/meta-data/": ErrNotPublic,
		"http://[::ffff:127.0.0.1]/":               ErrNotPublic,
	} {
		if u, err := NormalizeURL(in); !errors.Is(err, want) {
			t.Errorf("NormalizeURL(%.40q) = %v, %v; want %v", in, u, err, want)
		}
	}
}

func FuzzNormalizeURL(f *testing.F) {
	f.Add("example.com")
	f.Add("http://[::1]:80/a?b#c")
	f.Add("https://مثال.ایران/")
	f.Fuzz(func(t *testing.T, in string) {
		u, err := NormalizeURL(in)
		if err != nil || len(u.String()) > maxURL { // escaped letters take more space
			return
		}
		again, err := NormalizeURL(u.String())
		if err != nil || again.String() != u.String() {
			t.Errorf("%q becomes %q, which becomes %v, %v", in, u, again, err)
		}
	})
}
