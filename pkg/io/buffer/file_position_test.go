// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

// Package buffer internal tests for FileByteBuffer position overflow behaviour.
package buffer

import (
	"fmt"
	"math"
	"strings"
	"testing"
)

func TestFileByteBufferPositionOverflowPanics(t *testing.T) {
	buf := &FileByteBuffer{position: math.MaxUint32 + 1}
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("Position() should panic on overflow")
		}
		msg := fmt.Sprintf("%v", r)
		if !strings.Contains(msg, "overflows uint32") {
			t.Errorf("panic message %q does not contain \"overflows uint32\"", msg)
		}
	}()
	buf.Position()
}

// TestWriteChunkSize pins the WriteTo staging buffer rules: aligned chunks,
// capped at 1 MiB and never larger than the buffer itself.
func TestWriteChunkSize(t *testing.T) {
	tests := []struct {
		name string
		size uint32
		want int
	}{
		{"empty", 0, 0},
		{"one byte", 1, 1},
		{"unaligned small", 10 * 1024, 10 * 1024},
		{"exactly minimum", 32 * 1024, 32 * 1024},
		{"aligned 100 KiB", 100 * 1024, 100 * 1024},
		{"unaligned 100 KiB", 100*1024 + 1, 100*1024 + 1},
		{"just above 1 MiB", 1024*1024 + 1, 1024 * 1024},
		{"large", 8 * 1024 * 1024, 1024 * 1024},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := writeChunkSize(tt.size); got != tt.want {
				t.Fatalf("writeChunkSize(%d) = %d, want %d", tt.size, got, tt.want)
			}
		})
	}
}
