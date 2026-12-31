// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package transcode

import (
	"bytes"
	"context"
	"encoding/binary"
	"path/filepath"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/codec"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/parser"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
)

func swapAdjacentBytes(data []byte) []byte {
	out := append([]byte(nil), data...)
	for i := 0; i+1 < len(out); i += 2 {
		out[i], out[i+1] = out[i+1], out[i]
	}
	return out
}

func evenPadded(data []byte) []byte {
	out := append([]byte(nil), data...)
	if len(out)%2 != 0 {
		out = append(out, 0)
	}
	return out
}

func TestTranscodeFileStreamsSubwordOWWordOrder(t *testing.T) {
	type fixture struct {
		name                string
		width, height, bits int
		frameCount          int
		logical             []byte
	}
	fixtures := []fixture{
		{name: "8-bit-two-frames", width: 3, height: 1, bits: 8, frameCount: 2,
			logical: []byte{0x10, 0x21, 0x32, 0x43, 0x54, 0x65}},
		{name: "8-bit-three-frames-odd-bytes", width: 3, height: 1, bits: 8, frameCount: 3,
			logical: []byte{0x10, 0x21, 0x32, 0x43, 0x54, 0x65, 0x76, 0x87, 0x98}},
		{name: "1-bit-non-byte-aligned-odd-bytes", width: 3, height: 3, bits: 1, frameCount: 2,
			logical: []byte{0x6D, 0xB2, 0x02}},
	}
	syntaxes := []*transfer.Syntax{
		transfer.ExplicitVRLittleEndian,
		transfer.ExplicitVRBigEndian,
	}
	for _, tt := range fixtures {
		for _, srcSyntax := range syntaxes {
			for _, dstSyntax := range syntaxes {
				t.Run(tt.name+"/"+srcSyntax.UID().UID()+"/"+dstSyntax.UID().UID(), func(t *testing.T) {
					ds := streamDataset(t, srcSyntax, tt.width, tt.height, tt.bits, tt.frameCount)
					pixel := element.NewOtherWord(tag.PixelData, evenPadded(tt.logical))
					if err := ds.Add(pixel); err != nil {
						t.Fatalf("add pixel data: %v", err)
					}
					// The source value is built in little-endian word order; the
					// writer word-swaps it when writing the big-endian file.
					element.SetByteOrder(pixel, binary.LittleEndian)
					srcPath := streamWriteFile(t, ds, srcSyntax, "subword-ow.dcm")

					manager, err := NewManager(codec.NewRegistry())
					if err != nil {
						t.Fatalf("NewManager() error = %v", err)
					}
					transcoder, err := manager.NewTranscoder(srcSyntax, dstSyntax)
					if err != nil {
						t.Fatalf("NewTranscoder() error = %v", err)
					}
					dstPath := filepath.Join(t.TempDir(), "subword-ow-out.dcm")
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
					want := evenPadded(tt.logical)
					if dstSyntax.PixelDataByteOrder() == binary.BigEndian {
						want = swapAdjacentBytes(want)
					}
					if got := elem.Buffer().Data(); !bytes.Equal(got, want) {
						t.Fatalf("output Pixel Data = % x, want % x", got, want)
					}
				})
			}
		}
	}
}

func TestTranscodeFileDoesNotSwapSubwordOB(t *testing.T) {
	fixtures := []struct {
		name                string
		width, height, bits int
		frameCount          int
		logical             []byte
	}{
		{name: "8-bit", width: 3, height: 1, bits: 8, frameCount: 3,
			logical: []byte{0x10, 0x21, 0x32, 0x43, 0x54, 0x65, 0x76, 0x87, 0x98}},
		{name: "1-bit", width: 3, height: 3, bits: 1, frameCount: 2,
			logical: []byte{0x6D, 0xB2, 0x02}},
	}
	for _, tt := range fixtures {
		for _, srcSyntax := range []*transfer.Syntax{transfer.ExplicitVRLittleEndian, transfer.ExplicitVRBigEndian} {
			for _, dstSyntax := range []*transfer.Syntax{transfer.ExplicitVRLittleEndian, transfer.ExplicitVRBigEndian} {
				t.Run(tt.name+"/"+srcSyntax.UID().UID()+"/"+dstSyntax.UID().UID(), func(t *testing.T) {
					ds := streamDataset(t, srcSyntax, tt.width, tt.height, tt.bits, tt.frameCount)
					if err := ds.Add(element.NewOtherByte(tag.PixelData, evenPadded(tt.logical))); err != nil {
						t.Fatalf("add pixel data: %v", err)
					}
					srcPath := streamWriteFile(t, ds, srcSyntax, "subword-ob.dcm")

					manager, err := NewManager(codec.NewRegistry())
					if err != nil {
						t.Fatalf("NewManager() error = %v", err)
					}
					transcoder, err := manager.NewTranscoder(srcSyntax, dstSyntax)
					if err != nil {
						t.Fatalf("NewTranscoder() error = %v", err)
					}
					dstPath := filepath.Join(t.TempDir(), "subword-ob-out.dcm")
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
					if _, isByte := elem.(*element.OtherByte); !isByte {
						t.Fatalf("output Pixel Data = %T, want OB", elem)
					}
					if got, want := elem.Buffer().Data(), evenPadded(tt.logical); !bytes.Equal(got, want) {
						t.Fatalf("output Pixel Data = % x, want % x", got, want)
					}
				})
			}
		}
	}
}
