// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

// Package catalog provides the overlay registry shared by the UID and transfer
// syntax catalogs: a set of standard entries plus per-registry overrides and
// masks. Keeping one implementation means the two catalogs cannot drift in how
// they resolve, replace or hide an entry.
package catalog

import "sync"

// Registry is a copy-on-write overlay over a fixed standard catalog. Standard
// entries are never mutated; Register and Replace publish into an overlay and
// Unregister masks a standard entry for this Registry only.
//
// Key and Standard are supplied by the owning package, so a Registry holds no
// knowledge of UID or transfer syntax semantics.
type Registry[T any] struct {
	mu       sync.RWMutex
	overlay  map[string]T
	masked   map[string]struct{}
	standard func(key string) (T, bool)
}

// New returns an empty overlay registry resolving through standard.
func New[T any](standard func(key string) (T, bool)) *Registry[T] {
	return &Registry[T]{
		overlay:  make(map[string]T),
		masked:   make(map[string]struct{}),
		standard: standard,
	}
}

// Register publishes value under key without replacing an effective entry. It
// reports whether an entry was already effective, so the caller keeps ownership
// of its error type.
func (r *Registry[T]) Register(key string, value T, publish func(T)) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, found := r.resolveLocked(key); found {
		return false
	}
	if publish != nil {
		publish(value)
	}
	r.overlay[key] = value
	delete(r.masked, key)
	return true
}

// Replace publishes value under key and returns the previously effective entry.
func (r *Registry[T]) Replace(key string, value T, publish func(T)) (T, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	previous, found := r.resolveLocked(key)
	if publish != nil {
		publish(value)
	}
	r.overlay[key] = value
	delete(r.masked, key)
	return previous, found
}

// Unregister removes the effective entry under key and masks a standard entry.
func (r *Registry[T]) Unregister(key string) (T, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	previous, found := r.resolveLocked(key)
	if !found {
		return previous, false
	}
	delete(r.overlay, key)
	r.masked[key] = struct{}{}
	return previous, true
}

// Resolve returns the effective entry under key.
func (r *Registry[T]) Resolve(key string) (T, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.resolveLocked(key)
}

// Enumerate returns the effective entries, with overlay entries replacing their
// standard counterparts. The caller supplies the standard entries and orders the
// returned map itself.
func (r *Registry[T]) Enumerate(standard []T, key func(T) string) map[string]T {
	r.mu.RLock()
	defer r.mu.RUnlock()
	values := make(map[string]T, len(standard)+len(r.overlay))
	for _, value := range standard {
		valueKey := key(value)
		if _, masked := r.masked[valueKey]; !masked {
			values[valueKey] = value
		}
	}
	for valueKey, value := range r.overlay {
		values[valueKey] = value
	}
	return values
}

func (r *Registry[T]) resolveLocked(key string) (T, bool) {
	if value, found := r.overlay[key]; found {
		return value, true
	}
	if _, masked := r.masked[key]; masked {
		var zero T
		return zero, false
	}
	if r.standard == nil {
		var zero T
		return zero, false
	}
	return r.standard(key)
}
