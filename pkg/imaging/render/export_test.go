// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package render

import (
	"bytes"
	"encoding/binary"
	"image/color"
	"image/png"
	"math"
	"testing"
)

func TestImageExporterRenderFrameSupportsRGBA(t *testing.T) {
	exporter := NewImageExporter(nil)
	var output bytes.Buffer
	if err := exporter.RenderFrameWithHighBit(
		&output,
		[]byte{10, 20, 30, 40},
		1, 1,
		8, 8, 7,
		4,
		false,
		"RGB",
		0,
		&ExportOptions{Format: FormatPNG},
	); err != nil {
		t.Fatalf("RenderFrameWithHighBit() error = %v", err)
	}

	decoded, err := png.Decode(bytes.NewReader(output.Bytes()))
	if err != nil {
		t.Fatalf("png.Decode() error = %v", err)
	}
	if got, want := color.NRGBAModel.Convert(decoded.At(0, 0)).(color.NRGBA), (color.NRGBA{R: 10, G: 20, B: 30, A: 40}); got != want {
		t.Fatalf("decoded pixel = %#v, want %#v", got, want)
	}
}

func TestImageExporterRenderGrayscaleOneBitHonorsSignedRepresentation(t *testing.T) {
	// Signed one-bit samples are two's complement: 0 and -1. With this window,
	// -1 is the low end and 0 the high end of the display range.
	pipeline := NewGrayscalePipeline(1, 0, -0.5, 1, -1, 0, false)
	img, err := NewImageExporter(pipeline).RenderGrayscaleImageWithBitDepth(
		[]byte{0b10}, 2, 1, 1, 1, 0, true, "MONOCHROME2",
	)
	if err != nil {
		t.Fatalf("RenderGrayscaleImageWithBitDepth() error = %v", err)
	}
	for x, want := range []uint8{255, 0} {
		if got := img.GrayAt(x, 0).Y; got != want {
			t.Fatalf("pixel %d = %d, want %d", x, got, want)
		}
	}
}

func TestImageExporterRenderRGBImageSixteenBit(t *testing.T) {
	// Little-endian 16-bit RGB: 0xFFFF, 0x8000, 0x0000 then 0x1234, 0x00FF, 0x0100.
	data := []byte{
		0xFF, 0xFF, 0x00, 0x80, 0x00, 0x00,
		0x34, 0x12, 0xFF, 0x00, 0x00, 0x01,
	}
	img, err := NewImageExporter(nil).RenderRGBImageWithBytesPerSample(data, 2, 1, "RGB", 0, 2)
	if err != nil {
		t.Fatalf("RenderRGBImageWithBytesPerSample() error = %v", err)
	}
	want := []color.RGBA{
		{R: 0xFF, G: 0x80, B: 0x00, A: 0xFF},
		{R: 0x12, G: 0x00, B: 0x01, A: 0xFF},
	}
	for x, expected := range want {
		if got := color.RGBAModel.Convert(img.At(x, 0)).(color.RGBA); got != expected {
			t.Fatalf("pixel %d = %#v, want %#v", x, got, expected)
		}
	}
}

func TestImageExporterRenderRGBAImageARGB(t *testing.T) {
	tests := []struct {
		name         string
		data         []byte
		planarConfig int
	}{
		{
			name:         "interleaved",
			data:         []byte{40, 10, 20, 30, 255, 100, 110, 120},
			planarConfig: 0,
		},
		{
			name:         "planar",
			data:         []byte{40, 255, 10, 100, 20, 110, 30, 120},
			planarConfig: 1,
		},
	}
	want := []color.NRGBA{
		{R: 10, G: 20, B: 30, A: 40},
		{R: 100, G: 110, B: 120, A: 255},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			img, err := NewImageExporter(nil).RenderRGBAImageWithConfig(tc.data, 2, 1, "ARGB", tc.planarConfig)
			if err != nil {
				t.Fatalf("RenderRGBAImageWithConfig() error = %v", err)
			}
			for x, expected := range want {
				if got := color.NRGBAModel.Convert(img.At(x, 0)).(color.NRGBA); got != expected {
					t.Fatalf("pixel %d = %#v, want %#v", x, got, expected)
				}
			}
		})
	}
}

