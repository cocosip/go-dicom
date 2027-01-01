// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package writer

import (
	"bufio"
	"compress/flate"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/cocosip/go-dicom/pkg/dicom/charset"
	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/dicom/uid"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/dicom/walk"
	"github.com/cocosip/go-dicom/pkg/io/buffer"
	"github.com/cocosip/go-dicom/pkg/io/endian"
	"github.com/cocosip/go-dicom/pkg/logging"
)

// SetOffsetTableForFrames computes and sets the Basic Offset Table (BOT) for a fragment sequence.
// frameStartIndexes must list the starting fragment index for each frame (first index must be 0).
// Offsets are computed against the encoded fragment item stream, per DICOM
// requirements: each preceding fragment contributes its 8-byte item header plus
// its even-length padded value.
func SetOffsetTableForFrames(fs *element.FragmentSequence, frameStartIndexes []int) error {
	fragCount := fs.FragmentCount()
	if fragCount == 0 {
		return fmt.Errorf("cannot build offset table: no fragments")
	}
	if len(frameStartIndexes) == 0 {
		return fmt.Errorf("frameStartIndexes cannot be empty")
	}
	if frameStartIndexes[0] != 0 {
		return fmt.Errorf("frameStartIndexes must start with 0")
	}
	// Verify ascending order and bounds.
	for i := 1; i < len(frameStartIndexes); i++ {
		if frameStartIndexes[i] <= frameStartIndexes[i-1] {
			return fmt.Errorf("frameStartIndexes must be strictly increasing")
		}
	}
	if frameStartIndexes[len(frameStartIndexes)-1] >= fragCount {
		return fmt.Errorf("frameStartIndexes contains out-of-range index")
	}

	// Compute encoded fragment item lengths to align offsets as written. Empty
	// fragments are skipped by the encoder, so they take no space in the stream.
	encodedLens := make([]uint32, fragCount)
	for i := 0; i < fragCount; i++ {
		frag, err := fs.GetFragment(i)
		if err != nil {
			return err
		}
		size := frag.Size()
		if size == 0 {
			continue
		}
		padded := size
		if padded%2 != 0 {
			padded++
		}
		if padded > math.MaxUint32-8 {
			return fmt.Errorf("fragment %d is too large to represent in BOT", i)
		}
		encodedLens[i] = 8 + padded
	}

	// Precompute prefix sums for quick offset lookup.
	prefix := make([]uint32, fragCount+1)
	for i := 0; i < fragCount; i++ {
		if prefix[i] > math.MaxUint32-encodedLens[i] {
			return fmt.Errorf("offset overflow at fragment %d", i)
		}
		prefix[i+1] = prefix[i] + encodedLens[i]
	}

	offsets := make([]uint32, len(frameStartIndexes))
	for i, idx := range frameStartIndexes {
		offsets[i] = prefix[idx]
	}

	fs.SetOffsetTable(offsets)
	return nil
}

// Global configuration for DICOM implementation identification.
// These values are used by default for all DICOM files written by this package.
// They can be customized at application startup using SetDefaultImplementationClassUID()
// and SetDefaultImplementationVersionName().
var (
	globalConfig = struct {
		mu                        sync.RWMutex
		implementationClassUID    string
		implementationVersionName string
	}{
		implementationClassUID:    uid.GoDicomImplementationClassUID,    // Default Implementation Class UID
		implementationVersionName: uid.GoDicomImplementationVersionName, // Default Implementation Version Name
	}
)

// SetDefaultImplementationClassUID sets the global default Implementation Class UID.
// This UID uniquely identifies your DICOM implementation and should be registered
// with your organization's UID root.
//
// This setting affects all DICOM files written by this package unless overridden
// by WithImplementationClassUID option.
//
// Typical usage at application startup:
//
//	writer.SetDefaultImplementationClassUID("1.2.840.12345.1.2.3")
func SetDefaultImplementationClassUID(uid string) {
	globalConfig.mu.Lock()
	defer globalConfig.mu.Unlock()
	globalConfig.implementationClassUID = uid
}

// SetDefaultImplementationVersionName sets the global default Implementation Version Name.
// This identifies the version of your DICOM implementation (e.g., "MyApp_2.1.0").
//
// This setting affects all DICOM files written by this package unless overridden
// by WithImplementationVersionName option.
//
// Typical usage at application startup:
//
//	writer.SetDefaultImplementationVersionName("MyDicomApp_2.1.0")
func SetDefaultImplementationVersionName(name string) {
	globalConfig.mu.Lock()
	defer globalConfig.mu.Unlock()
	globalConfig.implementationVersionName = name
}

// GetDefaultImplementationClassUID returns the current global default Implementation Class UID.
func GetDefaultImplementationClassUID() string {
	globalConfig.mu.RLock()
	defer globalConfig.mu.RUnlock()
	return globalConfig.implementationClassUID
}

// GetDefaultImplementationVersionName returns the current global default Implementation Version Name.
func GetDefaultImplementationVersionName() string {
	globalConfig.mu.RLock()
	defer globalConfig.mu.RUnlock()
	return globalConfig.implementationVersionName
}

// Writer writes DICOM files.
type Writer struct {
	writer       io.Writer
	byteOrder    binary.ByteOrder
	isExplicitVR bool

	// header is scratch space for the tag/VR/length fields of one element. It
	// lives in the Writer so those writes do not allocate a scratch buffer per
	// field; the Writer is used by a single goroutine.
	header [6]byte

	// swapScratch is reused by writeByteSwappedValue so converting many
	// multi-byte elements in one Write does not allocate a chunk per element.
	// The Writer is used by a single goroutine.
	swapScratch []byte

	// Write options. New and Write both configure these directly through
	// WriteOption, so there is no parallel config struct to keep in sync.
	includePreamble             bool   // Whether to include 128-byte preamble + DICM
	explicitLengthSequences     bool   // Use explicit length for sequences
	explicitLengthSequenceItems bool   // Use explicit length for sequence items
	keepGroupLengths            bool   // Keep group length tags (0xGGGG,0x0000)
	largeObjectSize             uint32 // Threshold for large objects
	implementationClassUID      string // Implementation Class UID for File Meta Information
	implementationVersionName   string // Implementation Version Name for File Meta Information
	sequenceItemObserver        walk.SequenceItemObserver
	positionWriter              *positionWriter

	// Inputs of one Write call that are not encoding options.
	transferSyntax    *transfer.Syntax
	transferSyntaxSet bool             // WithTransferSyntax was applied
	fileMetaInfo      *dataset.Dataset // Caller-supplied File Meta Information
}

// WriteOption is a functional option for Write function.
type WriteOption func(*Writer)

// WithTransferSyntax specifies the transfer syntax to use.
// If not specified, defaults to Explicit VR Little Endian.
func WithTransferSyntax(ts *transfer.Syntax) WriteOption {
	return func(w *Writer) {
		w.transferSyntax = ts
		w.transferSyntaxSet = true
	}
}

