// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package writer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/parser"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
)

// TestWriteFileKeepsTargetWhenWriteFails verifies that a rejected write does
// not truncate or destroy a file that already exists at the target path.
func TestWriteFileKeepsTargetWhenWriteFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "output.dcm")

	valid := dataset.New()
	addTestSOPUIDs(t, valid)
	if err := WriteFile(path, valid); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}

	// A dataset without SOP UIDs cannot be wrapped in File Meta Information.
	if err := WriteFile(path, dataset.New()); err == nil {
		t.Fatal("WriteFile() accepted a dataset without SOP Class and SOP Instance UID")
	}

	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile() after failed write error = %v", err)
	}
	if string(after) != string(original) {
		t.Fatalf("failed write changed the target file (%d -> %d bytes)", len(original), len(after))
	}

	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatalf("ReadDir() error = %v", err)
	}
	if len(entries) != 1 {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Fatalf("temporary files left behind: %v", names)
	}
}

// TestWritePreservesNonConformantSOPInstanceUID verifies that a value read from
// a non-conformant source (PS3.5 9.1 forbids leading zeros in UID components) is
// copied into the File Meta Information instead of being rejected on write-back.
func TestWritePreservesNonConformantSOPInstanceUID(t *testing.T) {
	const invalidUID = "999.099.1.2.3"

	ds := dataset.New()
	ds.SetAutoValidate(false)
	for _, elem := range []element.Element{
		element.NewString(tag.SOPClassUID, vr.UI, []string{testCTImageStorageUID}),
		element.NewString(tag.SOPInstanceUID, vr.UI, []string{invalidUID}),
	} {
		if err := ds.Add(elem); err != nil {
			t.Fatalf("Add() error = %v", err)
		}
	}

	path := filepath.Join(t.TempDir(), "nonconformant.dcm")
	if err := WriteFile(path, ds); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	result, err := parser.ParseFile(path)
	if err != nil {
		t.Fatalf("ParseFile() error = %v", err)
	}
	got, ok := result.FileMetaInformationDataset().GetString(tag.MediaStorageSOPInstanceUID)
	if !ok {
		t.Fatal("file meta information is missing MediaStorageSOPInstanceUID")
	}
	if strings.TrimRight(got, "\x00 ") != invalidUID {
		t.Fatalf("MediaStorageSOPInstanceUID = %q, want %q", got, invalidUID)
	}
}

// TestWriteFileContextStopsOnCancelledContext verifies a cancelled write leaves
// neither the destination nor a temporary file behind.
func TestWriteFileContextStopsOnCancelledContext(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "output.dcm")
	ds := dataset.New()
	addTestSOPUIDs(t, ds)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := WriteFileContext(ctx, path, ds)
	if err == nil {
		t.Fatal("WriteFileContext() error = nil, want the cancellation error")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("WriteFileContext() error = %v, want context.Canceled", err)
	}
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Fatalf("cancelled write created %s", path)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir() error = %v", err)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Fatalf("temporary files left behind: %v", names)
	}
}

// cancelOnFirstWrite cancels the write context on its first call, so the next
// chunk must be refused instead of finishing the payload.
type cancelOnFirstWrite struct {
	cancel context.CancelFunc
	writes int
}

func (w *cancelOnFirstWrite) Write(p []byte) (int, error) {
	w.writes++
	if w.writes == 1 {
		w.cancel()
	}
	return len(p), nil
}

// TestWriteContextStopsMidWriteOnCancel verifies a cancellation that arrives
// while the dataset is streaming through the 16 KiB writer buffer stops the write
// after the chunk already in flight, instead of finishing the payload.
func TestWriteContextStopsMidWriteOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ds := dataset.New()
	addTestSOPUIDs(t, ds)
	// 64 KiB spans several writer buffers, so the destination is written more
	// than once and the cancellation lands in the middle of the payload.
	if err := ds.Add(element.NewOtherByte(tag.New(0x0009, 0x1001), make([]byte, 64<<10))); err != nil {
		t.Fatalf("Add() error = %v", err)
	}

	dest := &cancelOnFirstWrite{cancel: cancel}
	err := WriteContext(ctx, contextWriter{ctx: ctx, w: dest}, ds)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("WriteContext() error = %v, want context.Canceled", err)
	}
	if dest.writes != 1 {
		t.Fatalf("destination writes = %d, want 1 (no chunk written after the cancellation)", dest.writes)
	}
}
