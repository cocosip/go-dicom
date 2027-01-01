// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package parser

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"strings"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/serialization"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/io/buffer"
)

func TestParseConvertWrongLengthToUN(t *testing.T) {
	// The fixed-width numeric and Other VRs whose values are reinterpreted as
	// UN when their byte length is not a whole multiple of the value unit.
	tests := []struct {
		code           string
		unit           int
		factoryRejects bool
	}{
		{"AT", vr.AT.UnitSize(), true},
		{"US", vr.US.UnitSize(), true},
		{"SS", vr.SS.UnitSize(), true},
		{"UL", vr.UL.UnitSize(), true},
		{"SL", vr.SL.UnitSize(), true},
		{"FL", vr.FL.UnitSize(), true},
		{"FD", vr.FD.UnitSize(), true},
		{"SV", vr.SV.UnitSize(), true},
		{"UV", vr.UV.UnitSize(), true},
		{"OD", vr.OD.UnitSize(), true},
		{"OF", vr.OF.UnitSize(), true},
		{"OL", vr.OL.UnitSize(), true},
		{"OV", vr.OV.UnitSize(), true},
	}

	for _, tt := range tests {
		t.Run(tt.code, func(t *testing.T) {
			raw := bytes.Repeat([]byte{0xAB}, tt.unit-1)
			build := func(value []byte) []byte {
				return buildExplicitVRFile(func(file *bytes.Buffer) {
					writeExplicitVRValue(file, tag.New(0x0028, 0x9000), tt.code, value)
				})
			}
			wantVR, err := vr.ParseBytes([]byte(tt.code))
			if err != nil {
				panic(err)
			}

			result, err := Parse(bytes.NewReader(build(raw)))
			if err != nil {
				t.Fatalf("Parse() default rejected %d-byte %s value: %v", len(raw), tt.code, err)
			}
			elem := requireElement(t, result, tag.New(0x0028, 0x9000))
			assertWrongLengthUN(t, elem, wantVR, raw)

			explicitResult, err := Parse(bytes.NewReader(build(raw)), WithConvertWrongLengthToUN(true))
			if err != nil {
				t.Fatalf("Parse(WithConvertWrongLengthToUN(true)) error = %v", err)
			}
			assertWrongLengthUN(t, requireElement(t, explicitResult, tag.New(0x0028, 0x9000)), wantVR, raw)

			strictResult, strictErr := Parse(bytes.NewReader(build(raw)), WithConvertWrongLengthToUN(false))
			if tt.factoryRejects {
				if strictErr == nil {
					t.Fatalf("Parse(WithConvertWrongLengthToUN(false)) accepted %d-byte %s value", len(raw), tt.code)
				}
				if !strings.Contains(strictErr.Error(), "not a multiple of") {
					t.Fatalf("Parse(WithConvertWrongLengthToUN(false)) error = %v, want length rejection", strictErr)
				}
			} else {
				if strictErr != nil {
					t.Fatalf("Parse(WithConvertWrongLengthToUN(false)) rejected %d-byte %s value: %v", len(raw), tt.code, strictErr)
				}
				strictElem := requireElement(t, strictResult, tag.New(0x0028, 0x9000))
				if _, ok := strictElem.(*element.Unknown); ok {
					t.Fatalf("%s value was converted to UN with strict opt-out", tt.code)
				}
				if got := strictElem.ValueRepresentation().Code(); got != tt.code {
					t.Fatalf("strict opt-out VR = %s, want %s", got, tt.code)
				}
			}

			jsonData, err := serialization.ToJSON(result.Dataset)
			if err != nil {
				t.Fatalf("ToJSON() error = %v", err)
			}
			if want := base64.StdEncoding.EncodeToString(raw); !strings.Contains(string(jsonData), want) {
				t.Fatalf("JSON = %s, want InlineBinary %q", jsonData, want)
			}
			xmlData, err := serialization.ToXML(result.Dataset)
			if err != nil {
				t.Fatalf("ToXML() error = %v", err)
			}
			if want := base64.StdEncoding.EncodeToString(raw); !strings.Contains(string(xmlData), want) {
				t.Fatalf("XML = %s, want InlineBinary %q", xmlData, want)
			}

			valid := bytes.Repeat([]byte{0xAB}, tt.unit)
			validResult, err := Parse(bytes.NewReader(build(valid)))
			if err != nil {
				t.Fatalf("Parse() rejected whole-unit %s value: %v", tt.code, err)
			}
			validElem := requireElement(t, validResult, tag.New(0x0028, 0x9000))
			if got := validElem.ValueRepresentation().Code(); got != tt.code {
				t.Fatalf("whole-unit VR = %s, want %s", got, tt.code)
			}
			if _, ok := validElem.(*element.Unknown); ok {
				t.Fatalf("whole-unit %s value was converted to UN", tt.code)
			}
		})
	}
}

