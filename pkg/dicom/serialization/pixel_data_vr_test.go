// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package serialization

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/io/buffer"
)

func decodedSerializedPixelData(t *testing.T, format string, data []byte, target *tag.Tag) (string, []byte) {
	t.Helper()
	key := fmt.Sprintf("%04X%04X", target.Group(), target.Element())
	switch format {
	case formatJSON:
		var document map[string]struct {
			VR           string `json:"vr"`
			InlineBinary string `json:"InlineBinary"`
		}
		if err := json.Unmarshal(data, &document); err != nil {
			t.Fatalf("json.Unmarshal() error = %v", err)
		}
		entry, ok := document[key]
		if !ok {
			t.Fatalf("JSON document has no element %s", key)
		}
		decoded, err := base64.StdEncoding.DecodeString(entry.InlineBinary)
		if err != nil {
			t.Fatalf("decode JSON InlineBinary: %v", err)
		}
		return entry.VR, decoded
	case formatXML:
		var document struct {
			Attributes []struct {
				Tag          string `xml:"tag,attr"`
				VR           string `xml:"vr,attr"`
				InlineBinary string `xml:"InlineBinary"`
			} `xml:"DicomAttribute"`
		}
		if err := xml.Unmarshal(data, &document); err != nil {
			t.Fatalf("xml.Unmarshal() error = %v", err)
		}
		for _, attribute := range document.Attributes {
			if attribute.Tag != key {
				continue
			}
			decoded, err := base64.StdEncoding.DecodeString(attribute.InlineBinary)
			if err != nil {
				t.Fatalf("decode XML InlineBinary: %v", err)
			}
			return attribute.VR, decoded
		}
		t.Fatalf("XML document has no attribute %s", key)
	}
	t.Fatalf("unknown format %q", format)
	return "", nil
}

