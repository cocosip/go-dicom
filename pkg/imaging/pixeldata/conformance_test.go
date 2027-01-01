// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package pixeldata

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/pixel"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
)

// TestConvertMonochrome1ToMonochrome2InvertsEveryPackedBit verifies IMG-05:
// 1-bit samples are bit-packed, so MONOCHROME1 -> MONOCHROME2 complements every
// sample bit (0xAA -> 0x55), not only bit 0.
func TestConvertMonochrome1ToMonochrome2InvertsEveryPackedBit(t *testing.T) {
	info := &Info{
		Width: 8, Height: 1, NumberOfFrames: 1,
		BitsAllocated: 1, BitsStored: 1, HighBit: 0,
		SamplesPerPixel:           1,
		PhotometricInterpretation: pixel.Monochrome1,
		VRCode:                    "OB",
		TransferSyntaxUID:         transfer.ExplicitVRLittleEndian.UID().UID(),
	}
	pd, err := New(info)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	if err := pd.AddFrame(context.Background(), []byte{0xAA}); err != nil {
		t.Fatalf("AddFrame() error = %v", err)
	}
	if err := pd.ConvertMonochrome1ToMonochrome2(); err != nil {
		t.Fatalf("ConvertMonochrome1ToMonochrome2() error = %v", err)
	}
	frame, err := pd.Frame(context.Background(), 0)
	if err != nil {
		t.Fatalf("Frame() error = %v", err)
	}
	if !bytes.Equal(frame, []byte{0x55}) {
		t.Fatalf("converted frame = %#x, want 0x55", frame)
	}
}

// TestConvertMonochrome1ToMonochrome2MasksPackedPadding verifies that unused
// high bits of the final byte are cleared after complementing.
func TestConvertMonochrome1ToMonochrome2MasksPackedPadding(t *testing.T) {
	info := &Info{
		Width: 5, Height: 1, NumberOfFrames: 1,
		BitsAllocated: 1, BitsStored: 1, HighBit: 0,
		SamplesPerPixel:           1,
		PhotometricInterpretation: pixel.Monochrome1,
		VRCode:                    "OB",
		TransferSyntaxUID:         transfer.ExplicitVRLittleEndian.UID().UID(),
	}
	pd, err := New(info)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	if err := pd.AddFrame(context.Background(), []byte{0xAA}); err != nil {
		t.Fatalf("AddFrame() error = %v", err)
	}
	if err := pd.ConvertMonochrome1ToMonochrome2(); err != nil {
		t.Fatalf("ConvertMonochrome1ToMonochrome2() error = %v", err)
	}
	frame, err := pd.Frame(context.Background(), 0)
	if err != nil {
		t.Fatalf("Frame() error = %v", err)
	}
	if !bytes.Equal(frame, []byte{0x15}) {
		t.Fatalf("converted frame = %#x, want 0x15 (5 complemented samples, padding cleared)", frame)
	}
}

// TestConvertYBRToRGBRejectsSixteenBitInput verifies IMG-07: the 8-bit YBR
// kernels must not silently reinterpret 16-bit samples.
func TestConvertYBRToRGBRejectsSixteenBitInput(t *testing.T) {
	info := &Info{
		Width: 1, Height: 1, NumberOfFrames: 1,
		BitsAllocated: 16, BitsStored: 16, HighBit: 15,
		SamplesPerPixel:           3,
		PhotometricInterpretation: pixel.YbrFull,
		VRCode:                    "OW",
		TransferSyntaxUID:         transfer.ExplicitVRLittleEndian.UID().UID(),
	}
	pd, err := New(info)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	if err := pd.AddFrame(context.Background(), []byte{0, 0, 0, 0, 0, 0}); err != nil {
		t.Fatalf("AddFrame() error = %v", err)
	}
	err = pd.ConvertYBRToRGB()
	if err == nil || !strings.Contains(err.Error(), "BitsAllocated=8") {
		t.Fatalf("ConvertYBRToRGB() error = %v, want a BitsAllocated=8 rejection", err)
	}
}

