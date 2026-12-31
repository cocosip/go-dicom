// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package writer

import (
	"bytes"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/parser"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/io/buffer"
	"github.com/cocosip/go-dicom/pkg/io/endian"
)

const (
	legacyRawPN   = "Dose Report"
	legacyLOPN    = "Dose Report "
	legacyPatient = "DOE^JOHN"
)

var legacyTestSyntaxes = []*transfer.Syntax{
	transfer.ExplicitVRLittleEndian,
	transfer.ImplicitVRLittleEndian,
	transfer.ExplicitVRBigEndian,
}

// shortHeader builds a short-VR element header in the syntax byte order.
func shortHeader(ts *transfer.Syntax, t *tag.Tag, code string, length uint16) []byte {
	h := make([]byte, 8)
	order := ts.Endian().ByteOrder()
	order.PutUint16(h[0:2], t.Group())
	order.PutUint16(h[2:4], t.Element())
	if ts.IsExplicitVR() {
		copy(h[4:6], code)
		order.PutUint16(h[6:8], length)
	} else {
		order.PutUint32(h[4:8], uint32(length))
	}
	return h
}

func legacyWire(ts *transfer.Syntax, descTag *tag.Tag, descVR string, descLen uint16, descValue string) []byte {
	b := append(shortHeader(ts, descTag, descVR, descLen), descValue...)
	b = append(b, shortHeader(ts, tag.PatientName, vr.CodePN, 8)...)
	return append(b, legacyPatient...)
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func writeDataset(t *testing.T, ds *dataset.Dataset, ts *transfer.Syntax) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := Write(&out, ds, WithoutPreamble(), WithTransferSyntax(ts)); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	return out.Bytes()
}

func TestWriteParsedLegacyPNDescriptionsAsLO(t *testing.T) {
	for _, descTag := range []*tag.Tag{tag.StudyDescription, tag.SeriesDescription} {
		raw := legacyWire(transfer.ExplicitVRLittleEndian, descTag, vr.CodePN, 11, legacyRawPN)
		for _, target := range legacyTestSyntaxes {
			t.Run(descTag.String()+"/"+target.String(), func(t *testing.T) {
				result, err := parser.Parse(bytes.NewReader(raw),
					parser.WithAssumedTransferSyntax(transfer.ExplicitVRLittleEndian),
					parser.WithReadOption(parser.ReadAll))
				must(t, err)
				elem, ok := result.Dataset.Get(descTag)
				if !ok {
					t.Fatalf("parsed dataset is missing %s", descTag)
				}
				before := append([]byte(nil), elem.Buffer().Data()...)
				if got := elem.ValueRepresentation().Code(); got != vr.CodePN || string(before) != legacyRawPN {
					t.Fatalf("parsed %s = %s/%q, want PN/%q", descTag, got, before, legacyRawPN)
				}
				wantWire := legacyWire(target, descTag, vr.CodeLO, 12, legacyLOPN)
				if got := writeDataset(t, result.Dataset, target); !bytes.Equal(got, wantWire) {
					t.Fatalf("Write() wire = % x, want % x", got, wantWire)
				}
				if got := elem.ValueRepresentation().Code(); got != vr.CodePN ||
					elem.Length() != 11 || !bytes.Equal(elem.Buffer().Data(), before) {
					t.Fatalf("Write() mutated source %s: %s/%d/%q", descTag, got, elem.Length(), elem.Buffer().Data())
				}
			})
		}
	}
}

