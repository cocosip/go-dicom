// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package dataset

import (
	"fmt"
	"strings"

	"github.com/cocosip/go-dicom/pkg/dicom/tag"
)

// PathSegment identifies an element, Sequence item, or fragment in a Dataset
// path. ItemIndex and FragmentIndex are mutually exclusive.
type PathSegment struct {
	Tag           *tag.Tag
	ItemIndex     *int
	FragmentIndex *int
}

// Path identifies a location in a Dataset hierarchy.
type Path []PathSegment

// ClonePath returns an independent path snapshot, including mutable Tags and
// index values.
func ClonePath(path Path) Path {
	if path == nil {
		return nil
	}
	clone := make(Path, len(path))
	for index, segment := range path {
		clone[index] = cloneSegment(segment)
	}
	return clone
}

// FormatPath returns a stable human-readable Dataset path.
func FormatPath(path Path) string {
	if len(path) == 0 {
		return "<dataset>"
	}
	parts := make([]string, 0, len(path))
	for _, segment := range path {
		part := "<unknown-tag>"
		if segment.Tag != nil {
			part = segment.Tag.String()
		}
		if segment.ItemIndex != nil {
			part += fmt.Sprintf("[%d]", *segment.ItemIndex)
		}
		if segment.FragmentIndex != nil {
			part += fmt.Sprintf("#%d", *segment.FragmentIndex)
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, "/")
}

// appendPath returns path plus segment as a new slice.
//
// The existing segments are shared with path rather than cloned. Every path the
// walk builds is already walk-owned and every event hands the caller a
// ClonePath snapshot, so the independence contract is preserved while a deep
// sequence no longer re-clones its whole ancestor chain per visited element.
func appendPath(path Path, segment PathSegment) Path {
	result := make(Path, len(path)+1)
	copy(result, path)
	result[len(path)] = cloneSegment(segment)
	return result
}

func cloneSegment(segment PathSegment) PathSegment {
	cloned := PathSegment{Tag: segment.Tag.Clone()}
	if segment.ItemIndex != nil {
		index := *segment.ItemIndex
		cloned.ItemIndex = &index
	}
	if segment.FragmentIndex != nil {
		index := *segment.FragmentIndex
		cloned.FragmentIndex = &index
	}
	return cloned
}
