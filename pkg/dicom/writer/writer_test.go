// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package writer

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"testing"

	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/unicode"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/parser"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/dicom/uid"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	bufferio "github.com/cocosip/go-dicom/pkg/io/buffer"
	"github.com/cocosip/go-dicom/pkg/io/endian"
)

const dicmPrefix = "DICM"

func addTestSOPUIDs(t *testing.T, ds *dataset.Dataset) {
	t.Helper()
	if err := ds.AddOrUpdate(element.NewString(tag.SOPClassUID, vr.UI, []string{testCTImageStorageUID})); err != nil {
		t.Fatalf("add SOPClassUID: %v", err)
	}
	if err := ds.AddOrUpdate(element.NewString(tag.SOPInstanceUID, vr.UI, []string{"1.2.826.0.1.3680043.10.1142.1"})); err != nil {
		t.Fatalf("add SOPInstanceUID: %v", err)
	}
}

// TestWritePreamble tests preamble writing
func TestWritePreamble(t *testing.T) {
	buf := &bytes.Buffer{}
	w := New(transfer.ExplicitVRLittleEndian)
	w.writer = buf

	if err := w.writePreamble(); err != nil {
		t.Fatalf("writePreamble() error = %v", err)
	}

	// Check preamble length (128 + 4 = 132 bytes)
	if buf.Len() != 132 {
		t.Errorf("Preamble length = %d, want 132", buf.Len())
	}

	// Check DICM prefix
	data := buf.Bytes()
	actualPrefix := string(data[128:132])
	if actualPrefix != dicmPrefix {
		t.Errorf("DICM prefix = %q, want %q", actualPrefix, dicmPrefix)
	}
}