// TestConvertPaletteToRGBRejectsEncapsulatedInput verifies IMG-08: a palette
// conversion must not run over compressed frames.
func TestConvertPaletteToRGBRejectsEncapsulatedInput(t *testing.T) {
	pd := &Data{Info: &Info{
		Width: 1, Height: 1, NumberOfFrames: 1,
		BitsAllocated: 8, BitsStored: 8, HighBit: 7,
		SamplesPerPixel:           1,
		PhotometricInterpretation: pixel.PaletteColor,
		VRCode:                    "OB",
		Encapsulated:              true,
		TransferSyntaxUID:         transfer.JPEG2000Lossless.UID().UID(),
	}}
	err := ConvertPaletteToRGB(nil, pd)
	if err == nil || !strings.Contains(err.Error(), "encapsulated") {
		t.Fatalf("ConvertPaletteToRGB() error = %v, want an encapsulated-data rejection", err)
	}
}

// TestNewRejectsPlanarYBR422 verifies PS3.3 C.7.6.3.1.2: YBR_FULL_422 and
// YBR_PARTIAL_422 are only allowed with Planar Configuration 0.
func TestNewRejectsPlanarYBR422(t *testing.T) {
	for _, photometric := range []*pixel.PhotometricInterpretation{pixel.YbrFull422, pixel.YbrPartial422} {
		info := &Info{
			Width: 2, Height: 1, NumberOfFrames: 1,
			BitsAllocated: 8, BitsStored: 8, HighBit: 7,
			SamplesPerPixel:           3,
			PixelRepresentation:       pixel.UnsignedPixels,
			PlanarConfiguration:       pixel.PlanarPlanar,
			PhotometricInterpretation: photometric,
		}
		if _, err := New(info); err == nil {
			t.Fatalf("New() accepted %s with Planar Configuration 1", photometric.Value)
		}
	}
}

// TestConvertMonochrome1ToMonochrome2InvertsPixelPadding verifies that the
// padding values follow the inversion: a stored 0 becomes maxStored, so it must
// no longer be treated as padding while the inverted value must be.
func TestConvertMonochrome1ToMonochrome2InvertsPixelPadding(t *testing.T) {
	t.Run("unsigned", func(t *testing.T) {
		padding := int32(0)
		info := Info{
			Width: 2, Height: 1, NumberOfFrames: 1,
			BitsAllocated: 8, BitsStored: 8, HighBit: 7,
			SamplesPerPixel:           1,
			PhotometricInterpretation: pixel.Monochrome1,
			TransferSyntaxUID:         transfer.ExplicitVRLittleEndian.UID().UID(),
			PixelPaddingValue:         &padding,
		}
		pd, err := NewFromBytes(&info, []byte{0, 100})
		if err != nil {
			t.Fatalf("NewFromBytes() error = %v", err)
		}
		if err := pd.ConvertMonochrome1ToMonochrome2(); err != nil {
			t.Fatalf("ConvertMonochrome1ToMonochrome2() error = %v", err)
		}
		if !pd.IsPaddingSample(255) {
			t.Fatal("converted data does not treat the inverted padding value 255 as padding")
		}
		if pd.IsPaddingSample(0) {
			t.Fatal("converted data still treats the old padding value 0 as padding")
		}
	})

	t.Run("signed", func(t *testing.T) {
		padding := int32(-2)
		info := Info{
			Width: 1, Height: 1, NumberOfFrames: 1,
			BitsAllocated: 16, BitsStored: 12, HighBit: 11,
			SamplesPerPixel:           1,
			PixelRepresentation:       pixel.SignedPixels,
			PhotometricInterpretation: pixel.Monochrome1,
			TransferSyntaxUID:         transfer.ExplicitVRLittleEndian.UID().UID(),
			PixelPaddingValue:         &padding,
		}
		pd, err := NewFromBytes(&info, littleEndian16(0xFFFE))
		if err != nil {
			t.Fatalf("NewFromBytes() error = %v", err)
		}
		if err := pd.ConvertMonochrome1ToMonochrome2(); err != nil {
			t.Fatalf("ConvertMonochrome1ToMonochrome2() error = %v", err)
		}
		if !pd.IsPaddingSample(1) {
			t.Fatal("converted data does not treat the inverted padding value 1 as padding")
		}
		if pd.IsPaddingSample(-2) {
			t.Fatal("converted data still treats the old padding value -2 as padding")
		}
	})

	t.Run("unrepresentable padding is cleared", func(t *testing.T) {
		padding := int32(300)
		info := Info{
			Width: 1, Height: 1, NumberOfFrames: 1,
			BitsAllocated: 8, BitsStored: 8, HighBit: 7,
			SamplesPerPixel:           1,
			PhotometricInterpretation: pixel.Monochrome1,
			TransferSyntaxUID:         transfer.ExplicitVRLittleEndian.UID().UID(),
			PixelPaddingValue:         &padding,
		}
		pd, err := NewFromBytes(&info, []byte{0})
		if err != nil {
			t.Fatalf("NewFromBytes() error = %v", err)
		}
		if err := pd.ConvertMonochrome1ToMonochrome2(); err != nil {
			t.Fatalf("ConvertMonochrome1ToMonochrome2() error = %v", err)
		}
		if pd.Info.PixelPaddingValue != nil || pd.Info.PixelPaddingRangeLimit != nil {
			t.Fatalf("ambiguous padding survived inversion: value=%v range=%v",
				pd.Info.PixelPaddingValue, pd.Info.PixelPaddingRangeLimit)
		}
	})
}

