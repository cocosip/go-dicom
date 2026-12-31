// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package media

import (
	"bytes"
	"strings"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/parser"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/uid"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/io/buffer"
)

// TestAddFileFailureDoesNotMutateDirectory verifies that a failed AddFile does
// not leave newly discovered PATIENT/STUDY/SERIES records attached to the tree.
func TestAddFileFailureDoesNotMutateDirectory(t *testing.T) {
	dir, err := NewDirectory()
	if err != nil {
		t.Fatalf("NewDirectory() error = %v", err)
	}

	first := testParseResult(t, testFileValues{
		PatientID: testPatientID, PatientName: testPatientName, StudyUID: testStudyUID,
		SeriesUID: testSeriesUID, SOPInstanceUID: testSOPInstanceUID,
	})
	entry := addTestFile(t, dir, first, "DIR1/IMAGE001")
	want := countDirectoryRecords(t, dir)

	id, err := ParseFileID("DIR1/IMAGE001")
	if err != nil {
		t.Fatalf("ParseFileID() error = %v", err)
	}
	second := testParseResult(t, testFileValues{
		PatientID: testPatientID, PatientName: testPatientName, StudyUID: "1.2.3.9",
		SeriesUID: "1.2.3.9.1", SOPInstanceUID: testSOPInstanceUID2,
	})
	if _, err := dir.AddFile(second, id); err == nil || !strings.Contains(err.Error(), "already referenced") {
		t.Fatalf("AddFile(duplicate File ID) error = %v, want duplicate error", err)
	}

	if got := countDirectoryRecords(t, dir); got != want {
		t.Fatalf("directory records after failed AddFile = %d, want %d", got, want)
	}
	if got := len(dir.RootRecords()); got != 1 {
		t.Fatalf("root records after failed AddFile = %d, want 1", got)
	}
	if got := len(entry.Patient.Children()); got != 1 {
		t.Fatalf("patient children after failed AddFile = %d, want 1", got)
	}
}

// TestAddFileFailureForNewPatientRemovesCreatedHierarchy verifies that a failure
// after new PATIENT/STUDY/SERIES records were created removes them again and
// leaves the diagnostics count unchanged.
func TestAddFileFailureForNewPatientRemovesCreatedHierarchy(t *testing.T) {
	dir, err := NewDirectory()
	if err != nil {
		t.Fatalf("NewDirectory() error = %v", err)
	}

	first := testParseResult(t, testFileValues{
		PatientID: testPatientID, PatientName: testPatientName, StudyUID: testStudyUID,
		SeriesUID: testSeriesUID, SOPInstanceUID: testSOPInstanceUID,
	})
	addTestFile(t, dir, first, "DIR1/IMAGE001")
	wantRecords := countDirectoryRecords(t, dir)
	wantDiagnostics := len(dir.Diagnostics())

	// The Verification SOP Class has no directory record type, so AddFile fails
	// after the new patient, study, and series records were created.
	unsupported := testParseResult(t, testFileValues{
		PatientID: "NEWPATIENT", PatientName: "NEW^PATIENT", StudyUID: "1.2.3.10",
		SeriesUID: "1.2.3.10.1", SOPInstanceUID: "1.2.3.10.1.1", SOPClass: uid.Verification,
	})
	fileID, err := ParseFileID("DIR1/IMAGE002")
	if err != nil {
		t.Fatalf("ParseFileID() error = %v", err)
	}
	if _, err := dir.AddFile(unsupported, fileID); err == nil {
		t.Fatal("AddFile(unsupported SOP class) succeeded, want error")
	}

	if got := len(dir.RootRecords()); got != 1 {
		t.Fatalf("root records after failed AddFile = %d, want 1", got)
	}
	if got := countDirectoryRecords(t, dir); got != wantRecords {
		t.Fatalf("directory records after failed AddFile = %d, want %d", got, wantRecords)
	}
	if got := len(dir.Diagnostics()); got != wantDiagnostics {
		t.Fatalf("diagnostics after failed AddFile = %d, want %d", got, wantDiagnostics)
	}
}

