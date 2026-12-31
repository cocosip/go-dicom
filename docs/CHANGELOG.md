# Changelog

All notable changes to go-dicom are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/).


## [v1.2.5] - 2026-12-25

### Added

- **dicom/parser**: `WithConvertWrongLengthToUN` (was off by default in v1.2.5) reinterprets a fixed-width numeric or Other value whose byte length is not a whole multiple of its value unit (AT, US, SS, UL, SL, FL, FD, SV, UV, OD, OF, OL, OV) as UN and keeps the raw wire bytes, so JSON and XML serialize the value as InlineBinary. Whole-unit values keep their declared VR, and without the option a malformed value is rejected as before.
 - **dicom/parser**: `WithConvertWrongLengthToUN` (on by default; `WithConvertWrongLengthToUN(false)` restores strict rejection) reinterprets a fixed-width numeric or Other value whose byte length is not a whole multiple of its value unit (AT, US, SS, UL, SL, FL, FD, SV, UV, OD, OF, OL, OV) as UN and keeps the raw wire bytes. The resulting `*element.Unknown` reports the original VR through `WrongLengthVR` (nil for ordinary UN), and JSON and XML serialize the value as base64 InlineBinary. File Meta (0002) and DIMSE command (0000) groups are never converted. Whole-unit values keep their declared VR.
 - **network/service, network/client, network/server**: DIMSE data sets decode wrong-length fixed-width numeric and Other values as UN by default, matching the parser; pass `WithConvertWrongLengthToUN(false)` to the service, client or server option to opt out. DIMSE command sets stay strict.
- **dicom/pixel**: `HSVPhotometric` and `CMYKPhotometric` are recognized by `ParsePhotometricInterpretation`.
- **imaging/colorconv**: `ConvertYBRPartial420ToRGB` decodes 8-bit YBR_PARTIAL_420 (4:2:0) blocks to interleaved RGB. The `ConvertToRGB`, `ConvertToRGBWithBytesPerSample` and `ConvertToRGBWithBitDepth` entry points now also convert YBR_PARTIAL_420, YBR_ICT and YBR_RCT; 16-bit YBR_ICT/YBR_RCT output is reduced to the documented 8-bit interleaved RGB using BitsStored/HighBit, and YBR_PARTIAL_420 rejects 16-bit input.

### Fixed

- **dicom/parser**: a Part 10 file whose File Meta Information is missing `TransferSyntaxUID` (0002,0010) no longer silently defaults to Explicit VR Little Endian; it now fails unless `WithAssumedTransferSyntax` supplies the syntax.
- **dicom/parser**: retired variable-group Pixel Data (groups `7F00`-`7FFF`, element `0010`) is recognized as encapsulated Pixel Data the same way as the `7FE0` variants (PS3.5 historical compatibility).
- **dicom/codec, imaging**: `FrameInfo.Validate` enforces 3 samples per pixel for HSV and 4 for CMYK/ARGB, and four-sample rendering rejects CMYK/HSV with an explicit error instead of silently interpreting their samples as RGBA.
- **dicom/writer, dicom/dataset, imaging/transcode**: `FileMetaInformationVersion` (0002,0001) must be two bytes with bit 0 of the second byte set (PS3.10 Table 7.1-1). Compatible future versions are accepted and normalized to `{0x00, 0x01}` when writing; missing, empty, wrong-length or incompatible versions are rejected. `FileMetaInformation.Validate` accepts the same compatible rule, and `TranscodeFile` reuses a source meta group only when it passes that check.
- **dicom/dicomlut**: `ByteOrder` follows the transfer syntax's dataset endianness, so LUT data stays little-endian under the GE private implicit VR syntax even though that syntax stores its native Pixel Data words big-endian.
- **imaging, printing**: rendering, color conversion, Pixel Data write checks and Image Box validation compare parsed photometric values, so whitespace/NUL-padded CS values and the legacy `MONOCHROME` alias no longer select the wrong polarity or ARGB channel order or fail validation.
- **imaging/pixeldata**: a missing Photometric Interpretation (0028,0004) is inferred as RGB for multi-sample data, PALETTE COLOR when all three Palette Color LUT descriptors are present, and MONOCHROME2 otherwise, matching how radicom reads legacy files.
- **imaging/transcode**: every successive lossy transcoding step appends its Lossy Image Compression Method (0028,2114) and Lossy Image Compression Ratio (0028,2112), including a repeated method, keeping both multi-valued attributes in matching order (PS3.3 C.7.6.1.1.5).
 - **dicom/writer**: malformed fixed-width values the parser converted to UN (`Unknown.WrongLengthVR() != nil`) are rejected before any bytes are written, reporting the tag, original VR and actual length without exposing the value; ordinary UN is written unchanged, and a caller must replace or repair the element to write it.
 - **dicom/writer**: Attribute Tag (AT) values whose byte length is not a multiple of 4 are rejected before the tag is written in every transfer syntax; Study Description (0008,1030) and Series Description (0008,103E) are written as LO (PS3.6) even when the source element declares PN, without mutating the element or its bytes.

### Changed

- **dicom/codec (breaking)**: `NewNativeCodec` now takes only the transfer syntax (`NewNativeCodec(ts *transfer.Syntax)`); the byte order comes from `ts.PixelDataByteOrder()`, which also covers the GE private implicit VR syntax.
- **dicom/daterange**: `DateRange.Format` and `String` return `"-"` for an empty (unbounded) range instead of `""`.
- **dicom/pixel**: `ParsePhotometricInterpretation` trims all surrounding whitespace and NUL padding, not only spaces and NUL.
- **dicom/element**: string decoding trims only the VR's declared padding byte plus a legacy trailing NUL, so trailing spaces are no longer removed from a UI value (PS3.5 6.2).

## [v1.2.4] - 2026-12-21

### Changed

