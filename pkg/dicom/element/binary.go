// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package element

import (
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/io/buffer"
)

// Compile-time checks to ensure all binary types implement Element interface
var _ Element = (*OtherByte)(nil)
var _ Element = (*OtherWord)(nil)
var _ Element = (*Unknown)(nil)
var _ Element = (*OtherDouble)(nil)
var _ Element = (*OtherFloat)(nil)
var _ Element = (*OtherLong)(nil)
var _ Element = (*OtherVeryLong)(nil)

// OtherByte represents a DICOM element with VR = OB (Other Byte).
// Stores binary data as a byte sequence.
type OtherByte struct {
	*base
}

// NewOtherByte creates a new OB element with the given data.
func NewOtherByte(t *tag.Tag, data []byte) *OtherByte {
	buf := buffer.NewMemory(data)
	return &OtherByte{
		base: newBase(t, vr.OB, buf),
	}
}

// NewOtherByteFromBuffer creates an OB element from an existing buffer.
func NewOtherByteFromBuffer(t *tag.Tag, buf buffer.ByteBuffer) *OtherByte {
	return &OtherByte{
		base: newBase(t, vr.OB, buf),
	}
}

// Count returns 0 for empty data and 1 for non-empty binary data.
func (o *OtherByte) Count() int {
	return binaryValueCount(o.buffer)
}

// GetData returns the binary data.
func (o *OtherByte) GetData() []byte {
	if o.buffer == nil {
		return nil
	}
	return o.buffer.Data()
}

// OtherWord represents a DICOM element with VR = OW (Other Word).
// Stores binary data as a sequence of 16-bit words.
type OtherWord struct {
	*base
}

// NewOtherWord creates a new OW element with the given data.
func NewOtherWord(t *tag.Tag, data []byte) *OtherWord {
	buf := buffer.NewMemory(data)
	return &OtherWord{
		base: newBase(t, vr.OW, buf),
	}
}

// NewOtherWordFromBuffer creates an OW element from an existing buffer.
func NewOtherWordFromBuffer(t *tag.Tag, buf buffer.ByteBuffer) *OtherWord {
	return &OtherWord{
		base: newBase(t, vr.OW, buf),
	}
}

// Count returns 0 for empty data and 1 for non-empty binary data.
func (o *OtherWord) Count() int {
	return binaryValueCount(o.buffer)
}

// GetData returns the binary data.
func (o *OtherWord) GetData() []byte {
	if o.buffer == nil {
		return nil
	}
	return o.buffer.Data()
}

// Unknown represents a DICOM element with VR = UN (Unknown).
// Stores data of unknown type.
type Unknown struct {
	*base
	wrongLengthVR *vr.VR
}

// NewUnknown creates a new UN element with the given data.
func NewUnknown(t *tag.Tag, data []byte) *Unknown {
	buf := buffer.NewMemory(data)
	return &Unknown{
		base: newBase(t, vr.UN, buf),
	}
}

// NewUnknownFromBuffer creates a UN element from an existing buffer.
func NewUnknownFromBuffer(t *tag.Tag, buf buffer.ByteBuffer) *Unknown {
	return &Unknown{
		base: newBase(t, vr.UN, buf),
	}
}

// NewWrongLengthUnknownFromBuffer creates a UN element from an existing buffer
// and records the fixed-width VR whose malformed value it replaces. The buffer
// bytes and the original raw length are kept unchanged.
func NewWrongLengthUnknownFromBuffer(t *tag.Tag, original *vr.VR, buf buffer.ByteBuffer) *Unknown {
	return &Unknown{
		base:          newBase(t, vr.UN, buf),
		wrongLengthVR: original,
	}
}

// WrongLengthVR returns the original VR when this UN element was produced by
// converting a malformed fixed-width value, and nil for an ordinary UN element.
func (u *Unknown) WrongLengthVR() *vr.VR {
	if u == nil {
		return nil
	}
	return u.wrongLengthVR
}

// Count returns 0 for empty data and 1 for non-empty unknown data.
func (u *Unknown) Count() int {
	return binaryValueCount(u.buffer)
}

// GetData returns the binary data.
func (u *Unknown) GetData() []byte {
	if u.buffer == nil {
		return nil
	}
	return u.buffer.Data()
}

