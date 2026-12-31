// Package security keeps the server from being used to reach private networks.
//
// Every connection is checked at the moment it is made, on the address that is
// really used. So neither a redirect nor a name that changes its address in
// between can get around the check.
package security

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"syscall"

	"golang.org/x/net/idna"
)

// maxURL is the longest page address accepted, the same as in most browsers and CDNs.
const maxURL = 2048

var (
	// ErrInvalidURL means that an address cannot be used.
	ErrInvalidURL = errors.New("invalid address")
	// ErrNotPublic means that an address is not on the public internet.
	ErrNotPublic = errors.New("address is not public")
)

// reserved lists the ranges that are not on the public internet, apart from
// those that netip.Addr has methods for.
var reserved = func() (list []netip.Prefix) {
	for _, s := range []string{
		"0.0.0.0/8",       // this network
		"100.64.0.0/10",   // shared by providers
		"192.0.0.0/24",    // protocol assignments
		"192.0.2.0/24",    // documentation
		"192.88.99.0/24",  // 6to4 relays
		"198.18.0.0/15",   // benchmarks
		"198.51.100.0/24", // documentation
		"203.0.113.0/24",  // documentation
		"240.0.0.0/4",     // future use and broadcast
		"100::/64",        // discard
		"2001::/23",       // protocol assignments, with Teredo
		"2001:db8::/32",   // documentation
		"3fff::/20",       // documentation
		"5f00::/16",       // segment routing
		"fec0::/10",       // former site-local
		"64:ff9b:1::/48",  // translation inside a network
	} {
		list = append(list, netip.MustParsePrefix(s))
	}
	return list
}()

var (
	nat64  = netip.MustParsePrefix("64:ff9b::/96")
	sixTo4 = netip.MustParsePrefix("2002::/16")
)

// IsPublic reports whether an address is on the public internet.
func IsPublic(ip netip.Addr) bool {
	ip = ip.Unmap().WithZone("")
	if !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}
	for _, p := range reserved {
		if p.Contains(ip) {
			return false
		}
	}
	// Some IPv6 addresses stand for an IPv4 address. That one counts.
	b := ip.As16()
	if nat64.Contains(ip) {
		return IsPublic(netip.AddrFrom4([4]byte(b[12:])))
	}
	if sixTo4.Contains(ip) {
		return IsPublic(netip.AddrFrom4([4]byte(b[2:6])))
	}
	return true
}

// IsBlockedIP reports whether an address must not be connected to.
func IsBlockedIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	return !ok || !IsPublic(addr)
}

// DialControl refuses connections to addresses that are not public. It is made
// for net.Dialer.Control, which runs after the name has been looked up.
func DialControl(_, address string, _ syscall.RawConn) error {
	to, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	if !IsPublic(to.Addr()) {
		return fmt.Errorf("%w: %s", ErrNotPublic, to.Addr())
	}
	return nil
}

// IsAllowedScheme reports whether an address starts with http or https.
func IsAllowedScheme(u *url.URL) bool {
	return u != nil && (u.Scheme == "http" || u.Scheme == "https")
}

// hostNames converts international names, such as مثال.ایران, to the form that is used in DNS.
var hostNames = idna.New(idna.MapForLookup(), idna.Transitional(false), idna.StrictDomainName(false), idna.VerifyDNSLength(true))

// NormalizeURL turns what a visitor typed into the address of a page. It adds
// https:// if there is no scheme and makes equal addresses look equal. Names
// are not looked up here: the check that counts is DialControl.
func NormalizeURL(in string) (*url.URL, error) {
	in = strings.TrimSpace(in)
	if len(in) > maxURL {
		return nil, fmt.Errorf("%w: too long", ErrInvalidURL)
	}
	if !strings.Contains(in, "://") {
		in = "https://" + strings.TrimPrefix(in, "//")
	}
	u, err := url.Parse(in)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidURL, err)
	}
	if !IsAllowedScheme(u) {
		return nil, fmt.Errorf("%w: only http and https", ErrInvalidURL)
	}

	host, err := normalizeHost(u.Hostname())
	if err != nil {
		return nil, err
	}
	port := u.Port()
	if port == "80" && u.Scheme == "http" || port == "443" && u.Scheme == "https" {
		port = ""
	}
	switch {
	case port != "":
		u.Host = net.JoinHostPort(host, port)
	case strings.Contains(host, ":"):
		u.Host = "[" + host + "]"
	default:
		u.Host = host
	}
	if u.Path == "" {
		u.Path = "/"
	}
	u.User, u.Fragment, u.RawFragment = nil, "", ""
	return u, nil
}

func normalizeHost(host string) (string, error) {
	host = strings.TrimSuffix(host, ".")
	if ip, err := netip.ParseAddr(host); err == nil {
		if !IsPublic(ip) {
			return "", fmt.Errorf("%w: %s", ErrNotPublic, ip)
		}
		return ip.WithZone("").String(), nil
	}
	name, err := hostNames.ToASCII(host)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalidURL, err)
	}
	if name == "localhost" || strings.HasSuffix(name, ".localhost") {
		return "", fmt.Errorf("%w: %s", ErrNotPublic, name)
	}
	if !strings.Contains(name, ".") || strings.ContainsAny(name, " \t\"'<>\\%") {
		return "", fmt.Errorf("%w: %q is not a host name", ErrInvalidURL, name)
	}
	return name, nil
}
