// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

// Package encapsulated centralizes access to encapsulated DICOM Pixel Data.
package encapsulated

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"sync"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/io/buffer"
)

type offsetSource uint8

const (
	noOffsets offsetSource = iota
	basicOffsets
	extendedOffsets
)

type frameOffsets struct {
	source  offsetSource
	offsets []uint64
	lengths []uint64
}

// PixelData binds a Pixel Data Fragment Sequence to the optional Extended
// Offset Table elements stored alongside it in a Dataset.
type PixelData struct {
	element  element.Element
	sequence *element.FragmentSequence
	offsets  frameOffsets
	// syntax is the Transfer Syntax of the dataset the fragments came from; it
	// identifies the codestream when frame boundaries are implicit.
	syntax *transfer.Syntax

	// cacheMu guards the derived frame layout. A streaming decoder asks for one
	// frame at a time and deriving the layout costs O(fragments), so caching it
	// keeps a whole-series decode linear instead of quadratic. The cached slice
	// is never mutated after publication, so readers may use it without the
	// lock; cacheVersion invalidates it when the fragment sequence changes.
	cacheMu      sync.Mutex
	cachedRanges []fragmentRange
	cacheVersion uint64
	cacheFrames  int
	cacheValid   bool
}

// OpenDataset opens encapsulated Pixel Data without changing its original VR
// or the Dataset representation of BOT and EOT values.
func OpenDataset(ds *dataset.Dataset) (*PixelData, error) {
	if ds == nil {
		return nil, fmt.Errorf("dataset cannot be nil")
	}
	pixelDataElement, ok := ds.Get(tag.PixelData)
	if !ok {
		return nil, fmt.Errorf("missing Pixel Data tag")
	}

	var sequence *element.FragmentSequence
	switch value := pixelDataElement.(type) {
	case *element.OtherByteFragment:
		sequence = value.FragmentSequence
	case *element.OtherWordFragment:
		sequence = value.FragmentSequence
	default:
		return nil, fmt.Errorf("pixel data is %T, want encapsulated OB or OW", pixelDataElement)
	}

	offsets, err := readFrameOffsets(ds)
	if err != nil {
		return nil, err
	}
	return &PixelData{element: pixelDataElement, sequence: sequence, offsets: offsets, syntax: ds.InternalTransferSyntax()}, nil
}

// ValueRepresentation returns the original Pixel Data VR.
func (p *PixelData) ValueRepresentation() *vr.VR {
	if p == nil || p.element == nil {
		return nil
	}
	return p.element.ValueRepresentation()
}

// FragmentSequence returns the underlying raw Fragment Sequence.
func (p *PixelData) FragmentSequence() *element.FragmentSequence {
	if p == nil {
		return nil
	}
	return p.sequence
}

// Frames assembles every encoded frame using EOT, BOT, or an unambiguous
// no-table layout.
func (p *PixelData) Frames(frameCount int) ([][]byte, error) {
	ranges, err := p.frameRanges(frameCount)
	if err != nil {
		return nil, err
	}
	frames := make([][]byte, 0, len(ranges))
	for frameIndex, frameRange := range ranges {
		frame, err := p.assembleFrame(frameRange, frameIndex)
		if err != nil {
			return nil, err
		}
		frames = append(frames, frame)
	}
	return frames, nil
}

// Frame assembles one encoded frame without loading fragments belonging to
// other frames.
func (p *PixelData) Frame(frameCount, frameIndex int) ([]byte, error) {
	ranges, err := p.frameRanges(frameCount)
	if err != nil {
		return nil, err
	}
	if frameIndex < 0 || frameIndex >= len(ranges) {
		return nil, fmt.Errorf("frame index %d out of range [0, %d)", frameIndex, len(ranges))
	}
	return p.assembleFrame(ranges[frameIndex], frameIndex)
}

type fragmentRange struct {
	start int
	end   int
	// length is the unpadded frame length declared by the Extended Offset
	// Table Lengths; 0 means no authoritative length is available.
	length uint64
}

