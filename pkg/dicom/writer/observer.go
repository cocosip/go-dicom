// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package writer

import (
	"io"

	"github.com/cocosip/go-dicom/pkg/dicom/walk"
)

// WithSequenceItemObserver reports the absolute position of each written sequence item.
// Deflated transfer syntaxes are not supported because compressed stream positions do
// not identify item offsets in the decoded dataset.
func WithSequenceItemObserver(observer walk.SequenceItemObserver) WriteOption {
	return func(w *Writer) {
		w.sequenceItemObserver = observer
	}
}

type positionWriter struct {
	writer io.Writer
	offset uint64
}

func (w *positionWriter) Write(p []byte) (int, error) {
	n, err := w.writer.Write(p)
	w.offset += uint64(n) // #nosec G115 -- Write never returns a negative count
	return n, err
}
