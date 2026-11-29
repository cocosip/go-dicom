// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package pixeldata

import (
	"bytes"
	"encoding/binary"
	"math"
	"testing"

	"github.com/cocosip/go-dicom/pkg/imaging/lut"
	"github.com/cocosip/go-dicom/pkg/imaging/pixel"
)

// genericMapTo8bit is the sample-by-sample mapping the typed loops replaced:
// it decodes through decodePixelSampleLE and maps through the LUT interface.
func genericMapTo8bit(pd *Data, transform lut.LUT, ignorePadding bool) [][]byte {
	bytesPerSample := pd.Info.BytesAllocated()
	hasPadding := pd.Info.PixelPaddingValue != nil
	padMin, padMax, _ := pixelPaddingRange(pd.Info)

	result := make([][]byte, len(pd.frames))
	for fi, frame := range pd.frames {
		out := make([]byte, frameSampleCount(frame, pd.Info))
		for idx := 0; idx < len(out); idx++ {
			off := sampleOffset(idx, pd.Info)
			if pd.Info.BitsAllocated != 1 && off+bytesPerSample > len(frame) {
				break
			}
			val, ok := decodePixelSampleLE(frame, off, pd.Info)
			if !ok {
				continue
			}
			if ignorePadding && hasPadding && val >= padMin && val <= padMax {
				out[idx] = 0
				continue
			}
			out[idx] = clampByte(int(transform.Transform(float64(val)) + 0.5))
		}
		result[fi] = out
	}
	return result
}

func littleEndianUint16s(values ...uint16) []byte {
	data := make([]byte, len(values)*2)
	for index, value := range values {
		binary.LittleEndian.PutUint16(data[index*2:], value)
	}
	return data
}