func (p *PixelData) frameRanges(frameCount int) ([]fragmentRange, error) {
	if p == nil || p.sequence == nil {
		return nil, fmt.Errorf("encapsulated Pixel Data cannot be nil")
	}

	version := p.sequence.Version()
	// Cache by the requested count: 0 means "infer", and the inferred layout can
	// differ from a layout explicitly requested for another count.
	requested := frameCount
	p.cacheMu.Lock()
	if p.cacheValid && p.cacheVersion == version && p.cacheFrames == requested {
		ranges := p.cachedRanges
		p.cacheMu.Unlock()
		return ranges, nil
	}
	p.cacheMu.Unlock()

	source, offsets := p.currentOffsets()
	if source != noOffsets && frameCount < 1 {
		frameCount = len(offsets)
	}
	ranges, err := p.buildFrameRanges(frameCount, source, offsets)
	if err != nil {
		return nil, err
	}
	p.cacheMu.Lock()
	p.cachedRanges, p.cacheVersion, p.cacheFrames, p.cacheValid = ranges, version, requested, true
	p.cacheMu.Unlock()
	return ranges, nil
}

// buildFrameRanges derives the fragment range of every frame from the offset
// table and the fragment list.
func (p *PixelData) buildFrameRanges(frameCount int, source offsetSource, offsets []uint64) ([]fragmentRange, error) {
	fragments := p.sequence.Fragments()
	if len(fragments) == 0 {
		return nil, fmt.Errorf("no fragments available")
	}
	for i, fragment := range fragments {
		if fragment == nil {
			return nil, fmt.Errorf("fragment %d is nil", i)
		}
	}
	// Zero-length fragment items are non-conformant (PS3.5 A.4 requires at least
	// two bytes) but the parser tolerates them, so they contribute no bytes to a
	// frame instead of failing the whole read.

	if source == noOffsets {
		return rangesWithoutOffsets(fragments, frameCount, p.syntax)
	}
	if frameCount != len(offsets) {
		return nil, fmt.Errorf("offset table frames mismatch: expected %d, got %d entries", frameCount, len(offsets))
	}
	if len(offsets) == 0 || offsets[0] != 0 {
		return nil, fmt.Errorf("offset table must start at zero")
	}

	fragmentByOffset := make(map[uint64]int, len(fragments))
	var encodedLength uint64
	for i, fragment := range fragments {
		fragmentByOffset[encodedLength] = i
		valueLength := uint64(fragment.Size())
		if valueLength%2 != 0 {
			valueLength++
		}
		itemLength := uint64(8) + valueLength
		if encodedLength > math.MaxUint64-itemLength {
			return nil, fmt.Errorf("fragment offset overflow at index %d", i)
		}
		encodedLength += itemLength
	}

	ranges := make([]fragmentRange, frameCount)
	for frameIndex, startOffset := range offsets {
		start, ok := fragmentByOffset[startOffset]
		if !ok {
			return nil, fmt.Errorf("offset %d for frame %d does not align with a Fragment Item", startOffset, frameIndex)
		}
		endOffset := encodedLength
		if frameIndex+1 < len(offsets) {
			endOffset = offsets[frameIndex+1]
		}
		end := len(fragments)
		if endOffset != encodedLength {
			var found bool
			end, found = fragmentByOffset[endOffset]
			if !found {
				return nil, fmt.Errorf("offset %d for frame %d does not align with a Fragment Item", endOffset, frameIndex+1)
			}
		}
		if start >= end {
			return nil, fmt.Errorf("frame %d derived from offset table is empty", frameIndex)
		}
		var frameLength uint64
		if source == extendedOffsets {
			length := p.offsets.lengths[frameIndex]
			var payloadLength uint64
			for fragmentIndex := start; fragmentIndex < end; fragmentIndex++ {
				// Extended Offset Table Lengths exclude the trailing pad byte of an
				// odd-length fragment (PS3.3 Table C.7-11a), so do not round up.
				fragmentLength := uint64(fragments[fragmentIndex].Size())
				if payloadLength > math.MaxUint64-fragmentLength {
					return nil, fmt.Errorf("extended offset table length overflow for frame %d", frameIndex)
				}
				payloadLength += fragmentLength
			}
			// A padded last fragment stores one byte more than the frame length.
			paddedLastFragment := payloadLength == length+1 &&
				uint64(fragments[end-1].Size())%2 == 0
			if length == 0 || (length != payloadLength && !paddedLastFragment) {
				return nil, fmt.Errorf("extended offset table length %d for frame %d does not match Fragment Items", length, frameIndex)
			}
			frameLength = length
		}
		ranges[frameIndex] = fragmentRange{start: start, end: end, length: frameLength}
	}
	return ranges, nil
}

