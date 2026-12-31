// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package writer

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
)

func TestWriteContextFlushesLargeCallerBuffer(t *testing.T) {
	ds := dataset.New()
	if err := ds.Add(element.NewString(tag.PatientID, vr.LO, []string{"12345"})); err != nil {
		t.Fatalf("Add() error = %v", err)
	}
	var want bytes.Buffer
	if err := Write(&want, ds, WithoutPreamble()); err != nil {
		t.Fatalf("reference Write() error = %v", err)
	}

	var underlying bytes.Buffer
	caller := bufio.NewWriterSize(&underlying, 16*1024)
	if _, err := caller.WriteString("PREFIX"); err != nil {
		t.Fatalf("caller prefix Write() error = %v", err)
	}
	if err := WriteContext(context.Background(), caller, ds, WithoutPreamble()); err != nil {
		t.Fatalf("WriteContext() error = %v", err)
	}
	if got := underlying.Bytes(); !bytes.Equal(got, append([]byte("PREFIX"), want.Bytes()...)) {
		t.Fatalf("caller buffer was not flushed once with prefix and dataset: got %d bytes, want %d", len(got), len("PREFIX")+want.Len())
	}
	if caller.Buffered() != 0 {
		t.Fatalf("caller buffer retained %d bytes after WriteContext()", caller.Buffered())
	}
}

func TestWriteBufferPoolClearsStaleBytes(t *testing.T) {
	first, pooled := acquireWriteBuffer(io.Discard)
	if !pooled {
		t.Fatal("expected a pooled writer for io.Discard")
	}
	marker := bytes.Repeat([]byte{0xA5}, writeBufferSize)
	if n, err := first.Write(marker); err != nil || n != len(marker) {
		t.Fatalf("write marker: n=%d err=%v", n, err)
	}
	releaseWriteBuffer(first)

	second, pooled := acquireWriteBuffer(io.Discard)
	if !pooled {
		t.Fatal("expected a pooled writer for io.Discard")
	}
	defer releaseWriteBuffer(second)
	available := second.AvailableBuffer()
	for i, b := range available[:cap(available)] {
		if b != 0 {
			t.Fatalf("pooled buffer retained stale byte 0x%02X at offset %d", b, i)
		}
	}
}
