# Imaging Package

This package provides DICOM image processing functionality for the go-dicom library.

## Overview

The imaging package handles Dataset-driven rendering, pixel data, codecs,
patient-space frame geometry, spatial transforms, and interpolation for DICOM
files.

## Components

### Core Types

- **ColorSpace** (`pixel/colorspace.go`): Defines color spaces and their components
  - Grayscale, RGB, BGR, RGBA, YCbCr, etc.
  - Component-based representation with subsampling information

- **PhotometricInterpretation** (`pixel/photometric.go`): Represents DICOM photometric interpretation
  - MONOCHROME1, MONOCHROME2 (grayscale)
  - PALETTE COLOR (indexed color)
  - RGB (true color)
  - HSV (Samples per Pixel 3), CMYK (Samples per Pixel 4)
  - YBR_FULL, YBR_FULL_422, YBR_PARTIAL_422, YBR_PARTIAL_420 (YCbCr variants)
  - YBR_ICT, YBR_RCT (JPEG 2000 color transforms)

  `ParsePhotometricInterpretation` trims surrounding whitespace and NUL padding
  and maps the legacy `MONOCHROME` value to MONOCHROME2.

- **Representation / PlanarConfiguration** (`pixel/config.go`): Pixel representation and planar configuration
  - PixelRepresentation: Unsigned vs Signed integers
  - PlanarConfiguration: Interleaved vs Planar color data

### Geometry and Spatial Tools

- **geometry**: Classic and enhanced multi-frame geometry, orientation,
  patient/image coordinate conversion, bounds, and localizers
- **math3d**: Point, vector, plane, segment, bounding-box, rectangle, and 4x4
  matrix primitives
- **transform**: Composable affine transforms and scale/rotate/flip/pan viewer
  state with best-fit placement
- **interpolation**: The nearest-neighbor / bilinear `Mode` shared by
  rendering transforms and image sampling
- **Histogram**: Integer-bin counting and explicit or percentage windows

## Geometry and Spatial Usage

### Extract Frame Geometry

Use `geometry.NewFrameGeometry` with a parsed `*dataset.Dataset`. The frame
index is zero-based for both classic and enhanced multi-frame datasets:

```go
frameGeometry, err := geometry.NewFrameGeometry(ds, frameIndex)
if err != nil {
    return err
}

switch frameGeometry.Type {
case geometry.GeometryVolume:
    // Complete patient position, orientation, and spacing are available.
case geometry.GeometryPlane:
    // Pixel spacing is available, but patient position/orientation are not.
case geometry.GeometryNone:
    // Dimensions are available, but spatial transforms cannot be performed.
}
```

For enhanced multi-frame datasets, shared functional-group values are loaded
first and matching per-frame values override them. Top-level spacing follows
patient-mm precedence: Pixel Spacing, Nominal Scanned Pixel Spacing, Imager
Pixel Spacing, then functional-group spacing. Pixel Spacing is already
magnification-corrected, whereas Imager Pixel Spacing is measured at the
detector (PS3.3 C.7.6.2.1.1).

The complete Dataset construction and coordinate round-trip are compiled as
part of [`ExampleNewFrameGeometry`](geometry/example_test.go).

### Coordinate Convention

Image coordinates are zero-based pixel centers. `(0,0)` is the center of the
first pixel and `(columns-1, rows-1)` is the center of the last pixel. `X`
advances across columns and uses `PixelSpacingColumns`; `Y` advances across
rows and uses `PixelSpacingRows`. DICOM Pixel Spacing values are supplied in
`[row, column]` order.

```go
patientPoint, err := frameGeometry.ImageToPatient(math3d.Point2{X: 12, Y: 8})
if err != nil {
    return err
}
imagePoint, err := frameGeometry.PatientToImage(patientPoint)
if err != nil {
    return err
}
```

`TopLeft`, `TopRight`, `BottomLeft`, `BottomRight`, and `BoundingBox()` describe
pixel centers, not the outer physical edges of the pixels. Require
`GeometryVolume` when the result must represent a real DICOM patient-space
location.