func TestWriteUsesDatasetTransferSyntaxAndSyncsFileMeta(t *testing.T) {
	ds := dataset.NewWithTransferSyntax(transfer.ExplicitVRBigEndian)
	_ = ds.Add(element.NewString(tag.SOPClassUID, vr.UI, []string{testCTImageStorageUID}))
	_ = ds.Add(element.NewString(tag.SOPInstanceUID, vr.UI, []string{testSOPInstanceUID}))
	_ = ds.Add(element.NewString(tag.PatientName, vr.PN, []string{"Meta^Sync"}))

	fmi := dataset.New()
	_ = fmi.Add(element.NewOtherByte(tag.FileMetaInformationVersion, []byte{0x00, 0x01}))
	_ = fmi.Add(element.NewString(tag.ImplementationClassUID, vr.UI, []string{testImplementationClassUID}))
	_ = fmi.Add(element.NewString(tag.TransferSyntaxUID, vr.UI,
		[]string{transfer.ExplicitVRLittleEndian.UID().String()}))

	var buf bytes.Buffer
	if err := Write(&buf, ds, WithFileMetaInfo(fmi)); err != nil {
		t.Fatalf("Write() error = %v", err)
	}

	originalTS, ok := fmi.GetString(tag.TransferSyntaxUID)
	if !ok || originalTS != transfer.ExplicitVRLittleEndian.UID().String() {
		t.Fatalf("caller file meta was mutated to %q", originalTS)
	}

	result, err := parser.Parse(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	gotTS, ok := result.FileMetaInformationDataset().GetString(tag.TransferSyntaxUID)
	if !ok {
		t.Fatal("written file meta missing TransferSyntaxUID")
	}
	if gotTS != transfer.ExplicitVRBigEndian.UID().String() {
		t.Fatalf("TransferSyntaxUID = %q, want %q", gotTS, transfer.ExplicitVRBigEndian.UID().String())
	}
	if result.TransferSyntax != transfer.ExplicitVRBigEndian {
		t.Fatalf("parsed transfer syntax = %v, want ExplicitVRBigEndian", result.TransferSyntax)
	}
}

func TestWriteRejectsExplicitEncodingThatDoesNotMatchDatasetCharset(t *testing.T) {
	ds := dataset.NewWithTransferSyntax(transfer.ExplicitVRLittleEndian)
	addTestSOPUIDs(t, ds)
	if err := ds.SetSpecificCharacterSet("ISO_IR 100"); err != nil {
		t.Fatal(err)
	}
	if err := ds.Add(element.NewStringWithEncoding(tag.PatientName, vr.PN, []string{"张三"}, unicode.UTF8)); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := Write(&buf, ds); err == nil {
		t.Fatal("Write() accepted UTF-8 bytes under ISO_IR 100 declaration")
	} else if !strings.Contains(err.Error(), "encoding does not match") {
		t.Fatalf("Write() error = %v, want charset mismatch", err)
	}
}

func TestWriteFragmentSequenceStreamsFragments(t *testing.T) {
	fs := element.NewOtherByteFragment(tag.PixelData).FragmentSequence
	frag := &trackingBuffer{data: []byte{0x01, 0x02, 0x03}}
	fs.AddFragment(frag)

	var buf bytes.Buffer
	w := New(transfer.ExplicitVRLittleEndian)
	w.writer = &buf
	ds := dataset.New()
	ds.SetAutoValidate(false)
	if err := ds.Add(fs); err != nil {
		t.Fatalf("Dataset.Add(FragmentSequence) error = %v", err)
	}
	if err := w.writeDataset(ds); err != nil {
		t.Fatalf("writeDataset() error = %v", err)
	}

	if frag.dataCalled {
		t.Fatal("writing a fragment sequence called Data(); want streaming through WriteTo")
	}
	if !frag.writeToCalled {
		t.Fatal("writing a fragment sequence did not call WriteTo")
	}
}

func TestWriteAndCloseReturnsCloseError(t *testing.T) {
	closeErr := errors.New("close failed")
	ds := dataset.New()
	_ = ds.Add(element.NewString(tag.PatientName, vr.PN, []string{"Close^Error"}))

	err := writeAndClose(context.Background(), &closeErrorWriter{closeErr: closeErr}, ds)
	if !errors.Is(err, closeErr) {
		t.Fatalf("writeAndClose() error = %v, want close error %v", err, closeErr)
	}
}

type closeErrorWriter struct {
	bytes.Buffer
	closeErr error
}

func (w *closeErrorWriter) Close() error {
	return w.closeErr
}

type trackingBuffer struct {
	data            []byte
	dataCalled      bool
	byteRangeCalled bool
	writeToCalled   bool
}

func (b *trackingBuffer) IsMemory() bool {
	return false
}

func (b *trackingBuffer) Size() uint32 {
	return uint32(len(b.data)) //nolint:gosec // test data is small
}

func (b *trackingBuffer) Data() []byte {
	b.dataCalled = true
	return b.data
}

func (b *trackingBuffer) GetByteRange(offset, count uint32, output []byte) error {
	b.byteRangeCalled = true
	copy(output[:count], b.data[offset:offset+count])
	return nil
}

func (b *trackingBuffer) WriteTo(w io.Writer) (int64, error) {
	b.writeToCalled = true
	n, err := w.Write(b.data)
	return int64(n), err
}

func TestWriteElementConvertsNumericValueByteOrder(t *testing.T) {
	testTag := tag.New(0x7777, 0x0010)
	tests := []struct {
		name   string
		elem   element.Element
		target *transfer.Syntax
		want   []byte
	}{
		{
			name: "US",
			elem: element.NewUnsignedShortWithEndian(testTag, []uint16{0x0102, 0x0304}, endian.Big),
			want: []byte{0x02, 0x01, 0x04, 0x03},
		},
		{
			name:   "US little to big",
			elem:   element.NewUnsignedShortWithEndian(testTag, []uint16{0x0102, 0x0304}, endian.Little),
			target: transfer.ExplicitVRBigEndian,
			want:   []byte{0x01, 0x02, 0x03, 0x04},
		},
		{
			name: "UL",
			elem: element.NewUnsignedLongWithEndian(testTag, []uint32{0x01020304}, endian.Big),
			want: []byte{0x04, 0x03, 0x02, 0x01},
		},
		{
			name: "FD",
			elem: element.NewDoubleWithEndian(testTag, []float64{1}, endian.Big),
			want: []byte{0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0xf0, 0x3f},
		},
		{
			name: "AT swaps 16-bit components",
			elem: mustAttributeTag(t, testTag, []*tag.Tag{tag.New(0x0102, 0x0304)}, endian.Big),
			want: []byte{0x02, 0x01, 0x04, 0x03},
		},
		{
			name: "OW",
			elem: func() element.Element {
				e := element.NewOtherWord(testTag, []byte{0x01, 0x02, 0x03, 0x04})
				element.SetByteOrder(e, binary.BigEndian)
				return e
			}(),
			want: []byte{0x02, 0x01, 0x04, 0x03},
		},
		{
			name: "OF",
			elem: func() element.Element {
				e := element.NewOtherFloat(testTag, []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08})
				element.SetByteOrder(e, binary.BigEndian)
				return e
			}(),
			want: []byte{0x04, 0x03, 0x02, 0x01, 0x08, 0x07, 0x06, 0x05},
		},
		{
			name: "OL",
			elem: func() element.Element {
				e := element.NewOtherLong(testTag, []byte{0x01, 0x02, 0x03, 0x04})
				element.SetByteOrder(e, binary.BigEndian)
				return e
			}(),
			want: []byte{0x04, 0x03, 0x02, 0x01},
		},
		{
			name: "OD",
			elem: func() element.Element {
				e := element.NewOtherDouble(testTag, []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08})
				element.SetByteOrder(e, binary.BigEndian)
				return e
			}(),
			want: []byte{0x08, 0x07, 0x06, 0x05, 0x04, 0x03, 0x02, 0x01},
		},
		{
			name: "OV",
			elem: func() element.Element {
				e := element.NewOtherVeryLong(testTag, []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08})
				element.SetByteOrder(e, binary.BigEndian)
				return e
			}(),
			want: []byte{0x08, 0x07, 0x06, 0x05, 0x04, 0x03, 0x02, 0x01},
		},
		{
			name: "OB is endian-neutral",
			elem: func() element.Element {
				e := element.NewOtherByte(testTag, []byte{0x01, 0x02, 0x03, 0x04})
				element.SetByteOrder(e, binary.BigEndian)
				return e
			}(),
			want: []byte{0x01, 0x02, 0x03, 0x04},
		},
		{
			name: "UN is endian-neutral",
			elem: func() element.Element {
				e := element.NewUnknown(testTag, []byte{0x01, 0x02, 0x03, 0x04})
				element.SetByteOrder(e, binary.BigEndian)
				return e
			}(),
			want: []byte{0x01, 0x02, 0x03, 0x04},
		},
		{
			name: "text is endian-neutral",
			elem: func() element.Element {
				e := element.NewString(testTag, vr.LO, []string{"AB"})
				element.SetByteOrder(e, binary.BigEndian)
				return e
			}(),
			want: []byte("AB"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var output bytes.Buffer
			target := tt.target
			if target == nil {
				target = transfer.ExplicitVRLittleEndian
			}
			w := New(target)
			w.writer = &output
			if err := w.writeElement(tt.elem); err != nil {
				t.Fatalf("writeElement() error = %v", err)
			}

			headerLength := 8
			if !tt.elem.ValueRepresentation().Is16bitLength() {
				headerLength = 12
			}
			if got := output.Bytes()[headerLength:]; !bytes.Equal(got, tt.want) {
				t.Fatalf("value bytes = % x, want % x", got, tt.want)
			}
		})
	}
}

