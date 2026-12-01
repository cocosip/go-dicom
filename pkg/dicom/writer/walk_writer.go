// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package writer

import (
	"fmt"
	"math"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/io/buffer"
)

type walkLengths struct {
	sequences map[string]uint32
	items     map[string]uint32
}

type lengthFrame struct {
	kind                   dataset.WalkEventKind
	path                   string
	content                uint64
	fragments              *element.FragmentSequence
	hasExtendedOffsetTable bool
}

type walkLengthCalculator struct {
	writer  *Writer
	root    *dataset.Dataset
	lengths *walkLengths
	frames  []lengthFrame
	skipped map[string]dataset.WalkEventKind
}

func (w *Writer) calculateWalkLengths(ds *dataset.Dataset) (*walkLengths, error) {
	lengths := &walkLengths{
		sequences: make(map[string]uint32),
		items:     make(map[string]uint32),
	}
	calculator := &walkLengthCalculator{
		writer:  w,
		root:    ds,
		lengths: lengths,
		frames:  []lengthFrame{{kind: dataset.WalkInvalid}},
		skipped: make(map[string]dataset.WalkEventKind),
	}
	if err := dataset.Walk(ds, calculator.visit); err != nil {
		return nil, fmt.Errorf("failed to calculate encoded lengths: %w", err)
	}
	if len(calculator.frames) != 1 {
		return nil, fmt.Errorf("unbalanced Dataset walk while calculating encoded lengths")
	}
	return lengths, nil
}

func (c *walkLengthCalculator) visit(event dataset.WalkEvent) (dataset.WalkAction, error) {
	// The path is only needed to key sequence, item and fragment lengths.
	// Formatting it for every element made WalkElement pay for a tag string join
	// it never uses.
	if event.Kind == dataset.WalkElement {
		if c.writer.skipRootElement(c.root, event) {
			return dataset.WalkContinue, nil
		}
		length, err := c.writer.encodedElementLength(event.Element)
		if err != nil {
			return dataset.WalkContinue, err
		}
		return dataset.WalkContinue, c.add(length)
	}

	path := dataset.FormatPath(event.Path)
	switch event.Kind {
	case dataset.WalkSequenceBegin:
		if c.writer.skipRootElement(c.root, event) {
			c.skipped[path] = event.Kind
			return dataset.WalkSkipChildren, nil
		}
		c.frames = append(c.frames, lengthFrame{kind: event.Kind, path: path})

	case dataset.WalkSequenceItemBegin:
		c.frames = append(c.frames, lengthFrame{kind: event.Kind, path: path})

	case dataset.WalkSequenceItemEnd:
		frame, err := c.pop(dataset.WalkSequenceItemBegin, path)
		if err != nil {
			return dataset.WalkContinue, err
		}
		total := uint64(8) + frame.content
		if c.writer.explicitLengthSequenceItems {
			content, lengthErr := uint32Length(frame.content, "sequence item", path)
			if lengthErr != nil {
				return dataset.WalkContinue, lengthErr
			}
			c.lengths.items[path] = content
		} else {
			// Undefined-length items are delimited, not length-prefixed, so a
			// content larger than 4 GiB is legal and must not be rejected.
			total += 8
		}
		return dataset.WalkContinue, c.add(total)

	case dataset.WalkSequenceEnd:
		if c.consumeSkipped(path, dataset.WalkSequenceBegin) {
			return dataset.WalkContinue, nil
		}
		frame, err := c.pop(dataset.WalkSequenceBegin, path)
		if err != nil {
			return dataset.WalkContinue, err
		}
		total := uint64(c.writer.elementHeaderLength(vr.SQ)) + frame.content
		if c.writer.explicitLengthSequences {
			content, lengthErr := uint32Length(frame.content, "sequence", path)
			if lengthErr != nil {
				return dataset.WalkContinue, lengthErr
			}
			c.lengths.sequences[path] = content
		} else {
			// Undefined-length sequences are delimited, not length-prefixed, so
			// a content larger than 4 GiB is legal and must not be rejected.
			total += 8
		}
		return dataset.WalkContinue, c.add(total)

	case dataset.WalkFragmentBegin:
		if c.writer.skipRootElement(c.root, event) {
			c.skipped[path] = event.Kind
			return dataset.WalkSkipChildren, nil
		}
		fragments, ok := event.Element.(*element.FragmentSequence)
		if !ok || fragments == nil {
			return dataset.WalkContinue, fmt.Errorf("fragment event contains %T", event.Element)
		}
		c.frames = append(c.frames, lengthFrame{
			kind:                   event.Kind,
			path:                   path,
			fragments:              fragments,
			hasExtendedOffsetTable: hasExtendedOffsetTable(event.Dataset),
		})

	case dataset.WalkFragmentItem:
		if event.Fragment == nil {
			return dataset.WalkContinue, fmt.Errorf("fragment item buffer is nil")
		}
		length := uint64(event.Fragment.Size())
		if length == 0 {
			// The encoder skips empty fragment items (the parser tolerates
			// them), so they contribute no bytes to the enclosing length.
			return dataset.WalkContinue, nil
		}
		if length%2 != 0 {
			length++
		}
		return dataset.WalkContinue, c.add(8 + length)

	case dataset.WalkFragmentEnd:
		if c.consumeSkipped(path, dataset.WalkFragmentBegin) {
			return dataset.WalkContinue, nil
		}
		frame, err := c.pop(dataset.WalkFragmentBegin, path)
		if err != nil {
			return dataset.WalkContinue, err
		}
		offsetCount := len(frame.fragments.OffsetTable())
		if frame.hasExtendedOffsetTable {
			// PS3.5 A.4: the Basic Offset Table Item Length is zero when an
			// Extended Offset Table is present.
			offsetCount = 0
		}
		total := uint64(c.writer.elementHeaderLength(fragmentValueRepresentation(frame.fragments))) +
			8 + uint64(offsetCount)*4 + frame.content + 8
		return dataset.WalkContinue, c.add(total)
	}
	return dataset.WalkContinue, nil
}

