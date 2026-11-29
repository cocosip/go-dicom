// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

// Package uid implements DICOM Unique Identifier (UID) functionality.
package uid

import (
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/cocosip/go-dicom/pkg/dicom/parseable"
)

var _ parseable.Parseable = (*UID)(nil)

// Type represents the type of a DICOM UID.
type Type int

const (
	// TypeTransferSyntax represents a transfer syntax UID
	TypeTransferSyntax Type = iota
	// TypeSOPClass represents a SOP class UID
	TypeSOPClass
	// TypeMetaSOPClass represents a meta SOP class UID
	TypeMetaSOPClass
	// TypeServiceClass represents a service user UID
	TypeServiceClass
	// TypeSOPInstance represents a SOP instance UID
	TypeSOPInstance
	// TypeApplicationContextName represents an application entity UID
	TypeApplicationContextName
	// TypeApplicationHostingModel represents an application hosting model UID
	TypeApplicationHostingModel
	// TypeCodingScheme represents a coding scheme UID
	TypeCodingScheme
	// TypeFrameOfReference represents a code meaning UID
	TypeFrameOfReference
	// TypeLDAP represents an LDAP UID
	TypeLDAP
	// TypeMappingResource represents a mapping resource UID
	TypeMappingResource
	// TypeContextGroupName represents a context group name UID
	TypeContextGroupName
	// TypeUnknown represents an unknown UID type
	TypeUnknown
	// TypeTemplate represents a template UID (PS3.6 Annex A Table A-4)
	TypeTemplate
)

// StorageCategory represents the category of a storage SOP class.
type StorageCategory int

const (
	// StorageCategoryNone represents no specific storage category
	StorageCategoryNone StorageCategory = iota
	// StorageCategoryImage represents image storage
	StorageCategoryImage
	// StorageCategoryPresentationState represents a presentation state storage category
	StorageCategoryPresentationState
	// StorageCategoryStructuredReport represents a structured report storage category
	StorageCategoryStructuredReport
	// StorageCategoryWaveform represents a waveform storage category
	StorageCategoryWaveform
	// StorageCategoryDocument represents a document storage category
	StorageCategoryDocument
	// StorageCategoryRaw represents a raw data storage category
	StorageCategoryRaw
	// StorageCategoryOther represents other storage categories
	StorageCategoryOther
	// StorageCategoryPrivate represents private storage categories
	StorageCategoryPrivate
	// StorageCategoryVolume represents volume storage categories
	StorageCategoryVolume
)

// UID represents a DICOM Unique Identifier.
//
// A UID is a globally unique identifier that identifies various DICOM entities
// such as transfer syntaxes, SOP classes, and instances.
type UID struct {
	uid       string
	name      string
	uidType   Type
	retired   bool
	published atomic.Bool
}

// RootUID is the base UID for generating new instance UIDs. It is derived
// from GoDicomImplementationClassUID instead of a third-party root, but it
// is a placeholder pending ISO/UID registration: production callers must
// generate instance UIDs under their own registered root. The ".2" arc
// keeps generated instance UIDs clear of the ".1.1" virtual transfer
// syntax UID in pkg/dicom/transfer.
var RootUID = GoDicomImplementationClassUID + ".2"

// New creates a new UID.
func New(uid, name string, uidType Type, retired bool) *UID {
	return &UID{
		uid:     uid,
		name:    name,
		uidType: uidType,
		retired: retired,
	}
}

// UID returns the UID string.
func (u *UID) UID() string {
	return u.uid
}

// Name returns the descriptive name.
func (u *UID) Name() string {
	return u.name
}

// Type returns the UID type.
func (u *UID) Type() Type {
	return u.uidType
}

// IsRetired returns true if the UID is retired.
func (u *UID) IsRetired() bool {
	return u.retired
}

// String returns the UID string representation.
func (u *UID) String() string {
	return u.uid
}

