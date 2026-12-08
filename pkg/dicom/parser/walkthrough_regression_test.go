// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package parser

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"errors"
	"io"
	"runtime"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
)

// countingReadSeeker records how many payload bytes the parser actually read,
// so "seek past" and "read and discard" can be told apart.
type countingReadSeeker struct {
	data  []byte
	pos   int64
	bytes int64
}

func (r *countingReadSeeker) Read(p []byte) (int, error) {
	if r.pos >= int64(len(r.data)) {
		return 0, io.EOF
	}
	n := copy(p, r.data[r.pos:])
	r.pos += int64(n)
	r.bytes += int64(n)
	return n, nil
}

func (r *countingReadSeeker) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekStart:
		r.pos = offset
	case io.SeekCurrent:
		r.pos += offset
	case io.SeekEnd:
		r.pos = int64(len(r.data)) + offset
	}
	return r.pos, nil
}

func newExplicitFile(elements ...[]byte) []byte {
	var buf bytes.Buffer
	buf.Write(make([]byte, 128))
	buf.WriteString("DICM")
	writeExplicitStringElement(&buf, tag.TransferSyntaxUID, "UI", []byte(testExplicitVRLittleLE+"\x00"))
	for _, element := range elements {
		buf.Write(element)
	}
	return buf.Bytes()
}

func explicitLongElement(t *testing.T, tg *tag.Tag, declared uint32, value []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	writeExplicitLongValueElement(&buf, tg, "OW", value)
	// Rewrite the 4-byte length field with the declared value while keeping the
	// short payload, producing a value that runs past the end of the stream.
	raw := buf.Bytes()
	if len(raw) < 12 {
		t.Fatalf("unexpected encoded header length %d", len(raw))
	}
	raw[8] = byte(declared)
	raw[9] = byte(declared >> 8)
	raw[10] = byte(declared >> 16)
	raw[11] = byte(declared >> 24)
	return raw
}

// TestParseRejectsValueLengthBeyondEOF verifies that a lazy value whose declared
// length runs past the end of a seekable stream is reported while parsing,
// instead of producing an element that can never be read.
func TestParseRejectsValueLengthBeyondEOF(t *testing.T) {
	const declared = 2 * 1024 * 1024
	file := newExplicitFile(explicitLongElement(t, tag.PixelData, declared, make([]byte, 8)))

	if _, err := Parse(bytes.NewReader(file)); err == nil {
		t.Fatal("Parse() accepted a value length beyond the end of the stream")
	}
}

// TestParseAcceptsValueAtExactEOF guards the check above against rejecting a
// value that ends exactly on the last byte of the stream.
func TestParseAcceptsValueAtExactEOF(t *testing.T) {
	const declared = 2 * 1024 * 1024
	file := newExplicitFile(explicitLongElement(t, tag.PixelData, declared, make([]byte, declared)))

	result, err := Parse(bytes.NewReader(file))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	elem, ok := result.Dataset.Get(tag.PixelData)
	if !ok || elem.Length() != declared {
		t.Fatalf("PixelData length = %d, want %d", elem.Length(), declared)
	}
}

// TestParseDuplicateTagLastWins verifies that a repeated tag keeps the last
// occurrence instead of making the whole file unreadable, and that the strict
// option still rejects it.
func TestParseDuplicateTagLastWins(t *testing.T) {
	file := newExplicitFile(
		explicitStringElement(t, tag.PatientName, "PN", []byte("FIRST^NAME")),
		explicitStringElement(t, tag.PatientName, "PN", []byte("SECOND^NAME")),
	)

	result, err := Parse(bytes.NewReader(file))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	value, ok := result.Dataset.GetString(tag.PatientName)
	if !ok {
		t.Fatal("PatientName not found")
	}
	if value != "SECOND^NAME" {
		t.Fatalf("PatientName = %q, want the last occurrence", value)
	}

	if _, err := Parse(bytes.NewReader(file), WithStrictDuplicates(true)); err == nil {
		t.Fatal("Parse(WithStrictDuplicates(true)) accepted a duplicate tag")
	}
}

