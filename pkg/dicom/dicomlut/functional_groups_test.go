// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package dicomlut

import (
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
)

func TestFunctionalGroupValuesReturnsNilWithoutFunctionalGroups(t *testing.T) {
	if values := FunctionalGroupValues(nil, 0); values != nil {
		t.Fatalf("FunctionalGroupValues(nil) = %v, want nil", values)
	}

	classic := dataset.New()
	if err := classic.Add(element.NewUnsignedShort(tag.Rows, []uint16{4})); err != nil {
		t.Fatalf("add Rows: %v", err)
	}
	if values := FunctionalGroupValues(classic, 3); values != nil {
		t.Fatalf("FunctionalGroupValues(classic) = %v, want nil", values)
	}
}

func TestFunctionalGroupValuesFlattensPerFrameMacro(t *testing.T) {
	frameItem := dataset.New()
	pixelMeasures := dataset.New()
	if err := pixelMeasures.Add(element.NewDecimalString(tag.PixelSpacing, []string{"0.5", "0.25"})); err != nil {
		t.Fatalf("add Pixel Spacing: %v", err)
	}
	if err := frameItem.Add(dataset.NewSequenceWithItems(tag.PixelMeasuresSequence, []*dataset.Dataset{pixelMeasures})); err != nil {
		t.Fatalf("add Pixel Measures Sequence: %v", err)
	}

	ds := dataset.New()
	if err := ds.Add(dataset.NewSequenceWithItems(tag.PerFrameFunctionalGroupsSequence, []*dataset.Dataset{frameItem})); err != nil {
		t.Fatalf("add Per-frame Functional Groups Sequence: %v", err)
	}

	values := FunctionalGroupValues(ds, 0)
	if values == nil {
		t.Fatal("FunctionalGroupValues() = nil, want the flattened functional group values")
	}
	if spacing, ok := values.GetString(tag.PixelSpacing); !ok || spacing != "0.5\\0.25" {
		t.Fatalf("Pixel Spacing = %q (found=%v), want 0.5\\0.25", spacing, ok)
	}
}
