// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package pixeldata

import (
	"bytes"
	"context"
	"encoding/binary"
	"slices"
	"strings"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/pixel"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
)

func TestDataSampleDecodesStoredBits(t *testing.T) {
	tests := []struct {
		name string
		info Info
		data []byte
		want int64
	}{
		{
			name: "unsigned 8 bit",
			info: grayscaleSampleInfo(8, 8, 7, pixel.UnsignedPixels),
			data: []byte{0xfe},
			want: 254,
		},
		{
			name: "unsigned 12 stored bits aligned at high bit 14",
			info: grayscaleSampleInfo(16, 12, 14, pixel.UnsignedPixels),
			data: littleEndian16(0x5a3 << 3),
			want: 0x5a3,
		},
		{
			name: "signed 12 stored bits",
			info: grayscaleSampleInfo(16, 12, 11, pixel.SignedPixels),
			data: littleEndian16(0x0ffe),
			want: -2,
		},
		{
			name: "unsigned 24 bit",
			info: grayscaleSampleInfo(24, 24, 23, pixel.UnsignedPixels),
			data: []byte{0x56, 0x34, 0x12},
			want: 0x123456,
		},
		{
			name: "signed 24 bit",
			info: grayscaleSampleInfo(24, 24, 23, pixel.SignedPixels),
			data: []byte{0xFE, 0xFF, 0xFF},
			want: -2,
		},
		{
			name: "signed 32 bit",
			info: grayscaleSampleInfo(32, 32, 31, pixel.SignedPixels),
			data: littleEndian32(0xfffffffe),
			want: -2,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			pixels, err := NewFromBytes(&test.info, test.data)
			if err != nil {
				t.Fatalf("NewFromBytes() error = %v", err)
			}
			got, err := pixels.Sample(0, 0, 0, 0)
			if err != nil {
				t.Fatalf("Sample() error = %v", err)
			}
			if got != test.want {
				t.Fatalf("Sample() = %d, want %d", got, test.want)
			}
		})
	}
}

func TestDataSampleNormalizesBigEndianInput(t *testing.T) {
	info := grayscaleSampleInfo(16, 16, 15, pixel.UnsignedPixels)
	info.TransferSyntaxUID = transfer.ExplicitVRBigEndian.UID().UID()
	pixels, err := NewFromBytes(&info, []byte{0x12, 0x34})
	if err != nil {
		t.Fatalf("NewFromBytes() error = %v", err)
	}

	got, err := pixels.Sample(0, 0, 0, 0)
	if err != nil {
		t.Fatalf("Sample() error = %v", err)
	}
	if got != 0x1234 {
		t.Fatalf("Sample() = %#x, want 0x1234", got)
	}
}

func TestDataSampleNormalizesTwentyFourBitBigEndianInput(t *testing.T) {
	info := grayscaleSampleInfo(24, 24, 23, pixel.UnsignedPixels)
	info.Width, info.Height = 2, 1
	info.TransferSyntaxUID = transfer.ExplicitVRBigEndian.UID().UID()
	// Logical little-endian samples 0x010203 and 0x040506, each stored as
	// 16-bit OW words in big-endian order.
	pixels, err := NewFromBytes(&info, []byte{0x02, 0x03, 0x06, 0x01, 0x04, 0x05})
	if err != nil {
		t.Fatalf("NewFromBytes() error = %v", err)
	}

	got, err := pixels.Sample(0, 0, 0, 0)
	if err != nil {
		t.Fatalf("Sample() error = %v", err)
	}
	if got != 0x010203 {
		t.Fatalf("Sample() = %#x, want 0x010203", got)
	}
	if got, err := pixels.Sample(0, 1, 0, 0); err != nil || got != 0x040506 {
		t.Fatalf("Sample(1) = %#x, %v; want 0x040506", got, err)
	}

	elem, err := pixels.ToElement()
	if err != nil {
		t.Fatalf("ToElement() error = %v", err)
	}
	word, ok := elem.(*element.OtherWord)
	if !ok {
		t.Fatalf("ToElement() = %T, want *element.OtherWord", elem)
	}
	if data := word.GetData(); !bytes.Equal(data, []byte{0x02, 0x03, 0x06, 0x01, 0x04, 0x05}) {
		t.Fatalf("ToElement() bytes = %x, want word-swapped 02 03 06 01 04 05", data)
	}
}

