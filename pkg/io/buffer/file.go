// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package buffer

import (
	"context"
	"fmt"
	"io"
	"math"
	"os"
)

const (
	// maxWriteChunk caps the WriteTo staging buffer.
	maxWriteChunk = 1024 * 1024
	// minWriteChunk is the smallest staging buffer worth allocating for a large
	// buffer; smaller buffers simply stage their whole length.
	minWriteChunk = 32 * 1024
	// writeChunkAlignment rounds the staging buffer up to whole 4 KiB pages.
	writeChunkAlignment = 4 * 1024
)

// writeChunkSize sizes the WriteTo staging buffer from the buffer length, so a
// small buffer does not allocate a fixed 1 MiB chunk.
func writeChunkSize(size uint32) int {
	if size == 0 {
		return 0
	}
	chunk := size
	if chunk > maxWriteChunk {
		chunk = maxWriteChunk
	}
	chunk = (chunk + writeChunkAlignment - 1) &^ (writeChunkAlignment - 1)
	if chunk < minWriteChunk {
		chunk = minWriteChunk
	}
	if chunk > size {
		// Never stage more bytes than the buffer holds.
		return int(size)
	}
	return int(chunk)
}

// FileByteBuffer represents a buffer backed by a file on disk.
// It provides efficient access to a specific range within a file without loading
// the entire file into memory.
type FileByteBuffer struct {
	filePath string // Path to the file
	position int64  // Starting position within the file
	size     uint32 // Size of the data range
	ctx      context.Context
}

// NewFile creates a new file-backed buffer.
//
// Parameters:
//   - filePath: Path to the file on disk
//   - position: Starting position within the file (offset)
//   - size: Number of bytes to represent from the file
//
// Returns an error if the file doesn't exist or if the range is invalid.
func NewFile(filePath string, position, size uint32) (*FileByteBuffer, error) {
	return NewFileAtWithContext(context.Background(), filePath, int64(position), size)
}

// NewFileAt creates a new file-backed buffer with a 64-bit file position.
//
// This should be used for large DICOM files whose payload offsets may exceed
// 4 GiB. The represented value length is still uint32 because DICOM element
// value lengths are encoded as 32-bit fields.
func NewFileAt(filePath string, position int64, size uint32) (*FileByteBuffer, error) {
	return NewFileAtWithContext(context.Background(), filePath, position, size)
}

// NewFileAtWithContext creates a new file-backed buffer with an optional context.
func NewFileAtWithContext(ctx context.Context, filePath string, position int64, size uint32) (*FileByteBuffer, error) {
	if filePath == "" {
		return nil, fmt.Errorf("file path cannot be empty")
	}
	if position < 0 {
		return nil, fmt.Errorf("position %d cannot be negative", position)
	}

	// Verify file exists and check bounds
	info, err := os.Stat(filePath)
	if err != nil {
		return nil, fmt.Errorf("cannot access file: %w", err)
	}

	fileSize := info.Size()
	if position > fileSize {
		return nil, fmt.Errorf("position %d exceeds file size %d", position, fileSize)
	}

	if int64(size) > fileSize-position {
		return nil, fmt.Errorf("range [%d:%d) exceeds file size %d", position, position+int64(size), fileSize)
	}

	return &FileByteBuffer{
		filePath: filePath,
		position: position,
		size:     size,
		ctx:      ctx,
	}, nil
}

// IsMemory returns false since this buffer is file-backed, not memory-backed.
func (f *FileByteBuffer) IsMemory() bool {
	return false
}

// Size returns the size of the buffer in bytes.
func (f *FileByteBuffer) Size() uint32 {
	return f.size
}

// openFile opens the backing file, naming the path in every failure so callers
// can tell which file could not be read.
func (f *FileByteBuffer) openFile() (*os.File, error) {
	file, err := os.Open(f.filePath)
	if err != nil {
		return nil, fmt.Errorf("open file %s: %w", f.filePath, err)
	}
	return file, nil
}

// readAll reads the complete represented range. Data and LoadError share this
// path so they observe exactly the same failures.
func (f *FileByteBuffer) readAll() ([]byte, error) {
	if f.ctx != nil {
		if err := f.ctx.Err(); err != nil {
			return nil, err
		}
	}
	if f.size == 0 {
		return nil, nil
	}

	file, err := f.openFile()
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()

	data := make([]byte, f.size)
	n, err := file.ReadAt(data, f.position)
	if err != nil && err != io.EOF {
		return nil, fmt.Errorf("read file %s at offset %d: %w", f.filePath, f.position, err)
	}
	if n != len(data) {
		// The file was deleted, truncated, or moved after the buffer was
		// created; a short read is not an empty value.
		return nil, fmt.Errorf("read file %s: read %d of %d bytes at offset %d: %w",
			f.filePath, n, len(data), f.position, io.ErrUnexpectedEOF)
	}

	return data, nil
}

// Data reads and returns all data from the file range.
// For large files, consider using GetByteRange or WriteTo to avoid loading
// everything into memory at once. Data cannot report a read failure and returns
// nil instead; callers that must distinguish an empty buffer from an
// unreadable file use LoadError.
func (f *FileByteBuffer) Data() []byte {
	data, _ := f.readAll()
	return data
}

