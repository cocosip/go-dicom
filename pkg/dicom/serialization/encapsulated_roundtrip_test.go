// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package serialization

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/encapsulated"
	"github.com/cocosip/go-dicom/pkg/dicom/parser"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/dicom/writer"
	"github.com/cocosip/go-dicom/pkg/io/buffer"
)

// testSeriesUID is the Series Instance UID shared by the BulkDataURI cases.
const testSeriesUID = "1.2.3.4.5"

// formatJSON and formatXML name the two round-trip formats under test.
const (
	formatJSON = "JSON"
	formatXML  = "XML"
)

// TestBulkDataURIPixelDataReplacesPixelData verifies that a metadata response can
// reference Pixel Data instead of embedding it (PS3.18 F.2.6), so a large series
// does not turn into hundreds of megabytes of base64.
func TestBulkDataURIPixelDataReplacesPixelData(t *testing.T) {
	ds := dataset.NewWithTransferSyntax(transfer.ExplicitVRLittleEndian)
	for _, elem := range []element.Element{
		element.NewString(tag.StudyInstanceUID, vr.UI, []string{"1.2.3"}),
		element.NewString(tag.SeriesInstanceUID, vr.UI, []string{testSeriesUID}),
		element.NewString(tag.SOPInstanceUID, vr.UI, []string{"1.2.3.4.5"}),
		element.NewUnsignedShort(tag.Rows, []uint16{2}),
		element.NewUnsignedShort(tag.Columns, []uint16{2}),
		element.NewUnsignedShort(tag.BitsAllocated, []uint16{8}),
		element.NewOtherByte(tag.PixelData, []byte{1, 2, 3, 4}),
	} {
		if err := ds.Add(elem); err != nil {
			t.Fatalf("Dataset.Add(%s) error = %v", elem.Tag(), err)
		}
	}

	encoded, err := ToJSON(ds,
		WithBinaryValueMode(BulkDataURIPixelData),
		WithBulkDataBaseURL("https://pacs.example/dicomweb/"),
	)
	if err != nil {
		t.Fatalf("ToJSON() error = %v", err)
	}

	var document map[string]struct {
		InlineBinary string `json:"InlineBinary"`
		BulkDataURI  string `json:"BulkDataURI"`
	}
	if err := json.Unmarshal(encoded, &document); err != nil {
		t.Fatalf("ToJSON() produced invalid JSON: %v", err)
	}

	pixel := document["7FE00010"]
	if pixel.InlineBinary != "" {
		t.Fatalf("Pixel Data kept an InlineBinary of %d chars, want a BulkDataURI", len(pixel.InlineBinary))
	}
	want := "https://pacs.example/dicomweb/studies/1.2.3/series/" + testSeriesUID + "/instances/1.2.3.4.5/frames/1"
	if pixel.BulkDataURI != want {
		t.Fatalf("BulkDataURI = %q, want %q", pixel.BulkDataURI, want)
	}

	// Metadata that is not Pixel Data must stay inline.
	if document["00280010"].InlineBinary != "" || document["00280010"].BulkDataURI != "" {
		t.Fatal("Rows was not written as a plain Value")
	}

	// The reference must survive a read, so a client can fetch the frames.
	back, err := FromJSON(encoded, WithTransferSyntax(transfer.ExplicitVRLittleEndian))
	if err != nil {
		t.Fatalf("FromJSON() error = %v", err)
	}
	uriElement, ok := back.Get(tag.PixelData)
	if !ok {
		t.Fatal("round-tripped dataset has no Pixel Data")
	}
	bulk, ok := uriElement.Buffer().(interface{ BulkDataURI() string })
	if !ok {
		t.Fatalf("round-tripped Pixel Data buffer = %T, want a BulkDataURI buffer", uriElement.Buffer())
	}
	if got := bulk.BulkDataURI(); got != want {
		t.Fatalf("round-tripped BulkDataURI = %q, want %q", got, want)
	}
}

