// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package writer

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/parser"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
)

func require(t *testing.T, cond bool, format string, args ...any) {
	t.Helper()
	if !cond {
		t.Fatalf(format, args...)
	}
}

func pixelVRElement(pixelTag *tag.Tag, vrCode string, data []byte) element.Element {
	if pixelTag == nil {
		pixelTag = tag.PixelData
	}
	switch vrCode {
	case vr.CodeOB:
		return element.NewOtherByte(pixelTag, data)
	case vr.CodeOW:
		return element.NewOtherWord(pixelTag, data)
	case vr.CodeUN:
		return element.NewUnknown(pixelTag, data)
	case vr.CodeOF:
		return element.NewOtherFloat(pixelTag, data)
	default:
		panic("unsupported test VR " + vrCode)
	}
}

func TestPixelDataEffectiveVRAndSwapUnit(t *testing.T) {
	le, be := binary.LittleEndian, binary.BigEndian
	exLE, exBE := transfer.ExplicitVRLittleEndian, transfer.ExplicitVRBigEndian
	imLE, geBE := transfer.ImplicitVRLittleEndian, transfer.GEPrivateImplicitVRBigEndian
	tests := []struct {
		name      string
		bits      uint16
		pixelTag  *tag.Tag
		vrCode    string
		order     binary.ByteOrder
		value     []byte
		target    *transfer.Syntax
		wantVR    string
		wantValue []byte
	}{
		{"OB16 LE->LE promotes OW", 16, nil, vr.CodeOB, le, []byte{0x34, 0x12, 0x78, 0x56}, exLE, vr.CodeOW, []byte{0x34, 0x12, 0x78, 0x56}},
		{"OB16 BE->LE swaps words", 16, nil, vr.CodeOB, be, []byte{0x12, 0x34, 0x56, 0x78}, exLE, vr.CodeOW, []byte{0x34, 0x12, 0x78, 0x56}},
		{"OB16 LE->BE swaps words", 16, nil, vr.CodeOB, le, []byte{0x34, 0x12, 0x78, 0x56}, exBE, vr.CodeOW, []byte{0x12, 0x34, 0x56, 0x78}},
		{"OB16 unspecified preserved", 16, nil, vr.CodeOB, nil, []byte{0x12, 0x34}, exBE, vr.CodeOW, []byte{0x12, 0x34}},
		{"OB24 BE->LE swaps 2-byte OW words", 24, nil, vr.CodeOB, be, []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06}, exLE, vr.CodeOW, []byte{0x02, 0x01, 0x04, 0x03, 0x06, 0x05}},
		{"OB32 BE->LE swaps 2-byte OW words", 32, nil, vr.CodeOB, be, []byte{1, 2, 3, 4, 5, 6, 7, 8}, exLE, vr.CodeOW, []byte{2, 1, 4, 3, 6, 5, 8, 7}},
		{"OB16 LE->implicit LE preserves", 16, nil, vr.CodeOB, le, []byte{0x34, 0x12}, imLE, "", []byte{0x34, 0x12}},
		{"OB16 LE->GE implicit BE swaps", 16, nil, vr.CodeOB, le, []byte{0x34, 0x12}, geBE, "", []byte{0x12, 0x34}},
		{"OB8 LE->implicit LE implied OW odd", 8, nil, vr.CodeOB, le, []byte{0x11, 0x22, 0x33}, imLE, "", []byte{0x11, 0x22, 0x33, 0x00}},
		{"OB8 LE->GE implicit BE implied OW pads before swap", 8, nil, vr.CodeOB, le, []byte{0x11, 0x22, 0x33}, geBE, "", []byte{0x22, 0x11, 0x00, 0x33}},
		{"explicit OB8 LE stays OB odd", 8, nil, vr.CodeOB, le, []byte{0x11, 0x22, 0x33}, exLE, vr.CodeOB, []byte{0x11, 0x22, 0x33, 0x00}},
		{"explicit OB8 to BE stays OB", 8, nil, vr.CodeOB, le, []byte{0x11, 0x22, 0x33}, exBE, vr.CodeOB, []byte{0x11, 0x22, 0x33, 0x00}},
		{"OW8 LE->LE pads after", 8, nil, vr.CodeOW, le, []byte{0x11, 0x22, 0x33}, exLE, vr.CodeOW, []byte{0x11, 0x22, 0x33, 0x00}},
		{"OW8 LE->BE pads before swap", 8, nil, vr.CodeOW, le, []byte{0x11, 0x22, 0x33}, exBE, vr.CodeOW, []byte{0x22, 0x11, 0x00, 0x33}},
		{"OW8 BE->LE swaps final odd word and pads", 8, nil, vr.CodeOW, be, []byte{0x22, 0x11, 0x33}, exLE, vr.CodeOW, []byte{0x11, 0x22, 0x00, 0x33}},
		{"OW1 LE->BE pads before swap", 1, nil, vr.CodeOW, le, []byte{0xaa, 0x55, 0x01}, exBE, vr.CodeOW, []byte{0x55, 0xaa, 0x00, 0x01}},
		{"OW24 LE->BE two samples swaps words", 24, nil, vr.CodeOW, le, []byte{0x03, 0x02, 0x01, 0x06, 0x05, 0x04}, exBE, vr.CodeOW, []byte{0x02, 0x03, 0x06, 0x01, 0x04, 0x05}},
		{"OW24 BE->LE two samples swaps words", 24, nil, vr.CodeOW, be, []byte{0x02, 0x03, 0x06, 0x01, 0x04, 0x05}, exLE, vr.CodeOW, []byte{0x03, 0x02, 0x01, 0x06, 0x05, 0x04}},
		{"OW32 LE->BE one sample swaps words", 32, nil, vr.CodeOW, le, []byte{0x04, 0x03, 0x02, 0x01}, exBE, vr.CodeOW, []byte{0x03, 0x04, 0x01, 0x02}},
		{"OW32 BE->LE one sample swaps words", 32, nil, vr.CodeOW, be, []byte{0x03, 0x04, 0x01, 0x02}, exLE, vr.CodeOW, []byte{0x04, 0x03, 0x02, 0x01}},
		{"OW24 odd single sample LE->BE pads before swap", 24, nil, vr.CodeOW, le, []byte{0x01, 0x02, 0x03}, exBE, vr.CodeOW, []byte{0x02, 0x01, 0x00, 0x03}},
		{"OW24 odd single sample BE->LE swaps padded word", 24, nil, vr.CodeOW, be, []byte{0x02, 0x01, 0x00, 0x03}, exLE, vr.CodeOW, []byte{0x01, 0x02, 0x03, 0x00}},
		{"missing BitsAllocated keeps OB", 0, nil, vr.CodeOB, be, []byte{0x12, 0x34}, exLE, vr.CodeOB, []byte{0x12, 0x34}},
		{"PixelData UN stays UN", 16, nil, vr.CodeUN, be, []byte{0x12, 0x34}, exLE, vr.CodeUN, []byte{0x12, 0x34}},
		{"PixelData OF swaps floats", 32, nil, vr.CodeOF, be, []byte{1, 2, 3, 4, 5, 6, 7, 8}, exLE, vr.CodeOF, []byte{4, 3, 2, 1, 8, 7, 6, 5}},
		{"FloatPixelData OF ignores BitsAllocated", 16, tag.FloatPixelData, vr.CodeOF, be, []byte{1, 2, 3, 4}, exLE, vr.CodeOF, []byte{4, 3, 2, 1}},
		{"non-PixelData OB ignores BitsAllocated", 16, tag.New(0x7777, 0x0010), vr.CodeOB, be, []byte{0x12, 0x34}, exLE, vr.CodeOB, []byte{0x12, 0x34}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			elem := pixelVRElement(tt.pixelTag, tt.vrCode, tt.value)
			if tt.order != nil {
				element.SetByteOrder(elem, tt.order)
			}
			container := dataset.New()
			if tt.bits != 0 {
				err := container.AddValue(tag.BitsAllocated, tt.bits)
				require(t, err == nil, "AddValue(BitsAllocated) error = %v", err)
			}
			originalVR := elem.ValueRepresentation()
			originalBytes := append([]byte(nil), elem.Buffer().Data()...)
			var output bytes.Buffer
			w := New(tt.target)
			w.writer = &output
			err := w.writeElementIn(elem, container)
			require(t, err == nil, "writeElementIn() error = %v", err)
			encoded := output.Bytes()
			valueOffset := 8
			if tt.target.IsExplicitVR() {
				require(t, string(encoded[4:6]) == tt.wantVR, "wire VR = %q, want %q (bytes % x)", string(encoded[4:6]), tt.wantVR, encoded)
				valueOffset = 12
			}
			require(t, bytes.Equal(encoded[valueOffset:], tt.wantValue), "value bytes = % x, want % x", encoded[valueOffset:], tt.wantValue)
			require(t, elem.ValueRepresentation() == originalVR, "writeElementIn() mutated VR to %s", elem.ValueRepresentation())
			require(t, bytes.Equal(elem.Buffer().Data(), originalBytes), "writeElementIn() mutated buffer to % x", elem.Buffer().Data())
		})
	}
}