func (c *walkLengthCalculator) add(length uint64) error {
	if len(c.frames) == 0 || math.MaxUint64-c.frames[len(c.frames)-1].content < length {
		return fmt.Errorf("encoded length overflow")
	}
	c.frames[len(c.frames)-1].content += length
	return nil
}

func (c *walkLengthCalculator) pop(kind dataset.WalkEventKind, path string) (lengthFrame, error) {
	if len(c.frames) <= 1 {
		return lengthFrame{}, fmt.Errorf("unexpected %s end at %s", kind, path)
	}
	last := len(c.frames) - 1
	frame := c.frames[last]
	c.frames = c.frames[:last]
	if frame.kind != kind || frame.path != path {
		return lengthFrame{}, fmt.Errorf("unbalanced %s at %s", kind, path)
	}
	return frame, nil
}

func (c *walkLengthCalculator) consumeSkipped(path string, kind dataset.WalkEventKind) bool {
	if c.skipped[path] != kind {
		return false
	}
	delete(c.skipped, path)
	return true
}

func uint32Length(length uint64, name, path string) (uint32, error) {
	// 0xFFFFFFFF is the undefined-length sentinel (PS3.5 7.5); an explicit
	// length must never encode it without the required delimitation items.
	if length >= math.MaxUint32 {
		return 0, fmt.Errorf("%s at %s exceeds maximum encoded explicit length", name, path)
	}
	return uint32(length), nil
}

func (w *Writer) encodedElementLength(elem element.Element) (uint64, error) {
	if elem == nil || elem.ValueRepresentation() == nil {
		return 0, fmt.Errorf("element or value representation is nil")
	}
	valueLength := uint64(0)
	if elem.Buffer() != nil {
		valueLength = uint64(elem.Buffer().Size())
	}
	if valueLength%2 != 0 {
		valueLength++
	}
	return uint64(w.elementHeaderLength(elem.ValueRepresentation())) + valueLength, nil
}

func (w *Writer) elementHeaderLength(valueRepresentation *vr.VR) uint32 {
	if !w.isExplicitVR || valueRepresentation.Is16bitLength() {
		return 8
	}
	return 12
}

func (w *Writer) skipRootElement(root *dataset.Dataset, event dataset.WalkEvent) bool {
	if event.Element == nil || event.Element.Tag() == nil {
		return false
	}
	t := event.Element.Tag()
	// File Meta Information (Group 0002) is only ever written at the root by the
	// writer itself, never as part of an encoded dataset.
	if event.Dataset == root && t.Group() == 0x0002 {
		return true
	}
	// Group Length (gggg,0000) elements may appear at any nesting depth; never
	// emit their (possibly stale) values unless the caller asked to keep them.
	return !w.keepGroupLengths && t.Element() == 0x0000
}

type walkDatasetEncoder struct {
	writer  *Writer
	root    *dataset.Dataset
	lengths *walkLengths
	skipped map[string]dataset.WalkEventKind
}

func (w *Writer) writeDatasetWithWalk(ds *dataset.Dataset, lengths *walkLengths) error {
	encoder := &walkDatasetEncoder{
		writer:  w,
		root:    ds,
		lengths: lengths,
		skipped: make(map[string]dataset.WalkEventKind),
	}
	if err := dataset.Walk(ds, encoder.visit); err != nil {
		return fmt.Errorf("failed to encode Dataset walk: %w", err)
	}
	return nil
}

