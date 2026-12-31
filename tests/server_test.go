//go:build integration

// Package tests starts the real server and talks to it over HTTP.
package tests

import (
	"bytes"
	"fmt"
	"image/png"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

var program string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "favicon")
	if err != nil {
		panic(err)
	}
	program = filepath.Join(dir, "favicon-server")
	if runtime.GOOS == "windows" {
		program += ".exe"
	}
	build := exec.Command("go", "build", "-ldflags", "-X main.Version=1.2.3-test", "-o", program, "../cmd/server")
	build.Stdout, build.Stderr = os.Stdout, os.Stderr
	code := 1
	if err := build.Run(); err == nil {
		code = m.Run()
	}
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// server is a running server.
type server struct {
	t      *testing.T
	url    string
	cmd    *exec.Cmd
	output *bytes.Buffer
}

func start(t *testing.T, args ...string) *server {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	s := &server{t: t, url: "http://" + addr, output: &bytes.Buffer{}}
	s.cmd = exec.Command(program, append([]string{"-addr", addr, "-cache-dir", filepath.Join(t.TempDir(), "cache")}, args...)...)
	s.cmd.Stdout, s.cmd.Stderr = s.output, s.output
	if err := s.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if s.cmd.ProcessState == nil {
			_ = s.cmd.Process.Kill()
			_ = s.cmd.Wait()
		}
		if t.Failed() {
			t.Logf("output of the server:\n%s", s.output)
		}
	})
	for began := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		resp, err := http.Get(s.url + "/health")
		if err == nil {
			_ = resp.Body.Close()
			return s
		}
		if time.Since(began) > 20*time.Second {
			t.Fatalf("the server does not answer: %v", err)
		}
	}
}

func (s *server) get(path string, headers ...string) (*http.Response, []byte) {
	s.t.Helper()
	r, err := http.NewRequest(http.MethodGet, s.url+path, nil)
	if err != nil {
		s.t.Fatal(err)
	}
	for i := 0; i < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		s.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		s.t.Fatal(err)
	}
	return resp, body
}

func TestVersion(t *testing.T) {
	out, err := exec.Command(program, "-version").Output()
	if err != nil || string(out) != "1.2.3-test\n" {
		t.Errorf("got %q, %v", out, err)
	}
	if out, err := exec.Command(program, "-nonsense").CombinedOutput(); err == nil || !bytes.Contains(out, []byte("-cache-dir")) {
		t.Errorf("a wrong option: %v\n%s", err, out)
	}
}

func TestHealth(t *testing.T) {
	resp, body := start(t).get("/health")
	if resp.StatusCode != http.StatusOK || string(body) != `{"status":"ok"}` {
		t.Errorf("status %d, %s", resp.StatusCode, body)
	}
}

// Nothing on this machine can be reached through the server, so these are
// default icons.
func TestDefaultIcon(t *testing.T) {
	asked := false
	private, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer private.Close()
	go func() {
		if conn, err := private.Accept(); err == nil {
			asked = true
			_ = conn.Close()
		}
	}()

	s := start(t)
	for _, page := range []string{"", "localhost", "http://" + private.Addr().String() + "/", "http://169.254.169.254/latest/meta-data/"} {
		for size, accept := range map[int]string{16: "*/*", 32: "image/avif,image/webp,*/*", 100: "image/png"} {
			resp, body := s.get(fmt.Sprintf("/favicons?url=%s&sz=%d", page, size), "Accept", accept)
			if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "image/png" {
				t.Errorf("%q: status %d, %s", page, resp.StatusCode, resp.Header.Get("Content-Type"))
			}
			img, err := png.Decode(bytes.NewReader(body))
			if err != nil || img.Bounds().Dx() != size {
				t.Errorf("%q at %d pixels: %v", page, size, err)
			}
		}
	}
	if asked {
		t.Error("the server connected to a private address")
	}
}

func TestFormats(t *testing.T) {
	s := start(t)
	for accept, want := range map[string]string{"image/avif": "\x00\x00\x00", "image/webp": "RIFF", "image/png": "\x89PNG"} {
		for range 2 {
			resp, body := s.get("/favicons?sz=64", "Accept", accept)
			if got := resp.Header.Get("Content-Type"); got != accept || !bytes.HasPrefix(body, []byte(want)) {
				t.Errorf("%s: got %s that starts with %.4q", accept, got, body)
			}
		}
	}
}

func TestNotModified(t *testing.T) {
	s := start(t)
	first, _ := s.get("/favicons")
	resp, body := s.get("/favicons", "If-None-Match", first.Header.Get("ETag"))
	if resp.StatusCode != http.StatusNotModified || len(body) != 0 {
		t.Errorf("status %d, %d bytes", resp.StatusCode, len(body))
	}
}

func TestMetrics(t *testing.T) {
	s := start(t)
	s.get("/favicons")
	_, body := s.get("/metrics")
	for _, want := range []string{
		`favicon_build_info{version="1.2.3-test"} 1`,
		`favicon_request_duration_milliseconds_count{path="/favicons"} 1`,
	} {
		if !strings.Contains(string(body), want+"\n") {
			t.Errorf("%s is missing in\n%s", want, body)
		}
	}
}

func TestRateLimit(t *testing.T) {
	s := start(t, "-ip-rate-limit", "1", "-ip-rate-limit-burst", "5", "-trusted-proxies", "none")
	limited := 0
	for i := range 20 {
		// Another address in this header must not help.
		resp, _ := s.get("/favicons", "X-Forwarded-For", fmt.Sprintf("198.51.100.%d", i))
		if resp.StatusCode == http.StatusTooManyRequests {
			limited++
		}
	}
	if limited < 10 {
		t.Errorf("%d of 20 requests were limited, want 15", limited)
	}
	if resp, _ := s.get("/health"); resp.StatusCode != http.StatusOK {
		t.Errorf("/health has the status %d", resp.StatusCode)
	}
}

func TestStop(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("there is no such signal")
	}
	s := start(t)
	if err := s.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- s.cmd.Wait() }()
	select {
	case err := <-ended:
		if err != nil {
			t.Errorf("the server ended with %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Error("the server is still running")
	}
}
