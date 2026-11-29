// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package dataset

import (
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/tag"
)

// TestAppendPathDoesNotReclonePrefix verifies that a child path shares the
// walk-owned prefix segments. Re-cloning the whole ancestor chain for every
// visited element made a deep sequence allocate O(depth) tags per element.
func TestAppendPathDoesNotReclonePrefix(t *testing.T) {
	root := appendPath(nil, PathSegment{Tag: tag.PatientID})
	child := appendPath(root, PathSegment{Tag: tag.PatientName})

	if len(child) != 2 {
		t.Fatalf("child length = %d, want 2", len(child))
	}
	if child[0].Tag != root[0].Tag {
		t.Fatal("appendPath re-cloned the prefix instead of sharing the walk-owned segment")
	}
	if child[0].Tag == tag.PatientID {
		t.Fatal("appendPath kept the source Tag instead of cloning it")
	}
}

// TestAppendPathKeepsSegmentsIndependent verifies that a child path does not
// alias the parent slice, so parent and child remain separate snapshots.
func TestAppendPathKeepsSegmentsIndependent(t *testing.T) {
	itemIndex := 3
	parent := Path{{Tag: tag.PatientID}}
	child := appendPath(parent, PathSegment{Tag: tag.PatientName, ItemIndex: &itemIndex})

	if len(parent) != 1 || len(child) != 2 {
		t.Fatalf("parent length = %d, child length = %d", len(parent), len(child))
	}
	if child[0].Tag != parent[0].Tag {
		t.Fatal("child path lost the parent segment")
	}
	if child[1].ItemIndex == nil || *child[1].ItemIndex != itemIndex {
		t.Fatal("child segment item index was not preserved")
	}
}
