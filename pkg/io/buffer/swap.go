// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package buffer

import (
	"fmt"
	"io"

	"github.com/cocosip/go-dicom/pkg/io/endian"
)

// SwapByteBuffer is a buffer wrapper that swaps bytes in groups.
// This is used for specific DICOM transfer syntaxes (particularly GE private syntax)
// where bytes need to be swapped differently than endianness conversion.
//
// Note: This is different from EndianByteBuffer:
// - EndianByteBuffer converts between different endianness (little <-> big)
// - SwapByteBuffer always swaps bytes regardless of machine endianness
//
// Deprecated: EndianByteBuffer covers every conversion this module performs,
// including the GE private syntax that motivated SwapByteBuffer, so nothing here
// has a purpose for new code. The type is retained unchanged so existing
// importers keep working and will be removed in the next major version.
type SwapByteBuffer struct {
	internal ByteBuffer // The underlying buffer
	unitSize int        // Number of bytes to swap as a unit (2, 4, etc.)
}

// maxSwapUnitSize bounds the swap unit so WriteTo's chunk size stays positive.
// Chunks are rounded down to a multiple of unitSize; a unit larger than the
// chunk target would make every chunk empty and never make progress.
const maxSwapUnitSize = 1 << 20

// NewSwap creates a new swap buffer that wraps another buffer.
//
// Parameters:
//   - buffer: The underlying buffer to wrap
//   - unitSize: The number of bytes to swap as a unit (e.g., 2 for 16-bit swaps, 4 for 32-bit swaps)
//
// Returns an error if unitSize is invalid.
// NewSwap returns a buffer that swaps bytes in units of unitSize.
//
// Deprecated: use the EndianByteBuffer constructors, which express the byte order
// a transfer syntax actually requires. Retained for existing importers and
// removed in the next major version together with SwapByteBuffer.
func NewSwap(buffer ByteBuffer, unitSize int) (*SwapByteBuffer, error) {
	if buffer == nil {
		return nil, fmt.Errorf("buffer cannot be nil")
	}

	if unitSize < 1 {
		return nil, fmt.Errorf("unitSize must be positive, got %d", unitSize)
	}
	if unitSize > maxSwapUnitSize {
		return nil, fmt.Errorf("unitSize %d exceeds maximum supported size %d", unitSize, maxSwapUnitSize)
	}

	return &SwapByteBuffer{
		internal: buffer,
		unitSize: unitSize,
	}, nil
}

// IsMemory returns whether the underlying buffer is memory-backed.
func (s *SwapByteBuffer) IsMemory() bool {
	return s.internal.IsMemory()
}

// Size returns the size of the buffer.
func (s *SwapByteBuffer) Size() uint32 {
	return s.internal.Size()
}

// Data returns all data with bytes swapped.
// The data is always copied before swapping: some buffers hand out their own
// storage (memory-backed and already-loaded lazy buffers), and swapping it in
// place would corrupt the wrapped buffer.
func (s *SwapByteBuffer) Data() []byte {
	originalData := s.internal.Data()
	if originalData == nil {
		return nil
	}

	data := make([]byte, len(originalData))
	copy(data, originalData)

	// Swap bytes in place in the copy
	endian.SwapBytes(s.unitSize, data)

	return data
}

// GetByteRange reads a range of bytes and swaps them.
//
// Parameters:
//   - offset: Offset from the start of the buffer
//   - count: Number of bytes to read
//   - output: Destination buffer (must be at least 'count' bytes long)
//
// Returns an error if the operation fails.
func (s *SwapByteBuffer) GetByteRange(offset, count uint32, output []byte) error {
	if output == nil {
		return fmt.Errorf("output buffer cannot be nil")
	}

	if uint32(len(output)) < count { //nolint:gosec // buffer size check
		return fmt.Errorf("output buffer with %d bytes cannot fit %d bytes of data", len(output), count)
	}

	// Swapping is anchored at byte 0 of the buffer. An unaligned start would
	// swap across unit boundaries and corrupt values, so reject it.
	if s.unitSize > 1 && offset%uint32(s.unitSize) != 0 {
		return fmt.Errorf("offset %d is not a multiple of unit size %d", offset, s.unitSize)
	}
	// A partial trailing group cannot be swapped; returning it unswapped would
	// mix byte orders in one read, so reject the range instead.
	if s.unitSize > 1 && count%uint32(s.unitSize) != 0 {
		return fmt.Errorf("count %d is not a multiple of unit size %d", count, s.unitSize)
	}

	// Get the bytes from the internal buffer
	err := s.internal.GetByteRange(offset, count, output)
	if err != nil {
		return err
	}

	// Swap bytes in the output
	endian.SwapBytesN(s.unitSize, output, int(count))

	return nil
}

// WriteTo writes the buffer contents to the given writer with bytes swapped.
// This uses chunked reading to handle large buffers efficiently.
//
// Returns the number of bytes written and any error encountered.
func (s *SwapByteBuffer) WriteTo(w io.Writer) (int64, error) {
	if w == nil {
		return 0, fmt.Errorf("writer cannot be nil")
	}

	size := s.Size()
	if size == 0 {
		return 0, nil
	}

	// Use 1MB chunks for efficiency, sized down for small buffers. Chunks must
	// stay a multiple of unitSize so every chunk starts swap-aligned.
	const maxChunkSize = 1024 * 1024
	chunkSize := maxChunkSize - maxChunkSize%uint32(s.unitSize)
	bufSize := size
	if bufSize > chunkSize {
		bufSize = chunkSize
	}
	buffer := make([]byte, bufSize)
	var totalWritten int64

	offset := uint32(0)
	remaining := size

	for remaining > 0 {
		// Determine how much to read in this iteration
		toRead := remaining
		if toRead > chunkSize {
			toRead = chunkSize
		}
		if toRead == 0 {
			// Defensive: a zero-sized chunk would write nothing and leave
			// offset/remaining unchanged, so the loop would never terminate.
			return totalWritten, fmt.Errorf("swap chunk size is zero for unit size %d", s.unitSize)
		}

		// Read and swap the chunk
		err := s.GetByteRange(offset, toRead, buffer)
		if err != nil {
			return totalWritten, fmt.Errorf("failed to read chunk at offset %d: %w", offset, err)
		}

		// Write the chunk
		n, err := w.Write(buffer[:toRead])
		totalWritten += int64(n)
		if err != nil {
			return totalWritten, fmt.Errorf("failed to write chunk: %w", err)
		}
		if n != int(toRead) {
			return totalWritten, io.ErrShortWrite
		}

		offset += toRead
		remaining -= toRead
	}

	return totalWritten, nil
}

// Internal returns the underlying buffer.
func (s *SwapByteBuffer) Internal() ByteBuffer {
	return s.internal
}

// UnitSize returns the swap unit size.
func (s *SwapByteBuffer) UnitSize() int {
	return s.unitSize
}
