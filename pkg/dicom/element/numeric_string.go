// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package element

import (
	"fmt"
	"strconv"

	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/io/buffer"
	"golang.org/x/text/encoding"
)

// Compile-time checks to ensure numeric string types implement Element interface
var _ Element = (*DecimalString)(nil)
var _ Element = (*IntegerString)(nil)

// DecimalString represents a DICOM element with VR = DS (Decimal String).
// Stores numeric values as strings that can be converted to float64.
type DecimalString struct {
	str *String
}

// NewDecimalString creates a new DS element with the given string values.
func NewDecimalString(t *tag.Tag, values []string) *DecimalString {
	return &DecimalString{str: NewString(t, vr.DS, values)}
}

// NewDecimalStringFromFloat creates a new DS element from float64 values.
func NewDecimalStringFromFloat(t *tag.Tag, values []float64) *DecimalString {
	strs := make([]string, len(values))
	for i, v := range values {
		strs[i] = formatDecimalString(v)
	}
	return NewDecimalString(t, strs)
}

// formatDecimalString renders v as a DS value no longer than the 16-byte
// maximum (PS3.5 Table 6.2-1), preferring the shortest round-tripping form.
func formatDecimalString(v float64) string {
	s := strconv.FormatFloat(v, 'g', -1, 64)
	if len(s) <= 16 {
		return s
	}
	for precision := 15; precision >= 1; precision-- {
		s = strconv.FormatFloat(v, 'g', precision, 64)
		if len(s) <= 16 {
			return s
		}
	}
	return strconv.FormatFloat(v, 'g', 1, 64)
}

// NewDecimalStringFromBuffer creates a DS element from an existing buffer.
func NewDecimalStringFromBuffer(t *tag.Tag, buf buffer.ByteBuffer, enc encoding.Encoding) *DecimalString {
	return &DecimalString{str: NewStringFromBuffer(t, vr.DS, buf, enc)}
}

// NewDecimalStringFromBufferWithEncodings creates a DS element from a buffer
// using the complete DICOM Specific Character Set encoding list.
func NewDecimalStringFromBufferWithEncodings(t *tag.Tag, buf buffer.ByteBuffer, encodings []encoding.Encoding) *DecimalString {
	return &DecimalString{str: NewStringFromBufferWithEncodings(t, vr.DS, buf, encodings)}
}

// Tag returns the DICOM tag.
func (ds *DecimalString) Tag() *tag.Tag {
	return ds.str.Tag()
}

// ValueRepresentation returns the VR.
func (ds *DecimalString) ValueRepresentation() *vr.VR {
	return ds.str.ValueRepresentation()
}

// Buffer returns the binary data buffer.
func (ds *DecimalString) Buffer() buffer.ByteBuffer {
	return ds.str.Buffer()
}

// Length returns the length in bytes.
func (ds *DecimalString) Length() uint32 {
	return ds.str.Length()
}

// Count returns the number of values.
func (ds *DecimalString) Count() int {
	return ds.str.Count()
}

// String returns a single-line tag/VR/value representation of the element.
func (ds *DecimalString) String() string {
	return Summary(ds)
}

// Validate performs validation.
func (ds *DecimalString) Validate() error {
	return ds.str.Validate()
}

func (ds *DecimalString) validateValue() error {
	return ds.str.validateValue()
}

// GetValue returns the string value at the specified index.
func (ds *DecimalString) GetValue(index int) string {
	return ds.str.GetValue(index)
}

// GetValues returns all string values.
func (ds *DecimalString) GetValues() []string {
	return ds.str.GetValues()
}

// GetFloat parses and returns the float value at the specified index.
func (ds *DecimalString) GetFloat(index int) (float64, error) {
	strVal := ds.GetValue(index)
	if strVal == "" {
		return 0, fmt.Errorf("decimal string at index %d is empty", index)
	}

	f, err := strconv.ParseFloat(strVal, 64)
	if err != nil {
		return 0, fmt.Errorf("failed to parse decimal string %q: %w", strVal, err)
	}
	return f, nil
}

