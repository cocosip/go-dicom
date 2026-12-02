// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

// Package endian provides byte-order representation and swap utilities.
package endian

import (
	"encoding/binary"
	"fmt"
)

// Endian represents the byte order of binary data.
type Endian int

const (
	// Little represents little-endian byte order.
	// This is the most common byte order in DICOM.
	Little Endian = iota

	// Big represents big-endian byte order.
	Big

	// Network represents network byte order (big-endian).
	Network = Big
)

var native = func() Endian {
	// binary.LittleEndian decodes {0x01, 0x00} as 1 on every platform, so it
	// cannot detect the host byte order. Encode 1 in the host byte order instead.
	buf := [2]byte{}
	binary.NativeEndian.PutUint16(buf[:], 1)
	if buf[0] == 1 {
		return Little
	}
	return Big
}()

// Native returns the byte order of the local machine.
func Native() Endian {
	return native
}

// String returns the string representation of the endianness.
func (e Endian) String() string {
	switch e {
	case Little:
		return "Little Endian"
	case Big:
		return "Big Endian"
	default:
		return "Unknown Endian"
	}
}

// IsBig returns true if the endianness is big-endian.
func (e Endian) IsBig() bool {
	return e == Big
}

// IsLittle returns true if the endianness is little-endian.
func (e Endian) IsLittle() bool {
	return e == Little
}

// Opposite returns the endianness that swaps byte order relative to e.
func (e Endian) Opposite() Endian {
	if e == Big {
		return Little
	}
	return Big
}

// ByteOrder returns the binary.ByteOrder corresponding to this endianness.
func (e Endian) ByteOrder() binary.ByteOrder {
	if e == Big {
		return binary.BigEndian
	}
	return binary.LittleEndian
}

// SwapUint16 swaps the byte order of a uint16 value.
func SwapUint16(value uint16) uint16 {
	return (value >> 8) | (value << 8)
}

// SwapUint32 swaps the byte order of a uint32 value.
func SwapUint32(value uint32) uint32 {
	return ((value & 0x000000ff) << 24) |
		((value & 0x0000ff00) << 8) |
		((value & 0x00ff0000) >> 8) |
		((value & 0xff000000) >> 24)
}

// SwapUint64 swaps the byte order of a uint64 value.
func SwapUint64(value uint64) uint64 {
	return ((value & 0x00000000000000ff) << 56) |
		((value & 0x000000000000ff00) << 40) |
		((value & 0x0000000000ff0000) << 24) |
		((value & 0x00000000ff000000) << 8) |
		((value & 0x000000ff00000000) >> 8) |
		((value & 0x0000ff0000000000) >> 24) |
		((value & 0x00ff000000000000) >> 40) |
		((value & 0xff00000000000000) >> 56)
}

// SwapInt16 swaps the byte order of an int16 value.
func SwapInt16(value int16) int16 {
	return int16(SwapUint16(uint16(value))) // #nosec G115 -- safe bit pattern conversion
}

// SwapInt32 swaps the byte order of an int32 value.
func SwapInt32(value int32) int32 {
	return int32(SwapUint32(uint32(value))) // #nosec G115 -- safe bit pattern conversion
}

// SwapInt64 swaps the byte order of an int64 value.
func SwapInt64(value int64) int64 {
	return int64(SwapUint64(uint64(value))) // #nosec G115 -- safe bit pattern conversion
}

// SwapBytes swaps bytes in a byte slice in groups of bytesToSwap bytes.
// For example, SwapBytes(2, data) swaps every pair of bytes.
func SwapBytes(bytesToSwap int, data []byte) {
	SwapBytesN(bytesToSwap, data, len(data))
}

// CopyAndSwap returns a copy of data with each complete group reversed.
func CopyAndSwap(bytesToSwap int, data []byte) []byte {
	result := append([]byte(nil), data...)
	SwapBytes(bytesToSwap, result)
	return result
}

// ConvertEndianness returns an independently owned copy with every complete
// 2-, 4-, or 8-byte sample reversed. Unlike CopyAndSwap, it rejects an
// unsupported sample size or a partial trailing sample.
func ConvertEndianness(data []byte, bytesPerSample int) ([]byte, error) {
	switch bytesPerSample {
	case 2, 4, 8:
	default:
		return nil, fmt.Errorf("unsupported bytes per sample: %d", bytesPerSample)
	}
	if len(data)%bytesPerSample != 0 {
		return nil, fmt.Errorf("data length %d not divisible by bytes per sample %d", len(data), bytesPerSample)
	}
	result := make([]byte, len(data))
	copy(result, data)
	SwapBytes(bytesPerSample, result)
	return result, nil
}

// SwapBytesN swaps bytes in a byte slice in groups of bytesToSwap bytes,
// processing up to count bytes.
func SwapBytesN(bytesToSwap int, data []byte, count int) {
	if bytesToSwap <= 1 || count <= 0 {
		return
	}
	if count > len(data) {
		count = len(data)
	}

	if bytesToSwap == 2 {
		swapBytes2(data, count)
		return
	}

	if bytesToSwap == 4 {
		swapBytes4(data, count)
		return
	}

	// General case for other byte sizes
	limit := count - (count % bytesToSwap)
	for i := 0; i < limit; i += bytesToSwap {
		// Reverse bytes in this group
		for j := 0; j < bytesToSwap/2; j++ {
			data[i+j], data[i+bytesToSwap-1-j] = data[i+bytesToSwap-1-j], data[i+j]
		}
	}
}

// swapBytes2 swaps bytes in pairs (optimized for 2-byte swaps).
func swapBytes2(data []byte, count int) {
	limit := count - (count % 2)
	for i := 0; i < limit; i += 2 {
		data[i], data[i+1] = data[i+1], data[i]
	}
}

// swapBytes4 swaps bytes in groups of 4 (optimized for 4-byte swaps).
func swapBytes4(data []byte, count int) {
	limit := count - (count % 4)
	for i := 0; i < limit; i += 4 {
		data[i], data[i+3] = data[i+3], data[i]
		data[i+1], data[i+2] = data[i+2], data[i+1]
	}
}
