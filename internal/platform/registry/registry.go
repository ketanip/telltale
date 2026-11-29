// Package registry holds named factories for swappable implementations (adapters).
//
// Every port that can be swapped by configuration gets one Registry. Adapters register
// themselves by name from an init function, and the composition root (internal/app)
// opens the one the config names:
//
//	// internal/adapters/blob/localfs
//	func init() { blob.Drivers.Register("localfs", New) }
//
//	// internal/app/wire.go
//	store, err := blob.Drivers.Open(cfg.Blob.Driver, cfg.Blob)
//
// This is the same pattern database/sql uses for drivers. It keeps the wiring explicit
// and checked by the compiler: no reflection, no container.
package registry

import (
	"fmt"
	"slices"
	"sync"
)

// Factory builds an implementation of T from its configuration C.
type Factory[T, C any] func(cfg C) (T, error)

// Registry maps driver names to factories for one port.
type Registry[T, C any] struct {
	kind      string
	mu        sync.RWMutex
	factories map[string]Factory[T, C]
}

// New returns an empty registry. kind names the port in error messages, e.g. "blob store".
func New[T, C any](kind string) *Registry[T, C] {
	return &Registry[T, C]{kind: kind, factories: map[string]Factory[T, C]{}}
}

// Register adds a factory under name. It panics on an empty name, a nil factory or a
// duplicate name: all three are programming errors that must fail at startup.
func (r *Registry[T, C]) Register(name string, f Factory[T, C]) {
	if name == "" {
		panic(fmt.Sprintf("registry %s: empty driver name", r.kind))
	}
	if f == nil {
		panic(fmt.Sprintf("registry %s: nil factory for %q", r.kind, name))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.factories[name]; dup {
		panic(fmt.Sprintf("registry %s: driver %q registered twice", r.kind, name))
	}
	r.factories[name] = f
}

// Open builds the implementation registered under name.
func (r *Registry[T, C]) Open(name string, cfg C) (T, error) {
	r.mu.RLock()
	f, ok := r.factories[name]
	r.mu.RUnlock()
	if !ok {
		var zero T
		return zero, fmt.Errorf("unknown %s driver %q (available: %v)", r.kind, name, r.Names())
	}
	impl, err := f(cfg)
	if err != nil {
		var zero T
		return zero, fmt.Errorf("open %s driver %q: %w", r.kind, name, err)
	}
	return impl, nil
}

// Names lists the registered driver names, sorted.
func (r *Registry[T, C]) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.factories))
	for n := range r.factories {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}