// OtherDouble represents a DICOM element with VR = OD (Other Double).
// Stores binary data as a sequence of 64-bit floating point values.
type OtherDouble struct {
	*base
}

// NewOtherDouble creates a new OD element with the given data.
func NewOtherDouble(t *tag.Tag, data []byte) *OtherDouble {
	buf := buffer.NewMemory(data)
	return &OtherDouble{
		base: newBase(t, vr.OD, buf),
	}
}

// NewOtherDoubleFromBuffer creates an OD element from an existing buffer.
func NewOtherDoubleFromBuffer(t *tag.Tag, buf buffer.ByteBuffer) *OtherDouble {
	return &OtherDouble{
		base: newBase(t, vr.OD, buf),
	}
}

// Count returns 0 for empty data and 1 for non-empty binary data.
func (o *OtherDouble) Count() int {
	return binaryValueCount(o.buffer)
}

// GetData returns the binary data.
func (o *OtherDouble) GetData() []byte {
	if o.buffer == nil {
		return nil
	}
	return o.buffer.Data()
}

// OtherFloat represents a DICOM element with VR = OF (Other Float).
// Stores binary data as a sequence of 32-bit floating point values.
type OtherFloat struct {
	*base
}

// NewOtherFloat creates a new OF element with the given data.
func NewOtherFloat(t *tag.Tag, data []byte) *OtherFloat {
	buf := buffer.NewMemory(data)
	return &OtherFloat{
		base: newBase(t, vr.OF, buf),
	}
}

// NewOtherFloatFromBuffer creates an OF element from an existing buffer.
func NewOtherFloatFromBuffer(t *tag.Tag, buf buffer.ByteBuffer) *OtherFloat {
	return &OtherFloat{
		base: newBase(t, vr.OF, buf),
	}
}

// Count returns 0 for empty data and 1 for non-empty binary data.
func (o *OtherFloat) Count() int {
	return binaryValueCount(o.buffer)
}

// GetData returns the binary data.
func (o *OtherFloat) GetData() []byte {
	if o.buffer == nil {
		return nil
	}
	return o.buffer.Data()
}

// OtherLong represents a DICOM element with VR = OL (Other Long).
// Stores binary data as a sequence of 32-bit integers.
type OtherLong struct {
	*base
}

// NewOtherLong creates a new OL element with the given data.
func NewOtherLong(t *tag.Tag, data []byte) *OtherLong {
	buf := buffer.NewMemory(data)
	return &OtherLong{
		base: newBase(t, vr.OL, buf),
	}
}

// NewOtherLongFromBuffer creates an OL element from an existing buffer.
func NewOtherLongFromBuffer(t *tag.Tag, buf buffer.ByteBuffer) *OtherLong {
	return &OtherLong{
		base: newBase(t, vr.OL, buf),
	}
}

// Count returns 0 for empty data and 1 for non-empty binary data.
func (o *OtherLong) Count() int {
	return binaryValueCount(o.buffer)
}

// GetData returns the binary data.
func (o *OtherLong) GetData() []byte {
	if o.buffer == nil {
		return nil
	}
	return o.buffer.Data()
}

// OtherVeryLong represents a DICOM element with VR = OV (Other 64-bit Very Long).
// Stores binary data as a sequence of 64-bit integers.
type OtherVeryLong struct {
	*base
}

// NewOtherVeryLong creates a new OV element with the given data.
func NewOtherVeryLong(t *tag.Tag, data []byte) *OtherVeryLong {
	buf := buffer.NewMemory(data)
	return &OtherVeryLong{
		base: newBase(t, vr.OV, buf),
	}
}

// NewOtherVeryLongFromBuffer creates an OV element from an existing buffer.
func NewOtherVeryLongFromBuffer(t *tag.Tag, buf buffer.ByteBuffer) *OtherVeryLong {
	return &OtherVeryLong{
		base: newBase(t, vr.OV, buf),
	}
}

// Count returns 0 for empty data and 1 for non-empty binary data.
func (o *OtherVeryLong) Count() int {
	return binaryValueCount(o.buffer)
}

// GetData returns the binary data.
func (o *OtherVeryLong) GetData() []byte {
	if o.buffer == nil {
		return nil
	}
	return o.buffer.Data()
}

func binaryValueCount(buf buffer.ByteBuffer) int {
	if buf == nil || buf.Size() == 0 {
		return 0
	}
	return 1
}
