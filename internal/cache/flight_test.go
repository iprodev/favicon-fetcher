package cache

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestFlightSharesWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := Flight[string, int]{Limit: time.Minute}
		var runs atomic.Int64
		var wg sync.WaitGroup
		for range 50 {
			wg.Go(func() {
				v, err := f.Do(t.Context(), "a", func(context.Context) (int, error) {
					time.Sleep(time.Second)
					return int(runs.Add(1)), nil
				})
				if v != 1 || err != nil {
					t.Errorf("got %d, %v", v, err)
				}
			})
		}
		wg.Wait()
		if runs.Load() != 1 {
			t.Errorf("the work was done %d times", runs.Load())
		}

		// Afterwards it is done again, and other keys do not wait.
		if v, _ := f.Do(t.Context(), "a", func(context.Context) (int, error) { return int(runs.Add(1)), nil }); v != 2 {
			t.Errorf("got %d the second time, want 2", v)
		}
		if len(f.calls) != 0 {
			t.Errorf("%d calls are left", len(f.calls))
		}
	})
}

// In v1.0.5 everybody got an error when the first visitor left.
func TestFlightGoesOnWhenTheFirstLeaves(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := Flight[string, string]{Limit: time.Minute}
		work := func(ctx context.Context) (string, error) {
			select {
			case <-time.After(time.Second):
				return "icon", nil
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
		first, leave := context.WithCancel(t.Context())
		var wg sync.WaitGroup
		wg.Go(func() {
			if _, err := f.Do(first, "a", work); !errors.Is(err, context.Canceled) {
				t.Errorf("the first got %v", err)
			}
		})
		synctest.Wait()
		wg.Go(func() {
			if v, err := f.Do(t.Context(), "a", work); v != "icon" || err != nil {
				t.Errorf("the second got %q, %v", v, err)
			}
		})
		synctest.Wait()
		leave()
		wg.Wait()
	})
}

func TestFlightStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := Flight[string, int]{Limit: time.Minute}
		done := false
		work := func(context.Context) (int, error) {
			time.Sleep(time.Second)
			done = true
			return 1, nil
		}
		if !f.Start("a", work) || f.Start("a", work) || !f.Start("b", func(context.Context) (int, error) { return 0, nil }) {
			t.Error("each key must be started exactly once")
		}
		if v, _ := f.Do(t.Context(), "a", nil); v != 1 || !done {
			t.Errorf("got %d from the work that was started before", v)
		}
	})
}

func TestFlightLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := Flight[string, int]{Limit: 5 * time.Second}
		start := time.Now()
		_, err := f.Do(t.Context(), "a", func(ctx context.Context) (int, error) {
			<-ctx.Done()
			return 0, ctx.Err()
		})
		if took := time.Since(start); !errors.Is(err, context.DeadlineExceeded) || took != 5*time.Second {
			t.Errorf("got %v after %v", err, took)
		}
	})
}

// A panic in the work of one must not end the program or leave others waiting.
func TestFlightPanic(t *testing.T) {
	f := Flight[string, int]{Limit: time.Minute}
	for range 2 {
		_, err := f.Do(t.Context(), "a", func(context.Context) (int, error) { panic("broken icon") })
		if err == nil || !strings.Contains(err.Error(), "broken icon") {
			t.Errorf("got %v", err)
		}
	}
}
