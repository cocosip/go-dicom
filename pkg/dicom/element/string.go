// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package element

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/cocosip/go-dicom/pkg/dicom/charset"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/io/buffer"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/unicode"
)

// Compile-time check to ensure String implements Element interface
var _ Element = (*String)(nil)

// String represents a DICOM string element.
//
// String elements can contain single or multiple values separated by backslashes.
// They handle character set encoding and provide methods for accessing values as strings.
//
// Applicable VRs: AE, AS, CS, DA, DS, DT, IS, LO, LT, PN, SH, ST, TM, UC, UI, UR, UT
type String struct {
	*base
	encoding encoding.Encoding
	// encodings holds the complete list only when Specific Character Set
	// declares code extensions. A single encoding is kept in encoding, and a
	// non-empty slice is shared with the constructor caller (no copy). No code
	// path mutates it after construction; Encodings returns a copy.
	encodings []encoding.Encoding
	encodeErr error
	// requiresCharacterSet marks legacy NewString values that were encoded as
	// UTF-8 after failing the DICOM default repertoire.
	requiresCharacterSet bool

	// decodeOnce caches the decoded value and its per-value split. Element
	// buffers are immutable after construction, so the cache never needs
	// invalidation; sync.Once keeps the lazy build race-free.
	decodeOnce sync.Once
	decoded    string
	values     []string
	decodeErr  error
}

// NewString creates a new string element with the given tag, VR, and values.
// Values are joined with backslash separators and encoded into a buffer.
func NewString(t *tag.Tag, v *vr.VR, values []string) *String {
	result := NewStringWithEncoding(t, v, values, charset.Default)
	if result.encodeErr != nil {
		// This legacy constructor cannot return an error. Preserve the Go text
		// losslessly as UTF-8 instead of exposing UTF-8 bytes as Latin-1.
		fallback := NewStringWithEncoding(t, v, values, unicode.UTF8)
		fallback.requiresCharacterSet = true
		return fallback
	}
	return result
}

// NewStringWithEncoding creates a new string element with a specific encoding.
func NewStringWithEncoding(t *tag.Tag, v *vr.VR, values []string, enc encoding.Encoding) *String {
	if enc == nil {
		enc = charset.Default
	}

	// Join values with backslash separator
	joined := strings.Join(values, "\\")

	// Encode to bytes. PS3.5 6.1.2.5.3 keeps the Value 1 character set active
	// around the value and name component delimiters, so the encoder needs the VR.
	vrCode := ""
	if v != nil {
		vrCode = v.Code()
	}
	encoded, err := charset.EncodeValueSet(joined, vrCode, []encoding.Encoding{enc})
	var data []byte
	var encodeErr error
	if err != nil {
		encodeErr = fmt.Errorf("encode string using %T: %w", enc, err)
	} else {
		data = encoded
	}

	// Remove trailing spaces (DICOM requirement)
	data = bytes.TrimRight(data, " ")

	// Add padding if required by VR
	// UI (Unique Identifier) must be even length, pad with null byte if odd
	if v == vr.UI && len(data)%2 == 1 {
		data = append(data, 0x00)
	}

	// Create buffer
	buf := buffer.NewMemory(data)

	return &String{
		base:      newBase(t, v, buf),
		encoding:  enc,
		encodings: []encoding.Encoding{enc},
		encodeErr: encodeErr,
	}
}

// NewStringFromBuffer creates a string element from an existing buffer.
// This is used when parsing DICOM data.
func NewStringFromBuffer(t *tag.Tag, v *vr.VR, buf buffer.ByteBuffer, enc encoding.Encoding) *String {
	if enc == nil {
		enc = charset.Default
	}
	// A single encoding is stored inline, so no per-element encoding slice is
	// needed.
	return &String{
		base:     newBase(t, v, buf),
		encoding: enc,
	}
}