- **build**: the module minimum is now Go 1.27.0 (`go.mod` `go` directive); README, CI, benchmark notes and example requirements were aligned.
- **repo**: `.gitattributes` pins LF line endings for `go.mod` and `go.sum`, so `go mod tidy -diff` stays clean on Windows.

## [v1.2.3] - 2026-12-10

### Added

- **imaging/transcode**: `Transcoder.TranscodeFile` transcodes a file from disk to disk one frame at a time. The source is parsed with its Pixel Data left in the file, every frame is read by range, decoded and encoded on its own, and the encoded frames are staged in a scratch file the writer streams into the output, so peak memory is one frame plus the codec scratch space instead of the whole series. The Basic Offset Table describes the emitted fragments while every frame offset fits in 32 bits; once one does not, the Extended Offset Table and its lengths are written and the Basic Offset Table is left empty (PS3.3 C.7.6.3.1.8). Float Pixel Data streams between native transfer syntaxes; 64-bit samples and encapsulated float destinations are rejected with an explicit error, and a native destination whose Pixel Data would pass the 32-bit element length is refused before staging.
- **imaging/transcode**: `WithScratchDir` chooses the directory for the staged encoded frames and for the inflated copy of a deflated source (default `os.TempDir()`). A deflated source is inflated into that scratch file first, because a deflate stream cannot be addressed by offset; the file's own File Meta Information is still carried into the output.
- **dicom/writer**: `WriteFileContext` writes a file atomically like `WriteFile` and stops before the next write once the context is cancelled, so a multi-gigabyte element no longer has to finish before a deadline is observed.

### Fixed

- **imaging/transcode**: a streaming native-to-native transcode of a 1-bit multi-frame series wrote every frame padded to a byte boundary, so with samples per frame that are not a multiple of 8 every frame after the first was shifted and the data was silently corrupted. The frames are now packed into the single continuous bit stream that PS3.5 8.1.1 / A.2 requires, and only the final byte is padded.
- **imaging/transcode**: `TranscodeFile` regenerated a minimal File Meta Information, dropping the source's Implementation Class/Version, Source Application Entity Title and private Group 0002 values. The source meta group is now reused when it is conformant (PS3.10 Table 7.1-1), including for a deflated source whose dataset is inflated into a scratch file.
- **imaging/transcode**: the streaming path dropped the Basic Offset Table as soon as the last frame's data ended past 4 GiB, even when every frame offset was still addressable; the Extended Offset Table is now written only when an offset itself no longer fits 32 bits.
- **dicom/parser**: `WithMaxElementSize` and the 2 GiB hard ceiling were applied to every element before the read decision, so a skipped or lazily referenced multi-gigabyte value was rejected. Both caps now guard only the eager allocation: `SkipLargeTags` and file-backed `ReadLargeOnDemand`/`ReadDefault` values are bounded by the 32-bit element length alone, while eager reads keep both limits. Fragment items follow the same rule, with the always-materialized Basic Offset Table still capped.

### Changed

- **imaging/transcode**: `TranscodeFile` now keeps the source's 8-bit OW Pixel Data VR, writes Number of Frames only when the series has more than one frame, records the lossy compression attributes from the staged sizes, emits the `transcode_completed`/`transcode_failed` slog records that `Transcode` emits, and honours context cancellation while writing the output.
- **imaging/transcode**: the `transcode_completed`/`transcode_failed` slog records carry an `entry_point` attribute (`transcode` for the Dataset API, `transcode_file` for `TranscodeFile`), so a log consumer can tell the two entry points apart.
- **dicom/parser (semantic)**: `WithMaxElementSize` describes an in-memory cap, not a parse-time limit; a caller that wants every element buffered still gets the cap, but a lazy element may now be larger than the configured maximum.
- **imaging/pixeldata**: `FrameFromDataset` (and `FromDatasetWithOptions` with a frame selection) reads only the requested frame's byte range, rather than reading the whole Pixel Data and slicing one frame out of it.

## [v1.2.2] - 2026-12-08

### Added

- **media**: `AEPathComponent` turns an AE title into a single safe path component for a storage layout. Only letters, digits, `-` and `_` survive, every other character (separators, dots, control characters) becomes `_`, an empty title becomes `unknown_ae`, a Windows device name gets a trailing `_`, and the result is capped at the 16-byte AE limit (PS3.5 6.2). The C-STORE SCP example now uses it to name per-AE directories instead of carrying its own copy.
- **dicom/element**: `ByteSwapUnit` returns the byte-swap unit of an element — the VR's own unit, or Bits Allocated for native Pixel Data — so the writer and the JSON/XML InlineBinary encoders apply one rule.

### Fixed

- **dicom/parser**: skipping a large value on a non-seekable stream deducted the skipped bytes twice from every enclosing length bound (the read through the `io.LimitedReader` chain already decrements them), so the remainder of the item was parsed as elements of the parent dataset. Only the buffered seek path, which bypasses that chain, adjusts the bounds now.
- **dicom/parser**: the duplicate-tag policy (`WithStrictDuplicates`, otherwise last occurrence wins) now applies inside sequence items too; a repeated tag in an item used to abort the parse regardless of the option. The same path also applies `WithVMValidation`, so the option's "every parsed element" promise now holds inside items as well.
- **dicom/dataset**: `Clone`, `DeepClone` and `DeepCloneChecked` read the sorted-tag cache without holding `cacheMu`, racing a concurrent `Elements`/`Tags` call that builds it; the cache is now snapshotted under the lock.
- **dicom/sr**: `ContentItem.GetNumeric` reports the empty Measured Value Sequence that `Validate` accepts as `(nil, nil)` (no measured value, see `GetNumericQualifier`) instead of `ErrEmptySequence`.
- **network/service**: an A-RELEASE-RQ that arrives while an inbound operation is still running cancels that operation before draining handlers. Without it, a C-GET handler waiting for a C-STORE-RSP (delivered only by the receive loop doing the drain) stalled the release for `handlerShutdownTimeout` and the response was dropped.
- **network/service**: a refusal response (0x0122/0xA900) is queued like any other outbound message instead of being written on the receive goroutine, so a slow write can no longer stop the loop from reading responses other operations wait for.
- **dicom/element**: `PersonName.GetAllComponents` reports an undecodable (empty) value as an error instead of leaving a nil entry in the result slice.
- **dicom/serialization**: JSON/XML InlineBinary converts native Pixel Data in sample-sized units, so a 32-bit big-endian sample (two OW words) is not swapped one word at a time.