func TestWriteElementStreamsByteOrderConversion(t *testing.T) {
	source := &trackingBuffer{data: []byte{0x01, 0x02, 0x03, 0x04}}
	elem := element.NewOtherWordFromBuffer(tag.PixelData, source)
	element.SetByteOrder(elem, binary.BigEndian)

	var output bytes.Buffer
	w := New(transfer.ExplicitVRLittleEndian)
	w.writer = &output
	if err := w.writeElement(elem); err != nil {
		t.Fatalf("writeElement() error = %v", err)
	}

	if source.dataCalled {
		t.Fatal("writeElement() called Data(); want bounded byte-range reads")
	}
	if source.writeToCalled {
		t.Fatal("writeElement() called WriteTo(); want byte-order conversion")
	}
	if !source.byteRangeCalled {
		t.Fatal("writeElement() did not read the source through GetByteRange")
	}
	if got, want := output.Bytes()[12:], []byte{0x02, 0x01, 0x04, 0x03}; !bytes.Equal(got, want) {
		t.Fatalf("value bytes = % x, want % x", got, want)
	}
}

func TestWriteElementPreservesUnspecifiedRawByteOrder(t *testing.T) {
	elem := element.NewOtherWord(tag.PixelData, []byte{0x12, 0x34})

	var output bytes.Buffer
	w := New(transfer.ExplicitVRBigEndian)
	w.writer = &output
	if err := w.writeElement(elem); err != nil {
		t.Fatalf("writeElement() error = %v", err)
	}

	if got, want := output.Bytes()[12:], []byte{0x12, 0x34}; !bytes.Equal(got, want) {
		t.Fatalf("value bytes = % x, want unchanged unspecified raw bytes % x", got, want)
	}
}

func TestWriteElementPreservesUnspecifiedRawByteOrderAfterClone(t *testing.T) {
	source := element.NewOtherWord(tag.PixelData, []byte{0x12, 0x34})
	checkedClone, err := element.DeepCloneChecked(source)
	if err != nil {
		t.Fatalf("DeepCloneChecked() error = %v", err)
	}

	clones := []struct {
		name string
		elem element.Element
	}{
		{name: "DeepClone", elem: element.DeepClone(source)},
		{name: "DeepCloneChecked", elem: checkedClone},
	}

	for _, tt := range clones {
		t.Run(tt.name, func(t *testing.T) {
			var output bytes.Buffer
			w := New(transfer.ExplicitVRBigEndian)
			w.writer = &output
			if err := w.writeElement(tt.elem); err != nil {
				t.Fatalf("writeElement() error = %v", err)
			}

			if got, want := output.Bytes()[12:], []byte{0x12, 0x34}; !bytes.Equal(got, want) {
				t.Fatalf("value bytes = % x, want unchanged unspecified raw bytes % x", got, want)
			}
		})
	}
}

func TestWriteElementInByteSwapUnitUsesVRUnitForPixelData(t *testing.T) {
	tests := []struct {
		name          string
		bitsAllocated uint16
		elem          element.Element
		want          []byte
	}{
		{
			name:          "32-bit PixelData swaps in 2-byte OW words",
			bitsAllocated: 32,
			elem: func() element.Element {
				e := element.NewOtherWord(tag.PixelData, []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08})
				element.SetByteOrder(e, binary.BigEndian)
				return e
			}(),
			want: []byte{0x02, 0x01, 0x04, 0x03, 0x06, 0x05, 0x08, 0x07},
		},
		{
			name:          "16-bit PixelData swaps in 2-byte samples",
			bitsAllocated: 16,
			elem: func() element.Element {
				e := element.NewOtherWord(tag.PixelData, []byte{0x01, 0x02, 0x03, 0x04})
				element.SetByteOrder(e, binary.BigEndian)
				return e
			}(),
			want: []byte{0x02, 0x01, 0x04, 0x03},
		},
		{
			name:          "non-PixelData OW ignores BitsAllocated",
			bitsAllocated: 32,
			elem: func() element.Element {
				e := element.NewOtherWord(tag.New(0x7777, 0x0010), []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08})
				element.SetByteOrder(e, binary.BigEndian)
				return e
			}(),
			want: []byte{0x02, 0x01, 0x04, 0x03, 0x06, 0x05, 0x08, 0x07},
		},
		{
			name:          "UL ignores BitsAllocated",
			bitsAllocated: 32,
			elem:          element.NewUnsignedLongWithEndian(tag.New(0x7777, 0x0020), []uint32{0x01020304}, endian.Big),
			want:          []byte{0x04, 0x03, 0x02, 0x01},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			container := dataset.New()
			if err := container.Add(element.NewUnsignedShort(tag.BitsAllocated, []uint16{tt.bitsAllocated})); err != nil {
				t.Fatalf("add BitsAllocated: %v", err)
			}
			var output bytes.Buffer
			w := New(transfer.ExplicitVRLittleEndian)
			w.writer = &output
			if err := w.writeElementIn(tt.elem, container); err != nil {
				t.Fatalf("writeElementIn() error = %v", err)
			}
			headerLength := 8
			if !tt.elem.ValueRepresentation().Is16bitLength() {
				headerLength = 12
			}
			if got := output.Bytes()[headerLength:]; !bytes.Equal(got, tt.want) {
				t.Fatalf("value bytes = % x, want % x", got, tt.want)
			}
		})
	}
}

