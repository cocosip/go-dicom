// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package pixeldata

import (
	"context"
	"encoding/binary"

	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/imaging/pixel"
	"github.com/cocosip/go-dicom/pkg/io/endian"
)

const contextCopyChunkSize = 64 * 1024

func copyWithContext(ctx context.Context, destination, source []byte) error {
	for offset := 0; offset < len(source); offset += contextCopyChunkSize {
		if err := ctx.Err(); err != nil {
			return err
		}
		end := min(offset+contextCopyChunkSize, len(source))
		copy(destination[offset:end], source[offset:end])
	}
	return ctx.Err()
}

// decodePixelSampleLE decodes a single pixel sample from data at the given byte offset.
// BitsAllocated values of 8, 16, 24, and 32 are supported.
func decodePixelSampleLE(data []byte, offset int, info *Info) (int64, bool) {
	if info == nil {
		return 0, false
	}
	if info.BitsAllocated == 1 {
		if offset < 0 || offset >= len(data)*8 {
			return 0, false
		}
		if data[offset/8]&(1<<uint(offset%8)) == 0 {
			return 0, true
		}
		if info.PixelRepresentation == pixel.SignedPixels {
			return -1, true
		}
		return 1, true
	}
	bytesPerSample := info.BytesAllocated()
	if offset < 0 || offset+bytesPerSample > len(data) {
		return 0, false
	}

	var raw uint32
	switch bytesPerSample {
	case 1:
		raw = uint32(data[offset])
	case 2:
		raw = uint32(binary.LittleEndian.Uint16(data[offset:]))
	case 3:
		raw = uint32(data[offset]) | uint32(data[offset+1])<<8 | uint32(data[offset+2])<<16
	case 4:
		raw = binary.LittleEndian.Uint32(data[offset:])
	default:
		return 0, false
	}

	bitsStored := info.BitsStored
	if bitsStored == 0 || bitsStored > info.BitsAllocated {
		bitsStored = info.BitsAllocated
	}
	highBit := info.HighBit
	if highBit+1 < bitsStored {
		highBit = bitsStored - 1
	}
	shift := int(highBit + 1 - bitsStored)
	mask := uint32(1<<bitsStored) - 1
	sample := (raw >> shift) & mask

	if info.PixelRepresentation != pixel.SignedPixels {
		return int64(sample), true
	}

	signBit := uint32(1 << (bitsStored - 1))
	if sample&signBit == 0 {
		return int64(sample), true
	}
	return int64(sample) - int64(1<<bitsStored), true
}

// preparedSamples decodes the stored-value samples of one native frame format.
// Its fields restate what decodePixelSampleLE derives per call (sample width,
// BitsStored/HighBit shift, mask, and signedness), so a loop can compute them
// once per frame instead of once per sample.
type preparedSamples struct {
	bytesPerSample int
	shift          uint
	mask           uint32
	sign           int64
}

// prepareSamples returns the decoder for info's native sample format. It
// reports false for the formats the typed loops do not cover (1-bit packed
// samples and widths other than 8, 16, 24, and 32 bits), which keep the generic
// per-sample decode path.
func prepareSamples(info *Info) (preparedSamples, bool) {
	if info == nil || info.BitsAllocated == 1 {
		return preparedSamples{}, false
	}
	bytesPerSample := info.BytesAllocated()
	if bytesPerSample != 1 && bytesPerSample != 2 && bytesPerSample != 3 && bytesPerSample != 4 {
		return preparedSamples{}, false
	}
	bitsStored := info.BitsStored
	if bitsStored == 0 || bitsStored > info.BitsAllocated {
		bitsStored = info.BitsAllocated
	}
	highBit := info.HighBit
	if highBit+1 < bitsStored {
		highBit = bitsStored - 1
	}
	decoder := preparedSamples{
		bytesPerSample: bytesPerSample,
		shift:          uint(highBit + 1 - bitsStored),
		mask:           uint32(1)<<bitsStored - 1,
	}
	if info.PixelRepresentation == pixel.SignedPixels {
		// Sign extending with (value^sign)-sign leaves the value untouched when
		// sign is zero, so unsigned samples skip the branch entirely.
		decoder.sign = int64(1) << (bitsStored - 1)
	}
	return decoder, true
}

