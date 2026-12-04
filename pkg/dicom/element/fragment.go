// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package element

import (
	"fmt"
	"math"
	"sync/atomic"

	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/io/buffer"
)

// Compile-time checks to ensure fragment types implement Element interface
var _ Element = (*FragmentSequence)(nil)
var _ Element = (*OtherByteFragment)(nil)
var _ Element = (*OtherWordFragment)(nil)

// FragmentSequence represents a DICOM fragment sequence used for encapsulated pixel data.
// This is typically used for compressed image formats like JPEG, JPEG 2000, JPEG-LS, and RLE.
//
// Structure:
// - First item: Offset Table (optional, can be empty)
// - Subsequent items: Compressed frame fragments
// - Terminated by Sequence Delimitation Item
//
// A FragmentSequence is not safe for concurrent mutation: no reader may run while
// AddFragment or SetOffsetTable is in progress. Version is atomic so a derived
// cache can revalidate after the owner has finished changing the sequence.
type FragmentSequence struct {
	tag         *tag.Tag
	vr          *vr.VR
	offsetTable []uint32            // Offset table for multi-frame images
	fragments   []buffer.ByteBuffer // Fragment data buffers
	// version counts structural mutations. Consumers that derive layout from
	// the fragment list can cache it and revalidate with Version.
	version atomic.Uint64
}

// NewFragmentSequence creates a new fragment sequence element.
func NewFragmentSequence(t *tag.Tag, vrValue *vr.VR) *FragmentSequence {
	return &FragmentSequence{
		tag:         t,
		vr:          vrValue,
		offsetTable: []uint32{},
		fragments:   []buffer.ByteBuffer{},
	}
}

// Tag returns the DICOM tag.
func (f *FragmentSequence) Tag() *tag.Tag {
	return f.tag
}

// ValueRepresentation returns the VR.
func (f *FragmentSequence) ValueRepresentation() *vr.VR {
	return f.vr
}

// Buffer returns nil as fragment sequences don't have a single buffer.
func (f *FragmentSequence) Buffer() buffer.ByteBuffer {
	return nil
}

// Length returns the total length of the fragment values, including the padding
// byte that PS3.5 A.4 requires for every odd-length Item, saturated at
// MaxUint32. It does not count the 8-byte Item headers; an encapsulated Value
// Field has an undefined length, so no caller encodes this number.
//
// Saturation keeps an aggregate above 4 GiB from wrapping to a small, misleading
// number.
func (f *FragmentSequence) Length() uint32 {
	var total uint64
	for _, frag := range f.fragments {
		size := uint64(frag.Size())
		total += size + size%2
	}
	if total > math.MaxUint32 {
		return math.MaxUint32
	}
	return uint32(total)
}

// Validate checks if the fragment sequence is valid.
func (f *FragmentSequence) Validate() error {
	if f.tag == nil {
		return fmt.Errorf("fragment sequence has nil tag")
	}
	if f.vr != vr.OB && f.vr != vr.OW {
		return fmt.Errorf("fragment sequence must have VR of OB or OW, got %v", f.vr)
	}
	return nil
}

// OffsetTable returns a copy of the offset table.
//
// The offset table contains byte offsets to the first fragment of each frame.
// For single-frame images, this may be empty. A copy keeps an in-place edit from
// changing the encoded layout without bumping Version; use SetOffsetTable.
func (f *FragmentSequence) OffsetTable() []uint32 {
	offsets := make([]uint32, len(f.offsetTable))
	copy(offsets, f.offsetTable)
	return offsets
}

// SetOffsetTable sets the offset table.
func (f *FragmentSequence) SetOffsetTable(offsets []uint32) {
	f.offsetTable = make([]uint32, len(offsets))
	copy(f.offsetTable, offsets)
	f.version.Add(1)
}

// Fragments returns all fragment buffers. The returned slice aliases the
// sequence and must not be modified; use AddFragment to extend the sequence so
// cached layout derivations see the new Version.
func (f *FragmentSequence) Fragments() []buffer.ByteBuffer {
	return f.fragments
}

// AddFragment adds a fragment buffer to the sequence.
func (f *FragmentSequence) AddFragment(fragment buffer.ByteBuffer) {
	f.fragments = append(f.fragments, fragment)
	f.version.Add(1)
}

// Version returns a counter that changes whenever the fragment list or the
// offset table is mutated, so a cached derivation of the encapsulated layout
// can tell when it must be rebuilt.
func (f *FragmentSequence) Version() uint64 {
	return f.version.Load()
}

// FragmentCount returns the number of fragments.
func (f *FragmentSequence) FragmentCount() int {
	return len(f.fragments)
}

// GetFragment returns the fragment at the specified index.
func (f *FragmentSequence) GetFragment(index int) (buffer.ByteBuffer, error) {
	if index < 0 || index >= len(f.fragments) {
		return nil, fmt.Errorf("fragment index %d out of range [0, %d)", index, len(f.fragments))
	}
	return f.fragments[index], nil
}

// Count returns the number of fragments (for VM compatibility).
func (f *FragmentSequence) Count() int {
	return len(f.fragments)
}

// String returns a single-line tag/VR/value representation of the fragment sequence.
func (f *FragmentSequence) String() string {
	return Summary(f)
}

// OtherByteFragment represents a fragment sequence with VR = OB.
type OtherByteFragment struct {
	*FragmentSequence
}

// NewOtherByteFragment creates a new OB fragment sequence.
func NewOtherByteFragment(t *tag.Tag) *OtherByteFragment {
	return &OtherByteFragment{
		FragmentSequence: NewFragmentSequence(t, vr.OB),
	}
}

// OtherWordFragment represents a fragment sequence with VR = OW.
type OtherWordFragment struct {
	*FragmentSequence
}

// NewOtherWordFragment creates a new OW fragment sequence.
func NewOtherWordFragment(t *tag.Tag) *OtherWordFragment {
	return &OtherWordFragment{
		FragmentSequence: NewFragmentSequence(t, vr.OW),
	}
}
