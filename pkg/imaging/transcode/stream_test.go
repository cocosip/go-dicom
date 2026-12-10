// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package transcode

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/codec"
	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/parser"
	"github.com/cocosip/go-dicom/pkg/dicom/pixel"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/dicom/writer"
	"github.com/cocosip/go-dicom/pkg/imaging/pixeldata"
	"github.com/cocosip/go-dicom/pkg/io/buffer"
)

// streamReversingCodec stands in for a compressed-frame codec: it reverses every
// frame so the streaming path is exercised without a real compression format.
type streamReversingCodec struct {
	syntax *transfer.Syntax
}

func (c streamReversingCodec) Name() string                     { return "test-reversing" }
func (c streamReversingCodec) TransferSyntax() *transfer.Syntax { return c.syntax }
func (c streamReversingCodec) DefaultParameters() codec.Parameters {
	return codec.NoParameters{}
}

func (c streamReversingCodec) Encode(ctx context.Context, source codec.FrameSource, sink codec.FrameSink, _ codec.Parameters) error {
	return streamReverseFrames(ctx, source, sink)
}

func (c streamReversingCodec) Decode(ctx context.Context, source codec.FrameSource, sink codec.FrameSink, _ codec.Parameters) error {
	return streamReverseFrames(ctx, source, sink)
}

func streamReverseFrames(ctx context.Context, source codec.FrameSource, sink codec.FrameSink) error {
	for i := 0; i < source.FrameCount(); i++ {
		frame, err := source.Frame(ctx, i)
		if err != nil {
			return err
		}
		reversed := make([]byte, len(frame))
		for j := range frame {
			reversed[j] = frame[len(frame)-1-j]
		}
		if err := sink.AddFrame(ctx, reversed); err != nil {
			return err
		}
	}
	return nil
}

// streamDataset builds a MONOCHROME2 dataset with the given geometry.
func streamDataset(t *testing.T, syntax *transfer.Syntax, width, height, bits int, frameCount int) *dataset.Dataset {
	t.Helper()
	ds := dataset.NewWithTransferSyntax(syntax)
	for _, elem := range []element.Element{
		element.NewString(tag.SOPClassUID, vr.UI, []string{"1.2.840.10008.5.1.4.1.1.7"}),
		element.NewString(tag.SOPInstanceUID, vr.UI, []string{"1.2.3.4.5.6.7"}),
		element.NewUnsignedShort(tag.Rows, []uint16{uint16(height)}),
		element.NewUnsignedShort(tag.Columns, []uint16{uint16(width)}),
		element.NewUnsignedShort(tag.BitsAllocated, []uint16{uint16(bits)}),
		element.NewUnsignedShort(tag.BitsStored, []uint16{uint16(bits)}),
		element.NewUnsignedShort(tag.HighBit, []uint16{uint16(bits - 1)}),
		element.NewUnsignedShort(tag.SamplesPerPixel, []uint16{1}),
		element.NewUnsignedShort(tag.PixelRepresentation, []uint16{0}),
		element.NewString(tag.PhotometricInterpretation, vr.CS, []string{pixel.Monochrome2.Value}),
		element.NewIntegerStringFromInt(tag.NumberOfFrames, []int{frameCount}),
	} {
		if err := ds.Add(elem); err != nil {
			t.Fatalf("add %s: %v", elem.Tag(), err)
		}
	}
	return ds
}

func streamAddNativePixelData(t *testing.T, ds *dataset.Dataset, bits int, frames [][]byte) {
	t.Helper()
	var data []byte
	for _, frame := range frames {
		data = append(data, frame...)
	}
	var elem element.Element
	if bits > 8 {
		elem = element.NewOtherWord(tag.PixelData, data)
	} else {
		elem = element.NewOtherByte(tag.PixelData, data)
	}
	if err := ds.Add(elem); err != nil {
		t.Fatalf("add pixel data: %v", err)
	}
}

