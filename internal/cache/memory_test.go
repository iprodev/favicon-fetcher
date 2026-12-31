package cache

import (
	"math/rand/v2"
	"sync"
	"testing"
)

func TestMemory(t *testing.T) {
	m := NewMemory[string, int](100)
	want := func(key string, value int, ok bool) {
		t.Helper()
		if got, found := m.Get(key); got != value || found != ok {
			t.Errorf("%s: got %d, %v; want %d, %v", key, got, found, value, ok)
		}
	}
	used := func(count, size int) {
		t.Helper()
		if c, s := m.Used(); c != count || s != size {
			t.Errorf("holds %d values of %d bytes, want %d of %d", c, s, count, size)
		}
	}

	want("a", 0, false)
	m.Put("a", 1, 40)
	m.Put("b", 2, 40)
	want("a", 1, true) // now b is the one not used for longest
	m.Put("c", 3, 40)
	want("b", 0, false)
	want("a", 1, true)
	want("c", 3, true)
	used(2, 80)

	m.Put("a", 4, 60) // replaces the old value and its size
	want("a", 4, true)
	used(2, 100)

	m.Put("d", 5, 101) // larger than everything
	want("d", 0, false)
	used(2, 100)
	m.Put("a", 5, 101) // the old value must not stay either
	want("a", 0, false)
	used(1, 40)

	m.Put("e", 6, 100)
	want("c", 0, false)
	want("e", 6, true)
	used(1, 100)
}

func TestMemoryOff(t *testing.T) {
	m := NewMemory[string, int](0)
	m.Put("a", 1, 1)
	if _, ok := m.Get("a"); ok {
		t.Error("kept a value without any room")
	}
}

// Compares it with a simple and slow version of the same thing.
func TestMemoryRandom(t *testing.T) {
	type entry struct{ key, value, size int }
	const limit = 1000
	m := NewMemory[int, int](limit)
	var model []entry // the least recently used one first
	find := func(key int) int {
		for i, e := range model {
			if e.key == key {
				return i
			}
		}
		return -1
	}
	r := rand.New(rand.NewPCG(1, 2))
	for step := range 20000 {
		key := r.IntN(60)
		i := find(key)
		if r.IntN(2) == 0 {
			value, ok := m.Get(key)
			if ok != (i >= 0) || ok && value != model[i].value {
				t.Fatalf("step %d: key %d: got %d, %v; want entry %d of %v", step, key, value, ok, i, model)
			}
			if ok {
				e := model[i]
				model = append(append(model[:i:i], model[i+1:]...), e)
			}
			continue
		}
		size := r.IntN(80)
		m.Put(key, step, size)
		if i >= 0 {
			model = append(model[:i:i], model[i+1:]...)
		}
		model = append(model, entry{key, step, size})
		total := 0
		for _, e := range model {
			total += e.size
		}
		for total > limit {
			total -= model[0].size
			model = model[1:]
		}
		if count, used := m.Used(); count != len(model) || used != total {
			t.Fatalf("step %d: holds %d values of %d bytes, want %d of %d", step, count, used, len(model), total)
		}
	}
}

func TestMemoryConcurrent(t *testing.T) {
	m := NewMemory[int, int](500)
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range 5000 {
				key := (i*7 + g) % 100
				if v, ok := m.Get(key); ok && v != key {
					t.Errorf("key %d has the value %d", key, v)
				}
				m.Put(key, key, 10)
			}
		})
	}
	wg.Wait()
	if count, used := m.Used(); used > 500 || used != 10*count {
		t.Errorf("%d values, %d bytes", count, used)
	}
}

func BenchmarkMemoryGet(b *testing.B) {
	m := NewMemory[string, []byte](1 << 20)
	m.Put("https://example.com/", nil, 1000)
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if _, ok := m.Get("https://example.com/"); !ok {
				b.Fatal("not found")
			}
		}
	})
}
