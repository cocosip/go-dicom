// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package dataset

import (
	"fmt"
	"sort"
	"sync"

	"github.com/cocosip/go-dicom/pkg/dicom/daterange"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/parseable"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/dicom/uid"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"golang.org/x/text/encoding"
)

// Dataset represents a DICOM dataset - a collection of data elements.
//
// Datasets maintain elements in sorted order by tag for consistent iteration
// and efficient lookup. Elements are stored in a map indexed by tag.
//
// Dataset is NOT goroutine-safe. All mutations (Add, AddOrUpdate, Remove, Clear,
// Merge, SetAutoValidate, SetInternalTransferSyntax) and any reads that may
// race with mutations must be externally synchronized by the caller.
// Concurrent read-only access (e.g., Get, Contains, Elements, Tags) is safe as
// long as no concurrent writes are in progress.
type Dataset struct {
	// items stores elements indexed by tag
	items map[uint32]element.Element

	// sortedTags caches sorted tag values for deterministic iteration.
	// It is invalidated on structural mutations (add/remove/clear/merge/filter).
	sortedTags []uint32
	cacheDirty bool

	// cacheMu guards sortedTags/cacheDirty so that concurrent read-only callers
	// (e.g. two goroutines calling Elements/Tags) do not race while lazily
	// building the sorted-tag cache.
	cacheMu sync.Mutex

	// skipValidation is the inverse of AutoValidate so a zero-value Dataset
	// retains the default automatic-validation behavior.
	skipValidation bool

	// internalTransferSyntax represents the transfer syntax of this dataset.
	// This is used to track the encoding format of pixel data and other elements.
	// Following fo-dicom pattern, this is internal and can be set by transcoder/parser.
	internalTransferSyntax *transfer.Syntax

	// internalTextEncodings is the inherited text encoding context used when
	// this Dataset does not declare its own Specific Character Set.
	internalTextEncodings []encoding.Encoding
}

// AutoValidate reports the process-wide default validation switch used by
// Dataset mutations. It is backed by vr.PerformValidation for compatibility
// with existing callers that already control that package-level setting.
//
// Like fo-dicom's DicomValidation.PerformValidation, this is a process-wide
// switch that is not synchronized: set it during initialization, before other
// goroutines parse or build datasets.
func AutoValidate() bool {
	return vr.PerformValidation
}

// SetAutoValidate enables or disables automatic validation for Dataset
// mutations process-wide. Explicit Dataset.Validate calls always validate.
// It is not safe to toggle while other goroutines mutate datasets.
func SetAutoValidate(enabled bool) {
	vr.PerformValidation = enabled
}

// New creates a new empty dataset.
func New() *Dataset {
	return &Dataset{
		items:      make(map[uint32]element.Element),
		cacheDirty: true,
	}
}

// NewWithTransferSyntax creates a new empty dataset with the specified transfer syntax.
// This is the recommended way to create datasets when the transfer syntax is known
// (e.g., when transcoding or parsing).
func NewWithTransferSyntax(ts *transfer.Syntax) *Dataset {
	return &Dataset{
		items:                  make(map[uint32]element.Element),
		internalTransferSyntax: ts,
		cacheDirty:             true,
	}
}

// NewWithElements creates a dataset initialized with the given elements.
// Later elements replace earlier ones when the same tag appears multiple times.
// Nil elements are ignored.
func NewWithElements(elements []element.Element) (*Dataset, error) {
	ds := New()
	for _, elem := range elements {
		if elem == nil {
			continue
		}
		if err := ds.AddOrUpdate(elem); err != nil {
			return nil, err
		}
	}
	return ds, nil
}

// AutoValidate reports whether Dataset mutations validate values before
// insertion. Explicit Validate calls are unaffected by this setting.
func (ds *Dataset) AutoValidate() bool {
	return ds != nil && !ds.skipValidation
}

func (ds *Dataset) validationEnabled() bool {
	return ds != nil && ds.AutoValidate() && AutoValidate()
}