func TestMapSamplesTo8bitMatchesGenericDecode(t *testing.T) {
	modality := lut.NewModalityRescaleLUT(1.5, -20, math.NaN(), math.NaN())

	tests := []struct {
		name          string
		info          Info
		frame         []byte
		center, width float64
		padding       int32
	}{
		{
			name: "8-bit unsigned",
			info: Info{
				Width: 6, Height: 1, NumberOfFrames: 1,
				BitsAllocated: 8, BitsStored: 8, HighBit: 7,
				SamplesPerPixel: 1, PixelRepresentation: pixel.UnsignedPixels,
				PlanarConfiguration:       pixel.InterleavedPlanar,
				PhotometricInterpretation: pixel.Monochrome2,
			},
			frame:   []byte{0, 5, 100, 255, 200, 7},
			center:  100,
			width:   200,
			padding: 7,
		},
		{
			name: "8-bit signed",
			info: Info{
				Width: 6, Height: 1, NumberOfFrames: 1,
				BitsAllocated: 8, BitsStored: 8, HighBit: 7,
				SamplesPerPixel: 1, PixelRepresentation: pixel.SignedPixels,
				PlanarConfiguration:       pixel.InterleavedPlanar,
				PhotometricInterpretation: pixel.Monochrome2,
			},
			frame:   []byte{0, 5, 100, 0xFF, 0x80, 0x7F},
			center:  0,
			width:   255,
			padding: -128,
		},
		{
			name: "16-bit unsigned, 12 bits stored",
			info: Info{
				Width: 6, Height: 1, NumberOfFrames: 1,
				BitsAllocated: 16, BitsStored: 12, HighBit: 11,
				SamplesPerPixel: 1, PixelRepresentation: pixel.UnsignedPixels,
				PlanarConfiguration:       pixel.InterleavedPlanar,
				PhotometricInterpretation: pixel.Monochrome2,
			},
			frame:   littleEndianUint16s(0, 4095, 2048, 100, 4095, 1),
			center:  2048,
			width:   4096,
			padding: 4095,
		},
		{
			name: "16-bit signed",
			info: Info{
				Width: 6, Height: 1, NumberOfFrames: 1,
				BitsAllocated: 16, BitsStored: 16, HighBit: 15,
				SamplesPerPixel: 1, PixelRepresentation: pixel.SignedPixels,
				PlanarConfiguration:       pixel.InterleavedPlanar,
				PhotometricInterpretation: pixel.Monochrome2,
			},
			frame:   littleEndianUint16s(0xFC18, 0, 1000, 0x8000, 0x7FFF, 5),
			center:  0,
			width:   4000,
			padding: -1000,
		},
		{
			name: "16-bit unsigned with the high bit above the stored bits",
			info: Info{
				Width: 4, Height: 1, NumberOfFrames: 1,
				BitsAllocated: 16, BitsStored: 12, HighBit: 15,
				SamplesPerPixel: 1, PixelRepresentation: pixel.UnsignedPixels,
				PlanarConfiguration:       pixel.InterleavedPlanar,
				PhotometricInterpretation: pixel.Monochrome2,
			},
			frame:   littleEndianUint16s(0x0000, 0xFFF0, 0x8000, 0x0640),
			center:  2048,
			width:   4096,
			padding: 4095,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.info.PixelPaddingValue = &tt.padding
			pd, err := NewFromBytes(&tt.info, tt.frame)
			if err != nil {
				t.Fatalf("NewFromBytes() error = %v", err)
			}

			// With a modality transform the window chain is still precalculated
			// over the stored-value domain.
			chain, err := windowTransform(pd, tt.center, tt.width, lut.VOILUTFunctionLinear, modality)
			if err != nil {
				t.Fatalf("windowTransform() error = %v", err)
			}
			if _, ok := chain.(*lut.PrecalculatedLUT); !ok {
				t.Fatalf("windowTransform() = %T, want a *lut.PrecalculatedLUT", chain)
			}
			for _, ignorePadding := range []bool{false, true} {
				got, err := mapSamplesTo8bit(pd, chain, ignorePadding)
				if err != nil {
					t.Fatalf("mapSamplesTo8bit() error = %v", err)
				}
				want := genericMapTo8bit(pd, chain, ignorePadding)
				if len(got) != len(want) {
					t.Fatalf("ignorePadding=%v: %d frames, want %d", ignorePadding, len(got), len(want))
				}
				for index := range want {
					if !bytes.Equal(got[index], want[index]) {
						t.Fatalf("ignorePadding=%v: frame %d = %v, want %v",
							ignorePadding, index, got[index], want[index])
					}
				}
			}

			// A chain that is not precalculated keeps the generic interface path.
			voi, err := lut.CreateValidatedVOILUT(lut.VOILUTFunctionLinear, tt.center, tt.width)
			if err != nil {
				t.Fatalf("CreateValidatedVOILUT() error = %v", err)
			}
			composite := lut.NewCompositeLUT()
			composite.Add(modality)
			composite.Add(voi)
			got, err := mapSamplesTo8bit(pd, composite, true)
			if err != nil {
				t.Fatalf("mapSamplesTo8bit() error = %v", err)
			}
			want := genericMapTo8bit(pd, composite, true)
			for index := range want {
				if !bytes.Equal(got[index], want[index]) {
					t.Fatalf("generic transform: frame %d = %v, want %v", index, got[index], want[index])
				}
			}
		})
	}
}

