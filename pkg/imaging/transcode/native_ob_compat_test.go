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

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/parser"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/dicom/writer"
	"github.com/cocosip/go-dicom/pkg/imaging/pixeldata"
)

// writeMalformedBE16OBFile writes a valid Explicit VR Big Endian 16-bit OW file
// and patches its Pixel Data VR to OB, producing the malformed file that
// compatibility mode recovers as big-endian words.
func writeMalformedBE16OBFile(t *testing.T) string {
	t.Helper()
	ds := streamDataset(t, transfer.ExplicitVRBigEndian, 1, 1, 16, 1)
	pixel := element.NewOtherWord(tag.PixelData, []byte{0x34, 0x12})
	element.SetByteOrder(pixel, binary.LittleEndian)
	if err := ds.Add(pixel); err != nil {
		t.Fatalf("add pixel data: %v", err)
	}
	path := streamWriteFile(t, ds, transfer.ExplicitVRBigEndian, "malformed-be16-ob.dcm")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(source) error = %v", err)
	}
	header := []byte{0x7F, 0xE0, 0x00, 0x10, 'O', 'W'}
	idx := bytes.Index(raw, header)
	if idx < 0 || bytes.Contains(raw[idx+len(header):], header) {
		t.Fatal("source file has no unique Explicit VR Big Endian Pixel Data OW header")
	}
	raw[idx+5] = 'B'
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("WriteFile(patched source) error = %v", err)
	}
	return path
}

func pixelElement(ds *dataset.Dataset) element.Element {
	elem, _ := ds.Get(tag.PixelData)
	return elem
}

func pixelBufferData(ds *dataset.Dataset) []byte {
	elem := pixelElement(ds)
	if elem == nil {
		return nil
	}
	return elem.Buffer().Data()
}

func parseMalformedBE16OB(t *testing.T, path string) (*dataset.Dataset, []byte) {
	t.Helper()
	res, err := parser.ParseFile(path)
	if err != nil {
		t.Fatalf("ParseFile(source) error = %v", err)
	}
	elem, ok := res.Dataset.Get(tag.PixelData)
	if !ok {
		t.Fatal("source has no Pixel Data")
	}
	ob, ok := elem.(*element.OtherByte)
	if !ok {
		t.Fatalf("source Pixel Data = %T, want OB", elem)
	}
	if order, known := element.NumericByteOrder(ob); !known || !sameByteOrder(order, binary.BigEndian) {
		t.Fatalf("source OB byte order = %v (known %v), want BigEndian", order, known)
	}
	if got := ob.GetData(); !bytes.Equal(got, []byte{0x12, 0x34}) {
		t.Fatalf("source Pixel Data = % x, want big-endian words 12 34", got)
	}
	return res.Dataset, append([]byte(nil), ob.GetData()...)
}

