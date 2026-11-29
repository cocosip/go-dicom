// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package serialization

import (
	"encoding/binary"
	"fmt"

	"github.com/cocosip/go-dicom/pkg/dicom/element"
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

// encapsulatedInlineBinary encodes an encapsulated Pixel Data value as the Item
// stream that PS3.18 F.2.7 and PS3.19 A.1.5 quote for InlineBinary: a
// little-endian uint32 Basic Offset Table item length followed by the table,
// then one Item per fragment with a little-endian uint32 length and the
// fragment bytes, each value padded to an even length (PS3.5 A.4).
func encapsulatedInlineBinary(sequence *element.FragmentSequence) ([]byte, error) {
	if sequence == nil {
		return nil, fmt.Errorf("element has no value buffer")
	}

	offsets := sequence.OffsetTable()
	capacity := 4 + 4*len(offsets) + 4*sequence.FragmentCount() + int(sequence.Length())
	out := make([]byte, 0, capacity)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(offsets)*4)) //nolint:gosec // BOT length is bounded by fragment count
	for _, offset := range offsets {
		out = binary.LittleEndian.AppendUint32(out, offset)
	}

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
			// PS3.5 A.4: the value of an encapsulated Item is padded to an even
			// length, and the Item length includes that padding byte.
			data = append(data[:len(data):len(data)], 0)
		}
		out = binary.LittleEndian.AppendUint32(out, uint32(len(data))) //nolint:gosec // Item length is bounded by the buffer size
		out = append(out, data...)
	}
	return out, nil
}
