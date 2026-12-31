// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

//revive:disable:var-naming // package name must match public import path (pkg/dicom/parser)
package parser

import (
	"bufio"
	"bytes"
	"compress/flate"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/text/encoding"

	"github.com/cocosip/go-dicom/pkg/dicom/charset"
	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/dict"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/dicom/walk"
	"github.com/cocosip/go-dicom/pkg/io/buffer"
	"github.com/cocosip/go-dicom/pkg/io/endian"
	"github.com/cocosip/go-dicom/pkg/logging"
)

// ReadOption controls how large DICOM elements are read.
type ReadOption int

const (
	// ReadDefault reads all tags normally. Large elements may use lazy loading
	// when the underlying stream is seekable, deferring data reads until accessed.
	ReadDefault ReadOption = iota

	// ReadLargeOnDemand reads small tags immediately but keeps the stream open
	// to read large tags on demand. The stream must stay open.
	ReadLargeOnDemand

	// SkipLargeTags skips reading large tags entirely. The stream can be closed.
	SkipLargeTags

	// ReadAll forces eager loading of all elements including large ones.
	// LazyByteBuffer is never created; all data is loaded into memory during parsing.
	ReadAll

	// maxSequenceItems is the maximum number of items (fragments or sequence items)
	// allowed in an undefined-length sequence or fragment sequence. This prevents
	// infinite loops on malformed data missing the delimitation item.
	maxSequenceItems = 100000

	// defaultMaxSequenceDepth is the default maximum nesting depth for sequences.
	// It bounds recursion on malformed or maliciously deep sequences.
	defaultMaxSequenceDepth = 100

	// maxHardElementSize is an absolute ceiling on a single element value length,
	// applied even when the caller disables WithMaxElementSize, so a declared
	// length cannot drive an unbounded allocation.
	maxHardElementSize uint32 = 1 << 31
)

// FileFormat represents the structure of a DICOM file.
type FileFormat int

const (
	// FormatUnknown indicates the parser could not determine the file format.
	FormatUnknown FileFormat = iota

	// FormatDICOM3 is a valid DICOM file with preamble and file meta info.
	FormatDICOM3

	// FormatDICOM3NoPreamble is a DICOM file without preamble but with file meta info.
	FormatDICOM3NoPreamble

	// FormatDICOM3NoFileMetaInfo is a DICOM file without preamble or file meta info.
	FormatDICOM3NoFileMetaInfo

	// FormatACRNEMA1 is reserved for an ACR-NEMA 1.0 file.
	//
	// Note: this parser does not detect ACR-NEMA. Such a file has no "DICM"
	// prefix and no File Meta Information, so it is reported as
	// FormatDICOM3NoFileMetaInfo and read as Implicit VR Little Endian, which
	// covers the parts of the retired format that share the DICOM encoding. The
	// value is retained so callers that switch on every format keep compiling.
	FormatACRNEMA1

	// FormatACRNEMA2 is reserved for an ACR-NEMA 2.0 file.
	//
	// Note: see FormatACRNEMA1; it is never produced by this parser.
	FormatACRNEMA2
)

// String returns the string representation of FileFormat.
func (f FileFormat) String() string {
	switch f {
	case FormatDICOM3:
		return "DICOM3"
	case FormatDICOM3NoPreamble:
		return "DICOM3NoPreamble"
	case FormatDICOM3NoFileMetaInfo:
		return "DICOM3NoFileMetaInfo"
	case FormatACRNEMA1:
		return "ACRNEMA1"
	case FormatACRNEMA2:
		return "ACRNEMA2"
	default:
		return "Unknown"
	}
}

// ParseResult represents the result of parsing a DICOM file.
//
// It contains both the File Meta Information (Group 0002) and the main Dataset.
// This structure mimics fo-dicom's DicomFile concept.
type ParseResult struct {
	// FileMetaInformation contains Group 0002 elements with convenience accessors.
	// These elements describe the file format and transfer syntax.
	// Always encoded as Explicit VR Little Endian.
	// Use FileMetaInformationDataset() if you need raw dataset access.
	FileMetaInformation *dataset.FileMetaInformation

	// Dataset contains the main DICOM data elements.
	// Encoding depends on the Transfer Syntax specified in FileMetaInformation.
	Dataset *dataset.Dataset

	// TransferSyntax specifies how the dataset is encoded.
	TransferSyntax *transfer.Syntax

	// Format indicates the detected DICOM file format.
	Format FileFormat

	// IsPartial indicates whether parsing ended prematurely
	// (e.g., due to stop criterion or error recovery).
	IsPartial bool
}

// FileMetaInformationDataset returns the underlying dataset of FileMetaInformation.
// This is a convenience method for accessing the raw dataset.
func (pr *ParseResult) FileMetaInformationDataset() *dataset.Dataset {
	if pr.FileMetaInformation == nil {
		return nil
	}
	return pr.FileMetaInformation.Dataset()
}

// parseContext holds the state during DICOM file parsing.
// This is internal and not exposed to users.
type parseContext struct {
	reader         io.Reader
	byteOrder      binary.ByteOrder
	isExplicitVR   bool
	transferSyntax *transfer.Syntax
	dictionary     *dict.Dictionary
	textEncoding   encoding.Encoding
	textEncodings  []encoding.Encoding

	// firstDatasetTagRaw holds the first tag read that doesn't belong to Group 0002.
	// Raw bytes are preserved because dataset byte order is only known after reading Transfer Syntax.
	firstDatasetTagRaw [4]byte
	hasFirstDatasetTag bool

	// Header scratch buffers. The parser is single-threaded, so reading a tag,
	// VR or length into these fields avoids a heap allocation per element
	// (slices of local arrays escape through the io.Reader interface).
	tagRaw [4]byte
	vrRaw  [2]byte
	lenRaw [4]byte

	// Context for cancellation. Checked before blocking reads.
	ctx context.Context

	// Configuration options
	maxElementSize         uint32           // Maximum element size to read (default 500MB, 0 = unlimited)
	stopAtTag              *tag.Tag         // Stop parsing when this tag is reached
	stopBeforePixelData    bool             // Stop before pixel values at any dataset depth
	readOption             ReadOption       // How to handle large elements
	largeObjectSize        uint32           // Size threshold for "large" objects (default 64KB)
	assumedTransferSyntax  *transfer.Syntax // Transfer syntax to use for raw datasets without file meta
	transferSyntaxRegistry *transfer.Registry
	sequenceItemObserver   walk.SequenceItemObserver
	position               *readerPosition

	// Recursion guard for nested sequences (SQ and undefined-length UN items).
	maxSequenceDepth int
	sequenceDepth    int

	// strictVR makes an unrecognized explicit VR code abort parsing. When false
	// (the default) unknown VR codes are tolerated and treated as UN.
	strictVR bool

	// File format detection
	detectedFormat FileFormat
	isPartial      bool

	// For lazy loading support
	seekableReader io.ReadSeeker // Set if reader is seekable (for lazy loading)
	file           *os.File      // Set if reader is a file (for FileByteBuffer)
	lazyReadMu     sync.Mutex    // Serializes seek/read operations for lazy loaders on shared readers
	datasetCloser  io.Closer     // Closes any wrapper reader created for the dataset stream
	boundedReaders []*io.LimitedReader

	// bufferedReader buffers the sequential read path. Seekable streams are
	// buffered too (rather than left unbuffered) because DICOM parsing issues
	// small reads for every tag, VR and length; lazy loading seeks the
	// underlying reader directly and re-syncs this buffer. It is nil for
	// non-seekable streams, which already read through a bufio.Reader.
	bufferedReader *bufio.Reader

	// streamSize/streamSizeKnown cache the total length of the seekable stream.
	// A lazy value whose declared length runs past the end of the stream must be
	// rejected while parsing: skipping over it leaves a buffer that can never be
	// filled, which would otherwise surface only as silently missing data.
	streamSize      int64
	streamSizeKnown bool
	// streamSizeUnavailable caches that the source cannot report its length, so
	// the probe is attempted once rather than once per value.
	streamSizeUnavailable bool

	// strictDuplicates makes a repeated tag in one dataset abort parsing.
	// Off by default: a later occurrence replaces the earlier one, which keeps
	// one non-conformant element from making an otherwise readable file
	// unreadable.
	strictDuplicates bool

	// validateVM checks each parsed element against the dictionary value
	// multiplicity. Off by default because real-world files routinely violate
	// Type rules that the dictionary describes.
	validateVM bool

	// convertWrongLengthToUN reinterprets fixed-width numeric and Other values
	// whose byte length is not a whole multiple of their value unit as UN,
	// preserving the raw wire bytes. On by default for compatibility with
	// non-conformant files; WithConvertWrongLengthToUN(false) restores strict
	// rejection. File Meta (0002) and DIMSE command (0000) groups are always
	// strict and never converted.
	convertWrongLengthToUN bool

	// implicitUNRoots records the root sequences decoded from undefined-length
	// UN elements in an explicit-VR dataset. Their contents are Implicit VR
	// Little Endian (PS3.5 6.2.2) and are normalized after parsing, while the
	// ordinary implicit-VR normalization pass is skipped for explicit datasets.
	implicitUNRoots map[*dataset.Sequence]struct{}
}

// parseReadBufferSize is the read buffer used for the sequential parse path.
const parseReadBufferSize = 64 * 1024

// logComponent labels every record this package emits.
const logComponent = "dicom.parser"

// parseReaderPool reuses the 64 KiB parse buffer across Parse calls. The
// buffer is dropped with Reset(nil) before reuse so it never pins a source.
var parseReaderPool = sync.Pool{
	New: func() any {
		return bufio.NewReaderSize(nil, parseReadBufferSize)
	},
}

func releaseParseReader(br *bufio.Reader) {
	br.Reset(nil)
	parseReaderPool.Put(br)
}

type privateCreatorScope map[uint32]*tag.PrivateCreator

// Option is a functional option for configuring the parser.
type Option func(*parseContext)

// WithMaxElementSize caps the size of an element value that is read into
// memory. A value skipped with SkipLargeTags or referenced lazily by
// ReadLargeOnDemand/ReadDefault holds no bytes in memory, so it is not limited;
// the 32-bit element length of DICOM is the only bound there. 0 disables the cap
// for eager reads too, but an element value is still never larger than 2 GiB in
// one allocation.
func WithMaxElementSize(size uint32) Option {
	return func(ctx *parseContext) {
		ctx.maxElementSize = size
	}
}

// WithStopAtTag sets a tag to stop parsing at.
// Parsing will stop when this tag is encountered.
func WithStopAtTag(t *tag.Tag) Option {
	return func(ctx *parseContext) {
		ctx.stopAtTag = t
	}
}

// WithStopBeforePixelData stops parsing before Pixel Data, Float Pixel Data,
// Double Float Pixel Data, or retired variable-group Pixel Data is read at any
// Dataset depth. The returned ParseResult is marked partial.
func WithStopBeforePixelData() Option {
	return func(ctx *parseContext) {
		ctx.stopBeforePixelData = true
	}
}

// WithDictionary sets the DICOM dictionary for implicit VR lookup.
// Required when parsing files with Implicit VR transfer syntax.
func WithDictionary(d *dict.Dictionary) Option {
	return func(ctx *parseContext) {
		ctx.dictionary = d
	}
}

