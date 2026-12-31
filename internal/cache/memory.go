// Package cache keeps results in memory and on disk, and makes sure that work
// that is already being done is not started again.
package cache

import "sync"

// Memory keeps the most recently used values up to a total size.
type Memory[K comparable, V any] struct {
	mu    sync.Mutex
	limit int
	used  int
	items map[K]*item[K, V]
	// ring links all items, from the most to the least recently used.
	ring item[K, V]
}

type item[K comparable, V any] struct {
	next, prev *item[K, V]
	key        K
	value      V
	size       int
}

// NewMemory returns a Memory for values of limit bytes in total. With a limit
// of 0 it keeps nothing.
func NewMemory[K comparable, V any](limit int) *Memory[K, V] {
	m := &Memory[K, V]{limit: limit, items: map[K]*item[K, V]{}}
	m.ring.next, m.ring.prev = &m.ring, &m.ring
	return m
}

// Get returns the value for key.
func (m *Memory[K, V]) Get(key K) (value V, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	it, ok := m.items[key]
	if !ok {
		return value, false
	}
	it.unlink()
	m.first(it)
	return it.value, true
}

// Put stores a value that takes size bytes. To make room it drops the values
// that have not been used for the longest time.
func (m *Memory[K, V]) Put(key K, value V, size int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if old, ok := m.items[key]; ok {
		m.drop(old)
	}
	if size > m.limit {
		return
	}
	it := &item[K, V]{key: key, value: value, size: size}
	m.items[key] = it
	m.first(it)
	m.used += size
	for m.used > m.limit {
		m.drop(m.ring.prev)
	}
}

// Used returns the number of values and their total size.
func (m *Memory[K, V]) Used() (count, size int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.items), m.used
}

// first puts an item at the start of the ring.
func (m *Memory[K, V]) first(it *item[K, V]) {
	it.prev, it.next = &m.ring, m.ring.next
	it.prev.next, it.next.prev = it, it
}

func (it *item[K, V]) unlink() {
	it.prev.next, it.next.prev = it.next, it.prev
}

func (m *Memory[K, V]) drop(it *item[K, V]) {
	it.unlink()
	delete(m.items, it.key)
	m.used -= it.size
}