func TestAddFileEmptyStudyType1Keys(t *testing.T) {
	padding := buffer.NewMemory([]byte("  "))
	for _, tc := range []struct {
		name string
		tag  *tag.Tag
		make func() element.Element
	}{
		{"empty StudyDate", tag.StudyDate, func() element.Element { return element.NewString(tag.StudyDate, vr.DA, []string{""}) }},
		{"spaces StudyDate", tag.StudyDate, func() element.Element { return element.NewString(tag.StudyDate, vr.DA, []string{"  "}) }},
		{"padding-only StudyDate", tag.StudyDate, func() element.Element { return element.NewStringFromBuffer(tag.StudyDate, vr.DA, padding, nil) }},
		{"empty StudyTime", tag.StudyTime, func() element.Element { return element.NewString(tag.StudyTime, vr.TM, []string{""}) }},
		{"padding-only StudyTime", tag.StudyTime, func() element.Element { return element.NewStringFromBuffer(tag.StudyTime, vr.TM, padding, nil) }},
		{"empty StudyID", tag.StudyID, func() element.Element { return element.NewString(tag.StudyID, vr.SH, []string{""}) }},
		{"padding-only StudyID", tag.StudyID, func() element.Element { return element.NewStringFromBuffer(tag.StudyID, vr.SH, padding, nil) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			strict := newTestDirectory(t, WithStrictStudyKeys(true))
			file := testFileWithStudyItems(t, tc.make())
			_, err := strict.AddFile(file, mustFileID(t))
			require(t, err != nil && strings.Contains(err.Error(), "non-empty"), "strict AddFile() error = %v, want non-empty error", err)
			requireEmptyDirectory(t, strict)
			dir := newTestDirectory(t)
			entry := addTestFile(t, dir, file, "DIR1/IMAGE001")
			got, ok := entry.Study.Dataset().GetString(tc.tag)
			require(t, ok && strings.TrimSpace(got) == "", "Study %s = %q, %v, want preserved empty value", tc.tag, got, ok)
			diagnostics := emptyStudyKeyDiagnostics(dir)
			require(t, len(diagnostics) == 1, "empty-study diagnostics = %#v, want 1", diagnostics)
			d := diagnostics[0]
			require(t, d.Code == DiagnosticEmptyStudyKey && d.Severity == SeverityWarning && d.RecordType == RecordStudy && strings.Contains(d.Message, tc.tag.String()),
				"diagnostic = %#v, want warning naming %s", d, tc.tag)
			for _, sensitive := range []string{testPatientID, testPatientName, testStudyUID} {
				require(t, !strings.Contains(d.Message, sensitive), "diagnostic message %q contains identifying data %q", d.Message, sensitive)
			}
			require(t, countDirectoryRecords(t, dir) == 4, "directory records = %d, want 4", countDirectoryRecords(t, dir))
		})
	}
}

func TestAddFileStrictEmptyStudyKeyRollbackThenRetry(t *testing.T) {
	dir := newTestDirectory(t, WithStrictStudyKeys(true))
	file := testFileWithStudyItems(t, element.NewString(tag.StudyDate, vr.DA, []string{""}))
	id := mustFileID(t)
	_, err := dir.AddFile(file, id)
	require(t, err != nil, "AddFile() with empty StudyDate succeeded, want strict error")
	requireEmptyDirectory(t, dir)
	err = file.Dataset.AddOrUpdate(element.NewString(tag.StudyDate, vr.DA, []string{"20240101"}))
	require(t, err == nil, "restore StudyDate: %v", err)
	entry, err := dir.AddFile(file, id)
	require(t, err == nil, "AddFile() retry error = %v", err)
	for valueTag, want := range map[*tag.Tag]string{tag.StudyDate: "20240101", tag.StudyTime: "120000", tag.StudyID: "STUDY1", tag.AccessionNumber: "", tag.StudyDescription: ""} {
		got, ok := entry.Study.Dataset().GetString(valueTag)
		require(t, ok && got == want, "Study %s = %q, %v, want %q", valueTag, got, ok, want)
	}
	require(t, countDirectoryRecords(t, dir) == 4, "directory records after retry = %d, want 4", countDirectoryRecords(t, dir))
	require(t, len(emptyStudyKeyDiagnostics(dir)) == 0, "empty-study diagnostics after retry = %d, want 0", len(emptyStudyKeyDiagnostics(dir)))
}

func TestAddFileRejectsMissingStudyType1Attributes(t *testing.T) {
	for _, mode := range []struct {
		name    string
		options []Option
	}{{"default", nil}, {"strict", []Option{WithStrictStudyKeys(true)}}} {
		for _, missing := range []*tag.Tag{tag.StudyDate, tag.StudyTime, tag.StudyID} {
			t.Run(mode.name+"/"+missing.String(), func(t *testing.T) {
				dir := newTestDirectory(t, mode.options...)
				file := testFileWithStudyItems(t)
				file.Dataset.Remove(missing)
				_, err := dir.AddFile(file, mustFileID(t))
				require(t, err != nil && strings.Contains(err.Error(), "missing"), "AddFile() without %s error = %v, want missing error", missing, err)
				requireEmptyDirectory(t, dir)
			})
		}
	}
}