// SetAutoValidate controls validation performed by subsequent mutations.
func (ds *Dataset) SetAutoValidate(enabled bool) {
	if ds == nil {
		return
	}
	ds.skipValidation = !enabled
}

// Add adds an element to the dataset.
// If an element with the same tag already exists, it returns an error.
func (ds *Dataset) Add(elem element.Element) error {
	if ds == nil {
		return fmt.Errorf("cannot add to nil Dataset")
	}
	if elem == nil {
		return fmt.Errorf("cannot add nil element")
	}
	if elem.Tag() == nil {
		return validationError(ValidationStructural, nil, fmt.Errorf("element tag is nil"))
	}
	// Check for a duplicate before validation, so an existing tag is reported as
	// such even when the new element would also fail validation.
	if ds.items != nil {
		if _, exists := ds.items[elem.Tag().ToUint32()]; exists {
			return fmt.Errorf("element with tag %s already exists", elem.Tag())
		}
	}
	return ds.AddOrUpdate(elem)
}

// AddOrUpdate adds an element to the dataset, or updates it if it already exists.
func (ds *Dataset) AddOrUpdate(elem element.Element) error {
	if ds == nil {
		return fmt.Errorf("cannot add to nil Dataset")
	}
	if elem == nil {
		return fmt.Errorf("cannot add nil element")
	}
	if elem.Tag() == nil {
		return validationError(ValidationStructural, nil, fmt.Errorf("element tag is nil"))
	}
	ds.ensureItems()
	if ds.validationEnabled() {
		if err := validateElement(elem, nil); err != nil {
			return err
		}
	}

	tagValue := elem.Tag().ToUint32()
	ds.items[tagValue] = elem
	ds.inheritElementContext(elem)
	if tagValue == tag.SpecificCharacterSet.ToUint32() {
		ds.refreshChildTextEncodings()
	}
	ds.markDirty()
	return nil
}

// Get retrieves an element by tag.
// Returns the element and true if found, nil and false otherwise.
func (ds *Dataset) Get(t *tag.Tag) (element.Element, bool) {
	if ds == nil || t == nil {
		return nil, false
	}
	elem, exists := ds.items[t.ToUint32()]
	return elem, exists
}

// GetOrNil retrieves an element by tag, returning nil if not found.
func (ds *Dataset) GetOrNil(t *tag.Tag) element.Element {
	elem, _ := ds.Get(t)
	return elem
}

// Contains checks if an element with the given tag exists.
func (ds *Dataset) Contains(t *tag.Tag) bool {
	if ds == nil || t == nil {
		return false
	}
	_, exists := ds.items[t.ToUint32()]
	return exists
}

// Remove removes an element by tag.
// Returns true if the element was removed, false if it didn't exist.
func (ds *Dataset) Remove(t *tag.Tag) bool {
	if ds == nil || t == nil {
		return false
	}
	if ds.items == nil {
		return false
	}
	tagValue := t.ToUint32()
	if _, exists := ds.items[tagValue]; exists {
		delete(ds.items, tagValue)
		if tagValue == tag.SpecificCharacterSet.ToUint32() {
			ds.refreshChildTextEncodings()
		}
		ds.markDirty()
		return true
	}
	return false
}

// RemoveAll removes all elements with the specified tags.
// Returns the number of elements removed.
func (ds *Dataset) RemoveAll(tags ...*tag.Tag) int {
	count := 0
	for _, t := range tags {
		if ds.Remove(t) {
			count++
		}
	}
	return count
}

// Clear removes all elements from the dataset.
func (ds *Dataset) Clear() {
	if ds == nil {
		return
	}
	ds.items = make(map[uint32]element.Element)
	ds.markDirty()
}

// Count returns the number of elements in the dataset.
func (ds *Dataset) Count() int {
	if ds == nil {
		return 0
	}
	return len(ds.items)
}