func TestPixelDataRejectsPartialMultiByteSamples(t *testing.T) {
	tests := []struct {
		name string
		bits uint16
		elem element.Element
	}{
		{"OB16 odd length", 16, element.NewOtherByte(tag.PixelData, []byte{0x11, 0x22, 0x33})},
		{"OW16 odd length", 16, element.NewOtherWord(tag.PixelData, []byte{0x11, 0x22, 0x33})},
		{"OW missing BitsAllocated odd length", 0, element.NewOtherWord(tag.PixelData, []byte{0x11, 0x22, 0x33})},
		{"OB32 odd word length", 32, element.NewOtherByte(tag.PixelData, []byte{0x11, 0x22, 0x33, 0x44, 0x55})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			container := dataset.New()
			if tt.bits != 0 {
				err := container.AddValue(tag.BitsAllocated, tt.bits)
				require(t, err == nil, "AddValue(BitsAllocated) error = %v", err)
			}
			var output bytes.Buffer
			w := New(transfer.ExplicitVRLittleEndian)
			w.writer = &output
			err := w.writeElementIn(tt.elem, container)
			require(t, err != nil && strings.Contains(err.Error(), "not divisible"), "writeElementIn() error = %v, want divisibility error", err)
			require(t, output.Len() == 0, "wrote %d bytes before rejecting partial sample", output.Len())
		})
	}
}