// streamAddEncapsulatedPixelData stores one fragment per frame and the matching
// Basic Offset Table.
func streamAddEncapsulatedPixelData(t *testing.T, ds *dataset.Dataset, frames [][]byte) {
	t.Helper()
	sequence := element.NewOtherByteFragment(tag.PixelData)
	offsets := make([]uint32, 0, len(frames))
	var running uint32
	for _, frame := range frames {
		sequence.AddFragment(buffer.NewMemory(frame))
		offsets = append(offsets, running)
		padded := uint64(len(frame))
		if padded%2 != 0 {
			padded++
		}
		running += uint32(8 + padded) //nolint:gosec // test fixtures are small
	}
	sequence.SetOffsetTable(offsets)
	if err := ds.Add(sequence); err != nil {
		t.Fatalf("add encapsulated pixel data: %v", err)
	}
}

func streamWriteFile(t *testing.T, ds *dataset.Dataset, syntax *transfer.Syntax, name string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := writer.WriteFile(path, ds, writer.WithTransferSyntax(syntax)); err != nil {
		t.Fatalf("WriteFile(%s) error = %v", name, err)
	}
	return path
}

func streamInputFrames(count int) [][]byte {
	const size = 8 // 4x2, 8-bit
	frames := make([][]byte, count)
	for i := range frames {
		frames[i] = make([]byte, size)
		for j := range frames[i] {
			frames[i][j] = byte(i*size + j + 1)
		}
	}
	return frames
}

func streamReadFrame(t *testing.T, path string, index int) []byte {
	t.Helper()
	res, err := parser.ParseFile(path)
	if err != nil {
		t.Fatalf("ParseFile(%s) error = %v", path, err)
	}
	pd, err := pixeldata.FrameFromDataset(res.Dataset, index)
	if err != nil {
		t.Fatalf("FrameFromDataset(%d) error = %v", index, err)
	}
	frame, err := pd.Frame(context.Background(), 0)
	if err != nil {
		t.Fatalf("Frame() error = %v", err)
	}
	return frame
}

func streamReversed(in []byte) []byte {
	out := make([]byte, len(in))
	for i := range in {
		out[i] = in[len(in)-1-i]
	}
	return out
}

// TestTranscodeFileEncodesFrameByFrame verifies that an uncompressed source is
// encoded to an encapsulated file one frame at a time, with a Basic Offset Table
// describing the emitted fragments.
func TestTranscodeFileEncodesFrameByFrame(t *testing.T) {
	frames := streamInputFrames(3) // 4x2, 8-bit
	ds := streamDataset(t, transfer.ExplicitVRLittleEndian, 4, 2, 8, len(frames))
	streamAddNativePixelData(t, ds, 8, frames)
	srcPath := streamWriteFile(t, ds, transfer.ExplicitVRLittleEndian, "source.dcm")

	registry := codec.NewRegistry()
	if err := registry.Register(streamReversingCodec{syntax: transfer.RLELossless}); err != nil {
		t.Fatalf("Register() error = %v", err)
	}
	manager, err := NewManager(registry)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	transcoder, err := manager.NewTranscoder(transfer.ExplicitVRLittleEndian, transfer.RLELossless)
	if err != nil {
		t.Fatalf("NewTranscoder() error = %v", err)
	}

	dstPath := filepath.Join(t.TempDir(), "encoded.dcm")
	if err := transcoder.TranscodeFile(context.Background(), srcPath, dstPath); err != nil {
		t.Fatalf("TranscodeFile() error = %v", err)
	}

	res, err := parser.ParseFile(dstPath)
	if err != nil {
		t.Fatalf("ParseFile(output) error = %v", err)
	}
	if got := res.TransferSyntax.UID().UID(); got != transfer.RLELossless.UID().UID() {
		t.Fatalf("output transfer syntax = %s, want %s", got, transfer.RLELossless.UID().UID())
	}
	elem, ok := res.Dataset.Get(tag.PixelData)
	if !ok {
		t.Fatal("output has no Pixel Data")
	}
	fragments, ok := elem.(*element.OtherByteFragment)
	if !ok {
		t.Fatalf("output Pixel Data = %T, want encapsulated OB fragments", elem)
	}
	if got := fragments.FragmentCount(); got != len(frames) {
		t.Fatalf("fragment count = %d, want %d", got, len(frames))
	}
	wantOffsets := []uint32{0, 16, 32} // 8-byte frames pad to 16-byte fragment items
	if got := fragments.OffsetTable(); !equalUint32s(got, wantOffsets) {
		t.Fatalf("basic offset table = %v, want %v", got, wantOffsets)
	}

	for i, want := range frames {
		if got := streamReadFrame(t, dstPath, i); !bytes.Equal(streamReversed(got), want) {
			t.Fatalf("frame %d round trip = % x, want % x", i, streamReversed(got), want)
		}
	}
}