// TestParseDuplicateTagInsideSequenceItemFollowsDuplicatePolicy verifies that
// the duplicate policy reaches sequence items: an item is a dataset, so a
// repeated tag there obeys the same last-occurrence/strict rules as the top
// level instead of aborting the parse unconditionally.
func TestParseDuplicateTagInsideSequenceItemFollowsDuplicatePolicy(t *testing.T) {
	var item bytes.Buffer
	writeExplicitStringElement(&item, tag.PatientName, "PN", []byte("FIRST^NAME"))
	writeExplicitStringElement(&item, tag.PatientName, "PN", []byte("SECOND^NAM"))

	var sequence bytes.Buffer
	_ = binary.Write(&sequence, binary.LittleEndian, uint16(0xFFFE))
	_ = binary.Write(&sequence, binary.LittleEndian, uint16(0xE000))
	_ = binary.Write(&sequence, binary.LittleEndian, uint32(0xFFFFFFFF))
	sequence.Write(item.Bytes())
	_ = binary.Write(&sequence, binary.LittleEndian, uint16(0xFFFE))
	_ = binary.Write(&sequence, binary.LittleEndian, uint16(0xE00D))
	_ = binary.Write(&sequence, binary.LittleEndian, uint32(0))

	var seqElement bytes.Buffer
	_ = binary.Write(&seqElement, binary.LittleEndian, tag.ReferencedImageSequence.Group())
	_ = binary.Write(&seqElement, binary.LittleEndian, tag.ReferencedImageSequence.Element())
	seqElement.WriteString("SQ")
	seqElement.Write([]byte{0x00, 0x00})
	_ = binary.Write(&seqElement, binary.LittleEndian, uint32(0xFFFFFFFF))
	seqElement.Write(sequence.Bytes())
	_ = binary.Write(&seqElement, binary.LittleEndian, uint16(0xFFFE))
	_ = binary.Write(&seqElement, binary.LittleEndian, uint16(0xE0DD))
	_ = binary.Write(&seqElement, binary.LittleEndian, uint32(0))

	file := newExplicitFile(seqElement.Bytes())
	result, err := Parse(bytes.NewReader(file))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	seq, err := result.Dataset.GetSequence(tag.ReferencedImageSequence)
	if err != nil {
		t.Fatalf("GetSequence() error = %v", err)
	}
	if seq.Count() != 1 {
		t.Fatalf("sequence items = %d, want 1", seq.Count())
	}
	value, ok := seq.GetItem(0).GetString(tag.PatientName)
	if !ok || value != "SECOND^NAM" {
		t.Fatalf("item PatientName = %q (ok=%v), want the last occurrence", value, ok)
	}

	if _, err := Parse(bytes.NewReader(file), WithStrictDuplicates(true)); err == nil {
		t.Fatal("Parse(WithStrictDuplicates(true)) accepted a duplicate tag inside a sequence item")
	}
}

// TestParseValueMultiplicityValidation verifies the opt-in VM check.
func TestParseValueMultiplicityValidation(t *testing.T) {
	// (0028,0002) Samples per Pixel has VM 1; two values are invalid.
	file := newExplicitFile(explicitStringElement(t, tag.SamplesPerPixel, "US", []byte{1, 0, 3, 0}))

	if _, err := Parse(bytes.NewReader(file)); err != nil {
		t.Fatalf("Parse() without VM validation error = %v", err)
	}
	if _, err := Parse(bytes.NewReader(file), WithVMValidation(true)); err == nil {
		t.Fatal("Parse(WithVMValidation(true)) accepted a VM violation")
	}
}

// TestSkipLargeTagsSeeksInsteadOfReading verifies that SkipLargeTags advances by
// seeking, not by reading and discarding the payload.
func TestSkipLargeTagsSeeksInsteadOfReading(t *testing.T) {
	const payload = 2 * 1024 * 1024
	file := newExplicitFile(
		explicitStringElement(t, tag.Rows, "US", []byte{0x00, 0x01}),
		explicitLongElement(t, tag.PixelData, payload, make([]byte, payload)),
	)

	reader := &countingReadSeeker{data: file}
	if _, err := Parse(reader, WithReadOption(SkipLargeTags)); err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	// The parser buffers 64 KiB and skips the 2 MiB value, so it must never read
	// anything close to the payload.
	if reader.bytes >= payload/4 {
		t.Fatalf("SkipLargeTags read %d bytes of a %d-byte payload; it should have seeked past it", reader.bytes, payload)
	}
}

