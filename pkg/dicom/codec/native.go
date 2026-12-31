// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package codec

import (
	"context"
	"encoding/binary"
	"fmt"

	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
)

const contextCopyChunkSize = 64 * 1024

// NativeCodec handles uncompressed pixel data with various transfer syntaxes.
// This codec supports:
// - Implicit VR Little Endian
// - Explicit VR Little Endian
// - Explicit VR Big Endian
type NativeCodec struct {
	transferSyntax *transfer.Syntax
	isBigEndian    bool
}

// NewNativeCodec creates a new Native (uncompressed) codec.
func NewNativeCodec(ts *transfer.Syntax) *NativeCodec {
	isBigEndian := false
	if ts != nil {
		isBigEndian = ts.PixelDataByteOrder() == binary.BigEndian
	}
	return &NativeCodec{
		transferSyntax: ts,
		isBigEndian:    isBigEndian,
	}
}

// NewImplicitVRLittleEndianCodec creates a codec for Implicit VR Little Endian.
func NewImplicitVRLittleEndianCodec() *NativeCodec {
	return &NativeCodec{
		transferSyntax: transfer.ImplicitVRLittleEndian,
		isBigEndian:    false,
	}
}

// NewExplicitVRLittleEndianCodec creates a codec for Explicit VR Little Endian.
func NewExplicitVRLittleEndianCodec() *NativeCodec {
	return &NativeCodec{
		transferSyntax: transfer.ExplicitVRLittleEndian,
		isBigEndian:    false,
	}
}

// NewExplicitVRBigEndianCodec creates a codec for Explicit VR Big Endian.
func NewExplicitVRBigEndianCodec() *NativeCodec {
	return &NativeCodec{
		transferSyntax: transfer.ExplicitVRBigEndian,
		isBigEndian:    true,
	}
}

// Name returns the codec name.
func (c *NativeCodec) Name() string {
	if c.isBigEndian {
		return "Native Big Endian"
	}
	return "Native Little Endian"
}

// TransferSyntax returns the transfer syntax this codec handles.
func (c *NativeCodec) TransferSyntax() *transfer.Syntax {
	return c.transferSyntax
}

// DefaultParameters returns default parameters for this codec.
func (c *NativeCodec) DefaultParameters() Parameters {
	return NativeParameters{}
}

// Encode encodes pixel data from oldPixelData to newPixelData.
// For native (uncompressed) codec, this is essentially a copy operation with potential byte swapping.
func (c *NativeCodec) Encode(ctx context.Context, oldPixelData FrameSource, newPixelData FrameSink, parameters Parameters) error {
	return c.copyFrames(ctx, oldPixelData, newPixelData, parameters, "encode")
}

// Decode decodes pixel data from oldPixelData to newPixelData.
// For native (uncompressed) codec, this is essentially a copy operation with potential byte swapping.
func (c *NativeCodec) Decode(ctx context.Context, oldPixelData FrameSource, newPixelData FrameSink, parameters Parameters) error {
	return c.copyFrames(ctx, oldPixelData, newPixelData, parameters, "decode")
}

// copyFrames copies every frame between two native pixel-data containers,
// swapping bytes as the codec's transfer syntax requires. Encoding and decoding
// are the same operation for an uncompressed codec; operation only names the
// direction in error messages.
func (c *NativeCodec) copyFrames(ctx context.Context, oldPixelData FrameSource, newPixelData FrameSink, parameters Parameters, operation string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if oldPixelData == nil || newPixelData == nil {
		return fmt.Errorf("source and destination pixel data must not be nil")
	}
	params, err := nativeParameters(parameters)
	if err != nil {
		return err
	}

	frameInfo := oldPixelData.FrameInfo()
	frameCount := oldPixelData.FrameCount()

	// Process each frame
	for i := 0; i < frameCount; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		// Frame returns an independently owned copy, which lets convertFrame hand
		// the buffer straight to the sink when no conversion is needed.
		srcFrame, err := oldPixelData.Frame(ctx, i)
		if err != nil {
			return fmt.Errorf("failed to get frame %d: %w", i, err)
		}

		dstFrame, err := c.convertFrame(ctx, srcFrame, frameInfo, params)
		if err != nil {
			return fmt.Errorf("failed to %s frame %d: %w", operation, i, err)
		}

		if err := addOwnedFrame(ctx, newPixelData, dstFrame); err != nil {
			return fmt.Errorf("failed to add frame %d: %w", i, err)
		}
	}

	return nil
}

// frameSinkOwned is implemented by sinks that take ownership of a frame buffer
// instead of copying it (pkg/imaging/pixeldata.Data). The codec ports stay
// copy-based for every other sink.
type frameSinkOwned interface {
	AddFrameOwned([]byte) error
}

// addOwnedFrame gives frame to sink, avoiding the sink's defensive copy when it
// can take ownership.
func addOwnedFrame(ctx context.Context, sink FrameSink, frame []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if owned, ok := sink.(frameSinkOwned); ok {
		return owned.AddFrameOwned(frame)
	}
	return sink.AddFrame(ctx, frame)
}