// TestBulkDataURIPixelDataFallsBackToInlineBinary verifies that a dataset without
// the UIDs a BulkDataURI addresses keeps its Pixel Data, rather than emitting a
// reference that resolves to nothing.
func TestBulkDataURIPixelDataFallsBackToInlineBinary(t *testing.T) {
	ds := dataset.NewWithTransferSyntax(transfer.ExplicitVRLittleEndian)
	if err := ds.Add(element.NewOtherByte(tag.PixelData, []byte{1, 2, 3, 4})); err != nil {
		t.Fatalf("Dataset.Add(PixelData) error = %v", err)
	}

	encoded, err := ToJSON(ds,
		WithBinaryValueMode(BulkDataURIPixelData),
		WithBulkDataBaseURL("https://pacs.example/dicomweb"),
	)
	if err != nil {
		t.Fatalf("ToJSON() error = %v", err)
	}
	if !bytes.Contains(encoded, []byte(`"InlineBinary"`)) {
		t.Fatalf("ToJSON() = %s, want InlineBinary when the dataset has no UIDs", encoded)
	}
}

// TestBulkDataURIPixelDataInXML verifies the XML writer offers the same
// metadata-only mode as the JSON one, using the PS3.19 A.1.5 BulkData element.
func TestBulkDataURIPixelDataInXML(t *testing.T) {
	ds := dataset.NewWithTransferSyntax(transfer.ExplicitVRLittleEndian)
	for _, elem := range []element.Element{
		element.NewString(tag.StudyInstanceUID, vr.UI, []string{"1.2.3"}),
		element.NewString(tag.SeriesInstanceUID, vr.UI, []string{testSeriesUID}),
		element.NewString(tag.SOPInstanceUID, vr.UI, []string{"1.2.3.4.5"}),
		element.NewOtherByte(tag.PixelData, []byte{1, 2, 3, 4}),
	} {
		if err := ds.Add(elem); err != nil {
			t.Fatalf("Dataset.Add(%s) error = %v", elem.Tag(), err)
		}
	}

	encoded, err := ToXML(ds,
		WithXMLBinaryValueMode(BulkDataURIPixelData),
		WithXMLBulkDataBaseURL("https://pacs.example/dicomweb"),
	)
	if err != nil {
		t.Fatalf("ToXML() error = %v", err)
	}

	want := "https://pacs.example/dicomweb/studies/1.2.3/series/" + testSeriesUID + "/instances/1.2.3.4.5/frames/1"
	if !bytes.Contains(encoded, []byte(`<BulkData uri="`+want+`"/>`)) {
		t.Fatalf("ToXML() = %s, want a BulkData reference to %q", encoded, want)
	}
	if bytes.Contains(encoded, []byte(`<InlineBinary>`)) {
		t.Fatal("ToXML() kept Pixel Data inline, want the BulkData reference only")
	}
}

// TestFromJSONAndFromXMLAssignDefaultTransferSyntax verifies that a document
// without File Meta still yields a dataset that can be written back, because
// InternalTransferSyntax() would otherwise return nil.
func TestFromJSONAndFromXMLAssignDefaultTransferSyntax(t *testing.T) {
	const document = `{"00280010":{"vr":"US","Value":[2]}}`
	fromJSON, err := FromJSON([]byte(document))
	if err != nil {
		t.Fatalf("FromJSON() error = %v", err)
	}
	if got := fromJSON.InternalTransferSyntax(); got == nil {
		t.Fatal("FromJSON() left the transfer syntax nil")
	} else if got.UID().UID() != transfer.ExplicitVRLittleEndian.UID().UID() {
		t.Fatalf("FromJSON() transfer syntax = %s, want Explicit VR Little Endian", got.UID().UID())
	}

	const xmlDocument = `<?xml version="1.0" encoding="utf-8"?><NativeDicomModel xmlns="http://dicom.nema.org/PS3.19/models/NativeDicomModel"><DicomAttribute tag="00280010" vr="US" keyword="Rows"><Value number="1">2</Value></DicomAttribute></NativeDicomModel>`
	fromXML, err := FromXML([]byte(xmlDocument))
	if err != nil {
		t.Fatalf("FromXML() error = %v", err)
	}
	if got := fromXML.InternalTransferSyntax(); got == nil {
		t.Fatal("FromXML() left the transfer syntax nil")
	} else if got.UID().UID() != transfer.ExplicitVRLittleEndian.UID().UID() {
		t.Fatalf("FromXML() transfer syntax = %s, want Explicit VR Little Endian", got.UID().UID())
	}
}

