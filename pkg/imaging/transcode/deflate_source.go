// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package transcode

import (
	"compress/flate"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"
)

const (
	// maxDeflateMetaElements bounds the file meta information walked before the
	// deflate stream starts.
	maxDeflateMetaElements = 4096
	// maxDeflateMetaBytes bounds the same walk by size, so a malformed file
	// cannot make the offset search run through the whole image.
	maxDeflateMetaBytes = 64 << 20
	// deflateCopyBuffer is the staging buffer of the inflate pass.
	deflateCopyBuffer = 1 << 20
)

// deflateStreamOffset walks the file meta information: Deflated Explicit VR
// Little Endian keeps the file meta uncompressed and deflates only the dataset
// (PS3.5 A.5), so the stream starts at the first element of a group other than
// 0002.
func deflateStreamOffset(file *os.File) (int64, error) {
	var header [132]byte
	if _, err := io.ReadFull(file, header[:]); err != nil {
		return 0, fmt.Errorf("read header: %w", err)
	}
	if string(header[128:]) != "DICM" {
		return 0, fmt.Errorf("deflated source is not a Part 10 file: no DICM marker")
	}

	offset := int64(132)
	for i := 0; i < maxDeflateMetaElements; i++ {
		if offset > maxDeflateMetaBytes {
			return 0, fmt.Errorf("file meta information exceeds %d bytes", maxDeflateMetaBytes)
		}
		var elementTag [4]byte
		if _, err := io.ReadFull(file, elementTag[:]); err != nil {
			return 0, fmt.Errorf("read file meta tag at offset %d: %w", offset, err)
		}
		if binary.LittleEndian.Uint16(elementTag[:2]) != 0x0002 {
			// The first dataset element: the deflate stream starts here.
			return offset, nil
		}

		var elementVR [2]byte
		if _, err := io.ReadFull(file, elementVR[:]); err != nil {
			return 0, fmt.Errorf("read file meta VR at offset %d: %w", offset, err)
		}
		headerLength := int64(8)
		valueLength := uint32(0)
		if longValueLengthVR(string(elementVR[:])) {
			var rest [6]byte
			if _, err := io.ReadFull(file, rest[:]); err != nil {
				return 0, fmt.Errorf("read file meta length at offset %d: %w", offset, err)
			}
			valueLength = binary.LittleEndian.Uint32(rest[2:])
			headerLength = 12
		} else {
			var rest [2]byte
			if _, err := io.ReadFull(file, rest[:]); err != nil {
				return 0, fmt.Errorf("read file meta length at offset %d: %w", offset, err)
			}
			valueLength = uint32(binary.LittleEndian.Uint16(rest[:]))
		}
		if valueLength == 0xFFFFFFFF {
			return 0, fmt.Errorf("file meta element at offset %d has undefined length", offset)
		}
		if _, err := file.Seek(int64(valueLength), io.SeekCurrent); err != nil {
			return 0, fmt.Errorf("seek past file meta value at offset %d: %w", offset, err)
		}
		offset += headerLength + int64(valueLength)
	}
	return 0, fmt.Errorf("file meta information has more than %d elements", maxDeflateMetaElements)
}

// longValueLengthVR reports whether vr encodes a 2-byte reserved field followed
// by a 32-bit value length (PS3.5 7.1.2).
func longValueLengthVR(vr string) bool {
	switch vr {
	case "OB", "OD", "OF", "OL", "OV", "OW", "SQ", "SV", "UC", "UN", "UR", "UT", "UV":
		return true
	default:
		return false
	}
}

// inflateDeflatedSource writes the deflated dataset of srcPath into a scratch
// file as a plain Explicit VR Little Endian dataset, which the parser can then
// read lazily.
//
// A deflate stream cannot be addressed by offset, so the parser would otherwise
// hold the whole dataset in memory. The inflation runs through a fixed buffer, so
// memory stays constant regardless of the image size. The returned cleanup
// function closes and removes the scratch file.
func (t *Transcoder) inflateDeflatedSource(ctx context.Context, srcPath string) (string, func(), error) {
	file, err := os.Open(srcPath)
	if err != nil {
		return "", nil, fmt.Errorf("open %s: %w", srcPath, err)
	}
	defer func() { _ = file.Close() }()

	offset, err := deflateStreamOffset(file)
	if err != nil {
		return "", nil, fmt.Errorf("%s: %w", srcPath, err)
	}
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return "", nil, fmt.Errorf("%s: seek to deflated dataset: %w", srcPath, err)
	}

	out, err := os.CreateTemp(t.scratchDir, "go-dicom-inflate-*")
	if err != nil {
		return "", nil, fmt.Errorf("create scratch file: %w", err)
	}
	scratchPath := out.Name()
	discard := func() {
		_ = out.Close()
		_ = os.Remove(scratchPath)
	}

	inflater := flate.NewReader(file)
	defer func() { _ = inflater.Close() }()

	buffer := make([]byte, deflateCopyBuffer)
	for {
		if err := ctx.Err(); err != nil {
			discard()
			return "", nil, err
		}
		n, readErr := inflater.Read(buffer)
		if n > 0 {
			if _, err := out.Write(buffer[:n]); err != nil {
				discard()
				return "", nil, fmt.Errorf("write scratch file: %w", err)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			discard()
			return "", nil, fmt.Errorf("inflate %s: %w", srcPath, readErr)
		}
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(scratchPath)
		return "", nil, fmt.Errorf("close scratch file: %w", err)
	}
	return scratchPath, func() { _ = os.Remove(scratchPath) }, nil
}
