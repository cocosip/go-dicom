// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package pixeldata

import (
	"context"
	"encoding/binary"

	"github.com/cocosip/go-dicom/pkg/dicom/pixel"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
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
	// width those words represent (PS3.5 6.2, fo-dicom DicomReader/DicomWriter).
	if info.VRCode == "OB" {
		return data
	}
	out := make([]byte, len(data))
	copy(out, data)
	swapWordsInPlace(out)
	return out
}

// swapWordsInPlace exchanges each complete 16-bit OW word. OW is a stream of
// 16-bit words independent of Bits Allocated: 24- and 32-bit samples are
// grouped from words that are exchanged pairwise.
func swapWordsInPlace(data []byte) {
	const evenBytes = 0x00FF00FF00FF00FF
	offset := 0
	for ; offset+8 <= len(data); offset += 8 {
		// Swap the two bytes of each 16-bit word in a full 64-bit chunk. Using
		// the explicit LittleEndian codec keeps the byte manipulation safe for
		// any alignment on every architecture without unsafe.
		word := binary.LittleEndian.Uint64(data[offset:])
		swapped := ((word & evenBytes) << 8) | ((word >> 8) & evenBytes)
		binary.LittleEndian.PutUint64(data[offset:], swapped)
	}
	for ; offset+1 < len(data); offset += 2 {
		data[offset], data[offset+1] = data[offset+1], data[offset]
	}
}

// swapSamplesInPlace reverses the byte order of each whole logical sample of
// width bytesPerSample. The frame-level NativeCodec swaps whole samples rather
// than 16-bit OW words, so normalizing its output back to internal little-endian
// frames must use the same sample width.
func swapSamplesInPlace(data []byte, bytesPerSample int) {
	if bytesPerSample <= 1 {
		return
	}
	for offset := 0; offset+bytesPerSample <= len(data); offset += bytesPerSample {
		for i, j := offset, offset+bytesPerSample-1; i < j; i, j = i+1, j-1 {
			data[i], data[j] = data[j], data[i]
		}
	}
}

// swapEffectivePixelDataBytes swaps native Pixel Data using its effective VR.
// A native OB element with Bits Allocated above 8 is a mislabeled OW stream
// (PS3.5 8.2), so its words follow the transfer syntax byte order even though
// swapPixelDataBytes leaves raw OB bytes untouched.
func swapEffectivePixelDataBytes(data []byte, info *Info) []byte {
	if info == nil || nativePixelDataVR(info) != "OW" {
		return data
	}
	effective := *info
	effective.VRCode = "OW"
	return swapPixelDataBytes(data, &effective)
}

// swapEffectivePixelDataBytesInPlace swaps native Pixel Data using its
// effective VR without allocating. Callers must own data.
func swapEffectivePixelDataBytesInPlace(data []byte, info *Info) {
	if info == nil || nativePixelDataVR(info) != "OW" {
		return
	}
	swapWordsInPlace(data)
}

// pixelDataNeedsByteSwap reports whether native Pixel Data with info's
// effective VR is encoded in big-endian pixel word order. A mislabeled OB with
// Bits Allocated above 8 is read as OW, while genuine OB Pixel Data is an
// unordered byte stream (PS3.5 8.1.1).
func pixelDataNeedsByteSwap(info *Info) bool {
	if info == nil || nativePixelDataVR(info) != "OW" {
		return false
	}
	return pixelDataByteOrder(info.TransferSyntaxUID) == binary.BigEndian
}

// pixelDataByteOrder returns the byte order of native Pixel Data words under
// the given transfer syntax. Some transfer syntaxes keep dataset encoding
// little-endian while declaring big-endian pixel words (GE's private syntax),
// so dataset Endian alone is not sufficient.
func pixelDataByteOrder(transferSyntaxUID string) binary.ByteOrder {
	if syntax, err := transfer.Parse(transferSyntaxUID); err == nil {
		return syntax.PixelDataByteOrder()
	}
	switch transferSyntaxUID {
	case transfer.ExplicitVRBigEndian.UID().UID(),
		transfer.ImplicitVRBigEndian.UID().UID(),
		transfer.GEPrivateImplicitVRBigEndian.UID().UID():
		return binary.BigEndian
	default:
		return binary.LittleEndian
	}
}

// transferSyntaxIsExplicitVR reports whether the syntax encodes explicit VRs.
// Unknown or empty UIDs default to explicit VR like the previous behavior.
func transferSyntaxIsExplicitVR(transferSyntaxUID string) bool {
	if syntax, err := transfer.Parse(transferSyntaxUID); err == nil {
		return syntax.IsExplicitVR()
	}
	switch transferSyntaxUID {
	case transfer.ImplicitVRLittleEndian.UID().UID(),
		transfer.ImplicitVRBigEndian.UID().UID(),
		transfer.GEPrivateImplicitVRBigEndian.UID().UID():
		return false
	default:
		return true
	}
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
