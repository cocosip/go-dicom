// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package media

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/parser"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/uid"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
)

// Entry identifies the patient, study, series, and instance records used by AddFile.
type Entry struct {
	Patient  *Record
	Study    *Record
	Series   *Record
	Instance *Record
}

// fileReferences holds the File Meta Information values a directory record
// needs when it references a file.
type fileReferences struct {
	sopClassUID    string
	sopInstanceUID string
	transferSyntax string
}

// requiredFileReferences extracts the mandatory File Meta Information
// references for a new directory record (PS3.10 Table 7.1-1).
func requiredFileReferences(fmi *dataset.FileMetaInformation) (fileReferences, error) {
	var refs fileReferences

	sopClassUID, ok := fmi.MediaStorageSOPClassUID()
	if !ok || sopClassUID == "" {
		return refs, fmt.Errorf("missing MediaStorageSOPClassUID")
	}
	referencedInstanceUID, ok := fmi.MediaStorageSOPInstanceUID()
	if !ok || referencedInstanceUID == "" {
		return refs, fmt.Errorf("missing MediaStorageSOPInstanceUID")
	}
	transferSyntaxUID, ok := fmi.TransferSyntaxUID()
	if !ok || transferSyntaxUID == "" {
		return refs, fmt.Errorf("missing TransferSyntaxUID")
	}

	refs.sopClassUID = sopClassUID
	refs.sopInstanceUID = referencedInstanceUID
	refs.transferSyntax = transferSyntaxUID
	return refs, nil
}

// addInstanceReferenceElements adds the Type 1 file reference attributes of an
// instance record (PS3.3 F.3.2.2, Table F.3-3).
func addInstanceReferenceElements(instance *Record, source *dataset.Dataset, fileID FileID, refs fileReferences) error {
	for _, item := range []element.Element{
		element.NewString(tag.ReferencedFileID, vr.CS, fileID.Components()),
		element.NewString(tag.ReferencedSOPClassUIDInFile, vr.UI, []string{refs.sopClassUID}),
		element.NewString(tag.ReferencedSOPInstanceUIDInFile, vr.UI, []string{refs.sopInstanceUID}),
		element.NewString(tag.ReferencedTransferSyntaxUIDInFile, vr.UI, []string{refs.transferSyntax}),
	} {
		if err := instance.dataset.AddOrUpdate(item); err != nil {
			return fmt.Errorf("add instance reference %s: %w", item.Tag(), err)
		}
	}
	// PS3.3 F.3.2.2, Table F.3-3: Referenced Related General SOP Class UID in
	// File is Type 1C when the referenced instance encodes it.
	if relatedGeneral, ok := source.GetStrings(tag.RelatedGeneralSOPClassUID); ok && len(relatedGeneral) > 0 {
		if err := instance.dataset.AddOrUpdate(element.NewString(tag.ReferencedRelatedGeneralSOPClassUIDInFile, vr.UI, relatedGeneral)); err != nil {
			return fmt.Errorf("add Referenced Related General SOP Class UID in File: %w", err)
		}
	}
	return nil
}

