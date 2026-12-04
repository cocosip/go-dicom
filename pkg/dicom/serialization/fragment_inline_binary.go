// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package serialization

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/io/buffer"
)

// fragmentSequenceOf returns the encapsulated fragment sequence carried by
// elem. FragmentSequence.Buffer returns nil, so callers that serialize a value
// have to read the Item stream through the fragment accessors instead.
func fragmentSequenceOf(elem element.Element) (*element.FragmentSequence, bool) {
	switch value := elem.(type) {
	case *element.OtherByteFragment:
		if value.FragmentSequence != nil {
			return value.FragmentSequence, true
		}
	case *element.OtherWordFragment:
		if value.FragmentSequence != nil {
			return value.FragmentSequence, true
		}
	case *element.FragmentSequence:
		if value != nil {
			return value, true
		}
	}
	return nil, false
}

// hasExtendedOffsetTable reports whether ds carries an Extended Offset Table.
//
// PS3.5 A.4: "a Basic Offset Table Item Value is not permitted when an Extended
// Offset Table (7FE0,0001) is present", which the writer already enforces.
func hasExtendedOffsetTable(ds *dataset.Dataset) bool {
	if ds == nil {
		return false
	}
	_, ok := ds.Get(tag.ExtendedOffsetTable)
	return ok
}

// writeEncapsulatedInlineBinary writes an encapsulated Pixel Data value as the
// PS3.5 A.4 Value Field quoted by PS3.18 F.2.7 and PS3.19 A.1.5.
//
// PS3.5 A.4 defines the encapsulated Value Field as a Sequence of Items: a
// Basic Offset Table Item, one Item per fragment, and a Sequence Delimiter Item.
// Every Item carries its own (FFFE,E000) tag and 4-byte length, and the sequence
// ends with (FFFE,E0DD). Both InlineBinary models define the value as that
// Value Field, so the Item tags and the delimiter are part of the encoding.
//
// The Basic Offset Table is derived from the fragment sizes before any fragment
// is read, so the value is written one fragment at a time instead of buffering a
// second copy of the whole Pixel Data. Empty fragments are omitted, matching the
// DICOM writer: PS3.5 A.4 requires an encoded fragment Item to hold at least two
// bytes, and the parser tolerates zero-length Items that it reads.
func writeEncapsulatedInlineBinary(out io.Writer, sequence *element.FragmentSequence, suppressBOT bool) error {
	if sequence == nil {
		return fmt.Errorf("element has no value buffer")
	}

	offsets, err := encodedOffsets(sequence, suppressBOT)
	if err != nil {
		return err
	}
	bot := make([]byte, 4*len(offsets))
	for index, offset := range offsets {
		binary.LittleEndian.PutUint32(bot[index*4:], offset)
	}
	if err := writeItem(out, 0xE000, bot); err != nil {
		return fmt.Errorf("basic offset table: %w", err)
	}

	for index := 0; index < sequence.FragmentCount(); index++ {
		fragment, err := sequence.GetFragment(index)
		if err != nil {
			return fmt.Errorf("fragment %d: %w", index+1, err)
		}
		data, err := readBufferData(fragment)
		if err != nil {
			return fmt.Errorf("fragment %d: %w", index+1, err)
		}
		// The Basic Offset Table above is derived from Size(), so a buffer whose
		// payload disagrees with its reported size would leave every later offset
		// wrong instead of merely truncating one fragment.
		if size := fragment.Size(); uint32(len(data)) != size { //nolint:gosec // buffer sizes are bounded by uint32
			return fmt.Errorf("fragment %d: buffer reports %d bytes but returned %d", index+1, size, len(data))
		}
		if len(data) == 0 {
			// The parser tolerates zero-length fragment Items; skip them so a file
			// the library can read can also be written back (PS3.5 A.4).
			continue
		}
		if len(data)%2 != 0 {
			// PS3.5 A.4: "All items containing an encoded fragment shall be made
			// of an even number of bytes greater or equal to two."
			data = append(data[:len(data):len(data)], 0)
		}
		if err := writeItem(out, 0xE000, data); err != nil {
			return fmt.Errorf("fragment %d: %w", index+1, err)
		}
	}

	// Sequence Delimiter Item (FFFE,E0DD) with a zero length.
	return writeItem(out, 0xE0DD, nil)
}