func TestPixelDataSampleAlignmentValidation(t *testing.T) {
	tests := []struct {
		name      string
		bits      uint16
		value     []byte
		order     binary.ByteOrder
		target    *transfer.Syntax
		wantErr   bool
		wantValue []byte
	}{
		{
			name: "32-bit 6-byte partial sample rejected",
			bits: 32, value: []byte{1, 2, 3, 4, 5, 6},
			order: binary.LittleEndian, target: transfer.ExplicitVRLittleEndian,
			wantErr: true,
		},
		{
			name: "24-bit 4-byte padded single sample accepted",
			bits: 24, value: []byte{0x02, 0x01, 0x00, 0x03},
			order: binary.BigEndian, target: transfer.ExplicitVRLittleEndian,
			wantValue: []byte{0x01, 0x02, 0x03, 0x00},
		},
		{
			name: "24-bit 8-byte partial sample rejected",
			bits: 24, value: []byte{1, 2, 3, 4, 5, 6, 7, 8},
			order: binary.LittleEndian, target: transfer.ExplicitVRLittleEndian,
			wantErr: true,
		},
		{
			name: "24-bit 3-byte unpadded single sample accepted",
			bits: 24, value: []byte{0x01, 0x02, 0x03},
			order: binary.LittleEndian, target: transfer.ExplicitVRBigEndian,
			wantValue: []byte{0x02, 0x01, 0x00, 0x03},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			elem := element.NewOtherWord(tag.PixelData, append([]byte(nil), tt.value...))
			element.SetByteOrder(elem, tt.order)
			container := dataset.New()
			require(t, container.AddValue(tag.BitsAllocated, tt.bits) == nil, "add BitsAllocated")
			var output bytes.Buffer
			w := New(tt.target)
			w.writer = &output
			err := w.writeElementIn(elem, container)
			if tt.wantErr {
				require(t, err != nil, "writeElementIn() error = nil, want partial-sample rejection")
				require(t, strings.Contains(err.Error(), "does not contain whole"), "error = %v, want sample alignment detail", err)
				require(t, output.Len() == 0, "wrote %d bytes before rejecting partial sample", output.Len())
				return
			}
			require(t, err == nil, "writeElementIn() error = %v", err)
			valueOffset := 8
			if tt.target.IsExplicitVR() {
				valueOffset = 12
			}
			require(t, bytes.Equal(output.Bytes()[valueOffset:], tt.wantValue),
				"value bytes = % x, want % x", output.Bytes()[valueOffset:], tt.wantValue)
		})
	}
}