func TestWriteElementRejectsInvalidByteSwapLength(t *testing.T) {
	for _, sourceOrder := range []binary.ByteOrder{binary.LittleEndian, binary.BigEndian} {
		elem := element.NewOtherLong(tag.New(0x7777, 0x0020), []byte{0x01, 0x02})
		element.SetByteOrder(elem, sourceOrder)

		var output bytes.Buffer
		w := New(transfer.ExplicitVRLittleEndian)
		w.writer = &output
		err := w.writeElement(elem)
		if err == nil {
			t.Fatalf("writeElement() with source order %T error = nil, want invalid byte-swap length error", sourceOrder)
		}
		if !strings.Contains(err.Error(), "not divisible") {
			t.Fatalf("writeElement() error = %v, want divisibility detail", err)
		}
	}
}

// TestWriteTag tests tag writing
func TestWriteTag(t *testing.T) {
	t.Run("LittleEndian", func(t *testing.T) {
		buf := &bytes.Buffer{}
		w := New(transfer.ExplicitVRLittleEndian)
		w.writer = buf

		testTag := tag.New(0x0010, 0x0010)
		if err := w.writeTag(testTag); err != nil {
			t.Fatalf("writeTag() error = %v", err)
		}

		if buf.Len() != 4 {
			t.Errorf("Tag length = %d, want 4", buf.Len())
		}

		// Verify bytes
		data := buf.Bytes()
		group := binary.LittleEndian.Uint16(data[0:2])
		elem := binary.LittleEndian.Uint16(data[2:4])

		if group != 0x0010 {
			t.Errorf("Group = %04X, want 0010", group)
		}
		if elem != 0x0010 {
			t.Errorf("Element = %04X, want 0010", elem)
		}
	})
}

// TestWriteVR tests VR writing
func TestWriteVR(t *testing.T) {
	buf := &bytes.Buffer{}
	w := New(transfer.ExplicitVRLittleEndian)
	w.writer = buf

	if err := w.writeVR(vr.PN); err != nil {
		t.Fatalf("writeVR() error = %v", err)
	}

	if buf.Len() != 2 {
		t.Errorf("VR length = %d, want 2", buf.Len())
	}

	vrCode := buf.String()
	if vrCode != "PN" {
		t.Errorf("VR = %q, want %q", vrCode, "PN")
	}
}

// TestWriteLength tests length writing
func TestWriteLength(t *testing.T) {
	t.Run("16BitLength", func(t *testing.T) {
		buf := &bytes.Buffer{}
		w := New(transfer.ExplicitVRLittleEndian)
		w.writer = buf
		w.isExplicitVR = true

		if err := w.writeLength(vr.PN, 100); err != nil {
			t.Fatalf("writeLength() error = %v", err)
		}

		if buf.Len() != 2 {
			t.Errorf("Length field size = %d, want 2", buf.Len())
		}

		length := binary.LittleEndian.Uint16(buf.Bytes())
		if length != 100 {
			t.Errorf("Length = %d, want 100", length)
		}
	})

	t.Run("32BitLength", func(t *testing.T) {
		buf := &bytes.Buffer{}
		w := New(transfer.ExplicitVRLittleEndian)
		w.writer = buf
		w.isExplicitVR = true

		if err := w.writeLength(vr.SQ, 1000); err != nil {
			t.Fatalf("writeLength() error = %v", err)
		}

		// 2 bytes reserved + 4 bytes length = 6 bytes
		if buf.Len() != 6 {
			t.Errorf("Length field size = %d, want 6", buf.Len())
		}

		data := buf.Bytes()
		reserved := binary.LittleEndian.Uint16(data[0:2])
		length := binary.LittleEndian.Uint32(data[2:6])

		if reserved != 0 {
			t.Errorf("Reserved = %d, want 0", reserved)
		}
		if length != 1000 {
			t.Errorf("Length = %d, want 1000", length)
		}
	})

	t.Run("ImplicitVR", func(t *testing.T) {
		buf := &bytes.Buffer{}
		w := New(transfer.ExplicitVRLittleEndian)
		w.writer = buf
		w.isExplicitVR = false

		if err := w.writeLength(vr.PN, 2000); err != nil {
			t.Fatalf("writeLength() error = %v", err)
		}

		// Implicit VR always uses 32-bit length
		if buf.Len() != 4 {
			t.Errorf("Length field size = %d, want 4", buf.Len())
		}

		length := binary.LittleEndian.Uint32(buf.Bytes())
		if length != 2000 {
			t.Errorf("Length = %d, want 2000", length)
		}
	})
}

// TestWriteElement tests element writing
func TestWriteElement(t *testing.T) {
	t.Run("StringElement", func(t *testing.T) {
		buf := &bytes.Buffer{}
		w := New(transfer.ExplicitVRLittleEndian)
		w.writer = buf

		elem := element.NewString(tag.PatientName, vr.PN, []string{testPatientNameJohn})
		if err := w.writeElement(elem); err != nil {
			t.Fatalf("writeElement() error = %v", err)
		}

		// Tag (4) + VR (2) + Length (2) + Value (8) = 16 bytes
		if buf.Len() != 16 {
			t.Errorf("Element size = %d, want 16", buf.Len())
		}
	})

	t.Run("UnsignedShortElement", func(t *testing.T) {
		buf := &bytes.Buffer{}
		w := New(transfer.ExplicitVRLittleEndian)
		w.writer = buf

		elem := element.NewUnsignedShort(tag.Rows, []uint16{512})
		if err := w.writeElement(elem); err != nil {
			t.Fatalf("writeElement() error = %v", err)
		}

		// Tag (4) + VR (2) + Length (2) + Value (2) = 10 bytes
		if buf.Len() != 10 {
			t.Errorf("Element size = %d, want 10", buf.Len())
		}
	})

	t.Run("OddLengthStringElementIsPadded", func(t *testing.T) {
		buf := &bytes.Buffer{}
		w := New(transfer.ExplicitVRLittleEndian)
		w.writer = buf

		elem := element.NewString(tag.PatientID, vr.LO, []string{"A"})
		if err := w.writeElement(elem); err != nil {
			t.Fatalf("writeElement() error = %v", err)
		}

		data := buf.Bytes()
		if got := binary.LittleEndian.Uint16(data[6:8]); got != 2 {
			t.Fatalf("VL = %d, want 2", got)
		}
		if got := data[8:10]; !bytes.Equal(got, []byte{'A', ' '}) {
			t.Fatalf("value bytes = %v, want %v", got, []byte{'A', ' '})
		}
	})
}