func TestConvertWrongLengthToUNDefaultAndExplicitOptOut(t *testing.T) {
	if !newParseContext().convertWrongLengthToUN {
		t.Fatal("convertWrongLengthToUN default = false, want true")
	}
	if newParseContext(WithConvertWrongLengthToUN(false)).convertWrongLengthToUN {
		t.Fatal("convertWrongLengthToUN = true after explicit false, want false")
	}
}

func TestParseWrongLengthToUNEvenLengthsAndFollowingElement(t *testing.T) {
	for _, code := range []string{"UL", "FD"} {
		wantVR, err := vr.ParseBytes([]byte(code))
		if err != nil {
			panic(err)
		}
		for _, length := range []int{2, 6} {
			t.Run(fmt.Sprintf("%s_len_%d", code, length), func(t *testing.T) {
				raw := bytes.Repeat([]byte{0xAB}, length)
				file := buildExplicitVRFile(func(buf *bytes.Buffer) {
					writeExplicitVRValue(buf, tag.New(0x0028, 0x9000), code, raw)
					writeExplicitStringElement(buf, tag.Rows, "US", []byte{0x34, 0x12})
				})
				result, err := Parse(bytes.NewReader(file))
				if err != nil {
					t.Fatalf("Parse() error = %v", err)
				}
				assertWrongLengthUN(t, requireElement(t, result, tag.New(0x0028, 0x9000)), wantVR, raw)
				rows, err := result.Dataset.GetUInt16(tag.Rows, 0)
				if err != nil {
					t.Fatalf("GetUInt16(Rows) error = %v", err)
				}
				if rows != 0x1234 {
					t.Fatalf("Rows = %#x, want 0x1234 after converted element", rows)
				}
			})
		}
	}
}

func TestParseWrongLengthToUNDistinguishesGenuineUN(t *testing.T) {
	genuineRaw := []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06}
	malformedRaw := []byte{0x07, 0x08}
	genuineTag := tag.New(0x0028, 0x9000)
	malformedTag := tag.New(0x0028, 0x9001)
	file := buildExplicitVRFile(func(buf *bytes.Buffer) {
		writeExplicitLongValueElement(buf, genuineTag, "UN", genuineRaw)
		writeExplicitStringElement(buf, malformedTag, "UL", malformedRaw)
	})
	result, err := Parse(bytes.NewReader(file))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	genuine := requireElement(t, result, genuineTag)
	genuineUnknown, ok := genuine.(*element.Unknown)
	if !ok {
		t.Fatalf("genuine UN type = %T, want *element.Unknown", genuine)
	}
	if got := genuineUnknown.WrongLengthVR(); got != nil {
		t.Fatalf("genuine UN WrongLengthVR() = %v, want nil", got)
	}
	if got := genuineUnknown.Length(); got != uint32(len(genuineRaw)) {
		t.Fatalf("genuine UN length = %d, want %d", got, len(genuineRaw))
	}
	if got := genuineUnknown.GetData(); !bytes.Equal(got, genuineRaw) {
		t.Fatalf("genuine UN buffer = % x, want % x", got, genuineRaw)
	}
	assertWrongLengthUN(t, requireElement(t, result, malformedTag), vr.UL, malformedRaw)
}

