# Codec and Dataset Transcoding

The `dicom/codec` package owns only the frame-level codec SPI, native
transfer-syntax codecs, and codec registration. This `imaging/transcode` package
owns Dataset-level transcoding, File Meta Information updates, Pixel Data VR
selection, and lossy metadata history. Compressed codec implementations live in
`go-dicom-codecs`; the dependency direction is always
`go-dicom-codecs -> go-dicom`.

`dicom/codec` sits in the core layer so the core data model can describe a frame
without importing imaging, and `imaging/transcode` builds on top of it.

## Frame Contract

Codecs read frames through `FrameSource` and write through `FrameSink`:

```go
type FrameSource interface {
    FrameCount() int
    Frame(context.Context, int) ([]byte, error)
    FrameInfo() FrameInfo
    Encapsulated() bool
}

type FrameSink interface {
    AddFrame(context.Context, []byte) error
    SetFrameInfo(FrameInfo) error
}
```

`Frame` returns a caller-owned copy. `AddFrame` copies its input before the
call returns. Both methods honor cancellation while copying. `FrameInfo` is
passed by value and uses the shared value objects from `dicom/pixel`.

An output codec must return an error from `SetFrameInfo` instead of ignoring a
metadata update failure.

## Codec SPI

```go
type Codec interface {
    Name() string
    TransferSyntax() *transfer.Syntax
    DefaultParameters() Parameters
    Encode(context.Context, FrameSource, FrameSink, Parameters) error
    Decode(context.Context, FrameSource, FrameSink, Parameters) error
}
```

There is one context-aware encode/decode entry. Implementations must preserve
`context.Canceled` and `context.DeadlineExceeded` in the returned error chain.

## Parameters

Each codec owns a strongly typed parameter struct:

```go
type Parameters interface {
    Clone() Parameters
    Validate() error
}
```

`PrepareParameters` chooses user-supplied or default parameters, deep-clones
them for one call, and validates the clone. A validation failure wraps
`ErrInvalidParameters`. Codecs without settings use `NoParameters`.

Native byte swapping uses a three-state value so the Big Endian decode default
can be explicitly overridden:

```go
params := codec.NativeParameters{
    ByteSwap: codec.ByteSwapDisabled,
}
```

- `ByteSwapDefault` follows the native codec's transfer-syntax behavior.
- `ByteSwapDisabled` preserves source byte order.
- `ByteSwapEnabled` reverses the bytes of each native sample: one 16-bit OW
  word for 16-bit data, or the full four bytes of a 32-bit sample.

## Pixel Data

`pixeldata.Data` is the public Pixel Data owner and implements both frame ports.
It retains Dataset extraction, Pixel Data element write-back, frame/BOT access,
sample reads, photometric conversion, windowing, padding, and codec operations.

```go
pixels, err := pixeldata.FromDataset(ds)
if err != nil {
    return err
}

decoded, err := pixels.Decode(ctx, registeredCodec, nil)
if err != nil {
    return err
}

pixelElement, err := decoded.ToElement()
```

A nil parameter value requests the codec defaults. `Data.Encode` and
`Data.Decode` pass only an owned, validated parameter clone to the codec.

## Dataset Transcoding

Bind a `Manager` to one explicit registry, then create a transcoder for the
source and destination transfer syntaxes:

```go
registry := codec.NewRegistry()
// Register application-owned compressed codecs on registry when needed.

manager, err := transcode.NewManager(registry)
if err != nil {
    return err
}

transcoder, err := manager.NewTranscoder(
    sourceSyntax,
    destinationSyntax,
    transcode.WithInputParameters(inputParameters),
    transcode.WithOutputParameters(outputParameters),
)
if err != nil {
    return err
}

result, err := transcoder.Transcode(ctx, ds)
```

The transcoder also offers:

- `TranscodeWithMetadata` for Dataset plus File Meta Information.
- `DecodeFrame` for one encapsulated frame.

`Manager.NewTranscoder` additionally accepts these options:

- `WithPixelDataReadMode` for standard validation or compatibility recovery.
- `WithPixelDataWriteMode` for standard or compatibility output VR selection.
- `WithStrictDICOMVR` as the compatibility entry point for the write mode.

All three operations accept `context.Context` as their first argument. There
are no non-context wrappers and no constructor that bypasses `Manager`.

Native-to-native conversion does not require a registered codec. Encapsulated
input or output requires the matching compressed codec.

Lossy output records the destination compression method in Lossy Image
Compression Method (0028,2114) and the input/output size ratio in Lossy Image
Compression Ratio (0028,2112). When the last recorded method is already the
destination method, that stage's ratio is updated instead of appending a
duplicate entry.