// TestWriteSimpleDataset tests writing a simple dataset
func TestWriteSimpleDataset(t *testing.T) {
	buf := &bytes.Buffer{}

	// Create dataset
	ds := dataset.New()
	addTestSOPUIDs(t, ds)
	if err := ds.Add(element.NewString(tag.PatientName, vr.PN, []string{testPatientNameJohn})); err != nil {
		t.Fatalf("Add() error: %v", err)
	}
	if err := ds.Add(element.NewUnsignedShort(tag.Rows, []uint16{512})); err != nil {
		t.Fatalf("Add() error: %v", err)
	}

	// Write (using defaults)
	if err := Write(buf, ds); err != nil {
		t.Fatalf("Write() error = %v", err)
	}

	// Check that something was written
	if buf.Len() == 0 {
		t.Error("Nothing was written")
	}

	// Check preamble
	data := buf.Bytes()
	if len(data) < 132 {
		t.Error("Output too short to contain preamble")
	}

	actualPrefix := string(data[128:132])
	if actualPrefix != dicmPrefix {
		t.Errorf("DICM prefix = %q, want %q", actualPrefix, dicmPrefix)
	}
}

func TestWriteNilDataset(t *testing.T) {
	buf := &bytes.Buffer{}
	if err := Write(buf, nil); err == nil {
		t.Fatal("Write() should fail for nil dataset")
	}
}

func TestWritePart10RequiresDatasetSOPUIDs(t *testing.T) {
	tests := []struct {
		name string
		ds   *dataset.Dataset
	}{
		{"missing SOP Class UID", func() *dataset.Dataset {
			ds := dataset.New()
			_ = ds.Add(element.NewString(tag.SOPInstanceUID, vr.UI, []string{testSOPInstanceUID}))
			return ds
		}()},
		{"missing SOP Instance UID", func() *dataset.Dataset {
			ds := dataset.New()
			_ = ds.Add(element.NewString(tag.SOPClassUID, vr.UI, []string{testCTImageStorageUID}))
			return ds
		}()},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := Write(&bytes.Buffer{}, tt.ds); err == nil {
				t.Fatal("Write() succeeded without required Dataset SOP UID")
			}
		})
	}
}

func TestWritePart10RejectsMismatchedMediaStorageSOPUIDs(t *testing.T) {
	ds := dataset.New()
	_ = ds.Add(element.NewString(tag.SOPClassUID, vr.UI, []string{testCTImageStorageUID}))
	_ = ds.Add(element.NewString(tag.SOPInstanceUID, vr.UI, []string{testSOPInstanceUID}))

	tests := []struct {
		name string
		tag  *tag.Tag
	}{
		{"SOP Class UID", tag.MediaStorageSOPClassUID},
		{"SOP Instance UID", tag.MediaStorageSOPInstanceUID},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fmi := dataset.New()
			_ = fmi.Add(element.NewString(tt.tag, vr.UI, []string{"9.9.9"}))
			if err := Write(&bytes.Buffer{}, ds, WithFileMetaInfo(fmi)); err == nil {
				t.Fatal("Write() succeeded with mismatched File Meta SOP UID")
			}
		})
	}
}

func TestWritePart10AllowsDICOMDIRIdentityInFileMetaOnly(t *testing.T) {
	ds := dataset.New()
	_ = ds.Add(element.NewString(tag.FileSetID, vr.CS, []string{"TEST"}))
	fmi := dataset.New()
	_ = fmi.Add(element.NewOtherByte(tag.FileMetaInformationVersion, []byte{0x00, 0x01}))
	_ = fmi.Add(element.NewString(tag.ImplementationClassUID, vr.UI, []string{testImplementationClassUID}))
	_ = fmi.Add(element.NewString(tag.MediaStorageSOPClassUID, vr.UI, []string{uid.MediaStorageDirectoryStorage.UID()}))
	_ = fmi.Add(element.NewString(tag.MediaStorageSOPInstanceUID, vr.UI, []string{testSOPInstanceUID}))

	if err := Write(&bytes.Buffer{}, ds, WithFileMetaInfo(fmi)); err != nil {
		t.Fatalf("Write() rejected standard DICOMDIR identity placement: %v", err)
	}
}

