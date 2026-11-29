// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package element_test

import (
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/io/endian"
)

// TestNewAttributeTagRejectsNilValue verifies that a nil tag value is reported
// instead of being encoded as (0000,0000).
func TestNewAttributeTagRejectsNilValue(t *testing.T) {
	if _, err := element.NewAttributeTag(tag.DimensionIndexPointer, []*tag.Tag{nil}); err == nil {
		t.Fatal("NewAttributeTag() error = nil, want an error for a nil tag value")
	}

	if _, err := element.NewAttributeTagWithEndian(tag.DimensionIndexPointer, []*tag.Tag{tag.Rows, nil}, endian.Little); err == nil {
		t.Fatal("NewAttributeTagWithEndian() error = nil, want an error for a nil tag value")
	}
}
