// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package dict

import (
	"sync"
	"sync/atomic"

	"github.com/cocosip/go-dicom/pkg/dicom/tag"
)

// dictionaryView is an immutable publication of a dictionary's lookup maps.
//
// Readers load the current view atomically, so element lookups need no lock.
// Writers clone a published view's maps before mutating them and invalidate
// the view, so a reader that already loaded the old view keeps observing
// immutable data.
type dictionaryView struct {
	entries             map[uint32]*Entry
	keywords            map[string]*tag.Tag
	masked              []*Entry
	privateDictionaries map[string]*Dictionary
}

// Dictionary manages DICOM dictionary entries.
//
// The dictionary provides lookup functionality for DICOM tags to retrieve
// their metadata including VR, VM, name, and keyword.
type Dictionary struct {
	// entries maps tags to their dictionary entries
	entries map[uint32]*Entry

	// keywords maps keywords to tags
	keywords map[string]*tag.Tag

	// masked contains entries with wildcard tags (e.g., group length)
	masked []*Entry

	// privateCreator is set for private dictionaries
	privateCreator *tag.PrivateCreator

	// creators maintains a cache of private creators by creator string
	creators map[string]*tag.PrivateCreator

	// privateDictionaries keeps entries isolated by private creator.
	privateDictionaries map[string]*Dictionary

	// mu serializes mutations and snapshot publication.
	mu sync.Mutex

	// view publishes the lookup maps for lock-free reads. It is nil while the
	// working maps are only mutated (construction and pending writes).
	view atomic.Pointer[dictionaryView]
}

// New creates a new empty DICOM dictionary.
func New() *Dictionary {
	return &Dictionary{
		entries:             make(map[uint32]*Entry),
		keywords:            make(map[string]*tag.Tag),
		masked:              make([]*Entry, 0),
		creators:            make(map[string]*tag.PrivateCreator),
		privateDictionaries: make(map[string]*Dictionary),
	}
}

// NewPrivate creates a new private dictionary for a specific creator.
func NewPrivate(creator *tag.PrivateCreator) *Dictionary {
	return &Dictionary{
		entries:             make(map[uint32]*Entry),
		keywords:            make(map[string]*tag.Tag),
		masked:              make([]*Entry, 0),
		privateCreator:      creator,
		creators:            make(map[string]*tag.PrivateCreator),
		privateDictionaries: make(map[string]*Dictionary),
	}
}