func TestWriteValidatesCallerSuppliedFileMetaInformation(t *testing.T) {
	newFMI := func() *dataset.Dataset {
		fmi := dataset.New()
		_ = fmi.Add(element.NewOtherByte(tag.FileMetaInformationVersion, []byte{0x00, 0x01}))
		_ = fmi.Add(element.NewString(tag.ImplementationClassUID, vr.UI, []string{testImplementationClassUID}))
		return fmi
	}
	newDataset := func() *dataset.Dataset {
		ds := dataset.New()
		addTestSOPUIDs(t, ds)
		return ds
	}

	t.Run("missing File Meta Information Version", func(t *testing.T) {
		fmi := dataset.New()
		_ = fmi.Add(element.NewString(tag.ImplementationClassUID, vr.UI, []string{testImplementationClassUID}))
		err := Write(&bytes.Buffer{}, newDataset(), WithFileMetaInfo(fmi))
		if err == nil || !strings.Contains(err.Error(), "FileMetaInformationVersion") {
			t.Fatalf("Write() error = %v, want missing FileMetaInformationVersion", err)
		}
	})

	t.Run("empty File Meta Information Version", func(t *testing.T) {
		fmi := newFMI()
		_ = fmi.AddOrUpdate(element.NewOtherByte(tag.FileMetaInformationVersion, nil))
		err := Write(&bytes.Buffer{}, newDataset(), WithFileMetaInfo(fmi))
		if err == nil || !strings.Contains(err.Error(), "FileMetaInformationVersion") {
			t.Fatalf("Write() error = %v, want empty FileMetaInformationVersion rejection", err)
		}
	})

	t.Run("missing Implementation Class UID", func(t *testing.T) {
		fmi := dataset.New()
		_ = fmi.Add(element.NewOtherByte(tag.FileMetaInformationVersion, []byte{0x00, 0x01}))
		err := Write(&bytes.Buffer{}, newDataset(), WithFileMetaInfo(fmi))
		if err == nil || !strings.Contains(err.Error(), "ImplementationClassUID") {
			t.Fatalf("Write() error = %v, want missing ImplementationClassUID", err)
		}
	})

	t.Run("UN value representation", func(t *testing.T) {
		fmi := newFMI()
		fmi.SetAutoValidate(false)
		if err := fmi.Add(element.NewString(tag.New(0x0002, 0x1000), vr.UN, []string{"x"})); err != nil {
			t.Fatalf("Add(UN) error: %v", err)
		}
		err := Write(&bytes.Buffer{}, newDataset(), WithFileMetaInfo(fmi))
		if err == nil || !strings.Contains(err.Error(), "UN") {
			t.Fatalf("Write() error = %v, want VR UN rejection", err)
		}
	})

	t.Run("valid File Meta Information", func(t *testing.T) {
		if err := Write(&bytes.Buffer{}, newDataset(), WithFileMetaInfo(newFMI())); err != nil {
			t.Fatalf("Write() rejected valid File Meta Information: %v", err)
		}
	})
}

func TestWriteNormalizesCompatibleFutureFileMetaInformationVersion(t *testing.T) {
	ds := dataset.New()
	addTestSOPUIDs(t, ds)
	fmi := dataset.New()
	_ = fmi.Add(element.NewOtherByte(tag.FileMetaInformationVersion, []byte{0x00, 0x01}))
	_ = fmi.Add(element.NewString(tag.ImplementationClassUID, vr.UI, []string{testImplementationClassUID}))

	var first bytes.Buffer
	if err := Write(&first, ds, WithFileMetaInfo(fmi)); err != nil {
		t.Fatalf("Write(source) error = %v", err)
	}
	raw := append([]byte(nil), first.Bytes()...)
	header := []byte{
		0x02, 0x00, 0x01, 0x00,
		'O', 'B', 0x00, 0x00,
		0x02, 0x00, 0x00, 0x00,
	}
	idx := bytes.Index(raw, header)
	if idx < 0 {
		t.Fatal("FileMetaInformationVersion element header not found")
	}
	copy(raw[idx+len(header):idx+len(header)+2], []byte{0x00, 0x03})

	parsed, err := parser.Parse(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("Parse(future version) error = %v", err)
	}
	if version := parsed.FileMetaInformationDataset().GetOrNil(tag.FileMetaInformationVersion); version == nil ||
		!bytes.Equal(version.Buffer().Data(), []byte{0x00, 0x03}) {
		t.Fatalf("parsed version = %v, want 0003", version)
	}
	if err := parsed.FileMetaInformation.Validate(); err != nil {
		t.Fatalf("FileMetaInformation.Validate() rejected compatible future version: %v", err)
	}

	var out bytes.Buffer
	if err := Write(&out, parsed.Dataset, WithFileMetaInfo(parsed.FileMetaInformationDataset())); err != nil {
		t.Fatalf("Write(future version) error = %v", err)
	}
	written, err := parser.Parse(bytes.NewReader(out.Bytes()))
	if err != nil {
		t.Fatalf("Parse(output) error = %v", err)
	}
	outVersion := written.FileMetaInformationDataset().GetOrNil(tag.FileMetaInformationVersion)
	if outVersion == nil || !bytes.Equal(outVersion.Buffer().Data(), []byte{0x00, 0x01}) {
		t.Fatalf("output version = %v, want normalized 0001", outVersion)
	}
	if got := parsed.FileMetaInformationDataset().GetOrNil(tag.FileMetaInformationVersion).Buffer().Data(); !bytes.Equal(got, []byte{0x00, 0x03}) {
		t.Fatalf("caller File Meta Information mutated to %x, want source 0003", got)
	}
}

func TestWriteRejectsEncapsulatedTransferSyntaxWithoutPixelData(t *testing.T) {
	ds := dataset.New()
	addTestSOPUIDs(t, ds)
	_ = ds.Add(element.NewString(tag.PatientName, vr.PN, []string{testPatientName}))

	err := Write(&bytes.Buffer{}, ds, WithTransferSyntax(transfer.JPEGBaseline8Bit))
	if err == nil {
		t.Fatal("Write() accepted an encapsulated transfer syntax without top-level Pixel Data")
	}
	if !strings.Contains(err.Error(), "Pixel Data") {
		t.Fatalf("Write() error = %v, want missing Pixel Data error", err)
	}
}