// TestTranscodeFileDecodesFrameByFrame verifies that an encapsulated source is
// decoded one frame at a time into a native destination.
func TestTranscodeFileDecodesFrameByFrame(t *testing.T) {
	frames := streamInputFrames(3)
	compressed := make([][]byte, len(frames))
	for i, frame := range frames {
		compressed[i] = streamReversed(frame)
	}
	ds := streamDataset(t, transfer.RLELossless, 4, 2, 8, len(frames))
	streamAddEncapsulatedPixelData(t, ds, compressed)
	srcPath := streamWriteFile(t, ds, transfer.RLELossless, "source.dcm")

	registry := codec.NewRegistry()
	if err := registry.Register(streamReversingCodec{syntax: transfer.RLELossless}); err != nil {
		t.Fatalf("Register() error = %v", err)
	}
	manager, err := NewManager(registry)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	transcoder, err := manager.NewTranscoder(transfer.RLELossless, transfer.ExplicitVRLittleEndian)
	if err != nil {
		t.Fatalf("NewTranscoder() error = %v", err)
	}

	dstPath := filepath.Join(t.TempDir(), "decoded.dcm")
	if err := transcoder.TranscodeFile(context.Background(), srcPath, dstPath); err != nil {
		t.Fatalf("TranscodeFile() error = %v", err)
	}
	for i, want := range frames {
		if got := streamReadFrame(t, dstPath, i); !bytes.Equal(got, want) {
			t.Fatalf("frame %d = % x, want % x", i, got, want)
		}
	}
}

// TestTranscodeFileConvertsNativeByteOrder verifies the native-to-native path
// converts each frame to the destination byte order.
func TestTranscodeFileConvertsNativeByteOrder(t *testing.T) {
	frames := [][]byte{{0x01, 0x02, 0x03, 0x04}} // two 16-bit little-endian samples
	ds := streamDataset(t, transfer.ExplicitVRLittleEndian, 2, 1, 16, len(frames))
	streamAddNativePixelData(t, ds, 16, frames)
	srcPath := streamWriteFile(t, ds, transfer.ExplicitVRLittleEndian, "source.dcm")

	registry := codec.NewRegistry()
	manager, err := NewManager(registry)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	transcoder, err := manager.NewTranscoder(transfer.ExplicitVRLittleEndian, transfer.ExplicitVRBigEndian)
	if err != nil {
		t.Fatalf("NewTranscoder() error = %v", err)
	}

	dstPath := filepath.Join(t.TempDir(), "big-endian.dcm")
	if err := transcoder.TranscodeFile(context.Background(), srcPath, dstPath); err != nil {
		t.Fatalf("TranscodeFile() error = %v", err)
	}
	// The file stores big-endian samples and the reader normalises them back, so
	// the decoded frame must match the source.
	if got, want := streamReadFrame(t, dstPath, 0), frames[0]; !bytes.Equal(got, want) {
		t.Fatalf("decoded frame = % x, want % x", got, want)
	}
	res, err := parser.ParseFile(dstPath)
	if err != nil {
		t.Fatalf("ParseFile(output) error = %v", err)
	}
	elem, ok := res.Dataset.Get(tag.PixelData)
	if !ok {
		t.Fatal("output has no Pixel Data")
	}
	if got, want := elem.Buffer().Data(), []byte{0x02, 0x01, 0x04, 0x03}; !bytes.Equal(got, want) {
		t.Fatalf("stored pixel data = % x, want big-endian % x", got, want)
	}
}