// StorageCategory returns the storage category for SOP Class UIDs.
func (u *UID) StorageCategory() StorageCategory {
	// Private UID check
	if !strings.HasPrefix(u.uid, "1.2.840.10008") && u.uidType == TypeSOPClass {
		return StorageCategoryPrivate
	}

	// Only SOP Classes can have storage categories
	if u.uidType != TypeSOPClass {
		return StorageCategoryNone
	}

	// Check if it's a storage SOP class
	if !strings.Contains(u.name, "Storage") || strings.HasPrefix(u.name, "Storage Commitment") {
		return StorageCategoryNone
	}

	// Categorize by name
	if strings.Contains(u.name, "Image Storage") {
		return StorageCategoryImage
	}
	if strings.Contains(u.name, "Volume Storage") {
		return StorageCategoryVolume
	}
	if strings.Contains(u.name, "Presentation State") {
		return StorageCategoryPresentationState
	}
	if strings.Contains(u.name, "Structured Report") || strings.Contains(u.name, "SR Storage") {
		return StorageCategoryStructuredReport
	}
	if strings.Contains(u.name, "Waveform") {
		return StorageCategoryWaveform
	}
	if strings.Contains(u.name, "Document") || strings.Contains(u.name, "Encapsulated PDF") {
		return StorageCategoryDocument
	}
	if strings.Contains(u.name, "Raw Data") {
		return StorageCategoryRaw
	}

	return StorageCategoryOther
}

// IsImageStorage returns true if this is an image storage SOP class.
func (u *UID) IsImageStorage() bool {
	return u.StorageCategory() == StorageCategoryImage
}

// IsVolumeStorage returns true if this is a volume storage SOP class.
func (u *UID) IsVolumeStorage() bool {
	return u.StorageCategory() == StorageCategoryVolume
}

// Equals checks if two UIDs are equal.
func (u *UID) Equals(other *UID) bool {
	if other == nil {
		return false
	}
	return u.uid == other.uid
}

// Parse parses a UID string and returns the corresponding UID.
//
// If the UID is in the immutable standard catalog, Parse returns its canonical
// instance. Otherwise, it creates a UID with the supplied name and type. Use a
// Registry when application-defined UIDs must be resolved.
func Parse(s string, name string, uidType Type) *UID {
	s = normalize(s)
	if standard, found := resolveStandard(s); found {
		return standard
	}

	// Create new UID
	return New(s, name, uidType, false)
}

// MustParse parses a UID string and panics if invalid.
func MustParse(s string) *UID {
	if !IsValid(s) {
		panic(fmt.Sprintf("invalid UID: %s", s))
	}
	return Parse(s, "Unknown", TypeUnknown)
}

// Parse implements parseable.Parseable interface.
func (u *UID) Parse(s string) error {
	if u == nil {
		return fmt.Errorf("cannot parse UID into a nil receiver")
	}
	if !IsValid(s) {
		return fmt.Errorf("invalid UID: %s", s)
	}
	if canonical, found := resolveStandard(u.uid); found && canonical == u {
		return fmt.Errorf("cannot modify standard UID %s", u.UID())
	}
	if u.published.Load() {
		return fmt.Errorf("cannot modify registered UID %s", u.UID())
	}
	parsed := Parse(s, "Unknown", TypeUnknown)
	u.uid = parsed.uid
	u.name = parsed.name
	u.uidType = parsed.uidType
	u.retired = parsed.retired
	return nil
}

func (u *UID) markPublished() {
	u.published.Store(true)
}

// IsValid validates a UID string according to DICOM rules (PS3.5 9.1).
//
// A valid UID:
//   - Contains only digits (0-9) and dots (.)
//   - Each component is a number (no leading zeros except for "0")
//   - Maximum length is 64 characters
//   - Does not start or end with a dot
//
// Trailing spaces and NUL padding are ignored.
func IsValid(s string) bool {
	// Trim trailing spaces and nulls
	s = strings.TrimRight(s, " \x00")

	// Check length
	if len(s) == 0 || len(s) > 64 {
		return false
	}

	componentStart := 0
	for index := 0; index < len(s); index++ {
		switch value := s[index]; {
		case value == '.':
			if index == componentStart {
				return false
			}
			if index-componentStart > 1 && s[componentStart] == '0' {
				return false
			}
			componentStart = index + 1
		case value >= '0' && value <= '9':
		default:
			return false
		}
	}

	if componentStart == len(s) {
		return false
	}
	// No leading zeros except for "0" itself.
	return len(s)-componentStart == 1 || s[componentStart] != '0'
}

// Append appends a sequence number to a base UID.
//
// It returns nil when baseUID is nil, when the base UID is not a valid DICOM
// UID, when seq is negative, or when the resulting UID would exceed the
// 64-character limit required by PS3.5 Section 9.1.
func Append(baseUID *UID, seq int64) *UID {
	if baseUID == nil {
		return nil
	}
	base := normalize(baseUID.uid)
	if !IsValid(base) || seq < 0 {
		return nil
	}
	newUID := fmt.Sprintf("%s.%d", base, seq)
	if len(newUID) > 64 {
		return nil
	}
	return New(newUID, "SOP Instance UID", TypeSOPInstance, false)
}

func normalize(value string) string {
	return strings.TrimRight(value, " \x00")
}