func pixelVRWriteRawElement(buf *bytes.Buffer, order binary.ByteOrder, t *tag.Tag, vrCode string, value []byte) {
	tagBytes := make([]byte, 4)
	order.PutUint16(tagBytes[0:2], t.Group())
	order.PutUint16(tagBytes[2:4], t.Element())
	buf.Write(tagBytes)
	buf.WriteString(vrCode)
	length := uint32(len(value))
	switch vrCode {
	case vr.CodeOB, vr.CodeOW, vr.CodeOF, vr.CodeOD, vr.CodeOL, vr.CodeOV, "SQ", "UC", "UR", "UT", vr.CodeUN:
		buf.Write([]byte{0, 0})
		var b [4]byte
		order.PutUint32(b[:], length)
		buf.Write(b[:])
	default:
		var b [2]byte
		order.PutUint16(b[:], uint16(length)) //nolint:gosec // tiny test values
		buf.Write(b[:])
	}
	buf.Write(value)
}

func pixelVRWireTag(order binary.ByteOrder) []byte {
	b := make([]byte, 4)
	order.PutUint16(b[0:2], tag.PixelData.Group())
	order.PutUint16(b[2:4], tag.PixelData.Element())
	return b
}

func addPixelVRSOPUIDs(t *testing.T, ds *dataset.Dataset) {
	t.Helper()
	err := ds.AddOrUpdate(element.NewString(tag.SOPClassUID, vr.UI, []string{"1.2.840.10008.5.1.4.1.1.2"}))
	require(t, err == nil, "add SOPClassUID: %v", err)
	err = ds.AddOrUpdate(element.NewString(tag.SOPInstanceUID, vr.UI, []string{"1.2.826.0.1.3680043.10.1231.1"}))
	require(t, err == nil, "add SOPInstanceUID: %v", err)
}