// WithReadOption sets how large elements should be handled during parsing.
//
// Options:
//   - ReadDefault: Read all elements, using lazy loading for large ones when possible
//   - ReadLargeOnDemand: Read large elements on demand (stream must stay open)
//   - SkipLargeTags: Skip large elements entirely
//   - ReadAll: Force eager loading of all elements (no lazy buffers)
func WithReadOption(opt ReadOption) Option {
	return func(ctx *parseContext) {
		ctx.readOption = opt
	}
}

// WithLargeObjectSize sets the threshold for what constitutes a "large" object.
// Elements larger than this size are subject to the ReadOption behavior.
// Default is 64KB (65536 bytes). Set to 0 to use the default.
func WithLargeObjectSize(size uint32) Option {
	return func(ctx *parseContext) {
		ctx.largeObjectSize = size
	}
}

// WithAssumedTransferSyntax sets the transfer syntax for raw datasets that do not contain file meta information.
func WithAssumedTransferSyntax(ts *transfer.Syntax) Option {
	return func(ctx *parseContext) {
		ctx.assumedTransferSyntax = ts
	}
}

// WithFallbackEncodings sets encodings used for string values when the
// dataset does not contain Specific Character Set. An explicit declaration
// in the dataset always takes precedence.
func WithFallbackEncodings(encodings ...encoding.Encoding) Option {
	return func(ctx *parseContext) {
		if len(encodings) == 0 {
			ctx.textEncodings = []encoding.Encoding{charset.Default}
			ctx.textEncoding = charset.Default
			return
		}
		ctx.textEncodings = append([]encoding.Encoding(nil), encodings...)
		if ctx.textEncodings[0] == nil {
			ctx.textEncodings[0] = charset.Default
		}
		ctx.textEncoding = ctx.textEncodings[0]
	}
}

// WithTransferSyntaxRegistry sets the isolated registry used to resolve the
// Transfer Syntax UID from File Meta Information.
func WithTransferSyntaxRegistry(registry *transfer.Registry) Option {
	return func(ctx *parseContext) {
		ctx.transferSyntaxRegistry = registry
	}
}

// WithContext sets the context for cancellation during parsing.
// The context is checked before each blocking read operation. If the context
// is cancelled, the parse is aborted with the context error.
// Defaults to context.Background() if not set.
func WithContext(parent context.Context) Option {
	return func(ctx *parseContext) {
		if parent == nil {
			parent = context.Background()
		}
		ctx.ctx = parent
	}
}

// WithMaxSequenceDepth sets the maximum nesting depth for sequences.
// Parsing fails when a sequence is nested deeper than this limit.
// Defaults to 100. A non-positive value keeps the default.
func WithMaxSequenceDepth(depth int) Option {
	return func(ctx *parseContext) {
		if depth > 0 {
			ctx.maxSequenceDepth = depth
		}
	}
}

// WithStrictVR controls how an unrecognized explicit VR code is handled.
// When strict is false (the default), unknown VR codes are tolerated and the
// element is read as UN so a single bad element does not abort the whole file.
// When strict is true, parsing fails.
func WithStrictVR(strict bool) Option {
	return func(ctx *parseContext) {
		ctx.strictVR = strict
	}
}

// WithStrictDuplicates controls how a tag that appears more than once in one
// dataset is handled. When strict is false (the default) the last occurrence
// wins and a warning is logged, matching common DICOM reader behaviour. When
// strict is true, parsing fails on the duplicate.
func WithStrictDuplicates(strict bool) Option {
	return func(ctx *parseContext) {
		ctx.strictDuplicates = strict
	}
}

// WithVMValidation checks every parsed element against the dictionary value
// multiplicity and fails parsing on the first violation. It is off by default
// because real-world files routinely carry values that violate Type rules.
func WithVMValidation(validate bool) Option {
	return func(ctx *parseContext) {
		ctx.validateVM = validate
	}
}

// WithConvertWrongLengthToUN reinterprets fixed-width numeric and Other values
// (AT, US, SS, UL, SL, FL, FD, SV, UV, OD, OF, OL, OV) whose byte length is not
// a whole multiple of their value unit as UN, preserving the raw wire bytes and
// recording the original VR through Unknown.WrongLengthVR. It is on by default
// so non-conformant files remain readable; pass false to keep strict rejection.
// File Meta (0002) and DIMSE command (0000) groups are never converted.
func WithConvertWrongLengthToUN(convert bool) Option {
	return func(ctx *parseContext) {
		ctx.convertWrongLengthToUN = convert
	}
}

// newParseContext creates a new parse context with the given options.
func newParseContext(opts ...Option) *parseContext {
	ctx := &parseContext{
		ctx:                    context.Background(),
		byteOrder:              binary.LittleEndian,
		isExplicitVR:           true,
		textEncoding:           charset.Default,
		textEncodings:          []encoding.Encoding{charset.Default},
		readOption:             ReadDefault,
		largeObjectSize:        65536,     // Default 64KB
		maxElementSize:         524288000, // Default 500MB (prevent runaway allocation)
		maxSequenceDepth:       defaultMaxSequenceDepth,
		detectedFormat:         FormatUnknown,
		transferSyntaxRegistry: transfer.NewRegistry(),
		convertWrongLengthToUN: true,
	}
	for _, opt := range opts {
		opt(ctx)
	}
	// If largeObjectSize is explicitly set to 0, use default
	if ctx.largeObjectSize == 0 {
		ctx.largeObjectSize = 65536
	}
	return ctx
}

// ctxReader wraps an io.Reader to check context cancellation before every read.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

type ctxReadSeeker struct {
	ctx context.Context
	rs  io.ReadSeeker
}

type readerPosition struct {
	offset uint64
}

type positionReader struct {
	r        io.Reader
	position *readerPosition
}

func (r *positionReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	r.position.offset += uint64(n) // #nosec G115 -- Read never returns a negative count
	return n, err
}

func (c *ctxReadSeeker) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.rs.Read(p)
}

func (c *ctxReadSeeker) Seek(offset int64, whence int) (int64, error) {
	return c.rs.Seek(offset, whence)
}

// Parse parses a DICOM file from the reader.
// This is the main entry point for reading DICOM files.
//
// Use WithContext to provide a context for cancellation:
//
//	result, err := parser.Parse(reader,
//	    parser.WithContext(ctx),
//	    parser.WithReadOption(parser.SkipLargeTags),
//	)
//
// Returns a ParseResult containing:
//   - FileMetaInformation: Group 0002 elements
//   - Dataset: Main DICOM data
//   - TransferSyntax: How the dataset is encoded
//   - Format: Detected file format
//   - IsPartial: Whether parsing stopped early
func Parse(r io.Reader, opts ...Option) (result *ParseResult, err error) {
	pctx := newParseContext(opts...)
	logDebug := logging.Enabled(pctx.ctx, slog.LevelDebug)
	logError := logging.Enabled(pctx.ctx, slog.LevelError)
	var started time.Time
	if logDebug || logError {
		started = time.Now()
	}
	result, err = pctx.parse(r)
	if err != nil {
		if logError && logging.Enabled(pctx.ctx, slog.LevelError) {
			logging.Emit(pctx.ctx, logging.Record{
				Level: slog.LevelError, Component: logComponent, Event: "parse_failed", Message: "DICOM parse failed",
				Attrs: []slog.Attr{
					slog.String("failure_stage", "parse"),
					slog.String("error_type", fmt.Sprintf("%T", err)),
					slog.Duration("duration", time.Since(started)),
				},
			})
		}
		return nil, err
	}

	if logDebug && logging.Enabled(pctx.ctx, slog.LevelDebug) {
		logging.Emit(pctx.ctx, logging.Record{
			Level: slog.LevelDebug, Component: logComponent, Event: "parse_completed", Message: "DICOM parse completed",
			Attrs: []slog.Attr{
				slog.String("format", result.Format.String()),
				slog.String("transfer_syntax", result.TransferSyntax.UID().UID()),
				slog.Int("element_count", result.Dataset.Count()),
				slog.Bool("partial", result.IsPartial),
				slog.Duration("duration", time.Since(started)),
			},
		})
	}
	return result, nil
}

// parse is the internal parsing implementation.
func (p *parseContext) parse(r io.Reader) (*ParseResult, error) {
	p.detectedFormat = FormatUnknown
	p.implicitUNRoots = nil

	// Set up the read path. Seekable readers get a buffered wrapper so the
	// per-tag/per-VR/per-length reads do not each become a syscall; lazy
	// skipping below re-synchronizes that buffer with the underlying reader.
	// Partial-read options expose the underlying stream position, so those
	// paths stay unbuffered to avoid prefetching past the stop point.
	if rs, ok := r.(io.ReadSeeker); ok {
		p.seekableReader = p.contextAwareReadSeeker(rs)
		if p.stopBeforePixelData || p.stopAtTag != nil {
			p.reader = p.seekableReader
		} else {
			br := parseReaderPool.Get().(*bufio.Reader)
			br.Reset(p.seekableReader)
			p.bufferedReader = br
			p.reader = br
			// Leave a caller-supplied seekable reader at the logical end of the
			// parsed data rather than up to one buffer ahead.
			defer releaseParseReader(br)
			defer p.rewindBuffered()
		}
	} else {
		// Wrap reader with context cancellation support so every Read checks
		// ctx.Err(). Buffer non-seekable readers to cut per-field Read syscalls.
		br := parseReaderPool.Get().(*bufio.Reader)
		br.Reset(&ctxReader{ctx: p.ctx, r: r})
		p.reader = br
		defer releaseParseReader(br)
	}

	// Check if reader is an *os.File (for FileByteBuffer)
	if f, ok := r.(*os.File); ok {
		p.file = f
	}

	// Detect preamble and position the stream at the first element.
	if err := p.detectFormatAndPrepareReader(); err != nil {
		return nil, fmt.Errorf("failed to detect file format: %w", err)
	}
	if p.sequenceItemObserver != nil {
		p.startPositionTracking()
	}

	// Read File Meta Information (Group 0002)
	// This is always Explicit VR Little Endian
	p.byteOrder = binary.LittleEndian
	p.isExplicitVR = true

	metaDS, err := p.readFileMetaInformation()
	if err != nil {
		return nil, fmt.Errorf("failed to read file meta information: %w", err)
	}

	// Get Transfer Syntax from meta information
	if err := p.setTransferSyntax(metaDS); err != nil {
		return nil, fmt.Errorf("failed to set transfer syntax: %w", err)
	}
	if p.datasetCloser != nil {
		defer func() { _ = p.datasetCloser.Close() }()
	}

	// Read main dataset with detected transfer syntax
	mainDS, err := p.readDataset()
	if err != nil {
		return nil, fmt.Errorf("failed to read dataset: %w", err)
	}
	mainDS.SetInternalTransferSyntax(p.transferSyntax)

	// Wrap metaDS in FileMetaInformation for convenience
	fmi := dataset.NewFileMetaInformationFromDataset(metaDS)

	return &ParseResult{
		FileMetaInformation: fmi,
		Dataset:             mainDS,
		TransferSyntax:      p.transferSyntax,
		Format:              p.detectedFormat,
		IsPartial:           p.isPartial,
	}, nil
}

