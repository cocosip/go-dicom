// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package pixeldata

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/pixel"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
)

func vrCompatNativeDataset(t *testing.T, syntax *transfer.Syntax, columns, bits uint16, frames int, pixelElement element.Element) *dataset.Dataset {
	t.Helper()
	ds := dataset.NewWithTransferSyntax(syntax)
	elements := []element.Element{
		element.NewUnsignedShort(tag.Rows, []uint16{1}),
		element.NewUnsignedShort(tag.Columns, []uint16{columns}),
		element.NewUnsignedShort(tag.BitsAllocated, []uint16{bits}),
		element.NewUnsignedShort(tag.BitsStored, []uint16{bits}),
		element.NewUnsignedShort(tag.HighBit, []uint16{bits - 1}),
		element.NewUnsignedShort(tag.SamplesPerPixel, []uint16{1}),
		element.NewUnsignedShort(tag.PixelRepresentation, []uint16{0}),
		element.NewString(tag.PhotometricInterpretation, vr.CS, []string{pixel.Monochrome2.Value}),
		element.NewIntegerStringFromInt(tag.NumberOfFrames, []int{frames}),
		pixelElement,
	}
	for _, elem := range elements {
		if err := ds.Add(elem); err != nil {
			t.Fatalf("add %s: %v", elem.Tag(), err)
		}
	}
	return ds
}

func TestFromDatasetBigEndianWideOBIsMislabeledOW(t *testing.T) {
	ds := vrCompatNativeDataset(t, transfer.ExplicitVRBigEndian, 1, 16, 1,
		element.NewOtherByte(tag.PixelData, []byte{0x12, 0x34}))

	if _, err := FromDatasetWithOptions(ds, WithPixelDataVRMode(PixelDataStandard)); err == nil || !strings.Contains(err.Error(), "native Pixel Data uses OB") {
		t.Fatalf("strict FromDataset error = %v, want native OB rejection", err)
	}
	pd, err := FromDataset(ds)
	if err != nil {
		t.Fatalf("FromDataset() error = %v", err)
	}
	if pd.Info.VRCode != "OW" {
		t.Fatalf("Info.VRCode = %q, want effective OW for mislabeled native OB", pd.Info.VRCode)
	}
	if elem, ok := ds.Get(tag.PixelData); !ok {
		t.Fatal("dataset lost Pixel Data")
	} else if _, ok := elem.(*element.OtherByte); !ok {
		t.Fatalf("dataset Pixel Data = %T, want preserved OB", elem)
	}
	if got, err := pd.Sample(0, 0, 0, 0); err != nil || got != 0x1234 {
		t.Fatalf("Sample() = %#x, %v; want 0x1234", got, err)
	}
	elem, err := pd.ToElement()
	if err != nil {
		t.Fatalf("ToElement() error = %v", err)
	}
	word, ok := elem.(*element.OtherWord)
	if !ok {
		t.Fatalf("ToElement() = %T, want *element.OtherWord", elem)
	}
	if !bytes.Equal(word.GetData(), []byte{0x12, 0x34}) {
		t.Fatalf("ToElement() bytes = %x, want 1234", word.GetData())
	}
	if order, known := element.NumericByteOrder(elem); !known || order != binary.BigEndian {
		t.Fatalf("ToElement() byte order = %v, %v; want big endian", order, known)
	}
}

