// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package media

import (
	"testing"
	"time"
)

func TestRecoverOffsetDeltaRejectsAmbiguousCandidates(t *testing.T) {
	_, err := recoverOffsetDelta([]uint32{102}, []uint32{100, 104})
	if err == nil {
		t.Fatal("recoverOffsetDelta() succeeded, want ambiguous-candidate error")
	}
}

func TestRecoverOffsetDeltaFindsUniqueCommonDelta(t *testing.T) {
	delta, err := recoverOffsetDelta([]uint32{102, 202}, []uint32{100, 200})
	if err != nil {
		t.Fatalf("recoverOffsetDelta() error = %v", err)
	}
	if delta != 2 {
		t.Fatalf("delta = %d, want 2", delta)
	}
}

// TestRecoverOffsetDeltaScalesLinearly guards the recovery pass against the
// near-quadratic rescan it replaced. Uniformly sized directory records produce
// near-uniform item offsets, so for a wrong delta every lower reference still
// maps into the offset set and only the largest one overflows; the old scan
// therefore walked nearly all references for nearly every candidate. Probing
// the extreme references first rejects each wrong candidate in one lookup.
// The whole reference set is shifted by one delta, so the recovery is unique.
func TestRecoverOffsetDeltaScalesLinearly(t *testing.T) {
	const (
		recordCount = 40000
		wantDelta   = int64(6)
	)
	actual := make([]uint32, 0, recordCount)
	position := uint32(128)
	for range recordCount {
		position += 8
		actual = append(actual, position)
	}
	references := make([]uint32, 0, len(actual))
	for _, offset := range actual {
		// Stored references are the physical offsets shifted by delta.
		references = append(references, offset+uint32(wantDelta))
	}

	start := time.Now()
	delta, err := recoverOffsetDelta(references, actual)
	elapsed := time.Since(start)

	if err != nil {
		t.Fatalf("recoverOffsetDelta() error = %v", err)
	}
	if delta != wantDelta {
		t.Fatalf("delta = %d, want %d", delta, wantDelta)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("recoverOffsetDelta() over %d records took %v, want a linear pass", recordCount, elapsed)
	}
}

func TestInferPhysicalHierarchyAcceptsContiguousGrouping(t *testing.T) {
	records := []*Record{
		newRecord(RecordPatient, nil, 100),
		newRecord(RecordStudy, nil, 200),
		newRecord(RecordSeries, nil, 300),
		newRecord(RecordImage, nil, 400),
		newRecord(RecordImage, nil, 500),
	}

	roots, err := inferPhysicalHierarchy(records)
	if err != nil {
		t.Fatalf("inferPhysicalHierarchy() error = %v", err)
	}
	if len(roots) != 1 || roots[0] != records[0] {
		t.Fatalf("roots = %#v, want the single PATIENT record", roots)
	}
	if got := len(roots[0].children); got != 1 {
		t.Fatalf("patient children = %d, want 1 STUDY", got)
	}
	series := roots[0].children[0].children[0]
	if series != records[2] {
		t.Fatalf("study child = %#v, want the SERIES record", series)
	}
	if got := len(series.children); got != 2 {
		t.Fatalf("series children = %d, want 2 IMAGE records", got)
	}
}

// TestInferPhysicalHierarchyRejectsNonContiguousGrouping covers a legal
// DICOMDIR physical order (items may be in any order) that the heuristic used
// to re-link silently: the IMAGE was moved under the second SERIES, producing a
// different-but-plausible tree. It must be reported instead.
func TestInferPhysicalHierarchyRejectsNonContiguousGrouping(t *testing.T) {
	records := []*Record{
		newRecord(RecordPatient, nil, 100),
		newRecord(RecordStudy, nil, 200),
		newRecord(RecordSeries, nil, 300),
		newRecord(RecordImage, nil, 400),
		newRecord(RecordSeries, nil, 500),
	}

	if _, err := inferPhysicalHierarchy(records); err == nil {
		t.Fatal("inferPhysicalHierarchy() relinked a non-contiguous physical order instead of reporting it")
	}
	if len(records[2].children) != 0 {
		t.Fatalf("rejected inference still mutated the hierarchy: %d children", len(records[2].children))
	}
}
