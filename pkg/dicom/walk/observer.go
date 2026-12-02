// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

// Package walk provides the sequence-item position contract shared by the
// parser and the writer.
package walk

import (
	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
)

// SequenceItemPosition describes the physical location of one sequence item.
// Offset is the absolute byte position of the item's (FFFE,E000) tag, so the
// same value identifies a parsed and a written item.
type SequenceItemPosition struct {
	SequenceTag *tag.Tag
	Item        *dataset.Dataset
	Offset      uint64
}

// SequenceItemObserver receives sequence item positions in stream order.
type SequenceItemObserver func(SequenceItemPosition) error
