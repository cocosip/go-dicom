// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package serialization

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/parser"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/io/buffer"
)

func failingLazy(t *testing.T, size uint32) buffer.ByteBuffer {
	t.Helper()
	buf, err := buffer.NewLazySizedWithError(size, func() ([]byte, error) {
		return nil, errors.New("boom")
	})
	if err != nil {
		t.Fatalf("NewLazySizedWithError() error = %v", err)
	}
	return buf
}

func TestToJSONAndXMLSurfaceDeferredBufferReadFailures(t *testing.T) {
	tests := []struct {
		name string
		buf  func(t *testing.T) buffer.ByteBuffer
	}{
		{name: "sized lazy", buf: func(t *testing.T) buffer.ByteBuffer { return failingLazy(t, 4) }},
		{
			name: "range over failing lazy",
			buf: func(t *testing.T) buffer.ByteBuffer {
				ranged, err := buffer.NewRange(failingLazy(t, 4), 0, 4)
				if err != nil {
					t.Fatalf("NewRange() error = %v", err)
				}
				return ranged
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ds := dataset.NewWithTransferSyntax(transfer.ExplicitVRLittleEndian)
			if err := ds.Add(element.NewOtherByteFromBuffer(tag.PixelData, tc.buf(t))); err != nil {
				t.Fatalf("Add() error = %v", err)
			}
			if _, err := ToJSON(ds); err == nil {
				t.Fatal("ToJSON() error = nil, want deferred read failure")
			}
			if _, err := ToXML(ds); err == nil {
				t.Fatal("ToXML() error = nil, want deferred read failure")
			}
		})
	}
}

