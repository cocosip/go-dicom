// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package pixeldata

import (
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/pixel"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/io/buffer"
)

func TestFrameInfoFromDatasetPhotometricInterpretation(t *testing.T) {
	tests := []struct {
		name        string
		raw         string
		samples     uint16
		palette     bool
		partialLUTs bool
		wantValue   string
	}{
		{
			name:      "NUL-padded MONOCHROME1",
			raw:       "MONOCHROME1\x00",
			wantValue: pixel.Monochrome1.Value,
		},
		{
			name:      "NUL-padded MONOCHROME2",
			raw:       "MONOCHROME2\x00",
			wantValue: pixel.Monochrome2.Value,
		},
		{
			name:      "legacy MONOCHROME alias",
			raw:       "MONOCHROME\x00",
			wantValue: pixel.Monochrome2.Value,
		},
		{
			name:      "missing multi-sample defaults to RGB",
			samples:   3,
			wantValue: pixel.RGBPhotometric.Value,
		},
		{
			name:      "missing single-sample with palette LUT defaults to PALETTE COLOR",
			samples:   1,
			palette:   true,
			wantValue: pixel.PaletteColor.Value,
		},
		{
			name:        "missing single-sample with partial palette descriptors defaults to MONOCHROME2",
			samples:     1,
			partialLUTs: true,
			wantValue:   pixel.Monochrome2.Value,
		},
		{
			name:      "missing single-sample defaults to MONOCHROME2",
			samples:   1,
			wantValue: pixel.Monochrome2.Value,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ds := dataset.New()
			add := func(elem element.Element) {
				t.Helper()
				if err := ds.Add(elem); err != nil {
					t.Fatalf("add %s: %v", elem.Tag(), err)
				}
			}
			add(element.NewUnsignedShort(tag.Rows, []uint16{1}))
			add(element.NewUnsignedShort(tag.Columns, []uint16{2}))
			add(element.NewUnsignedShort(tag.SamplesPerPixel, []uint16{tt.samples}))
			if tt.raw != "" {
				add(element.NewStringFromBuffer(tag.PhotometricInterpretation, vr.CS,
					buffer.NewMemory([]byte(tt.raw)), nil))
			}
			if tt.palette {
				add(element.NewUnsignedShort(tag.RedPaletteColorLookupTableDescriptor, []uint16{0, 0, 0}))
				add(element.NewUnsignedShort(tag.GreenPaletteColorLookupTableDescriptor, []uint16{0, 0, 0}))
				add(element.NewUnsignedShort(tag.BluePaletteColorLookupTableDescriptor, []uint16{0, 0, 0}))
			}
			if tt.partialLUTs {
				add(element.NewUnsignedShort(tag.RedPaletteColorLookupTableDescriptor, []uint16{0, 0, 0}))
			}
			add(element.NewOtherByte(tag.PixelData, []byte{0, 0}))

			info, err := FrameInfoFromDataset(ds)
			if err != nil {
				t.Fatalf("FrameInfoFromDataset() error = %v", err)
			}
			if got := info.PhotometricInterpretation.Value; got != tt.wantValue {
				t.Fatalf("PhotometricInterpretation = %q, want %q", got, tt.wantValue)
			}
		})
	}
}