// convertFrame returns one frame, applying word byte swapping when the codec's
// transfer syntax requires it. Encoding and decoding share it because both
// convert between native byte orders by reversing each multi-byte sample.
//
// src must be an independently owned frame buffer: when no conversion is
// needed it is returned as the result instead of being copied.
func (c *NativeCodec) convertFrame(ctx context.Context, src []byte, info FrameInfo, params NativeParameters) ([]byte, error) {
	if len(src) == 0 {
		return nil, fmt.Errorf("source frame data must not be empty")
	}
	// Bits Allocated is the host byte-swap sample width used by the native codec
	// (16-bit words or whole 24/32-bit samples). This is the frame-level codec
	// contract; wire-level OW conversion remains 16-bit word based.
	bytesAllocated := info.BitDepth.BytesAllocated()

	// Multi-byte native Pixel Data uses OW and may need word byte swapping.
	shouldSwap := bytesAllocated != 1
	if shouldSwap {
		switch params.ByteSwap {
		case ByteSwapDisabled:
			shouldSwap = false
		case ByteSwapEnabled:
			shouldSwap = true
		default:
			shouldSwap = c.isBigEndian
		}
	}
	if !shouldSwap {
		// src is already in the codec's byte order and owned by the caller.
		return src, ctx.Err()
	}

	dst := make([]byte, len(src))
	if err := c.swapSampleBytes(ctx, src, dst, bytesAllocated); err != nil {
		return nil, err
	}
	return dst, nil
}

// swapSampleBytes reverses the byte order of each native sample. A 16-bit
// sample is one OW word; a 24- or 32-bit sample spans multiple bytes and must be
// reversed as a whole so its numeric value survives the transfer syntax change.
func (c *NativeCodec) swapSampleBytes(ctx context.Context, src, dst []byte, bytesPerSample int) error {
	if len(src) != len(dst) {
		return fmt.Errorf("source and destination buffers must be same length")
	}
	switch bytesPerSample {
	case 2:
		if len(src)%2 != 0 {
			return fmt.Errorf("data length %d is not aligned to 16-bit OW words", len(src))
		}
		return c.swap16(ctx, src, dst)
	case 3:
		if len(src)%3 != 0 {
			return fmt.Errorf("data length %d is not aligned to 24-bit samples", len(src))
		}
		const chunkSize = contextCopyChunkSize - contextCopyChunkSize%3
		for i := 0; i < len(src); i += 3 {
			if i%chunkSize == 0 {
				if err := ctx.Err(); err != nil {
					return err
				}
			}
			dst[i] = src[i+2]
			dst[i+1] = src[i+1]
			dst[i+2] = src[i]
		}
		return nil
	case 4:
		if len(src)%4 != 0 {
			return fmt.Errorf("data length %d is not aligned to 32-bit samples", len(src))
		}
		for i := 0; i < len(src); i += 4 {
			if i%contextCopyChunkSize == 0 {
				if err := ctx.Err(); err != nil {
					return err
				}
			}
			dst[i] = src[i+3]
			dst[i+1] = src[i+2]
			dst[i+2] = src[i+1]
			dst[i+3] = src[i]
		}
		return nil
	default:
		return fmt.Errorf("unsupported sample width %d bytes for byte swapping", bytesPerSample)
	}
}

// swap16 swaps bytes within each 16-bit OW word.
func (c *NativeCodec) swap16(ctx context.Context, src, dst []byte) error {
	for i := 0; i < len(src); i += 2 {
		if i%contextCopyChunkSize == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		if i+1 >= len(src) {
			return fmt.Errorf("incomplete 16-bit sample at offset %d", i)
		}
		dst[i] = src[i+1]
		dst[i+1] = src[i]
	}
	return nil
}

// ReadUint16 reads a uint16 value from the buffer at the specified offset,
// respecting the codec's endianness.
func (c *NativeCodec) ReadUint16(data []byte, offset int) (uint16, error) {
	if offset+2 > len(data) {
		return 0, fmt.Errorf("offset %d out of range for buffer length %d", offset, len(data))
	}

	if c.isBigEndian {
		return binary.BigEndian.Uint16(data[offset:]), nil
	}
	return binary.LittleEndian.Uint16(data[offset:]), nil
}

// ReadUint32 reads a uint32 value from the buffer at the specified offset,
// respecting the codec's endianness.
func (c *NativeCodec) ReadUint32(data []byte, offset int) (uint32, error) {
	if offset+4 > len(data) {
		return 0, fmt.Errorf("offset %d out of range for buffer length %d", offset, len(data))
	}

	if c.isBigEndian {
		return binary.BigEndian.Uint32(data[offset:]), nil
	}
	return binary.LittleEndian.Uint32(data[offset:]), nil
}

// WriteUint16 writes a uint16 value to the buffer at the specified offset,
// respecting the codec's endianness.
func (c *NativeCodec) WriteUint16(data []byte, offset int, value uint16) error {
	if offset+2 > len(data) {
		return fmt.Errorf("offset %d out of range for buffer length %d", offset, len(data))
	}

	if c.isBigEndian {
		binary.BigEndian.PutUint16(data[offset:], value)
	} else {
		binary.LittleEndian.PutUint16(data[offset:], value)
	}
	return nil
}

// WriteUint32 writes a uint32 value to the buffer at the specified offset,
// respecting the codec's endianness.
func (c *NativeCodec) WriteUint32(data []byte, offset int, value uint32) error {
	if offset+4 > len(data) {
		return fmt.Errorf("offset %d out of range for buffer length %d", offset, len(data))
	}

	if c.isBigEndian {
		binary.BigEndian.PutUint32(data[offset:], value)
	} else {
		binary.LittleEndian.PutUint32(data[offset:], value)
	}
	return nil
}
