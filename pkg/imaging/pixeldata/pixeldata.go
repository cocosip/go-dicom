// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package pixeldata

import (
	"context"
	"encoding/binary"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"

	"github.com/cocosip/go-dicom/pkg/dicom/codec"
	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/dicomlut"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/encapsulated"
	"github.com/cocosip/go-dicom/pkg/dicom/pixel"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/imaging/colorconv"
	"github.com/cocosip/go-dicom/pkg/imaging/lut"
	"github.com/cocosip/go-dicom/pkg/io/buffer"
	"github.com/cocosip/go-dicom/pkg/logging"
)

// Info contains metadata about DICOM pixel data.
type Info struct {
	// Image dimensions
	Width  uint16
	Height uint16

	// Number of frames (1 for single frame)
	NumberOfFrames int

	// Bit depth information
	BitsAllocated uint16
	BitsStored    uint16
	HighBit       uint16

	// Sampling information
	SamplesPerPixel uint16

	// Pixel representation
	PixelRepresentation pixel.Representation

	// Planar configuration
	PlanarConfiguration pixel.PlanarConfiguration

	// Photometric interpretation
	PhotometricInterpretation *pixel.PhotometricInterpretation

	// VR code for pixel data (OB/OW) and whether encapsulated
	VRCode       string
	Encapsulated bool

	// Transfer syntax UID
	TransferSyntaxUID string

	// Lossy compression information
	IsLossy                bool
	LossyCompressionMethod string
	LossyCompressionRatio  float64

	// Pixel padding (optional)
	PixelPaddingValue      *int32
	PixelPaddingRangeLimit *int32
}

// clone returns a copy of info. Pointers are shared because the referenced
// photometric interpretation and pixel padding values are immutable.
func (info *Info) clone() *Info {
	if info == nil {
		return nil
	}
	clone := *info
	return &clone
}

// BytesAllocated returns the number of bytes allocated per pixel sample.
func (info *Info) BytesAllocated() int {
	return int((info.BitsAllocated-1)/8 + 1)
}

// UncompressedFrameSize calculates the uncompressed size of a single frame in bytes.
//
// Native YBR_FULL_422 and YBR_PARTIAL_422 rows pack two luma samples followed by
// one CB/CR pair, so the frame size is Rows*Columns*2*bytes (PS3.3 C.7.6.3.1.2,
// note 2). This is the encoded size; colour conversion routines may additionally
// require an even number of samples.
func (info *Info) UncompressedFrameSize() int {
	if info.BitsAllocated == 1 {
		// Bit-packed samples: all samples of every pixel share one continuous
		// bit stream, so multi-sample pixels consume SamplesPerPixel bits each.
		samples := int(info.Width) * int(info.Height) * int(info.SamplesPerPixel)
		return (samples-1)/8 + 1
	}

	if info.PhotometricInterpretation != nil &&
		(info.PhotometricInterpretation.Value == pixel.YbrFull422.Value ||
			info.PhotometricInterpretation.Value == pixel.YbrPartial422.Value) {
		// Native 4:2:2 packs two pixels into 2*bytes: Y1, Y2, CB, CR.
		return info.BytesAllocated() * 2 * int(info.Width) * int(info.Height)
	}

	return info.BytesAllocated() * int(info.SamplesPerPixel) * int(info.Width) * int(info.Height)
}

// TotalUncompressedSize returns the total size of all frames uncompressed.
func (info *Info) TotalUncompressedSize() int {
	return info.UncompressedFrameSize() * info.NumberOfFrames
}

// FrameInfo returns the codec-facing pixel format described by info. It is the
// single mapping from the DICOM metadata in Info to the frame contract, so
// readers, writers and codecs cannot disagree about the pixel format.
func (info *Info) FrameInfo() codec.FrameInfo {
	if info == nil {
		return codec.FrameInfo{}
	}
	var photometric pixel.PhotometricInterpretation
	if info.PhotometricInterpretation != nil {
		photometric = *info.PhotometricInterpretation
	}
	return codec.FrameInfo{
		Width:                     info.Width,
		Height:                    info.Height,
		BitDepth:                  *pixel.NewBitDepth(info.BitsAllocated, info.BitsStored, info.HighBit, info.PixelRepresentation.IsSigned()),
		SamplesPerPixel:           info.SamplesPerPixel,
		PixelRepresentation:       info.PixelRepresentation,
		PlanarConfiguration:       info.PlanarConfiguration,
		PhotometricInterpretation: photometric,
	}
}

// Validate checks if the pixel data info is valid.
func (info *Info) Validate() error {
	if info == nil {
		return fmt.Errorf("pixel data info must not be nil")
	}
	if err := info.FrameInfo().Validate(); err != nil {
		return err
	}
	if info.NumberOfFrames < 1 {
		return fmt.Errorf("number of frames must be at least 1")
	}
	if info.VRCode != "" && info.VRCode != "OB" && info.VRCode != "OW" {
		return fmt.Errorf("pixel data VR must be OB or OW, got %q", info.VRCode)
	}
	if info.PixelPaddingRangeLimit != nil && info.PixelPaddingValue == nil {
		return fmt.Errorf("pixel padding range limit requires pixel padding value")
	}
	if info.PhotometricInterpretation != nil && !info.Encapsulated {
		value := info.PhotometricInterpretation.Value
		switch value {
		case pixel.YbrRct.Value, pixel.YbrIct.Value, pixel.YbrPartial420.Value:
			// PS3.5 8.2: these photometric interpretations are not encodable in
			// native (uncompressed) Pixel Data.
			return fmt.Errorf("%s is not permitted for native Pixel Data", value)
		case pixel.YbrFull422.Value, pixel.YbrPartial422.Value:
			// PS3.3 Table C.7-11c: native 4:2:2 packs pixel pairs, so Columns
			// must be an even number and the samples are 8 bits wide.
			if info.Width%2 != 0 {
				return fmt.Errorf("native %s requires an even number of columns, got %d", value, info.Width)
			}
			if info.BitsAllocated != 8 {
				return fmt.Errorf("native %s requires Bits Allocated 8, got %d", value, info.BitsAllocated)
			}
		}
	}

	return nil
}

// Data manages DICOM pixel data with support for multiple frames and codecs.
type Data struct {
	Info             *Info
	frames           [][]byte // Per-frame data (uncompressed for native; compressed for encapsulated)
	basicOffsetTable []uint32 // BOT for encapsulated data
}

var (
	_ codec.FrameSource = (*Data)(nil)
	_ codec.FrameSink   = (*Data)(nil)
)

// maxFramePreallocation caps the slice header reservation made for the declared
// frame count. Number of Frames is read straight from the data set and PS3.3
// C.7.6.6.1.1 places no upper bound on it, so reserving the declared count
// verbatim lets a few header bytes ask for tens of gigabytes before any pixel
// byte is validated.
const maxFramePreallocation = 1024

// New creates a new Data instance.
func New(info *Info) (*Data, error) {
	if info == nil {
		return nil, fmt.Errorf("pixel data info must not be nil")
	}
	if err := info.Validate(); err != nil {
		return nil, fmt.Errorf("invalid pixel data info: %w", err)
	}

	capacity := info.NumberOfFrames
	if capacity > maxFramePreallocation {
		capacity = maxFramePreallocation
	}

	return &Data{
		Info:             info,
		frames:           make([][]byte, 0, capacity),
		basicOffsetTable: nil,
	}, nil
}

// NewFromBytes creates Data from raw pixel bytes.
// The data is assumed to contain all frames concatenated.
func NewFromBytes(info *Info, data []byte) (*Data, error) {
	return newFromBytes(info, data, false)
}

// newFromBytes creates Data from raw pixel bytes. When normalized is true the
// bytes are already in the internal little-endian sample order and must not be
// byte-swapped again.
func newFromBytes(info *Info, data []byte, normalized bool) (*Data, error) {
	if info == nil {
		return nil, fmt.Errorf("pixel data info must not be nil")
	}
	ownedInfo := *info
	ownedInfo.Encapsulated = false
	if ownedInfo.VRCode == "" {
		ownedInfo.VRCode = nativePixelDataVR(&ownedInfo)
	}
	pd, err := New(&ownedInfo)
	if err != nil {
		return nil, err
	}
	if !normalized && pixelDataNeedsByteSwap(&ownedInfo) {
		data = swapEffectivePixelDataBytes(data, &ownedInfo)
	}
	expectedNative := nativeDataExpectedSize(&ownedInfo)
	if nativePixelDataVR(&ownedInfo) == "OW" && expectedNative%2 == 1 &&
		len(data) == expectedNative+1 {
		// Odd-size logical OW streams (including 1-bit/8-bit and odd 24-bit
		// samples) carry one even-length padding byte on the wire. Keep it out
		// of the logical sample buffers; ToElement re-applies it once.
		data = data[:len(data)-1]
	}
	frameSize := ownedInfo.UncompressedFrameSize()
	if err := validateNativeDataLength(&ownedInfo, len(data)); err != nil {
		return nil, err
	}

	// Split data into frames. Native 1-bit frames share one continuous bit stream
	// in DICOM, so unpack their bits into independently addressable frame buffers.
	for i := 0; i < ownedInfo.NumberOfFrames; i++ {
		frameData := make([]byte, frameSize)
		if ownedInfo.BitsAllocated == 1 {
			samplesPerFrame := int(ownedInfo.Width) * int(ownedInfo.Height) * int(ownedInfo.SamplesPerPixel)
			for sample := 0; sample < samplesPerFrame; sample++ {
				bit := i*samplesPerFrame + sample
				if data[bit/8]&(1<<uint(bit%8)) != 0 {
					frameData[sample/8] |= 1 << uint(sample%8)
				}
			}
		} else {
			start := i * frameSize
			end := start + frameSize
			copy(frameData, data[start:end])
		}
		pd.frames = append(pd.frames, frameData)
	}

	return pd, nil
}

// nativeDataExpectedSize returns the byte length of native Pixel Data for
// info's frame count.
func nativeDataExpectedSize(info *Info) int {
	if info.BitsAllocated == 1 {
		totalSamples := int(info.Width) * int(info.Height) * int(info.SamplesPerPixel) * info.NumberOfFrames
		return (totalSamples + 7) / 8
	}
	return info.UncompressedFrameSize() * info.NumberOfFrames
}

// validateNativeDataLength accepts the exact native Pixel Data size and the one
// even-length padding byte allowed by PS3.5 7.1.1. A longer buffer is rejected
// because its tail would otherwise be silently discarded.
func validateNativeDataLength(info *Info, length int) error {
	expected := nativeDataExpectedSize(info)
	if length < expected {
		return fmt.Errorf("insufficient data: got %d bytes, expected at least %d bytes", length, expected)
	}
	if length > expected {
		if expected%2 == 1 && length == expected+1 {
			return nil
		}
		if expected%2 == 1 {
			return fmt.Errorf("pixel data has %d bytes, expected %d or %d (one even-length padding byte)",
				length, expected, expected+1)
		}
		return fmt.Errorf("pixel data has %d bytes, expected %d", length, expected)
	}
	return nil
}