func TestImageExporterRejectsCMYKAndHSVFourSampleRender(t *testing.T) {
	exporter := NewImageExporter(nil)
	for _, photometric := range []string{"CMYK", "HSV"} {
		t.Run(photometric, func(t *testing.T) {
			if _, err := exporter.RenderRGBAImageWithConfig(
				[]byte{10, 20, 30, 40}, 1, 1, photometric, 0,
			); err == nil {
				t.Fatalf("RenderRGBAImageWithConfig(%s) returned no error", photometric)
			}
		})
	}
}

// TestImageExporterNormalizesPhotometricInterpretation verifies that the
// render path dispatches on parsed photometric values, so NUL-padded CS values
// and the legacy MONOCHROME alias cannot select the wrong conversion or
// polarity.
func TestImageExporterNormalizesPhotometricInterpretation(t *testing.T) {
	exporter := NewImageExporter(NewGrayscalePipeline(1, 0, 128, 256, 0, 255, false))
	for _, tc := range []struct {
		photometric string
		want        [2]uint8
	}{
		{"MONOCHROME2", [2]uint8{0, 255}},
		{"MONOCHROME2\x00", [2]uint8{0, 255}},
		{"MONOCHROME1", [2]uint8{255, 0}},
		{"MONOCHROME1\x00", [2]uint8{255, 0}},
		{"MONOCHROME", [2]uint8{0, 255}},
		{"MONOCHROME\x00", [2]uint8{0, 255}},
	} {
		t.Run("grayscale "+tc.photometric, func(t *testing.T) {
			img, err := exporter.RenderGrayscaleImageWithBitDepth([]byte{0, 255}, 2, 1, 8, 8, 7, false, tc.photometric)
			if err != nil {
				t.Fatalf("RenderGrayscaleImageWithBitDepth(%q) error = %v", tc.photometric, err)
			}
			for x, want := range tc.want {
				if got := img.GrayAt(x, 0).Y; got != want {
					t.Fatalf("pixel %d = %d, want %d", x, got, want)
				}
			}
		})
	}

	for _, photometric := range []string{"RGB", "RGB\x00", "RGB "} {
		img, err := exporter.RenderRGBImageWithBitDepth([]byte{10, 20, 30}, 1, 1, photometric, 0, 8, 8, 7)
		if err != nil {
			t.Fatalf("RenderRGBImageWithBitDepth(%q) error = %v", photometric, err)
		}
		if got := color.RGBAModel.Convert(img.At(0, 0)).(color.RGBA); got != (color.RGBA{R: 10, G: 20, B: 30, A: 255}) {
			t.Fatalf("RenderRGBImageWithBitDepth(%q) pixel = %#v", photometric, got)
		}
	}

	for _, photometric := range []string{"ARGB", "ARGB\x00"} {
		img, err := exporter.RenderRGBAImageWithConfig([]byte{40, 10, 20, 30}, 1, 1, photometric, 0)
		if err != nil {
			t.Fatalf("RenderRGBAImageWithConfig(%q) error = %v", photometric, err)
		}
		if got := img.NRGBAAt(0, 0); got != (color.NRGBA{R: 10, G: 20, B: 30, A: 40}) {
			t.Fatalf("RenderRGBAImageWithConfig(%q) pixel = %#v", photometric, got)
		}
	}
}

