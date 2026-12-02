// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package imaging

import (
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"image/draw"
	"strconv"
	"strings"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/imaging/colorconv"
	"github.com/cocosip/go-dicom/pkg/imaging/pixeldata"
	"github.com/cocosip/go-dicom/pkg/imaging/render"
)

func imageOverlays(ds *dataset.Dataset, pixelData *pixeldata.Data) []*render.DicomOverlayData {
	var overlays []*render.DicomOverlayData
	for _, group := range render.OverlayGroupNumbers() {
		rows, err := ds.GetUInt16(tag.New(group, 0x0010), 0)
		if err != nil {
			continue
		}
		columns, err := ds.GetUInt16(tag.New(group, 0x0011), 0)
		if err != nil {
			continue
		}
		overlay := render.NewDicomOverlayData(group)
		overlay.Rows = int(rows)
		overlay.Columns = int(columns)
		overlay.OriginRow = 1
		overlay.OriginColumn = 1
		overlay.ImageFrameOrigin = 1
		if origin, ok := ds.Get(tag.New(group, 0x0050)); ok {
			if values, ok := origin.(*element.SignedShort); ok {
				if row, err := values.GetValue(0); err == nil {
					overlay.OriginRow = int(row)
				}
				if column, err := values.GetValue(1); err == nil {
					overlay.OriginColumn = int(column)
				}
			}
		}
		if frames, ok := ds.GetString(tag.New(group, 0x0015)); ok {
			if count, err := strconv.Atoi(strings.TrimSpace(frames)); err == nil && count > 0 {
				overlay.NumberOfFrames = count
			}
			overlay.MultiFrameOverlay = true
		}
		if origin, err := ds.GetUInt16(tag.New(group, 0x0051), 0); err == nil && origin > 0 {
			overlay.ImageFrameOrigin = int(origin)
			overlay.MultiFrameOverlay = true
		}

		if dataElement, ok := ds.Get(tag.New(group, 0x3000)); ok {
			switch value := dataElement.(type) {
			case *element.OtherByte:
				overlay.Data = append([]byte(nil), value.GetData()...)
			case *element.OtherWord:
				data := append([]byte(nil), value.GetData()...)
				// Overlay Data is OW. The renderer unpacks it LSB-first as bytes,
				// so a big-endian dataset's words must be swapped first.
				if order, ok := element.NumericByteOrder(value); ok && order == binary.BigEndian {
					for i := 0; i+1 < len(data); i += 2 {
						data[i], data[i+1] = data[i+1], data[i]
					}
				}
				overlay.Data = data
			}
		} else if overlayBits, err := ds.GetUInt16(tag.New(group, 0x0100), 0); err == nil && pixelData != nil &&
			(overlayBits == 1 || overlayBits == pixelData.Info.BitsAllocated) {
			// Embedded overlay: a 1-bit overlay taken from the stored pixel values.
			// Overlay Bits Allocated is 1 per PS3.6, but some encoders set it to the
			// pixel bit depth and pack the overlay into the unused high bits, so
			// accept both and bound the bit position by the pixel word width.
			if bitPosition, err := ds.GetUInt16(tag.New(group, 0x0102), 0); err == nil && bitPosition < pixelData.Info.BitsAllocated {
				overlay.BitPosition = int(bitPosition)
				overlay.Data = extractEmbeddedOverlay(pixelData, overlay)
			}
		}
		if len(overlay.Data)*8 >= overlay.Rows*overlay.Columns*overlay.NumberOfFrames {
			overlays = append(overlays, overlay)
		}
	}
	return overlays
}

func extractEmbeddedOverlay(pixelData *pixeldata.Data, overlay *render.DicomOverlayData) []byte {
	bytesPerSample := pixelData.Info.BytesAllocated()
	if bytesPerSample != 1 && bytesPerSample != 2 && bytesPerSample != 4 {
		return nil
	}
	unpacked := make([]byte, overlay.UnpackedDataSize())
	framePixels := overlay.Rows * overlay.Columns
	for overlayFrame := 0; overlayFrame < overlay.NumberOfFrames; overlayFrame++ {
		imageFrame := overlay.ImageFrameOrigin - 1 + overlayFrame
		frame, err := pixelData.Frame(context.Background(), imageFrame)
		if err != nil {
			return nil
		}
		for pixel := 0; pixel < framePixels; pixel++ {
			offset := pixel * bytesPerSample
			if offset+bytesPerSample > len(frame) {
				break
			}
			var raw uint32
			switch bytesPerSample {
			case 1:
				raw = uint32(frame[offset])
			case 2:
				raw = uint32(binary.LittleEndian.Uint16(frame[offset:]))
			case 4:
				raw = binary.LittleEndian.Uint32(frame[offset:])
			}
			if raw&(uint32(1)<<uint(overlay.BitPosition)) != 0 {
				unpacked[overlayFrame*framePixels+pixel] = 255
			}
		}
	}
	packed := render.NewDicomOverlayData(overlay.Group)
	packed.Rows = overlay.Rows
	packed.Columns = overlay.Columns
	packed.NumberOfFrames = overlay.NumberOfFrames
	if err := packed.PackData(unpacked); err != nil {
		return nil
	}
	return packed.Data
}