## Streaming a Whole File

`Transcode` returns a Dataset, so it holds every decoded and encoded frame in
memory: peak use is roughly twice the uncompressed series. For multi-gigabyte
series use `TranscodeFile`, which reads, decodes, encodes, and stages one frame
at a time:

```go
err := transcoder.TranscodeFile(ctx, sourcePath, destinationPath)
```

The source is parsed with its Pixel Data left in the file, each frame is read by
file range, and encoded frames are staged in a temporary file that the writer
streams into the output. Peak memory is one frame plus the codec scratch space,
independent of the file size and the frame count. The Basic Offset Table is
written while every frame offset fits in 32 bits; once one does not, the Extended
Offset Table and its lengths are written instead, since 32-bit Basic Offset Table
entries cannot address that frame (PS3.3 C.7.6.3.1.8). The source File Meta
Information is carried into the output when it is a conformant Part 10 meta
group; otherwise the writer generates a minimal one.

A deflated source is inflated into a scratch file first, because a deflate stream
cannot be addressed by offset and the parser would otherwise hold the whole
dataset in memory. `WithScratchDir` selects the directory for that file and for
the staged frames (default `os.TempDir()`); point it at a disk with room for the
staged output.

Frame-at-a-time access to an already parsed Dataset uses the same range reads:

- `pixeldata.FrameFromDataset` materializes one frame of a native series and one
  frame's fragments of an encapsulated one.
- `Transcoder.DecodeFrame` decodes one frame without building a second PixelData
  for the whole series.

A native Pixel Data element is a 32-bit element (PS3.5 6.2.2), so a single
uncompressed element cannot exceed 4 GiB-2; transcode such a series to an
encapsulated syntax, where every frame is its own fragment item. Float and
Double Float Pixel Data have no frame codec: they stream between native transfer
syntaxes, with every OF/OD sample converted as a unit, and are rejected for
encapsulated destinations.

## Bit Depth Validation

After a codec encodes a frame, the transcoder checks the output `FrameInfo`
against the destination transfer syntax. The limits follow PS3.5 Table 8.2.1-1
for the lossy syntaxes and Table 8.2.1-2 for the lossless ones:

| Destination syntax | Bits Stored |
| --- | --- |
| JPEG Baseline (`1.2.840.10008.1.2.4.50`, `.100`, `.101`, `.102`) | 8, with Bits Allocated 8 |
| JPEG Extended (`1.2.840.10008.1.2.4.51`) | 12 |
| JPEG Lossless (`1.2.840.10008.1.2.4.57`) and JPEG Lossless SV1 (`.70`) | 1-16 |
| JPEG-LS (`1.2.840.10008.1.2.4.80`, `.81`) and JPEG 2000 (`.90`, `.91`) | 16 |

Lossless JPEG is not limited to 12 bits: a 16-bit Dataset transcodes to
`1.2.840.10008.1.2.4.57` or `.70` when the registered codec preserves the
stored bit depth. Destination syntaxes not listed above (RLE, HTJ2K) are not
restricted by this check.

## Registration

Applications that use compressed transfer syntaxes must register their codec
implementations before creating a Manager. Registration only supplies the
implementation; association negotiation still determines whether a peer
accepted the transfer syntax.

Use an isolated `Registry` when lifecycle isolation matters. The process-wide
registry is reserved for runtime codec plugins and remains mutable and
thread-safe.

```go
isolated := codec.NewRegistry()
if err := isolated.Register(compressedCodec); err != nil {
    return err
}

pluginRegistry := codec.GlobalRegistry()
previous, err := pluginRegistry.Replace(updatedCodec)
_ = previous
```

`Register` rejects duplicate transfer syntax UIDs; replacement must be
explicit through `Replace`. `Unregister`, `Lookup`, and `List` provide removal,
query, and a UID-sorted independent snapshot. Both `NewRegistry` and
`GlobalRegistry` initially contain the native codecs. Only composition roots
should select the global registry and pass the resulting Registry or Manager
to internal services.

General byte-order conversion is owned by `io/endian`:

```go
swapped, err := endian.ConvertEndianness(pixelBytes, bytesPerSample)
```

Native DICOM Pixel Data with VR OW is a stream of 16-bit words (PS3.5 6.2), so
the in-memory transcoder, streaming file transcoder, `pixeldata` conversion,
DICOM JSON/XML InlineBinary, and direct `writer` all exchange each 2-byte OW
word when the transfer syntax changes byte order. This also applies to 24- and
32-bit allocated samples, where one sample occupies multiple OW words. Float
Pixel Data keeps its OF/OD VR and converts whole numeric samples. The
frame-level `NativeCodec` still converts whole logical samples for codec frame
ports; OW converted back into a dataset follows the same word ordering. The
legacy whole-sample OW swap is removed and is not selectable by configuration.