func TestAddFileDefaultEmptyStudyKeysWarnReuseAndRoundTrip(t *testing.T) {
	dir := newTestDirectory(t)
	file := testFileWithStudyItems(t,
		element.NewString(tag.StudyDate, vr.DA, []string{""}),
		element.NewStringFromBuffer(tag.StudyTime, vr.TM, buffer.NewMemory([]byte("  ")), nil),
		element.NewString(tag.StudyID, vr.SH, []string{""}),
	)
	id := mustFileID(t)
	entry, err := dir.AddFile(file, id)
	require(t, err == nil, "AddFile() error = %v", err)
	studyTags := []*tag.Tag{tag.StudyDate, tag.StudyTime, tag.StudyID}
	diagnostics := emptyStudyKeyDiagnostics(dir)
	require(t, len(diagnostics) == 3, "empty-study diagnostics = %#v, want 3", diagnostics)
	for _, studyTag := range studyTags {
		covered := false
		for _, diagnostic := range diagnostics {
			covered = covered || (diagnostic.RecordType == RecordStudy && diagnostic.Severity == SeverityWarning && strings.Contains(diagnostic.Message, studyTag.String()))
		}
		require(t, covered, "empty-study diagnostics %#v do not cover %s", diagnostics, studyTag)
	}
	again, err := dir.AddFile(file, id)
	require(t, err == nil, "idempotent AddFile() error = %v", err)
	require(t, again.Patient == entry.Patient && again.Study == entry.Study && again.Series == entry.Series && again.Instance == entry.Instance,
		"idempotent AddFile() did not reuse existing records")
	var encoded bytes.Buffer
	err = dir.Write(&encoded)
	require(t, err == nil, "Write() error = %v", err)
	opened, err := Read(bytes.NewReader(encoded.Bytes()), WithOffsetPolicy(StrictOffsets))
	require(t, err == nil, "Read() error = %v", err)
	roots := opened.RootRecords()
	require(t, len(roots) == 1 && countDirectoryRecords(t, opened) == 4, "round-trip = %d roots, %d records, want 1, 4", len(roots), countDirectoryRecords(t, opened))
	study := onlyChild(t, roots[0], RecordStudy)
	for _, studyTag := range studyTags {
		got, ok := study.Dataset().GetString(studyTag)
		require(t, ok && strings.TrimSpace(got) == "", "round-trip study %s = %q, %v, want empty value", studyTag, got, ok)
	}
	second := addTestFile(t, dir, testParseResult(t, testFileValues{
		PatientID: testPatientID, PatientName: testPatientName, StudyUID: testStudyUID,
		SeriesUID: testSeriesUID, SOPInstanceUID: testSOPInstanceUID2,
	}), "DIR1/IMAGE002")
	require(t, second.Patient == entry.Patient && second.Study == entry.Study && second.Series == entry.Series,
		"second instance did not reuse existing patient/study/series records")
	require(t, countDirectoryRecords(t, dir) == 5, "directory records after second instance = %d, want 5", countDirectoryRecords(t, dir))
	require(t, len(emptyStudyKeyDiagnostics(dir)) == 3, "empty-study diagnostics after reuse = %d, want 3", len(emptyStudyKeyDiagnostics(dir)))
}

func require(t *testing.T, cond bool, format string, args ...any) {
	t.Helper()
	if !cond {
		t.Fatalf(format, args...)
	}
}

func newTestDirectory(t *testing.T, options ...Option) *Directory {
	t.Helper()
	dir, err := NewDirectory(options...)
	require(t, err == nil, "NewDirectory() error = %v", err)
	return dir
}

func mustFileID(t *testing.T) FileID {
	t.Helper()
	id, err := ParseFileID("DIR1/IMAGE001")
	require(t, err == nil, "ParseFileID() error = %v", err)
	return id
}

func testFileWithStudyItems(t *testing.T, items ...element.Element) *parser.ParseResult {
	t.Helper()
	file := testParseResult(t, testFileValues{
		PatientID: testPatientID, PatientName: testPatientName, StudyUID: testStudyUID,
		SeriesUID: testSeriesUID, SOPInstanceUID: testSOPInstanceUID,
	})
	for _, item := range items {
		err := file.Dataset.AddOrUpdate(item)
		require(t, err == nil, "AddOrUpdate(%s) error = %v", item.Tag(), err)
	}
	return file
}

func requireEmptyDirectory(t *testing.T, dir *Directory) {
	t.Helper()
	roots, records, diagnostics := len(dir.RootRecords()), countDirectoryRecords(t, dir), len(dir.Diagnostics())
	require(t, roots == 0 && records == 0 && diagnostics == 0,
		"directory after failed AddFile = %d roots, %d records, %d diagnostics, want 0", roots, records, diagnostics)
}

func emptyStudyKeyDiagnostics(dir *Directory) []Diagnostic {
	diagnostics := make([]Diagnostic, 0)
	for _, diagnostic := range dir.Diagnostics() {
		if diagnostic.Code == DiagnosticEmptyStudyKey {
			diagnostics = append(diagnostics, diagnostic)
		}
	}
	return diagnostics
}