func (img *DicomImage) applyOverlays(source image.Image, frame int) image.Image {
	img.mu.RLock()
	show := img.showOverlays
	overlays := append([]*render.DicomOverlayData(nil), img.overlays...)
	overlayColor := img.overlayColor
	img.mu.RUnlock()
	if !show || len(overlays) == 0 || overlayColor.A == 0 {
		return source
	}

	// Resolve the frames that actually draw before allocating the RGBA copy: an
	// out-of-range frame or an all-zero overlay must leave the image (and its
	// concrete type) untouched.
	type visibleOverlay struct {
		overlay *render.DicomOverlayData
		data    []byte
	}
	visible := make([]visibleOverlay, 0, len(overlays))
	for _, overlay := range overlays {
		overlayFrame := frame + 1 - overlay.ImageFrameOrigin
		if !overlay.MultiFrameOverlay {
			// A single-frame overlay without Number of Frames in Overlay or
			// Image Frame Origin applies to every frame (PS3.3 C.9.2.1.4).
			overlayFrame = 0
		}
		if overlayFrame < 0 || overlayFrame >= overlay.NumberOfFrames {
			continue
		}
		data, err := overlay.GetFrame(overlayFrame)
		if err != nil || !overlayHasMarkedPixel(data) {
			continue
		}
		visible = append(visible, visibleOverlay{overlay: overlay, data: data})
	}
	if len(visible) == 0 {
		return source
	}

	destination := image.NewRGBA(source.Bounds())
	draw.Draw(destination, destination.Bounds(), source, source.Bounds().Min, draw.Src)
	for _, item := range visible {
		overlay, data := item.overlay, item.data
		for row := 0; row < overlay.Rows; row++ {
			for column := 0; column < overlay.Columns; column++ {
				if data[row*overlay.Columns+column] == 0 {
					continue
				}
				x := overlay.OriginColumn - 1 + column
				y := overlay.OriginRow - 1 + row
				if image.Pt(x, y).In(destination.Bounds()) {
					base := color.NRGBAModel.Convert(destination.At(x, y)).(color.NRGBA)
					destination.Set(x, y, color.NRGBA{
						R: render.CompositeOverlayChannel(base.R, overlayColor.R, overlayColor.A),
						G: render.CompositeOverlayChannel(base.G, overlayColor.G, overlayColor.A),
						B: render.CompositeOverlayChannel(base.B, overlayColor.B, overlayColor.A),
						A: render.CompositeOverlayChannel(base.A, 255, overlayColor.A),
					})
				}
			}
		}
	}
	return destination
}

// overlayHasMarkedPixel reports whether an unpacked overlay frame has at least
// one set bit, so a blank overlay does not force an RGBA copy.
func overlayHasMarkedPixel(data []byte) bool {
	for _, value := range data {
		if value != 0 {
			return true
		}
	}
	return false
}

// ShowOverlays reports whether Dataset overlays are rendered.
func (img *DicomImage) ShowOverlays() bool {
	img.mu.RLock()
	defer img.mu.RUnlock()
	return img.showOverlays
}

// SetShowOverlays enables or disables Dataset overlay rendering.
func (img *DicomImage) SetShowOverlays(show bool) {
	img.mu.Lock()
	defer img.mu.Unlock()
	img.showOverlays = show
}

// OverlayColor returns the color used to render Dataset overlays.
func (img *DicomImage) OverlayColor() colorconv.Color32 {
	img.mu.RLock()
	defer img.mu.RUnlock()
	return img.overlayColor
}

// SetOverlayColor changes the color used to render Dataset overlays.
func (img *DicomImage) SetOverlayColor(value colorconv.Color32) {
	img.mu.Lock()
	defer img.mu.Unlock()
	img.overlayColor = value
}
