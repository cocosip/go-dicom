// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package codec

import (
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/pixel"
)

func TestFrameInfoValidateEnforcesPhotometricSampleCounts(t *testing.T) {
	validate := func(photometric *pixel.PhotometricInterpretation, samples uint16) error {
		return FrameInfo{
			Width:                     1,
			Height:                    1,
			BitDepth:                  *pixel.NewBitDepth(8, 8, 7, false),
			SamplesPerPixel:           samples,
			PixelRepresentation:       pixel.UnsignedPixels,
			PlanarConfiguration:       pixel.InterleavedPlanar,
			PhotometricInterpretation: *photometric,
		}.Validate()
	}

	for _, tt := range []struct {
		name        string
		photometric *pixel.PhotometricInterpretation
		samples     uint16
	}{
		{name: "HSV with 4 samples", photometric: pixel.HSVPhotometric, samples: 4},
		{name: "CMYK with 3 samples", photometric: pixel.CMYKPhotometric, samples: 3},
		{name: "ARGB with 3 samples", photometric: pixel.ARGBPhotometric, samples: 3},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := validate(tt.photometric, tt.samples); err == nil {
				t.Fatalf("FrameInfo.Validate() accepted %s with %d samples", tt.name, tt.samples)
			}
		})
	}

	for _, tt := range []struct {
		name        string
		photometric *pixel.PhotometricInterpretation
		samples     uint16
	}{
		{name: "HSV with 3 samples", photometric: pixel.HSVPhotometric, samples: 3},
		{name: "CMYK with 4 samples", photometric: pixel.CMYKPhotometric, samples: 4},
		{name: "ARGB with 4 samples", photometric: pixel.ARGBPhotometric, samples: 4},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := validate(tt.photometric, tt.samples); err != nil {
				t.Fatalf("FrameInfo.Validate() rejected %s: %v", tt.name, err)
			}
		})
	}
}