### Localizers

Localizers require source and destination frames from the same Frame of
Reference and with different orientations. Check compatibility before drawing:

```go
if geometry.CanDrawLocalizer(source, destination) {
    start, end, ok := geometry.IntersectionLocalizer(source, destination)
    if ok {
        drawLine(start, end)
    }
}
```

`IntersectionLocalizer` returns the clipped intersection line in destination
image coordinates. `ProjectionLocalizer` projects all four source corners into
destination image coordinates. See the executable
[`ExampleIntersectionLocalizer`](geometry/example_test.go).

### Affine and Viewer Transforms

`Affine2D.Then` composes in execution order: `a.Then(b)` applies `a` first and
`b` second.

```go
matrix := transform.Identity().
    Then(transform.Scale(2, 2)).
    Then(transform.Rotate(90)).
    Then(transform.Translate(100, 50))
screenPoint := matrix.Apply(imagePoint)
```

Use `SpatialTransform` for viewer state and `BestFit` to center an image while
preserving its aspect ratio. Invalid or empty rectangles and non-positive
scales return errors. The executable examples cover
[`Affine2D.Then`](transform/example_test.go),
[`SpatialTransform.Affine`](transform/example_test.go), and
[`BestFit`](transform/example_test.go).

### Interpolation

`interpolation.Mode` selects the sampling algorithm used by rendering
transforms: `interpolation.ModeNearestNeighbor` (default) or
`interpolation.ModeBilinear`. It is passed through
`FrameRenderOptions.Interpolation` and by `render.ApplyAffine`; the samplers
themselves live in [`render`](render/affine_graphics.go) and in the volume
reconstruction package.

### Histogram Windows

`Histogram` counts integer values in an inclusive range. Values outside that
range are ignored. A percentage window removes less-populated edge bins while
retaining the requested share of the total count; an explicit window selects
an inclusive absolute bin range:

```go
import "github.com/cocosip/go-dicom/pkg/imaging/histogram"

hist, err := histogram.NewHistogram(minimum, maximum)
if err != nil {
    return err
}
for _, value := range samples {
    hist.Add(value)
}
if err := hist.ApplyPercentWindow(95); err != nil {
    return err
}
start, end := hist.WindowStart(), hist.WindowEnd()
```

The histogram has no dependency on the imaging pipeline, so it lives in its own
package and can be used without pulling in `pkg/imaging`.

See executable [`ExampleHistogram_ApplyPercentWindow`](histogram/example_test.go).

### Errors and Reconstruction Boundary

`NewFrameGeometry` returns errors for invalid frame indices, dimensions,
malformed values, incomplete position/orientation pairs, and invalid direction
cosines. Missing spacing is not an error; it produces `GeometryNone`, and
coordinate conversion then returns an error. Constructors and resizing methods
also reject non-finite or invalid dimensions instead of silently repairing
them.

These APIs provide the spatial and sampling foundation for IMG-003. Volume
assembly, slice sorting, trilinear MPR sampling, and derived DICOM generation
remain in the `reconstruction` package and are not implemented by IMG-002.

### Codec Framework

The codec SPI moved to the core layer: `pkg/dicom/codec/` provides the frame-level
codec SPI and native transfer-syntax codecs. It lives under `pkg/dicom` because
the core data model describes a frame without importing imaging. Compressed codecs
are supplied by `go-dicom-codecs`.

- **FrameSource / FrameSink**: Directional frame ports with context cancellation and explicit ownership
- **FrameInfo**: Codec metadata expressed with values from `dicom/pixel`
- **Parameters**: Strongly typed codec-owned parameters with clone and validation contracts

### Pixel Data

**Implementation**: `pkg/imaging/pixeldata/`

The `pixeldata.Data` type provides the high-level DICOM pixel-data API:

