// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package transcode

import (
	"context"
	"strings"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/imaging/codec"
	"github.com/cocosip/go-dicom/pkg/imaging/pixel"
	"github.com/cocosip/go-dicom/pkg/io/buffer"
)

// colourDataset builds a 2x2 three-sample RGB dataset in the given syntax.
func colourDataset(t *testing.T, syntax *transfer.Syntax) *dataset.Dataset {
	t.Helper()
	ds := dataset.NewWithTransferSyntax(syntax)
	for _, elem := range []element.Element{
		element.NewUnsignedShort(tag.Rows, []uint16{2}),
		element.NewUnsignedShort(tag.Columns, []uint16{2}),
		element.NewUnsignedShort(tag.BitsAllocated, []uint16{8}),
		element.NewUnsignedShort(tag.BitsStored, []uint16{8}),
		element.NewUnsignedShort(tag.HighBit, []uint16{7}),
		element.NewUnsignedShort(tag.SamplesPerPixel, []uint16{3}),
		element.NewUnsignedShort(tag.PixelRepresentation, []uint16{0}),
		element.NewUnsignedShort(tag.PlanarConfiguration, []uint16{0}),
		element.NewString(tag.PhotometricInterpretation, vr.CS, []string{pixel.RGBPhotometric.Value}),
	} {
		if err := ds.Add(elem); err != nil {
			t.Fatalf("Dataset.Add(%s) error = %v", elem.Tag(), err)
		}
	}
	return ds
}

// TestTranscodeEncodeRejectsCodecChangingPhotometricClass verifies that a codec
// cannot silently turn colour samples into a grayscale (MONOCHROME2) output.
func TestTranscodeEncodeRejectsCodecChangingPhotometricClass(t *testing.T) {
	ds := colourDataset(t, transfer.ExplicitVRLittleEndian)
	if err := ds.Add(element.NewOtherByte(tag.PixelData, make([]byte, 2*2*3))); err != nil {
		t.Fatalf("Dataset.Add(PixelData) error = %v", err)
	}

	_, err := newTestTranscoder(t,
		transfer.ExplicitVRLittleEndian,
		transfer.JPEGBaseline8Bit,
		droppingColourCodec{},
	).Transcode(context.Background(), ds)
	if err == nil {
		t.Fatal("Transcode() error = nil, want photometric class change rejection")
	}
	if !strings.Contains(err.Error(), "photometric interpretation class") {
		t.Fatalf("Transcode() error = %q, want a photometric class mismatch", err)
	}
}

// TestTranscodeDecodeRejectsCodecChangingPhotometricClass covers the decode
// direction: an RGB source may not come back as grayscale.
func TestTranscodeDecodeRejectsCodecChangingPhotometricClass(t *testing.T) {
	ds := colourDataset(t, transfer.JPEGBaseline8Bit)
	fragments := element.NewOtherByteFragment(tag.PixelData)
	fragments.SetOffsetTable([]uint32{0})
	fragments.AddFragment(buffer.NewMemory([]byte{1, 2, 3}))
	if err := ds.Add(fragments); err != nil {
		t.Fatalf("Dataset.Add(PixelData) error = %v", err)
	}

	_, err := newTestTranscoder(t,
		transfer.JPEGBaseline8Bit,
		transfer.ExplicitVRLittleEndian,
		droppingColourCodec{},
	).Transcode(context.Background(), ds)
	if err == nil {
		t.Fatal("Transcode() error = nil, want photometric class change rejection")
	}
	if !strings.Contains(err.Error(), "photometric interpretation class") {
		t.Fatalf("Transcode() error = %q, want a photometric class mismatch", err)
	}
}

// droppingColourCodec is a stub codec that reports a grayscale output format for
// any input, as a codec that drops colour channels would.
type droppingColourCodec struct{}

func (droppingColourCodec) Name() string { return "dropping-colour" }

func (droppingColourCodec) TransferSyntax() *transfer.Syntax { return transfer.JPEGBaseline8Bit }

func (droppingColourCodec) DefaultParameters() codec.Parameters { return codec.NoParameters{} }

func (c droppingColourCodec) Encode(ctx context.Context, _ codec.FrameSource, sink codec.FrameSink, _ codec.Parameters) error {
	return c.writeGrayscale(ctx, sink)
}

func (c droppingColourCodec) Decode(ctx context.Context, _ codec.FrameSource, sink codec.FrameSink, _ codec.Parameters) error {
	return c.writeGrayscale(ctx, sink)
}

func (c droppingColourCodec) writeGrayscale(ctx context.Context, sink codec.FrameSink) error {
	info := codec.FrameInfo{
		Width:                     2,
		Height:                    2,
		BitDepth:                  *pixel.NewBitDepth(8, 8, 7, false),
		SamplesPerPixel:           1,
		PixelRepresentation:       pixel.UnsignedPixels,
		PlanarConfiguration:       pixel.InterleavedPlanar,
		PhotometricInterpretation: *pixel.Monochrome2,
	}
	if err := sink.SetFrameInfo(info); err != nil {
		return err
	}
	return sink.AddFrame(ctx, []byte{1, 2, 3, 4})
}
