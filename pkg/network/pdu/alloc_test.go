// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package pdu

import (
	"bytes"
	"runtime"
	"testing"
)

// TestReadPDUDataAllocatesNearPayloadSize pins the single-copy growth strategy:
// before the fix a large payload was read into a scratch chunk and appended,
// which copied it twice and allocated about 5x the payload because Go grows
// slices by ~1.25x. Reading straight into a destination that at most doubles
// keeps total allocation below 2x.
func TestReadPDUDataAllocatesNearPayloadSize(t *testing.T) {
	const size = 8 << 20
	payload := bytes.Repeat([]byte{0xA5}, size)

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	got, err := ReadPDUData(bytes.NewReader(payload), uint32(size))
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatalf("ReadPDUData() error = %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("ReadPDUData() returned %d bytes, want %d identical bytes", len(got), size)
	}

	allocated := after.TotalAlloc - before.TotalAlloc
	if allocated > 2*size {
		t.Fatalf("ReadPDUData() allocated %d bytes for a %d-byte payload (%.2fx), want < 2x",
			allocated, size, float64(allocated)/float64(size))
	}
}