// snapshot returns the current immutable view, publishing the working maps on
// first use. Once published, lookups read the view without taking d.mu.
func (d *Dictionary) snapshot() *dictionaryView {
	if view := d.view.Load(); view != nil {
		return view
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	if view := d.view.Load(); view != nil {
		return view
	}
	view := &dictionaryView{
		entries:             d.entries,
		keywords:            d.keywords,
		masked:              d.masked,
		privateDictionaries: d.privateDictionaries,
	}
	d.view.Store(view)
	return view
}

// prepareWriteLocked detaches the working maps from a published view so
// lock-free readers keep observing immutable snapshots. The caller holds d.mu.
func (d *Dictionary) prepareWriteLocked() {
	view := d.view.Load()
	if view == nil {
		return
	}

	entries := make(map[uint32]*Entry, len(view.entries)+1)
	for key, entry := range view.entries {
		entries[key] = entry
	}
	keywords := make(map[string]*tag.Tag, len(view.keywords)+1)
	for keyword, mapped := range view.keywords {
		keywords[keyword] = mapped
	}
	masked := append([]*Entry(nil), view.masked...)
	privateDictionaries := make(map[string]*Dictionary, len(view.privateDictionaries)+1)
	for creator, privateDictionary := range view.privateDictionaries {
		privateDictionaries[creator] = privateDictionary
	}

	d.entries = entries
	d.keywords = keywords
	d.masked = masked
	d.privateDictionaries = privateDictionaries
	d.view.Store(nil)
}

// Add adds a dictionary entry.
func (d *Dictionary) Add(entry *Entry) {
	if d.privateCreator == nil {
		if creator := entry.Tag().PrivateCreator(); creator != nil {
			d.GetPrivateDictionary(creator.Creator()).Add(entry)
			return
		}
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	d.prepareWriteLocked()

	if d.privateCreator != nil {
		entry = cloneEntryWithPrivateCreator(entry, d.privateCreator)
	}

	// If this is a masked entry, add to masked list
	if entry.IsMasked() {
		for i, existing := range d.masked {
			if existing.MaskTag().Card() == entry.MaskTag().Card() &&
				existing.MaskTag().Mask() == entry.MaskTag().Mask() {
				d.deleteKeywordLocked(existing)
				d.masked = append(d.masked[:i], d.masked[i+1:]...)
				break
			}
		}

		// Masked entries use last-added-wins precedence, matching fo-dicom.
		d.masked = append(d.masked, nil)
		copy(d.masked[1:], d.masked)
		d.masked[0] = entry
	} else {
		// Add to exact match map
		key := d.entryKey(entry.Tag())
		if existing, ok := d.entries[key]; ok {
			d.deleteKeywordLocked(existing)
		}
		d.entries[key] = entry
	}

	// Add keyword mapping
	if entry.Keyword() != "" {
		d.keywords[entry.Keyword()] = entry.Tag()
	}
}

func cloneEntryWithPrivateCreator(entry *Entry, creator *tag.PrivateCreator) *Entry {
	cloned := *entry
	clonedTag := tag.NewWithPrivateCreator(entry.Tag().Group(), entry.Tag().Element(), creator)
	cloned.tag = clonedTag
	if entry.IsMasked() {
		cloned.maskTag = tag.NewMaskedTagWithMask(clonedTag, entry.MaskTag().Mask())
	}
	cloned.valueRepresentations = append(
		cloned.valueRepresentations[:0:0],
		cloned.valueRepresentations...,
	)
	return &cloned
}

func (d *Dictionary) entryKey(t *tag.Tag) uint32 {
	if d.privateCreator != nil {
		return (uint32(t.Group()) << 16) | uint32(t.Element()&0x00FF)
	}
	return t.ToUint32()
}

func (d *Dictionary) deleteKeywordLocked(entry *Entry) {
	keyword := entry.Keyword()
	if keyword == "" {
		return
	}
	mapped, ok := d.keywords[keyword]
	if ok && mapped.Equals(entry.Tag()) {
		delete(d.keywords, keyword)
	}
}

// Lookup finds a dictionary entry for the given tag.
//
// Returns nil if the tag is not found.
func (d *Dictionary) Lookup(t *tag.Tag) *Entry {
	if t == nil {
		return nil
	}
	// Private creator elements (gggg,0010-00FF) and the reserved
	// (gggg,0100-0FFF) range are not private data elements. Their keys only
	// contain the low element byte, so without this guard a manually
	// constructed creator/reserved tag would resolve to a vendor data entry
	// from the same block.
	if t.IsPrivate() && t.Element() < 0x1000 {
		return nil
	}
	view := d.snapshot()
	if creator := t.PrivateCreator(); creator != nil {
		if d.privateCreator != nil {
			if creator.Creator() != d.privateCreator.Creator() {
				return nil
			}
		} else {
			privateDictionary := view.privateDictionaries[creator.Creator()]
			if privateDictionary == nil {
				return nil
			}
			return privateDictionary.Lookup(t)
		}
	}

	// Try exact match first
	if entry, ok := view.entries[d.entryKey(t)]; ok {
		return entry
	}

	// Try masked entries
	for _, entry := range view.masked {
		if entry.Matches(t) {
			return entry
		}
	}

	return nil
}

// LookupKeyword finds a tag by its keyword.
//
// Returns nil if the keyword is not found.
func (d *Dictionary) LookupKeyword(keyword string) *tag.Tag {
	view := d.snapshot()
	if t, ok := view.keywords[keyword]; ok {
		return t
	}
	// Search the private dictionaries through the published view. Ambiguous
	// keywords resolve to the lexicographically smallest private creator, which
	// is the order the previous sorted copy produced.
	var found *tag.Tag
	var foundCreator string
	for creator, privateDictionary := range view.privateDictionaries {
		t := privateDictionary.LookupKeyword(keyword)
		if t == nil {
			continue
		}
		if found == nil || creator < foundCreator {
			found, foundCreator = t, creator
		}
	}
	return found
}

// PrivateCreator returns the private creator, or nil for public dictionaries.
func (d *Dictionary) PrivateCreator() *tag.PrivateCreator {
	return d.privateCreator
}

// Entries returns all entries in the dictionary.
func (d *Dictionary) Entries() []*Entry {
	view := d.snapshot()

	result := make([]*Entry, 0, len(view.entries)+len(view.masked))
	for _, entry := range view.entries {
		result = append(result, entry)
	}
	result = append(result, view.masked...)
	return result
}

// GetPrivateCreator returns or creates a private creator for the given creator string.
//
// This method maintains a cache of private creators to ensure that the same
// PrivateCreator instance is returned for identical creator strings.
// This is important for proper equality comparison of tags with private creators.
//
// The method is thread-safe and handles concurrent access.
func (d *Dictionary) GetPrivateCreator(creator string) *tag.PrivateCreator {
	d.mu.Lock()
	defer d.mu.Unlock()

	// The cache is created under the same lock, so this is the only check.
	if pc, ok := d.creators[creator]; ok {
		return pc
	}

	// Create new private creator and cache it
	pc := tag.NewPrivateCreator(creator)
	d.creators[creator] = pc
	return pc
}

// GetPrivateDictionary returns or creates the dictionary for a private creator.
// Repeated calls with the same creator return the same dictionary.
func (d *Dictionary) GetPrivateDictionary(creator string) *Dictionary {
	if view := d.view.Load(); view != nil {
		if privateDictionary, ok := view.privateDictionaries[creator]; ok {
			return privateDictionary
		}
	}

	privateCreator := d.GetPrivateCreator(creator)

	d.mu.Lock()
	defer d.mu.Unlock()
	d.prepareWriteLocked()
	if privateDictionary, ok := d.privateDictionaries[creator]; ok {
		return privateDictionary
	}

	privateDictionary := NewPrivate(privateCreator)
	d.privateDictionaries[creator] = privateDictionary
	return privateDictionary
}

// Global default dictionary instance
var (
	defaultDictionary     *Dictionary
	defaultDictionaryOnce sync.Once
)

// Default returns the default DICOM dictionary.
//
// The default dictionary is lazily initialized on first access.
// It contains standard DICOM tags and can be extended with custom entries.
func Default() *Dictionary {
	defaultDictionaryOnce.Do(func() {
		defaultDictionary = New()
		// Load all standard DICOM dictionary entries from generated data
		initializeDefaultDictionary(defaultDictionary)
	})
	return defaultDictionary
}

// initializeDefaultDictionary loads the bundled standard and private entries.
func initializeDefaultDictionary(d *Dictionary) {
	loadStandardEntries(d)
	loadPrivateEntries(d)
}