func TestWriteRejectsPixelDataRepresentationTransferSyntaxMismatch(t *testing.T) {
	newDataset := func(pixelData element.Element) *dataset.Dataset {
		ds := dataset.New()
		_ = ds.Add(element.NewString(tag.SOPClassUID, vr.UI, []string{testCTImageStorageUID}))
		_ = ds.Add(element.NewString(tag.SOPInstanceUID, vr.UI, []string{testSOPInstanceUID}))
		_ = ds.Add(pixelData)
		return ds
	}

	fragments := element.NewOtherByteFragment(tag.PixelData)
	fragments.AddFragment(bufferio.NewMemory([]byte{0x01, 0x02}))
	tests := []struct {
		name string
		ds   *dataset.Dataset
		ts   *transfer.Syntax
	}{
		{"native pixels with encapsulated syntax", newDataset(element.NewOtherByte(tag.PixelData, []byte{0x01, 0x02})), transfer.JPEG2000Lossless},
		{"fragments with native syntax", newDataset(fragments), transfer.ExplicitVRLittleEndian},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := Write(&bytes.Buffer{}, tt.ds, WithTransferSyntax(tt.ts)); err == nil {
				t.Fatal("Write() succeeded with incompatible Pixel Data representation")
			}
		})
	}
}

// TestWriteWithoutPreamble tests writing without preamble
func TestWriteWithoutPreamble(t *testing.T) {
	buf := &bytes.Buffer{}

	ds := dataset.New()
	if err := ds.Add(element.NewString(tag.PatientName, vr.PN, []string{"Test"})); err != nil {
		t.Fatalf("Add() error: %v", err)
	}

	if err := Write(buf, ds, WithoutPreamble()); err != nil {
		t.Fatalf("Write() error = %v", err)
	}

	// Should not start with preamble
	data := buf.Bytes()
	if len(data) >= 132 {
		dicmCheck := string(data[128:132])
		if dicmCheck == dicmPrefix {
			t.Error("Should not contain DICM prefix when WithoutPreamble is used")
		}
	}
}

// TestWriteSequence tests writing a sequence
func TestWriteSequence(t *testing.T) {
	buf := &bytes.Buffer{}
	w := New(transfer.ExplicitVRLittleEndian)
	w.writer = buf

	// Create a sequence with one item
	seq := dataset.NewSequence(tag.New(0x0008, 0x1140))
	item := dataset.New()
	if err := item.Add(element.NewString(tag.New(0x0008, 0x1155), vr.UI, []string{testReferencedUID})); err != nil {
		t.Fatalf("Item.Add() error: %v", err)
	}
	seq.AddItem(item)

	ds := dataset.New()
	ds.SetAutoValidate(false)
	if err := ds.Add(seq); err != nil {
		t.Fatalf("Dataset.Add(Sequence) error = %v", err)
	}
	if err := w.writeDataset(ds); err != nil {
		t.Fatalf("writeDataset() error = %v", err)
	}

	// Sequence should have been written
	if buf.Len() == 0 {
		t.Error("Nothing was written")
	}

	// Check for sequence delimitation tag (FFFE,E0DD) at the end
	data := buf.Bytes()
	if len(data) < 8 {
		t.Error("Sequence output too short")
	}

	// The last 8 bytes should be the delimitation tag and length
	lastBytes := data[len(data)-8:]
	delimGroup := binary.LittleEndian.Uint16(lastBytes[0:2])
	delimElem := binary.LittleEndian.Uint16(lastBytes[2:4])
	delimLength := binary.LittleEndian.Uint32(lastBytes[4:8])

	if delimGroup != 0xFFFE || delimElem != 0xE0DD {
		t.Errorf("Expected sequence delimitation tag (FFFE,E0DD), got (%04X,%04X)",
			delimGroup, delimElem)
	}
	if delimLength != 0 {
		t.Errorf("Delimitation length = %d, want 0", delimLength)
	}
}

// TestRoundTrip tests write then read
func TestRoundTrip(t *testing.T) {
	buf := &bytes.Buffer{}

	ds := dataset.New()
	addTestSOPUIDs(t, ds)
	if err := ds.Add(element.NewString(tag.PatientName, vr.PN, []string{testPatientNameJohn})); err != nil {
		t.Fatalf("Add() error: %v", err)
	}
	if err := ds.Add(element.NewString(tag.PatientID, vr.LO, []string{"12345"})); err != nil {
		t.Fatalf("Add() error: %v", err)
	}
	if err := ds.Add(element.NewUnsignedShort(tag.Rows, []uint16{512})); err != nil {
		t.Fatalf("Add() error: %v", err)
	}
	if err := ds.Add(element.NewUnsignedShort(tag.Columns, []uint16{512})); err != nil {
		t.Fatalf("Add() error: %v", err)
	}

	if err := Write(buf, ds); err != nil {
		t.Fatalf("Write() error = %v", err)
	}

	t.Logf("Wrote %d bytes", buf.Len())

	// Verify basic structure
	data := buf.Bytes()

	// Should have preamble
	if len(data) < 132 {
		t.Fatal("Output too short")
	}

	// Should have DICM
	if string(data[128:132]) != dicmPrefix {
		t.Error("Missing DICM prefix")
	}
}

// Benchmark tests for Writer

