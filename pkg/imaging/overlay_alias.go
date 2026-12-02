// Copyright (c) 2025 go-dicom authors.
// Licensed under the MIT License.

package imaging

import "github.com/cocosip/go-dicom/pkg/imaging/render"

// DicomOverlayData holds the data of one DICOM overlay plane. Overlay data is a
// rendering concern, so the implementation now lives in pkg/imaging/render.
//
// Deprecated: use render.DicomOverlayData. These aliases keep the previously
// published imaging API working and are removed in the next major version.
type DicomOverlayData = render.DicomOverlayData

// OverlayType identifies the meaning of an overlay's stored values.
//
// Deprecated: use render.OverlayType.
type OverlayType = render.OverlayType

// Overlay type constants, re-exported for existing importers.
//
// Deprecated: use the constants in pkg/imaging/render.
const (
	OverlayGraphics = render.OverlayGraphics
	OverlayROI      = render.OverlayROI
)

// NewDicomOverlayData returns overlay data for the given overlay group.
//
// Deprecated: use render.NewDicomOverlayData.
func NewDicomOverlayData(group uint16) *DicomOverlayData { return render.NewDicomOverlayData(group) }

// OverlayGroupNumbers returns all valid overlay group numbers.
//
// Deprecated: use render.OverlayGroupNumbers.
func OverlayGroupNumbers() []uint16 { return render.OverlayGroupNumbers() }