### Changed

- **dicom/writer**: sequence-item and delimiter tags come from the `tag` constants instead of a fresh `tag.New(0xFFFE, ...)` per item, fragment and delimiter; the byte-order probe used for every multi-byte element no longer escapes to the heap.
- **imaging/pixeldata**: `WindowTo8bit` builds the window transform directly; the one-caller `applyWindowTo8bitWithModality` layer with its always-nil modality and hard-coded LINEAR function is gone. `FragmentSequence` is now the single Basic Offset Table / fragment builder (transcoding uses it), and `ForEachStoredSample` lets rendering walk stored samples without a per-frame mask or a validated `Sample` call per pixel. The iterator serves single-sample frames (grayscale and palette) and reports an error for multi-sample color, whose sample order depends on Planar Configuration (PS3.3 C.7.6.3.1.3); color frames keep going through the color conversion pipeline, which handles interleaved and planar layouts.
- **imaging/pixeldata**: `VRMode.Valid` is the single place that decides whether a Pixel Data VR mode is supported; the dataset reader, `FragmentSequence` and the transcoder options all asked separately.
- **examples**: the unreferenced `gen_samples` example is removed, and `dicom_to_image` no longer extracts the pixel data twice.
- **examples (policy)**: `examples/` holds runnable samples, not tested packages. The example unit tests are removed, and CI/release workflows build the samples instead of running tests for them.

### Removed

- **network/association (breaking)**: `FromAAssociateAC`. An A-ASSOCIATE-AC does not carry the requestor's proposals (PS3.8 Table 9-18), so the decoder could only return an `Association` that violates its own contract — empty `AbstractSyntax`, no `AcceptedRole`, and no check of results, transfer-syntax counts or role grants against what was proposed. `FromAAssociateRQ` followed by `ApplyAAssociateAC` is the standard-conformant path and is what the client uses.
- **imaging/pixeldata (breaking)**: `Data.MaskPadding`, which implemented the padding rule a second time and returned a full copy of every frame. `PaddingMask` is the single rule; a caller that needs zeroed samples zeroes the ones the mask marks.

## [v1.2.1] - 2026-12-07

### Fixed

- **imaging/transcode**: JPEG Lossless (`1.2.840.10008.1.2.4.57`) and JPEG Lossless SV1 (`1.2.840.10008.1.2.4.70`) accept 1-16 stored bits as PS3.5 Table 8.2.1-2 requires, instead of sharing JPEG Extended's 12-bit cap; a 16-bit Dataset no longer fails after the codec has already produced the frame.

## [v1.2.0] - 2026-12-04

### Added

- **dicom/serialization**: `WithBinaryValueMode(BulkDataURIPixelData)` with `WithBulkDataBaseURL` (and the XML equivalents `WithXMLBinaryValueMode`/`WithXMLBulkDataBaseURL`) emit a PS3.18 F.2.6 BulkDataURI for top-level Pixel Data instead of embedding it. `WithTransferSyntax`/`WithXMLTransferSyntax` select the transfer syntax a document read without File Meta gets.

### Changed

- **dicom/serialization (breaking)**: encapsulated Pixel Data InlineBinary now carries the PS3.5 A.4 Value Field (Basic Offset Table Item, one Item per fragment, Sequence Delimitation Item) that PS3.18 F.2.7 and PS3.19 A.1.5 define. The tagless layout v1.1.0 wrote is detected and rejected with a migration error instead of being read as native pixels, unless the document or an explicit native transfer syntax says the value is native. A document without File Meta is also no longer given an inferred compressed transfer syntax, so pass `WithTransferSyntax`/`WithXMLTransferSyntax` before writing it back.
- **network/service, network/association, imaging**: the `service.PDV` helpers now live in `pkg/network/pdu`; `imaging.Histogram`, `imaging.NewHistogram`, `imaging.DicomOverlayData`, `imaging.NewDicomOverlayData`, `imaging.OverlayType`, `imaging.OverlayGraphics`, `imaging.OverlayROI` and `imaging.OverlayGroupNumbers` now live in `pkg/imaging/histogram` and `pkg/imaging/render`. `association.RoleSelection` and `association.AsynchronousOperationsWindow` were aliases of the PDU sub-items and are now spelled `pdu.SCPSCURoleSelection` and `pdu.AsynchronousOperationsWindow`. Likewise `parser.SequenceItemPosition`, `parser.SequenceItemObserver`, `writer.SequenceItemPosition` and `writer.SequenceItemObserver` were aliases of the shared `pkg/dicom/walk` contract and are now spelled `walk.*`. The aliases are gone rather than deprecated: the moved names live in their own packages, so there is one name per type.

### Fixed