func BenchmarkWriteSmallDataset(b *testing.B) {
	// A Part 10 write requires SOP Class/Instance UID; without them Write
	// returns an error and writes nothing.
	ds := dataset.New()
	addBenchmarkSOPCommon(ds)
	_ = ds.Add(element.NewString(tag.PatientName, vr.PN, []string{testPatientNameJohn}))
	_ = ds.Add(element.NewString(tag.StudyDate, vr.DA, []string{"20250106"}))
	_ = ds.Add(element.NewString(tag.Modality, vr.CS, []string{"CT"}))

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		buf := &bytes.Buffer{}
		if err := Write(buf, ds, WithTransferSyntax(transfer.ExplicitVRLittleEndian)); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkWriteMediumDataset(b *testing.B) {
	// Create a medium dataset with 50 elements
	ds := dataset.New()
	addBenchmarkSOPCommon(ds)
	for elem := uint16(0); elem < 50; elem++ {
		t := tag.New(0x0010, elem)
		_ = ds.Add(element.NewString(t, vr.LO, []string{"TestValue"}))
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		buf := &bytes.Buffer{}
		if err := Write(buf, ds, WithTransferSyntax(transfer.ExplicitVRLittleEndian)); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkWriteLargeDataset(b *testing.B) {
	// Create a large dataset with 200 elements
	ds := dataset.New()
	addBenchmarkSOPCommon(ds)
	for elem := uint16(0); elem < 200; elem++ {
		t := tag.New(0x0010, elem)
		_ = ds.Add(element.NewString(t, vr.LO, []string{"TestValue"}))
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		buf := &bytes.Buffer{}
		if err := Write(buf, ds, WithTransferSyntax(transfer.ExplicitVRLittleEndian)); err != nil {
			b.Fatal(err)
		}
	}
}

// addBenchmarkSOPCommon adds the Part 10 identifiers every dataset needs.
func addBenchmarkSOPCommon(ds *dataset.Dataset) {
	_ = ds.Add(element.NewString(tag.SOPClassUID, vr.UI, []string{"1.2.840.10008.5.1.4.1.1.2"}))
	_ = ds.Add(element.NewString(tag.SOPInstanceUID, vr.UI, []string{"1.2.826.0.1.3680043.10.1"}))
}

func BenchmarkWriteTag(b *testing.B) {
	buf := &bytes.Buffer{}
	w := New(transfer.ExplicitVRLittleEndian)
	w.writer = buf
	testTag := tag.New(0x0010, 0x0010)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		buf.Reset()
		_ = w.writeTag(testTag)
	}
}

func BenchmarkWriteElement(b *testing.B) {
	elem := element.NewString(tag.PatientName, vr.PN, []string{testPatientNameJohn})

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		buf := &bytes.Buffer{}
		w := New(transfer.ExplicitVRLittleEndian)
		w.writer = buf
		_ = w.writeElement(elem)
	}
}

func TestWriteRejectsStringEncodingError(t *testing.T) {
	elem := element.NewStringWithEncoding(tag.PatientName, vr.PN, []string{"张三"}, charmap.ISO8859_1)
	ds := dataset.New()
	ds.SetAutoValidate(false)
	if err := ds.Add(elem); err != nil {
		t.Fatalf("Add() error = %v", err)
	}
	var out bytes.Buffer
	if err := Write(&out, ds, WithoutPreamble()); err == nil {
		t.Fatal("Write() succeeded with an unrepresentable string")
	}
}

func TestWriteRejectsUndeclaredUTF8Fallback(t *testing.T) {
	ds := dataset.New()
	ds.SetAutoValidate(false)
	if err := ds.Add(element.NewString(tag.PatientName, vr.PN, []string{"张三"})); err != nil {
		t.Fatalf("Add() error = %v", err)
	}
	var out bytes.Buffer
	if err := Write(&out, ds, WithoutPreamble()); err == nil {
		t.Fatal("Write() succeeded without Specific Character Set")
	}
}

func TestWriteRejectsUndeclaredUTF8FallbackForTypedString(t *testing.T) {
	ds := dataset.New()
	ds.SetAutoValidate(false)
	if err := ds.Add(element.NewPersonName(tag.PatientName, []string{"张三"})); err != nil {
		t.Fatalf("Add() error = %v", err)
	}
	var out bytes.Buffer
	if err := Write(&out, ds, WithoutPreamble()); err == nil {
		t.Fatal("Write() succeeded without Specific Character Set for typed PersonName")
	}
}

func TestWriteAllowsUTF8FallbackWhenCharacterSetDeclared(t *testing.T) {
	ds := dataset.New()
	ds.SetAutoValidate(false)
	if err := ds.SetSpecificCharacterSet("ISO_IR 192"); err != nil {
		t.Fatalf("SetSpecificCharacterSet() error = %v", err)
	}
	if err := ds.Add(element.NewString(tag.PatientName, vr.PN, []string{"张三"})); err != nil {
		t.Fatalf("Add() error = %v", err)
	}
	var out bytes.Buffer
	if err := Write(&out, ds, WithoutPreamble()); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
}

func TestWriteUsesDefaultCharacterSetWhenDeclarationIsAbsent(t *testing.T) {
	ds := dataset.New()
	if err := ds.AddValue(tag.PatientName, "DOE^JOHN"); err != nil {
		t.Fatalf("AddValue() error = %v", err)
	}
	var out bytes.Buffer
	if err := Write(&out, ds, WithoutPreamble()); err != nil {
		t.Fatalf("Write() error = %v; missing Specific Character Set should use DICOM default", err)
	}
}

func BenchmarkWritePreamble(b *testing.B) {
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		buf := &bytes.Buffer{}
		w := New(transfer.ExplicitVRLittleEndian)
		w.writer = buf
		_ = w.writePreamble()
	}
}

func mustAttributeTag(t *testing.T, tg *tag.Tag, values []*tag.Tag, e endian.Endian) element.Element {
	t.Helper()
	attr, err := element.NewAttributeTagWithEndian(tg, values, e)
	if err != nil {
		t.Fatalf("NewAttributeTagWithEndian() error = %v", err)
	}
	return attr
}
