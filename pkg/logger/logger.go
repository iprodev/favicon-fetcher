// Package logger writes one line for each message.
package logger

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
)

// Level says how important a message is.
type Level int32

// The levels, from the least to the most important.
const (
	DEBUG Level = iota
	INFO
	WARN
	ERROR
)

var names = [...]string{"DEBUG", "INFO", "WARN", "ERROR"}

var (
	level atomic.Int32

	mu  sync.Mutex // guards out and buf
	out io.Writer  = os.Stdout
	buf []byte
)

func init() { SetLevel(INFO) }

// ParseLevel returns the level with the given name, or INFO.
func ParseLevel(name string) Level {
	for i, n := range names {
		if strings.EqualFold(n, name) {
			return Level(i)
		}
	}
	return INFO
}

// SetLevel leaves out messages below l.
func SetLevel(l Level) { level.Store(int32(l)) }

// Enabled reports whether messages of level l are written.
func Enabled(l Level) bool { return int32(l) >= level.Load() }

// SetOutput changes where messages go.
func SetOutput(w io.Writer) {
	mu.Lock()
	defer mu.Unlock()
	out = w
}

// Debug writes a message that helps to find a problem.
func Debug(format string, args ...any) { write(DEBUG, format, args) }

// Info writes a message about normal operation.
func Info(format string, args ...any) { write(INFO, format, args) }

// Warn writes a message about something unexpected.
func Warn(format string, args ...any) { write(WARN, format, args) }

// Error writes a message about something that must be fixed.
func Error(format string, args ...any) { write(ERROR, format, args) }

func write(l Level, format string, args []any) {
	if !Enabled(l) {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	b := time.Now().AppendFormat(append(buf[:0], '['), "2006-01-02 15:04:05")
	b = append(append(append(b, "] "...), names[l]...), ": "...)
	start := len(b)
	b = fmt.Appendf(b, format, args...)
	// Parts of messages come from outside. They must not be able to start a
	// line of their own.
	if bytes.ContainsFunc(b[start:], unicode.IsControl) {
		quoted := strconv.Quote(string(b[start:]))
		b = append(b[:start], quoted[1:len(quoted)-1]...)
	}
	buf = append(b, '\n')
	_, _ = out.Write(buf)
}

// Writer returns a writer that turns each write into a message of level l.
func Writer(l Level) io.Writer { return writer(l) }

type writer Level

func (w writer) Write(p []byte) (int, error) {
	write(Level(w), "%s", []any{bytes.TrimSpace(p)})
	return len(p), nil
}
