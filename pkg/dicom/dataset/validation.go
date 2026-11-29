// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package dataset

import (
	"errors"
	"fmt"

	"github.com/cocosip/go-dicom/pkg/dicom/dict"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
)

// ValidationKind identifies the stage that rejected a Dataset value.
type ValidationKind string

const (
	// ValidationStructural identifies an invalid Dataset or element structure.
	ValidationStructural ValidationKind = "structural"
	// ValidationValue identifies an invalid value for the element's actual VR.
	ValidationValue ValidationKind = "value"
	// ValidationVM identifies a dictionary value-multiplicity mismatch.
	ValidationVM ValidationKind = "vm"
	// ValidationVR identifies a tag and value-representation mismatch.
	ValidationVR ValidationKind = "vr"
)

// ValidationError reports a Dataset validation failure and retains its cause.
type ValidationError struct {
	Kind  ValidationKind
	Path  Path
	Cause error
}

func (e *ValidationError) Error() string {
	if e == nil {
		return "<nil>"
	}
	path := FormatPath(e.Path)
	if e.Cause == nil {
		return fmt.Sprintf("DICOM %s validation failed at %s", e.Kind, path)
	}
	return fmt.Sprintf("DICOM %s validation failed at %s: %v", e.Kind, path, e.Cause)
}