func TestWriteNestedLegacyPNDescriptionAsLO(t *testing.T) {
	ds := dataset.New()
	ds.SetAutoValidate(false)
	seq := dataset.NewSequence(tag.ReferencedImageSequence)
	item := dataset.New()
	item.SetAutoValidate(false)
	desc := element.NewString(tag.StudyDescription, vr.PN, []string{legacyRawPN})
	must(t, item.Add(desc))
	must(t, item.Add(element.NewString(tag.PatientName, vr.PN, []string{legacyPatient})))
	seq.AddItem(item)
	must(t, ds.Add(seq))
	ts := transfer.ExplicitVRLittleEndian
	wire := writeDataset(t, ds, ts)
	wantItem := legacyWire(ts, tag.StudyDescription, vr.CodeLO, 12, legacyLOPN)
	if !bytes.Contains(wire, wantItem) {
		t.Fatalf("nested wire missing LO StudyDescription and PN PatientName: % x", wire)
	}
	if bytes.Contains(wire, shortHeader(ts, tag.StudyDescription, vr.CodePN, 12)) {
		t.Fatalf("nested StudyDescription was written as PN: % x", wire)
	}
	if got := desc.ValueRepresentation().Code(); got != vr.CodePN || string(desc.Buffer().Data()) != legacyRawPN {
		t.Fatalf("Write() mutated nested source: %s/%q", got, desc.Buffer().Data())
	}
}

func TestWriteAttributeTagLengthValidation(t *testing.T) {
	testTag := tag.FrameIncrementPointer
	cases := []struct {
		name   string
		length uint16
		reject bool
	}{
		{"Length2", 2, true}, {"Length3", 3, true}, {"Length6", 6, true},
		{"Empty", 0, false}, {"Length4", 4, false}, {"Length8", 8, false},
	}
	for _, target := range legacyTestSyntaxes {
		for _, tt := range cases {
			t.Run(target.String()+"/"+tt.name, func(t *testing.T) {
				data := bytes.Repeat([]byte{0xAB}, int(tt.length))
				ds := dataset.New()
				ds.SetAutoValidate(false)
				must(t, ds.Add(element.NewAttributeTagFromBuffer(testTag, buffer.NewMemory(data))))
				var out bytes.Buffer
				err := Write(&out, ds, WithoutPreamble(), WithTransferSyntax(target))
				if tt.reject {
					if err == nil || out.Len() != 0 {
						t.Fatalf("AT len %d wrote % x (err %v), want rejection", tt.length, out.Bytes(), err)
					}
					return
				}
				must(t, err)
				wantWire := append(shortHeader(target, testTag, vr.CodeAT, tt.length), data...)
				if got := out.Bytes(); !bytes.Equal(got, wantWire) {
					t.Fatalf("Write() wire = % x, want % x", got, wantWire)
				}
			})
		}
	}
}

func TestWriteTypedAttributeTagSwapUint16(t *testing.T) {
	testTag := tag.FrameIncrementPointer
	tests := []struct {
		name   string
		source endian.Endian
		target *transfer.Syntax
		want   []byte
	}{
		{"BigSourceToExplicitLE", endian.Big, transfer.ExplicitVRLittleEndian, []byte{0x02, 0x01, 0x04, 0x03}},
		{"BigSourceToImplicitLE", endian.Big, transfer.ImplicitVRLittleEndian, []byte{0x02, 0x01, 0x04, 0x03}},
		{"BigSourceToExplicitBE", endian.Big, transfer.ExplicitVRBigEndian, []byte{0x01, 0x02, 0x03, 0x04}},
		{"LittleSourceToExplicitBE", endian.Little, transfer.ExplicitVRBigEndian, []byte{0x01, 0x02, 0x03, 0x04}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			elem, err := element.NewAttributeTagWithEndian(testTag, []*tag.Tag{tag.New(0x0102, 0x0304)}, tt.source)
			must(t, err)
			ds := dataset.New()
			ds.SetAutoValidate(false)
			must(t, ds.Add(elem))
			wantWire := append(shortHeader(tt.target, testTag, vr.CodeAT, 4), tt.want...)
			if got := writeDataset(t, ds, tt.target); !bytes.Equal(got, wantWire) {
				t.Fatalf("Write() wire = % x, want % x", got, wantWire)
			}
		})
	}
}