func TestPixelDataLegacyOBRoundTripWritesOW(t *testing.T) {
	le, be := binary.LittleEndian, binary.BigEndian
	tests := []struct {
		name      string
		sourceOrd binary.ByteOrder
		sourceVal []byte
		targetTS  *transfer.Syntax
		wantVal   []byte
	}{
		{"explicit LE OB16 to explicit LE", le, []byte{0x34, 0x12, 0x78, 0x56}, transfer.ExplicitVRLittleEndian, []byte{0x34, 0x12, 0x78, 0x56}},
		{"explicit LE OB16 to explicit BE", le, []byte{0x34, 0x12, 0x78, 0x56}, transfer.ExplicitVRBigEndian, []byte{0x12, 0x34, 0x56, 0x78}},
		{"explicit BE OB16 to explicit LE", be, []byte{0x12, 0x34, 0x56, 0x78}, transfer.ExplicitVRLittleEndian, []byte{0x34, 0x12, 0x78, 0x56}},
		{"explicit BE OB16 to explicit BE", be, []byte{0x12, 0x34, 0x56, 0x78}, transfer.ExplicitVRBigEndian, []byte{0x12, 0x34, 0x56, 0x78}},
		{"explicit LE OB16 to GE implicit BE", le, []byte{0x34, 0x12, 0x78, 0x56}, transfer.GEPrivateImplicitVRBigEndian, []byte{0x12, 0x34, 0x56, 0x78}},
		{"explicit LE OB24 to explicit BE", le, []byte{0x03, 0x02, 0x01, 0x06, 0x05, 0x04}, transfer.ExplicitVRBigEndian, []byte{0x02, 0x03, 0x06, 0x01, 0x04, 0x05}},
		{"explicit BE OB24 to explicit LE", be, []byte{0x02, 0x03, 0x06, 0x01, 0x04, 0x05}, transfer.ExplicitVRLittleEndian, []byte{0x03, 0x02, 0x01, 0x06, 0x05, 0x04}},
		{"explicit LE OB32 to explicit BE", le, []byte{0x04, 0x03, 0x02, 0x01}, transfer.ExplicitVRBigEndian, []byte{0x03, 0x04, 0x01, 0x02}},
		{"explicit BE OB32 to explicit LE", be, []byte{0x03, 0x04, 0x01, 0x02}, transfer.ExplicitVRLittleEndian, []byte{0x04, 0x03, 0x02, 0x01}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sourceTS := transfer.ExplicitVRLittleEndian
			bits := byte(16)
			switch len(tt.sourceVal) {
			case 6:
				bits = 24
			case 4:
				bits = 32
			}
			bitsBytes := []byte{bits, 0}
			if tt.sourceOrd == binary.BigEndian {
				sourceTS = transfer.ExplicitVRBigEndian
				bitsBytes = []byte{0, bits}
			}
			var raw bytes.Buffer
			pixelVRWriteRawElement(&raw, tt.sourceOrd, tag.BitsAllocated, vr.CodeUS, bitsBytes)
			pixelVRWriteRawElement(&raw, tt.sourceOrd, tag.PixelData, vr.CodeOB, tt.sourceVal)
			parsed, err := parser.Parse(bytes.NewReader(raw.Bytes()), parser.WithAssumedTransferSyntax(sourceTS))
			require(t, err == nil, "Parse(raw) error = %v", err)
			_, isOB := parsed.Dataset.GetOrNil(tag.PixelData).(*element.OtherByte)
			require(t, isOB, "raw PixelData = %T, want *element.OtherByte", parsed.Dataset.GetOrNil(tag.PixelData))
			addPixelVRSOPUIDs(t, parsed.Dataset)
			var encoded bytes.Buffer
			err = Write(&encoded, parsed.Dataset, WithTransferSyntax(tt.targetTS))
			require(t, err == nil, "Write() error = %v", err)
			wireTag := pixelVRWireTag(tt.targetTS.PixelDataByteOrder())
			if tt.targetTS.IsExplicitVR() {
				require(t, bytes.Contains(encoded.Bytes(), append(wireTag, vr.CodeOW...)), "encoded bytes have no PixelData OW header: % x", encoded.Bytes())
				require(t, !bytes.Contains(encoded.Bytes(), append(wireTag, vr.CodeOB...)), "encoded bytes still have PixelData OB header: % x", encoded.Bytes())
			}
			readBack, err := parser.Parse(bytes.NewReader(encoded.Bytes()), parser.WithStrictVR(true), parser.WithStrictDuplicates(true))
			require(t, err == nil, "strict Parse(written) error = %v", err)
			pixelData := readBack.Dataset.GetOrNil(tag.PixelData)
			_, isOW := pixelData.(*element.OtherWord)
			require(t, isOW, "read-back PixelData = %T, want *element.OtherWord", pixelData)
			got := pixelData.Buffer().Data()
			require(t, bytes.Equal(got, tt.wantVal), "read-back PixelData bytes = % x, want % x (encoded % x)", got, tt.wantVal, encoded.Bytes())
			order, known := element.NumericByteOrder(pixelData)
			firstWord := binary.LittleEndian.Uint16(tt.wantVal)
			if tt.targetTS.PixelDataByteOrder() == binary.BigEndian {
				firstWord = binary.BigEndian.Uint16(tt.wantVal)
			}
			require(t, known && order.Uint16(tt.wantVal) == firstWord, "read-back PixelData byte order = %T (known %v), want first word %#04x", order, known, firstWord)
		})
	}
}