### 24/32-bit Big Endian OW Ordering

PS3.5 Section 8.2 and Annex D describe native Pixel Data with VR OW as 16-bit
words subject to the transfer-syntax byte order. fo-dicom 6.0.0-alpha1 uses
the same `VR.UnitSize` word conversion. go-dicom follows that rule consistently
across memory and file transcoding.

Reference byte vectors for two 24-bit samples (`0x010203`, `0x040506`) and one
32-bit sample (`0x01020304`):

| Samples | LE | BE (16-bit OW word order) |
| --- | --- | --- |
| 2 x 24 bits | `03 02 01 06 05 04` | `02 03 06 01 04 05` |
| 1 x 32 bits | `04 03 02 01` | `03 04 01 02` |

An odd logical OW stream (for example a single 24-bit sample or an odd subword
frame stream) is padded once with zero to even length; when converting to Big
Endian the pad takes part in the final word exchange. A partial 16-bit word is
rejected rather than silently truncated.

The bidirectional vectors are pinned by tests for in-memory `Transcode`, file
`TranscodeFile`, single-frame decoding, `pixeldata` read/write, and
`writer.Write`, including odd-length 24-bit padding. The legacy whole-sample
swap is intentionally removed; no configuration re-enables it because it does
not interoperate with OW decoders that follow the standard 16-bit word order.

## Pixel Data VR

Library policy follows PS3.5 Section 8.2 and Annexes A.1, A.2, and A.4.

- `parser.Parse` preserves the declared VR of explicit VR Pixel Data OB and OW.
  Implicit VR has no on-wire VR and resolves Pixel Data to OW (PS3.5 A.1).
- Native Pixel Data with Bits Allocated 8 or below may use OB or OW under
  explicit VR. Both are legal and both are preserved. Under implicit VR the
  on-wire element has no VR and is treated as OW.
- Native Pixel Data above 8 Bits Allocated requires OW under explicit VR
  (PS3.5 8.2). Compatibility reads interpret native OB above 8 as mislabeled OW
  bytes ordered by the input transfer syntax. Neither that mislabeling nor
  incorrect byte order in such an OB element can be detected from the bytes
  alone, so the VR policy must be explicit.
- Standard read mode rejects implicit native OB, explicit native OB above 8 Bits
  Allocated, and encapsulated OW. Select it with
  `pixeldata.FromDatasetWithOptions(ds, pixeldata.WithPixelDataVRMode(pixeldata.PixelDataStandard))`
  or `transcode.WithPixelDataReadMode(pixeldata.PixelDataStandard)`. Compatibility
  mode (`pixeldata.PixelDataCompatible`, the default for `pixeldata.FromDataset`,
  `pixeldata.FrameFromDataset`, and `Manager.NewTranscoder` reads) accepts these
  recoverable cases and emits a structured warning.
- Encapsulated Pixel Data requires VR OB (PS3.5 A.4) and its compressed fragments
  are opaque bytes that are never byte-swapped. Compatibility mode may hold
  encapsulated OW in memory only, for example through
  `pixeldata.FragmentSequence(frames, bitsAllocated, pixeldata.PixelDataCompatible)`
  or `WithStrictDICOMVR(false)` / `WithPixelDataWriteMode(pixeldata.PixelDataCompatible)`.
  The actual binary writer always encodes OB, normalizing an in-memory OW fragment
  to OB in `fragmentValueRepresentation`, and writes the fragment bytes unchanged.
  Standard write mode is the default.
- Direct binary writing through `writer.Write` writes native Pixel Data with
  Bits Allocated above 8 as OW, correcting a declared OB locally without
  mutating the source dataset. Under explicit VR output, valid native OB or OW
  with Bits Allocated 8 or below keeps its VR; implicit VR output writes OW.
  Byte order conversion follows the target transfer syntax pixel-data order
  and exchanges 16-bit OW words, including 24- and 32-bit samples. In-memory VR
  selection in
  `pixeldata.Data.ToElement` and transcoder output remains separate.

## Verification

```powershell
go test ./pkg/dicom/codec ./pkg/imaging/pixeldata ./pkg/imaging/transcode -count=1
```

The tests cover frame ownership, cancellation, parameter ownership and
validation, NativeCodec byte swapping, fragment/BOT handling, VR selection,
metadata write-back, and Dataset transcoding.