// TestReadAllAllocatesValueOnce verifies that an eager read of a seekable
// source allocates the value once instead of growing it by doubling.
func TestReadAllAllocatesValueOnce(t *testing.T) {
	const payload = 8 * 1024 * 1024
	file := newExplicitFile(explicitLongElement(t, tag.PixelData, payload, make([]byte, payload)))

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	result, err := Parse(bytes.NewReader(file), WithReadOption(ReadAll))
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	elem, ok := result.Dataset.Get(tag.PixelData)
	if !ok || len(elem.Buffer().Data()) != payload {
		t.Fatalf("PixelData length = %d, want %d", len(elem.Buffer().Data()), payload)
	}

	allocated := after.TotalAlloc - before.TotalAlloc
	// One exact allocation plus the element and bookkeeping. Doubling growth
	// used to reach roughly twice the payload.
	if allocated > uint64(payload)*3/2 {
		t.Fatalf("Parse(ReadAll) allocated %d bytes for a %d-byte value; the value was grown instead of allocated once", allocated, payload)
	}
}

func explicitStringElement(t *testing.T, tg *tag.Tag, vrCode string, value []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	writeExplicitStringElement(&buf, tg, vrCode, value)
	return buf.Bytes()
}

// seekEndRejectingReader refuses SeekEnd after moving to the end, which is the
// worst case the io.Seeker contract allows ("the resulting offset is
// unspecified" on error). The size probe must restore the position rather than
// leaving the parser at EOF.
type seekEndRejectingReader struct {
	*bytes.Reader
}

func (r seekEndRejectingReader) Seek(offset int64, whence int) (int64, error) {
	if whence == io.SeekEnd {
		_, _ = r.Reader.Seek(offset, io.SeekEnd)
		return 0, errors.New("seek to end is not supported")
	}
	return r.Reader.Seek(offset, whence)
}

// TestParseHandlesReaderWithoutSeekEnd verifies that a source which cannot
// report its length still parses correctly. A failed end probe leaves the
// position unspecified per the io.Seeker contract, so the parser must restore it
// and keep going instead of rejecting the stream or reading from a wrong offset.
func TestParseHandlesReaderWithoutSeekEnd(t *testing.T) {
	const payload = 2 * 1024 * 1024
	file := newExplicitFile(explicitLongElement(t, tag.PixelData, payload, make([]byte, payload)))

	reader := seekEndRejectingReader{bytes.NewReader(file)}
	result, err := Parse(reader)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	elem, ok := result.Dataset.Get(tag.PixelData)
	if !ok {
		t.Fatal("PixelData missing")
	}
	if elem.Length() != payload {
		t.Fatalf("PixelData length = %d, want %d", elem.Length(), payload)
	}
	if data := elem.Buffer().Data(); len(data) != payload {
		t.Fatalf("PixelData data length = %d, want %d", len(data), payload)
	}
}

// TestSkipLargeTagsOnDeflatedDataset verifies that skipping a large element works
// when the dataset is deflated. That transfer syntax replaces the reader with a
// decompressor and clears the seekable reader, so the skip must not touch the
// (now non-seekable) stream or a stale buffered reader; it must consume exactly
// the element and leave the next tag readable.
func TestSkipLargeTagsOnDeflatedDataset(t *testing.T) {
	const payload = 100 * 1024 // above the default 64 KiB large-object threshold

	var datasetBuf bytes.Buffer
	writeExplicitLongValueElement(&datasetBuf, tag.PixelData, "OW", make([]byte, payload))
	writeExplicitStringElement(&datasetBuf, tag.PatientName, "PN", []byte("After^Skip"))

	var compressed bytes.Buffer
	flateWriter, err := flate.NewWriter(&compressed, flate.DefaultCompression)
	if err != nil {
		t.Fatalf("flate.NewWriter() error = %v", err)
	}
	if _, err := flateWriter.Write(datasetBuf.Bytes()); err != nil {
		t.Fatalf("deflate write error = %v", err)
	}
	if err := flateWriter.Close(); err != nil {
		t.Fatalf("deflate close error = %v", err)
	}

	var file bytes.Buffer
	file.Write(make([]byte, 128))
	file.WriteString("DICM")
	writeExplicitStringElement(&file, tag.TransferSyntaxUID, "UI",
		[]byte(transfer.DeflatedExplicitVRLittleEndian.UID().String()+"\x00"))
	file.Write(compressed.Bytes())

	result, err := Parse(bytes.NewReader(file.Bytes()), WithReadOption(SkipLargeTags))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	elem, ok := result.Dataset.Get(tag.PixelData)
	if !ok {
		t.Fatal("PixelData missing")
	}
	if elem.Length() != 0 {
		t.Fatalf("skipped PixelData length = %d, want 0", elem.Length())
	}
	value, ok := result.Dataset.GetString(tag.PatientName)
	if !ok || value != "After^Skip" {
		t.Fatalf("PatientName = %q (present=%t), want %q", value, ok, "After^Skip")
	}
}
