// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package transcode

import (
	"bytes"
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
)

// floatPixelDataTestDataset builds a minimal native dataset holding Float Pixel
// Data or Double Float Pixel Data instead of the integer Pixel Data.
func floatPixelDataTestDataset(t *testing.T, pixelData element.Element, bitsAllocated uint16) *dataset.Dataset {
	t.Helper()
	ds := dataset.NewWithTransferSyntax(transfer.ExplicitVRLittleEndian)
	for _, elem := range []element.Element{
		element.NewUnsignedShort(tag.Rows, []uint16{1}),
		element.NewUnsignedShort(tag.Columns, []uint16{1}),
		element.NewUnsignedShort(tag.BitsAllocated, []uint16{bitsAllocated}),
		element.NewUnsignedShort(tag.BitsStored, []uint16{bitsAllocated}),
		element.NewUnsignedShort(tag.HighBit, []uint16{bitsAllocated - 1}),
		element.NewUnsignedShort(tag.SamplesPerPixel, []uint16{1}),
		element.NewUnsignedShort(tag.PixelRepresentation, []uint16{0}),
		element.NewString(tag.PhotometricInterpretation, vr.CS, []string{pixel.Monochrome2.Value}),
		pixelData,
	} {
		if err := ds.Add(elem); err != nil {
			t.Fatalf("Dataset.Add(%s) error = %v", elem.Tag(), err)
		}
	}
	return ds
}

// TestTranscodeRejectsFloatPixelDataToEncapsulated verifies PS3.5 8.2: float
// samples cannot be encapsulated, and no codec is consulted for a conversion it
// cannot perform.
func TestTranscodeRejectsFloatPixelDataToEncapsulated(t *testing.T) {
	tests := []struct {
		name           string
		pixelData      element.Element
		bitsAllocated  uint16
		wantTagInError string
	}{
		{
			name:           "FloatPixelData",
			pixelData:      element.NewOtherFloat(tag.FloatPixelData, []byte{0, 0, 0x80, 0x3F}),
			bitsAllocated:  32,
			wantTagInError: tag.FloatPixelData.String(),
		},
		{
			name:           "DoubleFloatPixelData",
			pixelData:      element.NewOtherDouble(tag.DoubleFloatPixelData, make([]byte, 8)),
			bitsAllocated:  64,
			wantTagInError: tag.DoubleFloatPixelData.String(),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ds := floatPixelDataTestDataset(t, tc.pixelData, tc.bitsAllocated)
			codec := &countingCodec{}
			_, err := newTestTranscoder(t,
				transfer.ExplicitVRLittleEndian,
				transfer.JPEG2000Lossless,
				codec,
			).Transcode(context.Background(), ds)
			if err == nil {
				t.Fatal("Transcode() error = nil, want encapsulated float pixel data rejection")
			}
			if !strings.Contains(err.Error(), tc.wantTagInError) || !strings.Contains(err.Error(), "encapsulated") {
				t.Fatalf("Transcode() error = %q, want the %s encapsulation rejection", err, tc.wantTagInError)
			}
			if codec.encodeCalls != 0 || codec.decodeCalls != 0 {
				t.Fatalf("codec calls = encode:%d decode:%d, want none", codec.encodeCalls, codec.decodeCalls)
			}
		})
	}
}

// TestTranscodeFloatPixelDataBetweenNativeSyntaxes verifies that native float
// pixel data is still transcoded, byte-swapping whole samples for Big Endian.
func TestTranscodeFloatPixelDataBetweenNativeSyntaxes(t *testing.T) {
	littleEndianBytes := []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08}
	tests := []struct {
		name          string
		pixelData     element.Element
		bitsAllocated uint16
		checkType     func(element.Element) bool
		want          []byte
	}{
		{
			name:          "FloatPixelData",
			pixelData:     element.NewOtherFloat(tag.FloatPixelData, littleEndianBytes[:4]),
			bitsAllocated: 32,
			checkType:     func(elem element.Element) bool { _, ok := elem.(*element.OtherFloat); return ok },
			want:          []byte{0x04, 0x03, 0x02, 0x01},
		},
		{
			name:          "DoubleFloatPixelData",
			pixelData:     element.NewOtherDouble(tag.DoubleFloatPixelData, littleEndianBytes),
			bitsAllocated: 64,
			checkType:     func(elem element.Element) bool { _, ok := elem.(*element.OtherDouble); return ok },
			want:          []byte{0x08, 0x07, 0x06, 0x05, 0x04, 0x03, 0x02, 0x01},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ds := floatPixelDataTestDataset(t, tc.pixelData, tc.bitsAllocated)
			result, err := newTestTranscoder(t,
				transfer.ExplicitVRLittleEndian,
				transfer.ExplicitVRBigEndian,
			).Transcode(context.Background(), ds)
			if err != nil {
				t.Fatalf("Transcode() error = %v", err)
			}

			converted, ok := result.Get(tc.pixelData.Tag())
			if !ok {
				t.Fatalf("transcoded dataset has no %s", tc.pixelData.Tag())
			}
			if !tc.checkType(converted) {
				t.Fatalf("transcoded %s = %T, want the original float VR", tc.pixelData.Tag(), converted)
			}
			if got := converted.Buffer().Data(); !bytes.Equal(got, tc.want) {
				t.Fatalf("big-endian %s value = % x, want % x", tc.pixelData.Tag(), got, tc.want)
			}
			if result.InternalTransferSyntax() != transfer.ExplicitVRBigEndian {
				t.Fatalf("output transfer syntax = %v, want ExplicitVRBigEndian", result.InternalTransferSyntax())
			}
		})
	}
}

// countingCodec records invocations so a test can prove the transcoder never
// reached the codec.
type countingCodec struct {
	encodeCalls int
	decodeCalls int
}

func (*countingCodec) Name() string { return "counting" }

func (*countingCodec) TransferSyntax() *transfer.Syntax { return transfer.JPEG2000Lossless }

func (*countingCodec) DefaultParameters() codec.Parameters { return codec.NoParameters{} }

func (c *countingCodec) Encode(context.Context, codec.FrameSource, codec.FrameSink, codec.Parameters) error {
	c.encodeCalls++
	return nil
}

func (c *countingCodec) Decode(context.Context, codec.FrameSource, codec.FrameSink, codec.Parameters) error {
	c.decodeCalls++
	return nil
}
