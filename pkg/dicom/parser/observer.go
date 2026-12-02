// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package parser

import (
	"github.com/cocosip/go-dicom/pkg/dicom/walk"
)

// SequenceItemPosition describes the physical location of a parsed sequence item.
// Offset is the absolute byte position of the item's (FFFE,E000) tag.
type SequenceItemPosition = walk.SequenceItemPosition

// SequenceItemObserver receives sequence item positions as items are parsed.
type SequenceItemObserver = walk.SequenceItemObserver

// WithSequenceItemObserver reports the absolute position of each parsed sequence item.
// Deflated transfer syntaxes are not supported because compressed stream positions do
// not identify item offsets in the decoded dataset.
func WithSequenceItemObserver(observer SequenceItemObserver) Option {
	return func(ctx *parseContext) {
		ctx.sequenceItemObserver = observer
	}
}
