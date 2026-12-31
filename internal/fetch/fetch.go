// Package fetch downloads pages and icons from websites.
package fetch

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/net/http/httpproxy"

	"faviconsvc/internal/security"
)

const (
	// MaxIcon and MaxPage are the most bytes that are read of an icon and of a page.
	MaxIcon = 4 << 20
	MaxPage = 1 << 20

	// maxRedirects is how many times a website may send us elsewhere.
	maxRedirects = 8

	userAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/141.0.0.0 Safari/537.36"
)

var (
	// ErrNotModified means that the version already known is still the current one.
	ErrNotModified = errors.New("not modified")
	// ErrTooLarge means that a file is larger than an icon can be.
	ErrTooLarge = errors.New("file is too large")
	// ErrNotIcon means that a website sent a page instead of an icon. Many do
	// so for files that they do not have.
	ErrNotIcon = errors.New("file is a web page")

	errRedirects = errors.New("too many redirects")
)

// StatusError is the status of a response that is not a success.
type StatusError int

func (e StatusError) Error() string {
	return fmt.Sprintf("status %d %s", int(e), http.StatusText(int(e)))
}

// lostError is an error that came after there was a connection to the website.
type lostError struct{ error }

func (e lostError) Unwrap() error { return e.error }

// Reached reports whether there was a connection to the website, even if it did
// not answer as hoped. If a page fails, other files may still work.
func Reached(err error) bool {
	var status StatusError
	var lost lostError
	return err == nil || errors.As(err, &status) || errors.As(err, &lost) || errors.Is(err, ErrNotModified)
}

// Exists reports whether there is anything to connect to under the name of a
// website, as far as one can tell from the error.
func Exists(err error) bool {
	var dns *net.DNSError
	return Reached(err) || !errors.As(err, &dns) && !errors.Is(err, security.ErrNotPublic)
}

// Temporary reports whether it makes sense to try again soon.
func Temporary(err error) bool {
	for _, final := range []error{ErrNotModified, ErrTooLarge, ErrNotIcon, errRedirects, security.ErrNotPublic} {
		if errors.Is(err, final) {
			return false
		}
	}
	var status StatusError
	var dns *net.DNSError
	var cert *tls.CertificateVerificationError
	switch {
	case errors.As(err, &status):
		return status >= 500 || status == http.StatusTooManyRequests || status == http.StatusRequestTimeout
	case errors.As(err, &dns):
		return !dns.IsNotFound
	}
	return err != nil && !errors.As(err, &cert)
}

// Version identifies the version of a file, so that it is only downloaded again
// if it has changed.
type Version struct {
	ETag     string `json:"etag,omitempty"`
	Modified string `json:"modified,omitempty"`
}

func versionOf(resp *http.Response) Version {
	return Version{ETag: resp.Header.Get("ETag"), Modified: resp.Header.Get("Last-Modified")}
}

// Client downloads files. Its limits suit a program that visits very many
// websites and takes little from each.
type Client struct {
	http *http.Client
	// large limits how many large files are read at once.
	large chan struct{}
}

// Options change how a Client connects. They exist for tests.
type Options struct {
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
	TLS  *tls.Config
}

// New returns a client that only connects to public addresses.
func New(o Options) *Client {
	proxies := &httpproxy.Config{}
	if o.Dial == nil {
		proxies = httpproxy.FromEnvironment()
		o.Dial = dialer(proxies)
	}
	findProxy := proxies.ProxyFunc()
	return &Client{
		large: make(chan struct{}, 4),
		http: &http.Client{
			Transport: &http.Transport{
				Proxy: func(r *http.Request) (*url.URL, error) {
					proxy, err := findProxy(r.URL)
					if proxy == nil || err != nil {
						return nil, err
					}
					return proxy, checkName(r.Context(), r.URL.Hostname())
				},
				DialContext:       o.Dial,
				TLSClientConfig:   o.TLS,
				ForceAttemptHTTP2: true,
				// Of most pages only the start is needed. A website may not
				// send much more than that before it is told to stop.
				HTTP2: &http.HTTP2Config{
					MaxReadFrameSize:              16 << 10,
					MaxReceiveBufferPerStream:     128 << 10,
					MaxReceiveBufferPerConnection: 256 << 10,
				},

				// A website is visited once a day or so. Connections are only
				// kept for the icon that follows the page.
				MaxIdleConns:        64,
				MaxIdleConnsPerHost: 2,
				MaxConnsPerHost:     6,
				IdleConnTimeout:     10 * time.Second,

				TLSHandshakeTimeout:    5 * time.Second,
				ResponseHeaderTimeout:  6 * time.Second,
				MaxResponseHeaderBytes: 64 << 10,
				WriteBufferSize:        2 << 10,
			},
			CheckRedirect: func(_ *http.Request, via []*http.Request) error {
				if len(via) > maxRedirects {
					return errRedirects
				}
				return nil
			},
		},
	}
}

// Close closes the connections that are not in use.
func (c *Client) Close() { c.http.CloseIdleConnections() }

