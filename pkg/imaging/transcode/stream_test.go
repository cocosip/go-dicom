// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package transcode

import (
	"bytes"
	"context"
	"encoding/binary"
	"math"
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

const (
	testSOPClassUID    = "1.2.840.10008.5.1.4.1.1.7"
	testSOPInstanceUID = "1.2.3.4.5.6.7"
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
		element.NewString(tag.SOPClassUID, vr.UI, []string{testSOPClassUID}),
		element.NewString(tag.SOPInstanceUID, vr.UI, []string{testSOPInstanceUID}),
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
		element.NewString(tag.SOPClassUID, vr.UI, []string{testSOPClassUID}),
		element.NewString(tag.SOPInstanceUID, vr.UI, []string{testSOPInstanceUID}),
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

// TestSetFrameOffsetTablesPastFourGiBUsesExtendedTable verifies an offset that
// no 32-bit Basic Offset Table entry can hold is described by the Extended Offset
// Table and its lengths, with an empty Basic Offset Table (PS3.5 A.4).
func TestSetFrameOffsetTablesPastFourGiBUsesExtendedTable(t *testing.T) {
	// Three 2.5 GiB frames: the third fragment item starts past 4 GiB.
	const frameSize = 2_684_354_560
	offsets := []uint64{0, frameSize + 8, 2 * (frameSize + 8)}
	lengths := []uint64{frameSize, frameSize, frameSize}
	ds := dataset.NewWithTransferSyntax(transfer.ExplicitVRLittleEndian)
	sequence := element.NewOtherByteFragment(tag.PixelData)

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

// TestSetFrameOffsetTablesKeepsBasicTableWhenOnlyTheEndPassesFourGiB verifies the
// table follows the offsets, not the total length of the fragment stream: the last
// frame may end past 4 GiB while its item tag is still addressable.
func TestSetFrameOffsetTablesKeepsBasicTableWhenOnlyTheEndPassesFourGiB(t *testing.T) {
	ds := dataset.NewWithTransferSyntax(transfer.ExplicitVRLittleEndian)
	sequence := element.NewOtherByteFragment(tag.PixelData)
	last := uint64(math.MaxUint32 - 8)
	// The last frame's 16 bytes end past 4 GiB, but both item tags fit.
	offsets := []uint64{0, last}
	lengths := []uint64{8, 16}

	if err := setFrameOffsetTables(ds, sequence.FragmentSequence, offsets, lengths, binary.LittleEndian); err != nil {
		t.Fatalf("setFrameOffsetTables() error = %v", err)
	}
	if got, want := sequence.OffsetTable(), []uint32{0, uint32(last)}; !equalUint32s(got, want) {
		t.Fatalf("basic offset table = %v, want %v", got, want)
	}
	if ds.Contains(tag.ExtendedOffsetTable) || ds.Contains(tag.ExtendedOffsetTableLengths) {
		t.Fatal("layout whose offsets all fit wrote an extended offset table")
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

// streamOneBitDataset builds a Bits Allocated=1 dataset whose Pixel Data is one
// continuous bit stream shared by every frame (PS3.5 8.1.1 / A.2).
func streamOneBitDataset(t *testing.T, syntax *transfer.Syntax, width, height, frameCount int, packed []byte) *dataset.Dataset {
	t.Helper()
	ds := dataset.NewWithTransferSyntax(syntax)
	for _, elem := range []element.Element{
		element.NewString(tag.SOPClassUID, vr.UI, []string{testSOPClassUID}),
		element.NewString(tag.SOPInstanceUID, vr.UI, []string{testSOPInstanceUID}),
		element.NewUnsignedShort(tag.Rows, []uint16{uint16(height)}),
		element.NewUnsignedShort(tag.Columns, []uint16{uint16(width)}),
		element.NewUnsignedShort(tag.BitsAllocated, []uint16{1}),
		element.NewUnsignedShort(tag.BitsStored, []uint16{1}),
		element.NewUnsignedShort(tag.HighBit, []uint16{0}),
		element.NewUnsignedShort(tag.SamplesPerPixel, []uint16{1}),
		element.NewUnsignedShort(tag.PixelRepresentation, []uint16{0}),
		element.NewString(tag.PhotometricInterpretation, vr.CS, []string{pixel.Monochrome2.Value}),
		element.NewIntegerStringFromInt(tag.NumberOfFrames, []int{frameCount}),
		element.NewOtherByte(tag.PixelData, packed),
	} {
		if err := ds.Add(elem); err != nil {
			t.Fatalf("add %s: %v", elem.Tag(), err)
		}
	}
	return ds
}

// TestTranscodeFileStreamsPackedOneBitFrames verifies a 1-bit multi-frame source
// keeps one continuous bit stream: frames whose samples do not fill a whole byte
// must not be padded between frames, which would shift every later sample.
func TestTranscodeFileStreamsPackedOneBitFrames(t *testing.T) {
	// Two 9-sample (3x3) frames share three bytes: frame 0 = 1,0,1,0,1,0,1,0,1 and
	// frame 1 = 0,1,0,1,0,1,0,1,0.
	source := []byte{0x55, 0x55, 0x01}
	ds := streamOneBitDataset(t, transfer.ExplicitVRLittleEndian, 3, 3, 2, source)
	srcPath := streamWriteFile(t, ds, transfer.ExplicitVRLittleEndian, "one-bit.dcm")

	wants := [][]byte{
		{1, 0, 1, 0, 1, 0, 1, 0, 1},
		{0, 1, 0, 1, 0, 1, 0, 1, 0},
	}

	// 1-bit samples are byte-order independent, so both native destinations must
	// carry the same continuous stream.
	for _, output := range []*transfer.Syntax{transfer.ExplicitVRLittleEndian, transfer.ExplicitVRBigEndian} {
		t.Run(output.UID().UID(), func(t *testing.T) {
			manager, err := NewManager(codec.NewRegistry())
			if err != nil {
				t.Fatalf("NewManager() error = %v", err)
			}
			transcoder, err := manager.NewTranscoder(transfer.ExplicitVRLittleEndian, output)
			if err != nil {
				t.Fatalf("NewTranscoder() error = %v", err)
			}
			dstPath := filepath.Join(t.TempDir(), "one-bit-out.dcm")
			if err := transcoder.TranscodeFile(context.Background(), srcPath, dstPath); err != nil {
				t.Fatalf("TranscodeFile() error = %v", err)
			}

			res, err := parser.ParseFile(dstPath)
			if err != nil {
				t.Fatalf("ParseFile(output) error = %v", err)
			}
			elem, ok := res.Dataset.Get(tag.PixelData)
			if !ok {
				t.Fatal("output has no Pixel Data")
			}
			stored := elem.Buffer().Data()
			// The continuous stream may carry the one even-length padding byte.
			if len(stored) < len(source) || len(stored) > len(source)+1 {
				t.Fatalf("output Pixel Data = % x, want the %d-byte continuous stream % x", stored, len(source), source)
			}
			if !bytes.Equal(stored[:len(source)], source) {
				t.Fatalf("output Pixel Data = % x, want the continuous stream % x", stored, source)
			}
			if len(stored) == len(source)+1 && stored[len(source)] != 0 {
				t.Fatalf("output Pixel Data pad byte = %#x, want 0", stored[len(source)])
			}

			for frame, want := range wants {
				frameData, err := pixeldata.FrameFromDataset(res.Dataset, frame)
				if err != nil {
					t.Fatalf("FrameFromDataset(%d) error = %v", frame, err)
				}
				got := frameData.AllFrames()
				for sample := range want {
					if got[sample/8]>>uint(sample%8)&1 != want[sample] {
						t.Fatalf("frame %d sample %d = %d, want %d", frame, sample, got[sample/8]>>uint(sample%8)&1, want[sample])
					}
				}
			}
		})
	}
}

// TestTranscodeFileStreamsSingleOneBitFrame verifies a one-sample 1-bit frame:
// the stream holds a single meaningful bit and the writer pads the odd value.
func TestTranscodeFileStreamsSingleOneBitFrame(t *testing.T) {
	ds := streamOneBitDataset(t, transfer.ExplicitVRLittleEndian, 1, 1, 1, []byte{0x01})
	srcPath := streamWriteFile(t, ds, transfer.ExplicitVRLittleEndian, "one-bit-single.dcm")

	manager, err := NewManager(codec.NewRegistry())
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	transcoder, err := manager.NewTranscoder(transfer.ExplicitVRLittleEndian, transfer.ExplicitVRLittleEndian)
	if err != nil {
		t.Fatalf("NewTranscoder() error = %v", err)
	}
	dstPath := filepath.Join(t.TempDir(), "one-bit-single-out.dcm")
	if err := transcoder.TranscodeFile(context.Background(), srcPath, dstPath); err != nil {
		t.Fatalf("TranscodeFile() error = %v", err)
	}

	res, err := parser.ParseFile(dstPath)
	if err != nil {
		t.Fatalf("ParseFile(output) error = %v", err)
	}
	elem, ok := res.Dataset.Get(tag.PixelData)
	if !ok {
		t.Fatal("output has no Pixel Data")
	}
	stored := elem.Buffer().Data()
	if len(stored) != 2 || stored[0] != 0x01 || stored[1] != 0 {
		t.Fatalf("output Pixel Data = % x, want 01 00 (one bit plus even-length padding)", stored)
	}
	frameData, err := pixeldata.FrameFromDataset(res.Dataset, 0)
	if err != nil {
		t.Fatalf("FrameFromDataset(0) error = %v", err)
	}
	if got := frameData.AllFrames(); len(got) != 1 || got[0]&1 != 1 {
		t.Fatalf("frame 0 = % x, want the single set sample", got)
	}
}

// TestNativeStreamSize checks the native Pixel Data size the streaming path
// compares against the 32-bit element limit. 1-bit frames share one continuous
// bit stream, so they must not be rounded up to a whole byte per frame.
func TestNativeStreamSize(t *testing.T) {
	for _, tt := range []struct {
		name   string
		frames int
		info   codec.FrameInfo
		want   int64
	}{
		{
			name:   "eight bit frames add up per frame",
			frames: 3,
			info:   codec.FrameInfo{Width: 4, Height: 2, SamplesPerPixel: 1, BitDepth: pixel.BitDepth{BitsAllocated: 8}},
			want:   24,
		},
		{
			name:   "sixteen bit frames add up per frame",
			frames: 2,
			info:   codec.FrameInfo{Width: 2, Height: 1, SamplesPerPixel: 1, BitDepth: pixel.BitDepth{BitsAllocated: 16}},
			want:   8,
		},
		{
			name:   "one bit frames share one stream",
			frames: 2,
			info:   codec.FrameInfo{Width: 3, Height: 3, SamplesPerPixel: 1, BitDepth: pixel.BitDepth{BitsAllocated: 1}},
			want:   3, // 18 samples: 3 bytes, not the 2 bytes per frame rounded up twice
		},
		{
			name:   "one bit stream pads only its last byte",
			frames: 3,
			info:   codec.FrameInfo{Width: 3, Height: 3, SamplesPerPixel: 1, BitDepth: pixel.BitDepth{BitsAllocated: 1}},
			want:   4, // 27 samples: 4 bytes
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := nativeStreamSize(tt.frames, tt.info); got != tt.want {
				t.Fatalf("nativeStreamSize() = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestByteOrderHelpersDoNotAllocate(t *testing.T) {
	if got := testing.AllocsPerRun(100, func() {
		_ = sameByteOrder(binary.BigEndian, binary.LittleEndian)
	}); got != 0 {
		t.Fatalf("sameByteOrder allocates %v times per call, want 0", got)
	}
	if got := testing.AllocsPerRun(100, func() {
		_ = isLittleEndian(binary.BigEndian)
	}); got != 0 {
		t.Fatalf("isLittleEndian allocates %v times per call, want 0", got)
	}
}

// TestMetaUsableRejectsNonConformantMeta verifies the source meta group is only
// reused when the writer can accept it, so a malformed one falls back to a
// generated meta group instead of failing the write.
func TestMetaUsableRejectsNonConformantMeta(t *testing.T) {
	metaDataset := func(elems ...element.Element) *dataset.Dataset {
		ds := dataset.New()
		ds.SetAutoValidate(false)
		for _, elem := range elems {
			if err := ds.Add(elem); err != nil {
				t.Fatalf("add %s: %v", elem.Tag(), err)
			}
		}
		return ds
	}
	version := element.NewOtherByte(tag.FileMetaInformationVersion, []byte{0x00, 0x01})
	classUID := element.NewString(tag.ImplementationClassUID, vr.UI, []string{"1.2.3.4"})

	for _, tt := range []struct {
		name string
		meta *dataset.Dataset
		want bool
	}{
		{name: "nil", meta: nil, want: false},
		{name: "empty", meta: metaDataset(), want: false},
		{name: "missing version", meta: metaDataset(classUID), want: false},
		{name: "empty version", meta: metaDataset(element.NewOtherByte(tag.FileMetaInformationVersion, nil), classUID), want: false},
		{name: "missing implementation class", meta: metaDataset(version), want: false},
		{name: "VR UN in group 0002", meta: metaDataset(version, classUID, element.NewUnknown(tag.New(0x0002, 0x1100), []byte{1})), want: false},
		{name: "conformant", meta: metaDataset(version, classUID), want: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := metaUsable(tt.meta); (got != nil) != tt.want {
				t.Fatalf("metaUsable() = %v, want nil=%v", got, !tt.want)
			}
		})
	}
}

// TestTranscodeFileRecompressesEncapsulatedFrames verifies the compressed-to-
// compressed path decodes and re-encodes frame by frame, writing offsets that
// point at the emitted fragment items.
func TestTranscodeFileRecompressesEncapsulatedFrames(t *testing.T) {
	frames := streamInputFrames(3)
	compressed := make([][]byte, len(frames))
	for i, frame := range frames {
		compressed[i] = streamReversed(frame)
	}
	ds := streamDataset(t, transfer.RLELossless, 4, 2, 8, len(frames))
	streamAddEncapsulatedPixelData(t, ds, compressed)
	srcPath := streamWriteFile(t, ds, transfer.RLELossless, "compressed.dcm")

	registry := codec.NewRegistry()
	for _, syntax := range []*transfer.Syntax{transfer.RLELossless, transfer.JPEG2000Lossless} {
		if err := registry.Register(streamReversingCodec{syntax: syntax}); err != nil {
			t.Fatalf("Register(%s) error = %v", syntax.UID().UID(), err)
		}
	}
	manager, err := NewManager(registry)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	transcoder, err := manager.NewTranscoder(transfer.RLELossless, transfer.JPEG2000Lossless)
	if err != nil {
		t.Fatalf("NewTranscoder() error = %v", err)
	}
	dstPath := filepath.Join(t.TempDir(), "recompressed.dcm")
	if err := transcoder.TranscodeFile(context.Background(), srcPath, dstPath); err != nil {
		t.Fatalf("TranscodeFile() error = %v", err)
	}

	res, err := parser.ParseFile(dstPath)
	if err != nil {
		t.Fatalf("ParseFile(output) error = %v", err)
	}
	if got := res.TransferSyntax.UID().UID(); got != transfer.JPEG2000Lossless.UID().UID() {
		t.Fatalf("output transfer syntax = %s, want %s", got, transfer.JPEG2000Lossless.UID().UID())
	}
	elem, ok := res.Dataset.Get(tag.PixelData)
	if !ok {
		t.Fatal("output has no Pixel Data")
	}
	fragments, ok := elem.(*element.OtherByteFragment)
	if !ok {
		t.Fatalf("output Pixel Data = %T, want encapsulated OB fragments", elem)
	}
	if got := fragments.FragmentCount(); got != len(compressed) {
		t.Fatalf("fragment count = %d, want %d", got, len(compressed))
	}
	if got, want := fragments.OffsetTable(), []uint32{0, 16, 32}; !equalUint32s(got, want) {
		t.Fatalf("basic offset table = %v, want %v", got, want)
	}
	// Decoding and encoding both reverse the frame, so the stored bytes match the
	// source's compressed frames.
	for i, want := range compressed {
		if got := streamReadFrame(t, dstPath, i); !bytes.Equal(got, want) {
			t.Fatalf("frame %d = % x, want % x", i, got, want)
		}
	}
}

// TestTranscodeFileAppliesLossyMetadata verifies a streaming encode records the
// same lossy compression attributes as a dataset-level encode.
func TestTranscodeFileAppliesLossyMetadata(t *testing.T) {
	frames := streamInputFrames(2)
	ds := streamDataset(t, transfer.ExplicitVRLittleEndian, 4, 2, 8, len(frames))
	streamAddNativePixelData(t, ds, 8, frames)
	srcPath := streamWriteFile(t, ds, transfer.ExplicitVRLittleEndian, "source.dcm")

	registry := codec.NewRegistry()
	if err := registry.Register(streamReversingCodec{syntax: transfer.JPEGBaseline8Bit}); err != nil {
		t.Fatalf("Register() error = %v", err)
	}
	manager, err := NewManager(registry)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	transcoder, err := manager.NewTranscoder(transfer.ExplicitVRLittleEndian, transfer.JPEGBaseline8Bit)
	if err != nil {
		t.Fatalf("NewTranscoder() error = %v", err)
	}
	dstPath := filepath.Join(t.TempDir(), "lossy.dcm")
	if err := transcoder.TranscodeFile(context.Background(), srcPath, dstPath); err != nil {
		t.Fatalf("TranscodeFile() error = %v", err)
	}

	res, err := parser.ParseFile(dstPath)
	if err != nil {
		t.Fatalf("ParseFile(output) error = %v", err)
	}
	if got, _ := res.Dataset.GetString(tag.LossyImageCompression); got != "01" {
		t.Fatalf("Lossy Image Compression = %q, want 01", got)
	}
	methods, _ := res.Dataset.GetStrings(tag.LossyImageCompressionMethod)
	if len(methods) == 0 || methods[len(methods)-1] != transfer.JPEGBaseline8Bit.LossyCompressionMethod() {
		t.Fatalf("lossy methods = %v, want the destination method %q", methods, transfer.JPEGBaseline8Bit.LossyCompressionMethod())
	}
	ratios, _ := res.Dataset.GetStrings(tag.LossyImageCompressionRatio)
	if len(ratios) != 1 {
		t.Fatalf("lossy ratios = %v, want one entry", ratios)
	}
}

// TestTranscodeFilePreservesFileMetaInformation verifies the source File Meta
// Information is carried into the output, including for a deflated source whose
// dataset is inflated into a scratch file.
func TestTranscodeFilePreservesFileMetaInformation(t *testing.T) {
	for _, tt := range []struct {
		name   string
		syntax *transfer.Syntax
	}{
		{name: "plain", syntax: transfer.ExplicitVRLittleEndian},
		{name: "deflated", syntax: transfer.DeflatedExplicitVRLittleEndian},
	} {
		t.Run(tt.name, func(t *testing.T) {
			frames := streamInputFrames(1)
			ds := streamDataset(t, tt.syntax, 4, 2, 8, len(frames))
			streamAddNativePixelData(t, ds, 8, frames)
			srcPath := filepath.Join(t.TempDir(), "meta.dcm")
			if err := writer.WriteFile(srcPath, ds,
				writer.WithTransferSyntax(tt.syntax),
				writer.WithImplementationVersionName("VENDORX_1"),
			); err != nil {
				t.Fatalf("WriteFile(source) error = %v", err)
			}

			manager, err := NewManager(codec.NewRegistry())
			if err != nil {
				t.Fatalf("NewManager() error = %v", err)
			}
			transcoder, err := manager.NewTranscoder(tt.syntax, transfer.ExplicitVRLittleEndian)
			if err != nil {
				t.Fatalf("NewTranscoder() error = %v", err)
			}
			dstPath := filepath.Join(t.TempDir(), "meta-out.dcm")
			if err := transcoder.TranscodeFile(context.Background(), srcPath, dstPath); err != nil {
				t.Fatalf("TranscodeFile() error = %v", err)
			}

			res, err := parser.ParseFile(dstPath)
			if err != nil {
				t.Fatalf("ParseFile(output) error = %v", err)
			}
			if got, _ := res.FileMetaInformationDataset().GetString(tag.ImplementationVersionName); got != "VENDORX_1" {
				t.Fatalf("Implementation Version Name = %q, want VENDORX_1", got)
			}
		})
	}
}

// TestTranscodeFileKeepsPixelDataFileBacked verifies the streaming path never
// materialises the whole Pixel Data: the source stays file-backed and the staged
// frames become a file buffer the writer streams.
func TestTranscodeFileKeepsPixelDataFileBacked(t *testing.T) {
	const width, height, frames = 256, 256, 2
	ds := streamDataset(t, transfer.ExplicitVRLittleEndian, width, height, 16, frames)
	pixels := make([]byte, width*height*2*frames) // 256 KiB, above the lazy threshold
	for i := range pixels {
		pixels[i] = byte(i)
	}
	if err := ds.Add(element.NewOtherWord(tag.PixelData, pixels)); err != nil {
		t.Fatalf("add pixel data: %v", err)
	}
	srcPath := streamWriteFile(t, ds, transfer.ExplicitVRLittleEndian, "large.dcm")

	manager, err := NewManager(codec.NewRegistry())
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	transcoder, err := manager.NewTranscoder(transfer.ExplicitVRLittleEndian, transfer.ExplicitVRLittleEndian)
	if err != nil {
		t.Fatalf("NewTranscoder() error = %v", err)
	}
	source, err := transcoder.openStreamSource(context.Background(), srcPath, transfer.ExplicitVRLittleEndian)
	if err != nil {
		t.Fatalf("openStreamSource() error = %v", err)
	}
	sourcePixelData, _, ok := pixelDataElement(source.ds)
	if !ok {
		t.Fatal("source has no Pixel Data")
	}
	if sourcePixelData.Buffer().IsMemory() {
		t.Fatal("source Pixel Data was materialised in memory")
	}

	staging, err := os.CreateTemp(t.TempDir(), "stage-*")
	if err != nil {
		t.Fatalf("CreateTemp() error = %v", err)
	}
	defer func() { _ = staging.Close() }()
	inputParams, outputParams, err := transcoder.streamParameters()
	if err != nil {
		t.Fatalf("streamParameters() error = %v", err)
	}
	staged, err := transcoder.stageStreamFrames(context.Background(), source, staging, inputParams, outputParams)
	if err != nil {
		t.Fatalf("stageStreamFrames() error = %v", err)
	}
	newDS, err := transcoder.buildStreamDataset(source, staged, staging.Name())
	if err != nil {
		t.Fatalf("buildStreamDataset() error = %v", err)
	}
	stagedPixelData, _, ok := pixelDataElement(newDS)
	if !ok {
		t.Fatal("staged dataset has no Pixel Data")
	}
	if stagedPixelData.Buffer().IsMemory() {
		t.Fatal("staged Pixel Data was materialised in memory instead of streamed from the scratch file")
	}
	if got, want := stagedPixelData.Buffer().Size(), uint32(len(pixels)); got != want {
		t.Fatalf("staged Pixel Data size = %d, want %d", got, want)
	}
}

// TestTranscodeFileRejectsNativeOutputPastElementLimit verifies a native
// destination is refused before staging when its Pixel Data cannot fit a 32-bit
// element value length.
func TestTranscodeFileRejectsNativeOutputPastElementLimit(t *testing.T) {
	// 65535 x 65535 at 8 bits is 4 GiB per frame, so two frames cannot fit.
	frames := [][]byte{make([]byte, 8), make([]byte, 8)}
	ds := streamDataset(t, transfer.ExplicitVRLittleEndian, 65535, 65535, 8, len(frames))
	streamAddNativePixelData(t, ds, 8, frames)
	srcPath := streamWriteFile(t, ds, transfer.ExplicitVRLittleEndian, "huge.dcm")

	manager, err := NewManager(codec.NewRegistry())
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	transcoder, err := manager.NewTranscoder(transfer.ExplicitVRLittleEndian, transfer.ExplicitVRLittleEndian)
	if err != nil {
		t.Fatalf("NewTranscoder() error = %v", err)
	}
	err = transcoder.TranscodeFile(context.Background(), srcPath, filepath.Join(t.TempDir(), "out.dcm"))
	if err == nil || !strings.Contains(err.Error(), "32-bit element length") {
		t.Fatalf("TranscodeFile() error = %v, want the 32-bit element length error", err)
	}
}

// TestTranscodeFileHonorsCancelledContext verifies a cancelled context stops the
// transcode before it creates the destination file.
func TestTranscodeFileHonorsCancelledContext(t *testing.T) {
	frames := streamInputFrames(1)
	ds := streamDataset(t, transfer.ExplicitVRLittleEndian, 4, 2, 8, len(frames))
	streamAddNativePixelData(t, ds, 8, frames)
	srcPath := streamWriteFile(t, ds, transfer.ExplicitVRLittleEndian, "source.dcm")

	manager, err := NewManager(codec.NewRegistry())
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	transcoder, err := manager.NewTranscoder(transfer.ExplicitVRLittleEndian, transfer.ExplicitVRLittleEndian)
	if err != nil {
		t.Fatalf("NewTranscoder() error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	dstPath := filepath.Join(t.TempDir(), "cancelled.dcm")
	if err := transcoder.TranscodeFile(ctx, srcPath, dstPath); err == nil {
		t.Fatal("TranscodeFile() error = nil, want a cancellation error")
	}
	if _, err := os.Stat(dstPath); !os.IsNotExist(err) {
		t.Fatalf("cancelled transcode created %s", dstPath)
	}
}

// TestTranscodeFileRejectsMismatchedInputSyntax verifies a file whose declared
// transfer syntax differs from the transcoder input is reported, not transcoded
// with the wrong byte order.
func TestTranscodeFileRejectsMismatchedInputSyntax(t *testing.T) {
	frames := streamInputFrames(1)
	ds := streamDataset(t, transfer.ExplicitVRLittleEndian, 4, 2, 8, len(frames))
	streamAddNativePixelData(t, ds, 8, frames)
	srcPath := streamWriteFile(t, ds, transfer.ExplicitVRLittleEndian, "source.dcm")

	manager, err := NewManager(codec.NewRegistry())
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	transcoder, err := manager.NewTranscoder(transfer.ExplicitVRBigEndian, transfer.ExplicitVRLittleEndian)
	if err != nil {
		t.Fatalf("NewTranscoder() error = %v", err)
	}
	err = transcoder.TranscodeFile(context.Background(), srcPath, filepath.Join(t.TempDir(), "out.dcm"))
	if err == nil || !strings.Contains(err.Error(), "uses transfer syntax") {
		t.Fatalf("TranscodeFile() error = %v, want a transfer-syntax mismatch", err)
	}
}

// TestTranscodeFileKeepsEightBitWordVR verifies a native 8-bit OW source keeps its
// VR, like the dataset-level native conversion does.
func TestTranscodeFileKeepsEightBitWordVR(t *testing.T) {
	ds := streamDataset(t, transfer.ExplicitVRLittleEndian, 4, 2, 8, 1)
	if err := ds.Add(element.NewOtherWord(tag.PixelData, make([]byte, 8))); err != nil {
		t.Fatalf("add pixel data: %v", err)
	}
	srcPath := streamWriteFile(t, ds, transfer.ExplicitVRLittleEndian, "word.dcm")

	manager, err := NewManager(codec.NewRegistry())
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	transcoder, err := manager.NewTranscoder(transfer.ExplicitVRLittleEndian, transfer.ExplicitVRLittleEndian)
	if err != nil {
		t.Fatalf("NewTranscoder() error = %v", err)
	}
	dstPath := filepath.Join(t.TempDir(), "word-out.dcm")
	if err := transcoder.TranscodeFile(context.Background(), srcPath, dstPath); err != nil {
		t.Fatalf("TranscodeFile() error = %v", err)
	}
	res, err := parser.ParseFile(dstPath)
	if err != nil {
		t.Fatalf("ParseFile(output) error = %v", err)
	}
	elem, ok := res.Dataset.Get(tag.PixelData)
	if !ok {
		t.Fatal("output has no Pixel Data")
	}
	if _, isWord := elem.(*element.OtherWord); !isWord {
		t.Fatalf("output Pixel Data = %T, want OW", elem)
	}
}

// TestTranscodeFileOmitsSingleFrameNumberOfFrames verifies a single-frame output
// does not gain a Number of Frames the source did not carry.
func TestTranscodeFileOmitsSingleFrameNumberOfFrames(t *testing.T) {
	ds := streamDataset(t, transfer.ExplicitVRLittleEndian, 4, 2, 8, 1)
	ds.Remove(tag.NumberOfFrames)
	streamAddNativePixelData(t, ds, 8, streamInputFrames(1))
	srcPath := streamWriteFile(t, ds, transfer.ExplicitVRLittleEndian, "single.dcm")

	manager, err := NewManager(codec.NewRegistry())
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	transcoder, err := manager.NewTranscoder(transfer.ExplicitVRLittleEndian, transfer.ExplicitVRLittleEndian)
	if err != nil {
		t.Fatalf("NewTranscoder() error = %v", err)
	}
	dstPath := filepath.Join(t.TempDir(), "single-out.dcm")
	if err := transcoder.TranscodeFile(context.Background(), srcPath, dstPath); err != nil {
		t.Fatalf("TranscodeFile() error = %v", err)
	}
	res, err := parser.ParseFile(dstPath)
	if err != nil {
		t.Fatalf("ParseFile(output) error = %v", err)
	}
	if res.Dataset.Contains(tag.NumberOfFrames) {
		t.Fatal("single-frame output carries Number of Frames")
	}
}