func TestPixelDataNestedIconUsesItsOwnBitsAllocated(t *testing.T) {
	newItem := func(t *testing.T, bits uint16, pixels []byte) *dataset.Dataset {
		ds := dataset.New()
		ds.SetAutoValidate(false)
		err := ds.AddValue(tag.BitsAllocated, bits)
		require(t, err == nil, "add BitsAllocated: %v", err)
		err = ds.Add(element.NewOtherByte(tag.PixelData, pixels))
		require(t, err == nil, "add PixelData: %v", err)
		return ds
	}
	tests := []struct {
		name               string
		rootBits, iconBits uint16
		wantRoot, wantIcon string
	}{
		{"root16 icon8", 16, 8, vr.CodeOW, vr.CodeOB},
		{"root8 icon16", 8, 16, vr.CodeOB, vr.CodeOW},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rootPixel, iconPixel := []byte{0x34, 0x12, 0x78, 0x56}, []byte{0xaa, 0xbb}
			ds := newItem(t, tt.rootBits, append([]byte(nil), rootPixel...))
			addPixelVRSOPUIDs(t, ds)
			icon := newItem(t, tt.iconBits, append([]byte(nil), iconPixel...))
			err := ds.Add(dataset.NewSequenceWithItems(tag.IconImageSequence, []*dataset.Dataset{icon}))
			require(t, err == nil, "add IconImageSequence: %v", err)
			var encoded bytes.Buffer
			err = Write(&encoded, ds, WithTransferSyntax(transfer.ExplicitVRLittleEndian))
			require(t, err == nil, "Write() error = %v", err)
			wireTag := pixelVRWireTag(binary.LittleEndian)
			require(t, bytes.Count(encoded.Bytes(), append(wireTag, tt.wantRoot...)) == 1, "wire %s PixelData count != 1 (bytes % x)", tt.wantRoot, encoded.Bytes())
			require(t, bytes.Count(encoded.Bytes(), append(wireTag, tt.wantIcon...)) == 1, "wire %s PixelData count != 1 (bytes % x)", tt.wantIcon, encoded.Bytes())
			readBack, err := parser.Parse(bytes.NewReader(encoded.Bytes()), parser.WithStrictVR(true), parser.WithStrictDuplicates(true))
			require(t, err == nil, "strict Parse(written) error = %v", err)
			rootElem := readBack.Dataset.GetOrNil(tag.PixelData)
			require(t, rootElem.ValueRepresentation().Code() == tt.wantRoot, "read-back root PixelData VR = %s, want %s", rootElem.ValueRepresentation().Code(), tt.wantRoot)
			require(t, bytes.Equal(rootElem.Buffer().Data(), rootPixel), "read-back root PixelData = % x, want % x", rootElem.Buffer().Data(), rootPixel)
			iconSequence, err := readBack.Dataset.GetSequence(tag.IconImageSequence)
			require(t, err == nil, "GetSequence(IconImageSequence) error = %v", err)
			iconItem := iconSequence.GetItem(0)
			require(t, iconItem.TryGetUInt16(tag.BitsAllocated, 0) == tt.iconBits, "read-back icon BitsAllocated = %d, want %d", iconItem.TryGetUInt16(tag.BitsAllocated, 0), tt.iconBits)
			iconElem := iconItem.GetOrNil(tag.PixelData)
			require(t, iconElem.ValueRepresentation().Code() == tt.wantIcon, "read-back icon PixelData VR = %s, want %s", iconElem.ValueRepresentation().Code(), tt.wantIcon)
			require(t, bytes.Equal(iconElem.Buffer().Data(), iconPixel), "read-back icon PixelData = % x, want % x", iconElem.Buffer().Data(), iconPixel)
		})
	}
}