func (p *parseContext) startPositionTracking() {
	position := &readerPosition{}
	if p.detectedFormat == FormatDICOM3 {
		position.offset = 132
	}

	// Track positions above the buffered reader: it reports how many bytes the
	// parser has consumed, not how far the underlying file has been read ahead.
	p.reader = &positionReader{r: p.reader, position: position}
	p.position = position
}

func (p *parseContext) currentPosition() uint64 {
	if p.position == nil {
		return 0
	}
	return p.position.offset
}

func (p *parseContext) contextAwareReader(r io.Reader) io.Reader {
	if rs, ok := r.(io.ReadSeeker); ok {
		return p.contextAwareReadSeeker(rs)
	}
	// Buffer non-seekable readers to cut per-field Read syscalls. The seekable
	// path is left unbuffered so lazy-loading seeks keep their exact semantics.
	return bufio.NewReader(&ctxReader{ctx: p.ctx, r: r})
}

func (p *parseContext) contextAwareReadSeeker(rs io.ReadSeeker) io.ReadSeeker {
	return &ctxReadSeeker{ctx: p.ctx, rs: rs}
}

// ParseFile parses a DICOM file from a file path.
func ParseFile(path string, opts ...Option) (*ParseResult, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("failed to open file: %w", err)
	}
	defer func() { _ = file.Close() }()

	return Parse(file, opts...)
}

// detectFormatAndPrepareReader detects whether the stream starts with a DICOM preamble
// and makes sure p.reader is positioned at the first data element.
func (p *parseContext) detectFormatAndPrepareReader() error {
	header := make([]byte, 132)
	n, err := io.ReadFull(p.reader, header)
	if err == nil {
		if string(header[128:132]) == "DICM" {
			p.detectedFormat = FormatDICOM3
			return nil
		}

		// Full header was read but no DICM prefix: treat as no-preamble stream.
		if err := p.restoreReaderToStart(header[:n]); err != nil {
			return err
		}
		p.detectedFormat = FormatDICOM3NoPreamble
		return nil
	}

	if err != io.EOF && err != io.ErrUnexpectedEOF {
		return err
	}

	if n == 0 {
		return io.ErrUnexpectedEOF
	}

	// Short streams can still be valid no-preamble datasets.
	if err := p.restoreReaderToStart(header[:n]); err != nil {
		return err
	}
	p.detectedFormat = FormatDICOM3NoPreamble
	return nil
}

// restoreReaderToStart restores reader position after probing the header.
// For seekable readers we seek back, otherwise we prepend the consumed bytes.
func (p *parseContext) restoreReaderToStart(consumed []byte) error {
	if p.seekableReader != nil {
		if p.bufferedReader != nil {
			// The probe read through the buffered reader; drop whatever it
			// prefetched so the buffer matches the rewound position.
			if _, err := p.seekableReader.Seek(0, io.SeekStart); err != nil {
				return fmt.Errorf("failed to seek reader back to start: %w", err)
			}
			p.bufferedReader.Reset(p.seekableReader)
			return nil
		}
		if _, err := p.seekableReader.Seek(0, io.SeekStart); err != nil {
			return fmt.Errorf("failed to seek reader back to start: %w", err)
		}
		p.reader = p.seekableReader
		return nil
	}

	p.reader = io.MultiReader(bytes.NewReader(consumed), p.reader)
	return nil
}

// rewindBuffered returns prefetched bytes to a seekable source so a
// caller-supplied reader is left at the logical end of the parsed data.
func (p *parseContext) rewindBuffered() {
	if p.bufferedReader == nil || p.seekableReader == nil {
		return
	}
	if buffered := p.bufferedReader.Buffered(); buffered > 0 {
		if _, err := p.seekableReader.Seek(-int64(buffered), io.SeekCurrent); err != nil {
			return
		}
		p.bufferedReader.Reset(p.seekableReader)
	}
}

// logicalPosition returns the offset of the next byte the parser will consume,
// compensating for bytes the buffered reader has prefetched from a seekable
// source.
func (p *parseContext) logicalPosition() (int64, error) {
	position, err := p.seekableReader.Seek(0, io.SeekCurrent)
	if err != nil {
		return 0, err
	}
	if p.bufferedReader != nil {
		position -= int64(p.bufferedReader.Buffered())
	}
	return position, nil
}

// skipRead advances the reader past length bytes without returning them. Lazy
// element loading uses it so the buffered reader and the underlying seekable
// reader stay in sync (a raw Seek on the underlying stream would leave prefetched
// bytes to be read twice).
func (p *parseContext) skipRead(length uint32) error {
	// The buffered branch manipulates the underlying seekable reader, so it only
	// applies while that reader exists. A deflated dataset replaces the reader
	// with a decompressor and clears the seekable reader; the buffered field is
	// cleared with it, and this guard keeps a stale one from seeking a nil
	// reader or discarding inside the decompression stream.
	if p.bufferedReader != nil && p.seekableReader != nil {
		n := int64(length)
		buffered := int64(p.bufferedReader.Buffered())
		if n <= buffered {
			if _, err := p.bufferedReader.Discard(int(n)); err != nil {
				return err
			}
		} else {
			if _, err := p.bufferedReader.Discard(int(buffered)); err != nil {
				return err
			}
			if _, err := p.seekableReader.Seek(n-buffered, io.SeekCurrent); err != nil {
				return err
			}
			p.bufferedReader.Reset(p.seekableReader)
		}
		// The discard/seek bypasses the position-tracking reader, so account
		// for the skipped bytes explicitly.
		if p.position != nil {
			p.position.offset += uint64(length) // #nosec G115 -- length is non-negative
		}
		// Discard and Seek bypass the *io.LimitedReader chain (the buffered
		// reader reads the seekable source directly), so the skipped bytes must
		// be deducted from every enclosing bound here. The io.CopyN branch below
		// reads through that chain, which already decrements each enclosing N,
		// so deducting again would make bounded item loops exit early and parse
		// the remainder as elements of the parent dataset.
		p.consumeBounded(length)
	} else if _, err := io.CopyN(io.Discard, p.reader, int64(length)); err != nil {
		return err
	}
	return nil
}

// readPreamble reads and validates the 128-byte preamble and DICM prefix.
func (p *parseContext) readPreamble() error {
	// Read 128-byte preamble (usually all zeros, but can be anything)
	preamble := make([]byte, 128)
	if _, err := io.ReadFull(p.reader, preamble); err != nil {
		return fmt.Errorf("failed to read preamble: %w", err)
	}

	// Read DICM prefix
	prefix := make([]byte, 4)
	if _, err := io.ReadFull(p.reader, prefix); err != nil {
		return fmt.Errorf("failed to read DICM prefix: %w", err)
	}

	if string(prefix) != "DICM" {
		return fmt.Errorf("invalid DICM prefix: got %q, want \"DICM\"", prefix)
	}

	return nil
}

// readFileMetaInformation reads Group 0002 elements (File Meta Information).
func (p *parseContext) readFileMetaInformation() (*dataset.Dataset, error) {
	ds := dataset.New()
	ds.SetAutoValidate(false)
	defer ds.SetAutoValidate(true)

	// metaBound tracks how many more bytes of Group 0002 the declared
	// FileMetaInformationGroupLength (0002,0000) says remain, or -1 when the
	// length is unknown. A valid bound keeps a deflated dataset from being
	// mis-read as Group 0002 elements (PS3.5 §7.1), but a wrong bound must not
	// truncate the meta group: see readMetaTag.
	var metaBound int64 = -1
	metaDeflated := false

	// Read elements until we leave Group 0002.
	for {
		t, nextBound, done, err := p.readMetaTag(metaBound, metaDeflated, ds.Count())
		if err != nil {
			return nil, err
		}
		if done {
			break
		}
		metaBound = nextBound

		// Now read the VR, length, and value
		// We inline the readElement logic here to avoid re-reading the tag
		vrValue, err := p.readVR(t)
		if err != nil {
			return nil, fmt.Errorf("failed to read VR for tag %s: %w", t, err)
		}

		length, err := p.readLength(vrValue)
		if err != nil {
			return nil, fmt.Errorf("failed to read length for tag %s: %w", t, err)
		}

		// Check max element size
		if p.maxElementSize > 0 && length > p.maxElementSize {
			return nil, fmt.Errorf("element size %d exceeds maximum %d for tag %s", length, p.maxElementSize, t)
		}
		// Hard ceiling prevents an unbounded make() when WithMaxElementSize was
		// disabled (0 == unlimited) but a malformed length was declared.
		if length > maxHardElementSize {
			return nil, fmt.Errorf("element %s value length %d exceeds hard limit %d", t, length, maxHardElementSize)
		}

		// Read value data (without pre-allocating the declared length up front).
		data, err := p.readValueData(length)
		if err != nil {
			return nil, fmt.Errorf("failed to read value data for tag %s: %w", t, err)
		}

		// Account for this element's bytes against the declared meta group
		// length. The GroupLength element itself declares the count of
		// following bytes, so it is not subtracted.
		elemBytes := int64(4 + 2) // tag + VR
		if vrValue.Is16bitLength() {
			elemBytes += 2
		} else {
			elemBytes += 6
		}
		elemBytes += int64(length)
		if t.Group() == 0x0002 && t.Element() == 0x0000 && len(data) == 4 {
			if declared := int64(binary.LittleEndian.Uint32(data)); declared > 0 {
				metaBound = declared
			} else {
				metaBound = -1
			}
		} else if metaBound > 0 {
			metaBound -= elemBytes
			if metaBound < 0 {
				metaBound = 0
			}
		}
		// Track whether the declared transfer syntax compresses the dataset, so
		// the end of the meta group can be trusted without peeking.
		if t.Group() == 0x0002 && t.Element() == 0x0010 {
			metaDeflated = strings.TrimRight(string(data), "\x00 ") == transfer.DeflatedExplicitVRLittleEndian.UID().UID()
		}

		// Create element based on VR
		buf := buffer.NewMemory(data)
		elem, err := p.createElement(t, vrValue, buf)
		if err != nil {
			return nil, err
		}

		if err := ds.Add(elem); err != nil {
			return nil, fmt.Errorf("failed to add element %s to dataset: %w", t, err)
		}
		p.updateTextEncoding(elem)
	}
	return ds, nil
}

// readMetaTag reads the tag of the next File Meta Information element.
//
// bound is the remaining byte count declared by (0002,0000), or -1 when it is
// unknown. A zero or understated bound must not truncate the meta group: when
// it is exhausted the next tag is validated, and if it is still (0002,xxxx) the
// meta group is scanned by tag group instead. A zero bound carries no
// information at all, so scanning starts immediately. done reports that the
// group has ended; the first dataset tag, if any, is recorded so the dataset
// parser can re-decode it with the dataset byte order.
func (p *parseContext) readMetaTag(bound int64, deflated bool, metaElements int) (next *tag.Tag, nextBound int64, done bool, err error) {
	if bound > 0 {
		next, raw, readErr := p.readTagWithRaw()
		if readErr == io.EOF {
			return nil, 0, true, nil
		}
		if readErr != nil {
			return nil, 0, false, readErr
		}
		if next.Group() != 0x0002 {
			p.saveFirstDatasetTag(raw, metaElements)
			return nil, 0, true, nil
		}
		return next, bound, false, nil
	}

	// A deflated stream starts immediately after the meta group (PS3.5 §7.1),
	// so it is not safe to decode its first bytes as a tag: stop at the end of
	// the meta group even though the declared length was exhausted.
	if bound == 0 && deflated {
		return nil, 0, true, nil
	}
	next, raw, readErr := p.readTagWithRaw()
	if readErr == io.EOF {
		return nil, 0, true, nil
	}
	if readErr != nil {
		return nil, 0, false, readErr
	}
	if next.Group() != 0x0002 {
		p.saveFirstDatasetTag(raw, metaElements)
		return nil, 0, true, nil
	}
	// The declared length was wrong (zero or understated); scan by group.
	return next, -1, false, nil
}