// TestConvertPaletteToRGBMarksSamplesUnsigned verifies PS3.3 C.7.6.3.1.2:
// encoded RGB samples are unsigned, so a 255 sample must not decode as -1.
func TestConvertPaletteToRGBMarksSamplesUnsigned(t *testing.T) {
	info := Info{
		Width: 2, Height: 1, NumberOfFrames: 1,
		BitsAllocated: 8, BitsStored: 8, HighBit: 7,
		SamplesPerPixel:           1,
		PixelRepresentation:       pixel.SignedPixels,
		PhotometricInterpretation: pixel.PaletteColor,
		TransferSyntaxUID:         transfer.ExplicitVRLittleEndian.UID().UID(),
	}
	pd, err := NewFromBytes(&info, []byte{0, 1})
	if err != nil {
		t.Fatalf("NewFromBytes() error = %v", err)
	}
	ds, err := dataset.NewWithElements([]element.Element{
		element.NewUnsignedShort(tag.RedPaletteColorLookupTableDescriptor, []uint16{2, 0, 8}),
		element.NewUnsignedShort(tag.GreenPaletteColorLookupTableDescriptor, []uint16{2, 0, 8}),
		element.NewUnsignedShort(tag.BluePaletteColorLookupTableDescriptor, []uint16{2, 0, 8}),
		element.NewOtherWord(tag.RedPaletteColorLookupTableData, []byte{0, 255}),
		element.NewOtherWord(tag.GreenPaletteColorLookupTableData, []byte{0, 0}),
		element.NewOtherWord(tag.BluePaletteColorLookupTableData, []byte{0, 0}),
	})
	if err != nil {
		t.Fatalf("NewWithElements() error = %v", err)
	}
	if err := ConvertPaletteToRGB(ds, pd); err != nil {
		t.Fatalf("ConvertPaletteToRGB() error = %v", err)
	}
	if pd.Info.PixelRepresentation != pixel.UnsignedPixels {
		t.Fatalf("PixelRepresentation = %v, want unsigned", pd.Info.PixelRepresentation)
	}
	red, err := pd.Sample(0, 1, 0, 0)
	if err != nil {
		t.Fatalf("Sample() error = %v", err)
	}
	if red != 255 {
		t.Fatalf("Sample(1,0,red) = %d, want 255", red)
	}
}

// TestFrameFromDatasetReadsOnlyRequestedNativeFrame verifies that the accessor
// returns one frame without materialising the rest of the volume.
func TestFrameFromDatasetReadsOnlyRequestedNativeFrame(t *testing.T) {
	ds := nativeFrameDataset(t, nil, []byte{1, 2, 3, 4, 5, 6})
	pd, err := FrameFromDataset(ds, 1)
	if err != nil {
		t.Fatalf("FrameFromDataset() error = %v", err)
	}
	if pd.FrameCount() != 1 || pd.Info.NumberOfFrames != 1 {
		t.Fatalf("FrameFromDataset() returned %d frames (info %d), want 1",
			pd.FrameCount(), pd.Info.NumberOfFrames)
	}
	if got := pd.AllFrames(); !bytes.Equal(got, []byte{3, 4}) {
		t.Fatalf("FrameFromDataset() frame bytes = %v, want [3 4]", got)
	}
	if _, err := FrameFromDataset(ds, 3); err == nil {
		t.Fatal("FrameFromDataset() accepted an out-of-range frame")
	}
}