// WithFileMetaInfo specifies the File Meta Information to write.
// If not specified, minimal File Meta Information will be auto-generated.
func WithFileMetaInfo(fmi *dataset.Dataset) WriteOption {
	return func(w *Writer) {
		w.fileMetaInfo = fmi
	}
}

// WithoutPreamble configures the writer to skip the preamble and DICM prefix.
// This is useful for writing datasets that are not standalone files.
func WithoutPreamble() WriteOption {
	return func(w *Writer) {
		w.includePreamble = false
	}
}

// WithExplicitLengthSequences configures the writer to use explicit lengths for sequences.
// By default, sequences are written with undefined length (0xFFFFFFFF) and delimited by
// Sequence Delimitation Items.
func WithExplicitLengthSequences(explicitLengthSequences bool) WriteOption {
	return func(w *Writer) {
		w.explicitLengthSequences = explicitLengthSequences
	}
}

// WithExplicitLengthSequenceItems configures the writer to use explicit lengths for sequence items.
// By default, sequence items are written with undefined length (0xFFFFFFFF) and delimited by
// Item Delimitation Items.
func WithExplicitLengthSequenceItems() WriteOption {
	return func(w *Writer) {
		w.explicitLengthSequenceItems = true
	}
}

// WithKeepGroupLengths configures the writer to keep group length tags (GGGG,0000).
// By default, group length tags are removed as they are deprecated in DICOM.
func WithKeepGroupLengths() WriteOption {
	return func(w *Writer) {
		w.keepGroupLengths = true
	}
}

// WithLargeObjectSize sets the threshold for what constitutes a "large" object during writing.
// This can be used for optimization purposes (e.g., streaming large pixel data).
// Default is 1MB (1024*1024 bytes). Set to 0 to use the default.
func WithLargeObjectSize(size uint32) WriteOption {
	return func(w *Writer) {
		w.largeObjectSize = size
	}
}

// WithImplementationClassUID sets the Implementation Class UID (0002,0012) for this specific write operation.
// This overrides the global default set by SetDefaultImplementationClassUID().
//
// Use this option when you need to write a file with a different implementation UID
// than your application's default (rare cases).
func WithImplementationClassUID(uid string) WriteOption {
	return func(w *Writer) {
		w.implementationClassUID = uid
	}
}

// WithImplementationVersionName sets the Implementation Version Name (0002,0013) for this specific write operation.
// This overrides the global default set by SetDefaultImplementationVersionName().
//
// Use this option when you need to write a file with a different version name
// than your application's default (rare cases).
func WithImplementationVersionName(name string) WriteOption {
	return func(w *Writer) {
		w.implementationVersionName = name
	}
}

// Option is a functional option for Writer (internal use, primarily for tests).
type Option func(*Writer)

// New creates a new Writer with the given transfer syntax and options.
// If ts is nil, defaults to Explicit VR Little Endian.
func New(ts *transfer.Syntax, opts ...Option) *Writer {
	// Default to Explicit VR Little Endian if no transfer syntax specified
	if ts == nil {
		ts = transfer.ExplicitVRLittleEndian
	}

	w := &Writer{
		transferSyntax:  ts,
		isExplicitVR:    ts.IsExplicitVR(),
		includePreamble: true, // Default to including preamble
	}

	// Set byte order based on transfer syntax
	if ts.Endian() == 1 { // Big endian
		w.byteOrder = binary.BigEndian
	} else {
		w.byteOrder = binary.LittleEndian
	}

	for _, opt := range opts {
		opt(w)
	}

	return w
}

// Write writes a DICOM dataset to the writer.
//
// Basic usage (with defaults):
//
//	writer.Write(w, ds)  // Uses Explicit VR Little Endian, auto-generates File Meta Info
//
// With options:
//
//	writer.Write(w, ds, writer.WithTransferSyntax(ts))
//	writer.Write(w, ds, writer.WithFileMetaInfo(fmi))
//	writer.Write(w, ds, writer.WithoutPreamble())
//
// The structure written is:
//   - Preamble (128 bytes) + DICM prefix (4 bytes) [default, can be disabled with WithoutPreamble()]
//   - File Meta Information (Group 0002, always Explicit VR Little Endian)
//   - Dataset (encoding depends on Transfer Syntax)
//
// Writing streams to w, so a returned error (for example a walker error from a
// cyclic dataset) can leave a partial dataset on w. Callers that cannot tolerate
// a partial file must write to a temporary file or buffer and discard it when
// Write fails.
func Write(w io.Writer, ds *dataset.Dataset, opts ...WriteOption) error {
	return WriteContext(context.Background(), w, ds, opts...)
}