// Unwrap returns the original element, VR, VM, or structural error.
func (e *ValidationError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// Validate recursively validates every element in tag order. This explicit
// operation always validates, regardless of the Dataset automatic-validation
// setting.
func (ds *Dataset) Validate() error {
	return validateDataset(ds, nil)
}

// ValidateSkipping validates every element recursively like Validate, but does
// not descend into sequences whose tags are listed in skip. Callers that
// validate those subtrees themselves use this to avoid walking them twice.
func (ds *Dataset) ValidateSkipping(skip ...*tag.Tag) error {
	return validateDatasetSkipping(ds, nil, skip)
}

func validateDataset(ds *Dataset, path Path) error {
	return validateDatasetSkipping(ds, path, nil)
}

func validateDatasetSkipping(ds *Dataset, path Path, skip []*tag.Tag) error {
	if ds == nil {
		return validationError(ValidationStructural, path, fmt.Errorf("dataset is nil"))
	}
	err := Walk(ds, func(event WalkEvent) (WalkAction, error) {
		// Paths are read-only here; validationError clones the path it retains,
		// so sharing the walk's tag pointers is safe.
		eventPath := joinPath(path, event.Path)
		switch event.Kind {
		case WalkElement, WalkFragmentBegin:
			if err := validateElementAtPath(event.Element, eventPath); err != nil {
				return WalkContinue, err
			}
		case WalkSequenceBegin:
			if isSkippedSequence(event.Element, skip) {
				return WalkSkipChildren, nil
			}
		}
		return WalkContinue, nil
	})
	if err == nil {
		return nil
	}
	var validationErr *ValidationError
	if errors.As(err, &validationErr) {
		return validationErr
	}
	var walkErr *WalkError
	if errors.As(err, &walkErr) {
		walkPath := joinPath(path, walkErr.Path)
		return validationError(ValidationStructural, walkPath, walkErr.Cause)
	}
	return validationError(ValidationStructural, path, err)
}

// joinPath concatenates two read-only paths without cloning tags.
func joinPath(base, extra Path) Path {
	if len(base) == 0 {
		return extra
	}
	if len(extra) == 0 {
		return base
	}
	joined := make(Path, len(base)+len(extra))
	copy(joined, base)
	copy(joined[len(base):], extra)
	return joined
}

func isSkippedSequence(elem element.Element, skip []*tag.Tag) bool {
	if len(skip) == 0 || isNilElement(elem) || elem.Tag() == nil {
		return false
	}
	value := elem.Tag().ToUint32()
	for _, t := range skip {
		if t != nil && t.ToUint32() == value {
			return true
		}
	}
	return false
}

func validateElement(elem element.Element, path Path) error {
	if isNilElement(elem) {
		return validationError(ValidationStructural, path, fmt.Errorf("element is nil"))
	}
	t := elem.Tag()
	if t == nil {
		return validationError(ValidationStructural, path, fmt.Errorf("element tag is nil"))
	}
	// Validate the element itself. Nested sequence items were validated when
	// they were added to their own datasets, which is also what fo-dicom does
	// (DicomItem.Validate validates one item); a full Walk here would re-walk
	// the whole subtree for every single Add.
	if _, ok := elem.(*Sequence); ok {
		// A container is validated by walking it: Walk reports its item elements
		// (WalkElement) and never re-enters the container element, so
		// Element.ValidateValue (which re-validates the whole sequence) is not
		// used here.
		wrapper := New()
		wrapper.items[t.ToUint32()] = elem
		return validateDataset(wrapper, path)
	}
	return validateElementAtPath(elem, path)
}

func validateElementAtPath(elem element.Element, elementPath Path) error {
	valueRepresentation := elem.ValueRepresentation()
	if valueRepresentation == nil {
		return validationError(ValidationStructural, elementPath, fmt.Errorf("element VR is nil"))
	}
	if err := validateElementVR(elem); err != nil {
		return validationError(ValidationVR, elementPath, err)
	}
	if err := element.ValidateValue(elem); err != nil {
		return validationError(ValidationValue, elementPath, err)
	}
	if err := validateElementVM(elem, valueRepresentation); err != nil {
		return validationError(ValidationVM, elementPath, err)
	}
	return nil
}

func validateElementVR(elem element.Element) error {
	t := elem.Tag()
	if t == nil || t.IsPrivate() {
		return nil
	}
	entry := dict.Default().Lookup(t)
	if entry == nil {
		return nil
	}
	valueRepresentation := elem.ValueRepresentation()
	for _, allowed := range entry.ValueRepresentations() {
		if allowed.Code() == valueRepresentation.Code() {
			return nil
		}
	}
	return fmt.Errorf("tag %s does not allow VR %s (allowed %v)", t, valueRepresentation.Code(), entry.VRs())
}

func validateSequence(sequence *Sequence, path Path) error {
	if sequence == nil {
		return validationError(ValidationStructural, path, fmt.Errorf("sequence is nil"))
	}
	if sequence.tag == nil {
		return validationError(ValidationStructural, path, fmt.Errorf("sequence tag is nil"))
	}
	return validateElement(sequence, path)
}

// ValidateElementVM reports a dictionary value-multiplicity violation for elem.
//
// The parser disables automatic dataset validation while reading, so callers
// that want VM enforcement at parse time use this through
// parser.WithVMValidation instead of walking the whole dataset again.
func ValidateElementVM(elem element.Element) error {
	if elem == nil {
		return fmt.Errorf("cannot validate a nil element")
	}
	valueRepresentation := elem.ValueRepresentation()
	if valueRepresentation == nil {
		return nil
	}
	return validateElementVM(elem, valueRepresentation)
}

func validateElementVM(elem element.Element, valueRepresentation *vr.VR) error {
	if elem.Count() == 0 || elem.Tag().IsPrivate() || isVMExempt(valueRepresentation) {
		return nil
	}
	entry := dict.Default().Lookup(elem.Tag())
	if entry == nil || entry.ValueMultiplicity() == nil {
		return nil
	}
	valueMultiplicity := entry.ValueMultiplicity()
	if valueMultiplicity.IsValid(elem.Count()) {
		return nil
	}
	return fmt.Errorf("number of values %d does not match VM %s", elem.Count(), valueMultiplicity)
}

func isVMExempt(valueRepresentation *vr.VR) bool {
	switch valueRepresentation.Code() {
	case vr.CodeSQ, vr.CodeOB, vr.CodeOW, vr.CodeOL, vr.CodeOD, vr.CodeOF, vr.CodeOV, vr.CodeUC, vr.CodeUN:
		return true
	default:
		return false
	}
}

func validationError(kind ValidationKind, path Path, cause error) error {
	return &ValidationError{
		Kind:  kind,
		Path:  ClonePath(path),
		Cause: cause,
	}
}