// IsEmpty returns true if the dataset contains no elements.
func (ds *Dataset) IsEmpty() bool {
	return ds == nil || len(ds.items) == 0
}

// Elements returns all elements in the dataset, sorted by tag.
func (ds *Dataset) Elements() []element.Element {
	if ds == nil || len(ds.items) == 0 {
		return nil
	}

	tagValues := ds.sortedTagValues()

	// Build sorted element list
	elements := make([]element.Element, len(tagValues))
	for i, tagValue := range tagValues {
		elements[i] = ds.items[tagValue]
	}

	return elements
}

// Tags returns all tags in the dataset, sorted.
//
// Every returned tag is a snapshot: callers may retain or modify it without
// affecting the dataset. Use Elements when the elements are needed as well.
func (ds *Dataset) Tags() []*tag.Tag {
	if ds == nil || len(ds.items) == 0 {
		return nil
	}

	tagValues := ds.sortedTagValues()

	// Return snapshots of the Tags stored on elements so Private Creator state
	// is not lost when reconstructing from map keys.
	tags := make([]*tag.Tag, len(tagValues))
	for i, tagValue := range tagValues {
		elem := ds.items[tagValue]
		if !isNilElement(elem) && elem.Tag() != nil {
			tags[i] = elem.Tag().Clone()
		} else {
			tags[i] = tag.FromUint32(tagValue)
		}
	}

	return tags
}

// Clone returns a shallow copy of the dataset. The element map and metadata are
// copied, but element values are shared with the original. Use DeepClone to
// copy element values as well.
func (ds *Dataset) Clone() *Dataset {
	if ds == nil {
		return New()
	}
	clone := New()
	clone.internalTransferSyntax = ds.internalTransferSyntax // Preserve transfer syntax
	clone.internalTextEncodings = append([]encoding.Encoding(nil), ds.internalTextEncodings...)
	clone.skipValidation = ds.skipValidation
	for tagValue, elem := range ds.items {
		clone.items[tagValue] = elem
	}
	if sorted := ds.sortedTagsSnapshot(); sorted != nil {
		clone.sortedTags = sorted
	}
	return clone
}

// DeepClone creates an independent recursive copy of the Dataset. Sequence
// items, fragment buffers, and ordinary element buffers are copied.
func (ds *Dataset) DeepClone() *Dataset {
	if ds == nil {
		return New()
	}
	clone := New()
	clone.internalTransferSyntax = ds.internalTransferSyntax
	clone.internalTextEncodings = append([]encoding.Encoding(nil), ds.internalTextEncodings...)
	clone.skipValidation = ds.skipValidation
	for tagValue, elem := range ds.items {
		if sequence, ok := elem.(*Sequence); ok {
			clone.items[tagValue] = sequence.DeepClone()
			continue
		}
		clone.items[tagValue] = element.DeepClone(elem)
	}
	if sorted := ds.sortedTagsSnapshot(); sorted != nil {
		clone.sortedTags = sorted
	}
	return clone
}

// DeepCloneChecked creates an independent recursive copy and reports any
// buffer I/O error encountered while detaching element or fragment data.
func (ds *Dataset) DeepCloneChecked() (*Dataset, error) {
	if ds == nil {
		return New(), nil
	}
	clone := New()
	clone.internalTransferSyntax = ds.internalTransferSyntax
	clone.internalTextEncodings = append([]encoding.Encoding(nil), ds.internalTextEncodings...)
	clone.skipValidation = ds.skipValidation
	for tagValue, elem := range ds.items {
		cloned, err := DeepCloneElementChecked(elem)
		if err != nil {
			return nil, err
		}
		clone.items[tagValue] = cloned
	}
	if sorted := ds.sortedTagsSnapshot(); sorted != nil {
		clone.sortedTags = sorted
	}
	return clone, nil
}

