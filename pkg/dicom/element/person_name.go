// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package element

import (
	"fmt"
	"strings"

	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/io/buffer"
	"golang.org/x/text/encoding"
)

// Compile-time check to ensure PersonName implements Element interface
var _ Element = (*PersonName)(nil)

// PersonNameComponents represents the components of a DICOM person name.
// Format: FamilyName^GivenName^MiddleName^NamePrefix^NameSuffix
type PersonNameComponents struct {
	FamilyName string // 姓
	GivenName  string // 名
	MiddleName string // 中间名
	NamePrefix string // 前缀 (如 Dr., Prof.)
	NameSuffix string // 后缀 (如 Jr., III)
}

// String returns the formatted person name string.
func (p *PersonNameComponents) String() string {
	return strings.Join([]string{
		p.FamilyName,
		p.GivenName,
		p.MiddleName,
		p.NamePrefix,
		p.NameSuffix,
	}, "^")
}

// firstComponentGroup returns the first non-empty '='-separated component group
// of a DICOM person name. Well-formed values have the alphabetic group first,
// followed optionally by the ideographic and phonetic groups.
func firstComponentGroup(name string) string {
	groups := strings.Split(name, "=")
	for _, group := range groups {
		if strings.TrimSpace(group) != "" {
			return group
		}
	}
	if len(groups) > 0 {
		return groups[0]
	}
	return name
}

// PersonName represents a DICOM element with VR = PN (Person Name).
// Person names have special structure: FamilyName^GivenName^MiddleName^NamePrefix^NameSuffix
type PersonName struct {
	str *String
}

// NewPersonName creates a new PN element with the given names.
func NewPersonName(t *tag.Tag, names []string) *PersonName {
	return &PersonName{str: NewString(t, vr.PN, names)}
}

// NewPersonNameWithComponents creates a new PN element from person name components.
func NewPersonNameWithComponents(t *tag.Tag, components []*PersonNameComponents) *PersonName {
	names := make([]string, len(components))
	for i, c := range components {
		if c != nil {
			names[i] = c.String()
		}
	}
	return NewPersonName(t, names)
}

// NewPersonNameFromBuffer creates a PN element from an existing buffer.
func NewPersonNameFromBuffer(t *tag.Tag, buf buffer.ByteBuffer, enc encoding.Encoding) *PersonName {
	return &PersonName{str: NewStringFromBuffer(t, vr.PN, buf, enc)}
}

// NewPersonNameFromBufferWithEncodings creates a PN element from a buffer
// using the complete DICOM Specific Character Set encoding list.
func NewPersonNameFromBufferWithEncodings(t *tag.Tag, buf buffer.ByteBuffer, encodings []encoding.Encoding) *PersonName {
	return &PersonName{str: NewStringFromBufferWithEncodings(t, vr.PN, buf, encodings)}
}

// Tag returns the DICOM tag.
func (p *PersonName) Tag() *tag.Tag {
	return p.str.Tag()
}

// ValueRepresentation returns the VR.
func (p *PersonName) ValueRepresentation() *vr.VR {
	return p.str.ValueRepresentation()
}

// Buffer returns the binary data buffer.
func (p *PersonName) Buffer() buffer.ByteBuffer {
	return p.str.Buffer()
}

// Length returns the length in bytes.
func (p *PersonName) Length() uint32 {
	return p.str.Length()
}

// Count returns the number of values.
func (p *PersonName) Count() int {
	return p.str.Count()
}

// String returns a single-line tag/VR/value representation of the element.
func (p *PersonName) String() string {
	return Summary(p)
}

// Validate performs validation.
func (p *PersonName) Validate() error {
	return p.str.Validate()
}

func (p *PersonName) validateValue() error {
	return p.str.validateValue()
}

// GetValue returns the string value at the specified index.
func (p *PersonName) GetValue(index int) string {
	return p.str.GetValue(index)
}

// GetComponents returns the person name components at the specified index.
// DICOM person names may contain up to three '='-separated component groups
// (alphabetic=ideographic=phonetic). The components are taken from the first
// non-empty group, which is the alphabetic group in a well-formed value.
func (p *PersonName) GetComponents(index int) (*PersonNameComponents, error) {
	name := p.GetValue(index)
	if name == "" {
		return nil, fmt.Errorf("person name at index %d is empty", index)
	}

	parts := strings.Split(firstComponentGroup(name), "^")
	components := &PersonNameComponents{}

	if len(parts) > 0 {
		components.FamilyName = strings.TrimSpace(parts[0])
	}
	if len(parts) > 1 {
		components.GivenName = strings.TrimSpace(parts[1])
	}
	if len(parts) > 2 {
		components.MiddleName = strings.TrimSpace(parts[2])
	}
	if len(parts) > 3 {
		components.NamePrefix = strings.TrimSpace(parts[3])
	}
	if len(parts) > 4 {
		components.NameSuffix = strings.TrimSpace(parts[4])
	}

	return components, nil
}

// GetAllComponents returns the components of every value, in order.
//
// A value that cannot be decoded (an empty one) is reported as an error rather
// than left as a nil entry, so a caller never indexes a nil components struct;
// a multi-valued name with an empty value can still be walked with GetComponents
// when the empty value is acceptable.
func (p *PersonName) GetAllComponents() ([]*PersonNameComponents, error) {
	count := p.Count()
	if count == 0 {
		return nil, nil
	}

	components := make([]*PersonNameComponents, 0, count)
	for i := 0; i < count; i++ {
		c, err := p.GetComponents(i)
		if err != nil {
			return nil, err
		}
		components = append(components, c)
	}

	return components, nil
}

// GetFormattedName returns a formatted name string (Prefix Given Middle Family, Suffix).
func (p *PersonName) GetFormattedName(index int) (string, error) {
	components, err := p.GetComponents(index)
	if err != nil {
		return "", err
	}

	// Format: "Given Middle Family, Prefix Suffix"
	var parts []string

	// First part: Given Middle Family
	var firstName []string
	if components.NamePrefix != "" {
		firstName = append(firstName, components.NamePrefix)
	}
	if components.GivenName != "" {
		firstName = append(firstName, components.GivenName)
	}
	if components.MiddleName != "" {
		firstName = append(firstName, components.MiddleName)
	}
	if components.FamilyName != "" {
		firstName = append(firstName, components.FamilyName)
	}

	if len(firstName) > 0 {
		parts = append(parts, strings.Join(firstName, " "))
	}

	// Add suffix if present
	if components.NameSuffix != "" {
		parts = append(parts, components.NameSuffix)
	}

	return strings.Join(parts, ", "), nil
}