func TestDataSampleNormalizesAllDeclaredBigEndianPixelSyntaxes(t *testing.T) {
	for _, syntax := range []*transfer.Syntax{
		transfer.ExplicitVRBigEndian,
		transfer.ImplicitVRBigEndian,
		transfer.GEPrivateImplicitVRBigEndian,
	} {
		t.Run(syntax.UID().UID(), func(t *testing.T) {
			info := grayscaleSampleInfo(16, 16, 15, pixel.UnsignedPixels)
			info.TransferSyntaxUID = syntax.UID().UID()
			pixels, err := NewFromBytes(&info, []byte{0x12, 0x34})
			if err != nil {
				t.Fatalf("NewFromBytes() error = %v", err)
			}
			got, err := pixels.Sample(0, 0, 0, 0)
			if err != nil {
				t.Fatalf("Sample() error = %v", err)
			}
			if got != 0x1234 {
				t.Fatalf("Sample() = %#x, want 0x1234", got)
			}

			elem, err := pixels.ToElement()
			if err != nil {
				t.Fatalf("ToElement() error = %v", err)
			}
			word, ok := elem.(*element.OtherWord)
			if !ok {
				t.Fatalf("ToElement() = %T, want *element.OtherWord", elem)
			}
			if got := word.GetData(); !bytes.Equal(got, []byte{0x12, 0x34}) {
				t.Fatalf("ToElement() bytes = %x, want 1234", got)
			}
		})
	}
}

func TestDataToElementRestoresBigEndianPixelBytes(t *testing.T) {
	info := grayscaleSampleInfo(16, 16, 15, pixel.UnsignedPixels)
	info.TransferSyntaxUID = transfer.ExplicitVRBigEndian.UID().UID()
	pixels, err := NewFromBytes(&info, []byte{0x12, 0x34})
	if err != nil {
		t.Fatalf("NewFromBytes() error = %v", err)
	}

	elem, err := pixels.ToElement()
	if err != nil {
		t.Fatalf("ToElement() error = %v", err)
	}
	word, ok := elem.(*element.OtherWord)
	if !ok {
		t.Fatalf("ToElement() = %T, want *element.OtherWord", elem)
	}
	if got := word.GetData(); !bytes.Equal(got, []byte{0x12, 0x34}) {
		t.Fatalf("ToElement() bytes = %x, want 1234", got)
	}
}

func TestSwapPixelDataBytesSwapsThirtyTwoBitOWWords(t *testing.T) {
	info := grayscaleSampleInfo(32, 32, 31, pixel.UnsignedPixels)
	got := swapPixelDataBytes([]byte{0x11, 0x22, 0x33, 0x44}, &info)
	want := []byte{0x22, 0x11, 0x44, 0x33}
	if !bytes.Equal(got, want) {
		t.Fatalf("swapPixelDataBytes() = %x, want %x", got, want)
	}
}

// TestSwapPixelDataBytesSwapsTwentyFourBitOWWords verifies PS3.5 6.2: OW is
// exchanged as 16-bit words even when Bits Allocated is 24.
func TestSwapPixelDataBytesSwapsTwentyFourBitOWWords(t *testing.T) {
	info := grayscaleSampleInfo(24, 24, 23, pixel.UnsignedPixels)
	original := []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06}
	got := swapPixelDataBytes(original, &info)
	want := []byte{0x02, 0x01, 0x04, 0x03, 0x06, 0x05}
	if !bytes.Equal(got, want) {
		t.Fatalf("swapPixelDataBytes() = %x, want %x", got, want)
	}
	if back := swapPixelDataBytes(got, &info); !bytes.Equal(back, original) {
		t.Fatalf("swapping twice = %x, want the original %x", back, original)
	}
}