// DeepCloneElementChecked clones both ordinary elements and Dataset-owned
// Sequence elements without losing their concrete container type.
func DeepCloneElementChecked(elem element.Element) (element.Element, error) {
	if sequence, ok := elem.(*Sequence); ok {
		return sequence.DeepCloneChecked()
	}
	return element.DeepCloneChecked(elem)
}

// ReplaceFrom atomically replaces this Dataset's elements and transfer syntax
// with an independent deep copy of source. The receiver pointer and its
// automatic-validation mode are preserved. Callers must provide the same
// external synchronization required by other Dataset mutations.
func (ds *Dataset) ReplaceFrom(source *Dataset) error {
	if ds == nil {
		return fmt.Errorf("cannot replace nil Dataset")
	}
	if source == nil {
		return fmt.Errorf("cannot replace Dataset from nil source")
	}

	replacement, err := source.DeepCloneChecked()
	if err != nil {
		return fmt.Errorf("clone replacement Dataset: %w", err)
	}
	skipValidation := ds.skipValidation
	ds.items = replacement.items
	ds.sortedTags = replacement.sortedTags
	ds.cacheDirty = replacement.cacheDirty
	ds.internalTransferSyntax = replacement.internalTransferSyntax
	ds.internalTextEncodings = append([]encoding.Encoding(nil), replacement.internalTextEncodings...)
	ds.skipValidation = skipValidation
	return nil
}

// Merge merges elements from another dataset into this one.
// If overwrite is true, existing elements are replaced.
// If overwrite is false, only new elements are added.
// Validation happens before mutation so a failure leaves the Dataset unchanged.
//
// Merged elements are shared, not cloned, so sequence items in other may have
// their inherited text-encoding context updated to this Dataset's character set.
// Clone other first when it must stay isolated.
func (ds *Dataset) Merge(other *Dataset, overwrite bool) error {
	if ds == nil || other == nil {
		return nil
	}
	ds.ensureItems()

	candidates := make([]element.Element, 0, other.Count())
	for _, elem := range other.Elements() {
		if overwrite || !ds.Contains(elem.Tag()) {
			candidates = append(candidates, elem)
		}
	}
	if ds.validationEnabled() {
		for _, elem := range candidates {
			if err := validateElement(elem, nil); err != nil {
				return err
			}
		}
	}
	mutatesCharacterSet := false
	for _, elem := range candidates {
		ds.items[elem.Tag().ToUint32()] = elem
		if elem.Tag().ToUint32() == tag.SpecificCharacterSet.ToUint32() {
			mutatesCharacterSet = true
		}
	}
	if mutatesCharacterSet {
		ds.refreshChildTextEncodings()
	}
	for _, elem := range candidates {
		ds.inheritElementContext(elem)
	}
	if len(candidates) > 0 {
		ds.markDirty()
	}
	return nil
}

// Filter returns a new dataset containing only elements that match the predicate.
// The returned dataset shares the matched element instances (including nested
// sequence items) with the source; clone the result before mutating it.
func (ds *Dataset) Filter(predicate func(element.Element) bool) *Dataset {
	if ds == nil {
		return New()
	}
	filtered := New()
	filtered.internalTransferSyntax = ds.internalTransferSyntax
	filtered.internalTextEncodings = append([]encoding.Encoding(nil), ds.internalTextEncodings...)
	filtered.skipValidation = ds.skipValidation
	for _, elem := range ds.items {
		if predicate(elem) {
			filtered.items[elem.Tag().ToUint32()] = elem
		}
	}
	filtered.markDirty()
	return filtered
}

// String returns a string representation of the dataset.
func (ds *Dataset) String() string {
	if ds == nil {
		return "Dataset{nil}"
	}
	return fmt.Sprintf("Dataset{%d elements}", len(ds.items))
}

// InternalTransferSyntax returns the transfer syntax of this dataset.
// This represents the encoding format of pixel data and other elements.
// Returns nil if no transfer syntax has been set.
func (ds *Dataset) InternalTransferSyntax() *transfer.Syntax {
	if ds == nil {
		return nil
	}
	return ds.internalTransferSyntax
}

