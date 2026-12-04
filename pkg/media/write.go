// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package media

import (
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/walk"
	"github.com/cocosip/go-dicom/pkg/dicom/writer"
)

type writeConfig struct {
	verifyPositions bool
	dicomDirMode    os.FileMode
}

// WriteOption configures DICOMDIR writing.
type WriteOption func(*writeConfig)

// WithWriteVerification controls comparison of first- and second-pass Item positions.
func WithWriteVerification(enabled bool) WriteOption {
	return func(config *writeConfig) {
		config.verifyPositions = enabled
	}
}

// WithDICOMDIRMode sets the file mode Save gives the DICOMDIR.
//
// The default is 0o600: a DICOMDIR carries Patient Name, ID, birth date and sex,
// and os.Chmod does not apply the process umask, so a wider mode is a deliberate
// choice rather than a side effect of the caller's umask. Widen it (for example
// 0o640) when the File-set must be readable by a group.
func WithDICOMDIRMode(mode os.FileMode) WriteOption {
	return func(config *writeConfig) {
		config.dicomDirMode = mode
	}
}

// Write writes the DICOMDIR using two passes so all directory offsets are exact.
func (d *Directory) Write(output io.Writer, options ...WriteOption) error {
	if d == nil {
		return fmt.Errorf("directory cannot be nil")
	}
	if output == nil {
		return fmt.Errorf("DICOMDIR writer cannot be nil")
	}
	if d.dataset == nil || d.fileMeta == nil {
		return fmt.Errorf("DICOMDIR Dataset and File Meta Information cannot be nil")
	}
	if err := validateDirectoryWriteTransferSyntax(d.transferSyntax); err != nil {
		return err
	}
	if err := validateDirectoryFileSetID(d.dataset); err != nil {
		return err
	}
	config := writeConfig{verifyPositions: true}
	for _, option := range options {
		if option != nil {
			option(&config)
		}
	}

	records, err := flattenAndValidateRecords(d)
	if err != nil {
		return err
	}
	items := make([]*dataset.Dataset, len(records))
	for i, record := range records {
		items[i] = record.dataset
	}
	if err := d.dataset.AddOrUpdate(dataset.NewSequenceWithItems(tag.DirectoryRecordSequence, items)); err != nil {
		return fmt.Errorf("set Directory Record Sequence: %w", err)
	}
	if err := zeroDirectoryOffsets(d.dataset, records); err != nil {
		return err
	}

	firstPositions, err := d.writePass(io.Discard, records, true)
	if err != nil {
		return fmt.Errorf("measure DICOMDIR record positions: %w", err)
	}
	for _, record := range records {
		record.offset = firstPositions[record]
	}
	if len(records) == 0 {
		if err := setOffsetValue(d.dataset, tag.OffsetOfTheFirstDirectoryRecordOfTheRootDirectoryEntity, 0); err != nil {
			return err
		}
		if err := setOffsetValue(d.dataset, tag.OffsetOfTheLastDirectoryRecordOfTheRootDirectoryEntity, 0); err != nil {
			return err
		}
	} else if err := writeTreeOffsets(d.dataset, records, d.roots); err != nil {
		return err
	}

	secondPositions, err := d.writePass(output, records, config.verifyPositions)
	if err != nil {
		return fmt.Errorf("write DICOMDIR: %w", err)
	}
	if config.verifyPositions {
		for _, record := range records {
			if secondPositions[record] != firstPositions[record] {
				return fmt.Errorf("DICOMDIR Item position changed between write passes: %d != %d", secondPositions[record], firstPositions[record])
			}
		}
	}
	return nil
}

// Save creates or replaces path with the DICOMDIR. The directory is written to
// a temporary file in the same directory and renamed on success, so a
// validation or write failure leaves an existing DICOMDIR intact.
func (d *Directory) Save(path string, options ...WriteOption) error {
	cleanPath := filepath.Clean(path)
	config := writeConfig{verifyPositions: true, dicomDirMode: 0o600}
	for _, option := range options {
		if option != nil {
			option(&config)
		}
	}
	file, err := os.CreateTemp(filepath.Dir(cleanPath), filepath.Base(cleanPath)+".tmp*")
	if err != nil {
		return fmt.Errorf("create DICOMDIR %s: %w", cleanPath, err)
	}
	tempPath := file.Name()
	removeTemp := func() { _ = os.Remove(tempPath) }

	writeErr := d.Write(file, options...)
	var syncErr error
	if writeErr == nil {
		// Persist the contents before the rename so a crash cannot leave a
		// renamed DICOMDIR whose data blocks were never flushed.
		syncErr = file.Sync()
	}
	closeErr := file.Close()
	if writeErr != nil {
		removeTemp()
		return errors.Join(writeErr, closeErr)
	}
	if syncErr != nil {
		removeTemp()
		return errors.Join(fmt.Errorf("sync DICOMDIR %s: %w", cleanPath, syncErr), closeErr)
	}
	if closeErr != nil {
		removeTemp()
		return fmt.Errorf("close DICOMDIR %s: %w", cleanPath, closeErr)
	}
	// CreateTemp creates the file 0600, and chmod ignores the umask, so this is
	// the final mode. The default keeps a PHI-bearing DICOMDIR private; a wider
	// mode is opt-in through WithDICOMDIRMode.
	if err := os.Chmod(tempPath, config.dicomDirMode); err != nil {
		removeTemp()
		return fmt.Errorf("set DICOMDIR permissions %s: %w", cleanPath, err)
	}
	if err := os.Rename(tempPath, cleanPath); err != nil {
		removeTemp()
		return fmt.Errorf("replace DICOMDIR %s: %w", cleanPath, err)
	}
	return nil
}

