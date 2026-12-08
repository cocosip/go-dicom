// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

// Package element provides DICOM element types and interfaces.
package element

import (
	"encoding/binary"
	"fmt"

	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/io/buffer"
)

var _ Element = (*base)(nil)

// Element is the interface for all DICOM elements.
//
// A DICOM element represents a single data element in a DICOM dataset.
// Each element has a tag, a value representation (VR), and binary data
// stored in a ByteBuffer.
type Element interface {
	// Tag returns the DICOM tag associated with this element.
	Tag() *tag.Tag

	// ValueRepresentation returns the VR of this element.
	ValueRepresentation() *vr.VR

	// Buffer returns the binary data buffer for this element.
	Buffer() buffer.ByteBuffer

	// Length returns the length of the element's data in bytes.
	Length() uint32

	// Count returns the number of values in this element.
	// For example, a multi-valued string element returns the number of strings.
	Count() int

	// String returns a string representation of the element for debugging.
	String() string

	// Validate checks if the element's data is valid according to DICOM rules.
	Validate() error
}

type valueValidator interface {
	validateValue() error
}

// ValidateValue validates an element's value regardless of the legacy global
// VR validation switch. External Element implementations fall back to their
// public Validate method.
func ValidateValue(elem Element) error {
	if elem == nil {
		return fmt.Errorf("cannot validate nil element")
	}
	if validator, ok := elem.(valueValidator); ok {
		return validator.validateValue()
	}
	return elem.Validate()
}

// base provides common functionality for all DICOM elements.
type base struct {
	tag    *tag.Tag
	vr     *vr.VR
	buffer buffer.ByteBuffer
	// byteOrder is used by numeric-like VRs when decoding values from Buffer().
	// Most DICOM datasets are little-endian; parser overrides this for big-endian inputs.
	byteOrder binary.ByteOrder
}

// newBase creates a new base element with the given tag, VR, and buffer.
func newBase(t *tag.Tag, v *vr.VR, buf buffer.ByteBuffer) *base {
	if buf == nil {
		buf = buffer.Empty
	}
	return &base{tag: t, vr: v, buffer: buf}
}

// newBaseWithByteOrder creates a new base element with explicit byte order.
func newBaseWithByteOrder(t *tag.Tag, v *vr.VR, buf buffer.ByteBuffer, order binary.ByteOrder) *base {
	if buf == nil {
		buf = buffer.Empty
	}
	return &base{
		tag:       t,
		vr:        v,
		buffer:    buf,
		byteOrder: order,
	}
}

// Tag returns the tag associated with this element.
func (e *base) Tag() *tag.Tag {
	return e.tag
}

// ValueRepresentation returns the VR of this element.
func (e *base) ValueRepresentation() *vr.VR {
	return e.vr
}

// Buffer returns the binary data buffer for this element.
func (e *base) Buffer() buffer.ByteBuffer {
	return e.buffer
}

// Length returns the length of the element's data in bytes.
func (e *base) Length() uint32 {
	if e.buffer == nil {
		return 0
	}
	return e.buffer.Size()
}

// String returns a single-line tag/VR/value representation of the element.
func (e *base) String() string {
	return Summary(e)
}

// Validate performs basic validation.
// Subclasses should override this to add type-specific validation.
func (e *base) Validate() error {
	// Check if VR matches the tag's expected VR
	// (This would require dictionary lookup, which we'll add later)
	return nil
}

func (e *base) validateValue() error {
	return e.Validate()
}

// Count returns the number of values in this element.
// For example, a multi-valued string element returns the number of strings.
func (e *base) Count() int {
	return 1
}

// SetNumericByteOrder sets the byte order used when decoding numeric values
// from the element's buffer. This is primarily used by the parser for
// big-endian transfer syntaxes. Elements that do not embed base (e.g., Sequence)
// silently ignore this call.
func (e *base) SetNumericByteOrder(order binary.ByteOrder) {
	if order == nil {
		order = binary.LittleEndian
	}
	e.byteOrder = order
}

func (e *base) getByteOrder() binary.ByteOrder {
	if e.byteOrder == nil {
		return binary.LittleEndian
	}
	return e.byteOrder
}

func (e *base) numericByteOrder() (binary.ByteOrder, bool) {
	if e == nil || e.byteOrder == nil {
		return nil, false
	}
	return e.byteOrder, true
}

// NumericByteOrder returns the byte order used by an element's numeric value
// buffer and whether that order was explicitly established. Raw binary
// constructors leave the order unspecified, and the writer then emits the value
// bytes unchanged; call element.SetByteOrder when those bytes were produced in
// an order other than the destination transfer syntax.
func NumericByteOrder(elem Element) (binary.ByteOrder, bool) {
	if elem == nil {
		return nil, false
	}
	if ordered, ok := elem.(interface {
		numericByteOrder() (binary.ByteOrder, bool)
	}); ok {
		return ordered.numericByteOrder()
	}
	return nil, false
}

// SetByteOrder sets byte order for an element when decoding numeric data.
// This is primarily used by parser for big-endian transfer syntaxes.
func SetByteOrder(elem Element, order binary.ByteOrder) {
	if setter, ok := elem.(interface{ SetNumericByteOrder(binary.ByteOrder) }); ok {
		setter.SetNumericByteOrder(order)
	}
}

// ByteSwapUnit returns the number of bytes that form one value unit of elem, or
// 0 when the value has no multi-byte structure to convert. bitsAllocated is the
// containing dataset's Bits Allocated, or 0 when it is unknown.
//
// This is the one rule the writer and the JSON/XML serializers share: most
// binary VRs are converted in their VR's unit size, while native Pixel Data
// follows Bits Allocated because PS3.3 C.7.6.3.1.1 allows 32-bit samples that
// occupy two OW words — swapping per OW word would turn d c b a into b a d c.
func ByteSwapUnit(elem Element, bitsAllocated uint16) int {
	if elem == nil {
		return 0
	}
	valueRepresentation := elem.ValueRepresentation()
	if valueRepresentation == nil || valueRepresentation.ByteSwap() <= 1 {
		return 0
	}
	if tag.PixelData.Equals(elem.Tag()) && bitsAllocated > 8 && bitsAllocated%8 == 0 {
		return int(bitsAllocated / 8)
	}
	return valueRepresentation.ByteSwap()
}