func (e *walkDatasetEncoder) visit(event dataset.WalkEvent) (dataset.WalkAction, error) {
	// Path strings are only needed to key sequence/item lengths and skipped
	// containers; formatting them for every element made WalkElement pay for a
	// tag string join it never uses.
	switch event.Kind {
	case dataset.WalkElement:
		if e.writer.skipRootElement(e.root, event) {
			return dataset.WalkContinue, nil
		}
		return dataset.WalkContinue, e.writer.writeElementIn(event.Element, event.Dataset)

	case dataset.WalkSequenceBegin:
		if e.writer.skipRootElement(e.root, event) {
			e.skipped[dataset.FormatPath(event.Path)] = event.Kind
			return dataset.WalkSkipChildren, nil
		}
		sequence := event.Element.(*dataset.Sequence)
		if err := e.writer.writeTag(sequence.Tag()); err != nil {
			return dataset.WalkContinue, fmt.Errorf("failed to write sequence tag %s: %w", sequence.Tag(), err)
		}
		if e.writer.isExplicitVR {
			if err := e.writer.writeVR(vr.SQ); err != nil {
				return dataset.WalkContinue, fmt.Errorf("failed to write SQ VR: %w", err)
			}
		}
		length := uint32(math.MaxUint32)
		if e.writer.explicitLengthSequences {
			length = e.lengths.sequences[dataset.FormatPath(event.Path)]
		}
		return dataset.WalkContinue, e.writer.writeLength(vr.SQ, length)

	case dataset.WalkSequenceItemBegin:
		if err := e.writer.observeSequenceItem(event.Element.Tag(), event.Dataset); err != nil {
			return dataset.WalkContinue, err
		}
		if err := e.writer.writeTag(tag.New(0xFFFE, 0xE000)); err != nil {
			return dataset.WalkContinue, err
		}
		length := uint32(math.MaxUint32)
		if e.writer.explicitLengthSequenceItems {
			length = e.lengths.items[dataset.FormatPath(event.Path)]
		}
		return dataset.WalkContinue, e.writer.writeUint32(length)

	case dataset.WalkSequenceItemEnd:
		if e.writer.explicitLengthSequenceItems {
			return dataset.WalkContinue, nil
		}
		return dataset.WalkContinue, e.writer.writeDelimiter(0xE00D)

	case dataset.WalkSequenceEnd:
		if len(e.skipped) > 0 && e.consumeSkipped(dataset.FormatPath(event.Path), dataset.WalkSequenceBegin) {
			return dataset.WalkContinue, nil
		}
		if e.writer.explicitLengthSequences {
			return dataset.WalkContinue, nil
		}
		return dataset.WalkContinue, e.writer.writeDelimiter(0xE0DD)

	case dataset.WalkFragmentBegin:
		if e.writer.skipRootElement(e.root, event) {
			e.skipped[dataset.FormatPath(event.Path)] = event.Kind
			return dataset.WalkSkipChildren, nil
		}
		fragments := event.Element.(*element.FragmentSequence)
		return dataset.WalkContinue, e.writer.writeFragmentBegin(fragments, hasExtendedOffsetTable(event.Dataset))

	case dataset.WalkFragmentItem:
		return dataset.WalkContinue, e.writer.writeFragmentItem(event.Fragment)

	case dataset.WalkFragmentEnd:
		if len(e.skipped) > 0 && e.consumeSkipped(dataset.FormatPath(event.Path), dataset.WalkFragmentBegin) {
			return dataset.WalkContinue, nil
		}
		return dataset.WalkContinue, e.writer.writeDelimiter(0xE0DD)
	}
	return dataset.WalkContinue, nil
}

func (e *walkDatasetEncoder) consumeSkipped(path string, kind dataset.WalkEventKind) bool {
	if e.skipped[path] != kind {
		return false
	}
	delete(e.skipped, path)
	return true
}

func (w *Writer) writeDelimiter(elementNumber uint16) error {
	if err := w.writeTag(tag.New(0xFFFE, elementNumber)); err != nil {
		return err
	}
	return w.writeUint32(0)
}