// nativeFrameDataset builds a 2x1 native 8-bit MONOCHROME2 dataset with three
// frames unless numberFrames overrides that.
func nativeFrameDataset(t *testing.T, numberFrames element.Element, pixels []byte) *dataset.Dataset {
	t.Helper()
	elements := []element.Element{
		element.NewUnsignedShort(tag.Rows, []uint16{1}),
		element.NewUnsignedShort(tag.Columns, []uint16{2}),
		element.NewUnsignedShort(tag.BitsAllocated, []uint16{8}),
		element.NewUnsignedShort(tag.BitsStored, []uint16{8}),
		element.NewUnsignedShort(tag.HighBit, []uint16{7}),
		element.NewUnsignedShort(tag.SamplesPerPixel, []uint16{1}),
		element.NewUnsignedShort(tag.PixelRepresentation, []uint16{0}),
		element.NewString(tag.PhotometricInterpretation, vr.CS, []string{pixel.Monochrome2.Value}),
		element.NewOtherByte(tag.PixelData, pixels),
	}
	if numberFrames == nil {
		elements = append(elements, element.NewIntegerStringFromInt(tag.NumberOfFrames, []int{3}))
	} else {
		elements = append(elements, numberFrames)
	}
	ds, err := dataset.NewWithElements(elements)
	if err != nil {
		t.Fatalf("NewWithElements() error = %v", err)
	}
	return ds
}

// TestNewFromBytesAcceptsOnePaddingByte verifies PS3.5 7.1.1: exactly one
// even-length padding byte is allowed after the pixel data.
func TestNewFromBytesAcceptsOnePaddingByte(t *testing.T) {
	info := grayscaleSampleInfo(8, 8, 7, pixel.UnsignedPixels)
	if _, err := NewFromBytes(&info, []byte{7, 0}); err != nil {
		t.Fatalf("NewFromBytes() rejected one padding byte: %v", err)
	}
}

// TestNewFromBytesRejectsExtraTrailingBytes verifies that a longer buffer is an
// error instead of being silently truncated.
func TestNewFromBytesRejectsExtraTrailingBytes(t *testing.T) {
	info := grayscaleSampleInfo(8, 8, 7, pixel.UnsignedPixels)
	if _, err := NewFromBytes(&info, []byte{7, 0, 0}); err == nil {
		t.Fatal("NewFromBytes() silently discarded extra trailing bytes")
	}
}

// TestNewFromBytesStripsValidOddOWPadding verifies that an odd-size logical OW
// stream is accepted both unpadded and with the one even-length padding byte,
// and that the pad is not exposed as a sample.
func TestNewFromBytesStripsValidOddOWPadding(t *testing.T) {
	info := grayscaleSampleInfo(8, 8, 7, pixel.UnsignedPixels)
	info.VRCode = "OW"
	info.Width, info.Height = 3, 1
	want := []byte{0x11, 0x22, 0x33}
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{name: "unpadded logical stream", data: []byte{0x11, 0x22, 0x33}},
		{name: "even-length padded stream", data: []byte{0x11, 0x22, 0x33, 0x00}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pd, err := NewFromBytes(&info, tc.data)
			if err != nil {
				t.Fatalf("NewFromBytes() error = %v", err)
			}
			if got := pd.AllFrames(); !bytes.Equal(got, want) {
				t.Fatalf("AllFrames() = % x, want % x", got, want)
			}
		})
	}
}