func TestMalformedBE16OBNativeCompatibility(t *testing.T) {
	ctx := context.Background()
	wantFrame := []byte{0x34, 0x12}

	t.Run("Transcode", func(t *testing.T) {
		ds, before := parseMalformedBE16OB(t, writeMalformedBE16OBFile(t))
		gotDS, err := newTestTranscoder(t, transfer.ExplicitVRBigEndian, transfer.ExplicitVRLittleEndian).Transcode(ctx, ds)
		if err != nil {
			t.Fatalf("Transcode() error = %v", err)
		}
		gotElem, ok := gotDS.Get(tag.PixelData)
		if !ok {
			t.Fatal("transcoded dataset has no Pixel Data")
		}
		word, ok := gotElem.(*element.OtherWord)
		if !ok {
			t.Fatalf("transcoded Pixel Data = %T, want OW", gotElem)
		}
		if got := word.GetData(); !bytes.Equal(got, wantFrame) {
			t.Fatalf("transcoded Pixel Data = % x, want % x", got, wantFrame)
		}
		if got := pixelBufferData(ds); !bytes.Equal(got, before) {
			t.Fatalf("Transcode() mutated input Pixel Data to % x, want % x", got, before)
		}
	})

	t.Run("DecodeFrame", func(t *testing.T) {
		ds, before := parseMalformedBE16OB(t, writeMalformedBE16OBFile(t))
		frame, err := newTestTranscoder(t, transfer.ExplicitVRBigEndian, transfer.ExplicitVRLittleEndian).DecodeFrame(ctx, ds, 0)
		if err != nil {
			t.Fatalf("DecodeFrame() error = %v", err)
		}
		if !bytes.Equal(frame, wantFrame) {
			t.Fatalf("DecodeFrame() = % x, want % x", frame, wantFrame)
		}
		if got := pixelBufferData(ds); !bytes.Equal(got, before) {
			t.Fatalf("DecodeFrame() mutated input Pixel Data to % x, want % x", got, before)
		}
	})

	t.Run("TranscodeFile", func(t *testing.T) {
		srcPath := writeMalformedBE16OBFile(t)
		rawBefore, err := os.ReadFile(srcPath)
		if err != nil {
			t.Fatalf("ReadFile(source) error = %v", err)
		}
		dstPath := filepath.Join(t.TempDir(), "out.dcm")
		transcoder := newTestTranscoder(t, transfer.ExplicitVRBigEndian, transfer.ExplicitVRLittleEndian)
		if err := transcoder.TranscodeFile(ctx, srcPath, dstPath); err != nil {
			t.Fatalf("TranscodeFile() error = %v", err)
		}
		rawAfter, err := os.ReadFile(srcPath)
		if err != nil {
			t.Fatalf("ReadFile(source after) error = %v", err)
		}
		if !bytes.Equal(rawAfter, rawBefore) {
			t.Fatal("TranscodeFile() mutated the source file")
		}
		res, err := parser.ParseFile(dstPath)
		if err != nil {
			t.Fatalf("ParseFile(output) error = %v", err)
		}
		gotElem, ok := res.Dataset.Get(tag.PixelData)
		if !ok {
			t.Fatal("output has no Pixel Data")
		}
		word, ok := gotElem.(*element.OtherWord)
		if !ok {
			t.Fatalf("output Pixel Data = %T, want OW", gotElem)
		}
		if got := word.GetData(); !bytes.Equal(got, wantFrame) {
			t.Fatalf("output Pixel Data = % x, want % x", got, wantFrame)
		}
	})

	t.Run("StandardReadRejects", func(t *testing.T) {
		ds, _ := parseMalformedBE16OB(t, writeMalformedBE16OBFile(t))
		strict := WithPixelDataReadMode(pixeldata.PixelDataStandard)
		if _, err := newTestTranscoder(t, transfer.ExplicitVRBigEndian, transfer.ExplicitVRLittleEndian, strict).Transcode(ctx, ds); err == nil || !strings.Contains(err.Error(), "native Pixel Data uses OB") {
			t.Fatalf("strict Transcode() error = %v, want native OB rejection", err)
		}
		if _, err := newTestTranscoder(t, transfer.ExplicitVRBigEndian, transfer.ExplicitVRLittleEndian, strict).DecodeFrame(ctx, ds, 0); err == nil || !strings.Contains(err.Error(), "native Pixel Data uses OB") {
			t.Fatalf("strict DecodeFrame() error = %v, want native OB rejection", err)
		}
		dstPath := filepath.Join(t.TempDir(), "strict-out.dcm")
		if err := newTestTranscoder(t, transfer.ExplicitVRBigEndian, transfer.ExplicitVRLittleEndian, strict).TranscodeFile(ctx, writeMalformedBE16OBFile(t), dstPath); err == nil || !strings.Contains(err.Error(), "native Pixel Data uses OB") {
			t.Fatalf("strict TranscodeFile() error = %v, want native OB rejection", err)
		}
	})
}