func (w *Writer) writeFragmentBegin(fs *element.FragmentSequence, hasExtendedOffsetTable bool) error {
	valueRepresentation := fragmentValueRepresentation(fs)
	if err := w.writeTag(fs.Tag()); err != nil {
		return fmt.Errorf("failed to write fragment sequence tag: %w", err)
	}
	if w.isExplicitVR {
		if err := w.writeVR(valueRepresentation); err != nil {
			return fmt.Errorf("failed to write fragment sequence VR: %w", err)
		}
	}
	if err := w.writeLength(valueRepresentation, math.MaxUint32); err != nil {
		return fmt.Errorf("failed to write undefined fragment length: %w", err)
	}
	if err := w.writeTag(tag.New(0xFFFE, 0xE000)); err != nil {
		return fmt.Errorf("failed to write offset table item tag: %w", err)
	}

	offsets := fs.OffsetTable()
	if hasExtendedOffsetTable {
		// PS3.5 A.4: a Basic Offset Table Item Value is not permitted when an
		// Extended Offset Table (7FE0,0001) is present.
		offsets = nil
	} else if err := validateBasicOffsetTable(offsets, fs.Fragments()); err != nil {
		return err
	}
	if len(offsets) > int(math.MaxUint32/4) {
		return fmt.Errorf("offset table too large: %d entries", len(offsets))
	}
	if err := w.writeUint32(uint32(len(offsets)) * 4); err != nil { // #nosec G115 -- checked above
		return fmt.Errorf("failed to write offset table length: %w", err)
	}
	for _, offset := range offsets {
		if err := w.writeUint32(offset); err != nil {
			return fmt.Errorf("failed to write offset value: %w", err)
		}
	}
	return nil
}

// fragmentValueRepresentation returns the VR to encode for an encapsulated
// fragment sequence. PS3.5 A.4 requires OB for all encapsulated Pixel Data;
// callers that built the element with OW are normalized to OB on write.
func fragmentValueRepresentation(fs *element.FragmentSequence) *vr.VR {
	if fs != nil && fs.ValueRepresentation() == vr.OW {
		return vr.OB
	}
	if fs == nil {
		return nil
	}
	return fs.ValueRepresentation()
}

// validateBasicOffsetTable checks caller-supplied Basic Offset Table values
// against the fragment layout that will be encoded. Every entry must be the
// byte offset (measured from the first Fragment Item Tag) of a Fragment Item;
// the first entry must be zero (PS3.5 A.4).
func validateBasicOffsetTable(offsets []uint32, fragments []buffer.ByteBuffer) error {
	if len(offsets) == 0 {
		return nil
	}
	if offsets[0] != 0 {
		return fmt.Errorf("basic offset table first entry must be 0, got %d", offsets[0])
	}
	if len(offsets) > len(fragments) {
		return fmt.Errorf("basic offset table has %d entries but only %d fragments", len(offsets), len(fragments))
	}
	next := 0
	var fragmentOffset uint64
	for _, fragment := range fragments {
		if fragment == nil {
			return fmt.Errorf("fragment item is nil")
		}
		fragmentLength := uint64(fragment.Size())
		if fragmentLength == 0 {
			// Empty fragments are not encoded, so they occupy no offset.
			continue
		}
		if next < len(offsets) && uint64(offsets[next]) == fragmentOffset {
			next++
		}
		if fragmentLength%2 != 0 {
			fragmentLength++
		}
		fragmentOffset += 8 + fragmentLength
	}
	if next < len(offsets) {
		return fmt.Errorf("basic offset table entry %d (%d) does not point at a Fragment Item Tag", next, offsets[next])
	}
	return nil
}

func hasExtendedOffsetTable(ds *dataset.Dataset) bool {
	return ds != nil && ds.Contains(tag.ExtendedOffsetTable)
}

func (w *Writer) writeFragmentItem(fragment buffer.ByteBuffer) error {
	if fragment == nil {
		return fmt.Errorf("fragment buffer is nil")
	}
	length := fragment.Size()
	if length == 0 {
		// The parser tolerates zero-length fragment items; skip them so a file
		// the library can read can also be written back.
		return nil
	}
	paddedLength := length
	if length%2 != 0 {
		if length == math.MaxUint32 {
			return fmt.Errorf("fragment is too large to pad")
		}
		paddedLength++
	}
	if err := w.writeTag(tag.New(0xFFFE, 0xE000)); err != nil {
		return fmt.Errorf("failed to write fragment item tag: %w", err)
	}
	if err := w.writeUint32(paddedLength); err != nil {
		return fmt.Errorf("failed to write fragment length: %w", err)
	}
	written, err := fragment.WriteTo(w.writer)
	if err != nil {
		return fmt.Errorf("failed to write fragment data: %w", err)
	}
	if written != int64(length) {
		return fmt.Errorf("short fragment write: wrote %d bytes, expected %d", written, length)
	}
	if length%2 != 0 {
		return writeAll(w.writer, []byte{0})
	}
	return nil
}
