// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package media

import (
	"path/filepath"
	"strings"
	"testing"
)

// TestAddFileRejectsSameInstanceUnderDifferentFileID pins PS3.3 F.2.1 rule 6 for
// the case the instance dedup path used to swallow: the same SOP Instance offered
// under a second File ID used to report success even though the DICOMDIR
// referenced only the first path.
func TestAddFileRejectsSameInstanceUnderDifferentFileID(t *testing.T) {
	dir, err := NewDirectory()
	if err != nil {
		t.Fatalf("NewDirectory() error = %v", err)
	}
	first := testParseResult(t, testFileValues{
		PatientID: testPatientID, PatientName: testPatientName, StudyUID: testStudyUID,
		SeriesUID: testSeriesUID, SOPInstanceUID: testSOPInstanceUID,
	})

	originalID, err := ParseFileID("DIR1/IMAGE001")
	if err != nil {
		t.Fatalf("ParseFileID(original) error = %v", err)
	}
	if _, err := dir.AddFile(first, originalID); err != nil {
		t.Fatalf("first AddFile() error = %v", err)
	}

	otherID, err := ParseFileID("DIR1/IMAGE002")
	if err != nil {
		t.Fatalf("ParseFileID(other) error = %v", err)
	}
	if _, err := dir.AddFile(first, otherID); err == nil {
		t.Fatal("AddFile() accepted one instance under two File IDs")
	} else if !strings.Contains(err.Error(), "already referenced") {
		t.Fatalf("AddFile() error = %v, want an already-referenced error", err)
	}

	// The rejected add must leave no trace: the original reference still holds.
	if _, err := dir.AddFile(first, originalID); err != nil {
		t.Fatalf("re-adding the original File ID error = %v, want idempotent success", err)
	}
}

// TestAddFileRejectsSameInstanceAfterReopen verifies the duplicate File ID guard
// survives a Save and Open round trip.
//
// An instance record read back from a DICOMDIR has no SOPInstanceUID; PS3.3
// F.3.2.2 keeps it in ReferencedSOPInstanceUIDInFile. Without the key fallback
// the record is unfindable, so the guard silently stops applying and a
// non-conformant re-add is accepted while a legitimate one is rejected.
func TestAddFileRejectsSameInstanceAfterReopen(t *testing.T) {
	dir, err := NewDirectory()
	if err != nil {
		t.Fatalf("NewDirectory() error = %v", err)
	}
	parsed := testParseResult(t, testFileValues{
		PatientID: testPatientID, PatientName: testPatientName, StudyUID: testStudyUID,
		SeriesUID: testSeriesUID, SOPInstanceUID: testSOPInstanceUID,
	})
	originalID, err := ParseFileID("DIR1/IMAGE001")
	if err != nil {
		t.Fatalf("ParseFileID(original) error = %v", err)
	}
	if _, err := dir.AddFile(parsed, originalID); err != nil {
		t.Fatalf("AddFile() error = %v", err)
	}

	path := filepath.Join(t.TempDir(), "DICOMDIR")
	if err := dir.Save(path); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}

	// A different File ID for the same SOP Instance must still be rejected.
	otherID, err := ParseFileID("DIR1/IMAGE002")
	if err != nil {
		t.Fatalf("ParseFileID(other) error = %v", err)
	}
	if _, err := reopened.AddFile(parsed, otherID); err == nil {
		t.Fatal("AddFile() accepted one instance under two File IDs after reopen")
	} else if !strings.Contains(err.Error(), "already referenced") {
		t.Fatalf("AddFile() error = %v, want an already-referenced error", err)
	}

	// Re-adding the original File ID stays idempotent.
	if _, err := reopened.AddFile(parsed, originalID); err != nil {
		t.Fatalf("re-adding the original File ID after reopen error = %v, want idempotent success", err)
	}
}
