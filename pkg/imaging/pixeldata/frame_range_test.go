// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package pixeldata

import (
	"bytes"
	"fmt"
	"io"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/pixel"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/io/buffer"
)

// countingByteBuffer is a non-memory Pixel Data buffer that records whether the
// whole element or only a range was read.
type countingByteBuffer struct {
	data     []byte
	fullRead int
	rangeLen int
}

func (c *countingByteBuffer) IsMemory() bool { return false }
func (c *countingByteBuffer) Size() uint32   { return uint32(len(c.data)) }
func (c *countingByteBuffer) Data() []byte   { c.fullRead++; return c.data }

func (c *countingByteBuffer) GetByteRange(offset, count uint32, output []byte) error {
	if offset > uint32(len(c.data)) || count > uint32(len(c.data))-offset {
		return fmt.Errorf("range [%d:%d) exceeds buffer size %d", offset, offset+count, len(c.data))
	}
	copy(output[:count], c.data[offset:offset+count])
	c.rangeLen += int(count)
	return nil
}

func (c *countingByteBuffer) WriteTo(w io.Writer) (int64, error) {
	c.fullRead++
	n, err := w.Write(c.data)
	return int64(n), err
}

// TestFrameFromDatasetReadsOnlyFrameRange verifies that picking one frame out of
// a file-backed native Pixel Data copies that frame instead of loading the whole
// element, which is what turns a multi-gigabyte series into a per-frame reread.
func TestFrameFromDatasetReadsOnlyFrameRange(t *testing.T) {
	buf := &countingByteBuffer{data: []byte{1, 2, 3, 4, 5, 6}}
	ds, err := dataset.NewWithElements([]element.Element{
		element.NewUnsignedShort(tag.Rows, []uint16{1}),
		element.NewUnsignedShort(tag.Columns, []uint16{2}),
		element.NewUnsignedShort(tag.BitsAllocated, []uint16{8}),
		element.NewUnsignedShort(tag.BitsStored, []uint16{8}),
		element.NewUnsignedShort(tag.HighBit, []uint16{7}),
		element.NewUnsignedShort(tag.SamplesPerPixel, []uint16{1}),
		element.NewUnsignedShort(tag.PixelRepresentation, []uint16{0}),
		element.NewString(tag.PhotometricInterpretation, vr.CS, []string{pixel.Monochrome2.Value}),
		element.NewIntegerStringFromInt(tag.NumberOfFrames, []int{3}),
		element.NewOtherByteFromBuffer(tag.PixelData, buf),
	})
	if err != nil {
		t.Fatalf("NewWithElements() error = %v", err)
	}

	pd, err := FrameFromDataset(ds, 1)
	if err != nil {
		t.Fatalf("FrameFromDataset() error = %v", err)
	}
	if buf.fullRead != 0 {
		t.Errorf("FrameFromDataset() read the whole Pixel Data %d time(s), want 0", buf.fullRead)
	}
	if buf.rangeLen != 2 {
		t.Errorf("FrameFromDataset() read %d bytes by range, want 2", buf.rangeLen)
	}
	if got := pd.AllFrames(); !bytes.Equal(got, []byte{3, 4}) {
		t.Errorf("FrameFromDataset() frame bytes = %v, want [3 4]", got)
	}
}

// TestFromDatasetAllFramesReadsWholeElement keeps the whole-series request on the
// full read, which is what it asks for.
func TestFromDatasetAllFramesReadsWholeElement(t *testing.T) {
	buf := &countingByteBuffer{data: []byte{1, 2, 3, 4, 5, 6}}
	ds, err := dataset.NewWithElements([]element.Element{
		element.NewUnsignedShort(tag.Rows, []uint16{1}),
		element.NewUnsignedShort(tag.Columns, []uint16{2}),
		element.NewUnsignedShort(tag.BitsAllocated, []uint16{8}),
		element.NewUnsignedShort(tag.BitsStored, []uint16{8}),
		element.NewUnsignedShort(tag.HighBit, []uint16{7}),
		element.NewUnsignedShort(tag.SamplesPerPixel, []uint16{1}),
		element.NewUnsignedShort(tag.PixelRepresentation, []uint16{0}),
		element.NewString(tag.PhotometricInterpretation, vr.CS, []string{pixel.Monochrome2.Value}),
		element.NewIntegerStringFromInt(tag.NumberOfFrames, []int{3}),
		element.NewOtherByteFromBuffer(tag.PixelData, buf),
	})
	if err != nil {
		t.Fatalf("NewWithElements() error = %v", err)
	}
	pd, err := FromDataset(ds)
	if err != nil {
		t.Fatalf("FromDataset() error = %v", err)
	}
	if buf.fullRead != 1 {
		t.Errorf("FromDataset() read the whole Pixel Data %d time(s), want 1", buf.fullRead)
	}
	if pd.FrameCount() != 3 {
		t.Errorf("FromDataset() frame count = %d, want 3", pd.FrameCount())
	}
}

// TestFrameFromDatasetUnpacksOneBitFrame verifies a 1-bit frame is unpacked out
// of the shared bit stream from only the bytes that cover its bits.
func TestFrameFromDatasetUnpacksOneBitFrame(t *testing.T) {
	// Three 4-sample frames packed LSB first: frame 0 = 0b0101, frame 1 =
	// 0b1110, frame 2 = 0b0011.
	const packed = 0xE5 // frame 0 in bits 0-3, frame 1 in bits 4-7
	const second = 0x03 // frame 2 in bits 0-3

	for _, tt := range []struct {
		name string
		buf  buffer.ByteBuffer
	}{
		{name: "memory", buf: buffer.NewMemory([]byte{packed, second})},
		{name: "range", buf: &countingByteBuffer{data: []byte{packed, second}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ds, err := dataset.NewWithElements([]element.Element{
				element.NewUnsignedShort(tag.Rows, []uint16{1}),
				element.NewUnsignedShort(tag.Columns, []uint16{4}),
				element.NewUnsignedShort(tag.BitsAllocated, []uint16{1}),
				element.NewUnsignedShort(tag.BitsStored, []uint16{1}),
				element.NewUnsignedShort(tag.HighBit, []uint16{0}),
				element.NewUnsignedShort(tag.SamplesPerPixel, []uint16{1}),
				element.NewUnsignedShort(tag.PixelRepresentation, []uint16{0}),
				element.NewString(tag.PhotometricInterpretation, vr.CS, []string{pixel.Monochrome2.Value}),
				element.NewIntegerStringFromInt(tag.NumberOfFrames, []int{3}),
				element.NewOtherByteFromBuffer(tag.PixelData, tt.buf),
			})
			if err != nil {
				t.Fatalf("NewWithElements() error = %v", err)
			}
			for frame, want := range []byte{0x05, 0x0E, 0x03} {
				pd, err := FrameFromDataset(ds, frame)
				if err != nil {
					t.Fatalf("FrameFromDataset(%d) error = %v", frame, err)
				}
				if got := pd.AllFrames(); len(got) != 1 || got[0]&0x0F != want {
					t.Errorf("frame %d = %08b, want low nibble %04b", frame, got, want)
				}
			}
		})
	}
}