// WriteContext writes a DICOM dataset and associates logging with ctx.
//
//nolint:gocyclo // WriteContext coordinates transfer syntax, metadata, and validation options.
func WriteContext(ctx context.Context, w io.Writer, ds *dataset.Dataset, opts ...WriteOption) (err error) {
	logDebug := logging.Enabled(ctx, slog.LevelDebug)
	logError := logging.Enabled(ctx, slog.LevelError)
	transferSyntaxUID := ""
	if logDebug || logError {
		started := time.Now()
		defer func() {
			level := slog.LevelDebug
			event := "write_completed"
			message := "DICOM write completed"
			if err != nil {
				level = slog.LevelError
				event = "write_failed"
				message = "DICOM write failed"
			}
			if !logging.Enabled(ctx, level) {
				return
			}
			elementCount := 0
			if ds != nil {
				elementCount = ds.Count()
			}
			attrs := []slog.Attr{
				slog.String("transfer_syntax", transferSyntaxUID),
				slog.Int("element_count", elementCount),
				slog.Duration("duration", time.Since(started)),
			}
			if err != nil {
				attrs = append(attrs,
					slog.String("failure_stage", "write"),
					slog.String("error_type", fmt.Sprintf("%T", err)),
				)
			}
			logging.Emit(ctx, logging.Record{
				Level: level, Component: "dicom.writer", Event: event, Message: message, Attrs: attrs,
			})
		}()
	}

	if ds == nil {
		return fmt.Errorf("dataset cannot be nil")
	}
	if err := validateDatasetCharacterSets(ds, false, make(map[*dataset.Dataset]struct{})); err != nil {
		return err
	}

	// Buffer writes to the destination so per-element field writes do not each
	// become a syscall. The positionWriter (when enabled) is placed above this
	// buffer, so every byte it counts was accepted for delivery to the
	// destination and item offsets match the final encoded stream.
	buffered, pooled := acquireWriteBuffer(w)
	defer func() {
		flushErr := buffered.Flush()
		if pooled {
			releaseWriteBuffer(buffered)
		}
		if flushErr != nil {
			err = errors.Join(err, flushErr)
		}
	}()

	// Apply options on top of the global defaults.
	config := &Writer{
		transferSyntax:              transfer.ExplicitVRLittleEndian,       // Default
		fileMetaInfo:                nil,                                   // Will be auto-generated
		includePreamble:             true,                                  // Default to including preamble
		explicitLengthSequences:     false,                                 // Default: use undefined length
		explicitLengthSequenceItems: false,                                 // Default: use undefined length
		keepGroupLengths:            false,                                 // Default: remove group lengths
		largeObjectSize:             1024 * 1024,                           // Default: 1MB
		implementationClassUID:      GetDefaultImplementationClassUID(),    // Use global default
		implementationVersionName:   GetDefaultImplementationVersionName(), // Use global default
	}

	for _, opt := range opts {
		opt(config)
	}

	// If no transfer syntax was explicitly specified via options,
	// try to use the dataset's InternalTransferSyntax (set by transcoder/parser)
	// This allows automatic transfer syntax detection from the dataset
	if !config.transferSyntaxSet {
		if internalTS := ds.InternalTransferSyntax(); internalTS != nil {
			config.transferSyntax = internalTS
		}
	}
	if config.transferSyntax == nil {
		return fmt.Errorf("transfer syntax cannot be nil")
	}
	transferSyntaxUID = config.transferSyntax.UID().UID()
	if config.sequenceItemObserver != nil && config.transferSyntax.IsDeflate() {
		return fmt.Errorf("sequence item positions are unavailable for deflated transfer syntax")
	}
	if err := validatePixelDataTransferSyntax(ds, config.transferSyntax); err != nil {
		return err
	}

	// If largeObjectSize is explicitly set to 0, use default
	if config.largeObjectSize == 0 {
		config.largeObjectSize = 1024 * 1024
	}

	// The configured options are already on the writer; attach the destination.
	writer := config
	writer.writer = buffered
	writer.isExplicitVR = config.transferSyntax.IsExplicitVR()
	if config.sequenceItemObserver != nil {
		positioned := &positionWriter{writer: buffered}
		writer.writer = positioned
		writer.positionWriter = positioned
	}

	// Set byte order based on transfer syntax
	if config.transferSyntax.Endian() == 1 { // Big endian
		writer.byteOrder = binary.BigEndian
	} else {
		writer.byteOrder = binary.LittleEndian
	}

	// Auto-generate File Meta Information if not provided
	fileMetaInfo := config.fileMetaInfo
	if fileMetaInfo == nil {
		fileMetaInfo = writer.generateFileMetaInformation()
	} else {
		// Work on a clone so callers can reuse their File Meta Information
		// dataset. Its TransferSyntaxUID must always match the dataset bytes
		// written below, even when the caller supplied stale metadata.
		fileMetaInfo = fileMetaInfo.Clone()
		if err := normalizeFileMetaInformationVersion(fileMetaInfo); err != nil {
			return err
		}
		if err := fileMetaInfo.AddOrUpdate(element.NewString(tag.TransferSyntaxUID, vr.UI,
			[]string{config.transferSyntax.UID().String()})); err != nil {
			return fmt.Errorf("failed to set TransferSyntaxUID in file meta information: %w", err)
		}
	}

	if writer.includePreamble {
		if err := synchronizeFileMetaSOPUIDs(fileMetaInfo, ds); err != nil {
			return err
		}
		if err := validateFileMetaInformation(fileMetaInfo); err != nil {
			return err
		}
	}

	// Write preamble and File Meta Information if requested
	// For network DIMSE messages, we skip both preamble and File Meta Information
	if writer.includePreamble {
		if err := writer.writePreamble(); err != nil {
			return fmt.Errorf("failed to write preamble: %w", err)
		}

		// Write File Meta Information (always Explicit VR Little Endian)
		if err := writer.writeFileMetaInformation(fileMetaInfo); err != nil {
			return fmt.Errorf("failed to write file meta information: %w", err)
		}
	}

	// Write main dataset. Deflated Explicit VR Little Endian compresses only
	// the dataset following File Meta Information.
	if config.transferSyntax.IsDeflate() {
		counter := &byteCountingWriter{w: writer.writer}
		fw, err := flate.NewWriter(counter, flate.DefaultCompression)
		if err != nil {
			return fmt.Errorf("failed to create deflate writer: %w", err)
		}
		deflatedWriter := *writer
		deflatedWriter.writer = fw
		if err := deflatedWriter.writeDataset(ds); err != nil {
			_ = fw.Close()
			return fmt.Errorf("failed to write deflated dataset: %w", err)
		}
		if err := fw.Close(); err != nil {
			return fmt.Errorf("failed to finish deflated dataset: %w", err)
		}
		// PS3.5 §A.5: if the deflate stream length is odd, append one NUL byte.
		if counter.n%2 != 0 {
			if _, err := writer.writer.Write([]byte{0x00}); err != nil {
				return fmt.Errorf("failed to append deflate padding: %w", err)
			}
		}
	} else if err := writer.writeDataset(ds); err != nil {
		return fmt.Errorf("failed to write dataset: %w", err)
	}

	return nil
}

// validateDatasetCharacterSets walks the dataset tree for character-set
// encoding errors and malformed fixed-width values converted to UN.
func validateDatasetCharacterSets(ds *dataset.Dataset, inherited bool, visited map[*dataset.Dataset]struct{}) error {
	if ds == nil {
		return nil
	}
	if _, ok := visited[ds]; ok {
		return nil
	}
	visited[ds] = struct{}{}
	specificCharacterSet := ds.SpecificCharacterSet()
	declared := inherited || len(specificCharacterSet) > 0
	declaredEncodings := charset.GetEncodings(specificCharacterSet)
	for _, elem := range ds.Elements() {
		if unknown, ok := elem.(*element.Unknown); ok {
			if originalVR := unknown.WrongLengthVR(); originalVR != nil {
				return fmt.Errorf("cannot write tag %s: actual length %d is invalid for original VR %s (malformed value converted to UN)",
					elem.Tag(), unknown.Length(), originalVR)
			}
		}
		if err := element.EncodingError(elem); err != nil {
			return fmt.Errorf("cannot write tag %s: %w", elem.Tag(), err)
		}
		if enc := element.CharacterSetEncoding(elem); enc != nil {
			// Only scan the value when the write could actually be rejected:
			// with a declared and matching encoding, or an inherited one, the
			// bytes cannot trigger the checks below.
			checkExtended := false
			if !declared {
				checkExtended = true
			} else if len(specificCharacterSet) > 0 {
				matches := false
				for _, candidate := range declaredEncodings {
					if candidate == enc {
						matches = true
						break
					}
				}
				checkExtended = !matches
			}
			if checkExtended {
				raw := elem.Buffer()
				// Only in-memory values are inspected. A non-memory buffer is a
				// large payload (FileByteBuffer / LazyByteBuffer) and Data() would
				// load it in full just to scan it, while the write itself streams
				// it; text values large enough to qualify do not exist in
				// practice, so the scan is skipped rather than paying that cost.
				if raw != nil && raw.IsMemory() && containsExtendedBytes(raw.Data()) {
					if !declared {
						return fmt.Errorf("cannot write tag %s: value uses an extended character set but Specific Character Set is not declared", elem.Tag())
					}
					return fmt.Errorf("cannot write tag %s: element encoding does not match Specific Character Set", elem.Tag())
				}
			}
		}
		sequence, ok := elem.(*dataset.Sequence)
		if !ok {
			continue
		}
		for index := 0; index < sequence.Count(); index++ {
			if err := validateDatasetCharacterSets(sequence.GetItem(index), declared, visited); err != nil {
				return err
			}
		}
	}
	return nil
}

