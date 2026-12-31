// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package transcode

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/codec"
	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/parser"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/dicom/writer"
)

const (
	metaTestClassUID = "1.2.3.4"
	metaTestSourceAE = "SOURCE_AE"
)

func metaUsableTestDataset(t *testing.T, elems ...element.Element) *dataset.Dataset {
	t.Helper()
	ds := dataset.New()
	ds.SetAutoValidate(false)
	for _, elem := range elems {
		if err := ds.Add(elem); err != nil {
			t.Fatalf("add %s: %v", elem.Tag(), err)
		}
	}
	return ds
}

// TestMetaUsableNormalizesCompatibleVersion verifies a source meta group is
// reused with only its version normalized to {0x00,0x01}, without mutating the
// source: PS3.10 Table 7.1-1 readers ignore every bit except bit 0 of the second
// byte.
func TestMetaUsableNormalizesCompatibleVersion(t *testing.T) {
	classUID := element.NewString(tag.ImplementationClassUID, vr.UI, []string{metaTestClassUID})
	sourceAE := element.NewString(tag.SourceApplicationEntityTitle, vr.AE, []string{metaTestSourceAE})
	for _, version := range [][]byte{
		{0x00, 0x01},
		{0x00, 0x03},
		{0x01, 0x01},
		{0xff, 0xff},
	} {
		t.Run(fmt.Sprintf("%x", version), func(t *testing.T) {
			meta := metaUsableTestDataset(t,
				element.NewOtherByte(tag.FileMetaInformationVersion, append([]byte(nil), version...)),
				classUID, sourceAE)
			got := metaUsable(meta)
			if got == nil {
				t.Fatalf("metaUsable() = nil for version %x, want reusable meta", version)
			}
			if data := got.GetOrNil(tag.FileMetaInformationVersion).Buffer().Data(); !bytes.Equal(data, []byte{0x00, 0x01}) {
				t.Fatalf("normalized version = %x, want 0001", data)
			}
			if gotAE, _ := got.GetString(tag.SourceApplicationEntityTitle); gotAE != metaTestSourceAE {
				t.Fatalf("SourceApplicationEntityTitle = %q, want SOURCE_AE", gotAE)
			}
			original := meta.GetOrNil(tag.FileMetaInformationVersion).Buffer().Data()
			if !bytes.Equal(original, version) {
				t.Fatalf("source version mutated to %x, want %x", original, version)
			}
		})
	}
}

// TestMetaUsableRejectsUnusableVersion verifies invalid lengths, an unset
// version bit, and VR UN still fall back to a generated meta group.
func TestMetaUsableRejectsUnusableVersion(t *testing.T) {
	classUID := element.NewString(tag.ImplementationClassUID, vr.UI, []string{metaTestClassUID})
	for _, tt := range []struct {
		name  string
		elems []element.Element
	}{
		{name: "missing version", elems: []element.Element{classUID}},
		{name: "short version", elems: []element.Element{element.NewOtherByte(tag.FileMetaInformationVersion, []byte{0x00}), classUID}},
		{name: "long version", elems: []element.Element{element.NewOtherByte(tag.FileMetaInformationVersion, []byte{0x00, 0x01, 0x00}), classUID}},
		{name: "version bit unset", elems: []element.Element{element.NewOtherByte(tag.FileMetaInformationVersion, []byte{0x00, 0x02}), classUID}},
		{name: "implementation class missing", elems: []element.Element{element.NewOtherByte(tag.FileMetaInformationVersion, []byte{0x00, 0x03})}},
		{name: "UN version", elems: []element.Element{element.NewUnknown(tag.FileMetaInformationVersion, []byte{0x00, 0x03}), classUID}},
		{name: "UN other meta element", elems: []element.Element{element.NewOtherByte(tag.FileMetaInformationVersion, []byte{0x00, 0x03}), classUID, element.NewUnknown(tag.New(0x0002, 0x1100), []byte{1})}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := metaUsable(metaUsableTestDataset(t, tt.elems...)); got != nil {
				t.Fatalf("metaUsable() = %v, want nil", got)
			}
		})
	}
}