// TestSwapPixelDataBytesSwapsWordsRegardlessOfBitDepth verifies PS3.5 6.2: OW is
// a stream of 16-bit words for 8-, 16-, 24- and 32-bit allocated samples.
func TestSwapPixelDataBytesSwapsWordsRegardlessOfBitDepth(t *testing.T) {
	info := grayscaleSampleInfo(8, 8, 7, pixel.UnsignedPixels)
	info.VRCode = "OW"
	got := swapPixelDataBytes([]byte{0x01, 0x02, 0x03, 0x04}, &info)
	want := []byte{0x02, 0x01, 0x04, 0x03}
	if !bytes.Equal(got, want) {
		t.Fatalf("swapPixelDataBytes() = %x, want %x", got, want)
	}
}

// TestSwapPixelDataBytesLeavesOBUnchanged verifies PS3.5 6.2: OB has no word
// structure, so its bytes are transferred unchanged.
func TestSwapPixelDataBytesLeavesOBUnchanged(t *testing.T) {
	info := grayscaleSampleInfo(16, 16, 15, pixel.UnsignedPixels)
	info.VRCode = "OB"
	data := []byte{0x01, 0x02, 0x03, 0x04}
	if got := swapPixelDataBytes(data, &info); !bytes.Equal(got, data) {
		t.Fatalf("swapPixelDataBytes() = %x, want the unchanged OB bytes %x", got, data)
	}
}

// TestSwapWordsInPlaceCoversChunksTailsAndAlignment verifies the wide OW word
// swap across every small length, misaligned slices, and odd trailing bytes.
// Bytes outside the target slice must remain untouched.
func TestSwapWordsInPlaceCoversChunksTailsAndAlignment(t *testing.T) {
	for alignment := 0; alignment < 8; alignment++ {
		for length := 0; length <= 33; length++ {
			backing := make([]byte, alignment+length+1)
			for i := range backing {
				backing[i] = byte(i*37 + 11)
			}
			want := slices.Clone(backing)
			region := want[alignment : alignment+length]
			for offset := 0; offset+1 < len(region); offset += 2 {
				region[offset], region[offset+1] = region[offset+1], region[offset]
			}
			swapWordsInPlace(backing[alignment : alignment+length])
			if !bytes.Equal(backing, want) {
				t.Fatalf("alignment %d length %d: got % x, want % x",
					alignment, length, backing, want)
			}
		}
	}
}