// GetFloats parses and returns all float values.
//
// The value is decoded and split once; calling GetFloat per index would decode
// the whole multi-valued string again for every element.
func (ds *DecimalString) GetFloats() ([]float64, error) {
	values := ds.GetValues()
	if len(values) == 0 {
		return nil, nil
	}

	floats := make([]float64, len(values))
	for i, strVal := range values {
		if strVal == "" {
			return nil, fmt.Errorf("failed to parse float at index %d: decimal string at index %d is empty", i, i)
		}
		f, err := strconv.ParseFloat(strVal, 64)
		if err != nil {
			return nil, fmt.Errorf("failed to parse float at index %d: failed to parse decimal string %q: %w", i, strVal, err)
		}
		floats[i] = f
	}
	return floats, nil
}

// GetFloat32 parses and returns the float32 value at the specified index.
func (ds *DecimalString) GetFloat32(index int) (float32, error) {
	f64, err := ds.GetFloat(index)
	if err != nil {
		return 0, err
	}
	return float32(f64), nil
}

// GetFloat32s parses and returns all float32 values.
func (ds *DecimalString) GetFloat32s() ([]float32, error) {
	floats64, err := ds.GetFloats()
	if err != nil {
		return nil, err
	}

	floats32 := make([]float32, len(floats64))
	for i, f := range floats64 {
		floats32[i] = float32(f)
	}
	return floats32, nil
}

// IntegerString represents a DICOM element with VR = IS (Integer String).
// Stores integer values as strings that can be converted to int.
type IntegerString struct {
	str *String
}

// NewIntegerString creates a new IS element with the given string values.
func NewIntegerString(t *tag.Tag, values []string) *IntegerString {
	return &IntegerString{str: NewString(t, vr.IS, values)}
}

// NewIntegerStringFromInt creates a new IS element from int values.
func NewIntegerStringFromInt(t *tag.Tag, values []int) *IntegerString {
	strs := make([]string, len(values))
	for i, v := range values {
		strs[i] = strconv.Itoa(v)
	}
	return NewIntegerString(t, strs)
}

// NewIntegerStringFromInt32 creates a new IS element from int32 values.
func NewIntegerStringFromInt32(t *tag.Tag, values []int32) *IntegerString {
	strs := make([]string, len(values))
	for i, v := range values {
		strs[i] = strconv.FormatInt(int64(v), 10)
	}
	return NewIntegerString(t, strs)
}

// NewIntegerStringFromBuffer creates an IS element from an existing buffer.
func NewIntegerStringFromBuffer(t *tag.Tag, buf buffer.ByteBuffer, enc encoding.Encoding) *IntegerString {
	return &IntegerString{str: NewStringFromBuffer(t, vr.IS, buf, enc)}
}

// NewIntegerStringFromBufferWithEncodings creates an IS element from a buffer
// using the complete DICOM Specific Character Set encoding list.
func NewIntegerStringFromBufferWithEncodings(t *tag.Tag, buf buffer.ByteBuffer, encodings []encoding.Encoding) *IntegerString {
	return &IntegerString{str: NewStringFromBufferWithEncodings(t, vr.IS, buf, encodings)}
}

// Tag returns the DICOM tag.
func (is *IntegerString) Tag() *tag.Tag {
	return is.str.Tag()
}

// ValueRepresentation returns the VR.
func (is *IntegerString) ValueRepresentation() *vr.VR {
	return is.str.ValueRepresentation()
}

// Buffer returns the binary data buffer.
func (is *IntegerString) Buffer() buffer.ByteBuffer {
	return is.str.Buffer()
}

// Length returns the length in bytes.
func (is *IntegerString) Length() uint32 {
	return is.str.Length()
}

// Count returns the number of values.
func (is *IntegerString) Count() int {
	return is.str.Count()
}

