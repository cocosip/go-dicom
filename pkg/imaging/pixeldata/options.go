// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package pixeldata

// VRMode controls how non-standard Pixel Data VRs are handled.
type VRMode uint8

const (
	// PixelDataCompatible accepts recoverable non-standard Pixel Data VRs.
	PixelDataCompatible VRMode = iota
	// PixelDataStandard rejects Pixel Data VRs that violate DICOM PS3.5.
	PixelDataStandard
)

// Valid reports whether m is a mode this package implements.
func (m VRMode) Valid() bool {
	return m == PixelDataCompatible || m == PixelDataStandard
}

type readConfig struct {
	vrMode    VRMode
	lutVRMode LUTVRMode
	frame     int
}

// allFrames selects every frame when a ReadOption does not restrict extraction.
const allFrames = -1

// LUTVRMode controls validation of LUT Data value representations.
type LUTVRMode uint8

const (
	// LUTCompatible accepts legacy OB LUT Data for interoperability.
	LUTCompatible LUTVRMode = iota
	// LUTStandard requires the DICOM LUT Data VR to be US or OW.
	LUTStandard
)

// ReadOption configures Dataset Pixel Data extraction.
type ReadOption func(*readConfig)

// WithPixelDataVRMode selects standard validation or compatibility recovery.
func WithPixelDataVRMode(mode VRMode) ReadOption {
	return func(config *readConfig) {
		config.vrMode = mode
	}
}

// WithLUTVRMode selects standard or compatibility validation while reading
// Palette LUT data during Pixel Data extraction.
func WithLUTVRMode(mode LUTVRMode) ReadOption {
	return func(config *readConfig) {
		config.lutVRMode = mode
	}
}

// WithFrame restricts extraction to one zero-based frame. For native data the
// other frames are not copied; for encapsulated data only that frame's
// fragments are assembled.
func WithFrame(frame int) ReadOption {
	return func(config *readConfig) {
		config.frame = frame
	}
}