func containsExtendedBytes(data []byte) bool {
	for _, value := range data {
		if value > 0x7f || value == 0x1b {
			return true
		}
	}
	return false
}

const writeBufferSize = 16 * 1024

// writeBufferPool reuses the fixed-size bufio.Writer wrapping destinations in
// WriteContext that are not already a large enough *bufio.Writer. A buffer is
// only returned after Reset(io.Discard), so the pool never retains a caller's
// destination or payload bytes.
var writeBufferPool = sync.Pool{
	New: func() any {
		return bufio.NewWriterSize(io.Discard, writeBufferSize)
	},
}

// acquireWriteBuffer matches bufio.NewWriterSize: a caller *bufio.Writer with
// at least writeBufferSize capacity is used directly so its buffering and
// ownership are preserved, while smaller bufio.Writer destinations are wrapped
// by a pooled writer and left unflushed.
func acquireWriteBuffer(w io.Writer) (*bufio.Writer, bool) {
	if buffered, ok := w.(*bufio.Writer); ok && buffered.Size() >= writeBufferSize {
		return buffered, false
	}
	buffered := writeBufferPool.Get().(*bufio.Writer)
	buffered.Reset(w)
	return buffered, true
}

func releaseWriteBuffer(buffered *bufio.Writer) {
	buffered.Reset(io.Discard)
	available := buffered.AvailableBuffer()
	clear(available[:cap(available)])
	writeBufferPool.Put(buffered)
}

func validatePixelDataTransferSyntax(ds *dataset.Dataset, ts *transfer.Syntax) error {
	// An unknown transfer syntax is synthesized from a generic guess (see
	// transfer.lookupSyntax), so its encapsulation flag says nothing about the
	// pixel data in this dataset. Enforcing it would make a file that the
	// library can read impossible to write back.
	if !ts.IsKnown() {
		return nil
	}

	hasTopLevelPixelData := false
	for _, pixelTag := range []*tag.Tag{tag.PixelData, tag.FloatPixelData, tag.DoubleFloatPixelData} {
		pixelData, exists := ds.Get(pixelTag)
		if !exists {
			continue
		}
		if pixelTag == tag.PixelData {
			hasTopLevelPixelData = true
		}

		encapsulated := false
		switch pixelData.(type) {
		case *element.FragmentSequence, *element.OtherByteFragment, *element.OtherWordFragment:
			encapsulated = true
		}
		if encapsulated != ts.IsEncapsulated() {
			if encapsulated {
				return fmt.Errorf("pixel data for tag %s is encapsulated but transfer syntax %s is native; "+
					"an encapsulated transfer syntax is required (PS3.5 A.4)", pixelTag, ts.UID().String())
			}
			return fmt.Errorf("pixel data for tag %s is native but transfer syntax %s is encapsulated",
				pixelTag, ts.UID().String())
		}
		if encapsulated && ts.IsEncapsulated() {
			valueRepresentation := pixelData.ValueRepresentation()
			if valueRepresentation != vr.OB && valueRepresentation != vr.OW {
				return fmt.Errorf("encapsulated pixel data for tag %s must use VR OB, got %s", pixelTag, valueRepresentation)
			}
		}
	}
	// PS3.5 A.4: an encapsulated transfer syntax shall only be used when
	// Pixel Data (7FE0,0010) is present in the top-level Data Set.
	if ts.IsEncapsulated() && !hasTopLevelPixelData {
		return fmt.Errorf("transfer syntax %s encapsulates pixel data but the dataset has no top-level Pixel Data (7FE0,0010)",
			ts.UID().String())
	}
	return nil
}

// normalizeFileMetaInformationVersion rewrites a compatible future version
// (two bytes with bit 0 of the second byte set, PS3.10 Table 7.1-1) to the
// canonical {0x00,0x01} before validation and writing. Missing, empty, or
// incompatible values are left untouched so validateFileMetaInformation reports
// them.
func normalizeFileMetaInformationVersion(fileMetaInfo *dataset.Dataset) error {
	version, exists := fileMetaInfo.Get(tag.FileMetaInformationVersion)
	if !exists || version.Buffer() == nil || version.Buffer().Size() == 0 {
		return nil
	}
	data := version.Buffer().Data()
	if len(data) != 2 || data[1]&0x01 == 0 {
		return nil
	}
	if data[0] == 0x00 && data[1] == 0x01 {
		return nil
	}
	if err := fileMetaInfo.AddOrUpdate(element.NewOtherByte(tag.FileMetaInformationVersion, []byte{0x00, 0x01})); err != nil {
		return fmt.Errorf("failed to normalize FileMetaInformationVersion in file meta information: %w", err)
	}
	return nil
}

// validateFileMetaInformation enforces the PS3.10 Table 7.1-1 Type 1 values
// that the writer cannot synthesize for a caller-supplied File Meta Information
// dataset, and forbids VR UN in group 0002 (PS3.5 6.2.2).
func validateFileMetaInformation(fileMetaInfo *dataset.Dataset) error {
	version, exists := fileMetaInfo.Get(tag.FileMetaInformationVersion)
	if !exists || version.Buffer() == nil || version.Buffer().Size() == 0 {
		return fmt.Errorf("file meta information is missing required non-empty FileMetaInformationVersion (0002,0001)")
	}
	data := version.Buffer().Data()
	if len(data) != 2 || data[0] != 0x00 || data[1] != 0x01 {
		return fmt.Errorf("file meta information has invalid FileMetaInformationVersion (0002,0001): want {0x00,0x01}")
	}
	implementationClassUID, ok := fileMetaInfo.GetString(tag.ImplementationClassUID)
	if !ok || implementationClassUID == "" {
		return fmt.Errorf("file meta information is missing required non-empty ImplementationClassUID (0002,0012)")
	}
	for _, elem := range fileMetaInfo.Elements() {
		if elem.Tag().Group() != 0x0002 {
			continue
		}
		if valueRepresentation := elem.ValueRepresentation(); valueRepresentation != nil && valueRepresentation.Code() == vr.CodeUN {
			return fmt.Errorf("file meta information tag %s must not use VR UN", elem.Tag())
		}
	}
	return nil
}