// String returns a single-line tag/VR/value representation of the element.
func (is *IntegerString) String() string {
	return Summary(is)
}

// Validate performs validation.
func (is *IntegerString) Validate() error {
	return is.str.Validate()
}

func (is *IntegerString) validateValue() error {
	return is.str.validateValue()
}

// GetValue returns the string value at the specified index.
func (is *IntegerString) GetValue(index int) string {
	return is.str.GetValue(index)
}

// GetValues returns all string values.
func (is *IntegerString) GetValues() []string {
	return is.str.GetValues()
}

// GetInt parses and returns the int value at the specified index.
// IS values are 32-bit signed integers (PS3.5 Table 6.2-1), so a wider value is
// a range error like in GetInt32.
func (is *IntegerString) GetInt(index int) (int, error) {
	strVal := is.GetValue(index)
	if strVal == "" {
		return 0, fmt.Errorf("integer string at index %d is empty", index)
	}

	i, err := strconv.ParseInt(strVal, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("failed to parse integer string %q: %w", strVal, err)
	}
	return int(i), nil
}

// GetInts parses and returns all int values.
func (is *IntegerString) GetInts() ([]int, error) {
	values := is.GetValues()
	if len(values) == 0 {
		return nil, nil
	}

	ints := make([]int, len(values))
	for i, strVal := range values {
		if strVal == "" {
			return nil, fmt.Errorf("failed to parse int at index %d: integer string at index %d is empty", i, i)
		}
		val, err := strconv.ParseInt(strVal, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("failed to parse int at index %d: failed to parse integer string %q: %w", i, strVal, err)
		}
		ints[i] = int(val)
	}
	return ints, nil
}

// GetInt32 parses and returns the int32 value at the specified index.
func (is *IntegerString) GetInt32(index int) (int32, error) {
	strVal := is.GetValue(index)
	if strVal == "" {
		return 0, fmt.Errorf("integer string at index %d is empty", index)
	}

	i, err := strconv.ParseInt(strVal, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("failed to parse integer string %q: %w", strVal, err)
	}
	return int32(i), nil
}

// GetInt32s parses and returns all int32 values.
func (is *IntegerString) GetInt32s() ([]int32, error) {
	values := is.GetValues()
	if len(values) == 0 {
		return nil, nil
	}

	ints := make([]int32, len(values))
	for i, strVal := range values {
		if strVal == "" {
			return nil, fmt.Errorf("failed to parse int32 at index %d: integer string at index %d is empty", i, i)
		}
		val, err := strconv.ParseInt(strVal, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("failed to parse int32 at index %d: failed to parse integer string %q: %w", i, strVal, err)
		}
		ints[i] = int32(val)
	}
	return ints, nil
}

// GetInt64 parses and returns the int64 value at the specified index.
// IS values are 32-bit signed integers (PS3.5 Table 6.2-1), so a wider value is
// a range error.
func (is *IntegerString) GetInt64(index int) (int64, error) {
	strVal := is.GetValue(index)
	if strVal == "" {
		return 0, fmt.Errorf("integer string at index %d is empty", index)
	}

	i, err := strconv.ParseInt(strVal, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("failed to parse integer string %q: %w", strVal, err)
	}
	return i, nil
}

// GetInt64s parses and returns all int64 values. As with GetInt64, each IS value
// must fit a 32-bit signed integer (PS3.5 Table 6.2-1).
func (is *IntegerString) GetInt64s() ([]int64, error) {
	values := is.GetValues()
	if len(values) == 0 {
		return nil, nil
	}

	ints := make([]int64, len(values))
	for i, strVal := range values {
		if strVal == "" {
			return nil, fmt.Errorf("failed to parse int64 at index %d: integer string at index %d is empty", i, i)
		}
		val, err := strconv.ParseInt(strVal, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("failed to parse int64 at index %d: failed to parse integer string %q: %w", i, strVal, err)
		}
		ints[i] = val
	}
	return ints, nil
}