// NewStringFromBufferWithEncodings creates a string element from an existing buffer.
// Multiple encodings are used for DICOM SpecificCharacterSet code extensions.
// A single encoding is stored inline; a longer list is shared with the caller,
// which must not modify it afterwards.
func NewStringFromBufferWithEncodings(t *tag.Tag, v *vr.VR, buf buffer.ByteBuffer, encodings []encoding.Encoding) *String {
	primary := charset.Default
	if len(encodings) > 0 && encodings[0] != nil {
		primary = encodings[0]
	}

	var stored []encoding.Encoding
	if len(encodings) > 1 {
		if encodings[0] == nil {
			stored = append([]encoding.Encoding(nil), encodings...)
			stored[0] = charset.Default
		} else {
			// Shared with the caller, which must treat it as immutable.
			stored = encodings
		}
	}

	return &String{
		base:      newBase(t, v, buf),
		encoding:  primary,
		encodings: stored,
	}
}

// Count returns the number of values in this element.
// Values are separated by backslashes.
func (s *String) Count() int {
	if s == nil {
		return 0
	}
	_, values, _ := s.decode()
	return len(values)
}

// GetString returns the complete string value (all values joined by backslash).
// When decoding fails, the raw value bytes are returned viewed as ISO-8859-1 so
// the value is not silently lost; GetStringWithError still reports the failure.
func (s *String) GetString() string {
	if s == nil {
		return ""
	}
	decoded, err := s.GetStringWithError()
	if err != nil {
		return s.latin1Fallback()
	}
	return decoded
}

// GetStringWithError returns the decoded string and reports encoding errors
// instead of exposing undecoded bytes as a different character set.
func (s *String) GetStringWithError() (string, error) {
	decoded, _, err := s.decode()
	return decoded, err
}

// decode lazily decodes the whole value once and splits it into values. The
// result is cached on the element; the buffers are immutable after
// construction.
func (s *String) decode() (string, []string, error) {
	if s == nil {
		return "", nil, fmt.Errorf("string element is nil")
	}
	if s.encodeErr != nil {
		return "", nil, s.encodeErr
	}
	s.decodeOnce.Do(func() {
		s.decoded, s.values, s.decodeErr = s.decodeBuffer()
	})
	return s.decoded, s.values, s.decodeErr
}

func (s *String) decodeBuffer() (string, []string, error) {
	if s.buffer == nil || s.buffer.Size() == 0 {
		return "", nil, nil
	}

	data := s.buffer.Data()
	if data == nil {
		// ByteBuffer.Data cannot report a read failure; a non-empty buffer that
		// yields no bytes means the underlying file or stream failed.
		return "", nil, fmt.Errorf("read string value: %w", io.ErrUnexpectedEOF)
	}

	// Remove DICOM padding before decoding. UI uses a trailing NUL byte, text
	// VRs use a trailing space; trim only the VR's declared padding byte so
	// significant trailing spaces are preserved (PS3.5 §6.2).
	padByte := byte(' ')
	if s.vr != nil {
		padByte = s.vr.PaddingValue()
	}
	// Always trim a trailing NUL (legacy padding) in addition to the VR's
	// declared padding byte, so historical NUL-padded values decode cleanly.
	trimSet := "\x00" + string([]byte{padByte})
	decoded, err := charset.DecodeStringForVR(bytes.TrimRight(data, trimSet), s.encodingList(), s.vrCode())
	if err != nil {
		return "", nil, err
	}
	if decoded == "" {
		return "", nil, nil
	}
	if s.hasLiteralBackslash() {
		return decoded, []string{decoded}, nil
	}

	values := strings.Split(decoded, "\\")
	// Only trailing spaces are insignificant; leading spaces are significant
	// (PS3.5 §6.2), so do not use TrimSpace here.
	for i, v := range values {
		values[i] = strings.TrimRight(v, " ")
	}
	return decoded, values, nil
}

// latin1Fallback returns the value bytes viewed as ISO-8859-1 with DICOM
// padding trimmed. The code table covers every byte value, so no byte of an
// undecodable value is lost.
func (s *String) latin1Fallback() string {
	if s == nil || s.buffer == nil || s.buffer.Size() == 0 {
		return ""
	}
	data := s.buffer.Data()
	if data == nil {
		return ""
	}
	decoded, err := charmap.ISO8859_1.NewDecoder().Bytes(bytes.TrimRight(data, "\x00 "))
	if err != nil {
		return ""
	}
	return string(decoded)
}

func (s *String) vrCode() string {
	if s.vr == nil {
		return ""
	}
	return s.vr.Code()
}