func synchronizeFileMetaSOPUIDs(fileMetaInfo, ds *dataset.Dataset) error {
	sopClassUID, hasSOPClassUID := ds.GetString(tag.SOPClassUID)
	sopInstanceUID, hasSOPInstanceUID := ds.GetString(tag.SOPInstanceUID)
	if (!hasSOPClassUID || sopClassUID == "") && (!hasSOPInstanceUID || sopInstanceUID == "") {
		mediaStorageClassUID, hasMediaStorageClassUID := fileMetaInfo.GetString(tag.MediaStorageSOPClassUID)
		mediaStorageInstanceUID, hasMediaStorageInstanceUID := fileMetaInfo.GetString(tag.MediaStorageSOPInstanceUID)
		if hasMediaStorageClassUID && mediaStorageClassUID == uid.MediaStorageDirectoryStorage.UID() &&
			hasMediaStorageInstanceUID && mediaStorageInstanceUID != "" {
			return nil
		}
		if hasMediaStorageClassUID && mediaStorageClassUID == uid.MediaStorageDirectoryStorage.UID() {
			// PS3.10 8.6: the File-set UID is carried only in the File Meta
			// Information as the Media Storage SOP Instance UID, so it cannot be
			// synthesized here without changing the File-set identity.
			return fmt.Errorf("DICOMDIR File Meta Information is missing MediaStorageSOPInstanceUID (0002,0003); the File-set UID must be supplied with writer.WithFileMetaInfo")
		}
	}
	if !hasSOPClassUID || sopClassUID == "" {
		return fmt.Errorf("dataset is missing SOPClassUID (0008,0016) required for a Part 10 file; writer.WithFileMetaInfo supplies only Group 0002 and cannot substitute for a dataset attribute")
	}
	if !hasSOPInstanceUID || sopInstanceUID == "" {
		return fmt.Errorf("dataset is missing SOPInstanceUID (0008,0018) required for a Part 10 file; writer.WithFileMetaInfo supplies only Group 0002 and cannot substitute for a dataset attribute")
	}

	for _, item := range []struct {
		metaTag    *tag.Tag
		datasetTag *tag.Tag
		datasetUID string
		name       string
	}{
		{tag.MediaStorageSOPClassUID, tag.SOPClassUID, sopClassUID, "MediaStorageSOPClassUID"},
		{tag.MediaStorageSOPInstanceUID, tag.SOPInstanceUID, sopInstanceUID, "MediaStorageSOPInstanceUID"},
	} {
		if metaUID, exists := fileMetaInfo.GetString(item.metaTag); exists {
			if metaUID != item.datasetUID {
				return fmt.Errorf("%s %q does not match dataset UID %q", item.name, metaUID, item.datasetUID)
			}
			continue
		}
		if _, exists := fileMetaInfo.Get(item.metaTag); exists {
			return fmt.Errorf("file meta information contains invalid %s", item.name)
		}
		if err := addMediaStorageUID(ds, fileMetaInfo, item.datasetTag, item.metaTag, item.datasetUID, item.name); err != nil {
			return err
		}
	}
	return nil
}

// addMediaStorageUID adds one Media Storage UID to the File Meta Information.
// When the dataset already holds the value its own bytes are copied instead of
// being re-validated, so a dataset read from a non-conformant source (PS3.5 9.1
// forbids leading zeros in UID components) survives a read-modify-write cycle.
func addMediaStorageUID(ds, fileMetaInfo *dataset.Dataset, datasetTag, metaTag *tag.Tag, value, name string) error {
	if source, ok := ds.Get(datasetTag); ok && source.Buffer() != nil {
		previous := fileMetaInfo.AutoValidate()
		fileMetaInfo.SetAutoValidate(false)
		err := fileMetaInfo.Add(element.NewStringFromBuffer(metaTag, vr.UI, source.Buffer(), nil))
		fileMetaInfo.SetAutoValidate(previous)
		if err != nil {
			return fmt.Errorf("failed to set %s in file meta information: %w", name, err)
		}
		return nil
	}
	if err := fileMetaInfo.Add(element.NewString(metaTag, vr.UI, []string{value})); err != nil {
		return fmt.Errorf("failed to set %s in file meta information: %w", name, err)
	}
	return nil
}

// WriteFile writes a DICOM dataset to a file.
//
// The dataset is encoded into a temporary file next to path and renamed into
// place only after the write succeeds, so a validation error or a short write
// cannot truncate or destroy a file that already exists at path.
//
// Basic usage:
//
//	writer.WriteFile("output.dcm", ds)
//
// With options:
//
//	writer.WriteFile("output.dcm", ds, writer.WithTransferSyntax(ts))
func WriteFile(path string, ds *dataset.Dataset, opts ...WriteOption) error {
	return WriteFileContext(context.Background(), path, ds, opts...)
}

// WriteFileContext writes a DICOM dataset to a file like WriteFile and stops
// before the next write once ctx is cancelled, so a large payload does not have
// to finish before a deadline or a caller cancellation is observed.
func WriteFileContext(ctx context.Context, path string, ds *dataset.Dataset, opts ...WriteOption) error {
	// Clean the provided path to mitigate path traversal and ensure a canonical form.
	// Cross-platform: filepath.Clean works on Windows, Linux, and macOS.
	cleanPath := filepath.Clean(path)

	// Optional: basic sanity check to avoid extremely suspicious paths.
	// We only permit creating regular files (no device names, etc.).
	// Users may still pass any absolute or relative path; we just canonicalize.

	file, err := createSiblingTempFile(cleanPath)
	if err != nil {
		return fmt.Errorf("failed to create temporary file for %s: %w", cleanPath, err)
	}
	tempPath := file.Name()

	if err := writeAndClose(ctx, file, ds, opts...); err != nil {
		_ = os.Remove(tempPath)
		return err
	}
	if err := os.Rename(tempPath, cleanPath); err != nil {
		_ = os.Remove(tempPath)
		return fmt.Errorf("failed to replace %s: %w", cleanPath, err)
	}
	return nil
}

// createSiblingTempFile creates an empty file next to path with the mode a
// plain os.Create would use (0666 masked by the process umask).
func createSiblingTempFile(path string) (*os.File, error) {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		name := fmt.Sprintf("%s.%d.%d.tmp", path, os.Getpid(), time.Now().UnixNano()+int64(attempt))
		file, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
		if err == nil {
			return file, nil
		}
		lastErr = err
		if !errors.Is(err, fs.ErrExist) {
			break
		}
	}
	return nil, lastErr
}