func TestToJSONAndXMLSurfaceFileReadFailures(t *testing.T) {
	path := filepath.Join(t.TempDir(), "value.bin")
	if err := os.WriteFile(path, []byte{1, 2, 3, 4}, 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	fileBuf, err := buffer.NewFileAt(path, 0, 4)
	if err != nil {
		t.Fatalf("NewFileAt() error = %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatalf("Remove() error = %v", err)
	}

	ds := dataset.NewWithTransferSyntax(transfer.ExplicitVRLittleEndian)
	if err := ds.Add(element.NewOtherByteFromBuffer(tag.PixelData, fileBuf)); err != nil {
		t.Fatalf("Add() error = %v", err)
	}
	if _, err := ToJSON(ds); err == nil {
		t.Fatal("ToJSON() error = nil, want file read failure")
	}
	if _, err := ToXML(ds); err == nil {
		t.Fatal("ToXML() error = nil, want file read failure")
	}
}

func TestToJSONAndXMLSurfaceLazyStringReadFailures(t *testing.T) {
	ds := dataset.NewWithTransferSyntax(transfer.ExplicitVRLittleEndian)
	ds.SetAutoValidate(false) // the failing value is the point of this test
	elem, err := element.NewElementFromBuffer(tag.TextValue, vr.UT, failingLazy(t, 4), nil)
	if err != nil {
		t.Fatalf("NewElementFromBuffer() error = %v", err)
	}
	if err := ds.Add(elem); err != nil {
		t.Fatalf("Add() error = %v", err)
	}
	if _, err := ToJSON(ds); err == nil {
		t.Fatal("ToJSON() error = nil, want deferred string read failure")
	}
	if _, err := ToXML(ds); err == nil {
		t.Fatal("ToXML() error = nil, want deferred string read failure")
	}
}

func TestToJSONAndXMLSurfaceLazyNumericReadFailures(t *testing.T) {
	ds := dataset.NewWithTransferSyntax(transfer.ExplicitVRLittleEndian)
	elem, err := element.NewElementFromBuffer(tag.Rows, vr.US, failingLazy(t, 2), nil)
	if err != nil {
		t.Fatalf("NewElementFromBuffer() error = %v", err)
	}
	if err := ds.Add(elem); err != nil {
		t.Fatalf("Add() error = %v", err)
	}
	if _, err := ToJSON(ds); err == nil {
		t.Fatal("ToJSON() error = nil, want deferred numeric read failure")
	}
	if _, err := ToXML(ds); err == nil {
		t.Fatal("ToXML() error = nil, want deferred numeric read failure")
	}
}

// TestToJSONAndXMLSerializeFragmentSequencesAsInlineBinary verifies that
// encapsulated Pixel Data is serialized as the PS3.5 A.4 Value Field that
// PS3.18 F.2.7 and PS3.19 A.1.5 define as InlineBinary, for every fragment
// sequence representation and with identical bytes from both writers.
func TestToJSONAndXMLSerializeFragmentSequencesAsInlineBinary(t *testing.T) {
	// Basic Offset Table Item (FFFE,E000) with length 8 and offsets 0, 10.
	// Fragment "AA": Item (FFFE,E000) length 2.
	// Fragment "BB": Item (FFFE,E000) length 4 (padded).
	// Sequence Delimitation Item (FFFE,E0DD) length 0.
	want := []byte{
		0xFE, 0xFF, 0x00, 0xE0, 0x08, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x0A, 0x00, 0x00, 0x00,
		0xFE, 0xFF, 0x00, 0xE0, 0x02, 0x00, 0x00, 0x00, 'A', 'A',
		0xFE, 0xFF, 0x00, 0xE0, 0x04, 0x00, 0x00, 0x00, 'B', 'B', 'B', 0x00,
		0xFE, 0xFF, 0xDD, 0xE0, 0x00, 0x00, 0x00, 0x00,
	}

	elements := map[string]func() (element.Element, *element.FragmentSequence){
		"OB fragment": func() (element.Element, *element.FragmentSequence) {
			obf := element.NewOtherByteFragment(tag.PixelData)
			return obf, obf.FragmentSequence
		},
		"OW fragment": func() (element.Element, *element.FragmentSequence) {
			owf := element.NewOtherWordFragment(tag.PixelData)
			return owf, owf.FragmentSequence
		},
		"raw fragment sequence": func() (element.Element, *element.FragmentSequence) {
			seq := element.NewFragmentSequence(tag.PixelData, vr.OW)
			return seq, seq
		},
	}
	for name, newElement := range elements {
		t.Run(name, func(t *testing.T) {
			elem, sequence := newElement()
			sequence.SetOffsetTable([]uint32{0, 10})
			sequence.AddFragment(buffer.NewMemory([]byte("AA")))
			sequence.AddFragment(buffer.NewMemory([]byte("BBB")))

			ds := dataset.NewWithTransferSyntax(transfer.ExplicitVRLittleEndian)
			if err := ds.Add(elem); err != nil {
				t.Fatalf("Add() error = %v", err)
			}

			jsonData, err := ToJSON(ds)
			if err != nil {
				t.Fatalf("ToJSON() error = %v", err)
			}
			if got := jsonInlineBinary(t, jsonData, tag.PixelData); !bytes.Equal(got, want) {
				t.Fatalf("ToJSON() InlineBinary = %x, want %x", got, want)
			}

			xmlData, err := ToXML(ds)
			if err != nil {
				t.Fatalf("ToXML() error = %v", err)
			}
			if got := xmlInlineBinary(t, xmlData, tag.PixelData); !bytes.Equal(got, want) {
				t.Fatalf("ToXML() InlineBinary = %x, want %x", got, want)
			}
		})
	}
}

// TestToJSONAndXMLSerializeParsedFragmentSequence verifies that a fragment
// sequence parsed from a file, whose fragments are file backed, serializes
// through the fragment accessors.
func TestToJSONAndXMLSerializeParsedFragmentSequence(t *testing.T) {
	result, err := parser.ParseFile(filepath.Join("..", "..", "..", "test-data", "HasFragmentSequence.dcm"))
	if err != nil {
		t.Fatalf("ParseFile() error = %v", err)
	}
	pixelData, ok := result.Dataset.Get(tag.PixelData)
	if !ok {
		t.Fatal("parsed dataset has no Pixel Data")
	}
	var sequence *element.FragmentSequence
	switch value := pixelData.(type) {
	case *element.OtherByteFragment:
		sequence = value.FragmentSequence
	case *element.OtherWordFragment:
		sequence = value.FragmentSequence
	case *element.FragmentSequence:
		sequence = value
	}
	if sequence == nil {
		t.Fatalf("parsed Pixel Data = %T, want a fragment sequence", pixelData)
	}
	if sequence.FragmentCount() == 0 {
		t.Fatal("parsed fragment sequence has no fragments")
	}

	jsonData, err := ToJSON(result.Dataset)
	if err != nil {
		t.Fatalf("ToJSON() error = %v", err)
	}
	jsonBinary := jsonInlineBinary(t, jsonData, tag.PixelData)
	// PS3.5 A.4: the Value Field begins with the Basic Offset Table Item tag.
	if len(jsonBinary) < 8 ||
		binary.LittleEndian.Uint16(jsonBinary[0:2]) != 0xFFFE ||
		binary.LittleEndian.Uint16(jsonBinary[2:4]) != 0xE000 ||
		binary.LittleEndian.Uint32(jsonBinary[4:8]) != uint32(len(sequence.OffsetTable())*4) {
		t.Fatalf("ToJSON() InlineBinary = %x, want a leading Basic Offset Table Item", jsonBinary)
	}

	xmlData, err := ToXML(result.Dataset)
	if err != nil {
		t.Fatalf("ToXML() error = %v", err)
	}
	if got := xmlInlineBinary(t, xmlData, tag.PixelData); !bytes.Equal(got, jsonBinary) {
		t.Fatalf("ToXML() InlineBinary = %x, want the JSON bytes %x", got, jsonBinary)
	}
}

// TestToJSONAndXMLRejectElementsWithoutValueBuffer keeps the buffer-read error
// for an element that genuinely has no value buffer at all.
func TestToJSONAndXMLRejectElementsWithoutValueBuffer(t *testing.T) {
	ds := dataset.NewWithTransferSyntax(transfer.ExplicitVRLittleEndian)
	ds.SetAutoValidate(false) // the missing buffer is the point of this test
	if err := ds.Add(bufferlessElement{}); err != nil {
		t.Fatalf("Add() error = %v", err)
	}
	if _, err := ToJSON(ds); err == nil || !strings.Contains(err.Error(), "no value buffer") {
		t.Fatalf("ToJSON() error = %v, want no value buffer", err)
	}
	if _, err := ToXML(ds); err == nil || !strings.Contains(err.Error(), "no value buffer") {
		t.Fatalf("ToXML() error = %v, want no value buffer", err)
	}
}

// bufferlessElement is an element like element.Sequence that has no value
// buffer, unlike the standard binary elements which store buffer.Empty.
type bufferlessElement struct{}

func (bufferlessElement) Tag() *tag.Tag               { return tag.WaveformData }
func (bufferlessElement) ValueRepresentation() *vr.VR { return vr.OW }
func (bufferlessElement) Buffer() buffer.ByteBuffer   { return nil }
func (bufferlessElement) Length() uint32              { return 0 }
func (bufferlessElement) Count() int                  { return 0 }
func (bufferlessElement) String() string              { return "OW with no buffer" }
func (bufferlessElement) Validate() error             { return nil }

// jsonInlineBinary returns the InlineBinary bytes of the element with the given
// tag in a DICOM JSON document.
func jsonInlineBinary(t *testing.T, data []byte, target *tag.Tag) []byte {
	t.Helper()
	var document map[string]struct {
		InlineBinary string `json:"InlineBinary"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatalf("json.Unmarshal() error = %v", err)
	}
	key := fmt.Sprintf("%04X%04X", target.Group(), target.Element())
	entry, ok := document[key]
	if !ok || entry.InlineBinary == "" {
		t.Fatalf("JSON document has no InlineBinary for %s", key)
	}
	decoded, err := base64.StdEncoding.DecodeString(entry.InlineBinary)
	if err != nil {
		t.Fatalf("DecodeString() error = %v", err)
	}
	return decoded
}

// xmlInlineBinary returns the InlineBinary bytes of the attribute with the given
// tag in a Native DICOM Model document.
func xmlInlineBinary(t *testing.T, data []byte, target *tag.Tag) []byte {
	t.Helper()
	var document struct {
		Attributes []struct {
			Tag          string `xml:"tag,attr"`
			InlineBinary string `xml:"InlineBinary"`
		} `xml:"DicomAttribute"`
	}
	if err := xml.Unmarshal(data, &document); err != nil {
		t.Fatalf("xml.Unmarshal() error = %v", err)
	}
	key := fmt.Sprintf("%04X%04X", target.Group(), target.Element())
	for _, attribute := range document.Attributes {
		if attribute.Tag != key || attribute.InlineBinary == "" {
			continue
		}
		decoded, err := base64.StdEncoding.DecodeString(attribute.InlineBinary)
		if err != nil {
			t.Fatalf("DecodeString() error = %v", err)
		}
		return decoded
	}
	t.Fatalf("XML document has no InlineBinary for %s", key)
	return nil
}