// encapsulatedValueLength returns the number of bytes writeEncapsulatedInlineBinary
// writes, so a buffered caller can reserve the space before encoding instead of
// growing the destination repeatedly.
func encapsulatedValueLength(sequence *element.FragmentSequence, suppressBOT bool) (int, error) {
	offsets, err := encodedOffsets(sequence, suppressBOT)
	if err != nil {
		return 0, err
	}
	total := uint64(8+8) + 4*uint64(len(offsets))
	for index := 0; index < sequence.FragmentCount(); index++ {
		fragment, err := sequence.GetFragment(index)
		if err != nil {
			return 0, fmt.Errorf("fragment %d: %w", index+1, err)
		}
		if fragment == nil {
			return 0, fmt.Errorf("fragment %d: element has no value buffer", index+1)
		}
		size := uint64(fragment.Size())
		if size == 0 {
			// Empty fragments are not encoded, so they contribute no Item.
			continue
		}
		total += 8 + size + size%2
	}
	// The caller reserves an int-sized buffer, and base64.EncodedLen takes an int.
	if total > uint64(math.MaxInt) {
		return 0, fmt.Errorf("encapsulated Pixel Data is too large to encode: %d bytes", total)
	}
	return int(total), nil
}

// encodedOffsets returns the Basic Offset Table values for the encoded Item
// lengths, or nil when the caller suppresses the table or the stored one does
// not describe exactly one Item per frame.
//
// The offsets describe the Item stream this function writes, not the stored
// values: an odd-length fragment grows by its padding byte (PS3.5 A.4), so
// copying the stored offsets would leave every later frame pointing one byte
// early.
func encodedOffsets(sequence *element.FragmentSequence, suppressBOT bool) ([]uint32, error) {
	if suppressBOT || sequence.FragmentCount() == 0 {
		return nil, nil
	}

	// Empty fragments are not encoded, so a stored table that describes the encoded
	// Items has one entry per non-empty fragment.
	encodedCount := 0
	for index := 0; index < sequence.FragmentCount(); index++ {
		fragment, err := sequence.GetFragment(index)
		if err != nil {
			return nil, fmt.Errorf("fragment %d: %w", index+1, err)
		}
		if fragment == nil {
			return nil, fmt.Errorf("fragment %d: element has no value buffer", index+1)
		}
		if fragment.Size() != 0 {
			encodedCount++
		}
	}
	if encodedCount == 0 || len(sequence.OffsetTable()) != encodedCount {
		return nil, nil
	}

	offsets := make([]uint32, 0, encodedCount)
	var running uint64
	for index := 0; index < sequence.FragmentCount(); index++ {
		fragment, err := sequence.GetFragment(index)
		if err != nil {
			return nil, fmt.Errorf("fragment %d: %w", index+1, err)
		}
		if fragment == nil {
			return nil, fmt.Errorf("fragment %d: element has no value buffer", index+1)
		}
		size := uint64(fragment.Size())
		if size == 0 {
			continue
		}
		if running > math.MaxUint32 {
			return nil, fmt.Errorf(
				"encapsulated Pixel Data exceeds the 4 GiB a Basic Offset Table can address " +
					"(PS3.5 A.4); use an Extended Offset Table")
		}
		offsets = append(offsets, uint32(running))
		// Each Item contributes an 8-byte header plus an even-length value.
		running += 8 + size + size%2
	}
	return offsets, nil
}