// Frame returns an independently owned copy of the specified frame (0-indexed).
func (pd *Data) Frame(ctx context.Context, frameIndex int) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if frameIndex < 0 || frameIndex >= len(pd.frames) {
		return nil, fmt.Errorf("frame index %d out of range [0, %d)", frameIndex, len(pd.frames))
	}
	frame := make([]byte, len(pd.frames[frameIndex]))
	if err := copyWithContext(ctx, frame, pd.frames[frameIndex]); err != nil {
		return nil, err
	}
	return frame, nil
}

// FrameView returns a read-only view of the specified frame (0-indexed).
//
// The returned slice aliases the Data's own frame buffer and stays valid only
// while the caller holds the Data it came from; rendering relies on that to
// avoid copying every frame it reads. Callers must not modify the bytes. Use
// Frame for an independently owned copy.
func (pd *Data) FrameView(frameIndex int) ([]byte, error) {
	if pd == nil {
		return nil, fmt.Errorf("pixel data is nil")
	}
	if frameIndex < 0 || frameIndex >= len(pd.frames) {
		return nil, fmt.Errorf("frame index %d out of range [0, %d)", frameIndex, len(pd.frames))
	}
	return pd.frames[frameIndex], nil
}

// Sample returns one decoded native pixel sample. Coordinates and frame and
// sample indexes are zero-based. Encapsulated data must be decoded first.
func (pd *Data) Sample(frame, x, y, sample int) (int64, error) {
	if pd == nil || pd.Info == nil {
		return 0, fmt.Errorf("pixel data info is nil")
	}
	if pd.Info.Encapsulated {
		return 0, fmt.Errorf("cannot read a scalar sample from encapsulated pixel data")
	}
	if frame < 0 || frame >= len(pd.frames) {
		return 0, fmt.Errorf("frame index %d out of range [0, %d)", frame, len(pd.frames))
	}
	if x < 0 || x >= int(pd.Info.Width) {
		return 0, fmt.Errorf("x coordinate %d out of range [0, %d)", x, pd.Info.Width)
	}
	if y < 0 || y >= int(pd.Info.Height) {
		return 0, fmt.Errorf("y coordinate %d out of range [0, %d)", y, pd.Info.Height)
	}
	if sample < 0 || sample >= int(pd.Info.SamplesPerPixel) {
		return 0, fmt.Errorf("sample index %d out of range [0, %d)", sample, pd.Info.SamplesPerPixel)
	}

	pixelIndex := y*int(pd.Info.Width) + x
	sampleIndex := pixelIndex*int(pd.Info.SamplesPerPixel) + sample
	if pd.Info.PlanarConfiguration == pixel.PlanarPlanar && pd.Info.SamplesPerPixel > 1 {
		sampleIndex = sample*int(pd.Info.Width)*int(pd.Info.Height) + pixelIndex
	}
	offset := sampleIndex * pd.Info.BytesAllocated()
	if pd.Info.BitsAllocated == 1 {
		offset = sampleIndex
	}
	value, ok := decodePixelSampleLE(pd.frames[frame], offset, pd.Info)
	if !ok {
		return 0, fmt.Errorf("cannot decode sample at byte offset %d with BitsAllocated=%d", offset, pd.Info.BitsAllocated)
	}
	return value, nil
}

// IsPaddingSample reports whether value is inside the inclusive DICOM pixel
// padding interval. A reversed Pixel Padding Range Limit is normalized.
func (pd *Data) IsPaddingSample(value int64) bool {
	if pd == nil {
		return false
	}
	minimum, maximum, ok := pixelPaddingRange(pd.Info)
	if !ok {
		return false
	}
	return value >= minimum && value <= maximum
}

// PaddingMask returns one entry per pixel of the frame, true when the stored
// sample lies inside the inclusive Pixel Padding range. Encapsulated data must
// be decoded first and the Data must carry a Pixel Padding Value.
func (pd *Data) PaddingMask(frameIndex int) ([]bool, error) {
	if pd == nil || pd.Info == nil {
		return nil, fmt.Errorf("pixel data info is nil")
	}
	if pd.Info.Encapsulated {
		return nil, fmt.Errorf("cannot read a padding mask from encapsulated pixel data")
	}
	minimum, maximum, ok := pixelPaddingRange(pd.Info)
	if !ok {
		return nil, fmt.Errorf("no Pixel Padding Value present")
	}
	if frameIndex < 0 || frameIndex >= len(pd.frames) {
		return nil, fmt.Errorf("frame index %d out of range [0, %d)", frameIndex, len(pd.frames))
	}

	frame := pd.frames[frameIndex]
	mask := make([]bool, frameSampleCount(frame, pd.Info))
	if decoder, typed := prepareSamples(pd.Info); typed {
		for index := range mask {
			value := decoder.value(frame, index)
			mask[index] = value >= minimum && value <= maximum
		}
		return mask, nil
	}

	bytesPerSample := pd.Info.BytesAllocated()
	for index := range mask {
		offset := sampleOffset(index, pd.Info)
		if pd.Info.BitsAllocated != 1 && offset+bytesPerSample > len(frame) {
			break
		}
		value, decoded := decodePixelSampleLE(frame, offset, pd.Info)
		if !decoded {
			continue
		}
		mask[index] = value >= minimum && value <= maximum
	}
	return mask, nil
}

// ForEachStoredSample calls visit for every stored sample of a native frame in
// row-major order, with x increasing fastest and (x, y) naming the pixel. The
// sample format is derived once per frame, so per-pixel loops avoid the
// per-call validation and format derivation of Sample.
//
// It serves single-sample frames (grayscale and palette) and reports an error
// for Samples per Pixel greater than one. There a sample index cannot name a
// pixel: the sample order depends on Planar Configuration (PS3.3 C.7.6.3.1.3),
// so a per-sample callback would hand out coordinates that look valid and are
// not. Color frames are converted as colors, not as samples, by the colorconv
// pipeline, which takes Planar Configuration into account: interleaved and
// planar RGB/YBR_FULL are supported, and YBR_FULL_422 is defined interleaved
// only. Encapsulated data must be decoded first.
func (pd *Data) ForEachStoredSample(frameIndex int, visit func(x, y int, value int64)) error {
	if pd == nil || pd.Info == nil {
		return fmt.Errorf("pixel data info is nil")
	}
	if pd.Info.Encapsulated {
		return fmt.Errorf("cannot read stored samples of encapsulated pixel data; decode it first")
	}
	if pd.Info.SamplesPerPixel != 1 {
		return fmt.Errorf(
			"stored sample iteration requires one sample per pixel (grayscale or palette), got %d; convert color frames with the color conversion pipeline",
			pd.Info.SamplesPerPixel)
	}
	if frameIndex < 0 || frameIndex >= len(pd.frames) {
		return fmt.Errorf("frame index %d out of range [0, %d)", frameIndex, len(pd.frames))
	}
	width := int(pd.Info.Width)
	if width <= 0 {
		return fmt.Errorf("pixel data has no width")
	}

	frame := pd.frames[frameIndex]
	count := frameSampleCount(frame, pd.Info)
	decoder, typed := prepareSamples(pd.Info)
	bytesPerSample := pd.Info.BytesAllocated()
	for index := 0; index < count; index++ {
		var value int64
		if typed {
			value = decoder.value(frame, index)
		} else {
			offset := sampleOffset(index, pd.Info)
			if pd.Info.BitsAllocated != 1 && offset+bytesPerSample > len(frame) {
				break
			}
			decoded, ok := decodePixelSampleLE(frame, offset, pd.Info)
			if !ok {
				continue
			}
			value = decoded
		}
		visit(index%width, index/width, value)
	}
	return nil
}

// CalculateOptimalWindow computes optimal window center/width from pixel data
// by sampling pixel values and finding min/max range
func (pd *Data) CalculateOptimalWindow() (center, width float64) {
	if len(pd.frames) == 0 {
		return 0, 256 // Default fallback
	}

	// Sample first frame for window calculation
	pixelData := pd.frames[0]
	bytesPerPixel := pd.Info.BytesAllocated()
	pixelCount := frameSampleCount(pixelData, pd.Info)

	if pixelCount == 0 {
		return 0, 256
	}

	// Sample pixels (use every Nth pixel for speed, but at least 1000 samples)
	step := pixelCount / 1000
	if step < 1 {
		step = 1
	}

	var minVal, maxVal float64
	firstPixel := true

	for i := 0; i < pixelCount; i += step {
		pixelIndex := sampleOffset(i, pd.Info)
		if pd.Info.BitsAllocated != 1 && pixelIndex+bytesPerPixel > len(pixelData) {
			break
		}

		val, ok := decodePixelSampleLE(pixelData, pixelIndex, pd.Info)
		if !ok {
			continue
		}
		pixelValue := float64(val)

		if firstPixel {
			minVal = pixelValue
			maxVal = pixelValue
			firstPixel = false
		} else {
			if pixelValue < minVal {
				minVal = pixelValue
			}
			if pixelValue > maxVal {
				maxVal = pixelValue
			}
		}
	}

	// Calculate window center and width from min/max
	center = (minVal + maxVal) / 2
	width = maxVal - minVal

	// Ensure reasonable minimum width
	if width < 1 {
		width = 1
	}

	return center, width
}

// AddFrame appends a new frame to the pixel data.
func (pd *Data) AddFrame(ctx context.Context, frameData []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// For encapsulated (compressed) data, frames can be any size
	// For uncompressed data, validate the frame size
	if !pd.Info.Encapsulated {
		expectedSize := pd.Info.UncompressedFrameSize()
		if len(frameData) < expectedSize {
			return fmt.Errorf("frame data too small: got %d bytes, expected %d bytes",
				len(frameData), expectedSize)
		}

		// Copy the frame data (trim to expected size)
		frame := make([]byte, expectedSize)
		if err := copyWithContext(ctx, frame, frameData[:expectedSize]); err != nil {
			return err
		}
		pd.frames = append(pd.frames, frame)
	} else {
		if len(frameData) == 0 {
			return fmt.Errorf("encapsulated frame data must not be empty")
		}
		// For encapsulated data, just copy the entire frame as-is
		frame := make([]byte, len(frameData))
		if err := copyWithContext(ctx, frame, frameData); err != nil {
			return err
		}
		pd.frames = append(pd.frames, frame)
	}

	// Update frame count
	pd.Info.NumberOfFrames = len(pd.frames)

	return nil
}

