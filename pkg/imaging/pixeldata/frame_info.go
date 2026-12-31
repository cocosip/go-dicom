// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package pixeldata

import (
	"fmt"

	"github.com/cocosip/go-dicom/pkg/dicom/codec"
	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/pixel"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
)

// pixelDataFamily lists the Pixel Data tags in tag order. A dataset carries at
// most one of them: Pixel Data for integer samples, Float Pixel Data for 32-bit
// float samples and Double Float Pixel Data for 64-bit float samples (PS3.3
// C.7.6.3.1.3).
var pixelDataFamily = [...]*tag.Tag{tag.PixelData, tag.FloatPixelData, tag.DoubleFloatPixelData}

// FloatPixelDataSampleSize returns the bytes per sample of Float Pixel Data or
// Double Float Pixel Data, or 0 for the integer Pixel Data VRs.
func FloatPixelDataSampleSize(pixelTag *tag.Tag) int {
	switch {
	case pixelTag == nil:
		return 0
	case tag.FloatPixelData.Equals(pixelTag):
		return 4
	case tag.DoubleFloatPixelData.Equals(pixelTag):
		return 8
	default:
		return 0
	}
}

// FindPixelDataElement returns the dataset's Pixel Data family element and the
// tag it was found under. Only one member of the family may be present.
func FindPixelDataElement(ds *dataset.Dataset) (element.Element, *tag.Tag, bool) {
	for _, pixelTag := range pixelDataFamily {
		if elem, ok := ds.Get(pixelTag); ok {
			return elem, pixelTag, true
		}
	}
	return nil, nil, false
}

// IsFloatPixelDataTag reports whether pixelTag is Float Pixel Data or Double
// Float Pixel Data.
func IsFloatPixelDataTag(pixelTag *tag.Tag) bool {
	return FloatPixelDataSampleSize(pixelTag) != 0
}

// FrameInfoFromDataset derives the codec-facing pixel format of a dataset from
// its Pixel Data family tag and image pixel module attributes. It is the single
// mapping from DICOM metadata to codec.FrameInfo, so readers, writers and
// transcoders cannot disagree about a frame's pixel format.
//
// Absent attributes take the DICOM defaults that real-world files rely on:
// Bits Allocated 16, Bits Stored = Bits Allocated, High Bit = Bits Stored-1, one
// sample per pixel and MONOCHROME2. Float Pixel Data and Double Float Pixel Data
// fix the sample width even when Bits Allocated is absent.
func FrameInfoFromDataset(ds *dataset.Dataset) (codec.FrameInfo, error) {
	if ds == nil {
		return codec.FrameInfo{}, fmt.Errorf("dataset cannot be nil")
	}
	_, pixelTag, ok := FindPixelDataElement(ds)
	if !ok {
		return codec.FrameInfo{}, fmt.Errorf("missing Pixel Data tag")
	}
	return frameInfoFromDataset(ds, pixelTag)
}