func TestParseWrongLengthToUNNestedSequence(t *testing.T) {
	raw := []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06}
	malformedTag := tag.New(0x0028, 0x9000)
	var item bytes.Buffer
	writeExplicitVRValue(&item, malformedTag, "FD", raw)
	writeExplicitStringElement(&item, tag.Rows, "US", []byte{0x02, 0x00})
	file := buildExplicitVRFile(func(buf *bytes.Buffer) {
		writeExplicitDefinedSequence(buf, tag.ReferencedSeriesSequence, item.Bytes())
	})
	result, err := Parse(bytes.NewReader(file))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	sequence, err := result.Dataset.GetSequence(tag.ReferencedSeriesSequence)
	if err != nil || sequence.Count() != 1 {
		t.Fatalf("GetSequence() error = %v, count = %d; want one item", err, sequence.Count())
	}
	itemDS := sequence.GetItem(0)
	assertWrongLengthUN(t, requireElementFromDataset(t, itemDS, malformedTag), vr.FD, raw)
	rows, err := itemDS.GetUInt16(tag.Rows, 0)
	if err != nil || rows != 2 {
		t.Fatalf("nested Rows = %d, error = %v; want 2", rows, err)
	}
}

func TestParseWrongLengthToUNPreservesBigEndianWireBytes(t *testing.T) {
	raw := []byte{0x01, 0x02}
	var file bytes.Buffer
	writeExplicitBigEndianElement(&file, tag.New(0x0028, 0x9000), "FD", raw)

	result, err := Parse(bytes.NewReader(file.Bytes()),
		WithAssumedTransferSyntax(transfer.ExplicitVRBigEndian))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	elem := requireElement(t, result, tag.New(0x0028, 0x9000))
	assertWrongLengthUN(t, elem, vr.FD, raw)
	jsonData, err := serialization.ToJSON(result.Dataset)
	if err != nil {
		t.Fatalf("ToJSON() error = %v", err)
	}
	if want := base64.StdEncoding.EncodeToString(raw); !strings.Contains(string(jsonData), want) {
		t.Fatalf("JSON = %s, want unswapped InlineBinary %q", jsonData, want)
	}
}

func TestParseWrongLengthToUNPreservesLazyBuffer(t *testing.T) {
	raw := []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06}
	malformedTag := tag.New(0x0028, 0x9000)
	file := buildExplicitVRFile(func(buf *bytes.Buffer) {
		writeExplicitVRValue(buf, malformedTag, "FD", raw)
		writeExplicitStringElement(buf, tag.Rows, "US", []byte{0x02, 0x00})
	})
	result, err := Parse(bytes.NewReader(file),
		WithLargeObjectSize(4),
		WithReadOption(ReadDefault))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	elem := requireElement(t, result, malformedTag)
	lazy, ok := elem.Buffer().(*buffer.LazyByteBuffer)
	if !ok {
		t.Fatalf("buffer = %T, want *buffer.LazyByteBuffer", elem.Buffer())
	}
	if lazy.IsLoaded() {
		t.Fatal("wrong-length lazy buffer was loaded eagerly")
	}
	if got := elem.Length(); got != uint32(len(raw)) {
		t.Fatalf("Length() = %d, want %d", got, len(raw))
	}
	assertWrongLengthUN(t, elem, vr.FD, raw)
	if !lazy.IsLoaded() {
		t.Fatal("lazy buffer was not loaded when data was read")
	}
	rows, err := result.Dataset.GetUInt16(tag.Rows, 0)
	if err != nil || rows != 2 {
		t.Fatalf("Rows = %d, error = %v; want 2", rows, err)
	}
}