// TestTranscodeFileRejectsMissingPixelData verifies a metadata-only file is a
// clear error instead of an empty transcode.
func TestTranscodeFileRejectsMissingPixelData(t *testing.T) {
	ds := dataset.NewWithTransferSyntax(transfer.ExplicitVRLittleEndian)
	for _, elem := range []element.Element{
		element.NewString(tag.SOPClassUID, vr.UI, []string{"1.2.840.10008.5.1.4.1.1.7"}),
		element.NewString(tag.SOPInstanceUID, vr.UI, []string{"1.2.3.4.5.6.7"}),
	} {
		if err := ds.Add(elem); err != nil {
			t.Fatalf("add %s: %v", elem.Tag(), err)
		}
	}
	srcPath := streamWriteFile(t, ds, transfer.ExplicitVRLittleEndian, "no-pixels.dcm")

	manager, err := NewManager(codec.NewRegistry())
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	transcoder, err := manager.NewTranscoder(transfer.ExplicitVRLittleEndian, transfer.ExplicitVRLittleEndian)
	if err != nil {
		t.Fatalf("NewTranscoder() error = %v", err)
	}
	err = transcoder.TranscodeFile(context.Background(), srcPath, filepath.Join(t.TempDir(), "out.dcm"))
	if err == nil {
		t.Fatal("TranscodeFile() error = nil, want a missing-pixel-data error")
	}
}

// TestTranscodeFileNormalizesBigEndianSource verifies a Big Endian source is
// written to a Little Endian destination with its samples normalised, not
// swapped twice.
func TestTranscodeFileNormalizesBigEndianSource(t *testing.T) {
	ds := streamDataset(t, transfer.ExplicitVRBigEndian, 2, 1, 16, 1)
	// Big-endian samples 0x0201 and 0x0403.
	pixelElement := element.NewOtherWord(tag.PixelData, []byte{0x02, 0x01, 0x04, 0x03})
	element.SetByteOrder(pixelElement, binary.BigEndian)
	if err := ds.Add(pixelElement); err != nil {
		t.Fatalf("add pixel data: %v", err)
	}
	srcPath := streamWriteFile(t, ds, transfer.ExplicitVRBigEndian, "source-be.dcm")

	manager, err := NewManager(codec.NewRegistry())
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	transcoder, err := manager.NewTranscoder(transfer.ExplicitVRBigEndian, transfer.ExplicitVRLittleEndian)
	if err != nil {
		t.Fatalf("NewTranscoder() error = %v", err)
	}
	dstPath := filepath.Join(t.TempDir(), "little-endian.dcm")
	if err := transcoder.TranscodeFile(context.Background(), srcPath, dstPath); err != nil {
		t.Fatalf("TranscodeFile() error = %v", err)
	}

	want := []byte{0x01, 0x02, 0x03, 0x04}
	if got := streamReadFrame(t, dstPath, 0); !bytes.Equal(got, want) {
		t.Fatalf("decoded frame = % x, want % x", got, want)
	}
	res, err := parser.ParseFile(dstPath)
	if err != nil {
		t.Fatalf("ParseFile(output) error = %v", err)
	}
	stored, ok := res.Dataset.Get(tag.PixelData)
	if !ok {
		t.Fatal("output has no Pixel Data")
	}
	if got := stored.Buffer().Data(); !bytes.Equal(got, want) {
		t.Fatalf("stored pixel data = % x, want little-endian % x", got, want)
	}
}

// TestSetFrameOffsetTablesSmallLayoutUsesBasicTable verifies a layout that fits
// 32-bit offsets keeps the Basic Offset Table.
func TestSetFrameOffsetTablesSmallLayoutUsesBasicTable(t *testing.T) {
	ds := dataset.NewWithTransferSyntax(transfer.ExplicitVRLittleEndian)
	sequence := element.NewOtherByteFragment(tag.PixelData)
	sequence.AddFragment(buffer.NewMemory(make([]byte, 8)))
	sequence.AddFragment(buffer.NewMemory(make([]byte, 8)))

	if err := setFrameOffsetTables(ds, sequence.FragmentSequence, []uint64{0, 16}, []uint64{8, 8}, binary.LittleEndian); err != nil {
		t.Fatalf("setFrameOffsetTables() error = %v", err)
	}
	if got := sequence.OffsetTable(); !equalUint32s(got, []uint32{0, 16}) {
		t.Fatalf("basic offset table = %v, want [0 16]", got)
	}
	if ds.Contains(tag.ExtendedOffsetTable) || ds.Contains(tag.ExtendedOffsetTableLengths) {
		t.Fatal("small layout wrote an extended offset table")
	}
}