// AddFrameOwned appends frameData as a new frame without copying it, so a
// producer that already allocated the frame can hand it over instead of paying
// AddFrame's copy.
//
// The Data takes ownership of frameData: the caller must not read-modify-write
// or reuse it afterwards. Frame size validation is identical to AddFrame; an
// uncompressed frame is trimmed to its expected size.
func (pd *Data) AddFrameOwned(frameData []byte) error {
	if pd == nil || pd.Info == nil {
		return fmt.Errorf("pixel data info is nil")
	}
	if !pd.Info.Encapsulated {
		expectedSize := pd.Info.UncompressedFrameSize()
		if len(frameData) < expectedSize {
			return fmt.Errorf("frame data too small: got %d bytes, expected %d bytes",
				len(frameData), expectedSize)
		}
		// Cap the capacity so a later append to this frame cannot write into the
		// remainder of the caller's buffer.
		pd.frames = append(pd.frames, frameData[:expectedSize:expectedSize])
	} else {
		if len(frameData) == 0 {
			return fmt.Errorf("encapsulated frame data must not be empty")
		}
		pd.frames = append(pd.frames, frameData)
	}

	pd.Info.NumberOfFrames = len(pd.frames)

	return nil
}

// AllFrames returns all pixel data as a single byte slice.
func (pd *Data) AllFrames() []byte {
	if pd == nil {
		return nil
	}
	totalSize := 0
	for _, frame := range pd.frames {
		totalSize += len(frame)
	}
	result := make([]byte, totalSize)

	offset := 0
	for _, frame := range pd.frames {
		copy(result[offset:], frame)
		offset += len(frame)
	}

	return result
}

// FrameCount returns the number of frames in the pixel data.
func (pd *Data) FrameCount() int {
	return len(pd.frames)
}

// Clone returns an independent copy of the pixel metadata, frames, and offset table.
func (pd *Data) Clone() *Data {
	if pd == nil {
		return nil
	}
	clone := &Data{
		frames:           make([][]byte, len(pd.frames)),
		basicOffsetTable: append([]uint32(nil), pd.basicOffsetTable...),
	}
	if pd.Info != nil {
		info := *pd.Info
		if pd.Info.PhotometricInterpretation != nil {
			photometric := *pd.Info.PhotometricInterpretation
			info.PhotometricInterpretation = &photometric
		}
		if pd.Info.PixelPaddingValue != nil {
			padding := *pd.Info.PixelPaddingValue
			info.PixelPaddingValue = &padding
		}
		if pd.Info.PixelPaddingRangeLimit != nil {
			limit := *pd.Info.PixelPaddingRangeLimit
			info.PixelPaddingRangeLimit = &limit
		}
		clone.Info = &info
	}
	for index, frame := range pd.frames {
		clone.frames[index] = append([]byte(nil), frame...)
	}
	return clone
}

// EnsureInterleaved converts planar configuration 1 to interleaved (0) for multi-sample pixels.
// Only applies to uncompressed data; encapsulated data must be decoded first.
func (pd *Data) EnsureInterleaved() error {
	if pd.Info == nil {
		return fmt.Errorf("pixel data info is nil")
	}
	if pd.Info.Encapsulated {
		return fmt.Errorf("cannot convert planar configuration on encapsulated data")
	}
	if pd.Info.SamplesPerPixel <= 1 || pd.Info.PlanarConfiguration == 0 {
		return nil
	}

	bytesPerSample := pd.Info.BytesAllocated()
	convertedFrames := make([][]byte, len(pd.frames))
	for idx, frame := range pd.frames {
		converted, err := colorconv.PlanarToInterleaved(frame, int(pd.Info.SamplesPerPixel), bytesPerSample)
		if err != nil {
			return fmt.Errorf("frame %d planar->interleaved failed: %w", idx, err)
		}
		convertedFrames[idx] = converted
	}
	pd.frames = convertedFrames

	pd.Info.PlanarConfiguration = pixel.InterleavedPlanar
	return nil
}

// ConvertMonochrome1ToMonochrome2 inverts grayscale for MONOCHROME1 data.
// Only applies to uncompressed single-sample images.
func (pd *Data) ConvertMonochrome1ToMonochrome2() error {
	if pd.Info == nil {
		return fmt.Errorf("pixel data info is nil")
	}
	if pd.Info.Encapsulated {
		return fmt.Errorf("cannot convert photometric on encapsulated data")
	}
	if pd.Info.PhotometricInterpretation == nil || pd.Info.PhotometricInterpretation.Value != pixel.Monochrome1.Value {
		return nil
	}
	if pd.Info.SamplesPerPixel != 1 {
		return fmt.Errorf("%s expected SamplesPerPixel=1, got %d", pixel.Monochrome1.Value, pd.Info.SamplesPerPixel)
	}

	bytesPerSample := pd.Info.BytesAllocated()
	convertedFrames := make([][]byte, len(pd.frames))
	if pd.Info.BitsAllocated == 1 {
		// 1-bit samples are packed LSB-first into a continuous bit stream
		// (PS3.5 8.1.1 / A.2), so every sample bit must be complemented. Each
		// stored frame buffer starts on a byte boundary; unused high bits of the
		// final byte are padding and are cleared after the complement.
		samplesPerFrame := int(pd.Info.Width) * int(pd.Info.Height) * int(pd.Info.SamplesPerPixel)
		for fi, frame := range pd.frames {
			converted := make([]byte, len(frame))
			for i, value := range frame {
				converted[i] = ^value
			}
			if remainder := samplesPerFrame % 8; remainder != 0 && len(converted) > 0 {
				converted[len(converted)-1] &= byte(1<<uint(remainder) - 1)
			}
			convertedFrames[fi] = converted
		}
		pd.frames = convertedFrames
	} else {
		for fi, frame := range pd.frames {
			converted, err := colorconv.ConvertMono1ToMono2(frame, pd.Info.BitsStored, pd.Info.HighBit, bytesPerSample, pd.Info.PixelRepresentation == pixel.SignedPixels)
			if err != nil {
				return fmt.Errorf("frame %d mono1->mono2 failed: %w", fi, err)
			}
			convertedFrames[fi] = converted
		}
		pd.frames = convertedFrames
	}

	pd.Info.PhotometricInterpretation = pixel.Monochrome2
	invertMonochrome1Padding(pd.Info)
	return nil
}

// invertMonochrome1Padding rewrites Pixel Padding Value and Pixel Padding Range
// Limit into the inverted stored-value domain, so IsPaddingSample still matches
// after MONOCHROME1 inversion: unsigned stored values map to maxStored-v and
// signed ones to -1-v. Padding fields already hold decoded stored values, so a
// High Bit shift below Bits Allocated cancels out on both sides. Padding outside
// the invertible domain is cleared rather than left pointing at a value that no
// longer exists.
func invertMonochrome1Padding(info *Info) {
	if info == nil || info.PixelPaddingValue == nil {
		return
	}
	bitsStored := info.BitsStored
	if bitsStored == 0 || bitsStored > info.BitsAllocated {
		bitsStored = info.BitsAllocated
	}
	if bitsStored == 0 || bitsStored > 32 {
		info.PixelPaddingValue = nil
		info.PixelPaddingRangeLimit = nil
		return
	}
	signed := info.PixelRepresentation == pixel.SignedPixels
	maxStored := int64(1)<<bitsStored - 1
	minStored := int64(0)
	if signed {
		minStored = -(int64(1) << (bitsStored - 1))
		maxStored = int64(1)<<(bitsStored-1) - 1
	}
	invert := func(value int32) (int32, bool) {
		sample := int64(value)
		if sample < minStored || sample > maxStored {
			return 0, false
		}
		var inverted int64
		if signed {
			inverted = -1 - sample
		} else {
			inverted = maxStored - sample
		}
		if inverted < math.MinInt32 || inverted > math.MaxInt32 {
			return 0, false
		}
		return int32(inverted), true
	}

	value, ok := invert(*info.PixelPaddingValue)
	if !ok {
		info.PixelPaddingValue = nil
		info.PixelPaddingRangeLimit = nil
		return
	}
	info.PixelPaddingValue = &value
	if info.PixelPaddingRangeLimit == nil {
		return
	}
	limit, ok := invert(*info.PixelPaddingRangeLimit)
	if !ok {
		info.PixelPaddingValue = nil
		info.PixelPaddingRangeLimit = nil
		return
	}
	info.PixelPaddingRangeLimit = &limit
}

// ConvertYBRToRGB converts uncompressed YBR data to interleaved RGB (Photometric=RGB).
// Supports YBR_FULL, YBR_FULL_422 and YBR_PARTIAL_422. Encapsulated-only color
// spaces (YBR_RCT, YBR_ICT, YBR_PARTIAL_420) are rejected by Info.Validate for
// native data and must be converted by the codec that decodes them.
func (pd *Data) ConvertYBRToRGB() error {
	if pd.Info == nil {
		return fmt.Errorf("pixel data info is nil")
	}
	if pd.Info.Encapsulated {
		return fmt.Errorf("cannot convert photometric on encapsulated data")
	}
	if pd.Info.PhotometricInterpretation == nil {
		return fmt.Errorf("photometric interpretation missing")
	}
	if pd.Info.BitsAllocated != 8 {
		// The YBR conversion routines decode 8-bit samples only. Accepting
		// 16-bit input would silently reinterpret every other byte as a sample.
		return fmt.Errorf("YBR->RGB conversion only implemented for BitsAllocated=8, got %d", pd.Info.BitsAllocated)
	}
	switch pd.Info.PhotometricInterpretation.Value {
	case pixel.YbrFull.Value:
		if pd.Info.SamplesPerPixel != 3 {
			return fmt.Errorf("YBR_FULL expected SamplesPerPixel=3, got %d", pd.Info.SamplesPerPixel)
		}
		for i, frame := range pd.frames {
			converted, err := colorconv.ConvertYBRFullToRGB(frame)
			if err != nil {
				return fmt.Errorf("frame %d: %w", i, err)
			}
			pd.frames[i] = converted
		}
	case pixel.YbrFull422.Value:
		if pd.Info.SamplesPerPixel != 3 {
			return fmt.Errorf("YBR_FULL_422 expected SamplesPerPixel=3, got %d", pd.Info.SamplesPerPixel)
		}
		width := int(pd.Info.Width)
		if width == 0 {
			return fmt.Errorf("YBR_FULL_422 requires valid width")
		}
		for i, frame := range pd.frames {
			converted, err := colorconv.ConvertYBRFull422ToRGB(frame, width)
			if err != nil {
				return fmt.Errorf("frame %d: %w", i, err)
			}
			pd.frames[i] = converted
		}
	case pixel.YbrPartial422.Value:
		if pd.Info.SamplesPerPixel != 3 {
			return fmt.Errorf("%s expected SamplesPerPixel=3, got %d", pixel.YbrPartial422.Value, pd.Info.SamplesPerPixel)
		}
		width := int(pd.Info.Width)
		if width == 0 {
			return fmt.Errorf("%s requires valid width", pixel.YbrPartial422.Value)
		}
		for i, frame := range pd.frames {
			converted, err := colorconv.ConvertYBRPartial422ToRGB(frame, width)
			if err != nil {
				return fmt.Errorf("frame %d: %w", i, err)
			}
			pd.frames[i] = converted
		}
	case pixel.YbrIct.Value, pixel.YbrRct.Value:
		return fmt.Errorf("%s is only permitted for encapsulated Pixel Data (PS3.5 8.2); decode it to RGB in the codec", pd.Info.PhotometricInterpretation.Value)
	default:
		return fmt.Errorf("photometric %s not supported for YBR->RGB conversion", pd.Info.PhotometricInterpretation.Value)
	}

	pd.Info.PhotometricInterpretation = pixel.RGBPhotometric
	pd.Info.PlanarConfiguration = pixel.InterleavedPlanar
	pd.Info.SamplesPerPixel = 3
	return nil
}