func writeAndClose(ctx context.Context, file io.WriteCloser, ds *dataset.Dataset, opts ...WriteOption) error {
	writeErr := WriteContext(ctx, contextWriter{ctx: ctx, w: file}, ds, opts...)
	closeErr := file.Close()
	if writeErr != nil && closeErr != nil {
		return errors.Join(writeErr, closeErr)
	}
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

// contextWriter stops a write once ctx is cancelled, so a large element does not
// have to finish before the caller's cancellation is observed.
type contextWriter struct {
	ctx context.Context
	w   io.Writer
}

func (c contextWriter) Write(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.w.Write(p)
}

// generateFileMetaInformation generates a minimal File Meta Information dataset.
func (w *Writer) generateFileMetaInformation() *dataset.Dataset {
	fileMetaInfo := dataset.New()

	// Add required FileMetaInformationVersion (0002,0001)
	// Value should be 0x00 0x01 according to DICOM standard
	_ = fileMetaInfo.Add(element.NewOtherByte(tag.FileMetaInformationVersion, []byte{0x00, 0x01}))

	// Add required Transfer Syntax UID (0002,0010)
	_ = fileMetaInfo.Add(element.NewString(tag.TransferSyntaxUID, vr.UI,
		[]string{w.transferSyntax.UID().String()}))

	// Add required Implementation Class UID (0002,0012)
	// Use configured value or default
	implClassUID := w.implementationClassUID
	if implClassUID == "" {
		implClassUID = uid.GoDicomImplementationClassUID // Default Implementation Class UID
	}
	_ = fileMetaInfo.Add(element.NewString(tag.ImplementationClassUID, vr.UI,
		[]string{implClassUID}))

	// Add Implementation Version Name (0002,0013) - optional but recommended
	// Use configured value or default
	implVersionName := w.implementationVersionName
	if implVersionName == "" {
		implVersionName = uid.GoDicomImplementationVersionName // Default Implementation Version Name
	}
	_ = fileMetaInfo.Add(element.NewString(tag.ImplementationVersionName, vr.SH,
		[]string{implVersionName}))

	// Note: FileMetaInformationGroupLength (0002,0000) will be calculated
	// automatically in writeFileMetaInformation()

	return fileMetaInfo
}

// writePreamble writes the 128-byte preamble and DICM prefix.
func (w *Writer) writePreamble() error {
	// Write 128-byte preamble (all zeros)
	preamble := make([]byte, 128)
	if _, err := w.writer.Write(preamble); err != nil {
		return fmt.Errorf("failed to write preamble: %w", err)
	}

	// Write DICM prefix
	if _, err := w.writer.Write([]byte("DICM")); err != nil {
		return fmt.Errorf("failed to write DICM prefix: %w", err)
	}

	return nil
}

// writeFileMetaInformation writes Group 0002 elements.
// This is always written as Explicit VR Little Endian.
func (w *Writer) writeFileMetaInformation(ds *dataset.Dataset) error {
	if ds == nil {
		return nil
	}

	// Save current settings
	savedByteOrder := w.byteOrder
	savedIsExplicitVR := w.isExplicitVR

	// File Meta Information is always Explicit VR Little Endian
	w.byteOrder = binary.LittleEndian
	w.isExplicitVR = true

	// Calculate the length of all Group 0002 elements (excluding 0002,0000 itself)
	// We need to write them to a temporary buffer first to calculate the length
	tempBuf := buffer.GetBytesBuffer()
	defer buffer.PutBytesBuffer(tempBuf)

	tempWriter := &Writer{
		writer:          tempBuf,
		byteOrder:       binary.LittleEndian,
		isExplicitVR:    true,
		largeObjectSize: w.largeObjectSize,
	}

	elements := ds.Elements()
	for _, elem := range elements {
		// Only write Group 0002 elements, but skip FileMetaInformationGroupLength if present
		if elem.Tag().Group() == 0x0002 && elem.Tag().Element() != 0x0000 {
			if err := tempWriter.writeElement(elem); err != nil {
				// Restore settings before returning
				w.byteOrder = savedByteOrder
				w.isExplicitVR = savedIsExplicitVR
				return err
			}
		}
	}

	// Now write the FileMetaInformationGroupLength tag first
	groupLengthTag := tag.FileMetaInformationGroupLength
	if err := w.writeTag(groupLengthTag); err != nil {
		w.byteOrder = savedByteOrder
		w.isExplicitVR = savedIsExplicitVR
		return err
	}

	// Write VR (UL)
	if err := w.writeVR(vr.UL); err != nil {
		w.byteOrder = savedByteOrder
		w.isExplicitVR = savedIsExplicitVR
		return err
	}

	// Write length (UL is 16-bit length)
	if err := w.writeLength(vr.UL, 4); err != nil {
		w.byteOrder = savedByteOrder
		w.isExplicitVR = savedIsExplicitVR
		return err
	}

	// Write the group length value
	// Note: According to DICOM standard, FileMetaInformationGroupLength contains
	// the number of bytes following this element up to and including the last
	// File Meta Information Group element (i.e., excluding the Group Length element itself)
	groupLength := uint32(tempBuf.Len()) // #nosec G115 -- DICOM group length within uint32 range
	if err := w.writeUint32(groupLength); err != nil {
		w.byteOrder = savedByteOrder
		w.isExplicitVR = savedIsExplicitVR
		return err
	}

	// Now write the actual elements
	if _, err := w.writer.Write(tempBuf.Bytes()); err != nil {
		w.byteOrder = savedByteOrder
		w.isExplicitVR = savedIsExplicitVR
		return err
	}

	// Restore original settings
	w.byteOrder = savedByteOrder
	w.isExplicitVR = savedIsExplicitVR

	return nil
}

// writeDataset writes a dataset (collection of elements).
func (w *Writer) writeDataset(ds *dataset.Dataset) error {
	if ds == nil {
		return nil
	}
	// The walk lengths are only consulted when a sequence or item is encoded
	// with an explicit length; skip the extra full dataset walk otherwise.
	var lengths *walkLengths
	if w.explicitLengthSequences || w.explicitLengthSequenceItems {
		var err error
		lengths, err = w.calculateWalkLengths(ds)
		if err != nil {
			return err
		}
	}
	return w.writeDatasetWithWalk(ds, lengths)
}

// writeElement writes a single DICOM element that has no containing dataset.
func (w *Writer) writeElement(elem element.Element) error {
	return w.writeElementIn(elem, nil)
}

// writeElementIn writes a single DICOM element that belongs to container.
//
// The container supplies native Pixel Data metadata such as Bits Allocated and
// whether the source element was OW or OB. Byte-order conversion itself uses
// the VR unit: OW is always a stream of 16-bit words (PS3.5 6.2), including
// 24- and 32-bit samples, matching fo-dicom DicomReader/DicomWriter.
func (w *Writer) writeElementIn(elem element.Element, container *dataset.Dataset) error {
	if elem == nil {
		return fmt.Errorf("cannot write nil element")
	}
	if err := element.EncodingError(elem); err != nil {
		return fmt.Errorf("cannot write tag %s: string encoding failed: %w", elem.Tag(), err)
	}
	switch elem.(type) {
	case *dataset.Sequence, *element.FragmentSequence, *element.OtherByteFragment, *element.OtherWordFragment:
		return fmt.Errorf("container element %s must be written through Dataset Walk", elem.Tag())
	}

	buf := elem.Buffer()
	if buf == nil {
		buf = buffer.Empty
	}
	valueLength := buf.Size()
	state := resolvePixelDataWrite(elem, container, w.isExplicitVR)
	outputVR := state.outputVR
	swapUnit := state.swapUnit
	sourceByteOrder, sourceByteOrderKnown := element.NumericByteOrder(elem)
	if state.forceLittleEndianData {
		sourceByteOrder = binary.LittleEndian
		sourceByteOrderKnown = true
	}
	targetByteOrder := w.elementByteOrder(elem)
	needsByteSwap := sourceByteOrderKnown && swapUnit > 1 && !sameByteOrder(sourceByteOrder, targetByteOrder)
	// Native OW is a stream of 16-bit words: an odd logical byte count (for
	// example a single 24-bit sample or an odd subword stream) needs one even-
	// length pad. A partial word is rejected unless allowOddOWPad was requested.
	oddOWTail := state.allowOddOWPad && valueLength%2 == 1
	if err := validateATLength(elem.Tag(), outputVR, valueLength); err != nil {
		return err
	}
	if swapUnit > 1 && valueLength%uint32(swapUnit) != 0 && !oddOWTail { //nolint:gosec // swap units are positive and at most 8
		return fmt.Errorf("value length %d for tag %s and VR %s is not divisible by byte-swap unit %d",
			valueLength, elem.Tag(), outputVR, swapUnit)
	}
	if err := validatePixelDataSampleAlignment(elem.Tag(), outputVR, valueLength, state.bitsAllocated); err != nil {
		return err
	}

	// Write tag
	if err := w.writeTag(elem.Tag()); err != nil {
		return fmt.Errorf("failed to write tag %s: %w", elem.Tag(), err)
	}

	// Write VR (if Explicit VR)
	if w.isExplicitVR {
		if err := w.writeVR(outputVR); err != nil {
			return fmt.Errorf("failed to write VR for tag %s: %w", elem.Tag(), err)
		}
	}

	paddedLength := valueLength
	needsPadding := valueLength%2 != 0
	if needsPadding {
		if valueLength == math.MaxUint32 {
			return fmt.Errorf("cannot pad maximum-length value for tag %s", elem.Tag())
		}
		paddedLength++
	}
	// OW is word ordered across the whole stream. When an odd logical length
	// needs a pad, pad before a word swap so the pad belongs to the final word
	// being exchanged: [11 22 33] becomes [22 11 00 33] going to big endian.
	padBeforeSwap := needsPadding && needsByteSwap && state.allowOddOWPad &&
		swapUnit == 2

	// Write length
	if err := w.writeLength(outputVR, paddedLength); err != nil {
		return fmt.Errorf("failed to write length for tag %s: %w", elem.Tag(), err)
	}

	// Write value
	if err := w.writeElementValue(buf, valueLength, paddedLength, swapUnit, needsByteSwap, padBeforeSwap, elem.Tag()); err != nil {
		return err
	}
	if needsPadding && !padBeforeSwap {
		w.header[0] = padByteForVR(outputVR)
		if err := writeAll(w.writer, w.header[:1]); err != nil {
			return fmt.Errorf("failed to write padding for tag %s: %w", elem.Tag(), err)
		}
	}

	return nil
}

// pixelDataWriteState is the local effective encoding for one element write.
// It never mutates the source element.
type pixelDataWriteState struct {
	outputVR              *vr.VR
	bitsAllocated         uint16
	swapUnit              int
	allowOddOWPad         bool
	forceLittleEndianData bool
}

func resolvePixelDataWrite(elem element.Element, container *dataset.Dataset, isExplicitVR bool) pixelDataWriteState {
	elemVR := elem.ValueRepresentation()
	state := pixelDataWriteState{outputVR: elemVR}
	if !tag.PixelData.Equals(elem.Tag()) {
		state.outputVR = effectiveNonPixelVR(elem)
		state.swapUnit = element.ByteSwapUnit(elem, 0)
		return state
	}
	if container != nil {
		state.bitsAllocated = container.TryGetUInt16(tag.BitsAllocated, 0)
	}
	// PS3.5 A.1/A.2/A.4: native Pixel Data with more than 8 bits allocated per
	// sample is OW, even when the element was mistagged OB. Implicit VR has no
	// VR field and implies OW for Pixel Data, including <= 8 bits.
	switch {
	case elemVR != nil && elemVR.Code() == vr.CodeOB && state.bitsAllocated > 8:
		state.outputVR = vr.OW
	case !isExplicitVR && elemVR != nil && (elemVR.Code() == vr.CodeOB || elemVR.Code() == vr.CodeOW):
		state.outputVR = vr.OW
	}
	state.swapUnit = element.ByteSwapUnit(elem, state.bitsAllocated)
	if state.outputVR != nil && state.outputVR.Code() == vr.CodeOW &&
		elemVR != nil && elemVR.Code() == vr.CodeOB {
		// A native OB element promoted to OW follows OW word swap semantics
		// without mutating the element.
		state.swapUnit = vr.OW.ByteSwap()
		if state.bitsAllocated == 1 || state.bitsAllocated == 8 {
			// Valid 1-/8-bit native OB is a logical byte stream with no word
			// order, regardless of the source syntax order recorded on elem.
			state.forceLittleEndianData = true
		}
	}
	state.allowOddOWPad = state.outputVR != nil && state.outputVR.Code() == vr.CodeOW &&
		(state.bitsAllocated == 1 || state.bitsAllocated == 8 || state.bitsAllocated == 24)
	return state
}

// effectiveNonPixelVR returns the VR to emit for a non-Pixel Data element.
// PS3.6 defines Study Description and Series Description as LO; emit that
// locally without mutating the source element or bytes.
func effectiveNonPixelVR(elem element.Element) *vr.VR {
	elemVR := elem.ValueRepresentation()
	if elemVR != nil && elemVR.Code() == vr.CodePN &&
		(tag.StudyDescription.Equals(elem.Tag()) || tag.SeriesDescription.Equals(elem.Tag())) {
		return vr.LO
	}
	return elemVR
}

// validateATLength rejects an AT value that is not a multiple of 4 bytes
// (PS3.5), even though the AT byte-swap unit is 2 bytes.
func validateATLength(elementTag *tag.Tag, outputVR *vr.VR, valueLength uint32) error {
	if outputVR == nil || outputVR.Code() != vr.CodeAT || valueLength%4 == 0 {
		return nil
	}
	return fmt.Errorf("value length %d for tag %s and VR %s is not divisible by unit size %d",
		valueLength, elementTag, outputVR, vr.AT.UnitSize())
}

// validatePixelDataSampleAlignment rejects native OW Pixel Data that does not
// contain whole logical samples. OW byte-order conversion is always 16-bit
// word based, but Bits Allocated determines the sample width used for length
// validation. Odd 24-bit samples are accepted with or without their final
// even-length pad byte, while partial 24/32-bit samples are rejected.
func validatePixelDataSampleAlignment(
	elementTag *tag.Tag,
	outputVR *vr.VR,
	valueLength uint32,
	bitsAllocated uint16,
) error {
	if outputVR == nil || outputVR.Code() != vr.CodeOW || bitsAllocated <= 8 || bitsAllocated%8 != 0 {
		return nil
	}
	sampleWidth := bitsAllocated / 8
	if sampleWidth%2 == 0 {
		if valueLength%uint32(sampleWidth) != 0 { //nolint:gosec // sample widths are small even byte counts
			return fmt.Errorf("native Pixel Data length %d for tag %s does not contain whole %d-bit samples",
				valueLength, elementTag, bitsAllocated)
		}
		return nil
	}
	if sampleWidth == 3 {
		// A 24-bit sample is 3 bytes; an odd logical stream carries one extra
		// even-length pad byte, so valid lengths are 3k or 3k+1 for odd k.
		switch valueLength % 6 {
		case 0, 3, 4:
			return nil
		}
		return fmt.Errorf("native Pixel Data length %d for tag %s does not contain whole %d-bit samples",
			valueLength, elementTag, bitsAllocated)
	}
	return nil
}

// writeElementValue writes the value bytes, converting byte order and padding
// before the swap when a sub-word OW stream goes to big endian.
func (w *Writer) writeElementValue(
	buf buffer.ByteBuffer,
	valueLength, paddedLength uint32,
	swapUnit int,
	needsByteSwap, padBeforeSwap bool,
	elementTag *tag.Tag,
) error {
	if valueLength == 0 {
		return nil
	}
	if needsByteSwap {
		swapBuf := buf
		swapLength := valueLength
		if padBeforeSwap {
			// Pad before the word swap without materializing buf: the composite
			// streams the original buffer followed by one zero byte. The
			// MaxUint32 overflow check happened with paddedLength.
			swapBuf = buffer.NewComposite(buf, buffer.NewMemory([]byte{0}))
			swapLength = paddedLength
		}
		if err := w.writeByteSwappedValue(swapBuf, swapLength, swapUnit); err != nil {
			return fmt.Errorf("failed to convert byte order for tag %s: %w", elementTag, err)
		}
		return nil
	}
	streamLargeValue := !buf.IsMemory()
	if !streamLargeValue && w.largeObjectSize > 0 && valueLength > w.largeObjectSize {
		streamLargeValue = true
	}
	if streamLargeValue {
		written, err := buf.WriteTo(w.writer)
		if err != nil {
			return fmt.Errorf("failed to stream value for tag %s: %w", elementTag, err)
		}
		if written != int64(valueLength) {
			return fmt.Errorf("short write for tag %s: wrote %d bytes, expected %d", elementTag, written, valueLength)
		}
		return nil
	}
	valueBytes := buf.Data()
	if uint32(len(valueBytes)) != valueLength { //nolint:gosec // buffer sizes are uint32 by interface contract
		return fmt.Errorf("buffer size mismatch for tag %s: got %d bytes, expected %d", elementTag, len(valueBytes), valueLength)
	}
	if err := writeAll(w.writer, valueBytes); err != nil {
		return fmt.Errorf("failed to write value for tag %s: %w", elementTag, err)
	}
	return nil
}

// elementByteOrder returns the byte order to materialize for elem. Native Pixel
// Data can target an order different from the dataset when the transfer syntax
// swaps pixel data (GE's private implicit VR big endian).
func (w *Writer) elementByteOrder(elem element.Element) binary.ByteOrder {
	if tag.PixelData.Equals(elem.Tag()) && w.transferSyntax != nil {
		return w.transferSyntax.PixelDataByteOrder()
	}
	return w.byteOrder
}

func sameByteOrder(a, b binary.ByteOrder) bool {
	if a == nil {
		a = binary.LittleEndian
	}
	if b == nil {
		b = binary.LittleEndian
	}
	return a.Uint16(byteOrderProbe[:]) == b.Uint16(byteOrderProbe[:])
}

// byteOrderProbe is the two-byte value sameByteOrder compares through the
// binary.ByteOrder interface. A package-level array keeps it off the heap: a
// per-call slice literal escapes and costs an allocation for every multi-byte
// element written.
var byteOrderProbe = [2]byte{0x01, 0x02}

func (w *Writer) writeByteSwappedValue(buf buffer.ByteBuffer, valueLength uint32, swapUnit int) error {
	const maxChunkSize uint32 = 1024 * 1024

	chunkCapacity := maxChunkSize - maxChunkSize%uint32(swapUnit) //nolint:gosec // swap units are positive
	chunkSize := min(valueLength, chunkCapacity)
	if uint32(len(w.swapScratch)) < chunkSize {
		w.swapScratch = make([]byte, chunkSize)
	}
	chunk := w.swapScratch[:chunkSize]
	for offset := uint32(0); offset < valueLength; {
		count := valueLength - offset
		if count > chunkCapacity {
			count = chunkCapacity
		}
		current := chunk[:count]
		if err := buf.GetByteRange(offset, count, current); err != nil {
			return err
		}
		endian.SwapBytesN(swapUnit, current, len(current))
		if err := writeAll(w.writer, current); err != nil {
			return err
		}
		offset += count
	}
	return nil
}

// padByteForVR returns the pad byte the VR table declares for v. The table is
// the single source of truth: a hand-written string-VR list here could drift
// from vrdef.go and silently pad a text value with 0x00.
func padByteForVR(v *vr.VR) byte {
	return v.PaddingValue()
}

func writeAll(w io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := w.Write(data)
		if err != nil {
			return err
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}

// writeTag writes a DICOM tag (4 bytes).
func (w *Writer) writeTag(t *tag.Tag) error {
	w.byteOrder.PutUint16(w.header[0:2], t.Group())
	w.byteOrder.PutUint16(w.header[2:4], t.Element())
	return writeAll(w.writer, w.header[:4])
}

// writeVR writes the Value Representation (2 bytes).
func (w *Writer) writeVR(v *vr.VR) error {
	vrCode := v.Code()
	if len(vrCode) != 2 {
		return fmt.Errorf("invalid VR code length: %d", len(vrCode))
	}
	w.header[0], w.header[1] = vrCode[0], vrCode[1]
	return writeAll(w.writer, w.header[:2])
}

// writeLength writes the value length field.
func (w *Writer) writeLength(v *vr.VR, length uint32) error {
	if w.isExplicitVR {
		// Check if VR has 16-bit or 32-bit length
		if v.Is16bitLength() {
			// 16-bit length
			if length > 0xFFFF {
				return fmt.Errorf("length %d exceeds maximum for 16-bit VR %s", length, v.Code())
			}
			w.byteOrder.PutUint16(w.header[:2], uint16(length))
			return writeAll(w.writer, w.header[:2])
		}

		// 32-bit length: write 2 reserved bytes first
		w.byteOrder.PutUint16(w.header[:2], 0)
		w.byteOrder.PutUint32(w.header[2:6], length)
		return writeAll(w.writer, w.header[:6])
	}

	// Implicit VR: always 32-bit length
	w.byteOrder.PutUint32(w.header[:4], length)
	return writeAll(w.writer, w.header[:4])
}

// writeUint32 writes one 32-bit value in the configured byte order.
func (w *Writer) writeUint32(value uint32) error {
	w.byteOrder.PutUint32(w.header[:4], value)
	return writeAll(w.writer, w.header[:4])
}

func (w *Writer) currentOffset() uint64 {
	if w.positionWriter == nil {
		return 0
	}
	return w.positionWriter.offset
}

func (w *Writer) observeSequenceItem(sequenceTag *tag.Tag, item *dataset.Dataset) error {
	if w.sequenceItemObserver == nil {
		return nil
	}
	offset := w.currentOffset()
	if err := w.sequenceItemObserver(walk.SequenceItemPosition{
		SequenceTag: sequenceTag,
		Item:        item,
		Offset:      offset,
	}); err != nil {
		return fmt.Errorf("sequence item observer failed for %s at offset %d: %w", sequenceTag, offset, err)
	}
	return nil
}

// byteCountingWriter counts the bytes written through it so the Deflate writer
// can append a trailing NUL when the compressed stream length is odd
// (PS3.5 §A.5).
type byteCountingWriter struct {
	w io.Writer
	n int64
}

func (c *byteCountingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}