// GetValue returns the value at the specified index.
// If index is -1 or out of range, returns the complete string.
func (s *String) GetValue(index int) string {
	if s == nil {
		return ""
	}
	decoded, values, err := s.decode()
	if err != nil {
		return s.latin1Fallback()
	}
	if len(values) == 0 {
		return ""
	}
	if s.hasLiteralBackslash() || index < 0 || index >= len(values) {
		return decoded
	}

	return values[index]
}

// GetValues returns all values as a slice of strings.
func (s *String) GetValues() []string {
	values, _ := s.GetValuesWithError()
	return values
}

// GetValuesWithError returns all decoded values and any character set error.
func (s *String) GetValuesWithError() ([]string, error) {
	_, values, err := s.decode()
	if err != nil {
		return nil, err
	}
	if len(values) == 0 {
		return nil, nil
	}
	// Return a copy so callers cannot modify the cached values.
	return append([]string(nil), values...), nil
}

func (s *String) hasLiteralBackslash() bool {
	return s.vr == vr.LT || s.vr == vr.ST || s.vr == vr.UT || s.vr == vr.UR
}

// Encoding returns the character set encoding used by this element.
func (s *String) Encoding() encoding.Encoding {
	return s.encoding
}

// Encodings returns the character encodings used to decode this element.
func (s *String) Encodings() []encoding.Encoding {
	if s == nil {
		return nil
	}
	if len(s.encodings) > 0 {
		return append([]encoding.Encoding(nil), s.encodings...)
	}
	if s.encoding == nil {
		return nil
	}
	return []encoding.Encoding{s.encoding}
}

// encodingList returns the complete encoding list without copying.
func (s *String) encodingList() []encoding.Encoding {
	if len(s.encodings) > 0 {
		return s.encodings
	}
	if s.encoding == nil {
		return nil
	}
	return []encoding.Encoding{s.encoding}
}

// CharacterSetEncoding returns the primary encoding used by a string-like element.
func CharacterSetEncoding(elem Element) encoding.Encoding {
	str := underlyingString(elem)
	if str == nil {
		return nil
	}
	return str.Encoding()
}

// EncodingError reports an error captured while constructing this element.
func (s *String) EncodingError() error {
	if s == nil {
		return fmt.Errorf("string element is nil")
	}
	return s.encodeErr
}

// NeedsCharacterSet reports whether NewString had to use UTF-8 fallback bytes.
func (s *String) NeedsCharacterSet() bool {
	return s != nil && s.requiresCharacterSet
}

// NeedsCharacterSet reports whether a string-like element contains UTF-8
// fallback bytes that require a Specific Character Set declaration.
func NeedsCharacterSet(elem Element) bool {
	str := underlyingString(elem)
	return str != nil && str.NeedsCharacterSet()
}

// EncodingError reports a construction-time encoding error for string-like elements.
func EncodingError(elem Element) error {
	if elem == nil {
		return fmt.Errorf("element is nil")
	}
	str := underlyingString(elem)
	if str == nil {
		return nil
	}
	if err := str.EncodingError(); err != nil {
		return err
	}
	return nil
}

// String returns a single-line tag/VR/value representation of the element.
func (s *String) String() string {
	return Summary(s)
}

// Validate performs DICOM validation on the string element.
func (s *String) Validate() error {
	// Skip validation if disabled
	if !vr.PerformValidation {
		return nil
	}
	return s.validateValue()
}

func (s *String) validateValue() error {
	values, err := s.GetValuesWithError()
	if err != nil {
		return fmt.Errorf("decode values for VR %s: %w", s.vr.Code(), err)
	}

	// Check the maximum length of each value in characters (PS3.5 Table 6.2-1
	// defines string VR maximum lengths in characters, not bytes).
	maxLen := s.vr.MaximumLength()
	if maxLen > 0 {
		for i, value := range values {
			if length := utf8.RuneCountInString(value); uint32(length) > maxLen {
				return fmt.Errorf("value[%d] length %d exceeds maximum %d for VR %s", i, length, maxLen, s.vr.Code())
			}
		}
	}

	// Perform VR-specific validation on each value
	for i, value := range values {
		if err := s.vr.ValidateStringValue(value); err != nil {
			return fmt.Errorf("value[%d] validation failed for VR %s: %w", i, s.vr.Code(), err)
		}
	}

	return nil
}