// WindowTo8bit applies a VOI window (center/width) to pixel data and returns 8-bit frames.
// Only supports uncompressed data with BitsAllocated 8 or 16. For multi-frame, returns one []byte per frame.
// If ignorePadding is true and PixelPaddingValue/(RangeLimit) is set, padding samples are forced to 0.
//
// The window is applied to stored values with the LINEAR VOI LUT Function: no
// Modality LUT, Rescale Slope/Intercept or dataset VOI LUT Sequence is used.
// Call WindowOrLUTTo8bit with the dataset when the output has to follow the
// image's presentation pipeline instead of a caller-chosen window.
func (pd *Data) WindowTo8bit(center, width float64, ignorePadding bool) ([][]byte, error) {
	transform, err := windowTransform(pd, center, width, lut.VOILUTFunctionLinear, nil)
	if err != nil {
		return nil, err
	}
	return mapSamplesTo8bit(pd, transform, ignorePadding)
}

// MinMax returns the minimum and maximum sample values across all frames.
// If ignorePadding is true and PixelPaddingValue/(RangeLimit) is set, padding samples are skipped.
func (pd *Data) MinMax(ignorePadding bool) (minVal float64, maxVal float64, err error) {
	return minMaxSamples(pd, ignorePadding)
}

// WindowOrLUTTo8bit applies the dataset's Modality LUT or Rescale Slope/Intercept,
// then its VOI LUT Sequence or the VOI LUT Function with the given window, so the
// result follows the image's presentation pipeline rather than stored values.
//
// The mapping chain depends only on the frame's functional group attributes and
// on the datasets, so frames that carry no functional group attributes share
// one chain: without a per-frame group the top-level attributes apply to every
// frame (PS3.3 C.7.6.16), and rebuilding the VOI LUT per frame would repeat the
// same table construction and dataset walk for each frame.
func (pd *Data) WindowOrLUTTo8bit(ds *dataset.Dataset, center, width float64, ignorePadding bool) ([][]byte, error) {
	result := make([][]byte, len(pd.frames))
	var (
		sharedTransform lut.LUT
		sharedErr       error
		sharedBuilt     bool
	)
	for frameIndex, frame := range pd.frames {
		functional := dicomlut.FunctionalGroupValues(ds, frameIndex)
		frameData := &Data{Info: pd.Info, frames: [][]byte{frame}}
		if !functionalGroupAffectsTransform(functional) {
			if !sharedBuilt {
				sharedBuilt = true
				sharedTransform, sharedErr = pd.windowOrLUTTransform(ds, nil, center, width)
			}
			if sharedErr != nil {
				return nil, fmt.Errorf("frame %d: %w", frameIndex, sharedErr)
			}
			mapped, err := mapSamplesTo8bit(frameData, sharedTransform, ignorePadding)
			if err != nil {
				return nil, fmt.Errorf("frame %d: %w", frameIndex, err)
			}
			result[frameIndex] = mapped[0]
			continue
		}
		transform, err := pd.windowOrLUTTransform(ds, functional, center, width)
		if err != nil {
			return nil, fmt.Errorf("frame %d: %w", frameIndex, err)
		}
		mapped, err := mapSamplesTo8bit(frameData, transform, ignorePadding)
		if err != nil {
			return nil, fmt.Errorf("frame %d: %w", frameIndex, err)
		}
		result[frameIndex] = mapped[0]
	}
	return result, nil
}

// functionalGroupAffectsTransform reports whether a flattened functional group
// can change the stored-value → 8-bit chain. It checks the attributes the chain
// reads; other functional-group values (pixel measures, geometry, ...) do not
// affect the mapping, so frames carrying only those can share one chain.
func functionalGroupAffectsTransform(functional *dataset.Dataset) bool {
	if functional == nil || functional.Count() == 0 {
		return false
	}
	return functional.Contains(tag.ModalityLUTSequence) ||
		functional.Contains(tag.RescaleSlope) ||
		functional.Contains(tag.RescaleIntercept) ||
		functional.Contains(tag.VOILUTSequence) ||
		functional.Contains(tag.VOILUTFunction)
}

// windowOrLUTTransform builds one frame's stored-value → 8-bit mapping chain,
// preferring the functional group dataset over the top-level one (PS3.3
// C.7.6.16).
func (pd *Data) windowOrLUTTransform(ds, functional *dataset.Dataset, center, width float64) (lut.LUT, error) {
	modality, err := modalityTransformForDatasets(functional, ds, pd)
	if err != nil {
		return nil, err
	}
	if voiSource := DatasetContaining(functional, ds, tag.VOILUTSequence); voiSource != nil {
		return voiLUTTransform(pd, voiSource, modality)
	}
	return windowTransform(pd, center, width, windowFunctionForDatasets(functional, ds), modality)
}

// windowFunctionForDatasets reads VOI LUT Function (0028,1056) for the frame,
// defaulting to LINEAR when absent or empty (PS3.3 C.11.2.1.3).
func windowFunctionForDatasets(primary, fallback *dataset.Dataset) lut.VOILUTFunction {
	source := DatasetContaining(primary, fallback, tag.VOILUTFunction)
	if source == nil {
		return lut.VOILUTFunctionLinear
	}
	value, ok := source.GetString(tag.VOILUTFunction)
	if !ok {
		return lut.VOILUTFunctionLinear
	}
	value = strings.ToUpper(strings.TrimSpace(value))
	if value == "" {
		return lut.VOILUTFunctionLinear
	}
	return lut.VOILUTFunction(value)
}

func modalityTransformForDatasets(primary, fallback *dataset.Dataset, pd *Data) (lut.LUT, error) {
	if primary == nil && fallback == nil {
		return nil, nil
	}
	signed := pd != nil && pd.Info != nil && pd.Info.PixelRepresentation == pixel.SignedPixels
	// Select one precedence source for the complete modality transform. A
	// Functional Group transform overrides top-level attributes instead of
	// being combined with the other representation.
	source := DatasetContaining(
		primary,
		nil,
		tag.ModalityLUTSequence,
		tag.RescaleSlope,
		tag.RescaleIntercept,
	)
	if source == nil {
		source = DatasetContaining(
			fallback,
			nil,
			tag.ModalityLUTSequence,
			tag.RescaleSlope,
			tag.RescaleIntercept,
		)
	}
	if source == nil {
		return nil, nil
	}
	if source.Contains(tag.ModalityLUTSequence) {
		if source.Contains(tag.RescaleSlope) || source.Contains(tag.RescaleIntercept) {
			return nil, fmt.Errorf("modality LUT sequence cannot coexist with rescale slope/intercept")
		}
		return ModalityLUT(source, signed)
	}
	hasSlope, hasIntercept := source.Contains(tag.RescaleSlope), source.Contains(tag.RescaleIntercept)
	if !hasSlope && !hasIntercept {
		return nil, nil
	}
	if !hasSlope || !hasIntercept {
		return nil, fmt.Errorf("rescale slope and rescale intercept must be present together")
	}
	if source.Contains(tag.RescaleType) {
		if _, err := dicomlut.RequiredLongString(source, tag.RescaleType, "Rescale Type"); err != nil {
			return nil, err
		}
	}
	readDecimal := func(t *tag.Tag, name string) (float64, error) {
		values, exists := source.GetStrings(t)
		if !exists {
			return 0, fmt.Errorf("read %s: value is missing", name)
		}
		if len(values) != 1 {
			return 0, fmt.Errorf("read %s: want one DS value, got %d", name, len(values))
		}
		value, err := strconv.ParseFloat(strings.TrimSpace(values[0]), 64)
		if err != nil {
			return 0, fmt.Errorf("read %s: %w", name, err)
		}
		return value, nil
	}
	slope, err := readDecimal(tag.RescaleSlope, "Rescale Slope")
	if err != nil {
		return nil, err
	}
	intercept, err := readDecimal(tag.RescaleIntercept, "Rescale Intercept")
	if err != nil {
		return nil, err
	}
	if slope == 0 {
		return nil, fmt.Errorf("rescale slope must not be zero")
	}
	return lut.NewModalityRescaleLUT(slope, intercept, math.NaN(), math.NaN()), nil
}

// DatasetContaining returns the first of primary and fallback that contains any
// of tags, preferring primary. It returns nil when neither dataset has any of
// the tags; this is the module-wide rule for preferring the functional-group
// (per-frame) dataset over the top-level one.
func DatasetContaining(primary, fallback *dataset.Dataset, tags ...*tag.Tag) *dataset.Dataset {
	for _, ds := range []*dataset.Dataset{primary, fallback} {
		if ds == nil {
			continue
		}
		for _, t := range tags {
			if ds.Contains(t) {
				return ds
			}
		}
	}
	return nil
}

// ToElement builds a DICOM pixel data element (OB/OW or encapsulated fragment) from the current frames.
// For encapsulated data, it emits an OB fragment sequence with Basic Offset Table.
func (pd *Data) ToElement() (element.Element, error) {
	if pd.Info == nil {
		return nil, fmt.Errorf("pixel data info is nil")
	}
	if pd.Info.PhotometricInterpretation != nil &&
		pd.Info.PhotometricInterpretation.Value == pixel.ARGBPhotometric.Value {
		// ARGB is retired (PS3.3 C.7.6.3.1.1); legacy ARGB data may be read and
		// rendered, but must not be written back as a live photometric value.
		return nil, fmt.Errorf("cannot write Pixel Data with retired photometric interpretation %s", pixel.ARGBPhotometric.Value)
	}

	// Encapsulated pixel data is always encoded as OB per DICOM Part 5.
	if pd.Info.Encapsulated {
		return FragmentSequence(pd.frames, pd.Info.BitsAllocated, PixelDataStandard)
	}

	// Uncompressed: concatenate frames, repacking 1-bit samples into the
	// continuous DICOM bit stream required across frame boundaries.
	all := pd.AllFrames()
	if pd.Info.BitsAllocated == 1 {
		samplesPerFrame := int(pd.Info.Width) * int(pd.Info.Height) * int(pd.Info.SamplesPerPixel)
		totalSamples := samplesPerFrame * len(pd.frames)
		all = make([]byte, (totalSamples+7)/8)
		for frameIndex, frame := range pd.frames {
			for sample := 0; sample < samplesPerFrame; sample++ {
				if frame[sample/8]&(1<<uint(sample%8)) != 0 {
					bit := frameIndex*samplesPerFrame + sample
					all[bit/8] |= 1 << uint(bit%8)
				}
			}
		}
	}
	expectedNative := nativeDataExpectedSize(pd.Info)
	if len(all) > expectedNative {
		// Single even-length padding bytes belong to the wire value, not to
		// the logical samples; keep ToElement from turning a trailing pad into
		// an extra sample.
		all = all[:expectedNative]
	}
	if nativePixelDataVR(pd.Info) == "OW" && len(all)%2 != 0 {
		// OW is a stream of 16-bit words and every DICOM element has an even
		// value length (PS3.5 6.2, 7.1.1). Pad the logical stream once before
		// any word-order conversion; this also covers odd 24-bit samples.
		all = append(all, 0)
	}
	if len(all) == 0 {
		return nil, fmt.Errorf("pixel data is empty")
	}

	if nativePixelDataVR(pd.Info) == "OW" {
		// Frames are normalized to little-endian internally. Restore the
		// requested native transfer syntax when materializing the element.
		// AllFrames returned an owned concatenation, so the swap can reuse it
		// without a second full-size allocation.
		if pixelDataNeedsByteSwap(pd.Info) {
			swapEffectivePixelDataBytesInPlace(all, pd.Info)
		}
		pixelElement := element.NewOtherWord(tag.PixelData, all)
		// Record the byte order of the materialized words so a writer targeting
		// another transfer syntax can convert them later.
		element.SetByteOrder(pixelElement, pixelDataByteOrder(pd.Info.TransferSyntaxUID))
		return pixelElement, nil
	}
	return element.NewOtherByte(tag.PixelData, all), nil
}

