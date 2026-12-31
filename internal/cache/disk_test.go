package cache

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"faviconsvc/pkg/metrics"
)

func open(t testing.TB, keep time.Duration, limit int64) *Disk {
	t.Helper()
	d, err := OpenDisk(filepath.Join(t.TempDir(), "new", "cache"), keep, limit)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func put(t testing.TB, d *Disk, folder Folder, name string, size int, age time.Duration) {
	t.Helper()
	if err := d.Write(folder, name, make([]byte, size)); err != nil {
		t.Fatal(err)
	}
	then := time.Now().Add(-age)
	if err := os.Chtimes(filepath.Join(d.dir, string(folder), name), then, then); err != nil {
		t.Fatal(err)
	}
}

// files returns the names of all files, with their folders.
func files(t testing.TB, d *Disk) (names []string) {
	t.Helper()
	for _, f := range folders {
		entries, err := os.ReadDir(filepath.Join(d.dir, string(f)))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			names = append(names, string(f)+"/"+e.Name())
		}
	}
	return names
}

func TestDisk(t *testing.T) {
	d := open(t, time.Hour, 0)
	if _, ok := d.Read(Files, "a"); ok {
		t.Error("found a file that was never written")
	}
	for _, parts := range [][][]byte{{[]byte("head"), []byte("\n"), []byte("body")}, {[]byte("new")}} {
		if err := d.Write(Files, "a", parts...); err != nil {
			t.Fatal(err)
		}
		if got, ok := d.Read(Files, "a"); !ok || !bytes.Equal(got, bytes.Join(parts, nil)) {
			t.Errorf("got %q, %v", got, ok)
		}
	}
	if _, ok := d.Read(Icons, "a"); ok {
		t.Error("the folders are not separate")
	}
	if got := files(t, d); len(got) != 1 {
		t.Errorf("files: %v", got)
	}

	// This is what a power cut can leave behind.
	if err := os.WriteFile(filepath.Join(d.dir, "orig", "b"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := d.Read(Files, "b"); ok {
		t.Error("an empty file was taken for a stored one")
	}
}

func TestDiskErrors(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenDisk(file, time.Hour, 0); err == nil {
		t.Error("used a file as the cache directory")
	}
	d := open(t, time.Hour, 0)
	if err := d.Write(Files, "no/such/folder", []byte("x")); err == nil {
		t.Error("wrote to a folder that does not exist")
	}
	if got := files(t, d); len(got) != 0 {
		t.Errorf("a failed write leaves %v", got)
	}
	if err := os.RemoveAll(d.dir); err != nil {
		t.Fatal(err)
	}
	if err := d.Write(Files, "a", []byte("x")); err == nil {
		t.Error("wrote although the cache is gone")
	}
	d.Clean(t.Context())
}

func TestName(t *testing.T) {
	seen := map[string]bool{}
	for _, s := range []string{"", "a", "../../etc/passwd", "https://example.com/" + strings.Repeat("x", 5000), "é/\x00"} {
		name := Name(s)
		if len(name) != 32 || strings.Trim(name, "0123456789abcdef") != "" || seen[name] {
			t.Errorf("%q: %q", s, name)
		}
		if Name([]byte(s)) != name {
			t.Error("text and data have different names")
		}
		seen[name] = true
	}
}

// A reader must never see half a file.
func TestDiskConcurrent(t *testing.T) {
	d := open(t, time.Hour, 0)
	var wg sync.WaitGroup
	for g := range 4 {
		content := bytes.Repeat([]byte{byte('a' + g)}, 10000+g)
		wg.Go(func() {
			for range 200 {
				if err := d.Write(Files, "x", content[:5000], content[5000:]); err != nil {
					t.Error(err)
				}
				got, ok := d.Read(Files, "x")
				if !ok || len(got) != 10000+int(got[0]-'a') || len(bytes.Trim(got, string(got[:1]))) != 0 {
					t.Errorf("got %d bytes, %v", len(got), ok)
				}
			}
		})
	}
	wg.Wait()
	if got := files(t, d); len(got) != 1 {
		t.Errorf("files: %v", got)
	}
}

func TestCleanByAge(t *testing.T) {
	d := open(t, time.Hour, 0)
	put(t, d, Files, "new", 10, 0)
	put(t, d, Files, "old", 10, 59*time.Minute)
	put(t, d, Files, "too-old", 10, 61*time.Minute)
	put(t, d, Pages, "too-old", 10, 24*time.Hour)
	put(t, d, Icons, "from-the-future", 10, -time.Hour)
	put(t, d, Icons, tmpPrefix+"left", 10, 6*time.Minute)
	put(t, d, Icons, tmpPrefix+"writing", 10, time.Minute)
	evicted := metrics.CacheEvictions.Get()

	d.Clean(t.Context())
	want := []string{"orig/new", "orig/old", "resized/.tmp-writing", "resized/from-the-future"}
	if got := files(t, d); !slices.Equal(got, want) {
		t.Errorf("left %v, want %v", got, want)
	}
	if n := metrics.CacheEvictions.Get() - evicted; n != 3 {
		t.Errorf("counted %d removed files, want 3", n)
	}
	if n := metrics.CacheSize.Get(); n != 40 {
		t.Errorf("the size is %d, want 40", n)
	}
}

func TestCleanBySize(t *testing.T) {
	d := open(t, time.Hour, 10_000)
	for i := range 100 {
		put(t, d, folders[i%3], fmt.Sprintf("%02d", i), 200, time.Duration(i)*30*time.Second)
	}
	d.Clean(t.Context())
	left := files(t, d)
	// 9000 bytes are left: the 45 files that were used last.
	if len(left) != 45 {
		t.Errorf("%d files are left, want 45", len(left))
	}
	for _, name := range left {
		var i int
		_, _ = fmt.Sscanf(name[strings.Index(name, "/")+1:], "%d", &i)
		if i >= 47 { // files of almost the same age may change places
			t.Errorf("%s is left, although it was not used for a long time", name)
		}
	}
	d.Clean(t.Context())
	if got := files(t, d); len(got) != len(left) {
		t.Errorf("the second cleaning removed %d files", len(left)-len(got))
	}
}

// Files written at the same moment must not all go because there are a few too many.
func TestCleanBySizeSameAge(t *testing.T) {
	d := open(t, time.Hour, 10_000)
	for i := range 60 {
		put(t, d, Files, fmt.Sprint(i), 200, time.Minute)
	}
	d.Clean(t.Context())
	if n := len(files(t, d)); n != 45 {
		t.Errorf("%d files are left, want 45", n)
	}
}

// However full the cache is, a file that is being written must stay.
func TestCleanBySizeLeavesUnfinishedFiles(t *testing.T) {
	d := open(t, time.Hour, 1000)
	put(t, d, Files, tmpPrefix+"writing", 5000, time.Minute)
	put(t, d, Files, "done", 5000, time.Second)
	d.Clean(t.Context())
	if got := files(t, d); !slices.Equal(got, []string{"orig/.tmp-writing"}) {
		t.Errorf("left %v", got)
	}
}

func TestReadingKeepsFiles(t *testing.T) {
	d := open(t, time.Hour, 0)
	put(t, d, Files, "used", 10, 50*time.Minute)
	put(t, d, Files, "just-used", 10, 5*time.Minute)
	modified := func(name string) time.Duration {
		info, err := os.Stat(filepath.Join(d.dir, "orig", name))
		if err != nil {
			t.Fatal(err)
		}
		return time.Since(info.ModTime()).Round(time.Minute)
	}
	d.Read(Files, "used")
	d.Read(Files, "just-used")
	if age := modified("used"); age != 0 {
		t.Errorf("the file looks unused for %v after a read", age)
	}
	if age := modified("just-used"); age != 5*time.Minute {
		t.Error("reading a file wrote to the disk without need")
	}
}

func TestCleanEvery(t *testing.T) {
	d := open(t, time.Hour, 1000)
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() {
		d.CleanEvery(ctx, time.Hour)
		close(ended)
	}()
	// The next regular cleaning is far away, but the cache is full.
	for i := range 20 {
		if err := d.Write(Files, fmt.Sprint(i), make([]byte, 100)); err != nil {
			t.Fatal(err)
		}
	}
	for start := time.Now(); len(files(t, d)) > 10; time.Sleep(time.Millisecond) {
		if time.Since(start) > 10*time.Second {
			t.Fatalf("%d files are left", len(files(t, d)))
		}
	}
	cancel()
	<-ended
}

func BenchmarkDiskRead(b *testing.B) {
	d := open(b, time.Hour, 0)
	put(b, d, Icons, "a", 1200, 0)
	b.ReportAllocs()
	for b.Loop() {
		if _, ok := d.Read(Icons, "a"); !ok {
			b.Fatal("not found")
		}
	}
}

func BenchmarkDiskWrite(b *testing.B) {
	d := open(b, time.Hour, 0)
	body := make([]byte, 1200)
	b.ReportAllocs()
	for b.Loop() {
		if err := d.Write(Icons, "a", []byte("{}\n"), body); err != nil {
			b.Fatal(err)
		}
	}
}
