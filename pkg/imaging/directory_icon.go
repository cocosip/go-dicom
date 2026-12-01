// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package imaging

import (
	"fmt"
	"image"
	"math"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/imaging/codec"
	"github.com/cocosip/go-dicom/pkg/imaging/pixeldata"
	golangdraw "golang.org/x/image/draw"
)

const maximumDirectoryIconDimension = 128

// DirectoryIconGenerator renders DICOM datasets as DICOMDIR-compatible icons.
type DirectoryIconGenerator struct {
	registry *codec.Registry
}

// NewDirectoryIconGenerator creates a pure-Go DICOMDIR icon generator using registry.
func NewDirectoryIconGenerator(registry *codec.Registry) *DirectoryIconGenerator {
	return &DirectoryIconGenerator{registry: registry}
}

// GenerateDirectoryIcon renders frame as an 8-bit grayscale image no larger than 128x128.
func (g *DirectoryIconGenerator) GenerateDirectoryIcon(ds *dataset.Dataset, frame int) (width, height int, pixels []byte, err error) {
	if g == nil {
		return 0, 0, nil, fmt.Errorf("directory icon generator cannot be nil")
	}
	if ds == nil {
		return 0, 0, nil, fmt.Errorf("DICOM Dataset cannot be nil")
	}
	numberOfFrames := pixeldata.FrameCountFromDataset(ds)
	if frame < 0 || frame >= numberOfFrames {
		return 0, 0, nil, fmt.Errorf("frame index out of range: %d (total: %d)", frame, numberOfFrames)
	}
	// An icon shows one frame, so only that frame is materialized; loading the
	// whole instance would unpack every frame of a multi-frame series for it.
	pixelData, err := pixeldata.FrameFromDataset(ds, frame)
	if err != nil {
		return 0, 0, nil, fmt.Errorf("create DICOM pixel data: %w", err)
	}

	dicomImage := NewDicomImage(pixelData)
	// Attach the dataset so a DICOMDIR icon honors stored Window Center/Width,
	// VOI LUT and Rescale Slope/Intercept instead of falling back to a
	// data-derived window.
	dicomImage.dataset = ds.Clone()
	if pixelData.Info.Encapsulated {
		if g.registry == nil {
			return 0, 0, nil, fmt.Errorf("directory icon codec registry is nil")
		}
		syntax, err := transfer.Parse(pixelData.Info.TransferSyntaxUID)
		if err != nil {
			return 0, 0, nil, fmt.Errorf("parse pixel transfer syntax: %w", err)
		}
		decoder, ok := g.registry.Lookup(syntax)
		if !ok {
			return 0, 0, nil, fmt.Errorf("no codec registered for transfer syntax %s", syntax.UID().UID())
		}
		if err := dicomImage.DecodeIfNeeded(decoder, decoder.DefaultParameters()); err != nil {
			return 0, 0, nil, err
		}
	}

	rendered, err := dicomImage.RenderFrameImage(0)
	if err != nil {
		return 0, 0, nil, err
	}
	width, height = directoryIconDimensions(rendered.Bounds().Dx(), rendered.Bounds().Dy())
	gray := image.NewGray(image.Rect(0, 0, width, height))
	golangdraw.CatmullRom.Scale(gray, gray.Bounds(), rendered, rendered.Bounds(), golangdraw.Src, nil)

	pixels = make([]byte, width*height)
	for y := 0; y < height; y++ {
		start := gray.PixOffset(0, y)
		copy(pixels[y*width:(y+1)*width], gray.Pix[start:start+width])
	}
	return width, height, pixels, nil
}

func directoryIconDimensions(width, height int) (int, int) {
	if width <= maximumDirectoryIconDimension && height <= maximumDirectoryIconDimension {
		return width, height
	}
	scale := float64(maximumDirectoryIconDimension) / float64(max(width, height))
	resizedWidth := max(1, int(math.Round(float64(width)*scale)))
	resizedHeight := max(1, int(math.Round(float64(height)*scale)))
	return resizedWidth, resizedHeight
}