// saveFirstDatasetTag records the first non-meta tag so the dataset parser can
// re-decode it with the dataset byte order.
func (p *parseContext) saveFirstDatasetTag(raw [4]byte, metaElements int) {
	p.firstDatasetTagRaw = raw
	p.hasFirstDatasetTag = true
	if metaElements == 0 && (p.detectedFormat == FormatDICOM3 || p.detectedFormat == FormatDICOM3NoPreamble || p.detectedFormat == FormatUnknown) {
		p.detectedFormat = FormatDICOM3NoFileMetaInfo
	}
}

// implicitVRDependentTags lists tags whose US/SS choice depends on Pixel
// Representation (PS3.5 Table 6.2-1). It is read-only and shared by parses.
var implicitVRDependentTags = map[uint32]bool{
	tag.SmallestValidPixelValueRETIRED.ToUint32():        true,
	tag.LargestValidPixelValueRETIRED.ToUint32():         true,
	tag.SmallestImagePixelValue.ToUint32():               true,
	tag.LargestImagePixelValue.ToUint32():                true,
	tag.SmallestPixelValueInSeries.ToUint32():            true,
	tag.LargestPixelValueInSeries.ToUint32():             true,
	tag.SmallestImagePixelValueInPlaneRETIRED.ToUint32(): true,
	tag.LargestImagePixelValueInPlaneRETIRED.ToUint32():  true,
	tag.PixelPaddingValue.ToUint32():                     true,
	tag.PixelPaddingRangeLimit.ToUint32():                true,
	// LUT / palette descriptors: the first mapped value is US or SS depending
	// on Pixel Representation (PS3.5 Table 6.2-1).
	tag.LUTDescriptor.ToUint32():                                      true,
	tag.GrayLookupTableDescriptorRETIRED.ToUint32():                   true,
	tag.RedPaletteColorLookupTableDescriptor.ToUint32():               true,
	tag.GreenPaletteColorLookupTableDescriptor.ToUint32():             true,
	tag.BluePaletteColorLookupTableDescriptor.ToUint32():              true,
	tag.LargeRedPaletteColorLookupTableDescriptorRETIRED.ToUint32():   true,
	tag.LargeGreenPaletteColorLookupTableDescriptorRETIRED.ToUint32(): true,
	tag.LargeBluePaletteColorLookupTableDescriptorRETIRED.ToUint32():  true,
	// Real World Value and Histogram mapped values are likewise US or SS.
	tag.RealWorldValueFirstValueMapped.ToUint32(): true,
	tag.RealWorldValueLastValueMapped.ToUint32():  true,
	tag.HistogramFirstBinValue.ToUint32():         true,
	tag.HistogramLastBinValue.ToUint32():          true,
	// Further PS3.5 Table 6.2-1 attributes whose VR depends on Pixel
	// Representation and that are registered as US or SS.
	tag.ZeroVelocityPixelValue.ToUint32():     true,
	tag.MappedPixelValue.ToUint32():           true,
	tag.PerimeterValueRETIRED.ToUint32():      true,
	tag.GrayLookupTableDataRETIRED.ToUint32(): true,
}

// normalizeImplicitVR resolves dictionary entries whose US/SS choice depends
// on Pixel Representation. The value may appear before or after the
// dependent element, so this runs after the dataset has been read.
func (p *parseContext) normalizeImplicitVR(ds *dataset.Dataset) error {
	if ds == nil {
		return nil
	}
	if p.isExplicitVR && len(p.implicitUNRoots) == 0 {
		return nil
	}
	dictionary := p.dictionary
	if dictionary == nil {
		dictionary = dict.Default()
	}
	if p.isExplicitVR {
		return p.normalizeImplicitVRDataset(ds, nil, implicitVRDependentTags, dictionary, false, binary.LittleEndian)
	}
	return p.normalizeImplicitVRDataset(ds, nil, implicitVRDependentTags, dictionary, true, p.byteOrder)
}

func (p *parseContext) normalizeImplicitVRDataset(
	ds *dataset.Dataset,
	inherited *uint16,
	dependentTags map[uint32]bool,
	dictionary *dict.Dictionary,
	implicitRegion bool,
	order binary.ByteOrder,
) error {
	if ds == nil {
		return nil
	}
	elements := ds.Elements()
	current := inherited
	if representationElement, ok := ds.Get(tag.PixelRepresentation); ok {
		if representation, ok := representationElement.(*element.UnsignedShort); ok {
			if value, err := representation.GetValue(0); err == nil && value <= 1 {
				resolved := value
				current = &resolved
			}
		}
	}
	if implicitRegion && current != nil && *current == 1 {
		for _, elem := range elements {
			if elem == nil || !dependentTags[elem.Tag().ToUint32()] {
				continue
			}
			// WithConvertWrongLengthToUN keeps malformed values as raw UN bytes.
			if elem.ValueRepresentation().Code() == vr.CodeUN {
				continue
			}
			entry := dictionary.Lookup(elem.Tag())
			if entry == nil || len(entry.ValueRepresentations()) < 2 {
				continue
			}
			var signedVR *vr.VR
			for _, candidate := range entry.ValueRepresentations() {
				if candidate.Code() == vr.CodeSS {
					signedVR = candidate
					break
				}
			}
			if signedVR == nil || elem.ValueRepresentation().Code() == vr.CodeSS {
				continue
			}
			replacement, err := element.NewElementFromBuffer(elem.Tag(), signedVR, elem.Buffer(), p.textEncodings)
			if err != nil {
				return fmt.Errorf("resolve implicit VR for %s: %w", elem.Tag(), err)
			}
			element.SetByteOrder(replacement, order)
			if err := ds.AddOrUpdate(replacement); err != nil {
				return fmt.Errorf("replace implicit VR for %s: %w", elem.Tag(), err)
			}
		}
	}
	for _, elem := range elements {
		sequence, ok := elem.(*dataset.Sequence)
		if !ok {
			continue
		}
		childOrder := order
		childRegion := implicitRegion
		if !implicitRegion {
			if _, tracked := p.implicitUNRoots[sequence]; tracked {
				childRegion = true
				childOrder = binary.LittleEndian
			}
		}
		for index := 0; index < sequence.Count(); index++ {
			if err := p.normalizeImplicitVRDataset(sequence.GetItem(index), current, dependentTags, dictionary, childRegion, childOrder); err != nil {
				return err
			}
		}
	}
	return nil
}

// setTransferSyntax sets the transfer syntax from File Meta Information.
func (p *parseContext) setTransferSyntax(metaDS *dataset.Dataset) error {
	tsUID, exists := metaDS.GetString(tag.TransferSyntaxUID)
	if !exists {
		if p.assumedTransferSyntax != nil {
			return p.applyTransferSyntax(p.assumedTransferSyntax)
		}
		if p.detectedFormat == FormatDICOM3NoFileMetaInfo {
			return fmt.Errorf("raw dataset without file meta requires an assumed transfer syntax")
		}
		return fmt.Errorf("file meta information is missing required TransferSyntaxUID (0002,0010)")
	}

	// Look up transfer syntax
	var ts *transfer.Syntax
	var err error
	if p.transferSyntaxRegistry == nil {
		ts, err = transfer.Parse(tsUID)
	} else {
		ts, err = p.transferSyntaxRegistry.Parse(tsUID)
	}
	if err != nil {
		return fmt.Errorf("failed to parse transfer syntax UID %s: %w", tsUID, err)
	}

	return p.applyTransferSyntax(ts)
}

func (p *parseContext) applyTransferSyntax(ts *transfer.Syntax) error {
	if ts == nil {
		return fmt.Errorf("transfer syntax cannot be nil")
	}

	p.transferSyntax = ts
	p.isExplicitVR = ts.IsExplicitVR()

	if ts.Endian() == endian.Big {
		p.byteOrder = binary.BigEndian
	} else {
		p.byteOrder = binary.LittleEndian
	}

	if ts.IsDeflate() {
		if p.sequenceItemObserver != nil {
			return fmt.Errorf("sequence item positions are unavailable for deflated transfer syntax")
		}
		if p.hasFirstDatasetTag {
			p.reader = io.MultiReader(bytes.NewReader(p.firstDatasetTagRaw[:]), p.reader)
			p.hasFirstDatasetTag = false
		}
		fr := flate.NewReader(p.reader)
		p.reader = p.contextAwareReader(fr)
		p.datasetCloser = fr
		// From here the stream is no longer seekable, and the buffered reader is
		// now inside the decompression boundary: seeking it would move the
		// compressed stream, not the parsed data.
		p.seekableReader = nil
		p.file = nil
		p.bufferedReader = nil
	}

	return nil
}