func TestSerializedNativePixelDataVRAndByteOrder(t *testing.T) {
	otherTag := tag.New(0x7776, 0x0010)
	tests := []struct {
		name          string
		target        *tag.Tag
		newElement    func([]byte) element.Element
		inputVR       string
		bitsAllocated uint16
		input         []byte
		wantVR        string
		wantData      []byte
	}{
		{
			name:          "mislabeled OB above 8 bits becomes OW and swaps to little endian",
			target:        tag.PixelData,
			newElement:    func(b []byte) element.Element { return element.NewOtherByte(tag.PixelData, b) },
			inputVR:       vr.CodeOB,
			bitsAllocated: 16,
			input:         []byte{0x12, 0x34},
			wantVR:        vr.CodeOW,
			wantData:      []byte{0x34, 0x12},
		},
		{
			name:          "mislabeled 32-bit OB swaps per OW word",
			target:        tag.PixelData,
			newElement:    func(b []byte) element.Element { return element.NewOtherByte(tag.PixelData, b) },
			inputVR:       vr.CodeOB,
			bitsAllocated: 32,
			input:         []byte{0x01, 0x02, 0x03, 0x04},
			wantVR:        vr.CodeOW,
			wantData:      []byte{0x02, 0x01, 0x04, 0x03},
		},
		{
			name:          "OB at 8 bits stays OB unchanged",
			target:        tag.PixelData,
			newElement:    func(b []byte) element.Element { return element.NewOtherByte(tag.PixelData, b) },
			inputVR:       vr.CodeOB,
			bitsAllocated: 8,
			input:         []byte{0x12, 0x34},
			wantVR:        vr.CodeOB,
			wantData:      []byte{0x12, 0x34},
		},
		{
			name:          "OW at 8 bits stays OW",
			target:        tag.PixelData,
			newElement:    func(b []byte) element.Element { return element.NewOtherWord(tag.PixelData, b) },
			inputVR:       vr.CodeOW,
			bitsAllocated: 8,
			input:         []byte{0x12, 0x34},
			wantVR:        vr.CodeOW,
			wantData:      []byte{0x34, 0x12},
		},
		{
			name:          "non-PixelData UN stays UN unchanged",
			target:        otherTag,
			newElement:    func(b []byte) element.Element { return element.NewUnknown(otherTag, b) },
			inputVR:       vr.CodeUN,
			bitsAllocated: 16,
			input:         []byte{0x12, 0x34},
			wantVR:        vr.CodeUN,
			wantData:      []byte{0x12, 0x34},
		},
		{
			name:          "non-PixelData OB stays OB unchanged",
			target:        otherTag,
			newElement:    func(b []byte) element.Element { return element.NewOtherByte(otherTag, b) },
			inputVR:       vr.CodeOB,
			bitsAllocated: 16,
			input:         []byte{0x12, 0x34},
			wantVR:        vr.CodeOB,
			wantData:      []byte{0x12, 0x34},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			elem := tt.newElement(append([]byte(nil), tt.input...))
			element.SetByteOrder(elem, binary.BigEndian)
			ds := dataset.New()
			if err := ds.Add(elem); err != nil {
				t.Fatalf("Dataset.Add() error = %v", err)
			}
			if err := ds.AddValue(tag.BitsAllocated, tt.bitsAllocated); err != nil {
				t.Fatalf("Dataset.AddValue(BitsAllocated) error = %v", err)
			}

			for _, format := range []string{formatJSON, formatXML} {
				t.Run(format, func(t *testing.T) {
					var encoded []byte
					var err error
					if format == formatJSON {
						encoded, err = ToJSON(ds)
					} else {
						encoded, err = ToXML(ds)
					}
					if err != nil {
						t.Fatalf("encode error = %v", err)
					}
					gotVR, gotData := decodedSerializedPixelData(t, format, encoded, tt.target)
					if gotVR != tt.wantVR {
						t.Fatalf("VR = %q, want %q", gotVR, tt.wantVR)
					}
					if !bytes.Equal(gotData, tt.wantData) {
						t.Fatalf("InlineBinary = % x, want % x", gotData, tt.wantData)
					}
					if got := elem.ValueRepresentation().Code(); got != tt.inputVR {
						t.Fatalf("input VR changed to %q, want %q", got, tt.inputVR)
					}
					if got := elem.Buffer().Data(); !bytes.Equal(got, tt.input) {
						t.Fatalf("input bytes changed to % x, want % x", got, tt.input)
					}
					if order, known := element.NumericByteOrder(elem); !known || order != binary.BigEndian {
						t.Fatalf("input byte order = %T (known %v), want big endian", order, known)
					}
				})
			}
		})
	}
}

