// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package pixeldata

import (
	"fmt"
	"strconv"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/pixel"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
)

// NewForDataset creates empty pixel data using image metadata and the internal
// transfer syntax of a Dataset. The Dataset does not need to contain Pixel
// Data yet, and the Pixel Data VR is derived without caller input.
func NewForDataset(ds *dataset.Dataset) (*Data, error) {
	if ds == nil {
		return nil, fmt.Errorf("dataset cannot be nil")
	}
	syntax := ds.InternalTransferSyntax()
	if syntax == nil {
		return nil, fmt.Errorf("cannot determine Pixel Data VR: missing Transfer Syntax")
	}

	rows, err := ds.GetUInt16(tag.Rows, 0)
	if err != nil {
		return nil, fmt.Errorf("missing or invalid Rows tag: %w", err)
	}
	columns, err := ds.GetUInt16(tag.Columns, 0)
	if err != nil {
		return nil, fmt.Errorf("missing or invalid Columns tag: %w", err)
	}
	bitsAllocated, err := ds.GetUInt16(tag.BitsAllocated, 0)
	if err != nil {
		return nil, fmt.Errorf("cannot determine Pixel Data VR: missing or invalid Bits Allocated: %w", err)
	}
	if syntax.IsEncapsulated() && bitsAllocated > 16 {
		return nil, fmt.Errorf("cannot represent encapsulated Pixel Data with Bits Allocated %d", bitsAllocated)
	}

	bitsStored, err := optionalDatasetUInt16(ds, tag.BitsStored)
	if err != nil {
		return nil, err
	}
	if bitsStored == 0 {
		bitsStored = bitsAllocated
	}
	highBit, err := optionalDatasetUInt16(ds, tag.HighBit)
	if err != nil {
		return nil, err
	}
	if highBit == 0 && bitsStored > 1 {
		highBit = bitsStored - 1
	}
	samplesPerPixel, err := optionalDatasetUInt16(ds, tag.SamplesPerPixel)
	if err != nil {
		return nil, err
	}
	if samplesPerPixel == 0 {
		samplesPerPixel = 1
	}
	representation, err := optionalDatasetUInt16(ds, tag.PixelRepresentation)
	if err != nil {
		return nil, err
	}
	planarConfiguration, err := optionalDatasetUInt16(ds, tag.PlanarConfiguration)
	if err != nil {
		return nil, err
	}

	photometricText, photometric, err := datasetPhotometricInterpretation(ds, samplesPerPixel)
	if err != nil {
		return nil, fmt.Errorf("invalid Photometric Interpretation %q: %w", photometricText, err)
	}

	info := &Info{
		Width:                     columns,
		Height:                    rows,
		NumberOfFrames:            1,
		BitsAllocated:             bitsAllocated,
		BitsStored:                bitsStored,
		HighBit:                   highBit,
		SamplesPerPixel:           samplesPerPixel,
		PixelRepresentation:       pixel.Representation(representation),
		PlanarConfiguration:       pixel.PlanarConfiguration(planarConfiguration),
		PhotometricInterpretation: photometric,
		Encapsulated:              syntax.IsEncapsulated(),
		TransferSyntaxUID:         syntax.UID().UID(),
	}
	if info.Encapsulated {
		info.VRCode = vr.CodeOB
	} else {
		info.VRCode = nativePixelDataVR(info)
	}

	return New(info)
}

