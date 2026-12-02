// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package imaging

import "github.com/cocosip/go-dicom/pkg/imaging/histogram"

// Histogram counts values in a fixed range. Histograms have no dependency on
// imaging, so the implementation now lives in pkg/imaging/histogram.
//
// Deprecated: use histogram.Histogram. This alias keeps the previously
// published imaging API working and is removed in the next major version.
type Histogram = histogram.Histogram

// NewHistogram returns a histogram covering the inclusive value range.
//
// Deprecated: use histogram.NewHistogram.
func NewHistogram(minimum, maximum int) (*Histogram, error) {
	return histogram.NewHistogram(minimum, maximum)
}
