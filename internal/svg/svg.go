// Package svg draws SVG icons.
//
// The drawing is done by resvg, translated to Go (see engine and rust). Each
// drawing has limits on time and memory, and a file that breaks the engine only
// costs that one engine: the next icon gets a new one.
package svg

import (
	"context"
	"errors"
	"fmt"
	"image"
	"runtime"
	"sync"
	"time"

	"faviconsvc/internal/svg/engine"
)

const (
	// maxFile is the largest file accepted. Icons are a few KB.
	maxFile = 1 << 20
	// timeLimit stops files made to keep the CPU busy. An icon takes about 1 ms.
	timeLimit = time.Second
	// maxIdleMemory is the largest engine kept for the next icon.
	maxIdleMemory = 4 << 20
)

// ErrInvalid means that the file cannot be drawn.
var ErrInvalid = errors.New("svg: cannot be drawn")

var (
	// idle holds engines between icons. The garbage collector empties it.
	idle sync.Pool
	// slots limits how many icons are drawn at once, so that files made to be
	// slow or large leave CPU and memory for everything else.
	slots = make(chan struct{}, min(max(runtime.GOMAXPROCS(0)/2, 1), 4))
)

// Render draws the file on a transparent square with sides of size pixels. The
// drawing is centered and keeps its shape.
func Render(ctx context.Context, file []byte, size int) (img *image.RGBA, err error) {
	defer func() {
		// The engine panics when a file breaks one of its limits.
		if p := recover(); p != nil {
			img, err = nil, fmt.Errorf("%w: %v", ErrInvalid, p)
		}
	}()
	if len(file) > maxFile || !Is(file) {
		return nil, ErrInvalid
	}
	file, ok := prepare(file)
	if !ok {
		return nil, ErrInvalid
	}

	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	ctx, cancel := context.WithTimeout(ctx, timeLimit)
	defer cancel()

	m, _ := idle.Get().(*engine.Module)
	if m == nil {
		m = engine.New()
	}
	stop := m.InterruptOn(ctx)
	defer stop()

	memory := m.Xmemory().Slice()
	in := m.Xalloc(int32(len(file)))
	copy((*memory)[uint32(in):], file)
	out := m.Xrender(in, int32(len(file)), int32(size))
	if out == 0 {
		err = ErrInvalid
	} else {
		img = image.NewRGBA(image.Rect(0, 0, size, size))
		copy(img.Pix, (*memory)[uint32(out):])
	}
	// After a panic the engine is in an unknown state and does not get here.
	if stop() && len(*memory) <= maxIdleMemory {
		idle.Put(m)
	}
	return img, err
}