// writeItem writes one PS3.5 A.4 Item: the (FFFE,elementNumber) tag, the
// 4-byte Item length and the value.
func writeItem(out io.Writer, elementNumber uint16, value []byte) error {
	if uint64(len(value)) > math.MaxUint32 {
		return fmt.Errorf("item value of %d bytes exceeds the 4-byte Item length field", len(value))
	}
	var header [8]byte
	binary.LittleEndian.PutUint16(header[0:], 0xFFFE)
	binary.LittleEndian.PutUint16(header[2:], elementNumber)
	binary.LittleEndian.PutUint32(header[4:], uint32(len(value)))
	if _, err := out.Write(header[:]); err != nil {
		return err
	}
	if len(value) == 0 {
		return nil
	}
	_, err := out.Write(value)
	return err
}

// isEncapsulatedInlineBinary reports whether data starts with the Basic Offset
// Table Item tag that every PS3.5 A.4 encapsulated Value Field begins with.
//
// An encapsulated Value Field is always a Sequence of Items, so it starts with
// (FFFE,E000), while a native value is an arbitrary octet stream.
//
// ponytail: a native value whose first four bytes happen to be FE FF 00 E0 is
// misdetected. It then fails the Item-stream parse, is kept inline, and leaves
// the dataset without a transfer syntax, so a write cannot silently flatten it.
// Add a caller option if such a dataset shows up, since guessing is otherwise
// unwinnable from bytes alone.
func isEncapsulatedInlineBinary(data []byte) bool {
	return len(data) >= 4 &&
		binary.LittleEndian.Uint16(data[0:2]) == 0xFFFE &&
		binary.LittleEndian.Uint16(data[2:4]) == 0xE000
}

// looksLikeLegacyEncapsulatedInlineBinary reports whether data is laid out as the
// tagless Item stream that go-dicom v1.1.0 wrote: a 4-byte Basic Offset Table
// length, the table, then one 4-byte length and payload per fragment, with no
// (FFFE,E000) tags and no delimiter.
//
// A native Pixel Data value can begin with any bytes, so the layout is checked
// to the byte and every Item must be non-empty. A match is reported instead of
// being read as native: no header identifies a v1.1.0 document, and flattening
// one into native pixels would fabricate a file on the next write.
func looksLikeLegacyEncapsulatedInlineBinary(data []byte) bool {
	if len(data) < 8 {
		return false
	}
	// Compare in uint64: on a 32-bit platform int(uint32) can be negative, which
	// would index before the start of data below.
	botLength := uint64(binary.LittleEndian.Uint32(data))
	if botLength%4 != 0 || botLength > uint64(len(data)-4) {
		return false
	}
	offset := 4 + int(botLength)
	fragments := 0
	for offset < len(data) {
		if len(data)-offset < 4 {
			return false
		}
		length := uint64(binary.LittleEndian.Uint32(data[offset:]))
		offset += 4
		// v1.1.0 padded every fragment to an even length and never wrote an empty
		// Item; requiring both keeps zero-filled native values out.
		if length == 0 || length%2 != 0 || length > uint64(len(data)-offset) {
			return false
		}
		offset += int(length)
		fragments++
	}
	// A Basic Offset Table holds one entry per frame, and every frame has at least
	// one fragment, so more entries than fragments cannot be a real table.
	return offset == len(data) && fragments > 0 && botLength/4 <= uint64(fragments)
}