- **dicom/serialization**: a document with encapsulated Pixel Data and no File Meta is no longer assigned JPEG Baseline; the guess wrote a TransferSyntaxUID that did not describe the codestream (PS3.10 Table 7.1-1), and the writer now reports the missing syntax instead.
- **dicom/serialization**: a native Pixel Data value whose first bytes coincide with the Basic Offset Table Item tag is kept inline instead of failing the document; its value is left without a transfer syntax, so a write cannot silently flatten a corrupt Item stream.
- **dicom/serialization**: a v1.1.0 document whose encapsulated InlineBinary omits the Item tags is rejected with a migration error instead of being flattened into native Pixel Data and written back as a corrupt file.
- **dicom/serialization**: a Pixel Data BulkDataURI references the Pixel Data Resource (`/pixeldata`, PS3.18 10.4.1.1.6.1), which returns the whole Value Field, instead of the frame resource and its comma-separated frame list; the mode replaces only Pixel Data (7FE0,0010), and Float/Double Float Pixel Data stay inline.
- **dicom/serialization**: a zero-length fragment read from a file is omitted from the InlineBinary Item stream instead of being emitted as an Item of length 0, matching the DICOM writer and PS3.5 A.4.
- **dicom/serialization**: a nil fragment is reported as a value-buffer error by the JSON and XML writers instead of panicking on `Size()`.
- **dicom/serialization**: the v1.1.0 layout check compares Item bounds in uint64, so a crafted length cannot wrap negative and index outside the value on a 32-bit platform.
- **dicom/serialization**: JSON and XML encode encapsulated Pixel Data one fragment at a time and stream Base64, so a large value is copied once instead of three times.
- **media**: `Save` gives the DICOMDIR 0600 by default rather than 0644, because chmod ignores the umask and the file carries Patient Name, ID, birth date and sex; `WithDICOMDIRMode` widens it explicitly.
- **dicom/element**: `FragmentSequence.Version` is atomic, so a cached frame layout can be revalidated without a data race on the counter, `OffsetTable` returns a copy so an in-place edit cannot bypass `Version`, and `Length` documents that it counts padding but not Item headers.
- **dicom/encapsulated**: replacing the Basic Offset Table after `OpenDataset` is reflected by the next frame-layout rebuild instead of being ignored in favour of the snapshot taken at open time.

## [v1.1.0] - 2026-12-03

### Added

- **dicom/catalog**: one overlay registry backs both `uid.Registry` and `transfer.Registry`, so registering, replacing and masking an entry has a single implementation instead of two copies that can drift.
- **dicom/walk**: `SequenceItemPosition` and `SequenceItemObserver` live in one package, and the parser and writer observer types alias them.
- **imaging/pixeldata**: `FrameInfoFromDataset` and `Info.FrameInfo` are the single mapping from DICOM image pixel module attributes to `codec.FrameInfo`.

### Changed

- **pkg layout**: `imaging/pixel` and `imaging/codec` moved to `dicom/pixel` and `dicom/codec`, `dicom/transcode` moved to `imaging/transcode`, and `imaging/internal/dicomlut` moved to `dicom/dicomlut`. The core data model no longer imports imaging, so the upward function injection that only existed to break the cycle is gone.
- **imaging/transcode**: the transcoder derives frame metadata through `pixeldata.FrameInfoFromDataset` instead of its own reader. The two readers disagreed on defaults (Bits Allocated defaulted to 16 in one path and 0 in the other), so the same dataset could yield two different pixel formats.
- **network/client**: the A-ASSOCIATE-RQ is built as an `association.Association` and encoded by `association.ToAAssociateRQ`; the client-local duplicate of the user-information encoder and the parallel `presentationContexts` slice are gone.
- **network/service**: `Settings` describes the connection-level configuration shared by client and server, so a new setting is wired once instead of in both endpoints.
- **network/association**: converting a user identity to and from its PDU form happens in one place, which removes the manual bool-to-byte adapters at each call site.
- **network/status**: the `N*` status codes alias their DIMSE equivalents instead of redefining the same code and description.
- **network/pdu**: the P-DATA-TF value codec (`PDV`, `DecodePDV`, `CreatePDataTFPDU`, `ParsePDataTFPDU`, `FragmentData`) moved from `network/service` to the DUL layer it belongs to, so `pdu` is no longer missing a piece of its own protocol and `service` stops owning wire encoding. `PDV.encodedSize` is now the exported `PDV.EncodedSize`.
- **imaging**: `Histogram` moved to `pkg/imaging/histogram` and overlay data moved to `pkg/imaging/render`. Neither depended on the imaging root, so both could be used without building the image pipeline.

### Deprecated

- **dicom/dataset/rules**: the package has no caller inside this module and duplicates behaviour that `anonymizer` and `dataset` now provide directly. It is kept unchanged so existing importers keep building and is removed in the next major version.
- **io/buffer**: `NewSwap` and `SwapByteBuffer`. `EndianByteBuffer` covers every conversion this module performs, including the GE private syntax that motivated the type. Kept for existing importers and removed in the next major version.
- **imaging**: `PaletteColorLUT` and its constructors. Palette conversion inside `pixeldata` reads the LUT descriptors and data straight from the dataset, so the standalone copy has no caller. Kept for existing importers and removed in the next major version.

## [v1.0.1] - 2026-11-17

### Added

- **repo**: `.gitattributes` stores and checks out text files with LF, so Windows and Linux clones produce identical working trees and `gofmt -l` no longer flags every file.
- **network/service**: `AssociationFromContext` exposes the negotiated association to DIMSE handlers (calling/called AE, accepted presentation contexts), matching what fo-dicom offers as `DicomService.Association`. `examples/cstore_scp` uses it so `-organize-by-ae` files each sender under its real calling AE title.
- **testing**: `test-data/interop/` keeps the binary fixtures from the fo-dicom interop run and `pkg/dicom/writer` locks the encoding byte-for-byte against them; no .NET code is part of the build or test suite.

### Changed

