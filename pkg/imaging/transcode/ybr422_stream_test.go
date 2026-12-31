// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package transcode

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/codec"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/parser"
	"github.com/cocosip/go-dicom/pkg/dicom/pixel"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
)

// ybr422TestFrames builds packed native 4:2:2 frames for a 4x2 image: two bytes
// per pixel (Y1, Y2, CB, CR per pixel pair), though Samples Per Pixel is 3.
func ybr422TestFrames(count int) [][]byte {
	frames := make([][]byte, count)
	for i := range frames {
		frames[i] = make([]byte, 2*4*2)
		for j := range frames[i] {
			frames[i][j] = byte(i*len(frames[i]) + j + 1)
		}
	}
	return frames
}

// ybr422Transcode overrides only the elements that make a 4x2 streamDataset
// packed 4:2:2, transcodes it, and returns the parsed output and its path.
func ybr422Transcode(t *testing.T, photometric string, frames [][]byte, output *transfer.Syntax) (*parser.ParseResult, string) {
	t.Helper()
	ds := streamDataset(t, transfer.ExplicitVRLittleEndian, 4, 2, 8, len(frames))
	for _, elem := range []element.Element{
		element.NewUnsignedShort(tag.SamplesPerPixel, []uint16{3}),
		element.NewUnsignedShort(tag.PlanarConfiguration, []uint16{0}),
		element.NewString(tag.PhotometricInterpretation, vr.CS, []string{photometric}),
	} {
		if err := ds.AddOrUpdate(elem); err != nil {
			t.Fatalf("add %s: %v", elem.Tag(), err)
		}
	}
	streamAddNativePixelData(t, ds, 8, frames)

	registry := codec.NewRegistry()
	if output.IsEncapsulated() {
		if err := registry.Register(streamReversingCodec{syntax: output}); err != nil {
			t.Fatalf("Register() error = %v", err)
		}
	}
	manager, err := NewManager(registry)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	transcoder, err := manager.NewTranscoder(transfer.ExplicitVRLittleEndian, output)
	if err != nil {
		t.Fatalf("NewTranscoder() error = %v", err)
	}
	srcPath := streamWriteFile(t, ds, transfer.ExplicitVRLittleEndian, "source.dcm")
	dstPath := filepath.Join(t.TempDir(), "out.dcm")
	if err := transcoder.TranscodeFile(context.Background(), srcPath, dstPath); err != nil {
		t.Fatalf("TranscodeFile() error = %v", err)
	}
	res, err := parser.ParseFile(dstPath)
	if err != nil {
		t.Fatalf("ParseFile() error = %v", err)
	}
	return res, dstPath
}

// TestTranscodeFileStreamsNativeYBR422Frames verifies packed native 4:2:2
// frames (Samples Per Pixel 3, 2 bytes per pixel) stream through TranscodeFile
// unchanged.
func TestTranscodeFileStreamsNativeYBR422Frames(t *testing.T) {
	for _, tc := range []struct{ name, photometric string }{
		{name: "YBR_FULL_422", photometric: pixel.YbrFull422.Value},
		{name: "YBR_PARTIAL_422", photometric: pixel.YbrPartial422.Value},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frames := ybr422TestFrames(3)
			res, dstPath := ybr422Transcode(t, tc.photometric, frames, transfer.ExplicitVRLittleEndian)
			photometric, _ := res.Dataset.GetString(tag.PhotometricInterpretation)
			samples, _ := res.Dataset.GetUInt16(tag.SamplesPerPixel, 0)
			planar, _ := res.Dataset.GetUInt16(tag.PlanarConfiguration, 0)
			count, _ := res.Dataset.GetString(tag.NumberOfFrames)
			if photometric != tc.photometric || samples != 3 || planar != 0 || count != "3" {
				t.Fatalf("output metadata = %q/%d/%d/%q, want %q/3/0/\"3\"",
					photometric, samples, planar, count, tc.photometric)
			}
			var want []byte
			for _, frame := range frames {
				want = append(want, frame...)
			}
			elem, _ := res.Dataset.Get(tag.PixelData)
			if pixels, ok := elem.(*element.OtherByte); !ok || !bytes.Equal(pixels.GetData(), want) {
				t.Fatalf("Pixel Data = %T, want packed OB bytes % x", elem, want)
			}
			for i, wantFrame := range frames {
				if got := streamReadFrame(t, dstPath, i); !bytes.Equal(got, wantFrame) {
					t.Fatalf("frame %d = % x, want % x", i, got, wantFrame)
				}
			}
		})
	}
}

// TestTranscodeFileYBR422LossyMetadataUsesPackedInputSize verifies the lossy
// compression ratio counts packed 4:2:2 frames (2 bytes per pixel), not three.
func TestTranscodeFileYBR422LossyMetadataUsesPackedInputSize(t *testing.T) {
	frames := ybr422TestFrames(2)
	res, _ := ybr422Transcode(t, pixel.YbrFull422.Value, frames, transfer.JPEGBaseline8Bit)
	if got, _ := res.Dataset.GetString(tag.LossyImageCompression); got != "01" {
		t.Fatalf("Lossy Image Compression = %q, want 01", got)
	}
	// Input is 2 frames * (2 * 4 * 2) = 32 packed bytes; the reversing test
	// codec emits the same 32 bytes, so the ratio is 32/32 = 1.000.
	if ratios, _ := res.Dataset.GetStrings(tag.LossyImageCompressionRatio); len(ratios) != 1 || ratios[0] != "1.000" {
		t.Fatalf("Lossy Image Compression Ratio = %v, want [1.000] from packed 32-byte input", ratios)
	}
}
