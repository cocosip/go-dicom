// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package imaging

import (
	"image"
	"image/color"

	"github.com/cocosip/go-dicom/pkg/imaging/colorconv"
)

// SetGrayscaleColorMap applies a 256-entry color map to rendered grayscale values.
func (img *DicomImage) SetGrayscaleColorMap(colorMap [256]colorconv.Color32) {
	from, to := img.lutFrameRange()
	img.mu.Lock()
	defer img.mu.Unlock()
	for frame := from; frame <= to; frame++ {
		img.grayscaleColorMaps[frame] = colorMap
	}
}

// GrayscaleColorMap returns the current frame color map and whether one is set.
func (img *DicomImage) GrayscaleColorMap() ([256]colorconv.Color32, bool) {
	img.mu.RLock()
	defer img.mu.RUnlock()
	colorMap, ok := img.grayscaleColorMaps[img.currentFrame]
	return colorMap, ok
}

// ClearGrayscaleColorMap restores normal grayscale rendering.
func (img *DicomImage) ClearGrayscaleColorMap() {
	from, to := img.lutFrameRange()
	img.mu.Lock()
	defer img.mu.Unlock()
	for frame := from; frame <= to; frame++ {
		delete(img.grayscaleColorMaps, frame)
	}
}

func (img *DicomImage) applyGrayscaleColorMap(source image.Image, frame int) image.Image {
	gray, ok := source.(*image.Gray)
	if !ok {
		return source
	}
	img.mu.RLock()
	colorMap, ok := img.grayscaleColorMaps[frame]
	img.mu.RUnlock()
	if !ok {
		return source
	}
	destination := image.NewRGBA(gray.Bounds())
	for y := gray.Bounds().Min.Y; y < gray.Bounds().Max.Y; y++ {
		sourceRow := gray.PixOffset(gray.Bounds().Min.X, y)
		destinationRow := destination.PixOffset(destination.Bounds().Min.X, y)
		for column := 0; column < gray.Bounds().Dx(); column++ {
			mapped := colorMap[gray.Pix[sourceRow+column]]
			// image.RGBA stores premultiplied samples; converting through
			// color.NRGBA keeps the result identical to a per-pixel Set while
			// skipping the interface call and its bounds checks.
			r, g, b, a := color.NRGBA{R: mapped.R, G: mapped.G, B: mapped.B, A: mapped.A}.RGBA()
			offset := destinationRow + column*4
			destination.Pix[offset] = uint8(r >> 8)
			destination.Pix[offset+1] = uint8(g >> 8)
			destination.Pix[offset+2] = uint8(b >> 8)
			destination.Pix[offset+3] = uint8(a >> 8)
		}
	}
	return destination
}
