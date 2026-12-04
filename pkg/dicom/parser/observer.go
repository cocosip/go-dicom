// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package parser

import (
	"github.com/cocosip/go-dicom/pkg/dicom/walk"
)

// WithSequenceItemObserver reports the absolute position of each parsed sequence item.
// Deflated transfer syntaxes are not supported because compressed stream positions do
// not identify item offsets in the decoded dataset.
func WithSequenceItemObserver(observer walk.SequenceItemObserver) Option {
	return func(ctx *parseContext) {
		ctx.sequenceItemObserver = observer
	}
}