// dialer connects to public addresses and to the proxies in the settings of the
// server, which are usually not public.
func dialer(proxies *httpproxy.Config) func(ctx context.Context, network, address string) (net.Conn, error) {
	public := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: -1, Control: security.DialControl}
	anywhere := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: -1}
	trusted := map[string]bool{}
	for _, proxy := range []string{proxies.HTTPProxy, proxies.HTTPSProxy} {
		if !strings.Contains(proxy, "://") {
			proxy = "http://" + proxy
		}
		u, err := url.Parse(proxy)
		if err != nil || u.Host == "" {
			continue
		}
		port := u.Port()
		if port == "" {
			port = map[string]string{"http": "80", "https": "443", "socks5": "1080", "socks5h": "1080"}[u.Scheme]
		}
		trusted[net.JoinHostPort(u.Hostname(), port)] = true
	}
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		if trusted[address] {
			return anywhere.DialContext(ctx, network, address)
		}
		return public.DialContext(ctx, network, address)
	}
}

// checkName refuses names that lead to a private address. It is only needed
// with a proxy, because then the connection is not made here.
func checkName(ctx context.Context, name string) error {
	addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", name)
	if err != nil {
		return err
	}
	for _, addr := range addrs {
		if !security.IsPublic(addr) {
			return fmt.Errorf("%w: %s", security.ErrNotPublic, addr)
		}
	}
	return nil
}

// Page is a web page that is being downloaded.
type Page struct {
	// Body is empty if the file is not HTML.
	Body    io.ReadCloser
	URL     *url.URL // the address after any redirects
	Version Version
}

// Page opens a web page, unless the known version is still current. The caller
// closes the body. It ends after MaxPage bytes.
func (c *Client) Page(ctx context.Context, address string, known Version) (*Page, error) {
	ctx, cancel := context.WithCancel(ctx)
	resp, err := c.get(ctx, address, "text/html,application/xhtml+xml,*/*;q=0.8", known)
	if err != nil {
		cancel()
		return nil, err
	}
	page := &Page{URL: resp.Request.URL, Version: versionOf(resp)}
	kind := strings.ToLower(resp.Header.Get("Content-Type"))
	if kind != "" && !strings.Contains(kind, "html") && !strings.Contains(kind, "xml") {
		_ = resp.Body.Close()
		cancel()
		page.Body = http.NoBody
		return page, nil
	}
	page.Body = &body{Reader: io.LimitReader(resp.Body, MaxPage), rest: resp.Body, cancel: cancel, http1: resp.ProtoMajor == 1}
	return page, nil
}

// body is the body of a web page, which is rarely read to the end.
type body struct {
	io.Reader
	rest   io.ReadCloser
	cancel context.CancelFunc
	http1  bool
}

// Close closes the body. In HTTP/1 a connection can only be used again after
// the whole answer has been read, so it reads the rest if that is quick.
func (b *body) Close() error {
	if b.http1 {
		late := time.AfterFunc(200*time.Millisecond, b.cancel)
		_, _ = io.CopyN(io.Discard, b.rest, 64<<10)
		late.Stop()
	}
	err := b.rest.Close()
	b.cancel()
	return err
}

// Icon downloads an icon file, unless the known version is still current.
func (c *Client) Icon(ctx context.Context, address string, known Version) ([]byte, Version, error) {
	resp, err := c.get(ctx, address, "image/avif,image/webp,image/svg+xml,image/*,*/*;q=0.8", known)
	if err != nil {
		return nil, known, err
	}
	defer resp.Body.Close()
	file, err := c.read(ctx, resp)
	return file, versionOf(resp), err
}

func (c *Client) get(ctx context.Context, address, accept string, known Version) (*http.Response, error) {
	var connected atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", accept)
	if known.ETag != "" {
		req.Header.Set("If-None-Match", known.ETag)
	}
	if known.Modified != "" {
		req.Header.Set("If-Modified-Since", known.Modified)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if connected.Load() {
			err = lostError{err}
		}
		return nil, err
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil
	}
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified && known != (Version{}) {
		return nil, ErrNotModified
	}
	return nil, StatusError(resp.StatusCode)
}

// read returns the whole file. Only a few large files are read at the same
// time, which limits the memory that it takes.
func (c *Client) read(ctx context.Context, resp *http.Response) ([]byte, error) {
	const sniff, small = 512, 256 << 10
	length := resp.ContentLength // -1 if it is not known
	if length > MaxIcon {
		return nil, ErrTooLarge
	}
	var file bytes.Buffer
	file.Grow(int(min(max(length, sniff), small)))
	n, err := io.CopyN(&file, resp.Body, sniff)
	if isPage(file.Bytes()) {
		return nil, ErrNotIcon
	}
	if err == nil {
		var more int64
		more, err = io.CopyN(&file, resp.Body, small-sniff)
		n += more
	}
	if err == nil {
		select {
		case c.large <- struct{}{}:
			defer func() { <-c.large }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if length > n {
			file.Grow(int(length - n))
		}
		if _, err = io.CopyN(&file, resp.Body, MaxIcon-n+1); err == nil {
			err = ErrTooLarge
		}
	}
	if err != io.EOF {
		return nil, err
	}
	return file.Bytes(), nil
}

// isPage reports whether a file starts like an HTML page.
func isPage(start []byte) bool {
	start = bytes.TrimLeft(bytes.TrimPrefix(start, []byte("\xef\xbb\xbf")), " \t\r\n")
	for _, mark := range []string{"<!doctype html", "<html", "<head", "<body", "<script"} {
		if len(start) >= len(mark) && strings.EqualFold(string(start[:len(mark)]), mark) {
			return true
		}
	}
	return false
}