func TestGrayscalePipelineCachesPrecalculatedLUT(t *testing.T) {
	pipeline := NewGrayscalePipeline(1, 0, 128, 256, 0, 65535, false)
	exporter := NewImageExporter(pipeline)

	first := exporter.precalculatedLUT(16, false)
	if first == nil {
		t.Fatal("precalculatedLUT(16) = nil, want a table")
	}
	if got := exporter.precalculatedLUT(16, false); got != first {
		t.Fatal("expected the pipeline to reuse the cached table")
	}
	if got := exporter.precalculatedLUT(8, false); got == first {
		t.Fatal("a different stored-value domain must rebuild the table")
	}

	pipeline.SetWindow(64, 512)
	afterWindow := exporter.precalculatedLUT(16, false)
	if afterWindow == first {
		t.Fatal("a window change must drop the cached table")
	}
	want := int(math.Round(pipeline.LUT().Transform(400)))
	if got := int(afterWindow.Transform(400)); got != want {
		t.Fatalf("cached table Transform(400) = %d, want %d", got, want)
	}
}

func TestGrayscaleRenderingUsesCurrentWindowAfterCaching(t *testing.T) {
	const size = 256 // 65536 pixels, enough to build the 16-bit table
	pipeline := NewGrayscalePipeline(1, 0, 128, 256, 0, 65535, false)
	exporter := NewImageExporter(pipeline)
	pixelData := make([]byte, size*size*2)
	binary.LittleEndian.PutUint16(pixelData, 400)

	before, err := exporter.RenderGrayscaleImageWithBitDepth(
		pixelData, size, size, 16, 16, 15, false, "MONOCHROME2",
	)
	if err != nil {
		t.Fatalf("first RenderGrayscaleImageWithBitDepth() error = %v", err)
	}
	pipeline.SetWindow(512, 1024)
	after, err := exporter.RenderGrayscaleImageWithBitDepth(
		pixelData, size, size, 16, 16, 15, false, "MONOCHROME2",
	)
	if err != nil {
		t.Fatalf("second RenderGrayscaleImageWithBitDepth() error = %v", err)
	}
	if before.GrayAt(0, 0).Y == after.GrayAt(0, 0).Y {
		t.Fatalf("window change did not affect the rendered value %d", before.GrayAt(0, 0).Y)
	}
}

// clampRenderByteReference is the previous implementation: clamp, then
// math.Round. NaN is pinned to 0 because that is what the old conversion
// produced on this platform.
func clampRenderByteReference(value float64) uint8 {
	if math.IsNaN(value) || value < 0 {
		return 0
	}
	if value > 255 {
		return 255
	}
	return uint8(math.Round(value))
}

func TestClampRenderByteMatchesRound(t *testing.T) {
	edgeCases := []float64{
		math.NaN(), math.Inf(1), math.Inf(-1),
		-1e9, -0.4, -0.0001, 0, 0.4, 0.5, 0.5001, 1.5, 127.5,
		254.4, 254.5, 254.9, 255, 255.4, 1e9,
	}
	for _, value := range edgeCases {
		if got, want := clampRenderByte(value), clampRenderByteReference(value); got != want {
			t.Fatalf("clampRenderByte(%v) = %d, want %d", value, got, want)
		}
	}
	// Sweep the whole byte range at millipixel resolution, including the
	// fractional values around every rounding boundary.
	for milli := -1000; milli <= 256000; milli++ {
		value := float64(milli) / 1000
		if got, want := clampRenderByte(value), clampRenderByteReference(value); got != want {
			t.Fatalf("clampRenderByte(%v) = %d, want %d", value, got, want)
		}
	}
}

// TestPrecalculatedTransformByteMatchesTransform guards the table fast path
// against the float transform plus clamp it replaced.
func TestPrecalculatedTransformByteMatchesTransform(t *testing.T) {
	unsigned := NewImageExporter(NewGrayscalePipeline(1, 0, 128, 256, 0, 65535, false))
	table := unsigned.precalculatedLUT(16, false)
	if table == nil {
		t.Fatal("precalculatedLUT(16) = nil, want a table")
	}
	source := unsigned.pipeline.LUT()
	for value := int64(0); value <= 65535; value++ {
		want := clampRenderByte(source.Transform(float64(value)))
		if got := table.TransformByte(value); got != want {
			t.Fatalf("TransformByte(%d) = %d, want %d", value, got, want)
		}
	}

	signed := NewImageExporter(NewGrayscalePipeline(1, 0, 0, 4096, -2048, 2047, false))
	signedTable := signed.precalculatedLUT(12, true)
	if signedTable == nil {
		t.Fatal("precalculatedLUT(12) = nil, want a table")
	}
	signedSource := signed.pipeline.LUT()
	for value := int64(-2048); value <= 2047; value++ {
		want := clampRenderByte(signedSource.Transform(float64(value)))
		if got := signedTable.TransformByte(value); got != want {
			t.Fatalf("TransformByte(%d) = %d, want %d", value, got, want)
		}
	}
}

