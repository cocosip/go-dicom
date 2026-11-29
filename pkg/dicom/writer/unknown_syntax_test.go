// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package writer_test

import (
	"bytes"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/dicom/writer"
)

// TestWriteNativePixelDataForUnknownSyntax verifies that a dataset read with an
// unregistered transfer syntax can be written back. The fallback syntax reports
// encapsulated so unknown data is read defensively, but that guess must not
// reject the native pixel data the dataset actually holds.
func TestWriteNativePixelDataForUnknownSyntax(t *testing.T) {
	syntax, err := transfer.Parse("1.2.826.0.1.3680043.9.9999.1")
	if err != nil {
		t.Fatalf("transfer.Parse() error = %v", err)
	}
	if syntax.IsKnown() {
		t.Fatal("unregistered UID resolved to a known syntax")
	}

	ds := dataset.New()
	ds.SetAutoValidate(false)
	if err := ds.Add(element.NewString(tag.SOPClassUID, vr.UI, []string{"1.2.840.10008.5.1.4.1.1.2"})); err != nil {
		t.Fatalf("add SOPClassUID: %v", err)
	}
	if err := ds.Add(element.NewString(tag.SOPInstanceUID, vr.UI, []string{"1.2.826.0.1.3680043.9.9999.3"})); err != nil {
		t.Fatalf("add SOPInstanceUID: %v", err)
	}
	if err := ds.Add(element.NewOtherWord(tag.PixelData, make([]byte, 16))); err != nil {
		t.Fatalf("add PixelData: %v", err)
	}
	ds.SetInternalTransferSyntax(syntax)

	var out bytes.Buffer
	if err := writer.Write(&out, ds, writer.WithoutPreamble()); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	if out.Len() == 0 {
		t.Fatal("Write() produced no bytes")
	}
}

// TestWriteEncapsulatedPixelDataForUnknownSyntaxStillWorks guards the opposite
// direction: an encapsulated payload remains writable under an unknown syntax.
func TestWriteEncapsulatedPixelDataForUnknownSyntaxStillWorks(t *testing.T) {
	syntax, err := transfer.Parse("1.2.826.0.1.3680043.9.9999.4")
	if err != nil {
		t.Fatalf("transfer.Parse() error = %v", err)
	}

	ds := dataset.New()
	ds.SetAutoValidate(false)
	if err := ds.Add(element.NewString(tag.SOPClassUID, vr.UI, []string{"1.2.840.10008.5.1.4.1.1.2"})); err != nil {
		t.Fatalf("add SOPClassUID: %v", err)
	}
	if err := ds.Add(element.NewString(tag.SOPInstanceUID, vr.UI, []string{"1.2.826.0.1.3680043.9.9999.5"})); err != nil {
		t.Fatalf("add SOPInstanceUID: %v", err)
	}
	fragments := element.NewOtherByteFragment(tag.PixelData)
	if err := ds.Add(fragments); err != nil {
		t.Fatalf("add PixelData fragments: %v", err)
	}
	ds.SetInternalTransferSyntax(syntax)

	var out bytes.Buffer
	if err := writer.Write(&out, ds, writer.WithoutPreamble()); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
}