// TestNewFromBytesNormalizesEightBitOWBigEndian verifies that an 8-bit sample
// stream stored in OW under a big endian transfer syntax ends up in sample
// order, not in file word order.
func TestNewFromBytesNormalizesEightBitOWBigEndian(t *testing.T) {
	info := grayscaleSampleInfo(8, 8, 7, pixel.UnsignedPixels)
	info.VRCode = "OW"
	info.Width, info.Height = 4, 1
	info.TransferSyntaxUID = transfer.ExplicitVRBigEndian.UID().UID()

	pixels, err := NewFromBytes(&info, []byte{0x02, 0x01, 0x04, 0x03})
	if err != nil {
		t.Fatalf("NewFromBytes() error = %v", err)
	}
	want := []byte{0x01, 0x02, 0x03, 0x04}
	got, err := pixels.Frame(context.Background(), 0)
	if err != nil {
		t.Fatalf("Frame(0) error = %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("Frame(0) = %x, want %x", got, want)
	}
}

func TestToElementPadsOddTwentyFourBitOWAndRoundTrips(t *testing.T) {
	info := grayscaleSampleInfo(24, 24, 23, pixel.UnsignedPixels)
	info.Width, info.Height = 1, 1
	info.TransferSyntaxUID = transfer.ExplicitVRBigEndian.UID().UID()
	pixels, err := NewFromBytes(&info, []byte{0x01, 0x02, 0x03})
	if err != nil {
		t.Fatalf("NewFromBytes() error = %v", err)
	}
	elem, err := pixels.ToElement()
	if err != nil {
		t.Fatalf("ToElement() error = %v", err)
	}
	word, ok := elem.(*element.OtherWord)
	if !ok {
		t.Fatalf("ToElement() = %T, want OW", elem)
	}
	want := []byte{0x01, 0x02, 0x00, 0x03}
	if got := word.GetData(); !bytes.Equal(got, want) {
		t.Fatalf("ToElement() = % x, want % x", got, want)
	}
	back, err := NewFromBytes(&info, word.GetData())
	if err != nil {
		t.Fatalf("NewFromBytes(padded) error = %v", err)
	}
	if got := back.AllFrames(); !bytes.Equal(got, []byte{0x02, 0x01, 0x03}) {
		t.Fatalf("round-trip frame = % x, want 02 01 03", got)
	}
}

func TestDataSampleSupportsInterleavedAndPlanarSamples(t *testing.T) {
	for _, test := range []struct {
		name   string
		planar pixel.PlanarConfiguration
		data   []byte
	}{
		{name: "interleaved", planar: pixel.InterleavedPlanar, data: []byte{10, 20, 30, 11, 21, 31}},
		{name: "planar", planar: pixel.PlanarPlanar, data: []byte{10, 11, 20, 21, 30, 31}},
	} {
		t.Run(test.name, func(t *testing.T) {
			info := Info{
				Width: 2, Height: 1, NumberOfFrames: 1,
				BitsAllocated: 8, BitsStored: 8, HighBit: 7,
				SamplesPerPixel: 3, PixelRepresentation: pixel.UnsignedPixels,
				PlanarConfiguration: test.planar, PhotometricInterpretation: pixel.RGBPhotometric,
				TransferSyntaxUID: transfer.ExplicitVRLittleEndian.UID().UID(),
			}
			pixels, err := NewFromBytes(&info, test.data)
			if err != nil {
				t.Fatalf("NewFromBytes() error = %v", err)
			}
			got, err := pixels.Sample(0, 1, 0, 2)
			if err != nil {
				t.Fatalf("Sample() error = %v", err)
			}
			if got != 31 {
				t.Fatalf("Sample(pixel 1, sample 2) = %d, want 31", got)
			}
		})
	}
}

func TestDataSampleRejectsInvalidAccess(t *testing.T) {
	info := grayscaleSampleInfo(16, 16, 15, pixel.UnsignedPixels)
	pixels, err := NewFromBytes(&info, littleEndian16(1))
	if err != nil {
		t.Fatalf("NewFromBytes() error = %v", err)
	}

	for _, test := range []struct {
		name                string
		frame, x, y, sample int
		want                string
	}{
		{name: "frame", frame: 1, want: "frame index"},
		{name: "negative x", x: -1, want: "x coordinate"},
		{name: "x", x: 1, want: "x coordinate"},
		{name: "negative y", y: -1, want: "y coordinate"},
		{name: "y", y: 1, want: "y coordinate"},
		{name: "negative sample", sample: -1, want: "sample index"},
		{name: "sample", sample: 1, want: "sample index"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := pixels.Sample(test.frame, test.x, test.y, test.sample)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Sample() error = %v, want containing %q", err, test.want)
			}
		})
	}

	encapsulatedInfo := info
	encapsulatedInfo.Encapsulated = true
	encapsulated, err := New(&encapsulatedInfo)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	if err := encapsulated.AddFrame(context.Background(), []byte{1, 2, 3}); err != nil {
		t.Fatalf("AddFrame() error = %v", err)
	}
	if _, err := encapsulated.Sample(0, 0, 0, 0); err == nil || !strings.Contains(err.Error(), "encapsulated") {
		t.Fatalf("Sample() error = %v, want encapsulated rejection", err)
	}
}