func nativePixelDataVR(info *Info) string {
	if info == nil {
		return "OB"
	}
	if info.BitsAllocated > 8 || info.VRCode == "OW" {
		return "OW"
	}
	if !transferSyntaxIsExplicitVR(info.TransferSyntaxUID) {
		return "OW"
	}
	return "OB"
}

// Encapsulated returns true if pixel data is encapsulated.
func (pd *Data) Encapsulated() bool {
	return pd.Info != nil && pd.Info.Encapsulated
}

// BasicOffsetTable returns the BOT for encapsulated data.
func (pd *Data) BasicOffsetTable() []uint32 {
	return append([]uint32(nil), pd.basicOffsetTable...)
}

// FrameInfo returns frame metadata for codec operations.
func (pd *Data) FrameInfo() codec.FrameInfo {
	if pd == nil {
		return codec.FrameInfo{}
	}
	return pd.Info.FrameInfo()
}

// SetFrameInfo validates and applies codec output metadata.
func (pd *Data) SetFrameInfo(info codec.FrameInfo) error {
	if pd == nil || pd.Info == nil {
		return fmt.Errorf("pixel data info is nil")
	}
	if err := info.Validate(); err != nil {
		return fmt.Errorf("invalid frame info: %w", err)
	}
	photometric := info.PhotometricInterpretation
	next := *pd.Info
	next.Width = info.Width
	next.Height = info.Height
	next.BitsAllocated = info.BitDepth.BitsAllocated
	next.BitsStored = info.BitDepth.BitsStored
	next.HighBit = info.BitDepth.HighBit
	next.SamplesPerPixel = info.SamplesPerPixel
	next.PixelRepresentation = info.PixelRepresentation
	next.PlanarConfiguration = info.PlanarConfiguration
	next.PhotometricInterpretation = &photometric
	if err := next.Validate(); err != nil {
		return fmt.Errorf("invalid frame info: %w", err)
	}
	*pd.Info = next
	return nil
}