- **pixeldata.Info**: Metadata container for pixel data attributes
  - Image dimensions (width, height)
  - Bit depth (bits allocated/stored, high bit)
  - Multi-frame support
  - Photometric interpretation
  - Validation and size calculation helpers

  When Photometric Interpretation (0028,0004) is absent, `pixeldata` infers RGB
  for multi-sample data, PALETTE COLOR when all three Palette Color LUT
  descriptors are present, and MONOCHROME2 otherwise.

- **pixeldata.Data**: Pixel data storage and operations
  - Frame-based storage
  - Context-aware frame reads and appends with copied slice ownership
  - Codec integration through `Encode` and `Decode`
  - Dataset extraction and Pixel Data element write-back

**Usage Example**:
```go
import (
	"context"
	"github.com/cocosip/go-dicom/pkg/dicom/pixel"
	"github.com/cocosip/go-dicom/pkg/imaging/pixeldata"
)

// Create pixel data info
info := &pixeldata.Info{
    Width:                     512,
    Height:                    512,
    NumberOfFrames:            1,
    BitsAllocated:             16,
    BitsStored:                12,
    HighBit:                   11,
    SamplesPerPixel:           1,
    PixelRepresentation:       pixel.UnsignedPixels,
    PlanarConfiguration:       pixel.InterleavedPlanar,
    PhotometricInterpretation: pixel.Monochrome2,
}

// Create pixel data
pixels, err := pixeldata.New(info)
if err != nil {
    return err
}

// Add frames
frameBytes := make([]byte, info.UncompressedFrameSize())
// ... fill frameBytes ...
err = pixels.AddFrame(context.Background(), frameBytes)

```

### Read and write Pixel Data from a Dataset

For an existing file, `pixeldata.FromDataset` reads image metadata and native
or encapsulated Pixel Data into `pixeldata.Data`. Use `Frame` for an owned copy
of one frame; do not type-assert the Dataset element to an ad-hoc `GetData` or
fragment interface:

```go
result, err := parser.ParseFile("image.dcm")
if err != nil {
    return err
}
pixels, err := pixeldata.FromDataset(result.Dataset)
if err != nil {
    return err
}
frame, err := pixels.Frame(context.Background(), 0)
if err != nil {
    return err
}
_ = frame
```

To create Pixel Data for a Dataset, use `pixeldata.NewForDataset`; it derives
the OB/OW or encapsulated representation from the Dataset transfer syntax.
After adding frames, call `WriteToDataset` to update Pixel Data and
`NumberOfFrames` together:

```go
pixels, err := pixeldata.NewForDataset(ds)
if err != nil {
    return err
}
if err := pixels.AddFrame(ctx, frameBytes); err != nil {
    return err
}
if err := pixels.WriteToDataset(ds); err != nil {
    return err
}
```

For a contiguous native value without frame handling, `ds.GetBytes(tag.PixelData)`
returns the encoded value bytes. The returned slice follows buffer ownership
semantics and must not be modified.

### Implemented Codecs

#### Compressed Codecs

**Implementation**: `go-dicom-codecs`

Compressed DICOM image codecs are implemented by `go-dicom-codecs`.

**Features**:
- ✅ Encode pixel data to compressed format
- ✅ Decode compressed pixel data
- ✅ Support for 8-bit and 16-bit images
- ✅ Support for grayscale and RGB images
- ✅ Support for interleaved and planar configurations
- ✅ Multi-frame support

#### Native/Uncompressed

**Implementation**: `codec/native.go`

The Native codec handles uncompressed pixel data with various byte orders:

**Features**:
- ✅ Little Endian / Big Endian support
- ✅ Byte swapping for multi-byte samples (16-bit and 32-bit)
- ✅ Direct copy for single-byte samples
- ✅ Read/Write helpers for uint16/uint32 with endianness

**Usage Example**:
```go
import "github.com/cocosip/go-dicom/pkg/dicom/codec"

// Little Endian codec
leCodec := codec.NewExplicitVRLittleEndianCodec()

// Big Endian codec
beCodec := codec.NewExplicitVRBigEndianCodec()

// Byte swapping during encode/decode
params := codec.NativeParameters{ByteSwap: codec.ByteSwapEnabled}
err := leCodec.Encode(context.Background(), src, dst, params)
```