// value returns the sample at index exactly as decodePixelSampleLE would decode
// it. Callers keep index inside frameSampleCount, so no bounds check is needed.
func (p preparedSamples) value(frame []byte, index int) int64 {
	var raw uint32
	switch p.bytesPerSample {
	case 1:
		raw = uint32(frame[index])
	case 2:
		raw = uint32(binary.LittleEndian.Uint16(frame[index*2:]))
	case 3:
		offset := index * 3
		raw = uint32(frame[offset]) | uint32(frame[offset+1])<<8 | uint32(frame[offset+2])<<16
	default:
		raw = binary.LittleEndian.Uint32(frame[index*4:])
	}
	sample := int64((raw >> p.shift) & p.mask)
	return (sample ^ p.sign) - p.sign
}

func frameSampleCount(frame []byte, info *Info) int {
	if info == nil {
		return 0
	}
	if info.BitsAllocated == 1 {
		return int(info.Width) * int(info.Height) * int(info.SamplesPerPixel)
	}
	bytesPerSample := info.BytesAllocated()
	if bytesPerSample <= 0 {
		return 0
	}
	return len(frame) / bytesPerSample
}

func pixelPaddingRange(info *Info) (minimum, maximum int64, ok bool) {
	if info == nil || info.PixelPaddingValue == nil {
		return 0, 0, false
	}
	minimum = int64(*info.PixelPaddingValue)
	maximum = minimum
	if info.PixelPaddingRangeLimit != nil {
		maximum = int64(*info.PixelPaddingRangeLimit)
	}
	if minimum > maximum {
		minimum, maximum = maximum, minimum
	}
	return minimum, maximum, true
}

func sampleOffset(index int, info *Info) int {
	if info != nil && info.BitsAllocated == 1 {
		return index
	}
	if info == nil {
		return 0
	}
	return index * info.BytesAllocated()
}

func swapPixelDataBytes(data []byte, info *Info) []byte {
	if info == nil {
		return data
	}
	// OB is an unordered byte stream (PS3.5 6.2): there is no word structure to
	// convert. OW is a stream of 16-bit words regardless of the native sample
	// width those words represent.
	if info.VRCode == "OB" {
		return data
	}
	out := make([]byte, len(data))
	copy(out, data)
	if info.BytesAllocated() == 4 {
		// A 32-bit sample occupies two OW words; swapping must reverse the whole
		// sample so its numeric value is preserved across byte orders.
		for offset := 0; offset+3 < len(out); offset += 4 {
			out[offset], out[offset+3] = out[offset+3], out[offset]
			out[offset+1], out[offset+2] = out[offset+2], out[offset+1]
		}
		return out
	}
	if info.BytesAllocated() == 3 {
		// A 24-bit sample spans one and a half OW words, so swapping word pairs
		// would scramble it; reverse each 3-byte sample instead.
		for offset := 0; offset+2 < len(out); offset += 3 {
			out[offset], out[offset+2] = out[offset+2], out[offset]
		}
		return out
	}
	// 1 and 2 byte samples live in OW words, so every word is swapped.
	for offset := 0; offset+1 < len(out); offset += 2 {
		out[offset], out[offset+1] = out[offset+1], out[offset]
	}
	return out
}

// pixelDataNeedsByteSwap reports whether native Pixel Data is encoded in a
// byte order different from the library's internal little-endian form.
// Some transfer syntaxes keep dataset encoding little-endian while declaring
// big-endian pixel words (for example GE's private syntax), so Endian alone is
// not sufficient here.
func pixelDataNeedsByteSwap(info *Info) bool {
	if info == nil {
		return false
	}
	// OB Pixel Data is transferred as a byte stream and has no byte order to
	// convert, whatever Bits Allocated says (PS3.5 8.1.1).
	if info.VRCode == "OB" {
		return false
	}
	syntax, err := transfer.Parse(info.TransferSyntaxUID)
	if err == nil {
		return syntax.Endian() == endian.Big || syntax.SwapPixelData()
	}
	return info.TransferSyntaxUID == transfer.ExplicitVRBigEndian.UID().UID() ||
		info.TransferSyntaxUID == transfer.ImplicitVRBigEndian.UID().UID() ||
		info.TransferSyntaxUID == transfer.GEPrivateImplicitVRBigEndian.UID().UID()
}

func clampByte(value int) byte {
	if value < 0 {
		return 0
	}
	if value > 255 {
		return 255
	}
	return byte(value)
}