- **ci**: every job runs Go 1.27, the toolchain golangci-lint v2.14.0 requires; `go.mod` keeps 1.26 as the module minimum, and the extra 1.26 floor test job is gone.
- **dicom/parser**: the two element readers (`readElementWithPrivateCreators`, `readElementWithTag`) share one `readElementBody`; the 48-line copy is gone.
- **network/service**: a DIMSE command set is encoded once and its CommandGroupLength value is patched in place instead of encoding the whole set twice on every send.
- **dicom/serialization**: the eight numeric JSON array writers share one generic implementation; only the per-VR value formatting remains.
- **imaging/codec**: the native codec's `Encode` and `Decode` share one frame-copy loop (they differ only in the error verb).
- **imaging/math3d**: vector/point arithmetic, matrix multiplication/direction transform and bounds union moved into `math3d`; `imaging/geometry`, `imaging/reconstruction` and `imaging/transform` use them instead of package-local copies.
- **dicom/dataset**: `Add` delegates to `AddOrUpdate` after the duplicate-tag check; the three clone methods share their metadata prelude.
- **dicom/daterange**: fractional-second normalization is exported as `NormalizeTimeFraction` and reused by `element`, which drops its identical copy.
- **network/pdu**: the A-ASSOCIATE-RQ and A-ASSOCIATE-AC user-information sub-item codecs (`0x51`-`0x59`) are one implementation in `items.go` with a direction flag; only the direction-specific items and warnings remain per PDU. fo-dicom keeps the two PDU writers separate but shares the `DicomAssociation` model, so this merge is go-dicom's own.
- **dicom/element**: `DeepClone` and `DeepCloneChecked` share one type switch; the checked variant differs only in how a value buffer that cannot be detached is reported.
- **imaging/pixeldata**: windowing and VOI LUT-sequence mapping share one 8-bit mapping loop, and the precalculated-table range is built in one place.
- **dicom/dataset**: `AddElements` and `AddOrUpdateElements` validate the whole batch before inserting it instead of deep-cloning the entire dataset twice.
- **imaging**: `DicomImage` keeps its pixel data in an atomic pointer, so `DecodeIfNeeded` no longer races with readers such as `Width` or `RenderFrame`.
- **network/service**: a message whose explicit presentation context ID is not part of the association is rejected instead of being silently sent on a different context (PS3.7 9.3). The check applies to responses; requests carrying a stale ID still resolve by abstract syntax.
- **imaging**: `RenderFrame` uses one pixel-data snapshot per frame, so frame bytes and rendering metadata cannot come from different sides of a concurrent decode.
- **imaging**: signed 1-bit images get a `-0.5/1` fallback window instead of clipping both stored values (`-1` and `0`) to black.
- **imaging**: `DecodeIfNeeded` serializes concurrent calls, so a compressed source is decoded once and a second caller observes the decoded result.
- **dicom/dataset**: document that `AddElements`/`AddOrUpdateElements` take ownership of elements and that `Merge` shares sequence items (updating their inherited text encodings).
- **dicom/vr**: the DA/TM/DT length limits now follow the PS3.5 Table 6.2-1 range-matching maxima (18/28/54), so a PS3.4 query key such as `20240101-20241231` validates instead of being rejected.
- **dicom/dataset**: adding an element validates that element only instead of walking the whole subtree, matching `DicomItem.Validate` in fo-dicom.
- **dicom/dict**: `LookupKeyword` searches the private dictionaries under the read lock instead of copying and sorting their creator names on every miss.
- **network/service**: the receive loop hands responses to a per-request queue drained by a single goroutine, so a slow application grows that queue instead of blocking `A-RELEASE`, `A-ABORT` and other operations (the same trade-off as fo-dicom's unbounded per-request channel).

### Fixed

- **dicom/uid**: derive `ImplementationVersionName` from the module version instead of a fixed string.
- **dicom/serialization**: JSON no longer panics on fragment sequences; deferred file and lazy read failures for binary, string, and numeric values are reported as errors instead of being serialized as empty values in both JSON and XML.
- **network/association**: `HasTransferSyntax` skips nil proposed transfer syntaxes, fixing a panic in SCP-priority negotiation.
- **dicom/charset**: decode the ISO 2022 IR 13 katakana designation DICOM actually specifies (`ESC ) I`, PS3.5 6.1.2.5.3) and emit it when the IR 13 code extension is used, instead of only accepting the non-standard `ESC ( I` and writing raw JIS X 0201 bytes.
- **network/service**: DIMSE-N responses now carry the presentation context ID of the request they answer (PS3.7 9.3), so a response no longer lands on a different context when the same SOP Class was negotiated more than once.
- **dicom/serialization**: `ToJSON` rejects `BulkDataURI` for VRs that PS3.18 F.2.2 does not allow to reference bulk data, matching what the reader already enforced.
- **printing**: Smoothing Type is only sent when the effective Magnification Type is CUBIC (PS3.3 Table C.13-3).
- **imaging**: an overlay without Number of Frames in Overlay or Image Frame Origin is applied to every frame of a multi-frame image (PS3.3 C.9.2.1.4) instead of only the first.
- **imaging**: the softcopy Presentation LUT accepts 8- and 9-bit descriptors (PS3.3 C.11.6.1.1); the 10-16 limit now applies only to the hardcopy LUT (PS3.3 C.11.4.1).
- **imaging**: `ConvertMono1ToMono2` honours High Bit, so a MONOCHROME1 image whose stored bits do not end at bit 0 is inverted in place instead of having its samples shifted, matching how the render pipeline extracts stored values (PS3.3 C.7.6.3).
- **dicom/encapsulated**: a zero-length fragment item inside a frame no longer fails the read; it contributes no bytes, as the parser and writer already assumed (PS3.5 A.4).
- **dicom/sr**: the Concept Name Code Sequence comments now state the PS3.3 Table C.17-5 Type 1C rule (required for TEXT/NUM/CODE/DATE/TIME/DATETIME/UIDREF/TABLE/PNAME and the root CONTAINER, conditional for the reference value types), which is what the validation already enforced.

### Removed

- **network/client, network/service**: `WithKeepConnectionOnPeerRelease` and `Config.KeepConnectionOnPeerRelease`. They had no effect: after answering a peer A-RELEASE-RQ with A-RELEASE-RP no P-DATA may be sent (PS3.8 7.2.2), so the association is always closed. fo-dicom removed the equivalent option instead of keeping a no-op.

## [v0.9.0] - 2026-11-09

### Added

- **network/client**: `AddStoragePresentationContexts`, `AddStoragePresentationContextsByCategory`, and `AddPresentationContexts` to declare Storage SOP Classes with the SCP role before connecting, plus the shared `PresentationContextSpec` type with `NewPresentationContextSpec`, `StoragePresentationContextSpecs`, and `StoragePresentationContextSpecsFor` factories.
- **network/client**: `NewCGetJob` accepts optional storage SOP Class UIDs and negotiates the SCP role for them automatically.
- **dicom/uid**: `StorageSOPClassUIDs(category)` enumerates the active standard Storage SOP Classes for a storage category.
- **docs**: consolidated networking guide, architecture overview, documentation index, and this changelog under `docs/`.

### Changed

- **network/client**: C-GET now preflight-validates that a C-STORE handler is configured and that at least one Storage SOP Class is negotiated with the SCP role, returning an actionable error instead of a silent `0xB000`.
- **license**: relicensed the project from MS-PL to the MIT License; Go source headers, license badges, and documentation were updated.
- **network/dimse**: request constructors no longer accept caller-supplied Message IDs; the service assigns IDs before sending.
- **network**: association defaults now use one implementation UID and version name across PDU, client, server, and service layers.

### Fixed

- **network**: harden DIMSE validation, inbound request tracking, association negotiation, and graceful-shutdown edge cases.
- **parsing, imaging, and anonymization**: correct DICOM conformance issues found in the successive audit passes, including malformed-input tolerance, element handling, character encoding, LUT/rendering, and anonymizer behavior.
- **network/client**: C-GET no longer reports success while delivering zero instances when storage sub-operations cannot be sent back to the requestor.
- **network**: reject malformed DIMSE command sets with zero or duplicate request Message IDs, invalid priorities, or inconsistent dataset flags.
- **network**: validate association implementation identity and negotiated PDU length accounting before transmission.

## [v0.8.3] - 2026-11-03

### Added
- unify diagnostic rendering for datasets, elements, and associations

### Fixed
- correct diagnostic rendering and presentation context output

### CI
- **github**: simplify CI pipelines and add concurrency control

## [v0.8.2] - 2026-10-12

### CI
- **github**: upgrade golangci-lint to v2.14.0

### Chores
- **deps**: update golang.org/x/image and golang.org/x/text

## [v0.8.1] - 2026-09-15

### Fixed
- **transcode**: preserve dataset validation policy during transcoding

### Tests
- **transcode**: centralize invalid patient age test value

## [v0.8.0] - 2026-09-15

### Added
- strengthen DICOM pixel transforms and LUT conformance
- **dataset**: introduce dictionary-driven value APIs and typed element factories
- **dicom**: add charset-aware dataset values and pixel data writing
- **dicom**: add typed VR, pixel, LUT, and charset support

### Fixed
- **dicom**: prevent mutation of registered UIDs and transfer syntaxes
- **dicom**: align pixel VR, frame offsets, and LUT precedence
- **imaging**: handle native byte order and configurable LUT VR validation
- replace element usage with value-based methods for dataset updates
- **dicom**: enforce character set validation and propagate decoding errors
- **network**: discard stale wake notifications before waiting
- **dicom**: validate character sets and propagate transcoder errors
- harden DICOM data and client contracts

### Performance
- **dicom**: reduce dataset value conversion allocations

### Changed
- **packages**: consolidate ownership and registry boundaries

### Documentation
- **api**: refresh dataset, pixel data, and DICOM examples

## [v0.7.5] - 2026-09-10

### Added
- **network**: enrich DIMSE and association observability
- **imaging**: validate LUT rendering and support alpha palette output

### Fixed
- **lut**: align DICOM LUT parsing and presentation modes
- enforce DICOM Pixel Data VR and LUT encoding rules
- **imaging**: enforce LUT descriptor and data validation

### Changed
- **logging**: simplify structured log attribute initialization

## [v0.7.4] - 2026-08-31

### Added
- **logging**: add structured slog observability across DICOM, imaging, and network flows
- **logging**: centralize optional process-wide slog emission

## [v0.7.3] - 2026-08-29

### Fixed
- **anonymizer**: apply retain profiles on top of the basic anonymization rules
- **network**: add forced server close after graceful shutdown timeout
- tighten anonymizer file metadata handling and progressive DIMSE error propagation
- **anonymizer**: preserve explicit keep overrides and startup/final-response handling

## [v0.7.2] - 2026-08-27

### Fixed
- **network**: scope server timeouts to accept, negotiation, and per-PDU I/O
- **imaging**: preserve transcoded pixel metadata and lossy compression attributes

## [v0.7.1] - 2026-08-26

### Added
- **network**: add managed SCU workflows, streaming C-FIND, and rendering text transforms

### CI
- **github**: update GitHub Actions versions in workflow configs
- **github**: update Go version to 1.27 in workflow configs

## [v0.7.0] - 2026-08-18

### Added
- **network**: add TLS support to high-level DICOM client
- **dictionary**: align data with fo-dicom 2026b
- **network**: add negotiated C-STORE transcoding
- **media**: add DICOMDIR media directory support
- **network**: add SOP Class Common Extended Negotiation support
- **core**: add recursive Dataset validation
- **sr**: complete typed structured report I/O and validation
- **imaging**: render images from dataset metadata
- **reconstruction**: implement CT/MR volume reconstruction and derived MPR output
- **dicom**: preserve typed binary and long numeric VRs in XML and parsing
- **printing**: implement dataset-backed print management and workflow support
- **network**: add structured observability hooks for client, server, and service
- **printing**: expand dataset-backed print workflow and folder persistence

### Fixed
- **anonymizer**: complete custom profile loading for security profiles
- **network**: enforce negotiated association roles and async request limits
- **network**: publish release-requested state before sending A-RELEASE-RQ
- **dicom/parser**: stop parsing before pixel data
- **printing**: validate print datasets and clean stale image files
- **printing**: allow empty optional US values and configuration text
- tighten DICOM encoding, negotiation, and default failure handling

### Changed
- **imaging**: add shared spatial foundations
- **dicom**: centralize dataset walking across validation and writing
- **dicom**: make dataset snapshots and transforms fully independent
- centralize shared test fixtures and refresh CI lint action

### Documentation
- **docs**: add fo-dicom capability gap analysis reference
- **core**: add CORE-001 recursive validation design
- **core**: remove obsolete CORE-001 implementation docs
- remove retired capability gap analysis documents and README link

### Tests
- **generator**: normalize platform line endings
- **generate_dicom**: ensure bundled 2026b generation is deterministic

### Chores
- bump golang.org/x/text to v0.41.0

## [v0.6.2] - 2026-08-03

### Added
- **examples**: parameterize example input and output paths

### Fixed
- **network**: support early C-MOVE peer release
- **element**: validate string VR maximum length per encoded value

### Documentation
- **readme**: update release status and codec support wording

### Tests
- **parser**: add benchmark coverage and stabilize fixture-based parser tests

## [v0.6.1] - 2026-07-27

### Fixed
- **parser**: ignore zero trailing padding after datasets

## [v0.6.0] - 2026-07-22

### Changed
- **imaging**: remove built-in RLE codec support

### Build
- **deps**: bump actions/setup-go from 5 to 7

## [v0.5.3] - 2026-07-14

### Added
- **io**: add range HTTP and range IO helpers

## [v0.5.2] - 2026-07-10

### Chores
- bump golang.org/x/text to v0.40.0

## [v0.5.1] - 2026-06-30

### Added
- **pkg/network**: implement C-CANCEL-RQ support for DICOM operations

### CI
- **github**: disable fail-fast in matrix workflows

### Build
- **deps**: bump actions/checkout from 4 to 7

## [v0.5.0] - 2026-06-16

### Added
- **service**: add DIMSE-N request handling and runtime safety guards

### Fixed
- **parser**: preserve lazy loading in nested defined-length sequences
- **parser**: remove redundant lazy test conversion
- **network**: preserve presentation context on DIMSE responses and avoid abort shutdown deadlock
- **network**: preserve query model UIDs across DIMSE requests and service startup
- **dicom**: harden dataset, parser, and serialization edge cases
- **network**: add C-CANCEL request support and harden DICOM runtime edge cases

### Changed
- **network**: centralize PDU writes and tighten PDV fragmentation edge handling
- extract shared string constants across tests and protocol helpers

### Documentation
- simplify agent guidance documentation

### Build
- **deps**: bump codecov/codecov-action from 4 to 7
- **deps**: bump golang.org/x/text in the go-dependencies group

## [v0.4.0] - 2026-05-12

### Added
- **writer**: add deflated explicit VR little endian support
- **dicom**: add parser context cancellation and isolate transfer registry

### Fixed
- **buffer**: detect and handle composite buffer size overflow
- tighten invalid input handling across dataset, SR, and DIMSE parsing
- restore review-regressed response and constructor behavior
- **dicom**: correct fragment offset table to include item headers
- harden release handling and lazy parsing semantics
- correct charset handling, RLE decoding, and add safety checks
- support files above 4GiB and fix fragment sequence handling
- **imaging**: correct encapsulated pixel data handling and add lazy fragment support
- **parser**: add deflated transfer syntax and multi-encoding support
- **network,charset,io**: wire ctx deadline to ReadPDU, guard ISO 2022 escape fallback, default PDU length, panic on Position overflow
- **network,io**: correct readTimeoutFromContext edge cases and add coverage
- **dicom**: preserve parser context and registry semantics
- **parser,transfer**: fix context cancellation and isolate the registry

### Performance
- **imaging**: add lazy fragment loading for single-frame decode

### Changed
- rename swapPixelDataBytes and document lazy-load fallback
- **imaging/codec**: consolidate StripTrailingPadding and fix framesFromFragments

### Documentation
- add AGENTS.md with Codex guidance for DICOM library port

### Build
- **deps**: update golang.org/x/text to v0.37.0

## [v0.3.1] - 2026-03-17

### CI
- **github**: update golangci-lint to v2.10.1
- **github**: replace deprecated create-release with action-gh-release@v2
- **github**: generate custom changelog for releases

### Chores
- **examples**: remove transcode example directory

## [v0.3.0] - 2026-03-17

### Added
- **printing**: add printer status management to DICOM printing module
- add QR SCP and SCU example implementations
- **parser**: implement streaming parsing for defined-length sequences and items
- **dicom**: add advanced DICOM utilities for parsing, ranges, XML deserialization, and anonymization profiles
- **examples**: enhance QR examples with complete workflow support
- **network**: support C-STORE on client association and expand DIMSE factory
- **examples/qr_scu**: add embedded Storage SCP for C-MOVE receive
- **network**: add streaming operation interfaces for C-MOVE/C-GET and standardize status codes

### Fixed
- **network**: look up VR from DICOM dictionary for implicit VR syntaxes
- **network**: improve DICOM compliance and service error handling
- **network**: dispatch requests in goroutines to prevent C-GET deadlock

### Performance
- **dataset**: add sorted tag cache for deterministic iteration performance

### Changed
- **parser**: improve DICOM format detection and parsing logic
- **examples**: improve code quality in QR examples
- **network**: inline createCCancelRequest and remove unused function

### Tests
- **parser**: add benchmark tests for sequence parsing

### Build
- **deps**: bump golang.org/x/text in the go-dependencies group
- **deps**: bump actions/upload-artifact from 4 to 7

### Chores
- **deps**: update golang.org/x/text to v0.35.0

## [v0.2.0] - 2026-02-12

### Added
- **cstore_scp**: add AE title validation support

### Changed
- **examples**: add package documentation and improve code formatting

### Build
- **deps**: bump golang.org/x/text in the go-dependencies group

## [v0.1.9] - 2026-01-04

### Added
- **dicom/writer**: add SetOffsetTableForFrames function for fragment sequence management

## [v0.1.8] - 2025-12-30

### Build
- **deps**: bump golang.org/x/text in the go-dependencies group

## [v0.1.7] - 2025-12-26

### Added
- **imaging/codec**: add VR selection control for DICOM pixel data transcoding

### Changed
- **dicom**: add compile-time interface checks for Element implementations

## [v0.1.6] - 2025-12-25

### Added
- **imaging**: add TranscodeWithMetadata method to preserve File Meta Information
- **imaging**: add TranscodeWithMetadata method to preserve File Meta Information

### Fixed
- **imaging**: correct VR selection for encapsulated DICOM formats

### Changed
- **examples**: remove trailing newline from transcode example
- **imaging**: rename types package to imagetypes and update VM documentation

## [v0.1.5] - 2025-12-24

### Added
- **imaging**: enhance CreatePixelData to prioritize transfer syntax sources

## [v0.1.4] - 2025-12-23

### Added
- **imaging**: add BitsAllocated-based VR selection for PixelData
- **imaging/codec**: support OW VR for multi-byte pixel data in transcoder
- **dicom**: add transfer syntax tracking to Dataset

### Fixed
- **dicom**: always include Basic Offset Table for single-frame images

## [v0.1.1] - 2025-12-22

### Added
- **dicom**: implement fragment padding and update offset table logic
- **imaging**: strip trailing padding from JPEG/JPEG-LS fragments

## [v0.1.0] - 2025-12-22

### Added
- **parser**: implement advanced DICOM file parsing with ReadOption and FileFormat support
- **writer**: update WithExplicitLengthSequences to accept boolean parameter
- **serialization**: implement DICOM JSON serialization with BulkDataURI support
- **serialization**: implement DICOM XML serialization with full NativeDicomModel support
- **dicomanonymizer**: implement DICOM anonymization based on PS 3.15
- **network**: update DIMSE layer documentation and implement core service components
- **network**: implement C-GET and C-MOVE DIMSE operations with full support
- **network**: implement association negotiation and responder interfaces
- **network**: complete transport, client, and server implementation
- **imaging**: implement image processing foundation with RLE codec
- **imaging**: complete Stage 11 with Native codec and DicomPixelData
- **imaging**: integrate transfer syntax constants with codecs
- **imaging**: complete Stage 11.3 image rendering implementation
- **imaging**: add BitDepth, Palette LUT, and Overlay support
- **printing**: implement DICOM Print Management package
- **imaging**: implement comprehensive LUT (Lookup Table) system
- **imaging**: add Reconstruction package framework for 3D MPR
- **sr**: implement DICOM Structured Report package
- **parser**: add benchmark tests for DICOM parsing performance
- **dicom**: add support for reading and writing DICOM fragment sequences
- **imaging**: implement DICOM transcoder core functionality
- **anonymizer**: improve error handling in anonymization process
- **docs**: add package documentation to command-line tools
- **dicom**: enforce golangci-lint compliance and improve error handling
- **dicom**: improve error handling and code clarity in DICOM packages
- **dicom**: add support for additional DICOM transfer syntaxes
- **writer**: enhance DICOM file writing with complete metadata and pixel data
- **examples**: add DICOM C-STORE SCP and SCU examples
- **network**: implement proper DIMSE message encoding and decoding
- **network**: improve message processing logic for fragmented PDVs
- **network**: improve DIMSE command dataset type handling
- **cstore_scu**: replace hardcoded config with command-line flags
- **imaging**: implement optimal window calculation for DICOM images
- **examples**: add DICOM transcode example with multiple transfer syntax support
- **transcode**: add support for JPEG Extended and auto-format selection
- **imaging**: implement per-frame decoding and encoding for transcoder
- **imaging**: remove BitDepth struct and its associated methods
- **imaging**: add detailed documentation and structure for reconstruction package
- **imaging**: refactor codec interface to align with fo-dicom architecture
- **parser**: handle undefined length UN VR as sequence
- **imaging**: improve photometric interpretation constants and pixel data handling
- **dicom**: implement dictif interface compliance for dictionary and tag packages
- **codec**: update go-dicom-codec dependency and improve frame count parsing

### Changed
- **tag**: replace manual suffix removal with strings.TrimSuffix
- **tests**: improve test structure and reduce duplication
- **imaging**: move Color32 type to imaging/types package
- **imaging**: move LUT interfaces and types to shared package

### Documentation
- remove outdated progress and status documentation
- **.golangci.yml**: update govet configuration to include shadow checking
- remove outdated README content about GitHub workflows
- **readme**: update roadmap checklist items
- **readme**: update feature status and documentation

### CI
- **github**: update go version matrix to only include 1.25
- **github**: replace golangci-lint action with manual installation
- **github**: split test runs for windows and unix systems
- **github**: replace manual golangci-lint installation with official action
- **github**: increase golangci-lint timeout to 10 minutes

### Build
- initialize project with core DICOM infrastructure
- **deps**: update Go versions in CI workflow
- **github**: update go version to 1.25 in ci/cd workflows

### Chores
- **ci**: update golangci-lint version to latest
- **golangci**: update linter output configuration
- **golangci**: remove unused configuration settings