func TestDataIsPaddingSampleUsesInclusiveUnorderedRange(t *testing.T) {
	paddingValue := int32(20)
	rangeLimit := int32(10)
	info := grayscaleSampleInfo(16, 16, 15, pixel.SignedPixels)
	info.PixelPaddingValue = &paddingValue
	info.PixelPaddingRangeLimit = &rangeLimit
	pixels, err := NewFromBytes(&info, littleEndian16(15))
	if err != nil {
		t.Fatalf("NewFromBytes() error = %v", err)
	}

	if !pixels.IsPaddingSample(10) || !pixels.IsPaddingSample(15) || !pixels.IsPaddingSample(20) {
		t.Fatal("IsPaddingSample() excluded a value in the inclusive padding range")
	}
	if pixels.IsPaddingSample(9) || pixels.IsPaddingSample(21) {
		t.Fatal("IsPaddingSample() included a value outside the padding range")
	}
}

func grayscaleSampleInfo(bitsAllocated, bitsStored, highBit uint16, representation pixel.Representation) Info {
	return Info{
		Width: 1, Height: 1, NumberOfFrames: 1,
		BitsAllocated: bitsAllocated, BitsStored: bitsStored, HighBit: highBit,
		SamplesPerPixel: 1, PixelRepresentation: representation,
		PhotometricInterpretation: pixel.Monochrome2,
		TransferSyntaxUID:         transfer.ExplicitVRLittleEndian.UID().UID(),
	}
}

func littleEndian16(value uint16) []byte {
	data := make([]byte, 2)
	binary.LittleEndian.PutUint16(data, value)
	return data
}

func littleEndian32(value uint32) []byte {
	data := make([]byte, 4)
	binary.LittleEndian.PutUint32(data, value)
	return data
}