func metaUsableVersionTagOffset(t *testing.T, data []byte) int {
	t.Helper()
	header := []byte{
		0x02, 0x00, 0x01, 0x00, // (0002,0001)
		'O', 'B', 0x00, 0x00, // explicit VR OB
		0x02, 0x00, 0x00, 0x00, // value length 2
	}
	idx := bytes.Index(data, header)
	if idx < 0 {
		t.Fatal("source file has no explicit-VR FileMetaInformationVersion element")
	}
	return idx + len(header)
}

// TestTranscodeFileRetainsCompatibleMetaWithExtraVersionBits verifies an actual
// file transcode reuses the source meta group with version bits other than bit
// 0 set: optional fields survive and the output version is canonical.
func TestTranscodeFileRetainsCompatibleMetaWithExtraVersionBits(t *testing.T) {
	for _, version := range [][]byte{{0x00, 0x03}, {0x01, 0x01}} {
		t.Run(fmt.Sprintf("%x", version), func(t *testing.T) {
			meta := metaUsableTestDataset(t,
				element.NewOtherByte(tag.FileMetaInformationVersion, []byte{0x00, 0x01}),
				element.NewString(tag.ImplementationClassUID, vr.UI, []string{metaTestClassUID}),
				element.NewString(tag.SourceApplicationEntityTitle, vr.AE, []string{metaTestSourceAE}),
			)

			frames := streamInputFrames(1)
			ds := streamDataset(t, transfer.ExplicitVRLittleEndian, 4, 2, 8, len(frames))
			streamAddNativePixelData(t, ds, 8, frames)
			srcPath := filepath.Join(t.TempDir(), "source.dcm")
			if err := writer.WriteFile(srcPath, ds,
				writer.WithTransferSyntax(transfer.ExplicitVRLittleEndian),
				writer.WithFileMetaInfo(meta),
			); err != nil {
				t.Fatalf("WriteFile(source) error = %v", err)
			}

			raw, err := os.ReadFile(srcPath)
			if err != nil {
				t.Fatalf("ReadFile(source) error = %v", err)
			}
			offset := metaUsableVersionTagOffset(t, raw)
			copy(raw[offset:offset+2], version)
			if err := os.WriteFile(srcPath, raw, 0o600); err != nil {
				t.Fatalf("WriteFile(patched source) error = %v", err)
			}

			manager, err := NewManager(codec.NewRegistry())
			if err != nil {
				t.Fatalf("NewManager() error = %v", err)
			}
			transcoder, err := manager.NewTranscoder(transfer.ExplicitVRLittleEndian, transfer.ExplicitVRLittleEndian)
			if err != nil {
				t.Fatalf("NewTranscoder() error = %v", err)
			}
			dstPath := filepath.Join(t.TempDir(), "output.dcm")
			if err := transcoder.TranscodeFile(context.Background(), srcPath, dstPath); err != nil {
				t.Fatalf("TranscodeFile() error = %v", err)
			}

			res, err := parser.ParseFile(dstPath)
			if err != nil {
				t.Fatalf("ParseFile(output) error = %v", err)
			}
			outMeta := res.FileMetaInformationDataset()
			if got, _ := outMeta.GetString(tag.SourceApplicationEntityTitle); got != metaTestSourceAE {
				t.Fatalf("SourceApplicationEntityTitle = %q, want SOURCE_AE (source meta group was discarded)", got)
			}
			outVersion, ok := outMeta.Get(tag.FileMetaInformationVersion)
			if !ok {
				t.Fatal("output meta has no FileMetaInformationVersion")
			}
			if data := outVersion.Buffer().Data(); !bytes.Equal(data, []byte{0x00, 0x01}) {
				t.Fatalf("output FileMetaInformationVersion = %x, want 0001", data)
			}
		})
	}
}
