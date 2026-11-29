// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package buffer

import (
	"fmt"
	"io"
	"sync"
)

// LazyByteBuffer is a buffer that delays loading data until it's actually needed.
// The data is loaded once and cached for subsequent accesses.
// This is useful when you want to defer expensive data loading operations.
//
// When constructed with NewLazySized or NewLazySizedWithError, Size can be
// reported from metadata without forcing the loader to materialize the payload.
type LazyByteBuffer struct {
	loader func() ([]byte, error) // Function that loads the data
	data   []byte                 // Cached data after first load
	err    error                  // Cached loader error
	mu     sync.Mutex             // Protects all fields
	loaded bool                   // Whether loader has been called
	size   uint32                 // Declared size when known without loading
	sized  bool                   // Whether size was provided up front
}

// NewLazy creates a new lazy-loading buffer.
//
// Parameters:
//   - loader: A function that returns the byte data when called.
//     This function will be called at most once, when the data is first needed.
//
// Returns an error if loader is nil.
func NewLazy(loader func() []byte) (*LazyByteBuffer, error) {
	if loader == nil {
		return nil, fmt.Errorf("loader function cannot be nil")
	}
	return NewLazyWithError(func() ([]byte, error) {
		return loader(), nil
	})
}

// NewLazyWithError creates a lazy buffer whose loader can return errors.
// Size will be determined by loading the data unless a sized constructor is used.
func NewLazyWithError(loader func() ([]byte, error)) (*LazyByteBuffer, error) {
	if loader == nil {
		return nil, fmt.Errorf("loader function cannot be nil")
	}

	return &LazyByteBuffer{
		loader: loader,
	}, nil
}

// NewLazySized creates a lazy-loading buffer with a known size.
// Size can be queried without triggering a load.
func NewLazySized(size uint32, loader func() []byte) (*LazyByteBuffer, error) {
	if loader == nil {
		return nil, fmt.Errorf("loader function cannot be nil")
	}
	return NewLazySizedWithError(size, func() ([]byte, error) {
		return loader(), nil
	})
}

// NewLazySizedWithError creates a lazy buffer with a known size whose loader can return errors.
// Size can be queried without triggering a load.
func NewLazySizedWithError(size uint32, loader func() ([]byte, error)) (*LazyByteBuffer, error) {
	if loader == nil {
		return nil, fmt.Errorf("loader function cannot be nil")
	}

	return &LazyByteBuffer{
		loader: loader,
		size:   size,
		sized:  true,
	}, nil
}

// load ensures the data is loaded exactly once.
func (l *LazyByteBuffer) load() ([]byte, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if !l.loaded {
		l.data, l.err = l.loader()
		l.loaded = true
	}
	return l.data, l.err
}

// IsMemory reports whether the payload has already been loaded into memory.
//
// Before the first load the data is not buffered and accessing it performs
// deferred work, so this returns false to honor the ByteBuffer contract. A
// non-memory value lets a writer stream the value via WriteTo instead of
// materializing it through Data.
func (l *LazyByteBuffer) IsMemory() bool {
	return l.IsLoaded()
}

// Size returns the size of the buffer.
// If the size is known ahead of time, it is returned without triggering data loading.
func (l *LazyByteBuffer) Size() uint32 {
	if l.sized {
		return l.size
	}

	data, err := l.load()
	if err != nil {
		return 0
	}
	if data == nil {
		return 0
	}
	return uint32(len(data)) //nolint:gosec // DICOM buffer size within uint32 range
}

// Data returns all the buffer data.
// Note: This will trigger data loading if not already loaded.
func (l *LazyByteBuffer) Data() []byte {
	data, _ := l.load()
	return data
}

// LoadError triggers the deferred load and returns its error.
//
// Data cannot report a load failure and returns nil data instead, so callers
// that must not lose data silently (serializers, writers) use this first.
func (l *LazyByteBuffer) LoadError() error {
	_, err := l.load()
	return err
}

// GetByteRange reads a range of bytes from the buffer.
//
// Parameters:
//   - offset: Offset from the start of the buffer
//   - count: Number of bytes to read
//   - output: Destination buffer (must be at least 'count' bytes long)
//
// Returns an error if the operation fails.
// Note: This will trigger data loading if not already loaded.
func (l *LazyByteBuffer) GetByteRange(offset, count uint32, output []byte) error {
	if output == nil {
		return fmt.Errorf("output buffer cannot be nil")
	}

	if uint32(len(output)) < count { //nolint:gosec // buffer size check
		return fmt.Errorf("output buffer with %d bytes cannot fit %d bytes of data", len(output), count)
	}

	data, err := l.load()
	if err != nil {
		return fmt.Errorf("lazy loader failed: %w", err)
	}
	if data == nil {
		return fmt.Errorf("lazy loader returned nil data")
	}

	size := uint32(len(data)) //nolint:gosec // data size within uint32 range
	if offset > size || count > size-offset {
		return fmt.Errorf("range [%d:%d) exceeds buffer size %d", offset, offset+count, len(data))
	}

	start := int(offset)
	end := start + int(count)
	copy(output[:int(count)], data[start:end])
	return nil
}

// WriteTo writes the buffer contents to the given writer.
//
// Returns the number of bytes written and any error encountered.
// Note: This will trigger data loading if not already loaded.
func (l *LazyByteBuffer) WriteTo(w io.Writer) (int64, error) {
	if w == nil {
		return 0, fmt.Errorf("writer cannot be nil")
	}

	data, err := l.load()
	if err != nil {
		return 0, fmt.Errorf("lazy loader failed: %w", err)
	}
	if data == nil {
		return 0, nil
	}

	n, err := w.Write(data)
	if err != nil {
		return int64(n), err
	}
	if n != len(data) {
		return int64(n), io.ErrShortWrite
	}
	return int64(n), nil
}

// IsLoaded returns true if the data has been loaded.
// This is useful for checking if the lazy loading has been triggered.
func (l *LazyByteBuffer) IsLoaded() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.loaded
}