// TestRenderGrayscaleStoredValueLayoutPreservesOutput renders frames whose
// stored values need a shift, a mask and sign extension, and checks every pixel
// against the LUT applied to the independently extracted stored value.
func TestRenderGrayscaleStoredValueLayoutPreservesOutput(t *testing.T) {
	t.Run("unsigned 8-bit precalculated", func(t *testing.T) {
		const size = 16 // 256 pixels: exactly the 8-bit table size
		pipeline := NewGrayscalePipeline(1, 0, 128, 256, 0, 255, false)
		pixelData := make([]byte, size*size)
		for i := range pixelData {
			pixelData[i] = byte(i)
		}
		img, err := NewImageExporter(pipeline).RenderGrayscaleImageWithBitDepth(
			pixelData, size, size, 8, 8, 7, false, "MONOCHROME2",
		)
		if err != nil {
			t.Fatalf("RenderGrayscaleImageWithBitDepth() error = %v", err)
		}
		for i, raw := range pixelData {
			want := clampRenderByte(pipeline.LUT().Transform(float64(raw)))
			if got := img.Pix[i]; got != want {
				t.Fatalf("pixel %d = %d, want %d", i, got, want)
			}
		}
	})

	t.Run("signed high bit shift", func(t *testing.T) {
		const (
			size       = 128 // 16384 pixels: builds the 12-bit table
			bitsStored = 12
			highBit    = 14
		)
		// 12 stored bits ending at bit 14, so the sample is shifted by 3.
		pipeline := NewGrayscalePipeline(1, 0, 0, 4096, -2048, 2047, false)
		pixelData := make([]byte, size*size*2)
		stored := make([]int64, size*size)
		for i := range stored {
			value := int64((i*37)%4096) - 2048 // signed 12-bit domain
			stored[i] = value
			raw := uint16(value&0xFFF) << 3
			binary.LittleEndian.PutUint16(pixelData[i*2:], raw)
		}
		img, err := NewImageExporter(pipeline).RenderGrayscaleImageWithBitDepth(
			pixelData, size, size, 16, bitsStored, highBit, true, "MONOCHROME2",
		)
		if err != nil {
			t.Fatalf("RenderGrayscaleImageWithBitDepth() error = %v", err)
		}
		source := pipeline.LUT()
		for i, value := range stored {
			want := clampRenderByte(source.Transform(float64(value)))
			if got := img.Pix[i]; got != want {
				t.Fatalf("pixel %d (stored %d) = %d, want %d", i, value, got, want)
			}
		}
	})

	t.Run("monochrome1 inversion", func(t *testing.T) {
		const size = 16
		pipeline := NewGrayscalePipeline(1, 0, 128, 256, 0, 255, false)
		pixelData := make([]byte, size*size)
		for i := range pixelData {
			pixelData[i] = byte(i)
		}
		img, err := NewImageExporter(pipeline).RenderGrayscaleImageWithBitDepth(
			pixelData, size, size, 8, 8, 7, false, "MONOCHROME1",
		)
		if err != nil {
			t.Fatalf("RenderGrayscaleImageWithBitDepth() error = %v", err)
		}
		for i, raw := range pixelData {
			want := 255 - clampRenderByte(pipeline.LUT().Transform(float64(raw)))
			if got := img.Pix[i]; got != want {
				t.Fatalf("pixel %d = %d, want %d", i, got, want)
			}
		}
	})
}