// AddFile adds a parsed DICOM file to the directory without modifying the source file.
func (d *Directory) AddFile(file *parser.ParseResult, fileID FileID) (*Entry, error) {
	if d == nil {
		return nil, fmt.Errorf("directory cannot be nil")
	}
	if file == nil || file.Dataset == nil || file.FileMetaInformation == nil {
		return nil, fmt.Errorf("parsed DICOM file and metadata cannot be nil")
	}
	if err := fileID.validate(); err != nil {
		return nil, fmt.Errorf("invalid Referenced File ID: %w", err)
	}
	if components := fileID.Components(); len(components) == 1 && strings.EqualFold(components[0], dicomDirFileName) {
		return nil, fmt.Errorf("file ID %q is reserved for the DICOMDIR file (PS3.10 §8.6)", fileID)
	}

	studyUID, err := requiredString(file.Dataset, tag.StudyInstanceUID)
	if err != nil {
		return nil, err
	}
	seriesUID, err := requiredString(file.Dataset, tag.SeriesInstanceUID)
	if err != nil {
		return nil, err
	}
	instanceUID, err := requiredString(file.Dataset, tag.SOPInstanceUID)
	if err != nil {
		return nil, err
	}

	refs, err := requiredFileReferences(file.FileMetaInformation)
	if err != nil {
		return nil, err
	}

	// PS3.3 F.5.1: the Patient ID shall be unique within a File-set, so records
	// are matched by Patient ID alone.
	patientKey := recordKey(RecordPatient, file.Dataset)

	diagnosticsMark := len(d.diagnostics)

	patient, patientCreated, err := d.findOrCreate(nil, RecordPatient, patientKey, file.Dataset)
	if err != nil {
		d.rollbackAdd(nil, nil, nil, false, false, false, diagnosticsMark)
		return nil, err
	}

	study, studyCreated, err := d.findOrCreate(patient, RecordStudy, studyUID, file.Dataset)
	if err != nil {
		d.rollbackAdd(patient, nil, nil, patientCreated, false, false, diagnosticsMark)
		return nil, err
	}
	series, seriesCreated, err := d.findOrCreate(study, RecordSeries, seriesUID, file.Dataset)
	if err != nil {
		d.rollbackAdd(patient, study, nil, patientCreated, studyCreated, false, diagnosticsMark)
		return nil, err
	}

	fileIDKey := fileID.key()
	if current := series.childByKey(instanceUID); current != nil {
		// The instance is already in the directory. PS3.3 F.2.1 rule 6 still
		// applies: if the caller presents the same SOP Instance under a different
		// File ID, reporting success would claim a reference the DICOMDIR does
		// not contain.
		if existing, ok := current.dataset.GetStrings(tag.ReferencedFileID); ok {
			if !slices.Equal(existing, fileID.Components()) {
				d.rollbackAdd(patient, study, series, patientCreated, studyCreated, seriesCreated, diagnosticsMark)
				return nil, fmt.Errorf("instance %q is already referenced as file ID %q, not %q",
					instanceUID, strings.Join(existing, `\`), fileID.String())
			}
		}
		return &Entry{Patient: patient, Study: study, Series: series, Instance: current}, nil
	}

	// PS3.3 F.2.1 rule 6: a File of the File-set may be referenced by at most
	// one Directory Record.
	if _, exists := d.fileIDs[fileIDKey]; exists {
		d.rollbackAdd(patient, study, series, patientCreated, studyCreated, seriesCreated, diagnosticsMark)
		return nil, fmt.Errorf("file ID %q is already referenced by another directory record", fileID)
	}

	instanceType, err := instanceRecordType(refs.sopClassUID)
	if err != nil {
		d.rollbackAdd(patient, study, series, patientCreated, studyCreated, seriesCreated, diagnosticsMark)
		return nil, err
	}
	instance, err := d.newRecord(instanceType, instanceUID, file.Dataset)
	if err != nil {
		d.rollbackAdd(patient, study, series, patientCreated, studyCreated, seriesCreated, diagnosticsMark)
		return nil, err
	}
	if err := addInstanceReferenceElements(instance, file.Dataset, fileID, refs); err != nil {
		d.rollbackAdd(patient, study, series, patientCreated, studyCreated, seriesCreated, diagnosticsMark)
		return nil, err
	}
	if err := d.addInstanceIcon(file.Dataset, instance); err != nil {
		d.rollbackAdd(patient, study, series, patientCreated, studyCreated, seriesCreated, diagnosticsMark)
		return nil, err
	}
	series.addChild(instance)
	if d.fileIDs == nil {
		d.fileIDs = make(map[string]struct{})
	}
	d.fileIDs[fileIDKey] = struct{}{}

	return &Entry{Patient: patient, Study: study, Series: series, Instance: instance}, nil
}

func (d *Directory) addInstanceIcon(source *dataset.Dataset, instance *Record) error {
	if !d.imageIcons {
		return nil
	}
	if d.iconGenerator == nil {
		d.addIconFailureDiagnostic(instance.recordType)
		return nil
	}
	frame := representativeIconFrame(source)
	width, height, pixels, err := d.iconGenerator.GenerateDirectoryIcon(source, frame)
	if err != nil {
		d.addIconFailureDiagnostic(instance.recordType)
		return nil
	}
	sequence, err := NewIconImageSequence(width, height, pixels)
	if err != nil {
		d.addIconFailureDiagnostic(instance.recordType)
		return nil
	}
	if err := instance.dataset.AddOrUpdate(sequence); err != nil {
		return fmt.Errorf("attach Icon Image Sequence: %w", err)
	}
	return nil
}

func (d *Directory) addIconFailureDiagnostic(recordType RecordType) {
	d.diagnostics = append(d.diagnostics, Diagnostic{
		Code:       DiagnosticIconGenerationFailed,
		Severity:   SeverityWarning,
		RecordType: recordType,
		Message:    "directory icon generation failed; record was added without an icon",
	})
}

func representativeIconFrame(ds *dataset.Dataset) int {
	frameCount := 1
	if value, ok := ds.GetString(tag.NumberOfFrames); ok {
		if parsed, err := strconv.Atoi(strings.TrimSpace(value)); err == nil && parsed > 0 {
			frameCount = parsed
		}
	}
	if representative, err := ds.GetUInt16(tag.RepresentativeFrameNumber, 0); err == nil {
		frame := int(representative) - 1
		if frame >= 0 && frame < frameCount {
			return frame
		}
	}
	frame := frameCount / 3
	if frame >= frameCount {
		return frameCount - 1
	}
	return frame
}

// findOrCreate returns the record matching recordType and key under parent, or
// creates and attaches one. A nil parent means the root level.
func (d *Directory) findOrCreate(parent *Record, recordType RecordType, key string, source *dataset.Dataset) (*Record, bool, error) {
	if existing := d.findChild(parent, recordType, key); existing != nil {
		return existing, false, nil
	}
	record, err := d.newRecord(recordType, key, source)
	if err != nil {
		return nil, false, err
	}
	if parent != nil {
		parent.addChild(record)
	} else {
		d.addRoot(record)
	}
	return record, true, nil
}

// findChild resolves a merge target through the record key indexes instead of
// scanning every child of the parent.
func (d *Directory) findChild(parent *Record, recordType RecordType, key string) *Record {
	if key == "" {
		return nil
	}
	if parent == nil {
		if record := d.rootByKey(key); record != nil && record.recordType == recordType {
			return record
		}
		return firstTypedRecord(d.roots, recordType, key)
	}
	if record := parent.childByKey(key); record != nil && record.recordType == recordType {
		return record
	}
	return firstTypedRecord(parent.children, recordType, key)
}

// firstTypedRecord keeps the original first-match order for a malformed
// directory that holds same-key records of different types under one parent:
// the key index points at the first same-key record regardless of its type.
func firstTypedRecord(records []*Record, recordType RecordType, key string) *Record {
	for _, record := range records {
		if record != nil && record.recordType == recordType && record.key == key {
			return record
		}
	}
	return nil
}

// rollbackAdd detaches the records a failed AddFile created and discards the
// diagnostics it appended, restoring the directory to its previous state.
func (d *Directory) rollbackAdd(patient, study, series *Record, patientCreated, studyCreated, seriesCreated bool, diagnosticsMark int) {
	if seriesCreated && study != nil {
		study.removeChild(series)
	}
	if studyCreated && patient != nil {
		patient.removeChild(study)
	}
	if patientCreated {
		d.removeRoot(patient)
	}
	if len(d.diagnostics) > diagnosticsMark {
		d.diagnostics = d.diagnostics[:diagnosticsMark]
	}
}

func (d *Directory) newRecord(recordType RecordType, key string, source *dataset.Dataset) (*Record, error) {
	recordDataset := dataset.NewWithTransferSyntax(d.transferSyntax)
	for _, item := range []element.Element{
		element.NewUnsignedLong(tag.OffsetOfTheNextDirectoryRecord, []uint32{0}),
		element.NewUnsignedShort(tag.RecordInUseFlag, []uint16{0xFFFF}),
		element.NewUnsignedLong(tag.OffsetOfReferencedLowerLevelDirectoryEntity, []uint32{0}),
		element.NewString(tag.DirectoryRecordType, vr.CS, []string{string(recordType)}),
	} {
		if err := recordDataset.Add(item); err != nil {
			return nil, fmt.Errorf("add base %s record element %s: %w", recordType, item.Tag(), err)
		}
	}
	if specificCharacterSet, ok := source.Get(tag.SpecificCharacterSet); ok {
		if err := recordDataset.Add(specificCharacterSet); err != nil {
			return nil, fmt.Errorf("copy Specific Character Set: %w", err)
		}
	}

	required := requiredTagSet(recordType)
	for _, attributeTag := range recordAttributeTags[recordType] {
		item, ok := source.Get(attributeTag)
		if !ok {
			if required[attributeTag.ToUint32()] {
				return nil, fmt.Errorf("required %s record attribute %s is missing", recordType, attributeTag)
			}
			d.diagnostics = append(d.diagnostics, Diagnostic{
				Code:       DiagnosticOptionalAttributeMissing,
				Severity:   SeverityInfo,
				RecordType: recordType,
				Message:    fmt.Sprintf("optional attribute %s is missing", attributeTag),
			})
			continue
		}
		if recordType == RecordStudy && (attributeTag.Equals(tag.StudyDate) ||
			attributeTag.Equals(tag.StudyTime) || attributeTag.Equals(tag.StudyID)) {
			// PS3.3 Table F.5-2 marks Study Date, Study Time, and Study ID as Type 1.
			// Missing values are always rejected above; a present empty or
			// padding-only value is preserved with a warning by default for v1.2.5
			// compatibility and rejected only in strict mode. No value is fabricated.
			if isEmptyStudyKey(source, attributeTag) {
				if d.strictStudyKeys {
					return nil, fmt.Errorf("required %s record attribute %s must be non-empty", recordType, attributeTag)
				}
				d.diagnostics = append(d.diagnostics, Diagnostic{
					Code:       DiagnosticEmptyStudyKey,
					Severity:   SeverityWarning,
					RecordType: recordType,
					Message:    fmt.Sprintf("required study attribute %s is empty or padding-only", attributeTag),
				})
			}
		}
		if (recordType == RecordSRDocument || recordType == RecordKeyObjectDoc) && attributeTag.Equals(tag.ContentSequence) {
			// PS3.3 F.5.25: only HAS CONCEPT MOD items belong in the SR
			// DOCUMENT directory record.
			filtered, ok := filterHasConceptMod(item)
			if !ok {
				d.diagnostics = append(d.diagnostics, Diagnostic{
					Code:       DiagnosticOptionalAttributeMissing,
					Severity:   SeverityInfo,
					RecordType: recordType,
					Message:    "no HAS CONCEPT MOD content items for SR DOCUMENT record",
				})
				continue
			}
			item = filtered
		}
		if err := recordDataset.Add(item); err != nil {
			return nil, fmt.Errorf("copy %s record attribute %s: %w", recordType, attributeTag, err)
		}
	}

	// PS3.3 F.5.25, Table F.5-25: Verification DateTime is Type 1C, required
	// when Verification Flag is VERIFIED.
	if recordType == RecordSRDocument {
		if verificationFlag, ok := recordDataset.GetString(tag.VerificationFlag); ok &&
			verificationFlag == "VERIFIED" && !recordDataset.Contains(tag.VerificationDateTime) {
			return nil, fmt.Errorf("verified %s record requires Verification DateTime (0040,A030)", recordType)
		}
	}

	// Write Type 2 keys as zero-length elements when absent (PS3.3 F.5).
	for _, attr := range recordType2Tags[recordType] {
		if recordDataset.Contains(attr.tag) {
			continue
		}
		var item element.Element
		if attr.vr == vr.PN {
			item = element.NewPersonName(attr.tag, nil)
		} else {
			item = element.NewString(attr.tag, attr.vr, nil)
		}
		if err := recordDataset.Add(item); err != nil {
			return nil, fmt.Errorf("add zero-length %s record attribute %s: %w", recordType, attr.tag, err)
		}
	}

	record := newRecord(recordType, recordDataset, 0)
	record.key = key
	return record, nil
}

// filterHasConceptMod keeps only content items whose Relationship Type is
// HAS CONCEPT MOD (PS3.3 F.5.25). It reports false when none remain.
func filterHasConceptMod(item element.Element) (element.Element, bool) {
	sequence, ok := item.(*dataset.Sequence)
	if !ok {
		return nil, false
	}
	var kept []*dataset.Dataset
	for i := 0; i < sequence.Count(); i++ {
		child := sequence.GetItem(i)
		if relationship, ok := child.GetString(tag.RelationshipType); ok && relationship == "HAS CONCEPT MOD" {
			kept = append(kept, child)
		}
	}
	if len(kept) == 0 {
		return nil, false
	}
	return dataset.NewSequenceWithItems(tag.ContentSequence, kept), true
}

func requiredString(ds *dataset.Dataset, valueTag *tag.Tag) (string, error) {
	value, ok := stringValue(ds, valueTag)
	if !ok || value == "" {
		return "", fmt.Errorf("missing required %s", valueTag)
	}
	return value, nil
}

func stringValue(ds *dataset.Dataset, valueTag *tag.Tag) (string, bool) {
	if value, ok := ds.GetString(valueTag); ok {
		return value, true
	}
	item, ok := ds.Get(valueTag)
	if !ok {
		return "", false
	}
	personName, ok := item.(*element.PersonName)
	if !ok || personName.Count() == 0 {
		return "", false
	}
	return personName.GetValue(0), true
}

// isEmptyStudyKey reports whether a present STUDY key has an empty or
// whitespace/padding-only text value.
func isEmptyStudyKey(ds *dataset.Dataset, valueTag *tag.Tag) bool {
	value, ok := stringValue(ds, valueTag)
	return !ok || strings.TrimSpace(value) == ""
}

func normalizePersonName(value string) string {
	representations := strings.Split(value, "=")
	for i, representation := range representations {
		components := strings.Split(representation, "^")
		for len(components) > 0 && components[len(components)-1] == "" {
			components = components[:len(components)-1]
		}
		representations[i] = strings.Join(components, "^")
	}
	for len(representations) > 0 && representations[len(representations)-1] == "" {
		representations = representations[:len(representations)-1]
	}
	return strings.Join(representations, "=")
}

func instanceRecordType(sopClassUID string) (RecordType, error) {
	class := uid.Parse(sopClassUID, "", uid.TypeSOPClass)
	if class == uid.BasicStructuredDisplayStorage {
		// PS3.3 F.5.23: Structured Display uses the PRESENTATION record.
		return RecordPresentation, nil
	}
	if class == uid.KeyObjectSelectionDocumentStorage {
		// PS3.3 F.5.26: Key Object Selection Document uses KEY OBJECT DOC.
		return RecordKeyObjectDoc, nil
	}
	switch class.StorageCategory() {
	case uid.StorageCategoryStructuredReport:
		return RecordSRDocument, nil
	case uid.StorageCategoryPresentationState:
		return RecordPresentation, nil
	case uid.StorageCategoryImage, uid.StorageCategoryVolume:
		return RecordImage, nil
	default:
		// Do not mislabel a non-image SOP Class as an IMAGE record.
		return "", fmt.Errorf("no DICOMDIR directory record type for SOP Class %s (category %d)", sopClassUID, class.StorageCategory())
	}
}

// requiredTagSet returns the Type 1 tags of a record type as a lookup set.
func requiredTagSet(recordType RecordType) map[uint32]bool {
	tags := recordRequiredTags[recordType]
	set := make(map[uint32]bool, len(tags))
	for _, t := range tags {
		set[t.ToUint32()] = true
	}
	return set
}

func removeRecord(records []*Record, target *Record) []*Record {
	for index, record := range records {
		if record == target {
			return append(records[:index], records[index+1:]...)
		}
	}
	return records
}