// currentOffsets returns the offset table to lay frames out with. A Basic Offset
// Table belongs to the Fragment Sequence and can be replaced after OpenDataset,
// so it is read fresh; EOT is a Dataset element, so it is a snapshot for the
// lifetime of this PixelData.
func (p *PixelData) currentOffsets() (offsetSource, []uint64) {
	if p.offsets.source == extendedOffsets {
		return extendedOffsets, p.offsets.offsets
	}
	basic := p.sequence.OffsetTable()
	if len(basic) == 0 {
		return noOffsets, nil
	}
	offsets := make([]uint64, len(basic))
	for i, value := range basic {
		offsets[i] = uint64(value)
	}
	return basicOffsets, offsets
}

func rangesWithoutOffsets(fragments []buffer.ByteBuffer, frameCount int, syntax *transfer.Syntax) ([]fragmentRange, error) {
	if frameCount < 1 {
		frameCount = len(fragments)
	}
	if frameCount == 1 {
		return []fragmentRange{{start: 0, end: len(fragments)}}, nil
	}
	if frameCount != len(fragments) {
		if ranges, ok := rangesFromFrameEndMarkers(fragments, frameCount, syntax); ok {
			return ranges, nil
		}
		return nil, fmt.Errorf(
			"cannot determine frame boundaries without BOT or EOT: %d frames use %d fragments",
			frameCount,
			len(fragments),
		)
	}
	ranges := make([]fragmentRange, frameCount)
	for i := range ranges {
		ranges[i] = fragmentRange{start: i, end: i + 1}
	}
	return ranges, nil
}

// rangesFromFrameEndMarkers splits fragments into frames at the end-of-stream
// marker of the compressed bit stream. PS3.5 A.4 allows an empty Basic Offset
// Table, so a sender may leave the frame boundaries implicit; codestreams in
// the JPEG transfer syntax family all terminate with FF D9, which cannot occur
// unescaped inside them, so the marker identifies the frame boundaries.
func rangesFromFrameEndMarkers(fragments []buffer.ByteBuffer, frameCount int, syntax *transfer.Syntax) ([]fragmentRange, bool) {
	if !usesFrameEndMarker(syntax) {
		return nil, false
	}
	capacity := frameCount
	if capacity > maxPreallocatedFrames {
		// Number of Frames is not yet validated against the fragment list.
		capacity = maxPreallocatedFrames
	}
	ranges := make([]fragmentRange, 0, capacity)
	start := 0
	previousEndedWithMarkerPrefix := false
	scratch := make([]byte, markerScanChunk)
	for index, fragment := range fragments {
		marker, endsWithPrefix, ok := fragmentHasEndMarker(fragment, previousEndedWithMarkerPrefix, scratch)
		if !ok {
			return nil, false
		}
		previousEndedWithMarkerPrefix = endsWithPrefix
		if marker {
			ranges = append(ranges, fragmentRange{start: start, end: index + 1})
			start = index + 1
		}
	}
	if len(ranges) != frameCount {
		return nil, false
	}
	if start != len(fragments) {
		// Trailing fragments after the last marker complete the last frame.
		ranges[len(ranges)-1].end = len(fragments)
	}
	return ranges, true
}

const (
	// markerScanChunk bounds the scratch window used to search a fragment for
	// the end-of-stream marker, so a large fragment is never copied in full just
	// to look for two bytes.
	markerScanChunk = 64 * 1024

	// maxPreallocatedFrames caps the frame range reservation derived from a
	// declared Number of Frames before that value is validated against the
	// fragment list.
	maxPreallocatedFrames = 1024
)

