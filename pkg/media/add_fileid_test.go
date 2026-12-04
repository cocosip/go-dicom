// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package media

import (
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