// readDataset reads a dataset (collection of elements).
func (p *parseContext) readDataset() (*dataset.Dataset, error) {
	ds := dataset.New()
	ds.SetInternalTextEncodings(p.textEncodings)
	ds.SetAutoValidate(false)
	defer ds.SetAutoValidate(true)
	privateCreators := make(privateCreatorScope)

	var firstTag *tag.Tag
	if p.hasFirstDatasetTag {
		raw := p.firstDatasetTagRaw
		firstTag = p.decodeRawTag(raw)
		p.hasFirstDatasetTag = false
	}

	for {
		// Read the next tag first so stopAtTag can stop before reading value bytes.
		var t *tag.Tag
		var err error
		if firstTag != nil {
			t = firstTag
			firstTag = nil
		} else {
			t, err = p.readTag()
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if t.Group() == 0 && t.Element() == 0 && !p.isRawImplicitCommandDataset() {
			if err := p.consumeZeroTrailingPadding(); err != nil {
				return nil, err
			}
			break
		}
		if p.shouldStopBeforePixelData(t) {
			break
		}

		// Stop before reading this element's value payload.
		if p.stopAtTag != nil && t.ToUint32() >= p.stopAtTag.ToUint32() {
			p.isPartial = true
			break
		}

		p.attachPrivateCreator(t, privateCreators)
		elem, err := p.readElementWithTag(t)
		if err != nil {
			if errors.Is(err, errStopBeforePixelData) {
				break
			}
			return nil, err
		}

		if err := p.addElement(ds, t, elem); err != nil {
			return nil, err
		}
		p.updatePrivateCreator(elem, privateCreators)
		p.updateTextEncoding(elem)
	}
	if err := p.normalizeImplicitVR(ds); err != nil {
		return nil, err
	}

	return ds, nil
}

// addElement inserts a parsed element, applying the duplicate and value-multiplicity
// policies configured on the parse context.
func (p *parseContext) addElement(ds *dataset.Dataset, t *tag.Tag, elem element.Element) error {
	if p.validateVM {
		if err := dataset.ValidateElementVM(elem); err != nil {
			return fmt.Errorf("invalid element %s: %w", t, err)
		}
	}

	if !ds.Contains(t) {
		if err := ds.Add(elem); err != nil {
			return fmt.Errorf("failed to add element to dataset: %w", err)
		}
		return nil
	}
	if p.strictDuplicates {
		return fmt.Errorf("duplicate element %s in dataset", t)
	}
	// Last occurrence wins: one repeated tag must not make the file unreadable.
	if err := ds.AddOrUpdate(elem); err != nil {
		return fmt.Errorf("failed to replace repeated element %s: %w", t, err)
	}
	if logging.Enabled(p.ctx, slog.LevelWarn) {
		logging.Emit(p.ctx, logging.Record{
			Level:     slog.LevelWarn,
			Component: logComponent,
			Event:     "duplicate_element",
			Message:   "duplicate tag replaced by its last occurrence",
			Attrs:     []slog.Attr{slog.String("tag", t.String())},
		})
	}
	return nil
}

func (p *parseContext) isRawImplicitCommandDataset() bool {
	return p.detectedFormat == FormatDICOM3NoFileMetaInfo &&
		p.assumedTransferSyntax != nil &&
		p.assumedTransferSyntax.Equals(transfer.ImplicitVRLittleEndian)
}

// consumeZeroTrailingPadding accepts non-conformant zero padding after the dataset.
// A DICOM data element cannot use tag (0000,0000), so the tag can only represent padding here.
func (p *parseContext) consumeZeroTrailingPadding() error {
	buf := make([]byte, 32*1024)
	for {
		n, err := p.reader.Read(buf)
		for _, b := range buf[:n] {
			if b != 0 {
				return fmt.Errorf("non-zero data follows trailing padding tag (0000,0000)")
			}
		}

		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("failed to read trailing padding: %w", err)
		}
	}
}

// isEncapsulatedPixelDataTag reports whether t is a Pixel Data element
// (conventional, float, or double-float), the only elements that use
// undefined-length OB/OW encapsulation (PS3.5 §7.5).
func isEncapsulatedPixelDataTag(t *tag.Tag) bool {
	if t == nil {
		return false
	}
	if t.Group() == 0x7FE0 && (t.Element() == 0x0010 || t.Element() == 0x0008 || t.Element() == 0x0009) {
		return true
	}
	// Retired variable-group pixel data (PS3.5 historical compatibility).
	return t.Group()&0xFF00 == 0x7F00 && t.Element() == 0x0010
}

// readValueData reads exactly length bytes.
//
// On a seekable source the declared range is validated against the stream size
// and the value is allocated once at its exact size, so a truncated stream is
// reported instead of producing a half-filled buffer.
//
// Non-seekable sources cannot be checked up front, so they are read in 64 KiB
// chunks into a buffer that only grows after a chunk arrived: a malformed (or
// merely over-stated) length then holds about one chunk instead of forcing the
// full allocation before any data — or an EOF — is actually read.
func (p *parseContext) readValueData(length uint32) ([]byte, error) {
	if length == 0 {
		return []byte{}, nil
	}
	const chunkSize = uint32(parseReadBufferSize)
	if length <= chunkSize {
		data := make([]byte, length)
		if err := readValueFull(p.reader, data); err != nil {
			return nil, err
		}
		return data, nil
	}

	// A seekable source can be checked before allocating, so the declared length
	// is allocated once and read in a single pass instead of being grown by
	// doubling (which copied the value repeatedly and doubled peak memory).
	if p.seekableReader != nil {
		if pos, err := p.logicalPosition(); err == nil {
			if err := p.ensureStreamRange(pos, length); err != nil {
				return nil, err
			}
		}
		data := make([]byte, length)
		if err := readValueFull(p.reader, data); err != nil {
			return nil, err
		}
		return data, nil
	}

	// Non-seekable sources cannot be checked up front, so the value is read in
	// chunks and only grown after a chunk arrived: an announced length that is
	// never delivered then holds about one chunk instead of the full amount.
	data := make([]byte, 0, chunkSize)
	for remaining := length; remaining > 0; {
		n := remaining
		if n > chunkSize {
			n = chunkSize
		}
		if cap(data)-len(data) < int(n) {
			newCap := cap(data) * 2
			if newCap < len(data)+int(n) {
				newCap = len(data) + int(n)
			}
			grown := make([]byte, len(data), newCap)
			copy(grown, data)
			data = grown
		}
		offset := len(data)
		data = data[:offset+int(n)]
		if err := readValueFull(p.reader, data[offset:]); err != nil {
			return nil, err
		}
		remaining -= n
	}
	return data, nil
}

// readValueFull fills data with an element value. A declared length that the
// stream cannot satisfy is reported as io.ErrUnexpectedEOF even when no byte was
// available: io.ReadFull only returns io.EOF in that case, and callers rely on
// the unexpected-EOF error to distinguish truncation from a clean end of stream.
func readValueFull(r io.Reader, data []byte) error {
	if _, err := io.ReadFull(r, data); err != nil {
		if err == io.EOF {
			return io.ErrUnexpectedEOF
		}
		return err
	}
	return nil
}

// readElementData handles reading element data based on size and read options.
// This is a common helper to avoid code duplication between readElement and readElementWithTag.
func (p *parseContext) readElementData(t *tag.Tag, _ *vr.VR, length uint32) (buffer.ByteBuffer, error) {
	// Guard against undefined length (0xFFFFFFFF) which should have been handled
	// by the caller for SQ/UN/OB/OW sequence and fragment paths. Reaching here
	// with undefined length indicates a malformed DICOM stream.
	if length == 0xFFFFFFFF {
		return nil, fmt.Errorf("element %s has undefined length, expected sequence or fragment handling", t)
	}
	// Bodies longer than the largest allocatable element are still parseable and
	// streamable when skipped or referenced lazily; the in-memory size caps are
	// applied below, after that decision, so a multi-gigabyte PixelData (a 32-bit
	// length allows up to 4 GiB) is not rejected outright.

	if length > p.largeObjectSize {
		switch p.readOption {
		case SkipLargeTags:
			// Seek past the value instead of reading it only to discard it. On a
			// seekable source this is a position change, so skipping a large
			// element costs nothing rather than the whole payload in syscalls.
			// The range is still validated so a truncated value is reported
			// rather than silently ending the dataset.
			if p.seekableReader != nil {
				if pos, err := p.logicalPosition(); err == nil {
					if err := p.ensureStreamRange(pos, length); err != nil {
						return nil, err
					}
				}
			}
			if err := p.skipRead(length); err != nil {
				return nil, fmt.Errorf("failed to skip large tag %s: %w", t, err)
			}
			return buffer.NewMemory([]byte{}), nil

		case ReadLargeOnDemand, ReadDefault:
			// Lazy load when possible; fall through to eager loading below when the
			// source is not seekable (e.g. a deflated stream).
			if buf, err := p.createLazyBuffer(length); err == nil {
				return buf, nil
			}

		case ReadAll:
			// Force eager loading even for large elements; never create lazy buffers.
		}
	}

	// In-memory size caps: they guard the eager allocation below, so a value that
	// is skipped or referenced lazily (no bytes held) is not bounded by them.
	if p.maxElementSize > 0 && length > p.maxElementSize {
		return nil, fmt.Errorf("element size %d exceeds maximum %d for tag %s", length, p.maxElementSize, t)
	}
	// Hard ceiling prevents an unbounded make() even when the caller disabled
	// WithMaxElementSize (a declared length can otherwise reach 0xFFFFFFFF).
	if length > maxHardElementSize {
		return nil, fmt.Errorf("element %s value length %d exceeds hard limit %d", t, length, maxHardElementSize)
	}

	data, err := p.readValueData(length)
	if err != nil {
		return nil, fmt.Errorf("failed to read value data for tag %s: %w", t, err)
	}
	return buffer.NewMemory(data), nil
}

// readElementWithPrivateCreators reads one element, resolving private tags
// against the given creator scope.
func (p *parseContext) readElementWithPrivateCreators(privateCreators privateCreatorScope) (element.Element, error) {
	// Read tag (4 bytes: group + element)
	t, err := p.readTag()
	if err != nil {
		return nil, err
	}
	if p.shouldStopBeforePixelData(t) {
		return nil, errStopBeforePixelData
	}
	p.attachPrivateCreator(t, privateCreators)
	return p.readElementBody(t)
}

// readElementWithTag reads a single DICOM element when the tag is already known.
// This is used when we've already read the tag (e.g., in readFileMetaInformation).
func (p *parseContext) readElementWithTag(t *tag.Tag) (element.Element, error) {
	return p.readElementBody(t)
}

// readElementBody reads the VR, the length and the value of an element whose
// tag has already been read.
func (p *parseContext) readElementBody(t *tag.Tag) (element.Element, error) {
	// Read VR (Value Representation)
	vrValue, err := p.readVR(t)
	if err != nil {
		return nil, fmt.Errorf("failed to read VR for tag %s: %w", t, err)
	}

	// Read value length
	length, err := p.readLength(vrValue)
	if err != nil {
		return nil, fmt.Errorf("failed to read length for tag %s: %w", t, err)
	}

	// Handle special case: Sequence
	if vrValue.Code() == vr.CodeSQ {
		return p.readSequence(t, length)
	}

	// Handle special case: VR=UN with undefined length.
	// PS3.5 6.2.2 requires the value to remain in Implicit VR Little Endian
	// form regardless of the enclosing transfer syntax.
	if vrValue.Code() == vr.CodeUN && length == 0xFFFFFFFF {
		return p.readImplicitVRSequence(t, length)
	}

	// Handle special case: Fragment Sequence (encapsulated pixel data)
	// Only Pixel Data uses undefined-length OB/OW encapsulation (PS3.5 §7.5).
	if (vrValue.Code() == vr.CodeOB || vrValue.Code() == vr.CodeOW) && length == 0xFFFFFFFF && isEncapsulatedPixelDataTag(t) {
		if p.readOption == SkipLargeTags {
			if err := p.skipFragmentSequence(); err != nil {
				return nil, err
			}
			return createEmptyFragmentSequence(t, vrValue)
		}
		return p.readFragmentSequence(t, vrValue)
	}

	// Read element data
	buf, err := p.readElementData(t, vrValue, length)
	if err != nil {
		return nil, err
	}

	// Create element based on VR
	return p.createElement(t, vrValue, buf)
}

// readTag reads a DICOM tag (4 bytes).
func (p *parseContext) readTag() (*tag.Tag, error) {
	t, _, err := p.readTagWithRaw()
	return t, err
}

// readTagWithRaw reads a DICOM tag and returns both decoded tag and raw bytes.
func (p *parseContext) readTagWithRaw() (*tag.Tag, [4]byte, error) {
	if _, err := io.ReadFull(p.reader, p.tagRaw[:]); err != nil {
		return nil, [4]byte{}, err
	}
	return p.decodeCurrentTag(), p.tagRaw, nil
}