// SetInternalTransferSyntax sets the transfer syntax of this dataset.
// This is an internal method that should primarily be used by transcoder and parser.
// Following fo-dicom pattern, this also propagates to nested sequence items.
//
// Note: In most cases, you should create a new dataset with NewWithTransferSyntax()
// rather than modifying an existing one. However, this setter is provided for
// scenarios where in-place modification is necessary (e.g., after cloning).
func (ds *Dataset) SetInternalTransferSyntax(ts *transfer.Syntax) {
	ds.setInternalTransferSyntax(ts, make(map[*Dataset]struct{}))
}

func (ds *Dataset) setInternalTransferSyntax(ts *transfer.Syntax, visited map[*Dataset]struct{}) {
	if ds == nil {
		return
	}
	if _, ok := visited[ds]; ok {
		return
	}
	visited[ds] = struct{}{}
	ds.internalTransferSyntax = ts

	// Update transfer syntax for sequence items (following fo-dicom pattern)
	for _, elem := range ds.items {
		if seq, ok := elem.(*Sequence); ok {
			for i := 0; i < seq.Count(); i++ {
				item := seq.GetItem(i)
				if item != nil {
					item.setInternalTransferSyntax(ts, visited)
				}
			}
		}
	}
}

// InternalTextEncodings returns a copy of the inherited text encoding context.
// It is primarily used by parsers and Dataset value construction.
func (ds *Dataset) InternalTextEncodings() []encoding.Encoding {
	if ds == nil {
		return nil
	}
	return append([]encoding.Encoding(nil), ds.internalTextEncodings...)
}

// SetInternalTextEncodings sets the inherited text encoding context and
// propagates it to nested sequence items. A nested Dataset's own Specific
// Character Set declaration takes precedence when values are created.
func (ds *Dataset) SetInternalTextEncodings(encodings []encoding.Encoding) {
	ds.setInternalTextEncodings(encodings, make(map[*Dataset]struct{}))
}

func (ds *Dataset) setInternalTextEncodings(encodings []encoding.Encoding, visited map[*Dataset]struct{}) {
	if ds == nil {
		return
	}
	if _, ok := visited[ds]; ok {
		return
	}
	visited[ds] = struct{}{}
	ds.internalTextEncodings = append([]encoding.Encoding(nil), encodings...)
	ds.refreshChildTextEncodingsWithVisited(visited)
}

// ensureItems lazily initializes the items map if it is nil.
// This allows zero-value Datasets (created via &Dataset{} instead of New())
// to be safely used without panicking on first write.
func (ds *Dataset) ensureItems() {
	if ds.items == nil {
		ds.items = make(map[uint32]element.Element)
	}
}

func (ds *Dataset) markDirty() {
	ds.cacheMu.Lock()
	ds.cacheDirty = true
	ds.sortedTags = nil
	ds.cacheMu.Unlock()
}

func (ds *Dataset) sortedTagValues() []uint32 {
	ds.cacheMu.Lock()
	defer ds.cacheMu.Unlock()
	if !ds.cacheDirty && len(ds.sortedTags) == len(ds.items) {
		return ds.sortedTags
	}

	tagValues := make([]uint32, 0, len(ds.items))
	for tagValue := range ds.items {
		tagValues = append(tagValues, tagValue)
	}
	sort.Slice(tagValues, func(i, j int) bool {
		return tagValues[i] < tagValues[j]
	})
	ds.sortedTags = tagValues
	ds.cacheDirty = false
	return ds.sortedTags
}

// sortedTagsSnapshot copies the cached sorted tag order, or returns nil when the
// cache is not populated. It takes cacheMu so a clone cannot race with a
// concurrent Elements/Tags call that is building the cache.
func (ds *Dataset) sortedTagsSnapshot() []uint32 {
	ds.cacheMu.Lock()
	defer ds.cacheMu.Unlock()
	if ds.cacheDirty || len(ds.sortedTags) == 0 {
		return nil
	}
	return append([]uint32(nil), ds.sortedTags...)
}