// fragmentHasEndMarker reports whether fragment contains the end-of-stream
// marker (or completes one split with the previous fragment) and whether it
// ends with the first marker byte. ok is false when the fragment cannot be
// read, which falls back to another boundary mechanism.
func fragmentHasEndMarker(fragment buffer.ByteBuffer, startsWithMarkerSuffix bool, scratch []byte) (contains, endsWithPrefix, ok bool) {
	size := fragment.Size()
	if size == 0 {
		return false, false, false
	}
	prefix := startsWithMarkerSuffix
	for offset := uint32(0); offset < size; {
		window := uint32(len(scratch))
		if remaining := size - offset; remaining < window {
			window = remaining
		}
		buf := scratch[:window]
		if err := fragment.GetByteRange(offset, window, buf); err != nil {
			return false, false, false
		}
		if prefix && buf[0] == frameEndMarker[1] {
			contains = true
		}
		if !contains {
			contains = bytes.Contains(buf, frameEndMarker[:])
		}
		prefix = buf[len(buf)-1] == frameEndMarker[0]
		offset += window
	}
	return contains, prefix, true
}

// frameEndMarker is the end-of-stream marker of the JPEG and JPEG 2000
// codestreams (JPEG EOI, JPEG 2000 EOC).
var frameEndMarker = [2]byte{0xff, 0xd9}

// usesFrameEndMarker reports whether the transfer syntax carries a codestream
// that ends with FF D9. Only JPEG, JPEG-LS, JPEG 2000 and HTJ2K codestreams do;
// MPEG, JPEG XL, JPIP reference and deflated payloads must use another
// boundary mechanism (PS3.5 A.4).
func usesFrameEndMarker(syntax *transfer.Syntax) bool {
	if syntax == nil {
		return false
	}
	_, ok := frameEndMarkerSyntaxes[syntax.UID().UID()]
	return ok
}

// frameEndMarkerSyntaxes lists the encapsulated transfer syntaxes whose
// codestream ends with an EOI/EOC marker (FF D9). Inside these codestreams an
// unescaped FF D9 can only be a marker, so it identifies a frame boundary.
var frameEndMarkerSyntaxes = map[string]struct{}{
	"1.2.840.10008.1.2.4.50":  {}, // JPEG Baseline (Process 1)
	"1.2.840.10008.1.2.4.51":  {}, // JPEG Extended (Process 2 & 4)
	"1.2.840.10008.1.2.4.52":  {}, // JPEG Extended (Process 3 & 5), retired
	"1.2.840.10008.1.2.4.53":  {}, // JPEG Spectral Selection, Non-Hierarchical 6 & 8, retired
	"1.2.840.10008.1.2.4.54":  {}, // JPEG Spectral Selection, Non-Hierarchical 7 & 9, retired
	"1.2.840.10008.1.2.4.55":  {}, // JPEG Full Progression, Non-Hierarchical 10 & 12, retired
	"1.2.840.10008.1.2.4.56":  {}, // JPEG Full Progression, Non-Hierarchical 11 & 13, retired
	"1.2.840.10008.1.2.4.57":  {}, // JPEG Lossless (Process 14)
	"1.2.840.10008.1.2.4.58":  {}, // JPEG Lossless (Process 15), retired
	"1.2.840.10008.1.2.4.59":  {}, // JPEG Extended, Hierarchical 16 & 18, retired
	"1.2.840.10008.1.2.4.60":  {}, // JPEG Extended, Hierarchical 17 & 19, retired
	"1.2.840.10008.1.2.4.61":  {}, // JPEG Spectral Selection, Hierarchical 20 & 22, retired
	"1.2.840.10008.1.2.4.62":  {}, // JPEG Spectral Selection, Hierarchical 21 & 23, retired
	"1.2.840.10008.1.2.4.63":  {}, // JPEG Full Progression, Hierarchical 24 & 26, retired
	"1.2.840.10008.1.2.4.64":  {}, // JPEG Full Progression, Hierarchical 25 & 27, retired
	"1.2.840.10008.1.2.4.65":  {}, // JPEG Lossless, Hierarchical 28, retired
	"1.2.840.10008.1.2.4.66":  {}, // JPEG Lossless, Hierarchical 29, retired
	"1.2.840.10008.1.2.4.70":  {}, // JPEG Lossless, SV1 (Process 14)
	"1.2.840.10008.1.2.4.80":  {}, // JPEG-LS Lossless
	"1.2.840.10008.1.2.4.81":  {}, // JPEG-LS Near-Lossless
	"1.2.840.10008.1.2.4.90":  {}, // JPEG 2000 Lossless
	"1.2.840.10008.1.2.4.91":  {}, // JPEG 2000
	"1.2.840.10008.1.2.4.92":  {}, // JPEG 2000 Part 2 Multi-component Lossless
	"1.2.840.10008.1.2.4.93":  {}, // JPEG 2000 Part 2 Multi-component
	"1.2.840.10008.1.2.4.201": {}, // HTJ2K Lossless
	"1.2.840.10008.1.2.4.202": {}, // HTJ2K Lossless with RPCL Options
	"1.2.840.10008.1.2.4.203": {}, // HTJ2K
}