func TestNativeOBByteOrderFallsBackToInputSyntax(t *testing.T) {
	newDS := func(t *testing.T) (*dataset.Dataset, []byte) {
		t.Helper()
		ds := streamDataset(t, transfer.ExplicitVRBigEndian, 1, 1, 16, 1)
		pixel := element.NewOtherByte(tag.PixelData, []byte{0x12, 0x34})
		if err := ds.Add(pixel); err != nil {
			t.Fatalf("add pixel data: %v", err)
		}
		return ds, append([]byte(nil), pixel.GetData()...)
	}
	ctx := context.Background()
	want := []byte{0x34, 0x12}

	t.Run("Transcode", func(t *testing.T) {
		ds, before := newDS(t)
		gotDS, err := newTestTranscoder(t, transfer.ExplicitVRBigEndian, transfer.ExplicitVRLittleEndian).Transcode(ctx, ds)
		if err != nil {
			t.Fatalf("Transcode() error = %v", err)
		}
		word, ok := pixelElement(gotDS).(*element.OtherWord)
		if !ok {
			t.Fatalf("transcoded Pixel Data = %T, want OW", pixelElement(gotDS))
		}
		if got := word.GetData(); !bytes.Equal(got, want) {
			t.Fatalf("transcoded Pixel Data = % x, want % x", got, want)
		}
		if got := pixelBufferData(ds); !bytes.Equal(got, before) {
			t.Fatalf("Transcode() mutated input Pixel Data to % x, want % x", got, before)
		}
	})

	t.Run("DecodeFrame", func(t *testing.T) {
		ds, before := newDS(t)
		frame, err := newTestTranscoder(t, transfer.ExplicitVRBigEndian, transfer.ExplicitVRLittleEndian).DecodeFrame(ctx, ds, 0)
		if err != nil {
			t.Fatalf("DecodeFrame() error = %v", err)
		}
		if !bytes.Equal(frame, want) {
			t.Fatalf("DecodeFrame() = % x, want % x", frame, want)
		}
		if got := pixelBufferData(ds); !bytes.Equal(got, before) {
			t.Fatalf("DecodeFrame() mutated input Pixel Data to % x, want % x", got, before)
		}
	})
}

func TestTranscoderOddSubwordOBToImplicitOWPadsOnce(t *testing.T) {
	tests := []struct {
		name          string
		width, height int
		bits          int
		data          []byte
	}{
		{name: "8-bit", width: 3, height: 1, bits: 8, data: []byte{0x10, 0x21, 0x32}},
		{name: "1-bit", width: 1, height: 1, bits: 1, data: []byte{0x01}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ds := streamDataset(t, transfer.ExplicitVRLittleEndian, tt.width, tt.height, tt.bits, 1)
			pixel := element.NewOtherByte(tag.PixelData, append([]byte(nil), tt.data...))
			if err := ds.Add(pixel); err != nil {
				t.Fatalf("add pixel data: %v", err)
			}
			got, err := newTestTranscoder(t, transfer.ExplicitVRLittleEndian, transfer.ImplicitVRLittleEndian).Transcode(context.Background(), ds)
			if err != nil {
				t.Fatalf("Transcode() error = %v", err)
			}
			word, ok := pixelElement(got).(*element.OtherWord)
			if !ok {
				t.Fatalf("transcoded Pixel Data = %T, want OW", pixelElement(got))
			}
			want := evenPadded(tt.data)
			if data := word.GetData(); len(data) != len(want) || !bytes.Equal(data, want) {
				t.Fatalf("transcoded Pixel Data = % x, want % x (one pad byte)", data, want)
			}
			if !bytes.Equal(pixel.GetData(), tt.data) {
				t.Fatalf("Transcode() mutated input Pixel Data to % x, want % x", pixel.GetData(), tt.data)
			}
			var encoded bytes.Buffer
			if err := writer.Write(&encoded, got); err != nil {
				t.Fatalf("writer.Write() error = %v", err)
			}
			res, err := parser.Parse(bytes.NewReader(encoded.Bytes()))
			if err != nil {
				t.Fatalf("parser.Parse() error = %v", err)
			}
			if stored := pixelBufferData(res.Dataset); !bytes.Equal(stored, want) {
				t.Fatalf("round-tripped Pixel Data = % x, want % x", stored, want)
			}
		})
	}
}