// parseEncapsulatedInlineBinary rebuilds a fragment sequence from the PS3.5 A.4
// Value Field that writeEncapsulatedInlineBinary produces.
//
// It is the inverse of that function and must stay next to it, so the two cannot
// drift apart. A stream that does not match the A.4 layout is an error rather
// than a flat buffer, because flattening it destroys the frame boundaries the
// document carried.
func parseEncapsulatedInlineBinary(t *tag.Tag, data []byte) (element.Element, error) {
	// Rebuild the concrete element type the rest of the module expects: the
	// parser and encapsulated.OpenDataset both switch on OtherByteFragment, not
	// on a bare FragmentSequence.
	//
	// PS3.5 A.4: "If encapsulated, it has the Value Representation OB", so this
	// never has to produce an OtherWordFragment.
	byteFragment := element.NewOtherByteFragment(t)
	sequence, result := byteFragment.FragmentSequence, element.Element(byteFragment)

	// Basic Offset Table Item (FFFE,E000).
	bot, err := readItemHeader(data, 0xE000, "basic offset table")
	if err != nil {
		return nil, err
	}
	payload := bot.payload
	if len(payload)%4 != 0 {
		return nil, fmt.Errorf("basic offset table length %d is not a multiple of 4 (PS3.5 A.4)", len(payload))
	}
	if len(payload) > 0 {
		offsets := make([]uint32, len(payload)/4)
		for i := range offsets {
			offsets[i] = binary.LittleEndian.Uint32(payload[i*4 : i*4+4])
		}
		sequence.SetOffsetTable(offsets)
	}

	rest := bot.remaining
	fragmentCount := 0
	for {
		if len(rest) == 0 {
			return nil, fmt.Errorf("encapsulated Pixel Data is missing its sequence delimitation item (FFFE,E0DD)")
		}
		if len(rest) < 4 {
			return nil, fmt.Errorf("item header is truncated: %d bytes remain", len(rest))
		}
		// The Sequence Delimiter Item ends the Value Field (PS3.5 A.4).
		if binary.LittleEndian.Uint16(rest[0:2]) == 0xFFFE &&
			binary.LittleEndian.Uint16(rest[2:4]) == 0xE0DD {
			delimiter, err := readItemHeader(rest, 0xE0DD, "sequence delimitation")
			if err != nil {
				return nil, err
			}
			if len(delimiter.payload) != 0 {
				return nil, fmt.Errorf("sequence delimitation item declares %d bytes, want 0", len(delimiter.payload))
			}
			if len(delimiter.remaining) != 0 {
				return nil, fmt.Errorf("value field continues %d bytes past the sequence delimitation item",
					len(delimiter.remaining))
			}
			if fragmentCount == 0 {
				return nil, fmt.Errorf("encapsulated Pixel Data carries no fragments")
			}
			return result, nil
		}
		item, err := readItemHeader(rest, 0xE000, "fragment")
		if err != nil {
			return nil, err
		}
		if len(item.payload)%2 != 0 {
			// PS3.5 A.4: "All items containing an encoded fragment shall be made
			// of an even number of bytes greater or equal to two."
			return nil, fmt.Errorf("fragment length %d is odd", len(item.payload))
		}
		// Copy so the sequence does not retain the whole decoded document.
		fragment := make([]byte, len(item.payload))
		copy(fragment, item.payload)
		sequence.AddFragment(buffer.NewMemory(fragment))
		fragmentCount++
		rest = item.remaining
	}
}

// itemHeader is one parsed PS3.5 A.4 Item: its value and the bytes after it.
type itemHeader struct {
	payload   []byte
	remaining []byte
}

// readItemHeader reads a (FFFE,want) Item tag and its 4-byte length from data.
func readItemHeader(data []byte, want uint16, what string) (itemHeader, error) {
	if len(data) < 8 {
		return itemHeader{}, fmt.Errorf("%s Item header is truncated: %d bytes remain", what, len(data))
	}
	group := binary.LittleEndian.Uint16(data[0:2])
	elementNumber := binary.LittleEndian.Uint16(data[2:4])
	if group != 0xFFFE || elementNumber != want {
		return itemHeader{}, fmt.Errorf("expected %s Item (FFFE,%04X), found (%04X,%04X)",
			what, want, group, elementNumber)
	}
	length := binary.LittleEndian.Uint32(data[4:8])
	if length == 0xFFFFFFFF {
		return itemHeader{}, fmt.Errorf("%s Item uses undefined length, which PS3.5 A.4 does not allow", what)
	}
	rest := data[8:]
	if uint64(len(rest)) < uint64(length) {
		return itemHeader{}, fmt.Errorf("%s Item declares %d bytes, only %d remain", what, length, len(rest))
	}
	return itemHeader{payload: rest[:length], remaining: rest[length:]}, nil
}
