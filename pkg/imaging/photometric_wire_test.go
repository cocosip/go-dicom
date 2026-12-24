// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package imaging

import (
	"bytes"
	"encoding/binary"
	"image/color"
	"strings"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/parser"
	"github.com/cocosip/go-dicom/pkg/dicom/pixel"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
)

// TestRenderFrameImageReadsNullPaddedPhotometricInterpretationFromWire
// exercises the full path from a DICOM byte stream with a NUL-padded CS value
// through dataset parsing to frame rendering and its polarity.
func TestRenderFrameImageReadsNullPaddedPhotometricInterpretationFromWire(t *testing.T) {
	writeElement := func(buf *bytes.Buffer, tg *tag.Tag, vrCode string, value []byte) {
		_ = binary.Write(buf, binary.LittleEndian, tg.Group())
		_ = binary.Write(buf, binary.LittleEndian, tg.Element())
		buf.WriteString(vrCode)
		switch vrCode {
		case "OB", "OW", "OF", "OD", "OL", "OV", "SQ", "UC", "UR", "UT", "UN":
			_ = binary.Write(buf, binary.LittleEndian, uint16(0))
			_ = binary.Write(buf, binary.LittleEndian, uint32(len(value)))
		default:
			_ = binary.Write(buf, binary.LittleEndian, uint16(len(value)))
		}
		buf.Write(value)
	}
	u16 := func(value uint16) []byte {
		b := make([]byte, 2)
		binary.LittleEndian.PutUint16(b, value)
		return b
	}
	fileBytes := func(rawPhotometric string) []byte {
		var file bytes.Buffer
		file.Write(make([]byte, 128))
		file.WriteString("DICM")
		writeElement(&file, tag.TransferSyntaxUID, "UI", []byte("1.2.840.10008.1.2.1\x00"))
		writeElement(&file, tag.SamplesPerPixel, "US", u16(1))
		writeElement(&file, tag.PhotometricInterpretation, "CS", []byte(rawPhotometric))
		writeElement(&file, tag.Rows, "US", u16(1))
		writeElement(&file, tag.Columns, "US", u16(2))
		writeElement(&file, tag.BitsAllocated, "US", u16(8))
		writeElement(&file, tag.BitsStored, "US", u16(8))
		writeElement(&file, tag.HighBit, "US", u16(7))
		writeElement(&file, tag.PixelRepresentation, "US", u16(0))
		writeElement(&file, tag.WindowCenter, "DS", []byte("128 "))
		writeElement(&file, tag.WindowWidth, "DS", []byte("256 "))
		writeElement(&file, tag.PixelData, "OB", []byte{0, 255})
		return file.Bytes()
	}

	tests := []struct {
		name string
		raw  string
		want [2]uint8
	}{
		{pixel.Monochrome2.Value, "MONOCHROME2\x00", [2]uint8{0, 255}},
		{pixel.Monochrome1.Value, "MONOCHROME1\x00", [2]uint8{255, 0}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := parser.Parse(bytes.NewReader(fileBytes(tt.raw)))
			if err != nil {
				t.Fatalf("Parse() error = %v", err)
			}
			if got := result.Dataset.TryGetString(tag.PhotometricInterpretation); got != strings.TrimRight(tt.raw, "\x00") {
				t.Fatalf("PhotometricInterpretation = %q, want NUL padding trimmed", got)
			}
			dicomImage, err := NewDicomImageFromParseResult(result)
			if err != nil {
				t.Fatalf("NewDicomImageFromParseResult() error = %v", err)
			}
			rendered, err := dicomImage.RenderFrameImage(0)
			if err != nil {
				t.Fatalf("RenderFrameImage(0) error = %v", err)
			}
			for x, want := range tt.want {
				if got := color.GrayModel.Convert(rendered.At(x, 0)).(color.Gray).Y; got != want {
					t.Fatalf("pixel %d = %d, want %d", x, got, want)
				}
			}
		})
	}
}