// decodeCurrentTag decodes the tag in tagRaw using the current byte order.
func (p *parseContext) decodeCurrentTag() *tag.Tag {
	return p.decodeRawTag(p.tagRaw)
}

// decodeRawTag decodes raw tag bytes using the current byte order. It avoids
// slicing a local array into the binary.ByteOrder interface, which would move
// the array to the heap.
func (p *parseContext) decodeRawTag(raw [4]byte) *tag.Tag {
	if p.byteOrder == binary.BigEndian {
		return tag.New(uint16(raw[0])<<8|uint16(raw[1]), uint16(raw[2])<<8|uint16(raw[3]))
	}
	return tag.New(uint16(raw[0])|uint16(raw[1])<<8, uint16(raw[2])|uint16(raw[3])<<8)
}

// readVR reads the Value Representation.
func (p *parseContext) readVR(t *tag.Tag) (*vr.VR, error) {
	if p.isExplicitVR {
		// Read 2-byte VR code
		if _, err := io.ReadFull(p.reader, p.vrRaw[:]); err != nil {
			return nil, err
		}
		v, err := vr.ParseBytes(p.vrRaw[:])
		if err != nil {
			if p.strictVR {
				return nil, err
			}
			if logging.Enabled(p.ctx, slog.LevelWarn) {
				logging.Emit(p.ctx, logging.Record{
					Level:     slog.LevelWarn,
					Component: logComponent,
					Event:     "unknown_vr_tolerated",
					Message:   "unrecognized explicit VR treated as UN",
					Attrs: []slog.Attr{
						slog.String("tag", t.String()),
						slog.String("vr", safeVRCode(p.vrRaw[:])),
					},
				})
			}
			// Tolerate unknown VR codes: read the element as UN so one bad
			// element does not abort the whole file.
			return vr.UN, nil
		}
		return v, nil
	}
	if isPrivateCreatorTag(t) {
		return vr.LO, nil
	}
	// PS3.5 A.1: a Group Length element (gggg,0000) always has Value
	// Representation UL, which the dictionary does not list per group.
	if t.Element() == 0x0000 {
		return vr.UL, nil
	}
	// PS3.5 A.1 fixes the VR of Pixel Data, Overlay Data and Waveform Data to
	// OW in Implicit VR Little Endian. The dictionary lists OB first for these
	// elements, so taking its first VR would misreport them as OB.
	if implicitVRMustBeOW(t) {
		return vr.OW, nil
	}

	// Implicit VR: look up in dictionary
	// Use provided dictionary, or default dictionary if not provided
	dictionary := p.dictionary
	if dictionary == nil {
		dictionary = dict.Default()
	}

	entry := dictionary.Lookup(t)
	if entry != nil {
		vrs := entry.ValueRepresentations()
		if len(vrs) > 0 {
			// Return the first VR (most common case has only one VR)
			return vrs[0], nil
		}
	}

	// If tag not found in dictionary, return UN (Unknown)
	return vr.UN, nil
}

// readUint16 reads a 2-byte value in the current byte order without allocating.
func (p *parseContext) readUint16() (uint16, error) {
	if _, err := io.ReadFull(p.reader, p.lenRaw[:2]); err != nil {
		return 0, err
	}
	if p.byteOrder == binary.BigEndian {
		return binary.BigEndian.Uint16(p.lenRaw[:2]), nil
	}
	return binary.LittleEndian.Uint16(p.lenRaw[:2]), nil
}

// readUint32 reads a 4-byte value in the current byte order without allocating.
func (p *parseContext) readUint32() (uint32, error) {
	if _, err := io.ReadFull(p.reader, p.lenRaw[:4]); err != nil {
		return 0, err
	}
	if p.byteOrder == binary.BigEndian {
		return binary.BigEndian.Uint32(p.lenRaw[:4]), nil
	}
	return binary.LittleEndian.Uint32(p.lenRaw[:4]), nil
}

// readLength reads the value length field.
func (p *parseContext) readLength(v *vr.VR) (uint32, error) {
	if p.isExplicitVR {
		// Check if VR has 16-bit or 32-bit length
		if v.Is16bitLength() {
			length, err := p.readUint16()
			if err != nil {
				return 0, err
			}
			return uint32(length), nil
		}

		// 32-bit length: skip 2 reserved bytes first
		if _, err := io.ReadFull(p.reader, p.lenRaw[:2]); err != nil {
			return 0, err
		}

		return p.readUint32()
	}

	// Implicit VR: always 32-bit length
	return p.readUint32()
}

