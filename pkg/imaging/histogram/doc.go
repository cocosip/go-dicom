// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

// Package histogram counts value occurrences in a fixed range and derives a
// window from them. It has no dependency on the imaging package, so callers that
// only need a histogram do not pull in the image pipeline.
package histogram