// Encode encodes the pixel data using the specified codec and returns a new Data.
// Retained frames are always little-endian (see ToElement).
func (pd *Data) Encode(ctx context.Context, c codec.Codec, params codec.Parameters) (*Data, error) {
	if pd == nil || pd.Info == nil {
		return nil, fmt.Errorf("pixel data info is nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if c == nil {
		return nil, fmt.Errorf("codec must not be nil")
	}

	// Create new pixel data info for encoded data
	newInfo := pd.Info.clone()
	newInfo.VRCode = "OB" // Encoded data typically uses OB
	newInfo.Encapsulated = c.TransferSyntax().IsEncapsulated()
	newInfo.TransferSyntaxUID = c.TransferSyntax().UID().UID()
	// A native codec writes uncompressed samples, whose VR follows PS3.5 8.1.1
	// (OB for 1- and 8-bit, OW for wider samples); the writer needs that to
	// byte-swap the value correctly.
	if !newInfo.Encapsulated {
		newInfo.VRCode = nativePixelDataVR(newInfo)
	}

	newPD, err := New(newInfo)
	if err != nil {
		return nil, fmt.Errorf("failed to create new pixel data: %w", err)
	}

	ownedParams, err := codec.PrepareParameters(c, params)
	if err != nil {
		return nil, err
	}
	if err := c.Encode(ctx, pd, newPD, ownedParams); err != nil {
		return nil, fmt.Errorf("failed to encode pixel data: %w", err)
	}
	normalizeNativeFrameByteOrder(newPD, c.TransferSyntax(), ownedParams)

	return newPD, nil
}

// normalizeNativeFrameByteOrder restores the internal little-endian frame order
// after a native codec swapped whole logical samples to its transfer-syntax
// byte order (a big-endian native codec, or an explicit ByteSwap override).
// Encapsulated frames are opaque and must stay untouched: the decoder already
// yields little-endian native samples.
func normalizeNativeFrameByteOrder(pd *Data, syntax *transfer.Syntax, params codec.Parameters) {
	if pd == nil || pd.Info == nil || pd.Info.Encapsulated || syntax == nil || syntax.IsEncapsulated() {
		return
	}
	bytesPerSample := pd.Info.BytesAllocated()
	if bytesPerSample <= 1 {
		return
	}
	swapped := syntax.PixelDataByteOrder() == binary.BigEndian
	switch value := params.(type) {
	case codec.NativeParameters:
		switch value.ByteSwap {
		case codec.ByteSwapDisabled:
			swapped = false
		case codec.ByteSwapEnabled:
			swapped = true
		}
	case *codec.NativeParameters:
		if value != nil {
			switch value.ByteSwap {
			case codec.ByteSwapDisabled:
				swapped = false
			case codec.ByteSwapEnabled:
				swapped = true
			}
		}
	}
	if !swapped {
		return
	}
	for _, frame := range pd.frames {
		swapSamplesInPlace(frame, bytesPerSample)
	}
}

// nativeSafePhotometric replaces an encapsulated-only photometric
// interpretation (YBR_RCT/YBR_ICT/YBR_PARTIAL_420) with a native-safe one for
// decoded (uncompressed) output (PS3.5 8.2).
func nativeSafePhotometric(pi *pixel.PhotometricInterpretation, samplesPerPixel int) *pixel.PhotometricInterpretation {
	if pi == nil {
		return nil
	}
	switch pi.Value {
	case pixel.YbrRct.Value, pixel.YbrIct.Value, pixel.YbrPartial420.Value:
		safe := pixel.RGBPhotometric
		if samplesPerPixel == 1 {
			safe = pixel.Monochrome2
		}
		return safe
	}
	return pi
}

// Decode decodes the pixel data using the specified codec and returns a new Data.
// Decoded frames are always little-endian.
func (pd *Data) Decode(ctx context.Context, c codec.Codec, params codec.Parameters) (*Data, error) {
	if pd == nil || pd.Info == nil {
		return nil, fmt.Errorf("pixel data info is nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if c == nil {
		return nil, fmt.Errorf("codec must not be nil")
	}

	// Create new pixel data info for decoded data. The decoded (native) data
	// cannot carry an encapsulated-only photometric interpretation, so a
	// native-safe placeholder is used; codecs may refine it via SetFrameInfo.
	newInfo := pd.Info.clone()
	newInfo.PhotometricInterpretation = nativeSafePhotometric(pd.Info.PhotometricInterpretation, int(pd.Info.SamplesPerPixel))
	newInfo.VRCode = ""
	newInfo.Encapsulated = false // Decoded data is not encapsulated
	newInfo.TransferSyntaxUID = transfer.ExplicitVRLittleEndian.UID().UID()
	newInfo.VRCode = nativePixelDataVR(newInfo)

	newPD, err := New(newInfo)
	if err != nil {
		return nil, fmt.Errorf("failed to create new pixel data: %w", err)
	}

	ownedParams, err := codec.PrepareParameters(c, params)
	if err != nil {
		return nil, err
	}
	if err := c.Decode(ctx, pd, newPD, ownedParams); err != nil {
		return nil, fmt.Errorf("failed to decode pixel data: %w", err)
	}
	normalizeNativeFrameByteOrder(newPD, c.TransferSyntax(), ownedParams)

	return newPD, nil
}

// FromDataset creates a new Data from a DICOM dataset.
// This function extracts all necessary image information from the dataset
// including pixel data, image dimensions, bit depth, and photometric interpretation.
//
// Example:
//
//	result, err := parser.ParseFile("image.dcm")
//	if err != nil {
//	    return err
//	}
//	pixelData, err := pixeldata.FromDataset(result.Dataset)
//	if err != nil {
//	    return err
//	}
//	image := imaging.NewDicomImage(pixelData)
//
//nolint:gocyclo // Complex function handling many DICOM variations
func FromDataset(ds *dataset.Dataset) (*Data, error) {
	return FromDatasetWithOptions(ds)
}

// FrameFromDataset creates Data holding only the requested zero-based frame of
// ds. Native frame bytes come from the Pixel Data buffer without touching the
// other frames; encapsulated data keeps just that frame's compressed fragments
// and must still be decoded by the caller's codec.
func FrameFromDataset(ds *dataset.Dataset, frame int) (*Data, error) {
	return FromDatasetWithOptions(ds, WithFrame(frame))
}

// FromDatasetWithOptions creates pixel data from a DICOM dataset using the
// requested VR compatibility policy.
//
//nolint:gocyclo // Complex function handling many DICOM variations
func FromDatasetWithOptions(ds *dataset.Dataset, options ...ReadOption) (*Data, error) {
	config := readConfig{vrMode: PixelDataCompatible, frame: allFrames}
	for _, option := range options {
		if option != nil {
			option(&config)
		}
	}
	if !config.vrMode.Valid() {
		return nil, fmt.Errorf("unsupported Pixel Data VR mode: %d", config.vrMode)
	}
	if config.lutVRMode != LUTCompatible && config.lutVRMode != LUTStandard {
		return nil, fmt.Errorf("unsupported LUT VR mode: %d", config.lutVRMode)
	}
	if ds == nil {
		return nil, fmt.Errorf("dataset cannot be nil")
	}

	// Get pixel data element
	pixelDataElem, pixelTag, ok := FindPixelDataElement(ds)
	if !ok {
		return nil, fmt.Errorf("missing Pixel Data tag")
	}

	frameInfo, err := frameInfoFromDataset(ds, pixelTag)
	if err != nil {
		return nil, err
	}
	width := frameInfo.Width
	height := frameInfo.Height
	bitsAllocated := frameInfo.BitDepth.BitsAllocated
	bitsStored := frameInfo.BitDepth.BitsStored
	highBit := frameInfo.BitDepth.HighBit
	samplesPerPixel := frameInfo.SamplesPerPixel

	numberOfFrames, err := frameCountFromDataset(ds)
	if err != nil {
		return nil, err
	}
	if config.frame != allFrames && (config.frame < 0 || config.frame >= numberOfFrames) {
		return nil, fmt.Errorf("frame index %d out of range [0, %d)", config.frame, numberOfFrames)
	}

	pi := &frameInfo.PhotometricInterpretation

	// Get transfer syntax UID from dataset
	// Priority: 1) InternalTransferSyntax 2) TransferSyntaxUID tag 3) Default
	transferSyntaxUID := transfer.ExplicitVRLittleEndian.UID().UID()
	transferSyntaxExplicitVR := true
	if ts := ds.InternalTransferSyntax(); ts != nil {
		transferSyntaxUID = ts.UID().UID()
		transferSyntaxExplicitVR = ts.IsExplicitVR()
	} else if tsUID, ok := ds.GetString(tag.TransferSyntaxUID); ok {
		transferSyntaxUID = tsUID
		if ts, parseErr := transfer.Parse(tsUID); parseErr == nil {
			transferSyntaxExplicitVR = ts.IsExplicitVR()
		}
	}

	// Get lossy compression information if present
	isLossy := false
	if lossyComp, ok := ds.GetString(tag.LossyImageCompression); ok && lossyComp == "01" {
		isLossy = true
	}

	lossyMethod := ""
	if method, ok := ds.GetString(tag.LossyImageCompressionMethod); ok {
		lossyMethod = method
	}

	lossyRatio := 0.0
	if ratioStr, ok := ds.GetString(tag.LossyImageCompressionRatio); ok {
		if ratio, err := strconv.ParseFloat(ratioStr, 64); err == nil {
			lossyRatio = ratio
		}
	}

	// Pixel padding (optional). PS3.3 C.7.5.1.1.2 only defines Pixel Padding
	// Value and Pixel Padding Range Limit for single-sample images.
	var paddingVal *int32
	if samplesPerPixel == 1 {
		if pv, err := dicomlut.ShortValue(ds, tag.PixelPaddingValue); err == nil {
			value := int32(pv)
			paddingVal = &value
		}
	}
	var paddingRange *int32
	if samplesPerPixel == 1 {
		if pr, err := dicomlut.ShortValue(ds, tag.PixelPaddingRangeLimit); err == nil {
			value := int32(pr)
			paddingRange = &value
		}
	}

	// Create pixel data info
	info := &Info{
		Width:                     width,
		Height:                    height,
		NumberOfFrames:            numberOfFrames,
		BitsAllocated:             bitsAllocated,
		BitsStored:                bitsStored,
		HighBit:                   highBit,
		SamplesPerPixel:           samplesPerPixel,
		PixelRepresentation:       frameInfo.PixelRepresentation,
		PlanarConfiguration:       frameInfo.PlanarConfiguration,
		PhotometricInterpretation: pi,
		TransferSyntaxUID:         transferSyntaxUID,
		IsLossy:                   isLossy,
		LossyCompressionMethod:    lossyMethod,
		LossyCompressionRatio:     lossyRatio,
		PixelPaddingValue:         paddingVal,
		PixelPaddingRangeLimit:    paddingRange,
	}

	// Create DICOM pixel data from bytes
	var pd *Data
	switch elem := pixelDataElem.(type) {
	case *element.OtherByte:
		var violation string
		switch {
		case !transferSyntaxExplicitVR:
			violation = "implicit VR native Pixel Data uses OB; DICOM PS3.5 requires OW"
		case bitsAllocated > 8:
			violation = fmt.Sprintf("native Pixel Data uses OB with Bits Allocated=%d; DICOM PS3.5 requires OW", bitsAllocated)
		}
		if violation != "" {
			if config.vrMode == PixelDataStandard {
				return nil, fmt.Errorf("%s", violation)
			}
			logging.Emit(context.Background(), logging.Record{
				Level:     slog.LevelWarn,
				Component: "imaging.pixeldata",
				Event:     "nonstandard_native_pixel_data_vr",
				Message:   "accepting non-standard native OB Pixel Data in compatibility mode",
				Attrs: []slog.Attr{
					slog.String("transfer_syntax", transferSyntaxUID),
					slog.Int("bits_allocated", int(bitsAllocated)),
				},
			})
		}
		// A native OB above 8 Bits Allocated is a mislabeled OW stream in
		// compatibility mode (PS3.5 8.2), so its effective VR is OW for frame
		// padding and byte order, just like the transcoder.
		info.VRCode = nativePixelDataVR(info)
		info.Encapsulated = false
		pd, err = newNativePixelData(info, elem.Buffer(), config.frame)
		if err != nil {
			return nil, err
		}
	case *element.OtherWord:
		info.VRCode = "OW"
		info.Encapsulated = false
		pd, err = newNativePixelData(info, elem.Buffer(), config.frame)
		if err != nil {
			return nil, err
		}
	case *element.OtherByteFragment:
		info.VRCode = "OB"
		info.Encapsulated = true
		encapsulatedData, ferr := encapsulated.OpenDataset(ds)
		if ferr != nil {
			return nil, ferr
		}
		pd, err = newEncapsulatedPixelData(info, encapsulatedData, numberOfFrames, config.frame, elem.OffsetTable())
		if err != nil {
			return nil, err
		}
	case *element.OtherWordFragment:
		if config.vrMode == PixelDataStandard {
			return nil, fmt.Errorf("encapsulated Pixel Data uses OW; DICOM PS3.5 Section 8.2 requires OB")
		}
		logging.Emit(context.Background(), logging.Record{
			Level:     slog.LevelWarn,
			Component: "imaging.pixeldata",
			Event:     "nonstandard_encapsulated_pixel_data_vr",
			Message:   "accepting non-standard encapsulated OW Pixel Data in compatibility mode",
		})
		info.VRCode = "OW"
		info.Encapsulated = true
		encapsulatedData, ferr := encapsulated.OpenDataset(ds)
		if ferr != nil {
			return nil, ferr
		}
		pd, err = newEncapsulatedPixelData(info, encapsulatedData, numberOfFrames, config.frame, elem.OffsetTable())
		if err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("unsupported pixel data element type: %T", pixelDataElem)
	}

	// Palette Color handling: convert to RGB if palette LUT present
	if pi.Value == pixel.PaletteColor.Value && !pd.Info.Encapsulated {
		if err := ConvertPaletteToRGBWithVRMode(ds, pd, config.lutVRMode); err != nil {
			return nil, fmt.Errorf("palette conversion failed: %w", err)
		}
	}

	return pd, nil
}

// newNativePixelData builds Data for all native frames, or for just one frame
// when frame selects a single frame.
//
// A single frame is read from the Pixel Data buffer by range, so a file-backed
// buffer (a large multi-frame native Pixel Data left lazy by the parser) copies
// only that frame instead of reading the whole element per call.
func newNativePixelData(info *Info, buf buffer.ByteBuffer, frame int) (*Data, error) {
	if buf == nil || buf.Size() == 0 {
		return nil, fmt.Errorf("pixel data is empty")
	}
	if frame == allFrames {
		return NewFromBytes(info, buf.Data())
	}
	if err := validateNativeDataLength(info, int(buf.Size())); err != nil {
		return nil, err
	}
	single := *info
	single.NumberOfFrames = 1
	frameSize := info.UncompressedFrameSize()
	if info.BitsAllocated == 1 {
		// Frames share one continuous bit stream (PS3.5 8.1.1 / A.2), so the
		// requested frame's samples must be unpacked out of the shared bytes.
		// Only the byte range covering this frame's bits is read.
		samplesPerFrame := int(info.Width) * int(info.Height) * int(info.SamplesPerPixel)
		firstBit := frame * samplesPerFrame
		startByte := firstBit / 8
		endByte := (firstBit + samplesPerFrame + 7) / 8
		var chunk []byte
		if nativeOWWordSwap(info) {
			var err error
			chunk, err = readWordSwappedRange(buf, startByte, endByte)
			if err != nil {
				return nil, err
			}
		} else {
			chunk = make([]byte, endByte-startByte)
			if err := buf.GetByteRange(uint32(startByte), uint32(len(chunk)), chunk); err != nil {
				return nil, err
			}
		}
		frameData := make([]byte, frameSize)
		for sample := 0; sample < samplesPerFrame; sample++ {
			bit := firstBit + sample
			if chunk[bit/8-startByte]&(1<<uint(bit%8)) != 0 {
				frameData[sample/8] |= 1 << uint(sample%8)
			}
		}
		return newFromBytes(&single, frameData, true)
	}
	start := frame * frameSize
	end := start + frameSize
	if nativeOWWordSwap(info) {
		frameData, err := readWordSwappedRange(buf, start, end)
		if err != nil {
			return nil, err
		}
		return newFromBytes(&single, frameData, true)
	}
	if buf.IsMemory() {
		return NewFromBytes(&single, buf.Data()[start:end])
	}
	frameData := make([]byte, frameSize)
	if err := buf.GetByteRange(uint32(start), uint32(frameSize), frameData); err != nil {
		return nil, err
	}
	return NewFromBytes(&single, frameData)
}

// nativeOWWordSwap reports whether single-frame reads of info need aligned word
// swapping. Native OW is a 16-bit word stream for every allocated sample width,
// including compatibility 24- and 32-bit data.
func nativeOWWordSwap(info *Info) bool {
	if info == nil || nativePixelDataVR(info) != "OW" {
		return false
	}
	return pixelDataNeedsByteSwap(info)
}

// readWordSwappedRange reads logical bytes [start, end) from a native OW buffer
// whose words are stored big-endian. Words span the whole pixel stream, so only
// the enclosing even-aligned range is read and swapped before slicing to the
// requested range.
func readWordSwappedRange(buf buffer.ByteBuffer, start, end int) ([]byte, error) {
	readStart := start &^ 1
	readEnd := (end + 1) &^ 1
	if size := int(buf.Size()); readEnd > size {
		readEnd = size
	}
	chunk := make([]byte, readEnd-readStart)
	if err := buf.GetByteRange(uint32(readStart), uint32(len(chunk)), chunk); err != nil { //nolint:gosec // offsets fit the buffer size
		return nil, err
	}
	for i := 0; i+1 < len(chunk); i += 2 {
		chunk[i], chunk[i+1] = chunk[i+1], chunk[i]
	}
	from, to := start-readStart, end-readStart
	return chunk[from:to:to], nil
}

// newEncapsulatedPixelData builds Data for every encoded frame or, when frame
// selects one, for only that frame's fragments.
func newEncapsulatedPixelData(
	info *Info,
	encapsulatedData *encapsulated.PixelData,
	numberOfFrames, frame int,
	offsets []uint32,
) (*Data, error) {
	var frames [][]byte
	if frame == allFrames {
		var err error
		frames, err = encapsulatedData.Frames(numberOfFrames)
		if err != nil {
			return nil, err
		}
		stripFramePadding(frames)
	} else {
		frameData, err := encapsulatedData.Frame(numberOfFrames, frame)
		if err != nil {
			return nil, err
		}
		frames = [][]byte{codec.StripTrailingPadding(frameData)}
	}
	pd, err := New(info)
	if err != nil {
		return nil, err
	}
	pd.frames = append(pd.frames, frames...)
	pd.basicOffsetTable = append(pd.basicOffsetTable, offsets...)
	pd.Info.NumberOfFrames = len(pd.frames)
	return pd, nil
}

type paletteLUT struct {
	first    int32
	entries  []colorconv.Color32
	hasAlpha bool
}

// ConvertPaletteToRGB loads a Dataset palette and converts frames to RGB.
// When the Alpha Palette Color LUT is present its opacity is composited over
// black, so the result is always a 3-sample RGB image.
func ConvertPaletteToRGB(ds *dataset.Dataset, pd *Data) error {
	return ConvertPaletteToRGBWithVRMode(ds, pd, LUTCompatible)
}

// ConvertPaletteToRGBWithVRMode loads a Dataset palette and converts frames to
// RGB using the requested LUT Data VR policy (alpha composited over black).
func ConvertPaletteToRGBWithVRMode(ds *dataset.Dataset, pd *Data, mode LUTVRMode) error {
	if pd == nil || pd.Info == nil {
		return fmt.Errorf("pixel data info is nil")
	}
	if pd.Info.Encapsulated {
		return fmt.Errorf("cannot convert palette color on encapsulated data; decode first")
	}
	lut, err := buildPaletteLUTWithVRMode(ds, mode)
	if err != nil {
		return err
	}

	bytesPerSample := pd.Info.BytesAllocated()
	if bytesPerSample != 1 && bytesPerSample != 2 {
		return fmt.Errorf("unsupported BytesAllocated=%d for palette conversion", bytesPerSample)
	}

	for fi, frame := range pd.frames {
		pixelCount := frameSampleCount(frame, pd.Info)
		out := make([]byte, pixelCount*3)

		for idx := 0; idx < pixelCount; idx++ {
			off := sampleOffset(idx, pd.Info)
			if pd.Info.BitsAllocated != 1 && off+bytesPerSample > len(frame) {
				break
			}
			val, ok := decodePixelSampleLE(frame, off, pd.Info)
			if !ok {
				continue
			}

			idxLUT := int(val - int64(lut.first))
			if idxLUT < 0 {
				idxLUT = 0
			}
			if idxLUT >= len(lut.entries) {
				idxLUT = len(lut.entries) - 1
			}

			color := lut.entries[idxLUT]
			base := idx * 3
			if lut.hasAlpha {
				// The Alpha Palette LUT carries opacity. Composite it onto an
				// opaque black background so the result stays a legal RGB image
				// with SamplesPerPixel=3 (PS3.3 C.7.6.3.1.1); DICOM has no
				// 4-sample RGB photometric interpretation.
				out[base] = compositeOverBlack(color.R, color.A)
				out[base+1] = compositeOverBlack(color.G, color.A)
				out[base+2] = compositeOverBlack(color.B, color.A)
				continue
			}
			out[base] = color.R
			out[base+1] = color.G
			out[base+2] = color.B
		}

		pd.frames[fi] = out
	}

	// Update metadata to RGB. Encoded RGB samples are unsigned by definition
	// (PS3.3 C.7.6.3.1.2), and alpha, when present, has been composited above,
	// so the output is always 3 samples per pixel.
	pd.Info.PhotometricInterpretation = pixel.RGBPhotometric
	pd.Info.SamplesPerPixel = 3
	pd.Info.PlanarConfiguration = pixel.InterleavedPlanar
	pd.Info.PixelRepresentation = pixel.UnsignedPixels
	pd.Info.BitsAllocated = 8
	pd.Info.BitsStored = 8
	pd.Info.HighBit = 7
	// The padding value indexed palette entries, not the RGB samples that
	// replaced them, and PS3.3 C.7.5.1.1.2 allows pixel padding only for
	// single-sample images.
	pd.Info.PixelPaddingValue = nil
	pd.Info.PixelPaddingRangeLimit = nil

	return nil
}

// compositeOverBlack returns an opaque RGB component for a palette sample with
// the given opacity, using round-half-up scaling.
func compositeOverBlack(sample, alpha uint8) uint8 {
	return uint8((uint32(sample)*uint32(alpha) + 127) / 255)
}

func buildPaletteLUT(ds *dataset.Dataset) (*paletteLUT, error) {
	return buildPaletteLUTWithVRMode(ds, LUTCompatible)
}

func buildPaletteLUTWithVRMode(ds *dataset.Dataset, mode LUTVRMode) (*paletteLUT, error) {
	if mode != LUTCompatible && mode != LUTStandard {
		return nil, fmt.Errorf("unsupported LUT VR mode: %d", mode)
	}
	byteOrder := dicomlut.ByteOrder(ds)
	representation, err := optionalDatasetUInt16(ds, tag.PixelRepresentation)
	if err != nil {
		return nil, err
	}
	signed := representation == uint16(pixel.SignedPixels)
	for _, sequenceTag := range []*tag.Tag{
		tag.EnhancedPaletteColorLookupTableSequence,
		tag.PaletteColorLookupTableSequence,
	} {
		lut, present, err := buildPaletteLUTFromSequence(ds, sequenceTag, byteOrder, signed, mode)
		if err != nil {
			return nil, err
		}
		if present {
			return lut, nil
		}
	}

	// Fall back to top-level descriptors/data
	return buildPaletteLUTFromDataset(ds, byteOrder, signed, mode)
}

// PaletteColors returns the first mapped value and an owned copy of Dataset palette colors.
func PaletteColors(ds *dataset.Dataset) (int32, []colorconv.Color32, error) {
	palette, err := buildPaletteLUT(ds)
	if err != nil {
		return 0, nil, err
	}
	return palette.first, append([]colorconv.Color32(nil), palette.entries...), nil
}

func buildPaletteLUTFromSequence(
	ds *dataset.Dataset,
	sequenceTag *tag.Tag,
	byteOrder binary.ByteOrder,
	signed bool,
	mode LUTVRMode,
) (*paletteLUT, bool, error) {
	sequenceElement, present := ds.Get(sequenceTag)
	if !present {
		return nil, false, nil
	}
	sequence, ok := sequenceElement.(*dataset.Sequence)
	if !ok {
		return nil, true, fmt.Errorf("%s must use SQ VR", sequenceTag)
	}
	if sequence.Count() == 0 || sequence.GetItem(0) == nil {
		return nil, true, fmt.Errorf("%s must contain a non-nil item", sequenceTag)
	}
	lut, err := buildPaletteLUTFromDataset(sequence.GetItem(0), byteOrder, signed, mode)
	if err != nil {
		return nil, true, fmt.Errorf("read %s item 0: %w", sequenceTag, err)
	}
	return lut, true, nil
}

// buildPaletteLUTFromDataset builds palette LUT using descriptors/data in the provided dataset (no sequence recursion).
//
//nolint:gocyclo // Complex function handling palette LUT variations
func buildPaletteLUTFromDataset(ds *dataset.Dataset, byteOrder binary.ByteOrder, signed bool, mode LUTVRMode) (*paletteLUT, error) {
	rDescriptor, err := dicomlut.ReadDescriptor(ds, tag.RedPaletteColorLookupTableDescriptor, signed)
	if err != nil {
		return nil, fmt.Errorf("missing Red Palette LUT Descriptor: %w", err)
	}
	gDescriptor, err := dicomlut.ReadDescriptor(ds, tag.GreenPaletteColorLookupTableDescriptor, signed)
	if err != nil {
		return nil, fmt.Errorf("missing Green Palette LUT Descriptor: %w", err)
	}
	bDescriptor, err := dicomlut.ReadDescriptor(ds, tag.BluePaletteColorLookupTableDescriptor, signed)
	if err != nil {
		return nil, fmt.Errorf("missing Blue Palette LUT Descriptor: %w", err)
	}
	if rDescriptor != gDescriptor || rDescriptor != bDescriptor {
		return nil, fmt.Errorf("palette LUT descriptors do not match")
	}
	if rDescriptor.BitsPerEntry != 8 && rDescriptor.BitsPerEntry != 16 {
		return nil, fmt.Errorf("palette LUT bits per entry must be 8 or 16, got %d", rDescriptor.BitsPerEntry)
	}

	rLUT, err := readPaletteLUTChannel(ds,
		tag.RedPaletteColorLookupTableData,
		tag.SegmentedRedPaletteColorLookupTableData,
		rDescriptor,
		byteOrder,
		mode,
	)
	if err != nil {
		return nil, fmt.Errorf("read Red Palette LUT Data: %w", err)
	}
	gLUT, err := readPaletteLUTChannel(ds,
		tag.GreenPaletteColorLookupTableData,
		tag.SegmentedGreenPaletteColorLookupTableData,
		gDescriptor,
		byteOrder,
		mode,
	)
	if err != nil {
		return nil, fmt.Errorf("read Green Palette LUT Data: %w", err)
	}
	bLUT, err := readPaletteLUTChannel(ds,
		tag.BluePaletteColorLookupTableData,
		tag.SegmentedBluePaletteColorLookupTableData,
		bDescriptor,
		byteOrder,
		mode,
	)
	if err != nil {
		return nil, fmt.Errorf("read Blue Palette LUT Data: %w", err)
	}

	alphaDescriptorPresent := ds.Contains(tag.AlphaPaletteColorLookupTableDescriptor)
	alphaDataPresent := ds.Contains(tag.AlphaPaletteColorLookupTableData) ||
		ds.Contains(tag.SegmentedAlphaPaletteColorLookupTableData)
	if alphaDescriptorPresent != alphaDataPresent {
		return nil, fmt.Errorf("alpha palette descriptor and data must both be present")
	}
	var alphaLUT []uint16
	if alphaDescriptorPresent {
		descriptorElement, _ := ds.Get(tag.AlphaPaletteColorLookupTableDescriptor)
		if _, ok := descriptorElement.(*element.UnsignedShort); !ok {
			return nil, fmt.Errorf("alpha palette LUT descriptor must use US VR")
		}
		alphaDescriptor, err := dicomlut.ReadDescriptor(ds, tag.AlphaPaletteColorLookupTableDescriptor, false)
		if err != nil {
			return nil, fmt.Errorf("read Alpha Palette LUT Descriptor: %w", err)
		}
		if alphaDescriptor.EntryCount != rDescriptor.EntryCount ||
			alphaDescriptor.FirstMappedValue != rDescriptor.FirstMappedValue {
			return nil, fmt.Errorf("alpha palette descriptor must match RGB entry count and first mapped value")
		}
		if alphaDescriptor.BitsPerEntry != 8 {
			return nil, fmt.Errorf("alpha palette LUT bits per entry must be 8, got %d", alphaDescriptor.BitsPerEntry)
		}
		alphaLUT, err = readPaletteLUTChannel(ds,
			tag.AlphaPaletteColorLookupTableData,
			tag.SegmentedAlphaPaletteColorLookupTableData,
			alphaDescriptor,
			byteOrder,
			mode,
		)
		if err != nil {
			return nil, fmt.Errorf("read Alpha Palette LUT Data: %w", err)
		}
	}

	return &paletteLUT{
		first:    int32(rDescriptor.FirstMappedValue),
		entries:  buildPaletteEntries(int(rDescriptor.BitsPerEntry), rLUT, gLUT, bLUT, alphaLUT),
		hasAlpha: alphaDescriptorPresent,
	}, nil
}

func readPaletteLUTChannel(
	ds *dataset.Dataset,
	directTag, segmentedTag *tag.Tag,
	descriptor dicomlut.Descriptor,
	byteOrder binary.ByteOrder,
	mode LUTVRMode,
) ([]uint16, error) {
	hasDirect := ds.Contains(directTag)
	hasSegmented := ds.Contains(segmentedTag)
	if hasDirect && hasSegmented {
		return nil, fmt.Errorf(
			"palette channel contains both direct and segmented Palette LUT data (%s and %s)",
			directTag,
			segmentedTag,
		)
	}
	var values []uint16
	var err error
	if mode == LUTStandard {
		values, err = dicomlut.ReadDataStrict(ds, directTag, descriptor, byteOrder)
	} else {
		values, err = dicomlut.ReadData(ds, directTag, descriptor, byteOrder)
	}
	if err == nil {
		return values, nil
	}
	segmented, ok := ds.Get(segmentedTag)
	if !ok {
		return nil, err
	}
	switch value := segmented.(type) {
	case *element.OtherByte:
		if mode == LUTStandard {
			return nil, fmt.Errorf("segmented palette LUT %s uses non-standard OB VR; expected OW", segmentedTag)
		}
		return expandSegmentedLUT(value.GetData(), descriptor.EntryCount, byteOrder)
	case *element.OtherWord:
		return expandSegmentedLUT(value.GetData(), descriptor.EntryCount, dicomlut.NumericByteOrderOr(value, byteOrder))
	default:
		return nil, fmt.Errorf("unsupported segmented palette element type %T", segmented)
	}
}

func buildPaletteEntries(bits int, rLUT, gLUT, bLUT, alphaLUT []uint16) []colorconv.Color32 {
	shift := 0
	if bits > 8 {
		shift = bits - 8
	}

	entries := make([]colorconv.Color32, len(rLUT))
	for i := 0; i < len(rLUT); i++ {
		alpha := uint8(255)
		if alphaLUT != nil {
			alpha = clampByte(int(alphaLUT[i]))
		}
		entries[i] = colorconv.Color32{
			A: alpha,
			R: clampByte(int(rLUT[i] >> shift)),
			G: clampByte(int(gLUT[i] >> shift)),
			B: clampByte(int(bLUT[i] >> shift)),
		}
	}
	return entries
}

func expandSegmentedLUT(raw []byte, expectedSize int, byteOrder binary.ByteOrder) ([]uint16, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("segmented LUT data is empty")
	}
	if len(raw)%2 != 0 {
		return nil, fmt.Errorf("segmented LUT data has odd byte length %d", len(raw))
	}
	if byteOrder.Uint16(raw) == 2 {
		return nil, fmt.Errorf("segmented LUT first segment must not be indirect")
	}
	decoder := segmentedLUTDecoder{
		raw:          raw,
		byteOrder:    byteOrder,
		expectedSize: expectedSize,
		active:       make(map[int]bool),
	}
	position := 0
	for position < len(raw) {
		var err error
		position, err = decoder.decodeSegment(position)
		if err != nil {
			return nil, err
		}
	}
	if len(decoder.output) != expectedSize {
		return nil, fmt.Errorf("segmented LUT produced %d entries, want %d", len(decoder.output), expectedSize)
	}
	return decoder.output, nil
}

type segmentedLUTDecoder struct {
	raw          []byte
	byteOrder    binary.ByteOrder
	expectedSize int
	output       []uint16
	active       map[int]bool
}

func (d *segmentedLUTDecoder) decodeSegment(position int) (int, error) {
	if position < 0 || position%2 != 0 || position+4 > len(d.raw) {
		return 0, fmt.Errorf("segmented LUT segment at byte offset %d is truncated or unaligned", position)
	}
	if d.active[position] {
		return 0, fmt.Errorf("segmented LUT indirect segment cycle at byte offset %d", position)
	}
	d.active[position] = true
	defer delete(d.active, position)

	opcode := d.byteOrder.Uint16(d.raw[position:])
	length := int(d.byteOrder.Uint16(d.raw[position+2:]))
	if length == 0 {
		return 0, fmt.Errorf("segmented LUT opcode %d has zero length", opcode)
	}
	payload := position + 4

	switch opcode {
	case 0:
		end := payload + length*2
		if end > len(d.raw) {
			return 0, fmt.Errorf("segmented LUT discrete segment at byte offset %d is truncated", position)
		}
		if err := d.reserve(length); err != nil {
			return 0, err
		}
		for offset := payload; offset < end; offset += 2 {
			d.output = append(d.output, d.byteOrder.Uint16(d.raw[offset:]))
		}
		return end, nil
	case 1:
		if len(d.output) == 0 {
			return 0, fmt.Errorf("segmented LUT linear segment at byte offset %d has no prior value", position)
		}
		if payload+2 > len(d.raw) {
			return 0, fmt.Errorf("segmented LUT linear segment at byte offset %d is truncated", position)
		}
		if err := d.reserve(length); err != nil {
			return 0, err
		}
		start := int(d.output[len(d.output)-1])
		end := int(d.byteOrder.Uint16(d.raw[payload:]))
		for step := 1; step <= length; step++ {
			value := math.Round(float64(start) + float64(end-start)*float64(step)/float64(length))
			d.output = append(d.output, uint16(value))
		}
		return payload + 2, nil
	case 2:
		if payload+4 > len(d.raw) {
			return 0, fmt.Errorf("segmented LUT indirect segment at byte offset %d is truncated", position)
		}
		lowWord := d.byteOrder.Uint16(d.raw[payload:])
		highWord := d.byteOrder.Uint16(d.raw[payload+2:])
		offset := int(uint32(lowWord) | uint32(highWord)<<16)
		if offset < 0 || offset%2 != 0 || offset >= len(d.raw) {
			return 0, fmt.Errorf("segmented LUT indirect byte offset %d is out of range", offset)
		}
		referencedPosition := offset
		for segment := 0; segment < length; segment++ {
			if referencedPosition+2 > len(d.raw) {
				return 0, fmt.Errorf("segmented LUT indirect reference at byte offset %d is truncated", referencedPosition)
			}
			if d.byteOrder.Uint16(d.raw[referencedPosition:]) == 2 {
				return 0, fmt.Errorf("segmented LUT indirect segment at byte offset %d references another indirect segment", position)
			}
			var err error
			referencedPosition, err = d.decodeSegment(referencedPosition)
			if err != nil {
				return 0, err
			}
		}
		return payload + 4, nil
	default:
		return 0, fmt.Errorf("unsupported segmented LUT opcode %d", opcode)
	}
}

func (d *segmentedLUTDecoder) reserve(count int) error {
	if d.expectedSize >= 0 && len(d.output)+count > d.expectedSize {
		return fmt.Errorf("segmented LUT produces more than %d entries", d.expectedSize)
	}
	return nil
}

func stripFramePadding(frames [][]byte) {
	for i := range frames {
		frames[i] = codec.StripTrailingPadding(frames[i])
	}
}

// FragmentSequence builds an encapsulated Pixel Data element with one fragment
// per frame, including a Basic Offset Table that describes the emitted layout;
// offsets stored in a source BOT describe a different fragment layout.
//
// VR selection follows PS3.5 8.2: PixelDataStandard emits OB regardless of Bits
// Allocated, while PixelDataCompatible emits OW for multi-byte payloads so
// writers that do not follow the standard can still interoperate. Fragments stay
// opaque compressed bytes and are never word-swapped.
func FragmentSequence(frames [][]byte, bitsAllocated uint16, mode VRMode) (element.Element, error) {
	if len(frames) == 0 {
		return nil, fmt.Errorf("no frame data provided for fragment sequence")
	}
	if !mode.Valid() {
		return nil, fmt.Errorf("unsupported Pixel Data write VR mode: %d", mode)
	}

	// Rebuild BOT for the fragment layout emitted below: one fragment item per
	// frame. Existing BOT values may refer to a different source fragment layout.
	offsets := make([]uint32, 0, len(frames))
	var runningOffset uint32
	for i, frame := range frames {
		offsets = append(offsets, runningOffset)
		paddedSize := len(frame)
		if paddedSize%2 != 0 {
			paddedSize++
		}
		if uint64(paddedSize) > uint64(math.MaxUint32-8) {
			return nil, fmt.Errorf("fragment too large to represent in BOT at frame %d", i)
		}
		padded := uint32(paddedSize)
		if runningOffset > math.MaxUint32-8-padded {
			return nil, fmt.Errorf("fragment too large to represent in BOT at frame %d", i)
		}
		runningOffset += 8 + padded
	}

	if mode == PixelDataCompatible && bitsAllocated > 8 {
		owf := element.NewOtherWordFragment(tag.PixelData)
		for _, frame := range frames {
			owf.AddFragment(buffer.NewMemory(frame))
		}
		owf.SetOffsetTable(offsets)
		return owf, nil
	}

	obf := element.NewOtherByteFragment(tag.PixelData)
	for _, frame := range frames {
		obf.AddFragment(buffer.NewMemory(frame))
	}
	obf.SetOffsetTable(offsets)
	return obf, nil
}

// FrameCountFromDataset returns the Number of Frames declared by ds, or 1 when
// the attribute is absent or invalid. Callers that need to reject a malformed
// value use the reader paths, which report it as an error.
func FrameCountFromDataset(ds *dataset.Dataset) int {
	count, err := frameCountFromDataset(ds)
	if err != nil {
		return 1
	}
	return count
}

// frameCountFromDataset parses Number of Frames (VR IS). An absent or empty
// attribute means one frame; a present but unparseable or non-positive value is
// an error instead of being silently treated as a single frame.
func frameCountFromDataset(ds *dataset.Dataset) (int, error) {
	if ds == nil {
		return 1, nil
	}
	if !ds.Contains(tag.NumberOfFrames) {
		return 1, nil
	}
	nfStr, err := ds.GetStringWithError(tag.NumberOfFrames)
	if err != nil {
		return 0, fmt.Errorf("invalid Number of Frames: %w", err)
	}
	if strings.TrimSpace(nfStr) == "" {
		return 1, nil
	}
	parsed, err := strconv.Atoi(strings.TrimSpace(nfStr))
	if err != nil || parsed < 1 {
		return 0, fmt.Errorf("invalid Number of Frames %q", nfStr)
	}
	return parsed, nil
}