func TestFrameFromDatasetBigEndianEightBitOWOddFrames(t *testing.T) {
	// Logical frames 0x11,0x22,0x33 plus pad form big-endian OW words
	// [0x22 0x11] [0x00 0x33].
	owData := []byte{0x22, 0x11, 0x00, 0x33}
	owBuf := &countingByteBuffer{data: owData}
	ds := vrCompatNativeDataset(t, transfer.ExplicitVRBigEndian, 1, 8, 3,
		element.NewOtherWordFromBuffer(tag.PixelData, owBuf))
	want := []byte{0x11, 0x22, 0x33}
	for frame, value := range want {
		before := owBuf.rangeLen
		pd, err := FrameFromDataset(ds, frame)
		if err != nil {
			t.Fatalf("FrameFromDataset(%d) error = %v", frame, err)
		}
		if got := pd.AllFrames(); !bytes.Equal(got, []byte{value}) {
			t.Fatalf("frame %d = %x, want %x", frame, got, []byte{value})
		}
		if pd.Info.VRCode != "OW" || pd.Info.TransferSyntaxUID != transfer.ExplicitVRBigEndian.UID().UID() || pd.FrameCount() != 1 {
			t.Fatalf("frame %d metadata = %+v, want OW big endian single frame", frame, pd.Info)
		}
		if owBuf.fullRead != 0 || owBuf.rangeLen-before != 2 {
			t.Fatalf("frame %d read full=%d range=%d, want 0 and 2", frame, owBuf.fullRead, owBuf.rangeLen-before)
		}
	}

	// Equivalent big-endian OB bytes are an unordered stream and need no swap.
	obDS := vrCompatNativeDataset(t, transfer.ExplicitVRBigEndian, 1, 8, 3,
		element.NewOtherByte(tag.PixelData, []byte{0x11, 0x22, 0x33, 0x00}))
	for frame, value := range want {
		pd, err := FrameFromDataset(obDS, frame)
		if err != nil {
			t.Fatalf("OB FrameFromDataset(%d) error = %v", frame, err)
		}
		if got := pd.AllFrames(); !bytes.Equal(got, []byte{value}) {
			t.Fatalf("OB frame %d = %x, want %x", frame, got, []byte{value})
		}
	}

	all, err := FromDataset(ds)
	if err != nil {
		t.Fatalf("FromDataset() error = %v", err)
	}
	if got := all.AllFrames(); !bytes.Equal(got, want) {
		t.Fatalf("all frames = %x, want %x", got, want)
	}
	elem, err := all.ToElement()
	if err != nil {
		t.Fatalf("ToElement() error = %v", err)
	}
	word, ok := elem.(*element.OtherWord)
	if !ok || !bytes.Equal(word.GetData(), owData) {
		t.Fatalf("ToElement() = %T, want padded and word-swapped OW %x", elem, owData)
	}
	if order, known := element.NumericByteOrder(elem); !known || order != binary.BigEndian {
		t.Fatalf("ToElement() byte order = %v, %v; want big endian", order, known)
	}
}

func TestFrameFromDatasetBigEndianOneBitOWSharedWords(t *testing.T) {
	// Three 4-sample frames packed LSB first: 0xE5 (frames 0 and 1), 0x03
	// (frame 2). Big-endian OW stores the shared word as [0x03 0xE5].
	buf := &countingByteBuffer{data: []byte{0x03, 0xE5}}
	ds := vrCompatNativeDataset(t, transfer.ExplicitVRBigEndian, 4, 1, 3,
		element.NewOtherWordFromBuffer(tag.PixelData, buf))
	for frame, want := range []byte{0x05, 0x0E, 0x03} {
		pd, err := FrameFromDataset(ds, frame)
		if err != nil {
			t.Fatalf("FrameFromDataset(%d) error = %v", frame, err)
		}
		got := pd.AllFrames()
		if len(got) != 1 || got[0]&0x0F != want {
			t.Fatalf("frame %d = %x, want low nibble %04b", frame, got, want)
		}
	}
	if buf.fullRead != 0 {
		t.Fatalf("FrameFromDataset() read whole buffer %d time(s), want 0", buf.fullRead)
	}
}

func TestNativeImplicitEightBitUsesOWAndPixelDataByteOrder(t *testing.T) {
	for _, syntax := range []*transfer.Syntax{
		transfer.ImplicitVRLittleEndian,
		transfer.ImplicitVRBigEndian,
		transfer.GEPrivateImplicitVRBigEndian,
	} {
		t.Run(syntax.UID().UID(), func(t *testing.T) {
			info := grayscaleSampleInfo(8, 8, 7, pixel.UnsignedPixels)
			info.Width, info.Height = 4, 1
			info.TransferSyntaxUID = syntax.UID().UID()
			logical := []byte{0x01, 0x02, 0x03, 0x04}
			raw := append([]byte(nil), logical...)
			if syntax.PixelDataByteOrder() == binary.BigEndian {
				raw = []byte{0x02, 0x01, 0x04, 0x03}
			}
			pd, err := NewFromBytes(&info, raw)
			if err != nil {
				t.Fatalf("NewFromBytes() error = %v", err)
			}
			if pd.Info.VRCode != "OW" {
				t.Fatalf("Info.VRCode = %q, want OW for implicit syntax", pd.Info.VRCode)
			}
			if got := pd.AllFrames(); !bytes.Equal(got, logical) {
				t.Fatalf("frames = %x, want %x", got, logical)
			}
			elem, err := pd.ToElement()
			if err != nil {
				t.Fatalf("ToElement() error = %v", err)
			}
			word, ok := elem.(*element.OtherWord)
			if !ok || !bytes.Equal(word.GetData(), raw) {
				t.Fatalf("ToElement() = %T, want OW %x", elem, raw)
			}
			if order, known := element.NumericByteOrder(elem); !known || order != syntax.PixelDataByteOrder() {
				t.Fatalf("ToElement() byte order = %v, %v; want %v", order, known, syntax.PixelDataByteOrder())
			}
		})
	}
}
