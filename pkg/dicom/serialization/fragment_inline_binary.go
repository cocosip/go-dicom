// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package serialization

import (
	"encoding/binary"
	"fmt"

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

// encapsulatedInlineBinary encodes an encapsulated Pixel Data value as the
// PS3.5 A.4 Value Field quoted by PS3.18 F.2.7.
//
// PS3.5 A.4 defines the encapsulated Value Field as a Sequence of Items: a Basic
// Offset Table Item, one Item per fragment, and a Sequence Delimiter Item. Every
// Item carries its own (FFFE,E000) tag and 4-byte length, and the sequence ends
// with (FFFE,E0DD). PS3.18 F.2.7 defines InlineBinary as the base64 of exactly
// that Value Field, so the Item tags and the delimiter are part of the encoding.
// suppressBOT drops the Basic Offset Table values. PS3.5 A.4 forbids them when an
// Extended Offset Table (7FE0,0001) is present, which the writer also enforces.
func encapsulatedInlineBinary(sequence *element.FragmentSequence, suppressBOT bool) ([]byte, error) {
	if sequence == nil {
		return nil, fmt.Errorf("element has no value buffer")
	}

	// Read every fragment first: the offset table has to describe the encoded
	// Item lengths, and an odd-length fragment grows by its padding byte. Copying
	// the stored offsets would leave every later frame pointing one byte early.
	fragments := make([][]byte, 0, sequence.FragmentCount())
	for index := 0; index < sequence.FragmentCount(); index++ {
		fragment, err := sequence.GetFragment(index)
		if err != nil {
			return nil, fmt.Errorf("fragment %d: %w", index+1, err)
		}
		// Fragment buffers may be lazy or file backed, so read them one at a
		// time through the element accessor instead of touching internals.
		data, err := readBufferData(fragment)
		if err != nil {
			return nil, fmt.Errorf("fragment %d: %w", index+1, err)
		}
		if len(data)%2 != 0 {
			// PS3.5 A.4: "All items containing an encoded fragment shall be made
			// of an even number of bytes greater or equal to two."
			data = append(data[:len(data):len(data)], 0)
		}
		fragments = append(fragments, data)
	}

	storedOffsets := sequence.OffsetTable()
	if suppressBOT {
		storedOffsets = nil
	}
	// The table is only meaningful when it has one entry per fragment; a shorter
	// or empty table means "no offsets", which stays empty.
	var offsets []uint32
	if len(storedOffsets) == len(fragments) && len(fragments) > 0 {
		offsets = make([]uint32, 0, len(fragments))
		var running uint32
		for index, data := range fragments {
			offsets = append(offsets, running)
			if index < len(fragments)-1 {
				// Each Item contributes an 8-byte header plus its padded value.
				running += uint32(len(data)) + 8 //nolint:gosec // bounded by the buffer sizes
			}
		}
	}

	capacity := 8 + 4*len(offsets) + 8*len(fragments) + 8
	out := make([]byte, 0, capacity)

	// Basic Offset Table Item (FFFE,E000).
	out = binary.LittleEndian.AppendUint16(out, 0xFFFE)
	out = binary.LittleEndian.AppendUint16(out, 0xE000)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(offsets)*4)) //nolint:gosec // BOT length is bounded by fragment count
	for _, offset := range offsets {
		out = binary.LittleEndian.AppendUint32(out, offset)
	}

	for _, data := range fragments {
		out = binary.LittleEndian.AppendUint16(out, 0xFFFE)
		out = binary.LittleEndian.AppendUint16(out, 0xE000)
		out = binary.LittleEndian.AppendUint32(out, uint32(len(data))) //nolint:gosec // Item length is bounded by the buffer size
		out = append(out, data...)
	}

	// Sequence Delimiter Item (FFFE,E0DD) with a zero length.
	out = binary.LittleEndian.AppendUint16(out, 0xFFFE)
	out = binary.LittleEndian.AppendUint16(out, 0xE0DD)
	out = binary.LittleEndian.AppendUint32(out, 0)
	return out, nil
}

// isEncapsulatedInlineBinary reports whether data starts with the Basic Offset
// Table Item tag that every PS3.5 A.4 encapsulated Value Field begins with.
//
// An encapsulated Value Field is always a Sequence of Items, so it starts with
// (FFFE,E000), while a native value is an arbitrary octet stream.
//
// ponytail: a native value whose first four bytes happen to be FE FF 00 E0 is
// misdetected. It then fails the Item-stream parse and produces an error rather
// than silent corruption, so the failure is loud; the alternative is requiring
// the caller to pass a transfer syntax. Add that option if such a dataset shows
// up, since guessing is otherwise unwinnable from bytes alone.
func isEncapsulatedInlineBinary(data []byte) bool {
	return len(data) >= 4 &&
		binary.LittleEndian.Uint16(data[0:2]) == 0xFFFE &&
		binary.LittleEndian.Uint16(data[2:4]) == 0xE000
}

// parseEncapsulatedInlineBinary rebuilds a fragment sequence from the PS3.5 A.4
// Value Field that encapsulatedInlineBinary produces.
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
