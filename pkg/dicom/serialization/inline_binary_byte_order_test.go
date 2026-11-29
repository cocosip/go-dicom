// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package serialization

import (
	"bytes"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/parser"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/dicom/writer"
)

// TestFromJSONAndFromXMLRestoreLittleEndianInlineBinaryByteOrder verifies that
// InlineBinary is read as little endian (PS3.18 F.2.7). An Explicit VR Big
// Endian write must byte-swap the value; before the byte order was recorded the
// writer emitted the little-endian bytes unchanged.
func TestFromJSONAndFromXMLRestoreLittleEndianInlineBinaryByteOrder(t *testing.T) {
	source := dataset.NewWithTransferSyntax(transfer.ExplicitVRLittleEndian)
	// The writer needs a Part 10 identifying pair for a dataset it writes on its
	// own, independent of the binary value under test.
	for _, elem := range []element.Element{
		element.NewString(tag.SOPClassUID, vr.UI, []string{"1.2.840.10008.5.1.4.1.1.2"}),
		element.NewString(tag.SOPInstanceUID, vr.UI, []string{"2.25.146"}),
		element.NewOtherWord(tag.PixelData, []byte{0x01, 0x02, 0x03, 0x04}),
	} {
		if err := source.Add(elem); err != nil {
			t.Fatalf("Add(%s) error = %v", elem.Tag(), err)
		}
	}

	jsonData, err := ToJSON(source)
	if err != nil {
		t.Fatalf("ToJSON() error = %v", err)
	}
	fromJSON, err := FromJSON(jsonData)
	if err != nil {
		t.Fatalf("FromJSON() error = %v", err)
	}

	xmlData, err := ToXML(source)
	if err != nil {
		t.Fatalf("ToXML() error = %v", err)
	}
	fromXML, err := FromXML(xmlData)
	if err != nil {
		t.Fatalf("FromXML() error = %v", err)
	}

	want := []byte{0x02, 0x01, 0x04, 0x03}
	for name, ds := range map[string]*dataset.Dataset{"JSON": fromJSON, "XML": fromXML} {
		t.Run(name, func(t *testing.T) {
			ds.SetInternalTransferSyntax(transfer.ExplicitVRBigEndian)

			var encoded bytes.Buffer
			if err := writer.Write(&encoded, ds); err != nil {
				t.Fatalf("writer.Write() error = %v", err)
			}
			parsed, err := parser.Parse(bytes.NewReader(encoded.Bytes()))
			if err != nil {
				t.Fatalf("parser.Parse() error = %v", err)
			}
			parsedElement, ok := parsed.Dataset.Get(tag.PixelData)
			if !ok {
				t.Fatal("round-tripped dataset has no Pixel Data")
			}
			otherWord, ok := parsedElement.(*element.OtherWord)
			if !ok {
				t.Fatalf("round-tripped Pixel Data = %T, want *element.OtherWord", parsedElement)
			}
			if !bytes.Equal(otherWord.GetData(), want) {
				t.Fatalf("big-endian OW value = % x, want % x (InlineBinary little-endian bytes were not swapped)",
					otherWord.GetData(), want)
			}
		})
	}
}