func (p *PixelData) assembleFrame(frameRange fragmentRange, frameIndex int) ([]byte, error) {
	fragments := p.sequence.Fragments()
	total := 0
	for _, fragment := range fragments[frameRange.start:frameRange.end] {
		total += int(fragment.Size())
	}
	if total == 0 {
		return nil, fmt.Errorf("frame %d is empty", frameIndex)
	}
	// One allocation sized from the fragments, filled in place: appending each
	// fragment copied the whole frame twice.
	frame := make([]byte, total)
	offset := 0
	for _, fragment := range fragments[frameRange.start:frameRange.end] {
		size := fragment.Size()
		if size == 0 {
			continue
		}
		if err := fragment.GetByteRange(0, size, frame[offset:offset+int(size)]); err != nil {
			return nil, fmt.Errorf("read frame %d fragment: %w", frameIndex, err)
		}
		offset += int(size)
	}
	// Extended Offset Table Lengths exclude the fragment pad byte, so drop it.
	if frameRange.length > 0 && frameRange.length < uint64(len(frame)) {
		frame = frame[:frameRange.length]
	}
	return frame, nil
}

func readFrameOffsets(ds *dataset.Dataset) (frameOffsets, error) {
	offsetsElement, hasOffsets := ds.Get(tag.ExtendedOffsetTable)
	lengthsElement, hasLengths := ds.Get(tag.ExtendedOffsetTableLengths)
	if hasOffsets || hasLengths {
		if !hasOffsets || !hasLengths {
			return frameOffsets{}, fmt.Errorf("extended offset table and Extended Offset Table Lengths must both be present")
		}
		offsets, err := readUint64Values(ds, offsetsElement, "Extended Offset Table")
		if err != nil {
			return frameOffsets{}, err
		}
		lengths, err := readUint64Values(ds, lengthsElement, "Extended Offset Table Lengths")
		if err != nil {
			return frameOffsets{}, err
		}
		if len(offsets) == 0 || len(offsets) != len(lengths) {
			return frameOffsets{}, fmt.Errorf(
				"extended offset table entry mismatch: got %d offsets and %d lengths",
				len(offsets),
				len(lengths),
			)
		}
		return frameOffsets{source: extendedOffsets, offsets: offsets, lengths: lengths}, nil
	}
	return frameOffsets{source: noOffsets}, nil
}

func readUint64Values(ds *dataset.Dataset, valueElement element.Element, name string) ([]uint64, error) {
	value, ok := valueElement.(*element.OtherVeryLong)
	if !ok {
		return nil, fmt.Errorf("%s has unexpected VR/type %T", name, valueElement)
	}
	data := value.GetData()
	if len(data)%8 != 0 {
		return nil, fmt.Errorf("%s length %d is not divisible by 8", name, len(data))
	}
	order, known := element.NumericByteOrder(valueElement)
	if !known {
		order = binary.LittleEndian
		if syntax := ds.InternalTransferSyntax(); syntax != nil {
			order = syntax.Endian().ByteOrder()
		}
	}
	values := make([]uint64, len(data)/8)
	for i := range values {
		values[i] = order.Uint64(data[i*8:])
	}
	return values, nil
}

// IsPixelDataMetadataTag reports whether t belongs to the encapsulated Pixel
// Data representation and must be replaced or removed together.
func IsPixelDataMetadataTag(t *tag.Tag) bool {
	if t == nil {
		return false
	}
	value := t.ToUint32()
	return value == tag.PixelData.ToUint32() ||
		value == tag.ExtendedOffsetTable.ToUint32() ||
		value == tag.ExtendedOffsetTableLengths.ToUint32()
}