func TestMinMaxAndPaddingMaskTypedPaths(t *testing.T) {
	tests := []struct {
		name          string
		info          Info
		frame         []byte
		padding       int32
		wantMin       float64
		wantMax       float64
		wantMinNoPad  float64
		wantMaxNoPad  float64
		wantPaddingIs []bool
	}{
		{
			name: "8-bit unsigned",
			info: Info{
				Width: 4, Height: 1, NumberOfFrames: 1,
				BitsAllocated: 8, BitsStored: 8, HighBit: 7,
				SamplesPerPixel: 1, PixelRepresentation: pixel.UnsignedPixels,
				PlanarConfiguration:       pixel.InterleavedPlanar,
				PhotometricInterpretation: pixel.Monochrome2,
			},
			frame:         []byte{0, 5, 100, 255},
			padding:       255,
			wantMin:       0,
			wantMax:       100,
			wantMinNoPad:  0,
			wantMaxNoPad:  255,
			wantPaddingIs: []bool{false, false, false, true},
		},
		{
			name: "16-bit signed",
			info: Info{
				Width: 4, Height: 1, NumberOfFrames: 1,
				BitsAllocated: 16, BitsStored: 16, HighBit: 15,
				SamplesPerPixel: 1, PixelRepresentation: pixel.SignedPixels,
				PlanarConfiguration:       pixel.InterleavedPlanar,
				PhotometricInterpretation: pixel.Monochrome2,
			},
			frame:         littleEndianUint16s(0xFC18, 0, 1000, 0x7FFF),
			padding:       -1000,
			wantMin:       0,
			wantMax:       32767,
			wantMinNoPad:  -1000,
			wantMaxNoPad:  32767,
			wantPaddingIs: []bool{true, false, false, false},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.info.PixelPaddingValue = &tt.padding
			pd, err := NewFromBytes(&tt.info, tt.frame)
			if err != nil {
				t.Fatalf("NewFromBytes() error = %v", err)
			}

			minimum, maximum, err := pd.MinMax(true)
			if err != nil {
				t.Fatalf("MinMax(true) error = %v", err)
			}
			if minimum != tt.wantMin || maximum != tt.wantMax {
				t.Fatalf("MinMax(true) = (%v, %v), want (%v, %v)", minimum, maximum, tt.wantMin, tt.wantMax)
			}
			minimum, maximum, err = pd.MinMax(false)
			if err != nil {
				t.Fatalf("MinMax(false) error = %v", err)
			}
			if minimum != tt.wantMinNoPad || maximum != tt.wantMaxNoPad {
				t.Fatalf("MinMax(false) = (%v, %v), want (%v, %v)",
					minimum, maximum, tt.wantMinNoPad, tt.wantMaxNoPad)
			}

			mask, err := pd.PaddingMask(0)
			if err != nil {
				t.Fatalf("PaddingMask(0) error = %v", err)
			}
			if len(mask) != len(tt.wantPaddingIs) {
				t.Fatalf("PaddingMask(0) has %d entries, want %d", len(mask), len(tt.wantPaddingIs))
			}
			for index := range mask {
				if mask[index] != tt.wantPaddingIs[index] {
					t.Fatalf("PaddingMask(0) = %v, want %v", mask, tt.wantPaddingIs)
				}
			}
		})
	}
}

func TestAddFrameOwnedMatchesAddFrame(t *testing.T) {
	info := &Info{
		Width: 2, Height: 1, NumberOfFrames: 1,
		BitsAllocated: 8, BitsStored: 8, HighBit: 7,
		SamplesPerPixel: 1, PixelRepresentation: pixel.UnsignedPixels,
		PlanarConfiguration:       pixel.InterleavedPlanar,
		PhotometricInterpretation: pixel.Monochrome2,
	}
	owned, err := New(info)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	// AddFrameOwned trims an oversized frame to the expected size.
	if err := owned.AddFrameOwned([]byte{1, 2, 99}); err != nil {
		t.Fatalf("AddFrameOwned() error = %v", err)
	}
	if err := owned.AddFrameOwned([]byte{3}); err == nil {
		t.Fatal("AddFrameOwned() accepted a frame that is too small")
	}
	if owned.FrameCount() != 1 || owned.Info.NumberOfFrames != 1 {
		t.Fatalf("FrameCount() = %d, NumberOfFrames = %d, want 1 and 1",
			owned.FrameCount(), owned.Info.NumberOfFrames)
	}
	frame, err := owned.FrameView(0)
	if err != nil {
		t.Fatalf("FrameView(0) error = %v", err)
	}
	if !bytes.Equal(frame, []byte{1, 2}) {
		t.Fatalf("frame = %v, want [1 2]", frame)
	}
}