General-purpose byte-order conversion is owned by `pkg/io/endian`, not by a
codec:

```go
swapped, err := endian.ConvertEndianness(pixelBytes, bytesPerSample)
```

### Compressed Codec Registration

Compressed codecs live in the companion `go-dicom-codecs` module so core users
only link the codecs their application needs. Register a codec with a blank
import before decoding or transcoding its transfer syntax:

```go
import _ "github.com/cocosip/go-dicom-codecs/jpeg/baseline"
```

If no matching codec was registered, decode/transcode returns the registry
lookup error; registering a codec does not imply that a peer accepted its
transfer syntax during association negotiation.

`codec.GlobalRegistry()` is the single process-wide plugin registry. It is
thread-safe and remains mutable so a blank import or an application can add a
new codec at runtime. Use `Register` for a new transfer syntax, `Replace` for an
intentional replacement, and `Lookup`/`Unregister`/`List` for discovery and
lifecycle management. `codec.NewRegistry()` creates an isolated registry with
the same built-in native codecs.

Dataset transcoding is owned by `pkg/imaging/transcode`. Create a
`transcode.Manager` from a registry and pass it explicitly to internal
consumers. `network/client` and `network/server` are composition roots and use
the global registry by default; they accept `WithTranscodeManager` for an
isolated configuration. Encapsulated reconstruction accepts
`reconstruction.WithTranscodeManager`. `NewDirectoryIconGenerator` accepts a
registry directly. `NewDicomImageFromDataset` defaults to the global registry
and accepts `WithImageCodecRegistry` when isolation is required.

## Architecture Notes

### Package Design

The layers below `pkg/imaging` are ordered so no dependency ever points upward:

1. **Pixel values** (`pkg/dicom/pixel/`): Bit depth, representation, planar
   configuration, and photometric values. Core layer: the data model needs them.
2. **Codec SPI** (`pkg/dicom/codec/`): Frame contracts, parameters, native codecs,
   and codec registration. Core layer, for the same reason.
3. **Pixel data** (`pkg/imaging/pixeldata/`): Dataset extraction, frame storage,
   conversions, and codec invocation.
4. **Dataset transcoding** (`pkg/imaging/transcode/`): Whole-dataset conversion,
   which needs pixel data and therefore sits above it.
5. **Imaging root** (`pkg/imaging/`): High-level `DicomImage` orchestration.

`pkg/dicom` must never import `pkg/imaging`, and an `pkg/imaging` subpackage must
never import the `pkg/imaging` root.

### PixelData Structure

`pixeldata.Data` implements both codec frame ports. A codec receives only the direction it needs: `FrameSource` for input and `FrameSink` for output.

In a full implementation, you would:
1. Extract pixel information from a `dataset.Dataset` with `pixeldata.FromDataset`
2. Perform codec operations
3. Convert the result back with `Data.ToElement`

## Testing

All components include comprehensive unit tests:

```bash
# Test all imaging components
go test ./pkg/imaging/...

# Test specific codec
go test ./pkg/dicom/codec -v

# Test with coverage
go test ./pkg/imaging/... -cover
```

Current test coverage:
- ✅ ColorSpace: 100%
- ✅ PhotometricInterpretation: 100%
- ✅ Representation / PlanarConfiguration: 100%
- Pixel data metadata, frames, conversion, and codec contracts
- ✅ Native Codec: 100%

## Future Work

### Short Term
1. Add further rendering performance benchmarks

### Medium Term
1. GPU-accelerated processing

### Long Term
1. Additional lossy compression codecs

## References

- DICOM Standard Part 5: Data Structures and Encoding
- DICOM Standard Part 3: Information Object Definitions
  - Annex C: Image Pixel Module
- fo-dicom C# library: Reference implementation

## License

Copyright (c) 2025 go-dicom contributors.
Licensed under the MIT License.