// LoadError reports whether the represented range is still readable, naming the
// backing file in any failure.
//
// Data cannot report a read failure and returns nil instead, so callers that must
// not lose data silently (serializers, writers) probe this method, as they
// already do for LazyByteBuffer. It deliberately stats the file instead of
// reading the range: the caller goes on to read the bytes anyway, and reading
// them here copied every file-backed value twice.
func (f *FileByteBuffer) LoadError() error {
	if f.ctx != nil {
		if err := f.ctx.Err(); err != nil {
			return err
		}
	}
	if f.size == 0 || f.filePath == "" {
		return nil
	}

	file, err := f.openFile()
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()

	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("stat file %s: %w", f.filePath, err)
	}
	// A deleted or moved file fails above; a truncated file fails here.
	required := f.position + int64(f.size)
	if info.Size() < required {
		return fmt.Errorf("read file %s: file is %d bytes but the buffer needs %d bytes at offset %d: %w",
			f.filePath, info.Size(), f.size, f.position, io.ErrUnexpectedEOF)
	}
	return nil
}

// GetByteRange reads a sub-range of bytes from the file into the output buffer.
//
// Parameters:
//   - offset: Offset relative to the buffer's start position
//   - count: Number of bytes to read
//   - output: Destination buffer (must be at least 'count' bytes long)
//
// Returns an error if the range is invalid or if reading fails.
func (f *FileByteBuffer) GetByteRange(offset, count uint32, output []byte) error {
	if f.ctx != nil {
		if err := f.ctx.Err(); err != nil {
			return err
		}
	}
	if output == nil {
		return fmt.Errorf("output buffer cannot be nil")
	}

	if uint32(len(output)) < count { //nolint:gosec // buffer size check
		return fmt.Errorf("output buffer with %d bytes cannot fit %d bytes of data", len(output), count)
	}

	if offset > f.size || count > f.size-offset {
		return fmt.Errorf("range [%d:%d) exceeds buffer size %d", offset, offset+count, f.size)
	}

	if count == 0 {
		return nil
	}

	file, err := f.openFile()
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()

	// Read from the absolute position: buffer position + offset
	absolute := f.position + int64(offset)
	n, err := file.ReadAt(output[:int(count)], absolute)
	if err != nil && err != io.EOF {
		return fmt.Errorf("read file %s at offset %d: %w", f.filePath, absolute, err)
	}
	if n != int(count) {
		return fmt.Errorf("read file %s: read %d of %d bytes at offset %d: %w",
			f.filePath, n, count, absolute, io.ErrUnexpectedEOF)
	}

	return nil
}

// WriteTo writes the buffer contents to the given writer.
// This uses chunked reading to avoid loading the entire buffer into memory,
// making it efficient for large files.
//
// Returns the number of bytes written and any error encountered.
func (f *FileByteBuffer) WriteTo(w io.Writer) (int64, error) {
	if f.ctx != nil {
		if err := f.ctx.Err(); err != nil {
			return 0, err
		}
	}
	if w == nil {
		return 0, fmt.Errorf("writer cannot be nil")
	}

	if f.size == 0 {
		return 0, nil
	}

	file, err := f.openFile()
	if err != nil {
		return 0, err
	}
	defer func() { _ = file.Close() }()

	// Seek to the starting position
	_, err = file.Seek(f.position, io.SeekStart)
	if err != nil {
		return 0, fmt.Errorf("seek file %s to position %d: %w", f.filePath, f.position, err)
	}

	// Use a limited reader to read only 'size' bytes
	limitedReader := io.LimitReader(file, int64(f.size))

	// Copy data in chunks sized from the buffer: one aligned read for buffers up
	// to 1 MiB, page-aligned 1 MiB chunks above that.
	buffer := make([]byte, writeChunkSize(f.size))
	var totalWritten int64

	for {
		n, err := limitedReader.Read(buffer)
		if n > 0 {
			written, writeErr := w.Write(buffer[:n])
			totalWritten += int64(written)
			if writeErr != nil {
				return totalWritten, fmt.Errorf("write failed: %w", writeErr)
			}
		}

		if err == io.EOF {
			break
		}
		if err != nil {
			return totalWritten, fmt.Errorf("read file %s: %w", f.filePath, err)
		}
	}

	if totalWritten != int64(f.size) {
		// The file shrank after the buffer was created, or the writer accepted
		// fewer bytes than the buffer holds; a short copy is not success.
		return totalWritten, fmt.Errorf("write file %s: wrote %d of %d bytes: %w",
			f.filePath, totalWritten, f.size, io.ErrUnexpectedEOF)
	}

	return totalWritten, nil
}

// FilePath returns the path to the underlying file.
func (f *FileByteBuffer) FilePath() string {
	return f.filePath
}

// Position returns the starting position within the file.
// Panics if the position exceeds math.MaxUint32; use Position64() for large files.
func (f *FileByteBuffer) Position() uint32 {
	if f.position > math.MaxUint32 {
		panic(fmt.Sprintf("FileByteBuffer.Position(): position %d overflows uint32; use Position64()", f.position))
	}
	return uint32(f.position) //nolint:gosec // guarded by panic above
}

// Position64 returns the starting position within the file without truncation.
func (f *FileByteBuffer) Position64() int64 {
	return f.position
}