func TestSerializedNativePixelDataVRScopedPerItem(t *testing.T) {
	newItem := func(bitsAllocated uint16, pixels []byte) *dataset.Dataset {
		item := dataset.New()
		pixelData := element.NewOtherByte(tag.PixelData, pixels)
		element.SetByteOrder(pixelData, binary.BigEndian)
		if err := item.Add(pixelData); err != nil {
			t.Fatalf("item Add(PixelData) error = %v", err)
		}
		if err := item.AddValue(tag.BitsAllocated, bitsAllocated); err != nil {
			t.Fatalf("item AddValue(BitsAllocated) error = %v", err)
		}
		return item
	}

	root := dataset.New()
	rootPixel := element.NewOtherByte(tag.PixelData, []byte{0x12, 0x34})
	element.SetByteOrder(rootPixel, binary.BigEndian)
	if err := root.Add(rootPixel); err != nil {
		t.Fatalf("root Add(PixelData) error = %v", err)
	}
	if err := root.AddValue(tag.BitsAllocated, uint16(16)); err != nil {
		t.Fatalf("root AddValue(BitsAllocated) error = %v", err)
	}
	sequence := dataset.NewSequence(tag.RequestAttributesSequence)
	sequence.AddItem(newItem(8, []byte{0x12, 0x34}))
	sequence.AddItem(newItem(32, []byte{0x01, 0x02, 0x03, 0x04}))
	if err := root.Add(sequence); err != nil {
		t.Fatalf("root Add(sequence) error = %v", err)
	}

	for _, format := range []string{formatJSON, formatXML} {
		t.Run(format, func(t *testing.T) {
			var encoded []byte
			var err error
			if format == formatJSON {
				encoded, err = ToJSON(root)
			} else {
				encoded, err = ToXML(root)
			}
			if err != nil {
				t.Fatalf("encode error = %v", err)
			}

			var decoded *dataset.Dataset
			if format == formatJSON {
				decoded, err = FromJSON(encoded)
			} else {
				decoded, err = FromXML(encoded)
			}
			if err != nil {
				t.Fatalf("round trip error = %v", err)
			}

			wantRootVR, wantRootData := vr.CodeOW, []byte{0x34, 0x12}
			elem, ok := decoded.Get(tag.PixelData)
			if !ok {
				t.Fatal("round-tripped root has no Pixel Data")
			}
			if got := elem.ValueRepresentation().Code(); got != wantRootVR {
				t.Fatalf("root VR = %q, want %q", got, wantRootVR)
			}
			if got := elem.Buffer().Data(); !bytes.Equal(got, wantRootData) {
				t.Fatalf("root InlineBinary = % x, want % x", got, wantRootData)
			}

			gotSequence, err := decoded.GetSequence(tag.RequestAttributesSequence)
			if err != nil {
				t.Fatalf("GetSequence() error = %v", err)
			}
			checks := []struct {
				index    int
				wantVR   string
				wantData []byte
			}{
				{index: 0, wantVR: vr.CodeOB, wantData: []byte{0x12, 0x34}},
				{index: 1, wantVR: vr.CodeOW, wantData: []byte{0x02, 0x01, 0x04, 0x03}},
			}
			for _, check := range checks {
				item := gotSequence.GetItem(check.index)
				itemElem, ok := item.Get(tag.PixelData)
				if !ok {
					t.Fatalf("item %d has no Pixel Data", check.index)
				}
				if got := itemElem.ValueRepresentation().Code(); got != check.wantVR {
					t.Fatalf("item %d VR = %q, want %q", check.index, got, check.wantVR)
				}
				if got := itemElem.Buffer().Data(); !bytes.Equal(got, check.wantData) {
					t.Fatalf("item %d InlineBinary = % x, want % x", check.index, got, check.wantData)
				}
			}
		})
	}
}

func TestSerializedFragmentPixelDataAlwaysUsesOB(t *testing.T) {
	fragments := element.NewOtherWordFragment(tag.PixelData)
	fragments.SetOffsetTable([]uint32{0})
	fragments.AddFragment(buffer.NewMemory([]byte{0x12, 0x34}))
	ds := dataset.NewWithTransferSyntax(transfer.JPEGBaseline8Bit)
	if err := ds.Add(fragments); err != nil {
		t.Fatalf("Dataset.Add(PixelData) error = %v", err)
	}
	if err := ds.AddValue(tag.BitsAllocated, uint16(16)); err != nil {
		t.Fatalf("Dataset.AddValue(BitsAllocated) error = %v", err)
	}

	for _, format := range []string{formatJSON, formatXML} {
		t.Run(format, func(t *testing.T) {
			var encoded []byte
			var err error
			if format == formatJSON {
				encoded, err = ToJSON(ds)
			} else {
				encoded, err = ToXML(ds)
			}
			if err != nil {
				t.Fatalf("encode error = %v", err)
			}
			gotVR, _ := decodedSerializedPixelData(t, format, encoded, tag.PixelData)
			if gotVR != vr.CodeOB {
				t.Fatalf("fragment sequence VR = %q, want %q", gotVR, vr.CodeOB)
			}
		})
	}
}
