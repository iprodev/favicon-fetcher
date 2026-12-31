package cache

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// Flight does a piece of work once for everyone who asks for it at the same time.
//
// The work belongs to nobody in particular: it goes on when the one who asked
// first leaves, so the others still get the result and it can be stored.
type Flight[K comparable, V any] struct {
	// Limit is the longest that the work may take.
	Limit time.Duration

	mu    sync.Mutex
	calls map[K]*call[V]
}

type call[V any] struct {
	done  chan struct{}
	value V
	err   error
}

// Do returns the result of work for key. It starts the work unless it is
// already being done. It returns early if ctx ends.
func (f *Flight[K, V]) Do(ctx context.Context, key K, work func(context.Context) (V, error)) (V, error) {
	c, _ := f.start(key, work)
	select {
	case <-c.done:
		return c.value, c.err
	case <-ctx.Done():
		var none V
		return none, ctx.Err()
	}
}

// Start starts the work for key and does not wait for it. It returns false if
// the work is already being done.
func (f *Flight[K, V]) Start(key K, work func(context.Context) (V, error)) bool {
	_, started := f.start(key, work)
	return started
}

func (f *Flight[K, V]) start(key K, work func(context.Context) (V, error)) (c *call[V], started bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if running, ok := f.calls[key]; ok {
		return running, false
	}
	if f.calls == nil {
		f.calls = map[K]*call[V]{}
	}
	c = &call[V]{done: make(chan struct{})}
	f.calls[key] = c
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), f.Limit)
		defer cancel()
		defer func() {
			// Nobody may be left waiting, whatever happens.
			if p := recover(); p != nil {
				c.err = fmt.Errorf("panic: %v", p)
			}
			f.mu.Lock()
			delete(f.calls, key)
			f.mu.Unlock()
			close(c.done)
		}()
		c.value, c.err = work(ctx)
	}()
	return c, true
}
