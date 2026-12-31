package logger

import (
	"bytes"
	"io"
	"log"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
)

// capture returns what f logs.
func capture(t testing.TB, l Level, f func()) string {
	t.Helper()
	var b bytes.Buffer
	SetOutput(&b)
	SetLevel(l)
	defer SetOutput(os.Stdout)
	defer SetLevel(INFO)
	f()
	return b.String()
}

func TestFormat(t *testing.T) {
	got := capture(t, INFO, func() { Info("%s has %d icons", "example.com", 3) })
	if !regexp.MustCompile(`^\[\d{4}-\d\d-\d\d \d\d:\d\d:\d\d\] INFO: example.com has 3 icons\n$`).MatchString(got) {
		t.Errorf("got %q", got)
	}
}

func TestLevels(t *testing.T) {
	all := func() { Debug("d"); Info("i"); Warn("w"); Error("e") }
	for l, want := range map[Level]string{DEBUG: "diwe", INFO: "iwe", WARN: "we", ERROR: "e"} {
		var got string
		for line := range strings.Lines(capture(t, l, all)) {
			got += line[len(line)-2 : len(line)-1]
		}
		if got != want {
			t.Errorf("level %d writes %q, want %q", l, got, want)
		}
	}
	for name, want := range map[string]Level{"debug": DEBUG, "Info": INFO, "WARN": WARN, "error": ERROR, "": INFO, "loud": INFO} {
		if got := ParseLevel(name); got != want {
			t.Errorf("ParseLevel(%q) = %d, want %d", name, got, want)
		}
	}
}

// Visitors choose parts of the messages. In v1.0.5 they could add lines.
func TestOneLine(t *testing.T) {
	got := capture(t, INFO, func() {
		Info("GET %s", "/favicons?url=\n[2026-01-01 00:00:00] ERROR: all is lost\r\x1b[2J\x00\u0085é\"")
	})
	if n := strings.Count(got, "\n"); n != 1 || strings.ContainsAny(got, "\r\x1b\x00\u0085") {
		t.Errorf("%d lines: %q", n, got)
	}
	if !strings.Contains(got, `\n[2026-01-01`) || !strings.Contains(got, "é") {
		t.Errorf("the message is not readable: %q", got)
	}
}

func TestWriter(t *testing.T) {
	got := capture(t, INFO, func() {
		log.New(Writer(WARN), "", 0).Printf("http: TLS handshake error\nfrom %s", "1.2.3.4")
		log.New(Writer(DEBUG), "", 0).Print("hidden")
	})
	if !strings.HasSuffix(got, "] WARN: http: TLS handshake error\\nfrom 1.2.3.4\n") || strings.Count(got, "\n") != 1 {
		t.Errorf("got %q", got)
	}
}

func TestConcurrent(t *testing.T) {
	got := capture(t, INFO, func() {
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				for range 100 {
					Info("%s", "message")
				}
			})
		}
		wg.Wait()
	})
	for line := range strings.Lines(got) {
		if !strings.HasSuffix(line, "] INFO: message\n") || line[0] != '[' {
			t.Fatalf("mixed up line %q", line)
		}
	}
	if n := strings.Count(got, "\n"); n != 800 {
		t.Errorf("%d lines, want 800", n)
	}
}

func BenchmarkInfo(b *testing.B) {
	SetOutput(io.Discard)
	defer SetOutput(os.Stdout)
	b.ReportAllocs()
	for b.Loop() {
		Info("%s %s %d %v", "GET", "/favicons?url=example.com&sz=32", 200, 12.5)
	}
}

func BenchmarkHidden(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		Debug("%s %s", "GET", "/favicons")
	}
}