// flattenAndValidateRecords validates the record graph and every offset
// reference that is present. Offset elements created by an older File-set
// Creator may be absent (PS3.3 F.3.1 lets a File-set omit the Directory
// Information Module); zeroDirectoryOffsets adds them as zero-length.
func flattenAndValidateRecords(d *Directory) ([]*Record, error) {
	for _, offsetTag := range []*tag.Tag{
		tag.OffsetOfTheFirstDirectoryRecordOfTheRootDirectoryEntity,
		tag.OffsetOfTheLastDirectoryRecordOfTheRootDirectoryEntity,
	} {
		if _, ok := d.dataset.Get(offsetTag); ok {
			if _, err := requiredOffset(d.dataset, offsetTag); err != nil {
				return nil, err
			}
		}
	}
	state := make(map[*Record]uint8)
	records := make([]*Record, 0)
	var visit func([]*Record) error
	visit = func(level []*Record) error {
		for _, record := range level {
			if record == nil {
				return fmt.Errorf("directory record graph contains a nil record")
			}
			switch state[record] {
			case 1:
				return fmt.Errorf("directory record graph contains a cycle")
			case 2:
				return fmt.Errorf("directory record is reachable from more than one parent")
			}
			if record.dataset == nil {
				return fmt.Errorf("%s directory record has a nil Dataset", record.recordType)
			}
			for _, offsetTag := range []*tag.Tag{
				tag.OffsetOfTheNextDirectoryRecord,
				tag.OffsetOfReferencedLowerLevelDirectoryEntity,
			} {
				if _, ok := record.dataset.Get(offsetTag); ok {
					if _, err := requiredOffset(record.dataset, offsetTag); err != nil {
						return nilRecordError(record, err)
					}
				}
			}
			state[record] = 1
			records = append(records, record)
			if err := visit(record.children); err != nil {
				return err
			}
			state[record] = 2
		}
		return nil
	}
	if err := visit(d.roots); err != nil {
		return nil, err
	}
	return records, nil
}

func nilRecordError(record *Record, err error) error {
	return fmt.Errorf("%s directory record: %w", record.recordType, err)
}

func zeroDirectoryOffsets(directoryDataset *dataset.Dataset, records []*Record) error {
	if err := setOffsetValue(directoryDataset, tag.OffsetOfTheFirstDirectoryRecordOfTheRootDirectoryEntity, 0); err != nil {
		return err
	}
	if err := setOffsetValue(directoryDataset, tag.OffsetOfTheLastDirectoryRecordOfTheRootDirectoryEntity, 0); err != nil {
		return err
	}
	// PS3.3 F.3.2.2, Table F.3-3: File-set Consistency Flag is enumerated 0000H
	// and FFFFH shall never be present; this writer always emits exact offsets.
	if err := directoryDataset.AddOrUpdate(element.NewUnsignedShort(tag.FileSetConsistencyFlag, []uint16{0})); err != nil {
		return fmt.Errorf("set File-set Consistency Flag: %w", err)
	}
	for _, record := range records {
		record.offset = 0
		if err := setOffsetValue(record.dataset, tag.OffsetOfTheNextDirectoryRecord, 0); err != nil {
			return err
		}
		if err := setOffsetValue(record.dataset, tag.OffsetOfReferencedLowerLevelDirectoryEntity, 0); err != nil {
			return err
		}
	}
	return nil
}

func (d *Directory) writePass(output io.Writer, records []*Record, observe bool) (map[*Record]uint32, error) {
	positions := make(map[*Record]uint32, len(records))
	byDataset := make(map[*dataset.Dataset]*Record, len(records))
	for _, record := range records {
		byDataset[record.dataset] = record
	}
	writeOptions := []writer.WriteOption{
		writer.WithTransferSyntax(d.transferSyntax),
		writer.WithFileMetaInfo(d.fileMeta),
	}
	if observe {
		writeOptions = append(writeOptions, writer.WithSequenceItemObserver(func(position walk.SequenceItemPosition) error {
			if !position.SequenceTag.Equals(tag.DirectoryRecordSequence) {
				return nil
			}
			record, ok := byDataset[position.Item]
			if !ok {
				return fmt.Errorf("Directory Record Sequence contains an unexpected item")
			}
			if _, exists := positions[record]; exists {
				return fmt.Errorf("directory record Item position was reported more than once")
			}
			offset, err := checkedItemOffset(position.Offset)
			if err != nil {
				return err
			}
			positions[record] = offset
			return nil
		}))
	}
	if err := writer.Write(output, d.dataset, writeOptions...); err != nil {
		return nil, err
	}
	if observe && len(positions) != len(records) {
		return nil, fmt.Errorf("observed %d directory Item positions, want %d", len(positions), len(records))
	}
	return positions, nil
}

func checkedItemOffset(position uint64) (uint32, error) {
	if position == 0 || position > math.MaxUint32 {
		return 0, fmt.Errorf("directory Item position %d cannot be represented as UL", position)
	}
	return uint32(position), nil
}