// WriteToDataset materializes the current frames as a DICOM Pixel Data
// element, derives OB/OW/fragment representation, and updates Number of
// Frames. The target Dataset transfer syntax must match the pixel data.
func (pd *Data) WriteToDataset(ds *dataset.Dataset) error {
	if pd == nil || pd.Info == nil {
		return fmt.Errorf("pixel data info is nil")
	}
	if ds == nil {
		return fmt.Errorf("dataset cannot be nil")
	}
	syntax := ds.InternalTransferSyntax()
	if syntax == nil {
		return fmt.Errorf("cannot write Pixel Data: missing Transfer Syntax")
	}
	if pd.Info.TransferSyntaxUID != "" && pd.Info.TransferSyntaxUID != syntax.UID().UID() {
		return fmt.Errorf(
			"pixel data transfer syntax %s does not match Dataset Transfer Syntax %s",
			pd.Info.TransferSyntaxUID,
			syntax.UID().UID(),
		)
	}
	if len(pd.frames) == 0 {
		return fmt.Errorf("pixel data has no frames")
	}
	bitsAllocated, err := ds.GetUInt16(tag.BitsAllocated, 0)
	if err != nil {
		return fmt.Errorf("missing or invalid Bits Allocated: %w", err)
	}
	if bitsAllocated != pd.Info.BitsAllocated {
		return fmt.Errorf(
			"pixel data Bits Allocated %d does not match Dataset Bits Allocated %d",
			pd.Info.BitsAllocated,
			bitsAllocated,
		)
	}
	if err := validateWriteMetadata(ds, pd.Info); err != nil {
		return err
	}

	// Materialize against a temporary view so neither the source metadata nor
	// the target Dataset is changed until every operation has succeeded.
	materializedInfo := *pd.Info
	materializedInfo.TransferSyntaxUID = syntax.UID().UID()
	materializedInfo.NumberOfFrames = len(pd.frames)
	materialized := *pd
	materialized.Info = &materializedInfo
	pixelElement, err := materialized.ToElement()
	if err != nil {
		return err
	}
	working, err := ds.DeepCloneChecked()
	if err != nil {
		return fmt.Errorf("clone Dataset before writing Pixel Data: %w", err)
	}
	frameCountElement := element.NewIntegerString(tag.NumberOfFrames, []string{strconv.Itoa(len(pd.frames))})
	if err := working.AddOrUpdate(frameCountElement); err != nil {
		return fmt.Errorf("update Number of Frames: %w", err)
	}
	working.Remove(tag.ExtendedOffsetTable)
	working.Remove(tag.ExtendedOffsetTableLengths)
	if err := working.AddOrUpdate(pixelElement); err != nil {
		return fmt.Errorf("update Pixel Data: %w", err)
	}
	if err := ds.ReplaceFrom(working); err != nil {
		return fmt.Errorf("commit Pixel Data Dataset update: %w", err)
	}
	pd.Info.TransferSyntaxUID = materializedInfo.TransferSyntaxUID
	pd.Info.NumberOfFrames = materializedInfo.NumberOfFrames
	return nil
}

func validateWriteMetadata(ds *dataset.Dataset, info *Info) error {
	if info.PhotometricInterpretation != nil &&
		info.PhotometricInterpretation.Value == pixel.RGBPhotometric.Value &&
		info.SamplesPerPixel != 3 {
		return fmt.Errorf("DICOM RGB requires Samples Per Pixel 3, got %d", info.SamplesPerPixel)
	}
	rows, err := ds.GetUInt16(tag.Rows, 0)
	if err != nil {
		return fmt.Errorf("missing or invalid Rows tag: %w", err)
	}
	if rows != info.Height {
		return fmt.Errorf("pixel data Height %d does not match Dataset Rows %d", info.Height, rows)
	}
	columns, err := ds.GetUInt16(tag.Columns, 0)
	if err != nil {
		return fmt.Errorf("missing or invalid Columns tag: %w", err)
	}
	if columns != info.Width {
		return fmt.Errorf("pixel data Width %d does not match Dataset Columns %d", info.Width, columns)
	}
	compare := []struct {
		name string
		tag  *tag.Tag
		want uint16
	}{
		{"Samples Per Pixel", tag.SamplesPerPixel, info.SamplesPerPixel},
		{"Bits Stored", tag.BitsStored, info.BitsStored},
		{"High Bit", tag.HighBit, info.HighBit},
		{"Pixel Representation", tag.PixelRepresentation, uint16(info.PixelRepresentation)},
		{"Planar Configuration", tag.PlanarConfiguration, uint16(info.PlanarConfiguration)},
	}
	for _, item := range compare {
		got, err := optionalDatasetUInt16(ds, item.tag)
		if err != nil {
			return fmt.Errorf("cannot validate pixel data %s: %w", item.name, err)
		}
		if got != item.want {
			return fmt.Errorf("pixel data %s %d does not match Dataset %s %d", item.name, item.want, item.name, got)
		}
	}
	photometricText, ok := ds.GetString(tag.PhotometricInterpretation)
	if !ok || info.PhotometricInterpretation == nil {
		return fmt.Errorf("pixel data Photometric Interpretation %q does not match Dataset %q", photometricText, info.PhotometricInterpretation)
	}
	photometric, err := pixel.ParsePhotometricInterpretation(photometricText)
	if err != nil || photometric.Value != info.PhotometricInterpretation.Value {
		return fmt.Errorf("pixel data Photometric Interpretation %q does not match Dataset %q", info.PhotometricInterpretation.Value, photometricText)
	}
	return nil
}