func TestParseWrongLengthToUNNeverConvertsStrictGroups(t *testing.T) {
	t.Run("file meta group 0002", func(t *testing.T) {
		var file bytes.Buffer
		file.Write(make([]byte, 128))
		file.WriteString("DICM")
		writeExplicitStringElement(&file, tag.TransferSyntaxUID, "UI", []byte(testExplicitVRLittleLE+"\x00"))
		writeExplicitStringElement(&file, tag.New(0x0002, 0x0100), "US", []byte{0xAB})
		for _, opts := range [][]Option{
			nil,
			{WithConvertWrongLengthToUN(true)},
			{WithConvertWrongLengthToUN(false)},
		} {
			_, err := Parse(bytes.NewReader(file.Bytes()), opts...)
			if err == nil || !strings.Contains(err.Error(), "not a multiple of") {
				t.Fatalf("Parse(%v) error = %v, want strict length error for meta group", opts, err)
			}
		}
	})

	t.Run("command group 0000", func(t *testing.T) {
		var file bytes.Buffer
		_ = binary.Write(&file, binary.LittleEndian, uint16(0x0000))
		_ = binary.Write(&file, binary.LittleEndian, uint16(0x0800))
		_ = binary.Write(&file, binary.LittleEndian, uint32(1))
		file.WriteByte(0xAB)
		for _, opts := range [][]Option{
			{WithAssumedTransferSyntax(transfer.ImplicitVRLittleEndian)},
			{WithAssumedTransferSyntax(transfer.ImplicitVRLittleEndian), WithConvertWrongLengthToUN(true)},
			{WithAssumedTransferSyntax(transfer.ImplicitVRLittleEndian), WithConvertWrongLengthToUN(false)},
		} {
			_, err := Parse(bytes.NewReader(file.Bytes()), opts...)
			if err == nil || !strings.Contains(err.Error(), "not a multiple of") {
				t.Fatalf("Parse(%v) error = %v, want strict length error for command group", opts, err)
			}
		}
	})
}

func buildExplicitVRFile(write func(*bytes.Buffer)) []byte {
	var file bytes.Buffer
	file.Write(make([]byte, 128))
	file.WriteString("DICM")
	writeExplicitStringElement(&file, tag.TransferSyntaxUID, "UI", []byte(testExplicitVRLittleLE+"\x00"))
	write(&file)
	return file.Bytes()
}

func writeExplicitVRValue(buf *bytes.Buffer, tg *tag.Tag, code string, value []byte) {
	v, err := vr.ParseBytes([]byte(code))
	if err != nil {
		panic(err)
	}
	if v.Is16bitLength() {
		writeExplicitStringElement(buf, tg, code, value)
		return
	}
	writeExplicitLongValueElement(buf, tg, code, value)
}

func writeExplicitDefinedSequence(buf *bytes.Buffer, tg *tag.Tag, item []byte) {
	_ = binary.Write(buf, binary.LittleEndian, tg.Group())
	_ = binary.Write(buf, binary.LittleEndian, tg.Element())
	buf.WriteString("SQ")
	_ = binary.Write(buf, binary.LittleEndian, uint16(0))
	_ = binary.Write(buf, binary.LittleEndian, uint32(8+len(item)))
	_ = binary.Write(buf, binary.LittleEndian, uint16(0xFFFE))
	_ = binary.Write(buf, binary.LittleEndian, uint16(0xE000))
	_ = binary.Write(buf, binary.LittleEndian, uint32(len(item)))
	buf.Write(item)
}

func requireElement(t *testing.T, result *ParseResult, tg *tag.Tag) element.Element {
	t.Helper()
	elem, ok := result.Dataset.Get(tg)
	if !ok {
		t.Fatalf("element %s not found", tg)
	}
	return elem
}

func requireElementFromDataset(t *testing.T, ds interface {
	Get(*tag.Tag) (element.Element, bool)
}, tg *tag.Tag) element.Element {
	t.Helper()
	elem, ok := ds.Get(tg)
	if !ok {
		t.Fatalf("element %s not found", tg)
	}
	return elem
}

func assertWrongLengthUN(t *testing.T, elem element.Element, wantVR *vr.VR, raw []byte) {
	t.Helper()
	unknown, ok := elem.(*element.Unknown)
	if !ok {
		t.Fatalf("element type = %T, want *element.Unknown", elem)
	}
	if got := unknown.ValueRepresentation().Code(); got != vr.CodeUN {
		t.Fatalf("VR = %s, want UN", got)
	}
	original := unknown.WrongLengthVR()
	if original == nil || original.Code() != wantVR.Code() {
		t.Fatalf("WrongLengthVR() = %v, want %s", original, wantVR.Code())
	}
	if original.UnitSize() != wantVR.UnitSize() {
		t.Fatalf("WrongLengthVR().UnitSize() = %d, want %d", original.UnitSize(), wantVR.UnitSize())
	}
	if got := unknown.Length(); got != uint32(len(raw)) {
		t.Fatalf("Length() = %d, want %d", got, len(raw))
	}
	if got := unknown.Buffer().Data(); !bytes.Equal(got, raw) {
		t.Fatalf("buffer = % x, want raw wire bytes % x", got, raw)
	}
}
