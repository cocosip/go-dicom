// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package parser

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/tag"
)

// writeLargePixelDataFile writes a minimal Explicit VR Little Endian DICOM file
// whose Pixel Data element declares the given length. The value is never written:
// the file is grown with Truncate, so the payload stays sparse on disk and this
// test costs no real storage.
func writeLargePixelDataFile(t *testing.T, dir string, length uint32) string {
	t.Helper()

	el := func(buf []byte, group, elem uint16, vr string, value []byte) []byte {
		buf = binary.LittleEndian.AppendUint16(buf, group)
		buf = binary.LittleEndian.AppendUint16(buf, elem)
		buf = append(buf, vr...)
		switch vr {
		case "OB", "OW", "SQ", "UN", "UT":
			buf = append(buf, 0, 0)
			buf = binary.LittleEndian.AppendUint32(buf, uint32(len(value)))
		default:
			buf = binary.LittleEndian.AppendUint16(buf, uint16(len(value)))
		}
		return append(buf, value...)
	}
	us := func(v uint16) []byte { return binary.LittleEndian.AppendUint16(nil, v) }

	meta := el(nil, 0x0002, 0x0010, "UI", []byte("1.2.840.10008.1.2.1\x00"))
	buf := make([]byte, 128)
	buf = append(buf, "DICM"...)
	buf = el(buf, 0x0002, 0x0000, "UL", binary.LittleEndian.AppendUint32(nil, uint32(len(meta))))
	buf = append(buf, meta...)
	buf = el(buf, 0x0028, 0x0010, "US", us(1024))
	buf = el(buf, 0x0028, 0x0011, "US", us(1024))
	buf = el(buf, 0x0028, 0x0100, "US", us(16))
	buf = binary.LittleEndian.AppendUint16(buf, 0x7FE0)
	buf = binary.LittleEndian.AppendUint16(buf, 0x0010)
	buf = append(buf, "OW"...)
	buf = append(buf, 0, 0)
	buf = binary.LittleEndian.AppendUint32(buf, length)

	path := filepath.Join(dir, "large-pixeldata.dcm")
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if _, err := f.Write(buf); err != nil {
		_ = f.Close()
		t.Fatalf("Write() error = %v", err)
	}
	if err := f.Truncate(int64(len(buf)) + int64(length)); err != nil {
		_ = f.Close()
		t.Skipf("cannot create a sparse %.1f GiB file: %v", float64(length)/(1<<30), err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	return path
}

// TestParseElementLargerThanTwoGiB covers PS3.5 7.1.1: an element value length is
// a 32-bit field, so a Pixel Data element can legitimately exceed 2 GiB. Parsing
// must not reject such a file when the value stays file-backed, and eager reads
// must still refuse to allocate it.
func TestParseElementLargerThanTwoGiB(t *testing.T) {
	if testing.Short() {
		t.Skip("2.5 GiB sparse file")
	}
	const length = 2_684_354_560 // 2.5 GiB, above the 2 GiB in-memory ceiling
	path := writeLargePixelDataFile(t, t.TempDir(), length)

	t.Run("lazy default", func(t *testing.T) {
		res, err := ParseFile(path)
		if err != nil {
			t.Fatalf("ParseFile() error = %v", err)
		}
		elem, ok := res.Dataset.Get(tag.PixelData)
		if !ok {
			t.Fatal("ParseFile() returned no Pixel Data element")
		}
		if elem.Length() != length {
			t.Errorf("Pixel Data length = %d, want %d", elem.Length(), length)
		}
		buf := elem.Buffer()
		if buf.IsMemory() {
			t.Fatal("Pixel Data was materialised in memory, want a file-backed buffer")
		}
		// A 64-bit file offset must reach the tail of a >2 GiB value.
		tail := make([]byte, 4096)
		if err := buf.GetByteRange(length-4096, uint32(len(tail)), tail); err != nil {
			t.Fatalf("GetByteRange() at the tail error = %v", err)
		}
	})

	t.Run("skip large tags", func(t *testing.T) {
		res, err := ParseFile(path, WithReadOption(SkipLargeTags))
		if err != nil {
			t.Fatalf("ParseFile(SkipLargeTags) error = %v", err)
		}
		elem, ok := res.Dataset.Get(tag.PixelData)
		if !ok {
			t.Fatal("ParseFile(SkipLargeTags) returned no Pixel Data element")
		}
		if elem.Length() != 0 {
			t.Errorf("skipped Pixel Data length = %d, want 0", elem.Length())
		}
	})

	t.Run("eager is refused", func(t *testing.T) {
		_, err := ParseFile(path, WithReadOption(ReadAll), WithMaxElementSize(0))
		if err == nil {
			t.Fatal("ParseFile(ReadAll) allocated a >2 GiB element, want an error")
		}
		if !strings.Contains(err.Error(), "hard limit") {
			t.Errorf("ParseFile(ReadAll) error = %v, want the hard-limit error", err)
		}
	})
}

// TestParseElementAboveDefaultMaxSizeLazily verifies that the default 500 MB
// WithMaxElementSize guard no longer rejects a large Pixel Data that is only
// referenced: the guard bounds allocations, and lazy parsing allocates nothing.
func TestParseElementAboveDefaultMaxSizeLazily(t *testing.T) {
	const length = 600 << 20 // 600 MiB, above the 500 MB default cap
	path := writeLargePixelDataFile(t, t.TempDir(), length)

	res, err := ParseFile(path)
	if err != nil {
		t.Fatalf("ParseFile() error = %v", err)
	}
	elem, ok := res.Dataset.Get(tag.PixelData)
	if !ok {
		t.Fatalf("ParseFile() returned no Pixel Data element: %v", err)
	}
	if elem.Buffer().IsMemory() {
		t.Fatal("600 MiB Pixel Data was materialised in memory")
	}
}