// TestEncapsulatedPixelDataSurvivesJSONAndXMLRoundTrip verifies that an
// encapsulated Value Field keeps its frame boundaries through both encodings.
//
// PS3.18 F.2.7 defines InlineBinary as the attribute's Value Field, and PS3.5 A.4
// makes that field a Sequence of Items. Reading it back as a flat value would
// lose the fragmentation, so this locks the reconstruction.
func TestEncapsulatedPixelDataSurvivesJSONAndXMLRoundTrip(t *testing.T) {
	result, err := parser.ParseFile(filepath.Join("..", "..", "..", "test-data", "HasFragmentSequence.dcm"))
	if err != nil {
		t.Fatalf("ParseFile() error = %v", err)
	}
	source := result.Dataset
	sourceFrames, err := encapsulated.OpenDataset(source)
	if err != nil {
		t.Fatalf("OpenDataset(source) error = %v", err)
	}
	frameCount := sourceFrames.FragmentSequence().FragmentCount()

	cases := map[string]struct {
		encode func(*testing.T, *dataset.Dataset) []byte
		decode func(*testing.T, []byte) *dataset.Dataset
	}{
		"JSON": {
			encode: func(t *testing.T, ds *dataset.Dataset) []byte {
				t.Helper()
				data, err := ToJSON(ds)
				if err != nil {
					t.Fatalf("ToJSON() error = %v", err)
				}
				return data
			},
			decode: func(t *testing.T, data []byte) *dataset.Dataset {
				t.Helper()
				ds, err := FromJSON(data, WithTransferSyntax(transfer.JPEGBaseline8Bit))
				if err != nil {
					t.Fatalf("FromJSON() error = %v", err)
				}
				return ds
			},
		},
		"XML": {
			encode: func(t *testing.T, ds *dataset.Dataset) []byte {
				t.Helper()
				data, err := ToXML(ds)
				if err != nil {
					t.Fatalf("ToXML() error = %v", err)
				}
				return data
			},
			decode: func(t *testing.T, data []byte) *dataset.Dataset {
				t.Helper()
				ds, err := FromXML(data)
				if err != nil {
					t.Fatalf("FromXML() error = %v", err)
				}
				return ds
			},
		},
	}

	for name, codec := range cases {
		t.Run(name, func(t *testing.T) {
			back := codec.decode(t, codec.encode(t, source))

			if _, isFragment := fragmentSequenceOf(mustGet(t, back, tag.PixelData)); !isFragment {
				t.Fatalf("round-tripped Pixel Data = %T, want a fragment sequence",
					mustGet(t, back, tag.PixelData))
			}

			roundTripped, err := encapsulated.OpenDataset(back)
			if err != nil {
				t.Fatalf("OpenDataset(round trip) error = %v", err)
			}
			wantOffsets := sourceFrames.FragmentSequence().OffsetTable()
			gotOffsets := roundTripped.FragmentSequence().OffsetTable()
			if len(gotOffsets) != len(wantOffsets) {
				t.Fatalf("offset table has %d entries, want %d", len(gotOffsets), len(wantOffsets))
			}
			for i := range wantOffsets {
				if gotOffsets[i] != wantOffsets[i] {
					t.Fatalf("offset table[%d] = %d, want %d", i, gotOffsets[i], wantOffsets[i])
				}
			}

			// Every frame must decode to the same bytes as the source.
			for index := 0; index < frameCount; index++ {
				wantFrame, err := sourceFrames.Frame(frameCount, index)
				if err != nil {
					t.Fatalf("source frame %d: %v", index, err)
				}
				gotFrame, err := roundTripped.Frame(frameCount, index)
				if err != nil {
					t.Fatalf("round-trip frame %d: %v", index, err)
				}
				if !bytes.Equal(wantFrame, gotFrame) {
					t.Fatalf("frame %d differs after round trip (%d vs %d bytes)",
						index, len(wantFrame), len(gotFrame))
				}
			}
		})
	}
}