// readSequence reads a sequence element (VR=SQ).
func (p *parseContext) readSequence(t *tag.Tag, length uint32) (*dataset.Sequence, error) {
	if p.sequenceDepth >= p.maxSequenceDepth {
		return nil, fmt.Errorf("maximum sequence nesting depth %d exceeded at tag %s", p.maxSequenceDepth, t)
	}
	p.sequenceDepth++
	defer func() { p.sequenceDepth-- }()

	seq := dataset.NewSequence(t)

	// Handle undefined length (0xFFFFFFFF)
	if length == 0xFFFFFFFF {
		// Read items until we hit Sequence Delimitation Item
		itemCount := 0
		for {
			if itemCount >= maxSequenceItems {
				return nil, fmt.Errorf("exceeded maximum sequence items (%d) for tag %s", maxSequenceItems, t)
			}
			itemCount++

			itemOffset := p.currentPosition()
			itemTag, err := p.readTag()
			if err != nil {
				return nil, err
			}

			// Check for Sequence Delimitation Item (FFFE,E0DD)
			if itemTag.Group() == 0xFFFE && itemTag.Element() == 0xE0DD {
				// Read and discard length
				if _, err := p.readUint32(); err != nil {
					return nil, err
				}
				break
			}

			// Tolerate a redundant Item Delimitation Item; some
			// implementations emit one after a defined-length item.
			if itemTag.Group() == 0xFFFE && itemTag.Element() == 0xE00D {
				if _, err := p.readUint32(); err != nil {
					return nil, err
				}
				continue
			}

			// Should be Item tag (FFFE,E000)
			if itemTag.Group() != 0xFFFE || itemTag.Element() != 0xE000 {
				return nil, fmt.Errorf("expected Item tag, got %s", itemTag)
			}

			// Read item length
			itemLength, err := p.readUint32()
			if err != nil {
				return nil, err
			}

			// Read item dataset
			item, err := p.readItemDataset(itemLength)
			if err != nil {
				return nil, err
			}

			seq.AddItem(item)
			if err := p.observeSequenceItem(t, item, itemOffset); err != nil {
				return nil, err
			}
		}
	} else {
		// Defined-length sequence: parse directly from a bounded stream to avoid
		// allocating and copying the whole sequence payload.
		err := p.withBoundedReader(length, func(lr *io.LimitedReader) error {
			for lr.N > 0 {
				itemOffset := p.currentPosition()
				itemTag, err := p.readTag()
				if err != nil {
					return err
				}

				// Tolerate a redundant Item Delimitation Item after a
				// defined-length item.
				if itemTag.Group() == 0xFFFE && itemTag.Element() == 0xE00D {
					if _, err := p.readUint32(); err != nil {
						return err
					}
					continue
				}

				// Should be Item tag (FFFE,E000)
				if itemTag.Group() != 0xFFFE || itemTag.Element() != 0xE000 {
					return fmt.Errorf("expected Item tag in sequence, got %s", itemTag)
				}

				// Read item length
				itemLength, err := p.readUint32()
				if err != nil {
					return err
				}

				// Read item dataset
				item, err := p.readItemDataset(itemLength)
				if err != nil {
					return err
				}

				seq.AddItem(item)
				if err := p.observeSequenceItem(t, item, itemOffset); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}

	return seq, nil
}

// readImplicitVRSequence parses an undefined-length UN value.
//
// PS3.5 Section 6.2.2: "In the case of Undefined Length Sequences, the Value
// shall remain in Implicit VR form." The enclosing transfer syntax may be
// explicit, so the content is always decoded as Implicit VR Little Endian.
func (p *parseContext) readImplicitVRSequence(t *tag.Tag, length uint32) (*dataset.Sequence, error) {
	savedExplicitVR := p.isExplicitVR
	savedByteOrder := p.byteOrder
	p.isExplicitVR = false
	p.byteOrder = binary.LittleEndian
	defer func() {
		p.isExplicitVR = savedExplicitVR
		p.byteOrder = savedByteOrder
	}()
	seq, err := p.readSequence(t, length)
	if err != nil {
		return nil, err
	}
	if savedExplicitVR {
		if p.implicitUNRoots == nil {
			p.implicitUNRoots = make(map[*dataset.Sequence]struct{})
		}
		p.implicitUNRoots[seq] = struct{}{}
	}
	return seq, nil
}

// implicitVRMustBeOW reports whether PS3.5 Annex A.1 fixes the Value
// Representation of t to OW for Implicit VR Little Endian. The data dictionary
// lists OB first for these elements because explicit VR allows either.
func implicitVRMustBeOW(t *tag.Tag) bool {
	if t == nil {
		return false
	}
	if t.Equals(tag.PixelData) {
		return true
	}
	// Overlay Data (60xx,3000), where 60xx covers groups 6000-60FF.
	if t.Group()&0xFF00 == 0x6000 && t.Element() == 0x3000 {
		return true
	}
	// Waveform Data (5400,1010).
	return t.Group() == 0x5400 && t.Element() == 0x1010
}

func (p *parseContext) observeSequenceItem(sequenceTag *tag.Tag, item *dataset.Dataset, offset uint64) error {
	if p.sequenceItemObserver == nil {
		return nil
	}
	if err := p.sequenceItemObserver(walk.SequenceItemPosition{
		SequenceTag: sequenceTag,
		Item:        item,
		Offset:      offset,
	}); err != nil {
		return fmt.Errorf("sequence item observer failed for %s at offset %d: %w", sequenceTag, offset, err)
	}
	return nil
}

// readItemDataset reads a single item dataset within a sequence.
func (p *parseContext) readItemDataset(length uint32) (*dataset.Dataset, error) {
	item := dataset.New()
	item.SetInternalTextEncodings(p.textEncodings)
	item.SetAutoValidate(false)
	defer item.SetAutoValidate(true)
	privateCreators := make(privateCreatorScope)
	savedEncoding := p.textEncoding
	// Save the slice header, not a copy: updateTextEncoding replaces the slice
	// instead of mutating it, so restoring the header is enough.
	savedEncodings := p.textEncodings
	defer func() {
		p.textEncoding = savedEncoding
		p.textEncodings = savedEncodings
	}()

	if length == 0xFFFFFFFF {
		// Undefined length item
		for {
			// Peek at the tag to check for Item Delimitation Item
			itemTag, err := p.readTag()
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, err
			}

			// Check for Item Delimitation Item (FFFE,E00D)
			if itemTag.Group() == 0xFFFE && itemTag.Element() == 0xE00D {
				// Read and discard the length (should be 0)
				if _, err := p.readUint32(); err != nil {
					return nil, err
				}
				break
			}
			if p.shouldStopBeforePixelData(itemTag) {
				return item, errStopBeforePixelData
			}

			// Read the rest of the element
			p.attachPrivateCreator(itemTag, privateCreators)
			elem, err := p.readElementWithTag(itemTag)
			if err != nil {
				return nil, err
			}

			if err := p.addElement(item, elem.Tag(), elem); err != nil {
				return nil, fmt.Errorf("failed to add element to item: %w", err)
			}
			p.updatePrivateCreator(elem, privateCreators)
			p.updateTextEncoding(elem)
		}
	} else {
		// Defined-length item: parse directly from a bounded stream to avoid
		// allocating and copying the whole item payload.
		err := p.withBoundedReader(length, func(lr *io.LimitedReader) error {
			for lr.N > 0 {
				elem, err := p.readElementWithPrivateCreators(privateCreators)
				if err != nil {
					return err
				}

				if err := p.addElement(item, elem.Tag(), elem); err != nil {
					return fmt.Errorf("failed to add element to item: %w", err)
				}
				p.updatePrivateCreator(elem, privateCreators)
				p.updateTextEncoding(elem)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}

	return item, nil
}

var errStopBeforePixelData = errors.New("stop before pixel data")

func (p *parseContext) shouldStopBeforePixelData(t *tag.Tag) bool {
	if !p.stopBeforePixelData || !isPixelDataTag(t) {
		return false
	}
	p.isPartial = true
	return true
}

func isPixelDataTag(t *tag.Tag) bool {
	if t == nil {
		return false
	}
	if t.Group() == 0x7FE0 && (t.Element() == 0x0008 || t.Element() == 0x0009) {
		return true
	}
	return t.Group()&0xFF00 == 0x7F00 && t.Element() == 0x0010
}

func isPrivateCreatorTag(t *tag.Tag) bool {
	return t != nil && t.IsPrivate() && t.Element() >= 0x0010 && t.Element() <= 0x00FF
}

func privateCreatorScopeKey(group, block uint16) uint32 {
	return (uint32(group) << 16) | uint32(block)
}

func (p *parseContext) attachPrivateCreator(t *tag.Tag, creators privateCreatorScope) {
	if t == nil || !t.IsPrivate() || t.Element() < 0x1000 {
		return
	}
	block := t.Element() >> 8
	if creator := creators[privateCreatorScopeKey(t.Group(), block)]; creator != nil {
		t.SetPrivateCreator(creator)
	}
}

func (p *parseContext) updatePrivateCreator(elem element.Element, creators privateCreatorScope) {
	if elem == nil || !isPrivateCreatorTag(elem.Tag()) {
		return
	}
	stringElement, ok := elem.(*element.String)
	if !ok {
		return
	}

	key := privateCreatorScopeKey(elem.Tag().Group(), elem.Tag().Element())
	creatorName := stringElement.GetString()
	if creatorName == "" {
		delete(creators, key)
		return
	}
	dictionary := p.dictionary
	if dictionary == nil {
		dictionary = dict.Default()
	}
	creators[key] = dictionary.GetPrivateCreator(creatorName)
}

func (p *parseContext) updateTextEncoding(elem element.Element) {
	if elem == nil || elem.Tag().ToUint32() != tag.SpecificCharacterSet.ToUint32() {
		return
	}

	strElem, ok := elem.(*element.String)
	if !ok {
		return
	}

	values := strElem.GetValues()
	if len(values) == 0 {
		p.textEncoding = charset.Default
		p.textEncodings = []encoding.Encoding{charset.Default}
		return
	}
	p.textEncodings = charset.GetEncodings(values)
	p.textEncoding = p.textEncodings[0]
}

// withBoundedReader runs fn with p.reader limited to the next 'length' bytes.
// It restores parser state afterward and drains any unread bytes from the bound.
//
// Lazy-loading state (seekable reader/file) remains available inside the bounded
// scope. When lazy buffers seek past bytes instead of reading them, bounded
// readers are adjusted explicitly to keep outer sequence/item lengths aligned.
func (p *parseContext) withBoundedReader(length uint32, fn func(*io.LimitedReader) error) error {
	lr := &io.LimitedReader{R: p.reader, N: int64(length)}

	originalReader := p.reader

	p.reader = lr
	p.boundedReaders = append(p.boundedReaders, lr)

	defer func() {
		p.reader = originalReader
		p.boundedReaders = p.boundedReaders[:len(p.boundedReaders)-1]
	}()

	if err := fn(lr); err != nil {
		return err
	}

	// If the bounded parser didn't consume all bytes, discard the remainder
	// so the outer parser stays aligned at the next element.
	if lr.N > 0 {
		if _, err := io.CopyN(io.Discard, lr, lr.N); err != nil {
			return err
		}
	}

	return nil
}

// ensureBoundedAvailable checks that every enclosing length-bounded reader can
// still supply length bytes.
func (p *parseContext) ensureBoundedAvailable(length uint32) error {
	if len(p.boundedReaders) == 0 {
		return nil
	}

	required := int64(length)
	for _, lr := range p.boundedReaders {
		if lr.N < required {
			return fmt.Errorf("lazy skip %d exceeds bounded reader remaining %d", length, lr.N)
		}
	}

	return nil
}

// ensureStreamRange rejects a value whose declared length runs past the end of
// the seekable stream. Without this check a truncated source is accepted and
// the value can never be read: lazy buffers return no data and eager reads fail
// only later, far from the byte that was wrong.
//
// Sources that cannot report their length are left to the read-time error. A
// source whose position cannot be restored is a hard error: continuing would
// parse from the wrong offset and silently corrupt every following element.
func (p *parseContext) ensureStreamRange(offset int64, length uint32) error {
	if p.seekableReader == nil || offset < 0 {
		return nil
	}
	size, known, err := p.streamLength()
	if err != nil {
		return err
	}
	if !known {
		return nil
	}
	if int64(length) > size-offset {
		return fmt.Errorf("value length %d at offset %d exceeds stream size %d: %w", length, offset, size, io.ErrUnexpectedEOF)
	}
	return nil
}

// streamLength returns the total length of the seekable stream, caching both a
// positive size and the fact that the source cannot report one, so a source
// without SeekEnd support does not pay two seeks per value.
//
// The probe seeks the underlying reader and restores its exact position, so
// bytes already prefetched into the buffered reader stay valid.
func (p *parseContext) streamLength() (int64, bool, error) {
	if p.streamSizeKnown {
		return p.streamSize, true, nil
	}
	if p.streamSizeUnavailable {
		return 0, false, nil
	}

	saved, err := p.seekableReader.Seek(0, io.SeekCurrent)
	if err != nil {
		// Nothing moved, so the check is simply skipped.
		p.streamSizeUnavailable = true
		return 0, false, nil
	}

	size, seekErr := p.seekableReader.Seek(0, io.SeekEnd)
	if seekErr != nil {
		// io.Seeker leaves the position unspecified on failure, so the position
		// must be restored before parsing continues.
		if _, restoreErr := p.seekableReader.Seek(saved, io.SeekStart); restoreErr != nil {
			return 0, false, fmt.Errorf("failed to restore stream position after a size probe: %w", restoreErr)
		}
		p.streamSizeUnavailable = true
		return 0, false, nil
	}

	if _, restoreErr := p.seekableReader.Seek(saved, io.SeekStart); restoreErr != nil {
		return 0, false, fmt.Errorf("failed to restore stream position after a size probe: %w", restoreErr)
	}

	p.streamSize = size
	p.streamSizeKnown = true
	return size, true, nil
}

func (p *parseContext) consumeBounded(length uint32) {
	if len(p.boundedReaders) == 0 {
		return
	}

	consumed := int64(length)
	for _, lr := range p.boundedReaders {
		lr.N -= consumed
	}
}

// createElement creates an element from tag, VR, and buffer.
func (p *parseContext) createElement(t *tag.Tag, v *vr.VR, buf buffer.ByteBuffer) (element.Element, error) {
	var elem element.Element
	if p.convertWrongLengthToUN && !isStrictWrongLengthGroup(t) && hasWrongLengthToUN(v, buf) {
		elem = element.NewWrongLengthUnknownFromBuffer(t, v, buf)
		if logging.Enabled(p.ctx, slog.LevelWarn) {
			logging.Emit(p.ctx, logging.Record{
				Level:     slog.LevelWarn,
				Component: logComponent,
				Event:     "wrong_length_to_un",
				Message:   "fixed-width value with invalid length converted to UN",
				Attrs: []slog.Attr{
					slog.String("tag", t.String()),
					slog.String("original_vr", v.Code()),
					slog.Uint64("vl", uint64(buf.Size())),
					slog.Int("unit", v.UnitSize()),
					slog.String("action", "converted_to_un"),
				},
			})
		}
	} else {
		var err error
		elem, err = element.NewElementFromBuffer(t, v, buf, p.textEncodings)
		if err != nil {
			return nil, err
		}
	}
	// Native Pixel Data can use a byte order different from the dataset when
	// the syntax swaps pixel data (GE private implicit VR big endian). Record
	// the order of the buffered bytes so readers and the writer agree.
	order := p.byteOrder
	if tag.PixelData.Equals(t) && p.transferSyntax != nil {
		order = p.transferSyntax.PixelDataByteOrder()
	}
	element.SetByteOrder(elem, order)
	return elem, nil
}

// isStrictWrongLengthGroup reports whether tag belongs to a group whose
// elements must stay strict and never auto-convert to UN: File Meta (0002) and
// DIMSE command messages (0000).
func isStrictWrongLengthGroup(t *tag.Tag) bool {
	return t != nil && (t.Group() == 0x0002 || t.Group() == 0x0000)
}

// safeVRCode renders a raw explicit VR code for logging without unsafe
// delimiters or control bytes. Non-alphanumeric codes are logged as hex.
func safeVRCode(raw []byte) string {
	if len(raw) == 2 && isVRAlphaNum(raw[0]) && isVRAlphaNum(raw[1]) {
		return string(raw)
	}
	if len(raw) >= 2 {
		return fmt.Sprintf("0x%02x%02x", raw[0], raw[1])
	}
	return fmt.Sprintf("0x%x", raw)
}

func isVRAlphaNum(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
}

// hasWrongLengthToUN reports whether v is one of the fixed-width numeric or
// Other VRs whose value length in buf is not a whole multiple of its value
// unit. OW is excluded: it is a word stream rather than a numeric value.
func hasWrongLengthToUN(v *vr.VR, buf buffer.ByteBuffer) bool {
	if v == nil || buf == nil {
		return false
	}
	switch v.Code() {
	case vr.CodeAT, vr.CodeUS, vr.CodeSS, vr.CodeUL, vr.CodeSL, vr.CodeFL,
		vr.CodeFD, vr.CodeSV, vr.CodeUV, vr.CodeOD, vr.CodeOF, vr.CodeOL, vr.CodeOV:
		unit := v.UnitSize()
		return unit > 1 && int(buf.Size())%unit != 0
	default:
		return false
	}
}

// createLazyBuffer creates a lazy-loading buffer for large elements.
// Returns an error if lazy loading is not possible (reader is not seekable).
//
// Strategy:
//   - If reader is *os.File: Use FileByteBuffer for efficient file-based access
//   - If reader is io.ReadSeeker: Use LazyByteBuffer with a loader function
//   - Otherwise: Return error (caller should fall back to reading all data)
func (p *parseContext) createLazyBuffer(length uint32) (buffer.ByteBuffer, error) {
	// Strategy 1: If we have a file, use FileByteBuffer
	if p.file != nil {
		if err := p.ensureBoundedAvailable(length); err != nil {
			return nil, err
		}

		// Get the logical position; the buffered reader may have prefetched
		// bytes beyond it.
		currentPos, err := p.logicalPosition()
		if err != nil {
			return nil, fmt.Errorf("failed to get current file position: %w", err)
		}

		// Create a FileByteBuffer for this range
		fb, err := buffer.NewFileAtWithContext(p.ctx, p.file.Name(), currentPos, length)
		if err != nil {
			return nil, fmt.Errorf("failed to create file buffer: %w", err)
		}

		// Skip past this data in the stream.
		if err := p.skipRead(length); err != nil {
			return nil, fmt.Errorf("failed to skip data: %w", err)
		}

		return fb, nil
	}

	// Strategy 2: If we have a seekable reader, use LazyByteBuffer
	if p.seekableReader != nil {
		if err := p.ensureBoundedAvailable(length); err != nil {
			return nil, err
		}

		// Get the logical position of the value; the buffered reader may have
		// prefetched past it.
		currentPos, err := p.logicalPosition()
		if err != nil {
			return nil, fmt.Errorf("failed to get current position: %w", err)
		}

		// A truncated source would otherwise produce a buffer that is never
		// filled, so the caller sees an element with no data and no error.
		if err := p.ensureStreamRange(currentPos, length); err != nil {
			return nil, err
		}

		// Create a loader function that will read the data when needed
		loader := func() ([]byte, error) {
			p.lazyReadMu.Lock()
			defer p.lazyReadMu.Unlock()
			if p.seekableReader == nil {
				return nil, fmt.Errorf("seekable reader unavailable: previous lazy-load restore seek failed")
			}

			// Save current position
			savedPos, err := p.seekableReader.Seek(0, io.SeekCurrent)
			if err != nil {
				return nil, fmt.Errorf("failed to get current position: %w", err)
			}

			// Seek to the data position
			if _, err := p.seekableReader.Seek(currentPos, io.SeekStart); err != nil {
				return nil, fmt.Errorf("failed to seek to lazy data position: %w", err)
			}
			defer func() {
				if _, err := p.seekableReader.Seek(savedPos, io.SeekStart); err != nil {
					// Mark the reader position as corrupt so subsequent reads fail explicitly.
					// The data for this element was read successfully, but the shared reader
					// position is now unknown and all future lazy/sequential reads are unsafe.
					p.seekableReader = nil
				}
			}()

			// Read the data
			data := make([]byte, length)
			if _, err := io.ReadFull(p.seekableReader, data); err != nil {
				return nil, fmt.Errorf("failed to read lazy data: %w", err)
			}

			return data, nil
		}

		lb, err := buffer.NewLazySizedWithError(length, loader)
		if err != nil {
			return nil, fmt.Errorf("failed to create lazy buffer: %w", err)
		}

		// Skip past this data in the stream.
		if err := p.skipRead(length); err != nil {
			return nil, fmt.Errorf("failed to skip data: %w", err)
		}

		return lb, nil
	}

	// No seekable reader available
	return nil, fmt.Errorf("lazy loading not supported for non-seekable readers")
}

func createEmptyFragmentSequence(t *tag.Tag, vrValue *vr.VR) (element.Element, error) {
	switch vrValue.Code() {
	case vr.CodeOB:
		return element.NewOtherByteFragment(t), nil
	case vr.CodeOW:
		return element.NewOtherWordFragment(t), nil
	default:
		return nil, fmt.Errorf("invalid VR for fragment sequence: %v", vrValue)
	}
}

// skipFragmentSequence skips an encapsulated fragment sequence payload.
func (p *parseContext) skipFragmentSequence() error {
	fragmentCount := 0
	for {
		if fragmentCount >= maxSequenceItems {
			return fmt.Errorf("exceeded maximum fragment count (%d)", maxSequenceItems)
		}
		fragmentCount++

		itemTag, err := p.readTag()
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return fmt.Errorf("failed to read fragment item tag: %w", err)
		}

		// Sequence Delimitation Item (FFFE,E0DD)
		if itemTag.Group() == 0xFFFE && itemTag.Element() == 0xE0DD {
			if _, err := p.readUint32(); err != nil {
				return fmt.Errorf("failed to read sequence delimitation length: %w", err)
			}
			return nil
		}

		// Item tag (FFFE,E000)
		if itemTag.Group() != 0xFFFE || itemTag.Element() != 0xE000 {
			return fmt.Errorf("expected Item tag (FFFE,E000) in fragment sequence, got %s", itemTag)
		}

		itemLength, err := p.readUint32()
		if err != nil {
			return fmt.Errorf("failed to read fragment item length: %w", err)
		}
		if itemLength == 0xFFFFFFFF {
			return fmt.Errorf("undefined length fragment items are not supported")
		}

		if err := p.skipRead(itemLength); err != nil {
			return fmt.Errorf("failed to skip fragment item data: %w", err)
		}
	}
}

// readFragmentSequence reads a DICOM fragment sequence (encapsulated pixel data).
// Fragment sequences are used for compressed image formats like JPEG, JPEG 2000, RLE, etc.
//
// Structure:
// - First item (FFFE,E000): Offset Table (can be empty)
// - Subsequent items: Compressed frame fragments
// - End marker (FFFE,E0DD): Sequence Delimitation Item
func (p *parseContext) readFragmentSequence(t *tag.Tag, vrValue *vr.VR) (element.Element, error) {
	var fs element.Element

	// Create appropriate fragment sequence type based on VR
	if vrValue.Code() == vr.CodeOB {
		fs = element.NewOtherByteFragment(t)
	} else if vrValue.Code() == vr.CodeOW {
		fs = element.NewOtherWordFragment(t)
	} else {
		return nil, fmt.Errorf("invalid VR for fragment sequence: %v", vrValue)
	}

	// Get the underlying FragmentSequence
	var fragSeq *element.FragmentSequence
	switch v := fs.(type) {
	case *element.OtherByteFragment:
		fragSeq = v.FragmentSequence
	case *element.OtherWordFragment:
		fragSeq = v.FragmentSequence
	default:
		return nil, fmt.Errorf("unexpected fragment sequence type")
	}

	// Read fragments until we hit Sequence Delimitation Item (FFFE,E0DD)
	isFirstItem := true
	fragmentCount := 0

	for {
		if fragmentCount >= maxSequenceItems {
			return nil, fmt.Errorf("exceeded maximum fragment count (%d) for tag %s", maxSequenceItems, t)
		}
		fragmentCount++

		// Read item tag (should be FFFE,E000 for item or FFFE,E0DD for delimitation)
		itemTag, err := p.readTag()
		if err != nil {
			if err == io.EOF {
				// EOF without proper delimitation - some files are like this
				return fs, nil
			}
			return nil, fmt.Errorf("failed to read fragment item tag: %w", err)
		}

		// Check if this is Sequence Delimitation Item (FFFE,E0DD)
		if itemTag.Group() == 0xFFFE && itemTag.Element() == 0xE0DD {
			// Read and discard the length (should be 0)
			if _, err := p.readUint32(); err != nil {
				return nil, fmt.Errorf("failed to read sequence delimitation length: %w", err)
			}
			// End of fragment sequence
			break
		}

		// Should be Item tag (FFFE,E000)
		if itemTag.Group() != 0xFFFE || itemTag.Element() != 0xE000 {
			return nil, fmt.Errorf("expected Item tag (FFFE,E000) in fragment sequence, got %s", itemTag)
		}

		// Read item length
		itemLength, err := p.readUint32()
		if err != nil {
			return nil, fmt.Errorf("failed to read fragment item length: %w", err)
		}
		if itemLength == 0xFFFFFFFF {
			return nil, fmt.Errorf("undefined length fragment items are not supported")
		}

		if isFirstItem {
			// The offset table is always materialized, so it is capped like any
			// eager value; later fragments may be file-backed and are capped only
			// when readFragmentItemBuffer falls back to an in-memory read.
			if p.maxElementSize > 0 && itemLength > p.maxElementSize {
				return nil, fmt.Errorf("fragment item length %d exceeds maximum %d", itemLength, p.maxElementSize)
			}
			if itemLength > maxHardElementSize {
				return nil, fmt.Errorf("fragment item length %d exceeds hard limit %d", itemLength, maxHardElementSize)
			}
			// The first item is the Basic Offset Table and must be materialized
			// so offsets can be parsed before reading fragments.
			// Zero-length offset table is valid (empty).
			itemData := make([]byte, itemLength)
			if _, err := io.ReadFull(p.reader, itemData); err != nil {
				return nil, fmt.Errorf("failed to read fragment item data: %w", err)
			}

			// First item is the offset table
			// Parse it as uint32 array if not empty
			if itemLength > 0 {
				if itemLength%4 != 0 {
					return nil, fmt.Errorf("offset table length %d is not a multiple of 4", itemLength)
				}

				numOffsets := itemLength / 4
				offsets := make([]uint32, numOffsets)

				for i := uint32(0); i < numOffsets; i++ {
					offset := p.byteOrder.Uint32(itemData[i*4 : (i+1)*4])
					offsets[i] = offset
				}

				fragSeq.SetOffsetTable(offsets)
			}
			isFirstItem = false
		} else {
			// Zero-length fragments carry no data; tolerate them (some encoders
			// emit an empty trailing fragment) instead of rejecting the file.
			if itemLength == 0 {
				continue
			}
			// Fragment items must otherwise have an even length (PS3.5 §7.5).
			if itemLength%2 != 0 {
				return nil, fmt.Errorf("fragment %d length %d is not even", len(fragSeq.Fragments())+1, itemLength)
			}
			fragBuf, err := p.readFragmentItemBuffer(itemLength)
			if err != nil {
				return nil, err
			}
			fragSeq.AddFragment(fragBuf)
		}
	}

	return fs, nil
}

func (p *parseContext) readFragmentItemBuffer(itemLength uint32) (buffer.ByteBuffer, error) {
	if (p.readOption == ReadLargeOnDemand || p.readOption == ReadDefault) && itemLength > p.largeObjectSize {
		fragBuf, err := p.createLazyBuffer(itemLength)
		if err == nil {
			return fragBuf, nil
		}
		// Error from createLazyBuffer is intentionally swallowed because lazy loading fails
		// for non-seekable readers (e.g. deflated streams from flate.Reader). Falling through
		// to eager loading here ensures the parse continues and the data is still available,
		// just loaded eagerly instead of on-demand.
	}

	// Only the eager fallback allocates the fragment, so only it is capped.
	if p.maxElementSize > 0 && itemLength > p.maxElementSize {
		return nil, fmt.Errorf("fragment item length %d exceeds maximum %d", itemLength, p.maxElementSize)
	}
	if itemLength > maxHardElementSize {
		return nil, fmt.Errorf("fragment item length %d exceeds hard limit %d", itemLength, maxHardElementSize)
	}

	itemData, err := p.readValueData(itemLength)
	if err != nil {
		return nil, fmt.Errorf("failed to read fragment item data: %w", err)
	}
	return buffer.NewMemory(itemData), nil
}