// TestSetFrameOffsetTablesPastFourGiBUsesExtendedTable verifies a layout whose
// offsets pass 4 GiB is described by the Extended Offset Table and its lengths,
// with an empty Basic Offset Table (PS3.5 A.4).
func TestSetFrameOffsetTablesPastFourGiBUsesExtendedTable(t *testing.T) {
	if testing.Short() {
		t.Skip("5 GiB sparse file")
	}
	// Two 2.5 GiB frames: each length fits 32 bits, but the layout ends past
	// 4 GiB, which a 32-bit Basic Offset Table cannot address.
	const frameSize = 2_684_354_560
	path := filepath.Join(t.TempDir(), "frames.bin")
	file, err := os.Create(path)
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	// Only the buffer ranges are inspected, so the payload stays sparse.
	if err := file.Truncate(2*frameSize + 16); err != nil {
		_ = file.Close()
		t.Skipf("cannot create a sparse 5 GiB file: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	first, err := buffer.NewFileAt(path, 0, frameSize)
	if err != nil {
		t.Fatalf("NewFileAt(first) error = %v", err)
	}
	second, err := buffer.NewFileAt(path, frameSize, frameSize)
	if err != nil {
		t.Fatalf("NewFileAt(second) error = %v", err)
	}
	ds := dataset.NewWithTransferSyntax(transfer.ExplicitVRLittleEndian)
	sequence := element.NewOtherByteFragment(tag.PixelData)
	sequence.AddFragment(first)
	sequence.AddFragment(second)

	offsets := []uint64{0, frameSize + 8}
	lengths := []uint64{frameSize, frameSize}
	if err := setFrameOffsetTables(ds, sequence.FragmentSequence, offsets, lengths, binary.LittleEndian); err != nil {
		t.Fatalf("setFrameOffsetTables() error = %v", err)
	}
	if got := sequence.OffsetTable(); len(got) != 0 {
		t.Fatalf("basic offset table = %v, want empty", got)
	}
	if got := streamReadUint64s(t, ds, tag.ExtendedOffsetTable); !equalUint64s(got, offsets) {
		t.Fatalf("extended offset table = %v, want %v", got, offsets)
	}
	if got := streamReadUint64s(t, ds, tag.ExtendedOffsetTableLengths); !equalUint64s(got, lengths) {
		t.Fatalf("extended offset table lengths = %v, want %v", got, lengths)
	}
}

func streamReadUint64s(t *testing.T, ds *dataset.Dataset, elemTag *tag.Tag) []uint64 {
	t.Helper()
	elem, ok := ds.Get(elemTag)
	if !ok {
		t.Fatalf("dataset has no %s", elemTag)
	}
	other, ok := elem.(*element.OtherVeryLong)
	if !ok {
		t.Fatalf("%s = %T, want OV", elemTag, elem)
	}
	data := other.GetData()
	values := make([]uint64, len(data)/8)
	for i := range values {
		values[i] = binary.LittleEndian.Uint64(data[i*8:])
	}
	return values
}

func equalUint32s(a, b []uint32) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func equalUint64s(a, b []uint64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestTranscodeFileInflatesDeflatedSource verifies a deflated source is
// inflated into a scratch file and then transcoded frame by frame.
func TestTranscodeFileInflatesDeflatedSource(t *testing.T) {
	frames := streamInputFrames(2)
	ds := streamDataset(t, transfer.DeflatedExplicitVRLittleEndian, 4, 2, 8, len(frames))
	streamAddNativePixelData(t, ds, 8, frames)
	srcPath := streamWriteFile(t, ds, transfer.DeflatedExplicitVRLittleEndian, "source-deflated.dcm")

	manager, err := NewManager(codec.NewRegistry())
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	scratch := t.TempDir()
	transcoder, err := manager.NewTranscoder(
		transfer.DeflatedExplicitVRLittleEndian,
		transfer.ExplicitVRLittleEndian,
		WithScratchDir(scratch),
	)
	if err != nil {
		t.Fatalf("NewTranscoder() error = %v", err)
	}
	dstPath := filepath.Join(t.TempDir(), "inflated.dcm")
	if err := transcoder.TranscodeFile(context.Background(), srcPath, dstPath); err != nil {
		t.Fatalf("TranscodeFile() error = %v", err)
	}
	for i, want := range frames {
		if got := streamReadFrame(t, dstPath, i); !bytes.Equal(got, want) {
			t.Fatalf("frame %d = % x, want % x", i, got, want)
		}
	}
	if entries, err := os.ReadDir(scratch); err != nil {
		t.Fatalf("ReadDir(scratch) error = %v", err)
	} else if len(entries) != 0 {
		t.Fatalf("scratch directory kept %d file(s)", len(entries))
	}
}

// TestTranscodeFileScratchDirRequired verifies a missing scratch directory is a
// clear error instead of a silent fall back to the system temporary directory.
func TestTranscodeFileScratchDirRequired(t *testing.T) {
	frames := streamInputFrames(1)
	ds := streamDataset(t, transfer.ExplicitVRLittleEndian, 4, 2, 8, len(frames))
	streamAddNativePixelData(t, ds, 8, frames)
	srcPath := streamWriteFile(t, ds, transfer.ExplicitVRLittleEndian, "source.dcm")

	manager, err := NewManager(codec.NewRegistry())
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	transcoder, err := manager.NewTranscoder(
		transfer.ExplicitVRLittleEndian,
		transfer.ExplicitVRLittleEndian,
		WithScratchDir(filepath.Join(t.TempDir(), "missing")),
	)
	if err != nil {
		t.Fatalf("NewTranscoder() error = %v", err)
	}
	err = transcoder.TranscodeFile(context.Background(), srcPath, filepath.Join(t.TempDir(), "out.dcm"))
	if err == nil {
		t.Fatal("TranscodeFile() error = nil, want a scratch-directory error")
	}
}

// TestTranscodeFileStreamsFloatPixelData verifies Float Pixel Data is copied
// frame by frame into the destination byte order, keeping its OF VR.
func TestTranscodeFileStreamsFloatPixelData(t *testing.T) {
	frames := [][]byte{
		{0x00, 0x00, 0x80, 0x3F}, // 1.0 as little-endian float32
		{0x00, 0x00, 0x00, 0x40}, // 2.0
	}
	ds := streamDataset(t, transfer.ExplicitVRLittleEndian, 1, 1, 32, len(frames))
	var data []byte
	for _, frame := range frames {
		data = append(data, frame...)
	}
	if err := ds.Add(element.NewOtherFloat(tag.FloatPixelData, data)); err != nil {
		t.Fatalf("add float pixel data: %v", err)
	}
	srcPath := streamWriteFile(t, ds, transfer.ExplicitVRLittleEndian, "source-float.dcm")

	manager, err := NewManager(codec.NewRegistry())
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	transcoder, err := manager.NewTranscoder(transfer.ExplicitVRLittleEndian, transfer.ExplicitVRBigEndian)
	if err != nil {
		t.Fatalf("NewTranscoder() error = %v", err)
	}
	dstPath := filepath.Join(t.TempDir(), "float-be.dcm")
	if err := transcoder.TranscodeFile(context.Background(), srcPath, dstPath); err != nil {
		t.Fatalf("TranscodeFile() error = %v", err)
	}

	res, err := parser.ParseFile(dstPath)
	if err != nil {
		t.Fatalf("ParseFile(output) error = %v", err)
	}
	stored, ok := res.Dataset.Get(tag.FloatPixelData)
	if !ok {
		t.Fatal("output has no Float Pixel Data")
	}
	if _, isFloat := stored.(*element.OtherFloat); !isFloat {
		t.Fatalf("output Float Pixel Data = %T, want OF", stored)
	}
	want := []byte{
		0x3F, 0x80, 0x00, 0x00, // 1.0 as big-endian float32
		0x40, 0x00, 0x00, 0x00, // 2.0
	}
	if got := stored.Buffer().Data(); !bytes.Equal(got, want) {
		t.Fatalf("stored Float Pixel Data = % x, want % x", got, want)
	}
}

// TestTranscodeFileRejectsEncapsulatedFloatOutput verifies float pixel data is
// not silently compressed by a codec that cannot carry it.
func TestTranscodeFileRejectsEncapsulatedFloatOutput(t *testing.T) {
	ds := streamDataset(t, transfer.ExplicitVRLittleEndian, 1, 1, 32, 1)
	if err := ds.Add(element.NewOtherFloat(tag.FloatPixelData, []byte{0, 0, 0x80, 0x3F})); err != nil {
		t.Fatalf("add float pixel data: %v", err)
	}
	srcPath := streamWriteFile(t, ds, transfer.ExplicitVRLittleEndian, "source-float.dcm")

	registry := codec.NewRegistry()
	if err := registry.Register(streamReversingCodec{syntax: transfer.RLELossless}); err != nil {
		t.Fatalf("Register() error = %v", err)
	}
	manager, err := NewManager(registry)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	transcoder, err := manager.NewTranscoder(transfer.ExplicitVRLittleEndian, transfer.RLELossless)
	if err != nil {
		t.Fatalf("NewTranscoder() error = %v", err)
	}
	err = transcoder.TranscodeFile(context.Background(), srcPath, filepath.Join(t.TempDir(), "out.dcm"))
	if err == nil {
		t.Fatal("TranscodeFile() error = nil, want a float-codec error")
	}
}

// TestTranscodeFileRejectsDoubleFloatPixelData verifies 64-bit samples are
// refused with a pointer to the dataset-level path, which models them.
func TestTranscodeFileRejectsDoubleFloatPixelData(t *testing.T) {
	ds := streamDataset(t, transfer.ExplicitVRLittleEndian, 1, 1, 64, 1)
	// 1.0 as a little-endian float64.
	if err := ds.Add(element.NewOtherDouble(tag.DoubleFloatPixelData,
		[]byte{0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0xF0, 0x3F})); err != nil {
		t.Fatalf("add double float pixel data: %v", err)
	}
	srcPath := streamWriteFile(t, ds, transfer.ExplicitVRLittleEndian, "source-double.dcm")

	manager, err := NewManager(codec.NewRegistry())
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	transcoder, err := manager.NewTranscoder(transfer.ExplicitVRLittleEndian, transfer.ExplicitVRLittleEndian)
	if err != nil {
		t.Fatalf("NewTranscoder() error = %v", err)
	}
	err = transcoder.TranscodeFile(context.Background(), srcPath, filepath.Join(t.TempDir(), "out.dcm"))
	if err == nil {
		t.Fatal("TranscodeFile() error = nil, want a 64-bit sample error")
	}
	if !strings.Contains(err.Error(), "64-bit") {
		t.Fatalf("TranscodeFile() error = %v, want a 64-bit sample error", err)
	}
}

// TestDeflateStreamOffsetRejectsMalformedSources verifies the file meta walk
// reports a non-Part-10 source and an undefined-length meta value instead of
// inflating from the wrong offset.
func TestDeflateStreamOffsetRejectsMalformedSources(t *testing.T) {
	cases := []struct {
		name    string
		content []byte
		want    string
	}{
		{
			name:    "no dicm marker",
			content: make([]byte, 132),
			want:    "DICM",
		},
		{
			name: "undefined meta length",
			content: append(append(make([]byte, 128), "DICM"...),
				// (0002,0001) OB with an undefined length.
				0x02, 0x00, 0x01, 0x00, 'O', 'B', 0x00, 0x00, 0xFF, 0xFF, 0xFF, 0xFF),
			want: "undefined length",
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "source.dcm")
			if err := os.WriteFile(path, tt.content, 0o600); err != nil {
				t.Fatalf("WriteFile() error = %v", err)
			}
			file, err := os.Open(path)
			if err != nil {
				t.Fatalf("Open() error = %v", err)
			}
			defer func() { _ = file.Close() }()
			if _, err := deflateStreamOffset(file); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("deflateStreamOffset() error = %v, want %q", err, tt.want)
			}
		})
	}
}