// TestDataForEachStoredSample pins the grayscale-only stored sample iterator:
// row-major coordinates, stored-bit decoding, one frame at a time, and a clear
// error for the layouts it does not serve (multi-sample color, encapsulated
// data, a frame that is not there).
func TestDataForEachStoredSample(t *testing.T) {
	type hit struct {
		x, y  int
		value int64
	}
	collect := func(t *testing.T, pd *Data, frame int) []hit {
		t.Helper()
		var hits []hit
		if err := pd.ForEachStoredSample(frame, func(x, y int, value int64) {
			hits = append(hits, hit{x: x, y: y, value: value})
		}); err != nil {
			t.Fatalf("ForEachStoredSample(%d) error = %v", frame, err)
		}
		return hits
	}

	t.Run("row major coordinates and values", func(t *testing.T) {
		pd, err := NewFromBytes(&Info{
			Width: 3, Height: 2, NumberOfFrames: 1,
			BitsAllocated: 8, BitsStored: 8, HighBit: 7,
			SamplesPerPixel: 1, PixelRepresentation: pixel.UnsignedPixels,
			PhotometricInterpretation: pixel.Monochrome2,
		}, []byte{10, 20, 30, 40, 50, 60})
		if err != nil {
			t.Fatalf("NewFromBytes() error = %v", err)
		}

		want := []hit{
			{x: 0, y: 0, value: 10}, {x: 1, y: 0, value: 20}, {x: 2, y: 0, value: 30},
			{x: 0, y: 1, value: 40}, {x: 1, y: 1, value: 50}, {x: 2, y: 1, value: 60},
		}
		if got := collect(t, pd, 0); !slices.Equal(got, want) {
			t.Fatalf("samples = %v, want %v", got, want)
		}
	})

	t.Run("signed samples are sign extended", func(t *testing.T) {
		data := append(littleEndian16(0x07FF), littleEndian16(0x0800)...)
		pd, err := NewFromBytes(&Info{
			Width: 2, Height: 1, NumberOfFrames: 1,
			BitsAllocated: 16, BitsStored: 12, HighBit: 11,
			SamplesPerPixel: 1, PixelRepresentation: pixel.SignedPixels,
			PhotometricInterpretation: pixel.Monochrome2,
		}, data)
		if err != nil {
			t.Fatalf("NewFromBytes() error = %v", err)
		}

		want := []hit{{x: 0, y: 0, value: 2047}, {x: 1, y: 0, value: -2048}}
		if got := collect(t, pd, 0); !slices.Equal(got, want) {
			t.Fatalf("samples = %v, want %v", got, want)
		}
	})

	t.Run("iterates only the requested frame", func(t *testing.T) {
		pd, err := NewFromBytes(&Info{
			Width: 2, Height: 1, NumberOfFrames: 2,
			BitsAllocated: 8, BitsStored: 8, HighBit: 7,
			SamplesPerPixel: 1, PixelRepresentation: pixel.UnsignedPixels,
			PhotometricInterpretation: pixel.Monochrome2,
		}, []byte{1, 2, 3, 4})
		if err != nil {
			t.Fatalf("NewFromBytes() error = %v", err)
		}

		want := []hit{{x: 0, y: 0, value: 3}, {x: 1, y: 0, value: 4}}
		if got := collect(t, pd, 1); !slices.Equal(got, want) {
			t.Fatalf("frame 1 samples = %v, want %v", got, want)
		}
	})

	t.Run("rejects multi-sample color frames", func(t *testing.T) {
		pd, err := NewFromBytes(&Info{
			Width: 2, Height: 1, NumberOfFrames: 1,
			BitsAllocated: 8, BitsStored: 8, HighBit: 7,
			SamplesPerPixel: 3, PixelRepresentation: pixel.UnsignedPixels,
			PlanarConfiguration:       pixel.InterleavedPlanar,
			PhotometricInterpretation: pixel.RGBPhotometric,
		}, []byte{1, 2, 3, 4, 5, 6})
		if err != nil {
			t.Fatalf("NewFromBytes() error = %v", err)
		}

		err = pd.ForEachStoredSample(0, func(int, int, int64) {
			t.Fatal("visit was called for a multi-sample frame")
		})
		if err == nil || !strings.Contains(err.Error(), "one sample per pixel") {
			t.Fatalf("ForEachStoredSample() error = %v, want a one-sample-per-pixel error", err)
		}
	})

	t.Run("rejects encapsulated data", func(t *testing.T) {
		pd, err := NewFromBytes(&Info{
			Width: 1, Height: 1, NumberOfFrames: 1,
			BitsAllocated: 8, BitsStored: 8, HighBit: 7,
			SamplesPerPixel: 1, PixelRepresentation: pixel.UnsignedPixels,
			PhotometricInterpretation: pixel.Monochrome2,
		}, []byte{7})
		if err != nil {
			t.Fatalf("NewFromBytes() error = %v", err)
		}
		pd.Info.Encapsulated = true

		if err := pd.ForEachStoredSample(0, func(int, int, int64) {}); err == nil {
			t.Fatal("ForEachStoredSample() accepted encapsulated data")
		}
	})

	t.Run("rejects a frame that is not there", func(t *testing.T) {
		pd, err := NewFromBytes(&Info{
			Width: 1, Height: 1, NumberOfFrames: 1,
			BitsAllocated: 8, BitsStored: 8, HighBit: 7,
			SamplesPerPixel: 1, PixelRepresentation: pixel.UnsignedPixels,
			PhotometricInterpretation: pixel.Monochrome2,
		}, []byte{7})
		if err != nil {
			t.Fatalf("NewFromBytes() error = %v", err)
		}

		if err := pd.ForEachStoredSample(1, func(int, int, int64) {}); err == nil {
			t.Fatal("ForEachStoredSample(1) accepted an out-of-range frame")
		}
	})
}
