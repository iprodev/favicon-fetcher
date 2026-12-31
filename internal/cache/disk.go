package cache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"faviconsvc/pkg/logger"
	"faviconsvc/pkg/metrics"
)

// Folder is a part of the cache on disk.
type Folder string

// The folders of the cache.
const (
	Pages Folder = "resolved" // which icons a page has
	Files Folder = "orig"     // icons as they were downloaded
	Icons Folder = "resized"  // icons as they are served
)

var folders = []Folder{Pages, Files, Icons}

// tmpPrefix starts the names of files that are still being written.
const tmpPrefix = ".tmp-"

// Disk is a cache in files. When it is full, the files that have not been used
// for the longest time go first.
type Disk struct {
	dir string
	// keep is how long a file stays after its last use.
	keep time.Duration
	// limit is the largest total size, or 0 for no limit.
	limit int64
	// written counts bytes since the last cleaning, and full asks for the next.
	written atomic.Int64
	full    chan struct{}
}

// OpenDisk returns the cache in dir and creates it if needed.
func OpenDisk(dir string, keep time.Duration, limit int64) (*Disk, error) {
	for _, f := range folders {
		if err := os.MkdirAll(filepath.Join(dir, string(f)), 0o755); err != nil {
			return nil, err
		}
	}
	_ = os.Remove(filepath.Join(dir, "fallback")) // an empty folder of older versions
	return &Disk{dir: dir, keep: max(keep, 1), limit: limit, full: make(chan struct{}, 1)}, nil
}

// Name turns any text or data into a file name.
func Name[T string | []byte](text T) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:16])
}

// Read returns a file.
func (d *Disk) Read(folder Folder, name string) ([]byte, bool) {
	path := filepath.Join(d.dir, string(folder), name)
	file, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || info.Size() == 0 {
		return nil, false
	}
	data := make([]byte, info.Size())
	if _, err := io.ReadFull(file, data); err != nil {
		return nil, false
	}
	// The time of a file says when it was last used. It does not have to be
	// exact, so most reads need no write.
	if now := time.Now(); now.Sub(info.ModTime()) > d.keep/4 {
		_ = os.Chtimes(path, now, now)
	}
	return data, true
}

// Write stores a file made of the given parts. A reader sees either the old
// file or the whole new one. The file is not forced to disk: after a power cut
// it may be missing or empty, and then it is made again.
func (d *Disk) Write(folder Folder, name string, parts ...[]byte) error {
	dir := filepath.Join(d.dir, string(folder))
	tmp, err := os.CreateTemp(dir, tmpPrefix)
	if err != nil {
		return err
	}
	var size int64
	for _, part := range parts {
		if err == nil {
			_, err = tmp.Write(part)
			size += int64(len(part))
		}
	}
	err = errors.Join(err, tmp.Close())
	if err == nil {
		err = os.Rename(tmp.Name(), filepath.Join(dir, name))
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	if total := d.written.Add(size); d.limit > 0 && total > d.limit/8 {
		select {
		case d.full <- struct{}{}:
		default:
		}
	}
	return nil
}

// CleanEvery removes old files now and then until ctx ends. If the cache has a
// limit, it also does so when much has been written.
func (d *Disk) CleanEvery(ctx context.Context, interval time.Duration) {
	// Not right at the start, when there is enough to do.
	timer := time.NewTimer(min(interval, 10*time.Second))
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-d.full:
		}
		d.Clean(ctx)
		timer.Reset(interval)
	}
}

// Clean removes files that are no longer used and, if the cache is too large,
// those that were used least recently. It needs the same small amount of
// memory for any number of files.
func (d *Disk) Clean(ctx context.Context) {
	d.written.Store(0)
	now := time.Now()
	var used [1024]int64 // bytes by age, in equal steps up to keep
	slot := func(info fs.FileInfo) int {
		part := float64(now.Sub(info.ModTime())) / float64(d.keep)
		return min(max(int(part*float64(len(used))), 0), len(used)-1)
	}
	var total int64
	removed, freed := 0, int64(0)
	d.each(ctx, func(path string, info fs.FileInfo) {
		age := now.Sub(info.ModTime())
		if age > d.keep || unfinished(info) && age > 5*time.Minute {
			if os.Remove(path) == nil {
				removed, freed = removed+1, freed+info.Size()
			}
			return
		}
		used[slot(info)] += info.Size()
		total += info.Size()
	})

	if d.limit > 0 && total > d.limit {
		// Make a little more room than needed, so that this is not needed each time.
		goal := d.limit - d.limit/10
		oldest := len(used) - 1
		for left := total; oldest > 0; oldest-- {
			if left -= used[oldest]; left <= goal {
				break
			}
		}
		d.each(ctx, func(path string, info fs.FileInfo) {
			if total > goal && slot(info) >= oldest && !unfinished(info) && os.Remove(path) == nil {
				total -= info.Size()
				removed, freed = removed+1, freed+info.Size()
			}
		})
	}

	metrics.CacheSize.Set(total)
	metrics.CacheEvictions.Add(int64(removed))
	if removed > 0 {
		logger.Info("Cache: removed %d old files (%d KB), %d KB in use", removed, freed>>10, total>>10)
	}
}

// unfinished reports whether a file is being written. If it is old, it was left
// behind when the program stopped.
func unfinished(info fs.FileInfo) bool { return strings.HasPrefix(info.Name(), tmpPrefix) }

// each calls f for every file. It reads the folders in pieces, because they can
// hold millions of files.
func (d *Disk) each(ctx context.Context, f func(path string, info fs.FileInfo)) {
	for _, folder := range folders {
		dir := filepath.Join(d.dir, string(folder))
		open, err := os.Open(dir)
		if err != nil {
			continue
		}
		for ctx.Err() == nil {
			entries, end := open.ReadDir(256)
			for _, e := range entries {
				if info, err := e.Info(); err == nil && info.Mode().IsRegular() {
					f(filepath.Join(dir, e.Name()), info)
				}
			}
			if end != nil {
				break
			}
		}
		_ = open.Close()
	}
}