// frameInfoFromDataset reads the image pixel attributes for pixelTag.
func frameInfoFromDataset(ds *dataset.Dataset, pixelTag *tag.Tag) (codec.FrameInfo, error) {
	rows, err := ds.GetUInt16(tag.Rows, 0)
	if err != nil {
		return codec.FrameInfo{}, fmt.Errorf("missing or invalid Rows tag: %w", err)
	}
	columns, err := ds.GetUInt16(tag.Columns, 0)
	if err != nil {
		return codec.FrameInfo{}, fmt.Errorf("missing or invalid Columns tag: %w", err)
	}

	bitsAllocated, err := optionalDatasetUInt16(ds, tag.BitsAllocated)
	if err != nil {
		return codec.FrameInfo{}, err
	}
	if sampleSize := FloatPixelDataSampleSize(pixelTag); sampleSize != 0 && bitsAllocated < uint16(sampleSize)*8 {
		bitsAllocated = uint16(sampleSize) * 8
	}
	if bitsAllocated == 0 {
		bitsAllocated = 16
	}

	bitsStored, err := optionalDatasetUInt16(ds, tag.BitsStored)
	if err != nil {
		return codec.FrameInfo{}, err
	}
	if bitsStored == 0 {
		bitsStored = bitsAllocated
	}

	highBit, err := optionalDatasetUInt16(ds, tag.HighBit)
	if err != nil {
		return codec.FrameInfo{}, err
	}
	if highBit == 0 && bitsStored > 0 {
		highBit = bitsStored - 1
	}

	samplesPerPixel, err := optionalDatasetUInt16(ds, tag.SamplesPerPixel)
	if err != nil {
		return codec.FrameInfo{}, err
	}
	if samplesPerPixel == 0 {
		samplesPerPixel = 1
	}

	photometric, photometricValue, err := datasetPhotometricInterpretation(ds, samplesPerPixel)
	if err != nil {
		return codec.FrameInfo{}, fmt.Errorf("invalid photometric interpretation %q: %w", photometric, err)
	}

	representationValue, err := optionalDatasetUInt16(ds, tag.PixelRepresentation)
	if err != nil {
		return codec.FrameInfo{}, err
	}
	planarConfiguration, err := optionalDatasetUInt16(ds, tag.PlanarConfiguration)
	if err != nil {
		return codec.FrameInfo{}, err
	}
	representation := pixel.Representation(representationValue)
	return codec.FrameInfo{
		Width:                     columns,
		Height:                    rows,
		BitDepth:                  *pixel.NewBitDepth(bitsAllocated, bitsStored, highBit, representation.IsSigned()),
		SamplesPerPixel:           samplesPerPixel,
		PixelRepresentation:       representation,
		PlanarConfiguration:       pixel.PlanarConfiguration(planarConfiguration),
		PhotometricInterpretation: *photometricValue,
	}, nil
}

// optionalDatasetUInt16 reads a uint16 image attribute when present. An absent
// element returns 0 so callers retain their legacy defaults, while a present
// element of the wrong type or with an unreadable value is an error.
func optionalDatasetUInt16(ds *dataset.Dataset, t *tag.Tag) (uint16, error) {
	if !ds.Contains(t) {
		return 0, nil
	}
	value, err := ds.GetUInt16(t, 0)
	if err != nil {
		return 0, fmt.Errorf("invalid %s tag: %w", t, err)
	}
	return value, nil
}

// datasetPhotometricInterpretation parses (0028,0004), tolerating whitespace/NUL
// padding and the legacy MONOCHROME alias. When the element is absent, legacy
// files are inferred the way radicom does: RGB for multi-sample data, palette
// color when all three Palette Color Lookup Table descriptors are present, and
// MONOCHROME2 otherwise.
func datasetPhotometricInterpretation(ds *dataset.Dataset, samplesPerPixel uint16) (string, *pixel.PhotometricInterpretation, error) {
	value := ""
	if ds.Contains(tag.PhotometricInterpretation) {
		decoded, err := ds.GetStringWithError(tag.PhotometricInterpretation)
		if err != nil {
			return "", nil, fmt.Errorf("unreadable Photometric Interpretation tag: %w", err)
		}
		value = decoded
	}
	if value == "" {
		switch {
		case samplesPerPixel > 1:
			value = pixel.RGBPhotometric.Value
		case ds.Contains(tag.RedPaletteColorLookupTableDescriptor) &&
			ds.Contains(tag.GreenPaletteColorLookupTableDescriptor) &&
			ds.Contains(tag.BluePaletteColorLookupTableDescriptor):
			value = pixel.PaletteColor.Value
		default:
			value = pixel.Monochrome2.Value
		}
	}
	pi, err := pixel.ParsePhotometricInterpretation(value)
	if err != nil {
		return value, nil, err
	}
	return value, pi, nil
}