// GetParseable retrieves an element by tag and parses it using the parseable.Parseable interface.
// This is useful for types that implement Parseable, such as uid.UID or transfer.Syntax.
//
// Example:
//
//	ts, err := ds.GetParseable(tag.TransferSyntaxUID, parseable.ParserFor(func() *transfer.Syntax { return &transfer.Syntax{} }))
//	sopClass, err := ds.GetParseable(tag.SOPClassUID, parseable.ParserFor(func() *uid.UID { return &uid.UID{} }))
func GetParseable[T parseable.Parseable](ds *Dataset, t *tag.Tag, parser parseable.Parser[T]) (T, error) {
	var zero T
	_, exists := ds.Get(t)
	if !exists {
		return zero, fmt.Errorf("element %s not found", t)
	}

	value, ok := ds.GetString(t)
	if !ok {
		return zero, fmt.Errorf("element %s is not a string type", t)
	}
	if value == "" {
		return zero, fmt.Errorf("element %s is empty", t)
	}

	return parser(value)
}

// GetUID retrieves a UID element and parses it.
func (ds *Dataset) GetUID(t *tag.Tag) (*uid.UID, error) {
	return GetParseable(ds, t, parseable.ParserFor(func() *uid.UID { return &uid.UID{} }))
}

// GetTransferSyntax retrieves the Transfer Syntax UID and returns the TransferSyntax.
func (ds *Dataset) GetTransferSyntax() (*transfer.Syntax, error) {
	return GetParseable(ds, tag.TransferSyntaxUID, parseable.ParserFor(func() *transfer.Syntax { return &transfer.Syntax{} }))
}

// GetDateRange retrieves a date element and parses it as a DateRange.
// This supports DICOM query format: "YYYYMMDD-YYYYMMDD", "YYYYMMDD-", "-YYYYMMDD", or single date.
func (ds *Dataset) GetDateRange(t *tag.Tag) (*daterange.DateRange, error) {
	elem, exists := ds.Get(t)
	if !exists {
		return nil, fmt.Errorf("element %s not found", t)
	}

	dateElem, ok := elem.(*element.Date)
	if !ok {
		values, err := element.CanonicalStrings(elem)
		if err != nil || elem.ValueRepresentation() != vr.DA {
			return nil, fmt.Errorf("element %s is not a Date type", t)
		}
		dateElem = element.NewDate(t, values)
	}

	return dateElem.GetDateRange()
}

// GetTimeRange retrieves a time element and parses it as a TimeRange.
func (ds *Dataset) GetTimeRange(t *tag.Tag) (*daterange.TimeRange, error) {
	elem, exists := ds.Get(t)
	if !exists {
		return nil, fmt.Errorf("element %s not found", t)
	}

	timeElem, ok := elem.(*element.Time)
	if !ok {
		values, err := element.CanonicalStrings(elem)
		if err != nil || elem.ValueRepresentation() != vr.TM {
			return nil, fmt.Errorf("element %s is not a Time type", t)
		}
		timeElem = element.NewTime(t, values)
	}

	return timeElem.GetTimeRange()
}

// GetDateTimeRange retrieves a datetime element and parses it as a DateTimeRange.
func (ds *Dataset) GetDateTimeRange(t *tag.Tag) (*daterange.DateTimeRange, error) {
	elem, exists := ds.Get(t)
	if !exists {
		return nil, fmt.Errorf("element %s not found", t)
	}

	dtElem, ok := elem.(*element.DateTime)
	if !ok {
		values, err := element.CanonicalStrings(elem)
		if err != nil || elem.ValueRepresentation() != vr.DT {
			return nil, fmt.Errorf("element %s is not a DateTime type", t)
		}
		dtElem = element.NewDateTime(t, values)
	}

	return dtElem.GetDateTimeRange()
}
