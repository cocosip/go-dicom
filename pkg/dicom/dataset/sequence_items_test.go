// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package dataset_test

import (
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
)

// TestGetItemsReturnsCopy verifies that the item slice handed to callers cannot
// be used to mutate the Sequence behind its API.
func TestGetItemsReturnsCopy(t *testing.T) {
	sequence := dataset.NewSequence(tag.ReferencedImageSequence)
	item := dataset.New()
	sequence.AddItem(item)

	items := sequence.GetItems()
	if len(items) != 1 {
		t.Fatalf("GetItems() length = %d, want 1", len(items))
	}
	items[0] = dataset.New()

	if got := sequence.GetItem(0); got != item {
		t.Fatal("mutating the slice returned by GetItems changed the sequence")
	}
	if sequence.Count() != 1 {
		t.Fatalf("Count() = %d, want 1", sequence.Count())
	}
}

// TestNewSequenceWithItemsCopiesSlice verifies that the constructor does not keep
// ownership of the caller's slice.
func TestNewSequenceWithItemsCopiesSlice(t *testing.T) {
	first := dataset.New()
	second := dataset.New()
	items := []*dataset.Dataset{first}

	sequence := dataset.NewSequenceWithItems(tag.ReferencedImageSequence, items)
	items[0] = second

	if got := sequence.GetItem(0); got != first {
		t.Fatal("mutating the input slice changed the sequence")
	}
}
