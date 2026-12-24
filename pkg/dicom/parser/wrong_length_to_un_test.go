// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package parser

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/serialization"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
)

func TestParseConvertWrongLengthToUN(t *testing.T) {
	// The fixed-width numeric and Other VRs whose values are reinterpreted as
	// UN when their byte length is not a whole multiple of the value unit.
	tests := []struct {
		code           string
		unit           int
		defaultRejects bool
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
		// OD/OF/OL/OV are not rejected by the element factory today; they fail
		// later when the writer tries to swap a partial unit.
		{"OD", vr.OD.UnitSize(), false},
		{"OF", vr.OF.UnitSize(), false},
		{"OL", vr.OL.UnitSize(), false},
		{"OV", vr.OV.UnitSize(), false},
	}

	buildFile := func(vrCode string, value []byte) []byte {
		var file bytes.Buffer
		file.Write(make([]byte, 128))
		file.WriteString("DICM")
		writeExplicitStringElement(&file, tag.TransferSyntaxUID, "UI", []byte(testExplicitVRLittleLE+"\x00"))
		v, err := vr.ParseBytes([]byte(vrCode))
		if err != nil {
			panic(err)
		}
		if v.Is16bitLength() {
			writeExplicitStringElement(&file, tag.New(0x0028, 0x9000), vrCode, value)
		} else {
			writeExplicitLongValueElement(&file, tag.New(0x0028, 0x9000), vrCode, value)
		}
		return file.Bytes()
	}

	for _, tt := range tests {
		t.Run(tt.code, func(t *testing.T) {
			raw := bytes.Repeat([]byte{0xAB}, tt.unit-1)
			_, err := Parse(bytes.NewReader(buildFile(tt.code, raw)))
			if tt.defaultRejects && err == nil {
				t.Fatalf("Parse() accepted %d-byte %s value by default", len(raw), tt.code)
			}
			if !tt.defaultRejects && err != nil {
				t.Fatalf("Parse() rejected %d-byte %s value by default: %v", len(raw), tt.code, err)
			}
			_, err = Parse(bytes.NewReader(buildFile(tt.code, raw)), WithConvertWrongLengthToUN(false))
			if (err != nil) != tt.defaultRejects {
				t.Fatalf("Parse(WithConvertWrongLengthToUN(false)) error = %v, defaultRejects = %v", err, tt.defaultRejects)
			}

			result, err := Parse(bytes.NewReader(buildFile(tt.code, raw)), WithConvertWrongLengthToUN(true))
			if err != nil {
				t.Fatalf("Parse(WithConvertWrongLengthToUN(true)) error = %v", err)
			}
			elem, ok := result.Dataset.Get(tag.New(0x0028, 0x9000))
			if !ok {
				t.Fatal("converted element not found")
			}
			if _, ok := elem.(*element.Unknown); !ok {
				t.Fatalf("element type = %T, want *element.Unknown", elem)
			}
			if got := elem.ValueRepresentation().Code(); got != vr.CodeUN {
				t.Fatalf("VR = %s, want UN", got)
			}
			if got := elem.Buffer().Data(); !bytes.Equal(got, raw) {
				t.Fatalf("buffer = % x, want raw wire bytes % x", got, raw)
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
			validResult, err := Parse(bytes.NewReader(buildFile(tt.code, valid)), WithConvertWrongLengthToUN(true))
			if err != nil {
				t.Fatalf("Parse() rejected whole-unit %s value: %v", tt.code, err)
			}
			validElem, ok := validResult.Dataset.Get(tag.New(0x0028, 0x9000))
			if !ok {
				t.Fatal("whole-unit element not found")
			}
			if got := validElem.ValueRepresentation().Code(); got != tt.code {
				t.Fatalf("whole-unit VR = %s, want %s", got, tt.code)
			}
			if _, ok := validElem.(*element.Unknown); ok {
				t.Fatalf("whole-unit %s value was converted to UN", tt.code)
			}
		})
	}
}

func TestParseConvertWrongLengthToUNPreservesBigEndianWireBytes(t *testing.T) {
	raw := []byte{0x01, 0x02}
	var file bytes.Buffer
	writeExplicitBigEndianElement(&file, tag.New(0x0028, 0x9000), "FD", raw)

	result, err := Parse(bytes.NewReader(file.Bytes()),
		WithAssumedTransferSyntax(transfer.ExplicitVRBigEndian),
		WithConvertWrongLengthToUN(true))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	elem, ok := result.Dataset.Get(tag.New(0x0028, 0x9000))
	if !ok {
		t.Fatal("converted element not found")
	}
	if got := elem.Buffer().Data(); !bytes.Equal(got, raw) {
		t.Fatalf("buffer = % x, want raw big-endian wire bytes % x", got, raw)
	}
	jsonData, err := serialization.ToJSON(result.Dataset)
	if err != nil {
		t.Fatalf("ToJSON() error = %v", err)
	}
	if want := base64.StdEncoding.EncodeToString(raw); !strings.Contains(string(jsonData), want) {
		t.Fatalf("JSON = %s, want unswapped InlineBinary %q", jsonData, want)
	}
}
