//go:build lint

// Package engine is resvg, translated to Go. This version has no content: it is
// for linters, which would take hours for the real one.
package engine

import "context"

// Module is one instance of the engine, with a memory of its own.
type Module struct{}

// New starts an engine.
func New() *Module { return &Module{} }

// InterruptOn stops the engine when ctx ends. The result ends that. It returns
// false if the engine has been stopped.
func (*Module) InterruptOn(context.Context) (stop func() bool) { return func() bool { return true } }

// Xalloc returns the address of size bytes for a file.
func (*Module) Xalloc(size int32) int32 { return size }

// Xrender draws a file and returns the address of the picture, or 0.
func (*Module) Xrender(file, length, size int32) int32 { return file + length + size }

// Xmemory returns the memory of the engine.
func (*Module) Xmemory() interface{ Slice() *[]byte } { return nil }