// TestNewFromBytesRejectsMalformedOddOWLength verifies that an odd OW value
// length is rejected when the logical data size is even, instead of silently
// dropping a sample byte.
func TestNewFromBytesRejectsMalformedOddOWLength(t *testing.T) {
	tests := []struct {
		name string
		info Info
		data []byte
	}{
		{
			name: "8-bit two pixels with three bytes",
			info: func() Info {
				info := grayscaleSampleInfo(8, 8, 7, pixel.UnsignedPixels)
				info.VRCode = "OW"
				info.Width, info.Height = 2, 1
				return info
			}(),
			data: []byte{0x11, 0x22, 0x33},
		},
		{
			name: "16-bit two pixels with five bytes",
			info: func() Info {
				info := grayscaleSampleInfo(16, 16, 15, pixel.UnsignedPixels)
				info.VRCode = "OW"
				info.Width, info.Height = 2, 1
				return info
			}(),
			data: []byte{0x11, 0x22, 0x33, 0x44, 0x55},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := NewFromBytes(&tt.info, tt.data); err == nil {
				t.Fatal("NewFromBytes() accepted malformed odd OW length")
			}
		})
	}
}

// TestFromDatasetRejectsUnparseableFrameCount verifies that a present but
// invalid Number of Frames is reported instead of being treated as one frame.
func TestFromDatasetRejectsUnparseableFrameCount(t *testing.T) {
	invalid := nativeFrameDataset(t, element.NewIntegerStringFromInt(tag.NumberOfFrames, []int{2}), []byte{1, 2})
	invalid.Remove(tag.NumberOfFrames)
	// Dataset validation rejects a malformed IS on Add, so insert it through the
	// compatibility helper the same way a lenient parser would.
	if err := addLegacyTestElement(invalid, element.NewString(tag.NumberOfFrames, vr.IS, []string{"many"})); err != nil {
		t.Fatalf("add invalid Number of Frames: %v", err)
	}
	if _, err := FromDataset(invalid); err == nil || !strings.Contains(err.Error(), "Number of Frames") {
		t.Fatalf("FromDataset() error = %v, want an invalid Number of Frames error", err)
	}

	// An absent Number of Frames still means a single frame.
	absent, err := dataset.NewWithElements([]element.Element{
		element.NewUnsignedShort(tag.Rows, []uint16{1}),
		element.NewUnsignedShort(tag.Columns, []uint16{1}),
		element.NewUnsignedShort(tag.BitsAllocated, []uint16{8}),
		element.NewUnsignedShort(tag.BitsStored, []uint16{8}),
		element.NewUnsignedShort(tag.HighBit, []uint16{7}),
		element.NewUnsignedShort(tag.SamplesPerPixel, []uint16{1}),
		element.NewUnsignedShort(tag.PixelRepresentation, []uint16{0}),
		element.NewString(tag.PhotometricInterpretation, vr.CS, []string{pixel.Monochrome2.Value}),
		element.NewOtherByte(tag.PixelData, []byte{1}),
	})
	if err != nil {
		t.Fatalf("NewWithElements() error = %v", err)
	}
	pd, err := FromDataset(absent)
	if err != nil {
		t.Fatalf("FromDataset(absent) error = %v", err)
	}
	if pd.FrameCount() != 1 {
		t.Fatalf("FromDataset(absent) frame count = %d, want 1", pd.FrameCount())
	}
}

// TestWindowTo8bitRejectsMultiSampleImage verifies that a VOI window is not
// applied per color channel: DICOM windowing is grayscale-only (PS3.3 C.11.1).
func TestWindowTo8bitRejectsMultiSampleImage(t *testing.T) {
	info := Info{
		Width: 1, Height: 1, NumberOfFrames: 1,
		BitsAllocated: 8, BitsStored: 8, HighBit: 7,
		SamplesPerPixel:           3,
		PixelRepresentation:       pixel.UnsignedPixels,
		PlanarConfiguration:       pixel.InterleavedPlanar,
		PhotometricInterpretation: pixel.RGBPhotometric,
		TransferSyntaxUID:         transfer.ExplicitVRLittleEndian.UID().UID(),
	}
	pd, err := NewFromBytes(&info, []byte{0, 128, 255})
	if err != nil {
		t.Fatalf("NewFromBytes() error = %v", err)
	}
	if _, err := pd.WindowTo8bit(128, 256, false); err == nil ||
		!strings.Contains(err.Error(), "1 sample per pixel") {
		t.Fatalf("WindowTo8bit() error = %v, want a multi-sample rejection", err)
	}
}