// TestEncapsulatedFragmentSequenceIsWrittenAsOB verifies that a fragment sequence
// built with OW is written as OB.
//
// PS3.5 A.4 requires OB for encapsulated Pixel Data, and the writer normalizes
// OW to OB on output. Without the same normalization here the reader treats the
// Item stream as 16-bit values, which silently doubles the length instead of
// restoring the fragments. The transcoder does build OW fragment sequences.
func TestEncapsulatedFragmentSequenceIsWrittenAsOB(t *testing.T) {
	fragmentSequence := element.NewOtherWordFragment(tag.PixelData)
	fragmentSequence.SetOffsetTable([]uint32{0})
	fragmentSequence.AddFragment(buffer.NewMemory(make([]byte, 16)))

	ds := dataset.NewWithTransferSyntax(transfer.JPEGBaseline8Bit)
	if err := ds.Add(fragmentSequence); err != nil {
		t.Fatalf("Dataset.Add(PixelData) error = %v", err)
	}

	for name, roundTrip := range map[string]func() ([]byte, *dataset.Dataset, error){
		formatJSON: func() ([]byte, *dataset.Dataset, error) {
			encoded, err := ToJSON(ds)
			if err != nil {
				return nil, nil, err
			}
			back, err := FromJSON(encoded, WithTransferSyntax(transfer.JPEGBaseline8Bit))
			return encoded, back, err
		},
		formatXML: func() ([]byte, *dataset.Dataset, error) {
			encoded, err := ToXML(ds)
			if err != nil {
				return nil, nil, err
			}
			back, err := FromXML(encoded)
			return encoded, back, err
		},
	} {
		t.Run(name, func(t *testing.T) {
			encoded, back, err := roundTrip()
			if err != nil {
				t.Fatalf("round trip error = %v", err)
			}
			if !bytes.Contains(encoded, []byte(`OB`)) {
				t.Fatalf("%s output does not declare OB: %s", name, encoded)
			}
			elem, ok := back.Get(tag.PixelData)
			if !ok {
				t.Fatal("round-tripped dataset has no Pixel Data")
			}
			if _, isFragment := fragmentSequenceOf(elem); !isFragment {
				t.Fatalf("round-tripped Pixel Data = %T, want a fragment sequence", elem)
			}
			if got := elem.ValueRepresentation().Code(); got != "OB" {
				t.Fatalf("round-tripped VR = %s, want OB", got)
			}
		})
	}
}

// TestEncapsulatedPixelDataIsWritableWithoutExplicitTransferSyntax verifies that a
// document carrying encapsulated Pixel Data but no File Meta still yields a
// dataset the writer accepts.
//
// PS3.5 A.4 forbids a fragment sequence under a native transfer syntax, so
// defaulting to Explicit VR Little Endian for such a document left the value
// unwritable. The reader now picks an encapsulated syntax when it restored
// fragments.
func TestEncapsulatedPixelDataIsWritableWithoutExplicitTransferSyntax(t *testing.T) {
	source, err := parser.ParseFile(filepath.Join("..", "..", "..", "test-data", "HasFragmentSequence.dcm"))
	if err != nil {
		t.Fatalf("ParseFile() error = %v", err)
	}

	for name, roundTrip := range map[string]func() (*dataset.Dataset, error){
		formatJSON: func() (*dataset.Dataset, error) {
			encoded, err := ToJSON(source.Dataset)
			if err != nil {
				return nil, err
			}
			return FromJSON(encoded)
		},
		formatXML: func() (*dataset.Dataset, error) {
			encoded, err := ToXML(source.Dataset)
			if err != nil {
				return nil, err
			}
			return FromXML(encoded)
		},
	} {
		t.Run(name, func(t *testing.T) {
			back, err := roundTrip()
			if err != nil {
				t.Fatalf("round trip error = %v", err)
			}
			syntax := back.InternalTransferSyntax()
			if syntax == nil {
				t.Fatal("round-tripped dataset has no transfer syntax")
			}
			if !syntax.IsEncapsulated() {
				t.Fatalf("transfer syntax = %s, want an encapsulated one", syntax.UID().UID())
			}
			var out bytes.Buffer
			if err := writer.Write(&out, back); err != nil {
				t.Fatalf("writer.Write() error = %v", err)
			}
			if out.Len() == 0 {
				t.Fatal("writer.Write() produced no bytes")
			}
		})
	}
}

