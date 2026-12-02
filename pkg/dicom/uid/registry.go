// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package uid

import (
	"errors"
	"fmt"
	"sort"

	"github.com/cocosip/go-dicom/pkg/dicom/catalog"
)

var (
	// ErrNilUID indicates that a registry operation received a nil UID.
	ErrNilUID = errors.New("UID cannot be nil")
	// ErrInvalidUID indicates that a registry operation received an invalid UID value.
	ErrInvalidUID = errors.New("invalid UID")
	// ErrUIDAlreadyRegistered indicates that Register would replace an effective entry.
	ErrUIDAlreadyRegistered = errors.New("UID already registered")
)

// Registry is an isolated application UID catalog layered over the immutable
// standard catalog. Replace explicitly shadows an entry; Unregister masks it
// only in this Registry.
type Registry struct {
	*catalog.Registry[*UID]
}

// NewRegistry creates an isolated UID registry that can resolve every standard UID.
func NewRegistry() *Registry {
	return &Registry{Registry: catalog.New(resolveStandard)}
}

// StandardEntries returns an independent, UID-sorted view of the PS3.6
// standard catalog.
//
// The vendor private UIDs in uids_private.go are not registered by NEMA: they
// remain resolvable through Parse/Registry.Resolve, but they are not part of
// the standard catalog. Use Registry.Enumerate to include them.
func StandardEntries() []*UID {
	entries := make([]*UID, len(generatedStandardUIDEntries))
	copy(entries, generatedStandardUIDEntries)
	sortUIDs(entries)
	return entries
}

// Register adds value without replacing an effective standard or custom entry.
func (r *Registry) Register(value *UID) error {
	key, err := registryKey(value)
	if err != nil {
		return err
	}
	if !r.Registry.Register(key, value, (*UID).markPublished) {
		return fmt.Errorf("%w: %s", ErrUIDAlreadyRegistered, key)
	}
	return nil
}

// Replace adds or replaces value and returns the previously effective entry.
func (r *Registry) Replace(value *UID) (*UID, error) {
	key, err := registryKey(value)
	if err != nil {
		return nil, err
	}
	previous, _ := r.Registry.Replace(key, value, (*UID).markPublished)
	return previous, nil
}

// Unregister removes the effective entry and masks a standard entry in this Registry.
func (r *Registry) Unregister(value string) (*UID, bool) {
	return r.Registry.Unregister(normalize(value))
}

// Resolve returns the effective known UID after applying this Registry's overlay and masks.
func (r *Registry) Resolve(value string) (*UID, bool) {
	return r.Registry.Resolve(normalize(value))
}

// Parse resolves a known UID or constructs an unknown value with the supplied metadata.
func (r *Registry) Parse(s, name string, uidType Type) *UID {
	s = normalize(s)
	if known, found := r.Resolve(s); found {
		return known
	}
	return New(s, name, uidType, false)
}

// Enumerate returns an independent, UID-sorted view of all effective entries.
func (r *Registry) Enumerate() []*UID {
	standard := make([]*UID, 0, len(generatedStandardUIDEntries)+len(privateUIDEntries))
	standard = append(standard, generatedStandardUIDEntries...)
	standard = append(standard, privateUIDEntries...)
	values := r.Registry.Enumerate(standard, (*UID).UID)
	entries := make([]*UID, 0, len(values))
	for _, value := range values {
		entries = append(entries, value)
	}
	sortUIDs(entries)
	return entries
}

func registryKey(value *UID) (string, error) {
	if value == nil {
		return "", ErrNilUID
	}
	key := normalize(value.UID())
	if !IsValid(key) {
		return "", fmt.Errorf("%w: %q", ErrInvalidUID, value.UID())
	}
	return key, nil
}

func resolveStandard(value string) (*UID, bool) {
	if standard, found := generatedStandardUIDIndex[value]; found {
		return standard, true
	}
	standard, found := privateUIDIndex[value]
	return standard, found
}

func buildUIDIndex(values []*UID) map[string]*UID {
	index := make(map[string]*UID, len(values))
	for _, value := range values {
		index[value.UID()] = value
	}
	return index
}

func sortUIDs(values []*UID) {
	sort.Slice(values, func(i, j int) bool { return values[i].UID() < values[j].UID() })
}
