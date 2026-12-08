// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package serialization

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"path/filepath"
	"strings"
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

// The BulkDataURI cases share these instance identifiers.
const (
	testStudyUID    = "1.2.3"
	testSeriesUID   = "1.2.3.4.5"
	testInstanceUID = "1.2.3.4.5.6"
)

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
		element.NewString(tag.StudyInstanceUID, vr.UI, []string{testStudyUID}),
		element.NewString(tag.SeriesInstanceUID, vr.UI, []string{testSeriesUID}),
		element.NewString(tag.SOPInstanceUID, vr.UI, []string{testInstanceUID}),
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
	want := "https://pacs.example/dicomweb/studies/" + testStudyUID + "/series/" + testSeriesUID +
		"/instances/" + testInstanceUID + "/pixeldata"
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
		element.NewString(tag.StudyInstanceUID, vr.UI, []string{testStudyUID}),
		element.NewString(tag.SeriesInstanceUID, vr.UI, []string{testSeriesUID}),
		element.NewString(tag.SOPInstanceUID, vr.UI, []string{testInstanceUID}),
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

	want := "https://pacs.example/dicomweb/studies/" + testStudyUID + "/series/" + testSeriesUID +
		"/instances/" + testInstanceUID + "/pixeldata"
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
		formatJSON: {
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
		formatXML: {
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
				ds, err := FromXML(data, WithXMLTransferSyntax(transfer.JPEGBaseline8Bit))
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

// TestEncapsulatedPixelDataRequiresExplicitTransferSyntax verifies that a document
// carrying encapsulated Pixel Data but no File Meta does not get a guessed
// compression.
//
// The document does not identify the codestream, and writing a TransferSyntaxUID
// that does not describe the bytes violates PS3.10 Table 7.1-1, so the reader
// leaves the syntax unset and the writer asks for it.
func TestEncapsulatedPixelDataRequiresExplicitTransferSyntax(t *testing.T) {
	source, err := parser.ParseFile(filepath.Join("..", "..", "..", "test-data", "HasFragmentSequence.dcm"))
	if err != nil {
		t.Fatalf("ParseFile() error = %v", err)
	}

	for name, codec := range map[string]struct {
		encode   func(*testing.T) []byte
		decode   func(*testing.T, []byte) *dataset.Dataset
		explicit func(*testing.T, []byte) *dataset.Dataset
	}{
		formatJSON: {
			encode: func(t *testing.T) []byte {
				t.Helper()
				encoded, err := ToJSON(source.Dataset)
				if err != nil {
					t.Fatalf("ToJSON() error = %v", err)
				}
				return encoded
			},
			decode: func(t *testing.T, encoded []byte) *dataset.Dataset {
				t.Helper()
				back, err := FromJSON(encoded)
				if err != nil {
					t.Fatalf("FromJSON() error = %v", err)
				}
				return back
			},
			explicit: func(t *testing.T, encoded []byte) *dataset.Dataset {
				t.Helper()
				back, err := FromJSON(encoded, WithTransferSyntax(transfer.JPEGBaseline8Bit))
				if err != nil {
					t.Fatalf("FromJSON(WithTransferSyntax) error = %v", err)
				}
				return back
			},
		},
		formatXML: {
			encode: func(t *testing.T) []byte {
				t.Helper()
				encoded, err := ToXML(source.Dataset)
				if err != nil {
					t.Fatalf("ToXML() error = %v", err)
				}
				return encoded
			},
			decode: func(t *testing.T, encoded []byte) *dataset.Dataset {
				t.Helper()
				back, err := FromXML(encoded)
				if err != nil {
					t.Fatalf("FromXML() error = %v", err)
				}
				return back
			},
			explicit: func(t *testing.T, encoded []byte) *dataset.Dataset {
				t.Helper()
				back, err := FromXML(encoded, WithXMLTransferSyntax(transfer.JPEGBaseline8Bit))
				if err != nil {
					t.Fatalf("FromXML(WithXMLTransferSyntax) error = %v", err)
				}
				return back
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			encoded := codec.encode(t)
			back := codec.decode(t, encoded)
			if syntax := back.InternalTransferSyntax(); syntax != nil {
				t.Fatalf("transfer syntax = %s, want nil instead of a guessed compression", syntax.UID().UID())
			}

			var out bytes.Buffer
			err := writer.Write(&out, back)
			if err == nil {
				t.Fatal("writer.Write() accepted encapsulated Pixel Data without a transfer syntax")
			}
			if !strings.Contains(err.Error(), "encapsulated transfer syntax") {
				t.Fatalf("writer.Write() error = %v, want it to ask for an encapsulated transfer syntax", err)
			}

			// Supplying the encoding makes the same document writable.
			explicit := codec.explicit(t, encoded)
			syntax := explicit.InternalTransferSyntax()
			if syntax == nil || !syntax.IsEncapsulated() {
				t.Fatalf("explicit transfer syntax = %v, want an encapsulated one", syntax)
			}
			out.Reset()
			if err := writer.Write(&out, explicit); err != nil {
				t.Fatalf("writer.Write() with an explicit transfer syntax error = %v", err)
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

	withTable := encodeInlineBinaryValue(t, fragmentSequence.FragmentSequence, false)
	if bytes.HasPrefix(withTable, emptyTable) {
		t.Fatal("Basic Offset Table is empty although no Extended Offset Table is present")
	}

	suppressed := encodeInlineBinaryValue(t, fragmentSequence.FragmentSequence, true)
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

// encodeInlineBinaryValue returns the PS3.5 A.4 Value Field that a document
// carries, using the same streaming writer as the JSON and XML encoders.
func encodeInlineBinaryValue(t *testing.T, sequence *element.FragmentSequence, suppressBOT bool) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := writeEncapsulatedInlineBinary(&out, sequence, suppressBOT); err != nil {
		t.Fatalf("writeEncapsulatedInlineBinary(suppressBOT=%v) error = %v", suppressBOT, err)
	}
	return out.Bytes()
}

// TestBulkDataURIPixelDataUsesPixelDataResource verifies that a multi-frame
// instance references the Pixel Data Resource (PS3.18 10.4.1.1.6.1), which
// returns the whole Value Field. The frame resource takes a comma-separated frame
// list, so neither "/frames/1" nor a range belongs in a BulkDataURI.
func TestBulkDataURIPixelDataUsesPixelDataResource(t *testing.T) {
	ds := dataset.NewWithTransferSyntax(transfer.ExplicitVRLittleEndian)
	for _, elem := range []element.Element{
		element.NewString(tag.StudyInstanceUID, vr.UI, []string{testStudyUID}),
		element.NewString(tag.SeriesInstanceUID, vr.UI, []string{testSeriesUID}),
		element.NewString(tag.SOPInstanceUID, vr.UI, []string{testInstanceUID}),
		element.NewIntegerStringFromInt(tag.NumberOfFrames, []int{7}),
		element.NewOtherByte(tag.PixelData, []byte{1, 2, 3, 4}),
	} {
		if err := ds.Add(elem); err != nil {
			t.Fatalf("Dataset.Add(%s) error = %v", elem.Tag(), err)
		}
	}

	encoded, err := ToJSON(ds,
		WithBinaryValueMode(BulkDataURIPixelData),
		WithBulkDataBaseURL("https://pacs.example/dicomweb"),
	)
	if err != nil {
		t.Fatalf("ToJSON() error = %v", err)
	}
	var document map[string]struct {
		BulkDataURI string `json:"BulkDataURI"`
	}
	if err := json.Unmarshal(encoded, &document); err != nil {
		t.Fatalf("ToJSON() produced invalid JSON: %v", err)
	}
	want := "https://pacs.example/dicomweb/studies/" + testStudyUID + "/series/" + testSeriesUID +
		"/instances/" + testInstanceUID + "/pixeldata"
	if got := document["7FE00010"].BulkDataURI; got != want {
		t.Fatalf("BulkDataURI = %q, want %q", got, want)
	}
}

// TestBulkDataURIPixelDataLeavesFloatPixelDataInline verifies that the mode only
// replaces Pixel Data (7FE0,0010). WADO-RS defines no frame resource for Float
// Pixel Data or Double Float Pixel Data, so a reference to one would not resolve.
func TestBulkDataURIPixelDataLeavesFloatPixelDataInline(t *testing.T) {
	ds := dataset.NewWithTransferSyntax(transfer.ExplicitVRLittleEndian)
	for _, elem := range []element.Element{
		element.NewString(tag.StudyInstanceUID, vr.UI, []string{testStudyUID}),
		element.NewString(tag.SeriesInstanceUID, vr.UI, []string{testSeriesUID}),
		element.NewString(tag.SOPInstanceUID, vr.UI, []string{testInstanceUID}),
		element.NewOtherFloat(tag.FloatPixelData, []byte{0, 0, 0x80, 0x3F, 0, 0, 0, 0x40}),
	} {
		if err := ds.Add(elem); err != nil {
			t.Fatalf("Dataset.Add(%s) error = %v", elem.Tag(), err)
		}
	}

	encoded, err := ToJSON(ds,
		WithBinaryValueMode(BulkDataURIPixelData),
		WithBulkDataBaseURL("https://pacs.example/dicomweb"),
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
	floatPixelData := document["7FE00008"]
	if floatPixelData.BulkDataURI != "" {
		t.Fatalf("Float Pixel Data BulkDataURI = %q, want it left inline", floatPixelData.BulkDataURI)
	}
	if floatPixelData.InlineBinary == "" {
		t.Fatal("Float Pixel Data was dropped instead of written inline")
	}
}

// TestNativePixelDataStartingWithItemTagIsPreserved verifies that a native value
// whose first bytes happen to be the Basic Offset Table Item tag is not turned
// into a fragment sequence or rejected.
//
// The bytes are kept, and because nothing proves they are native the dataset is
// left without a transfer syntax unless the document or the caller provides one;
// a write can therefore never flatten a corrupt Item stream silently.
func TestNativePixelDataStartingWithItemTagIsPreserved(t *testing.T) {
	pixels := []byte{0xFE, 0xFF, 0x00, 0xE0, 0x01, 0x02}
	document := `{"7FE00010":{"vr":"OB","InlineBinary":"` +
		base64.StdEncoding.EncodeToString(pixels) + `"}}`

	ds, err := FromJSON([]byte(document))
	if err != nil {
		t.Fatalf("FromJSON() error = %v", err)
	}
	elem, ok := ds.Get(tag.PixelData)
	if !ok {
		t.Fatal("round-tripped dataset has no Pixel Data")
	}
	if _, isFragment := fragmentSequenceOf(elem); isFragment {
		t.Fatal("native Pixel Data was turned into a fragment sequence")
	}
	if got := elem.Buffer().Data(); !bytes.Equal(got, pixels) {
		t.Fatalf("Pixel Data = %x, want %x", got, pixels)
	}
	if syntax := ds.InternalTransferSyntax(); syntax != nil {
		t.Fatalf("transfer syntax = %s, want nil for a value with an ambiguous prefix", syntax.UID().UID())
	}

	// The caller can assert the encoding and get the default back.
	native, err := FromJSON([]byte(document), WithTransferSyntax(transfer.ExplicitVRLittleEndian))
	if err != nil {
		t.Fatalf("FromJSON(WithTransferSyntax) error = %v", err)
	}
	syntax := native.InternalTransferSyntax()
	if syntax == nil || syntax.UID().UID() != transfer.ExplicitVRLittleEndian.UID().UID() {
		t.Fatalf("explicit transfer syntax = %v, want Explicit VR Little Endian", syntax)
	}
}

// TestLegacyTaglessInlineBinaryIsRejected pins the upgrade hazard from v1.1.0,
// which wrote the Basic Offset Table length and the table, then one length and
// payload per fragment, without Item tags or the Sequence Delimiter. Nothing in
// that stream identifies it, so it must not be flattened into native pixels and
// written back as a Part 10 file.
func TestLegacyTaglessInlineBinaryIsRejected(t *testing.T) {
	cases := map[string][]byte{
		"empty offset table": {
			0, 0, 0, 0, // empty Basic Offset Table
			2, 0, 0, 0, 'A', 'A', // one fragment, no (FFFE,E000) Item tag
		},
		"single offset": {
			4, 0, 0, 0, // Basic Offset Table length
			0, 0, 0, 0, // one offset, relative to the first Item
			2, 0, 0, 0, 'A', 'A',
		},
	}

	for name, legacy := range cases {
		t.Run(name, func(t *testing.T) {
			document := `{"7FE00010":{"vr":"OB","InlineBinary":"` +
				base64.StdEncoding.EncodeToString(legacy) + `"}}`

			_, err := FromJSON([]byte(document))
			if err == nil || !strings.Contains(err.Error(), "v1.1.0") {
				t.Fatalf("FromJSON() error = %v, want a v1.1.0 migration error", err)
			}
		})
	}
}

// TestZeroFilledNativePixelDataIsNotMistakenForLegacy guards the other side of
// that check: a native value can start with the same empty Basic Offset Table
// length, but the zero length that follows is something v1.1.0 never wrote.
func TestZeroFilledNativePixelDataIsNotMistakenForLegacy(t *testing.T) {
	pixels := make([]byte, 16)
	document := `{"7FE00010":{"vr":"OB","InlineBinary":"` +
		base64.StdEncoding.EncodeToString(pixels) + `"}}`

	ds, err := FromJSON([]byte(document))
	if err != nil {
		t.Fatalf("FromJSON() error = %v", err)
	}
	elem, ok := ds.Get(tag.PixelData)
	if !ok {
		t.Fatal("round-tripped dataset has no Pixel Data")
	}
	if _, isFragment := fragmentSequenceOf(elem); isFragment {
		t.Fatal("zero-filled native Pixel Data was treated as encapsulated")
	}
}

// TestOversizedOffsetTableLengthIsNotLegacy keeps the layout check from wrapping
// an offset-table length below zero: on a 32-bit platform that used to loop
// forever or index before the start of the value.
func TestOversizedOffsetTableLengthIsNotLegacy(t *testing.T) {
	pixels := []byte{0xFC, 0xFF, 0xFF, 0xFF, 0, 0, 0, 0}
	document := `{"7FE00010":{"vr":"OB","InlineBinary":"` +
		base64.StdEncoding.EncodeToString(pixels) + `"}}`

	ds, err := FromJSON([]byte(document))
	if err != nil {
		t.Fatalf("FromJSON() error = %v", err)
	}
	elem, ok := ds.Get(tag.PixelData)
	if !ok {
		t.Fatal("round-tripped dataset has no Pixel Data")
	}
	if got := elem.Buffer().Data(); !bytes.Equal(got, pixels) {
		t.Fatalf("Pixel Data = %x, want %x", got, pixels)
	}

	// A document that declares a native transfer syntax is the same assertion.
	declared := `{"00020010":{"vr":"UI","Value":["1.2.840.10008.1.2.1"]},"7FE00010":` +
		`{"vr":"OB","InlineBinary":"` + base64.StdEncoding.EncodeToString(pixels) + `"}}`
	fromDocument, err := FromJSON([]byte(declared))
	if err != nil {
		t.Fatalf("FromJSON(document transfer syntax) error = %v", err)
	}
	if syntax := fromDocument.InternalTransferSyntax(); syntax == nil ||
		syntax.UID().UID() != transfer.ExplicitVRLittleEndian.UID().UID() {
		t.Fatalf("document transfer syntax = %v, want Explicit VR Little Endian", syntax)
	}
}

// TestNativePixelDataMatchingLegacyLayoutNeedsNativeSyntax pins the escape hatch:
// the v1.1.0 layout check is only a guess from bytes, so an explicit native
// transfer syntax keeps a value that happens to match it readable.
func TestNativePixelDataMatchingLegacyLayoutNeedsNativeSyntax(t *testing.T) {
	pixels := []byte{0, 0, 0, 0, 4, 0, 0, 0, 0xAA, 0xBB, 0xCC, 0xDD}
	document := `{"7FE00010":{"vr":"OB","InlineBinary":"` +
		base64.StdEncoding.EncodeToString(pixels) + `"}}`

	if _, err := FromJSON([]byte(document)); err == nil || !strings.Contains(err.Error(), "v1.1.0") {
		t.Fatalf("FromJSON() error = %v, want a v1.1.0 migration error", err)
	}

	ds, err := FromJSON([]byte(document), WithTransferSyntax(transfer.ExplicitVRLittleEndian))
	if err != nil {
		t.Fatalf("FromJSON(WithTransferSyntax) error = %v", err)
	}
	elem, ok := ds.Get(tag.PixelData)
	if !ok {
		t.Fatal("round-tripped dataset has no Pixel Data")
	}
	if _, isFragment := fragmentSequenceOf(elem); isFragment {
		t.Fatal("native Pixel Data was turned into a fragment sequence")
	}
	if got := elem.Buffer().Data(); !bytes.Equal(got, pixels) {
		t.Fatalf("Pixel Data = %x, want %x", got, pixels)
	}
}

// TestEmptyFragmentsAreOmitted verifies that a zero-length fragment from an input
// file is not encoded as an Item of length 0 (PS3.5 A.4 requires at least two
// bytes), matching the DICOM writer.
func TestEmptyFragmentsAreOmitted(t *testing.T) {
	fragments := element.NewOtherByteFragment(tag.PixelData)
	fragments.SetOffsetTable([]uint32{0})
	fragments.AddFragment(buffer.NewMemory(nil))
	fragments.AddFragment(buffer.NewMemory([]byte{1, 2, 3, 4}))
	ds := dataset.NewWithTransferSyntax(transfer.JPEGBaseline8Bit)
	if err := ds.Add(fragments); err != nil {
		t.Fatalf("Dataset.Add() error = %v", err)
	}

	encoded, err := ToJSON(ds)
	if err != nil {
		t.Fatalf("ToJSON() error = %v", err)
	}
	want := []byte{
		0xFE, 0xFF, 0x00, 0xE0, 4, 0, 0, 0, 0, 0, 0, 0, // BOT item, offset 0
		0xFE, 0xFF, 0x00, 0xE0, 4, 0, 0, 0, 1, 2, 3, 4, // the non-empty fragment
		0xFE, 0xFF, 0xDD, 0xE0, 0, 0, 0, 0, // delimiter (FFFE,E0DD)
	}
	if got := jsonInlineBinary(t, encoded, tag.PixelData); !bytes.Equal(got, want) {
		t.Fatalf("InlineBinary = %x, want %x", got, want)
	}

	roundTripped, err := FromJSON(encoded, WithTransferSyntax(transfer.JPEGBaseline8Bit))
	if err != nil {
		t.Fatalf("FromJSON() error = %v", err)
	}
	elem, _ := roundTripped.Get(tag.PixelData)
	sequence, ok := fragmentSequenceOf(elem)
	if !ok {
		t.Fatalf("round-tripped Pixel Data = %T, want a fragment sequence", elem)
	}
	if sequence.FragmentCount() != 1 {
		t.Fatalf("round-tripped Pixel Data has %d fragments, want one", sequence.FragmentCount())
	}
}

// TestNilFragmentIsReported verifies that a nil fragment produces an error from
// the JSON and XML writers instead of panicking on fragment.Size().
func TestNilFragmentIsReported(t *testing.T) {
	fragments := element.NewOtherByteFragment(tag.PixelData)
	fragments.SetOffsetTable([]uint32{0})
	fragments.AddFragment(nil)
	ds := dataset.NewWithTransferSyntax(transfer.JPEGBaseline8Bit)
	if err := ds.Add(fragments); err != nil {
		t.Fatalf("Dataset.Add() error = %v", err)
	}

	if _, err := ToJSON(ds); err == nil || !strings.Contains(err.Error(), "no value buffer") {
		t.Fatalf("ToJSON() error = %v, want no value buffer", err)
	}
	if _, err := ToXML(ds); err == nil || !strings.Contains(err.Error(), "no value buffer") {
		t.Fatalf("ToXML() error = %v, want no value buffer", err)
	}
}

// TestExtendedOffsetTableSuppressesBOTPerDataset verifies that the Extended
// Offset Table flag is scoped to the dataset that carries it: the root Pixel
// Data keeps its Basic Offset Table while an Icon Image Sequence item that has
// its own EOT writes an empty one. Both encoders must agree.
func TestExtendedOffsetTableSuppressesBOTPerDataset(t *testing.T) {
	newPixelData := func() *element.OtherByteFragment {
		fragments := element.NewOtherByteFragment(tag.PixelData)
		fragments.SetOffsetTable([]uint32{0})
		fragments.AddFragment(buffer.NewMemory([]byte{1, 2, 3, 4}))
		return fragments
	}
	newDataset := func() *dataset.Dataset {
		root := dataset.NewWithTransferSyntax(transfer.JPEGBaseline8Bit)
		if err := root.Add(newPixelData()); err != nil {
			t.Fatalf("Dataset.Add() error = %v", err)
		}
		icon := dataset.New()
		if err := icon.Add(newPixelData()); err != nil {
			t.Fatalf("icon.Add() error = %v", err)
		}
		if err := icon.Add(element.NewOtherVeryLong(tag.ExtendedOffsetTable, make([]byte, 8))); err != nil {
			t.Fatalf("icon.Add(EOT) error = %v", err)
		}
		if err := root.Add(dataset.NewSequenceWithItems(tag.IconImageSequence, []*dataset.Dataset{icon})); err != nil {
			t.Fatalf("root.Add(icon sequence) error = %v", err)
		}
		return root
	}

	cases := map[string]struct {
		encode func(*dataset.Dataset) ([]byte, error)
		decode func([]byte) (*dataset.Dataset, error)
	}{
		"json": {
			encode: func(ds *dataset.Dataset) ([]byte, error) { return ToJSON(ds) },
			decode: func(data []byte) (*dataset.Dataset, error) {
				return FromJSON(data, WithTransferSyntax(transfer.JPEGBaseline8Bit))
			},
		},
		"xml": {
			encode: func(ds *dataset.Dataset) ([]byte, error) { return ToXML(ds) },
			decode: func(data []byte) (*dataset.Dataset, error) {
				return FromXML(data, WithXMLTransferSyntax(transfer.JPEGBaseline8Bit))
			},
		},
	}

	for name, codec := range cases {
		t.Run(name, func(t *testing.T) {
			encoded, err := codec.encode(newDataset())
			if err != nil {
				t.Fatalf("encode error = %v", err)
			}
			decoded, err := codec.decode(encoded)
			if err != nil {
				t.Fatalf("decode error = %v", err)
			}

			rootElem, _ := decoded.Get(tag.PixelData)
			rootSequence, ok := fragmentSequenceOf(rootElem)
			if !ok {
				t.Fatalf("root Pixel Data = %T, want a fragment sequence", rootElem)
			}
			if len(rootSequence.OffsetTable()) != 1 {
				t.Fatalf("root OffsetTable = %v, want one entry (no EOT at the root)",
					rootSequence.OffsetTable())
			}

			iconSequence, err := decoded.GetSequence(tag.IconImageSequence)
			if err != nil || iconSequence == nil || iconSequence.Count() != 1 {
				t.Fatal("decoded dataset has no Icon Image Sequence item")
			}
			icon := iconSequence.GetItem(0)
			iconElem, _ := icon.Get(tag.PixelData)
			iconPixelData, ok := fragmentSequenceOf(iconElem)
			if !ok {
				t.Fatalf("icon Pixel Data = %T, want a fragment sequence", iconElem)
			}
			if len(iconPixelData.OffsetTable()) != 0 {
				t.Fatalf("icon OffsetTable = %v, want an empty table (the item carries EOT)",
					iconPixelData.OffsetTable())
			}
			if !icon.Contains(tag.ExtendedOffsetTable) {
				t.Fatal("icon item lost its Extended Offset Table")
			}
		})
	}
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
