// Package webtest is a small internet for tests. Everything stays in memory, so
// it also works with the clock of testing/synctest.
package webtest

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"faviconsvc/internal/fetch"
)

// Web is an internet with a few websites.
type Web struct {
	Client *fetch.Client

	mu       sync.Mutex
	sites    map[string]http.Handler
	dial     map[string]error
	requests []string
	dials    int
	over     bool
	busy     sync.WaitGroup // websites that are answering
	plain    listener
	secure   listener
}

// New returns an internet without websites. It ends with the test.
func New(t testing.TB) *Web {
	w := &Web{
		sites:  map[string]http.Handler{},
		dial:   map[string]error{},
		plain:  listener{conns: make(chan net.Conn), closed: make(chan struct{})},
		secure: listener{conns: make(chan net.Conn), closed: make(chan struct{})},
	}
	server := &http.Server{
		Handler:   http.HandlerFunc(w.serve),
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{certificate()}, NextProtos: []string{"h2", "http/1.1"}},
		ErrorLog:  log.New(io.Discard, "", 0),
	}
	w.Client = fetch.New(fetch.Options{Dial: w.Dial, TLS: &tls.Config{InsecureSkipVerify: true}})
	var running sync.WaitGroup
	running.Go(func() { _ = server.Serve(&w.plain) })
	running.Go(func() { _ = server.ServeTLS(&w.secure, "", "") })
	t.Cleanup(func() {
		w.Client.Close()
		_ = server.Close()
		running.Wait()
		w.mu.Lock()
		w.over = true
		w.mu.Unlock()
		w.busy.Wait()
	})
	return w
}

var certificate = sync.OnceValue(func() tls.Certificate {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		panic(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
})

// Site adds a website for http and https, or replaces it.
func (w *Web) Site(host string, h http.HandlerFunc) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.sites[host] = h
}

// Files adds a website that consists of files. Those without a dot in their
// name are pages, unless they are drawings.
func (w *Web) Files(host string, files map[string]string) {
	w.Site(host, func(rw http.ResponseWriter, r *http.Request) {
		file, ok := files[r.URL.RequestURI()]
		if !ok {
			http.NotFound(rw, r)
			return
		}
		if !strings.Contains(r.URL.Path, ".") && !strings.HasPrefix(file, "<svg") {
			rw.Header().Set("Content-Type", "text/html; charset=utf-8")
		}
		_, _ = io.WriteString(rw, file)
	})
}

// Refuse makes connections fail with err. The address is a host, or a host with
// a port. With a nil error it works again.
func (w *Web) Refuse(address string, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.dial[address] = err
}

// ErrRefused is the error for a website that is not there at the moment.
var ErrRefused = &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}

// Requests returns the requests that websites have received, such as
// "https://example.com/", and forgets them.
func (w *Web) Requests() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	list := w.requests
	w.requests = nil
	return list
}

// Dials returns the number of connections made so far.
func (w *Web) Dials() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.dials
}

// Dial connects to a website.
func (w *Web) Dial(ctx context.Context, _, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	w.mu.Lock()
	w.dials++
	_, known := w.sites[host]
	err = w.dial[address]
	if err == nil {
		err = w.dial[host]
	}
	w.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if !known {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}}
	}
	l := &w.secure
	if port != "443" {
		l = &w.plain
	}
	client, server := connect()
	select {
	case l.conns <- server:
		return client, nil
	case <-l.closed:
		err = net.ErrClosed
	case <-ctx.Done():
		err = ctx.Err()
	}
	_ = client.Close()
	_ = server.Close()
	return nil, err
}

// conn is one end of a connection. Unlike net.Pipe it holds a few writes, as a
// network does: with TLS and HTTP/2 both sides start by writing.
type conn struct {
	net.Conn
	peer   *conn
	out    chan []byte
	closed chan struct{}
	once   sync.Once
}

func connect() (a, b *conn) {
	x, y := net.Pipe()
	a = &conn{Conn: x, out: make(chan []byte, 16), closed: make(chan struct{})}
	b = &conn{Conn: y, out: make(chan []byte, 16), closed: make(chan struct{}), peer: a}
	a.peer = b
	go a.send()
	go b.send()
	return a, b
}

func (c *conn) Write(p []byte) (int, error) {
	select {
	case <-c.closed:
		return 0, net.ErrClosed
	default:
	}
	select {
	case c.out <- bytes.Clone(p):
		return len(p), nil
	case <-c.closed:
		return 0, net.ErrClosed
	}
}

func (c *conn) send() {
	defer c.Conn.Close()
	for {
		select {
		case p := <-c.out:
			if _, err := c.Conn.Write(p); err != nil {
				_ = c.Close()
				return
			}
		case <-c.closed:
			for {
				select {
				case p := <-c.out:
					if _, err := c.Conn.Write(p); err != nil {
						return
					}
				default:
					return
				}
			}
		}
	}
}

// Close closes the connection after everything written has been sent, unless
// nobody reads it any more.
func (c *conn) Close() error {
	c.once.Do(func() {
		close(c.closed)
		_ = c.Conn.SetReadDeadline(time.Unix(1, 0))
		select {
		case <-c.peer.closed:
			_ = c.Conn.Close()
			_ = c.peer.Conn.Close()
		default:
		}
	})
	return nil
}

// SetDeadline only applies to reads. Writes hardly ever wait.
func (c *conn) SetDeadline(t time.Time) error { return c.SetReadDeadline(t) }

// SetReadDeadline implements net.Conn.
func (c *conn) SetReadDeadline(t time.Time) error {
	select {
	case <-c.closed:
		return net.ErrClosed
	default:
		return c.Conn.SetReadDeadline(t)
	}
}

// SetWriteDeadline implements net.Conn.
func (c *conn) SetWriteDeadline(time.Time) error { return nil }

func (w *Web) serve(rw http.ResponseWriter, r *http.Request) {
	scheme := "http://"
	if r.TLS != nil {
		scheme = "https://"
	}
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = r.Host
	}
	w.mu.Lock()
	if w.over {
		w.mu.Unlock()
		return
	}
	w.busy.Add(1)
	defer w.busy.Done()
	site := w.sites[host]
	w.requests = append(slices.Clip(w.requests), scheme+r.Host+r.URL.RequestURI())
	w.mu.Unlock()
	if site == nil {
		http.NotFound(rw, r)
		return
	}
	site.ServeHTTP(rw, r)
}

type listener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func (l *listener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *listener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *listener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1)} }
