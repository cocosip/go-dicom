// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package writer

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/parser"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
)

// TestPixelDataOBStreamByteOrder pins the byte order of valid 1- and 8-bit
// Pixel Data OB elements promoted to OW by an implicit VR target. OB is a
// logical byte stream with no word order, so the parser's big-endian marker
// must not swap it when writing implicit VR little endian, while the same
// stream must still be pair-swapped for GE's implicit VR big-endian syntax.
func TestPixelDataOBStreamByteOrder(t *testing.T) {
	stream := []byte{0x11, 0x22, 0x33, 0x44}
	swapped := []byte{0x22, 0x11, 0x44, 0x33}
	tests := []struct {
		name          string
		bitsAllocated uint16
		sourceVR      string
		elemTag       *tag.Tag
		sourceOrder   binary.ByteOrder
		parseBE       bool
		value         []byte
		target        *transfer.Syntax
		wantValue     []byte
	}{
		{
			name:          "parsed BE 8-bit OB to implicit LE keeps logical stream",
			bitsAllocated: 8, sourceVR: "OB", parseBE: true, value: stream,
			target: transfer.ImplicitVRLittleEndian, wantValue: stream,
		},
		{
			name:          "parsed BE 8-bit OB to GE implicit BE pair swaps",
			bitsAllocated: 8, sourceVR: "OB", parseBE: true, value: stream,
			target: transfer.GEPrivateImplicitVRBigEndian, wantValue: swapped,
		},
		{
			name:          "unmarked 8-bit OB to GE implicit BE pair swaps",
			bitsAllocated: 8, sourceVR: "OB", value: stream,
			target: transfer.GEPrivateImplicitVRBigEndian, wantValue: swapped,
		},
		{
			name:          "parsed BE 1-bit OB to implicit LE keeps logical stream",
			bitsAllocated: 1, sourceVR: "OB", parseBE: true, value: stream,
			target: transfer.ImplicitVRLittleEndian, wantValue: stream,
		},
		{
			name:          "parsed BE 1-bit OB to GE implicit BE pair swaps",
			bitsAllocated: 1, sourceVR: "OB", parseBE: true, value: stream,
			target: transfer.GEPrivateImplicitVRBigEndian, wantValue: swapped,
		},
		{
			name:          "unmarked 1-bit OB to GE implicit BE pair swaps",
			bitsAllocated: 1, sourceVR: "OB", value: stream,
			target: transfer.GEPrivateImplicitVRBigEndian, wantValue: swapped,
		},
		{
			name:          "parsed BE 8-bit OB odd to implicit LE pads tail",
			bitsAllocated: 8, sourceVR: "OB", parseBE: true, value: []byte{0x11, 0x22, 0x33},
			target: transfer.ImplicitVRLittleEndian, wantValue: []byte{0x11, 0x22, 0x33, 0x00},
		},
		{
			name:          "unmarked 8-bit OB odd to GE implicit BE pads before swap",
			bitsAllocated: 8, sourceVR: "OB", value: []byte{0x11, 0x22, 0x33},
			target: transfer.GEPrivateImplicitVRBigEndian, wantValue: []byte{0x22, 0x11, 0x00, 0x33},
		},
		{
			name:          "parsed BE 16-bit OB still swaps as OW",
			bitsAllocated: 16, sourceVR: "OB", parseBE: true, value: stream,
			target: transfer.ImplicitVRLittleEndian, wantValue: swapped,
		},
		{
			name:          "missing BitsAllocated OB keeps marker rule",
			bitsAllocated: 0, sourceVR: "OB", sourceOrder: binary.BigEndian, value: stream,
			target: transfer.ImplicitVRLittleEndian, wantValue: swapped,
		},
		{
			name:          "regular OB ignores pixel stream rule",
			bitsAllocated: 8, sourceVR: "OB", elemTag: tag.New(0x7777, 0x0010), sourceOrder: binary.BigEndian, value: stream,
			target: transfer.ExplicitVRLittleEndian, wantValue: stream,
		},
		{
			name:          "parsed BE 8-bit OW still swaps as OW",
			bitsAllocated: 8, sourceVR: "OW", parseBE: true, value: stream,
			target: transfer.ImplicitVRLittleEndian, wantValue: swapped,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var container *dataset.Dataset
			var elem element.Element
			if tt.parseBE {
				container, elem = parseOBStreamExplicitBE(t, tt.bitsAllocated, tt.sourceVR, tt.value)
			} else {
				container = dataset.New()
				if tt.bitsAllocated != 0 {
					if err := container.Add(element.NewUnsignedShort(tag.BitsAllocated, []uint16{tt.bitsAllocated})); err != nil {
						t.Fatalf("add BitsAllocated: %v", err)
					}
				}
				elemTag := tt.elemTag
				if elemTag == nil {
					elemTag = tag.PixelData
				}
				if tt.sourceVR == "OW" {
					elem = element.NewOtherWord(elemTag, append([]byte(nil), tt.value...))
				} else {
					elem = element.NewOtherByte(elemTag, append([]byte(nil), tt.value...))
				}
				if tt.sourceOrder != nil {
					element.SetByteOrder(elem, tt.sourceOrder)
				}
			}

			var output bytes.Buffer
			w := New(tt.target)
			w.writer = &output
			if err := w.writeElementIn(elem, container); err != nil {
				t.Fatalf("writeElementIn() error = %v", err)
			}
			valueOffset := 8
			if tt.target.IsExplicitVR() {
				valueOffset = 12
			}
			encoded := output.Bytes()
			if len(encoded) < valueOffset {
				t.Fatalf("encoded element too short: % x", encoded)
			}
			if got := encoded[valueOffset:]; !bytes.Equal(got, tt.wantValue) {
				t.Fatalf("value bytes = % x, want % x", got, tt.wantValue)
			}
		})
	}
}

func parseOBStreamExplicitBE(t *testing.T, bitsAllocated uint16, vrCode string, value []byte) (*dataset.Dataset, element.Element) {
	t.Helper()
	var raw bytes.Buffer
	if bitsAllocated != 0 {
		writeOBStreamExplicitBE(&raw, tag.BitsAllocated, "US", binary.BigEndian.AppendUint16(nil, bitsAllocated))
	}
	writeOBStreamExplicitBE(&raw, tag.PixelData, vrCode, value)
	result, err := parser.Parse(bytes.NewReader(raw.Bytes()), parser.WithAssumedTransferSyntax(transfer.ExplicitVRBigEndian))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	elem, ok := result.Dataset.Get(tag.PixelData)
	if !ok {
		t.Fatal("parsed dataset has no PixelData")
	}
	return result.Dataset, elem
}

func writeOBStreamExplicitBE(buf *bytes.Buffer, t *tag.Tag, code string, value []byte) {
	_ = binary.Write(buf, binary.BigEndian, t.Group())
	_ = binary.Write(buf, binary.BigEndian, t.Element())
	_, _ = buf.WriteString(code)
	switch code {
	case "OB", "OW", "OF", "OD", "OL", "OV", "SQ", "UC", "UR", "UT", "UN":
		_ = binary.Write(buf, binary.BigEndian, uint16(0))
		_ = binary.Write(buf, binary.BigEndian, uint32(len(value))) //nolint:gosec // test values are tiny
	default:
		_ = binary.Write(buf, binary.BigEndian, uint16(len(value))) //nolint:gosec // test values are tiny
	}
	_, _ = buf.Write(value)
}