// TestBasicOffsetTableIsEmptyWhenExtendedOffsetTableIsPresent verifies PS3.5 A.4:
// "a Basic Offset Table Item Value is not permitted when an Extended Offset Table
// (7FE0,0001) is present". The writer already drops the values; the JSON and XML
// writers have to agree, otherwise they emit a stream the standard forbids.
func TestBasicOffsetTableIsEmptyWhenExtendedOffsetTableIsPresent(t *testing.T) {
	fragmentSequence := element.NewOtherByteFragment(tag.PixelData)
	fragmentSequence.SetOffsetTable([]uint32{0, 12})
	fragmentSequence.AddFragment(buffer.NewMemory([]byte("AAAA")))
	fragmentSequence.AddFragment(buffer.NewMemory([]byte("BBBB")))

	// A Basic Offset Table Item is tag (FFFE,E000) with a 4-byte length; an empty
	// one has the length 0.
	emptyTable := []byte{0xFE, 0xFF, 0x00, 0xE0, 0x00, 0x00, 0x00, 0x00}

	withTable, err := encapsulatedInlineBinary(fragmentSequence.FragmentSequence, false)
	if err != nil {
		t.Fatalf("encapsulatedInlineBinary(suppressBOT=false) error = %v", err)
	}
	if bytes.HasPrefix(withTable, emptyTable) {
		t.Fatal("Basic Offset Table is empty although no Extended Offset Table is present")
	}

	suppressed, err := encapsulatedInlineBinary(fragmentSequence.FragmentSequence, true)
	if err != nil {
		t.Fatalf("encapsulatedInlineBinary(suppressBOT=true) error = %v", err)
	}
	if !bytes.HasPrefix(suppressed, emptyTable) {
		t.Fatalf("Basic Offset Table is not empty: % x", suppressed[:min(16, len(suppressed))])
	}

	// The dataset-level helpers must agree.
	ds := dataset.NewWithTransferSyntax(transfer.JPEGBaseline8Bit)
	if err := ds.Add(fragmentSequence); err != nil {
		t.Fatalf("Dataset.Add(PixelData) error = %v", err)
	}
	if hasExtendedOffsetTable(ds) {
		t.Fatal("hasExtendedOffsetTable() = true without 7FE0,0001")
	}
	if err := ds.Add(element.NewOtherVeryLong(tag.ExtendedOffsetTable, nil)); err != nil {
		t.Fatalf("Dataset.Add(ExtendedOffsetTable) error = %v", err)
	}
	if !hasExtendedOffsetTable(ds) {
		t.Fatal("hasExtendedOffsetTable() = false with 7FE0,0001 present")
	}
}

func mustGet(t *testing.T, ds *dataset.Dataset, target *tag.Tag) element.Element {
	t.Helper()
	elem, ok := ds.Get(target)
	if !ok {
		t.Fatalf("dataset has no %s", target)
	}
	return elem
}

// TestEncapsulatedInlineBinaryRecomputesOffsetTable verifies that the offset
// table describes the encoded Item lengths rather than the stored values.
//
// PS3.5 A.4 requires an even Item length, so an odd-length fragment grows by one
// padding byte. Copying the stored offsets would leave every following frame
// pointing one byte early, which encapsulated.OpenDataset rejects.
func TestEncapsulatedInlineBinaryRecomputesOffsetTable(t *testing.T) {
	fragmentSequence := element.NewOtherByteFragment(tag.PixelData)
	// Fragment 1 is 3 bytes, so it is padded to 4 and the next Item starts at 12.
	fragmentSequence.SetOffsetTable([]uint32{0, 11})
	fragmentSequence.AddFragment(buffer.NewMemory([]byte("AAA")))
	fragmentSequence.AddFragment(buffer.NewMemory([]byte("BBBB")))

	ds := dataset.NewWithTransferSyntax(transfer.JPEGBaseline8Bit)
	if err := ds.Add(fragmentSequence); err != nil {
		t.Fatalf("Dataset.Add(PixelData) error = %v", err)
	}

	encoded, err := ToJSON(ds)
	if err != nil {
		t.Fatalf("ToJSON() error = %v", err)
	}
	back, err := FromJSON(encoded, WithTransferSyntax(transfer.JPEGBaseline8Bit))
	if err != nil {
		t.Fatalf("FromJSON() error = %v", err)
	}

	pixel, err := encapsulated.OpenDataset(back)
	if err != nil {
		t.Fatalf("OpenDataset() error = %v", err)
	}
	second, err := pixel.Frame(2, 1)
	if err != nil {
		t.Fatalf("Frame(2, 1) error = %v", err)
	}
	if string(second) != "BBBB" {
		t.Fatalf("frame 1 = %q, want %q", second, "BBBB")
	}
}
