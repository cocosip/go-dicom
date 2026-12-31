// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package transcode

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"time"

	"github.com/cocosip/go-dicom/pkg/dicom/codec"
	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/encapsulated"
	"github.com/cocosip/go-dicom/pkg/dicom/parser"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/dicom/writer"
	"github.com/cocosip/go-dicom/pkg/imaging/pixeldata"
	"github.com/cocosip/go-dicom/pkg/io/buffer"
	"github.com/cocosip/go-dicom/pkg/logging"
)

// maxEvenValueLength is the largest even 32-bit value length: an element value
// and a fragment item value are padded to an even length, and 0xFFFFFFFF is the
// undefined-length marker (PS3.5 6.2.2), so the writable maximum is one below.
const maxEvenValueLength = math.MaxUint32 - 1

// streamSource is a parsed file whose pixel data stays in the file.
type streamSource struct {
	ds           *dataset.Dataset
	pixelTag     *tag.Tag
	meta         *dataset.Dataset
	encapsulated *encapsulated.PixelData
	info         codec.FrameInfo
	frames       int
	// usesWords is set when the native source stores its samples as OW, so the
	// native output can keep the source VR like the dataset-level path does.
	usesWords bool
}

// stagedStream describes the frames written to the staging file.
type stagedStream struct {
	offsets []uint64 // offsets of the fragment items that will be written
	filePos []int64  // matching positions inside the staging file
	lengths []uint64
	bytes   int64
	info    codec.FrameInfo
}

// TranscodeFile transcodes the DICOM file at srcPath into a new file at dstPath
// one frame at a time.
//
// Memory use does not grow with the series: the source is parsed with its pixel
// data left in the file, every frame is read by range, decoded and encoded on
// its own, and the result is staged straight into a temporary file that the
// writer streams into the output. Peak memory is one frame plus the codec
// scratch space, independent of the file size and the frame count.
//
// The output carries a Basic Offset Table while every frame offset fits in 32
// bits, and the Extended Offset Table plus its lengths once one does not, where
// 32-bit Basic Offset Table entries can no longer address a frame
// (PS3.3 C.7.6.3.1.8). The source File Meta Information is reused when it is a
// conformant Part 10 meta group.
//
// A deflated source is inflated into a scratch file first, since a deflate
// stream cannot be read lazily; WithScratchDir chooses where that file and the
// staged frames live.
func (t *Transcoder) TranscodeFile(ctx context.Context, srcPath, dstPath string) (err error) {
	if t == nil {
		return fmt.Errorf("transcoder must not be nil")
	}
	if srcPath == "" || dstPath == "" {
		return fmt.Errorf("source and destination paths must not be empty")
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	frames := 0
	if logging.Enabled(ctx, slog.LevelDebug) || logging.Enabled(ctx, slog.LevelError) {
		started := time.Now()
		defer func() {
			level := slog.LevelDebug
			event := "transcode_completed"
			message := "DICOM file transcode completed"
			if err != nil {
				level = slog.LevelError
				event = "transcode_failed"
				message = "DICOM file transcode failed"
			}
			if !logging.Enabled(ctx, level) {
				return
			}
			attrs := []slog.Attr{
				slog.String("entry_point", "transcode_file"),
				slog.String("input_transfer_syntax", t.inputSyntax.UID().UID()),
				slog.String("output_transfer_syntax", t.outputSyntax.UID().UID()),
				slog.Int("frame_count", frames),
				slog.Duration("duration", time.Since(started)),
			}
			if err != nil {
				attrs = append(attrs,
					slog.String("failure_stage", "transcode_file"),
					slog.String("error_type", fmt.Sprintf("%T", err)),
				)
			}
			logging.Emit(ctx, logging.Record{
				Level: level, Component: transcodeLogComponent, Event: event, Message: message, Attrs: attrs,
			})
		}()
	}

	sourcePath := srcPath
	sourceSyntax := t.inputSyntax
	if t.inputSyntax.IsDeflate() {
		// A deflate stream cannot be addressed by offset, so the parser would have
		// to inflate the whole dataset into memory. Inflate it into a scratch file
		// first and stream from there instead.
		inflated, cleanup, err := t.inflateDeflatedSource(ctx, srcPath)
		if err != nil {
			return err
		}
		defer cleanup()
		sourcePath = inflated
		sourceSyntax = transfer.ExplicitVRLittleEndian
	}

	source, err := t.openStreamSource(ctx, sourcePath, sourceSyntax)
	if err != nil {
		return err
	}
	frames = source.frames
	if source.meta == nil && t.inputSyntax.IsDeflate() {
		// The inflated scratch file starts at the dataset, so the deflated file's
		// own meta is read from the original. The parse stops before Pixel Data,
		// so only the metadata is decompressed.
		meta, metaErr := readSourceFileMeta(ctx, srcPath)
		if metaErr != nil {
			return metaErr
		}
		source.meta = meta
	}
	if !t.outputSyntax.IsEncapsulated() {
		// Fail before staging a series whose native Pixel Data could never be
		// written: a DICOM element value length is 32 bits (PS3.5 6.2.2).
		if total := nativeStreamSize(source.frames, source.info); total > maxEvenValueLength {
			return fmt.Errorf("%s: native Pixel Data would be %d bytes, past the 32-bit element length limit of DICOM; transcode to an encapsulated transfer syntax instead", srcPath, total)
		}
	}
	inputParams, outputParams, err := t.streamParameters()
	if err != nil {
		return err
	}

	staging, err := os.CreateTemp(t.scratchDir, "go-dicom-transcode-*")
	if err != nil {
		return fmt.Errorf("create staging file: %w", err)
	}
	defer func() {
		_ = staging.Close()
		_ = os.Remove(staging.Name())
	}()

	staged, err := t.stageStreamFrames(ctx, source, staging, inputParams, outputParams)
	if err != nil {
		return fmt.Errorf("%s: %w", srcPath, err)
	}
	newDS, err := t.buildStreamDataset(source, staged, staging.Name())
	if err != nil {
		return fmt.Errorf("%s: %w", srcPath, err)
	}
	writeOptions := []writer.WriteOption{writer.WithTransferSyntax(t.outputSyntax)}
	if source.meta != nil {
		writeOptions = append(writeOptions, writer.WithFileMetaInfo(source.meta))
	}
	if err := writer.WriteFileContext(ctx, dstPath, newDS, writeOptions...); err != nil {
		return fmt.Errorf("write %s: %w", dstPath, err)
	}
	return nil
}

// openStreamSource parses srcPath, encoded in syntax, for metadata only, and
// opens its encapsulated frames when the input is compressed.
func (t *Transcoder) openStreamSource(ctx context.Context, srcPath string, syntax *transfer.Syntax) (*streamSource, error) {
	// Metadata and file ranges only: the pixel data of a multi-gigabyte source
	// stays lazy, so parsing costs milliseconds and a few megabytes.
	res, err := parser.ParseFile(srcPath,
		parser.WithReadOption(parser.ReadLargeOnDemand),
		parser.WithAssumedTransferSyntax(syntax),
	)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", srcPath, err)
	}
	if res.TransferSyntax == nil {
		return nil, fmt.Errorf("%s declares no transfer syntax", srcPath)
	}
	if got := res.TransferSyntax.UID().UID(); got != syntax.UID().UID() {
		return nil, fmt.Errorf("%s uses transfer syntax %s, but the transcoder input is %s",
			srcPath, got, syntax.UID().UID())
	}

	pixelData, pixelTag, hasPixelData := pixelDataElement(res.Dataset)
	if !hasPixelData {
		return nil, fmt.Errorf("%s has no pixel data to transcode", srcPath)
	}
	if isFloatPixelDataTag(pixelTag) {
		// Float samples are numeric values with no frame codec: they can be copied
		// frame by frame between native syntaxes, but never compressed.
		if syntax.IsEncapsulated() {
			return nil, fmt.Errorf("%s holds %s, which cannot be encapsulated (PS3.5 8.2)", srcPath, pixelTag)
		}
		if t.outputSyntax.IsEncapsulated() {
			return nil, fmt.Errorf("%s holds %s, which has no frame codec; the destination must be a native transfer syntax",
				srcPath, pixelTag)
		}
		if tag.DoubleFloatPixelData.Equals(pixelTag) {
			// The frame-level contract decodes sample widths of 1, 8, 16, 24 and 32
			// bits only, so the dataset-level Transcode path owns 64-bit samples.
			return nil, fmt.Errorf("%s holds %s with 64-bit samples, which the frame-level API does not model; use Transcode on the dataset instead",
				srcPath, pixelTag)
		}
	}
	if err := t.validatePixelDataReadVR(ctx, res.Dataset, syntax); err != nil {
		return nil, err
	}

	info, err := pixeldata.FrameInfoFromDataset(res.Dataset)
	if err != nil {
		return nil, err
	}
	frames := pixeldata.FrameCountFromDataset(res.Dataset)
	if frames <= 0 {
		return nil, fmt.Errorf("%s declares %d frames", srcPath, frames)
	}

	source := &streamSource{
		ds:       res.Dataset,
		pixelTag: pixelTag,
		info:     info,
		frames:   frames,
		meta:     metaUsable(res.FileMetaInformationDataset()),
	}
	if !syntax.IsEncapsulated() {
		// Keep the source's word VR the way the dataset-level path does
		// (transcodeUncompressedToUncompressed), so an 8-bit OW source stays OW.
		switch pixelData.(type) {
		case *element.OtherWord:
			source.usesWords = true
		case *element.OtherByte:
			source.usesWords = !syntax.IsExplicitVR() || info.BitDepth.BitsAllocated > 8
		}
	}
	if syntax.IsEncapsulated() {
		source.encapsulated, err = encapsulated.OpenDataset(res.Dataset)
		if err != nil {
			return nil, fmt.Errorf("open encapsulated pixel data of %s: %w", srcPath, err)
		}
	}
	return source, nil
}

func (t *Transcoder) streamParameters() (codec.Parameters, codec.Parameters, error) {
	input, err := prepareStreamParameters(t.inputCodec, t.inputParams)
	if err != nil {
		return nil, nil, fmt.Errorf("input codec parameters: %w", err)
	}
	output, err := prepareStreamParameters(t.outputCodec, t.outputParams)
	if err != nil {
		return nil, nil, fmt.Errorf("output codec parameters: %w", err)
	}
	return input, output, nil
}

// stageStreamFrames writes every transcoded frame to staging, recording the
// layout the writer will reproduce.
func (t *Transcoder) stageStreamFrames(
	ctx context.Context,
	source *streamSource,
	staging *os.File,
	inputParams, outputParams codec.Parameters,
) (stagedStream, error) {
	staged := stagedStream{}
	if t.outputSyntax.IsEncapsulated() {
		staged.offsets = make([]uint64, 0, source.frames)
		staged.filePos = make([]int64, 0, source.frames)
		staged.lengths = make([]uint64, 0, source.frames)
	}

	var running uint64
	var packer *bitPacker
	for i := 0; i < source.frames; i++ {
		if err := ctx.Err(); err != nil {
			return staged, err
		}
		frame, info, err := t.streamFrame(ctx, source, i, inputParams, outputParams)
		if err != nil {
			return staged, fmt.Errorf("frame %d: %w", i, err)
		}
		if len(frame) == 0 {
			return staged, fmt.Errorf("frame %d is empty", i)
		}
		if !t.outputSyntax.IsEncapsulated() {
			if want := uncompressedFrameSize(info); len(frame) != want {
				return staged, fmt.Errorf("frame %d is %d bytes, but %dx%d at %d bits needs %d",
					i, len(frame), info.Width, info.Height, info.BitDepth.BitsAllocated, want)
			}
		}
		if i == 0 {
			if err := validateStreamOutput(source.info, info, t.outputSyntax); err != nil {
				return staged, err
			}
			staged.info = info
		} else if !sameFrameLayout(staged.info, info) {
			return staged, fmt.Errorf("frame %d changes the pixel layout that frame 0 established", i)
		}

		if t.outputSyntax.IsEncapsulated() {
			if _, err := staging.Write(frame); err != nil {
				return staged, fmt.Errorf("stage frame %d: %w", i, err)
			}
			staged.offsets = append(staged.offsets, running)
			staged.filePos = append(staged.filePos, staged.bytes)
			staged.lengths = append(staged.lengths, uint64(len(frame)))
			running += 8 + evenLength(uint64(len(frame)))
			staged.bytes += int64(len(frame))
			continue
		}
		if info.BitDepth.BitsAllocated == 1 {
			// 1-bit frames share one continuous bit stream (PS3.5 8.1.1 / A.2),
			// so they are packed rather than concatenated: padding each frame to
			// a byte boundary would shift every later sample.
			if packer == nil {
				packer = &bitPacker{w: staging}
			}
			if err := packer.WriteSamples(frame, frameSamples(info)); err != nil {
				return staged, fmt.Errorf("stage frame %d: %w", i, err)
			}
			continue
		}
		if _, err := staging.Write(frame); err != nil {
			return staged, fmt.Errorf("stage frame %d: %w", i, err)
		}
		staged.bytes += int64(len(frame))
	}
	if packer != nil {
		if err := packer.Close(); err != nil {
			return staged, fmt.Errorf("stage 1-bit pixel stream: %w", err)
		}
		staged.bytes = packer.written
	}
	return staged, nil
}

// buildStreamDataset writes the output dataset around the staged frames.
func (t *Transcoder) buildStreamDataset(source *streamSource, staged stagedStream, stagingPath string) (*dataset.Dataset, error) {
	newDS := newOutputDataset(source.ds, t.outputSyntax)
	if err := copyDatasetElements(newDS, source.ds); err != nil {
		return nil, err
	}
	// Number of Frames is only meaningful past one frame (PS3.3 C.7.6.6.1); the
	// value for a single frame is already copied from the source.
	if source.frames > 1 {
		if err := newDS.AddOrUpdate(element.NewIntegerStringFromInt(tag.NumberOfFrames, []int{source.frames})); err != nil {
			return nil, fmt.Errorf("set number of frames: %w", err)
		}
	}
	if err := applyOutputFrameInfo(newDS, staged.info); err != nil {
		return nil, err
	}
	// copyDatasetElements skips the integer Pixel Data family only, so a float
	// pixel data element has to make way for the staged value.
	newDS.Remove(source.pixelTag)

	var pixelDataElement element.Element
	var err error
	if t.outputSyntax.IsEncapsulated() {
		pixelDataElement, err = t.newStagedFragmentSequence(newDS, source.pixelTag, stagingPath, staged)
	} else {
		pixelDataElement, err = t.newStagedNativePixelData(source, stagingPath, staged)
	}
	if err != nil {
		return nil, err
	}
	if err := newDS.Add(pixelDataElement); err != nil {
		return nil, fmt.Errorf("add transcoded pixel data: %w", err)
	}

	inputBytes := int64(source.frames) * int64(uncompressedFrameSize(source.info))
	if err := applyLossyMetadataForSizes(newDS, t.outputSyntax, inputBytes, staged.bytes); err != nil {
		return nil, err
	}
	return newDS, nil
}

// streamFrame produces frame index of the output: the source frame bytes, their
// decoded form when the input is encapsulated, and their encoded form when the
// output is encapsulated.
func (t *Transcoder) streamFrame(
	ctx context.Context,
	source *streamSource,
	index int,
	inputParams, outputParams codec.Parameters,
) ([]byte, codec.FrameInfo, error) {
	frameInfo := source.info
	// Both source paths hand back little-endian samples: sourceFrame extracts
	// native frames with extractUncompressedFrame, which normalises them, and
	// codecs produce little-endian frames.
	sourceOrder := binary.LittleEndian

	frame, err := t.sourceFrame(ctx, source, index)
	if err != nil {
		return nil, frameInfo, err
	}
	if source.encapsulated != nil {
		frame, frameInfo, err = t.decodeStreamFrame(ctx, source.info, frame, inputParams)
		if err != nil {
			return nil, frameInfo, err
		}
	}

	if t.outputSyntax.IsEncapsulated() {
		return t.encodeStreamFrame(ctx, frameInfo, frame, outputParams)
	}
	if !sameByteOrder(sourceOrder, t.outputSyntax.PixelDataByteOrder()) {
		// Native OW is a stream of 16-bit words. Keep native integer frames in
		// the internal little-endian form and let newStagedNativePixelData plus
		// the writer swap the complete stream. This is required for odd 24-bit
		// frames and for word pairs that cross frame boundaries. OB remains an
		// unordered byte stream. Float Pixel Data keeps whole-sample conversion.
		if floatWidth := pixeldata.FloatPixelDataSampleSize(source.pixelTag); floatWidth > 0 {
			if len(frame)%floatWidth != 0 {
				return nil, frameInfo, fmt.Errorf("frame length %d is not aligned to %d-byte samples", len(frame), floatWidth)
			}
			swapNativeSamples(frame, floatWidth)
		}
	}
	return frame, frameInfo, nil
}

// sourceFrame returns frame index as stored in the source pixel data: the
// compressed bytes for an encapsulated source, native samples otherwise.
func (t *Transcoder) sourceFrame(ctx context.Context, source *streamSource, index int) ([]byte, error) {
	if source.encapsulated == nil {
		return t.extractUncompressedFrameWithMetadata(source.ds, index, source.info, source.frames)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	frame, err := source.encapsulated.Frame(source.frames, index)
	if err != nil {
		return nil, err
	}
	return codec.StripTrailingPadding(frame), nil
}

func (t *Transcoder) decodeStreamFrame(
	ctx context.Context,
	info codec.FrameInfo,
	frame []byte,
	params codec.Parameters,
) ([]byte, codec.FrameInfo, error) {
	if t.inputCodec == nil {
		return nil, info, fmt.Errorf("no codec registered for %s", t.inputSyntax.UID().UID())
	}
	source, err := newFrameData(info, true)
	if err != nil {
		return nil, info, err
	}
	if err := source.AddFrame(ctx, frame); err != nil {
		return nil, info, err
	}
	sink, err := newFrameData(info, false)
	if err != nil {
		return nil, info, err
	}
	if err := t.inputCodec.Decode(ctx, source, sink, params); err != nil {
		return nil, info, fmt.Errorf("decode: %w", err)
	}
	if sink.FrameCount() != 1 {
		return nil, info, fmt.Errorf("decode produced %d frames for one input frame", sink.FrameCount())
	}
	decoded, err := sink.FrameView(0)
	if err != nil {
		return nil, info, fmt.Errorf("read decoded frame: %w", err)
	}
	return decoded, sink.FrameInfo(), nil
}

func (t *Transcoder) encodeStreamFrame(
	ctx context.Context,
	info codec.FrameInfo,
	frame []byte,
	params codec.Parameters,
) ([]byte, codec.FrameInfo, error) {
	if t.outputCodec == nil {
		return nil, info, fmt.Errorf("no codec registered for %s", t.outputSyntax.UID().UID())
	}
	source, err := newFrameData(info, false)
	if err != nil {
		return nil, info, err
	}
	if err := source.AddFrame(ctx, frame); err != nil {
		return nil, info, err
	}
	sink, err := newFrameData(info, true)
	if err != nil {
		return nil, info, err
	}
	if err := t.outputCodec.Encode(ctx, source, sink, params); err != nil {
		return nil, info, fmt.Errorf("encode: %w", err)
	}
	if sink.FrameCount() != 1 {
		return nil, info, fmt.Errorf("encode produced %d frames for one input frame", sink.FrameCount())
	}
	encoded, err := sink.FrameView(0)
	if err != nil {
		return nil, info, fmt.Errorf("read encoded frame: %w", err)
	}
	return encoded, sink.FrameInfo(), nil
}

// newStagedNativePixelData references the staged frames as one native Pixel Data
// element, so the writer streams them instead of assembling the image in memory.
func (t *Transcoder) newStagedNativePixelData(
	source *streamSource,
	path string,
	staged stagedStream,
) (element.Element, error) {
	if staged.bytes > maxEvenValueLength {
		return nil, fmt.Errorf("native Pixel Data would be %d bytes, past the 32-bit element length limit of DICOM (PS3.5 6.2.2); transcode to an encapsulated transfer syntax instead", staged.bytes)
	}
	fileBuf, err := buffer.NewFileAt(path, 0, uint32(staged.bytes)) //nolint:gosec // range checked above
	if err != nil {
		return nil, err
	}
	var buf buffer.ByteBuffer = fileBuf
	if floatSize := pixeldata.FloatPixelDataSampleSize(source.pixelTag); floatSize > 0 {
		if floatSize != 4 {
			return nil, fmt.Errorf("%s samples are %d-bit, which the frame-level API does not model", source.pixelTag, floatSize*8)
		}
		// Float samples keep their OF VR; they are not word-swapped as OW.
		return element.NewOtherFloatFromBuffer(source.pixelTag, buf), nil
	}
	// A native source keeps its word VR, like transcodeUncompressedToUncompressed;
	// a decoded source follows the same rule the dataset-level decode uses.
	if source.usesWords || staged.info.BitDepth.BitsAllocated > 8 || !t.outputSyntax.IsExplicitVR() {
		bitsAllocated := staged.info.BitDepth.BitsAllocated
		if bitsAllocated == 1 || bitsAllocated == 8 {
			// Subword OW is word ordered across the entire stream (PS3.5
			// 8.1.1 / A): pad once to even and declare the staged order LE so
			// the writer swaps the whole stream when streaming to BE.
			if staged.bytes%2 != 0 {
				buf = buffer.NewComposite(buf, buffer.NewMemory([]byte{0}))
			}
			elem := element.NewOtherWordFromBuffer(source.pixelTag, buf)
			element.SetByteOrder(elem, binary.LittleEndian)
			return elem, nil
		}
		elem := element.NewOtherWordFromBuffer(source.pixelTag, buf)
		// Staged native integer frames are normalized to little-endian bytes.
		// Record that order so the writer can exchange OW words for a big-endian
		// destination, including a final odd-length pad.
		element.SetByteOrder(elem, binary.LittleEndian)
		return elem, nil
	}
	return element.NewOtherByteFromBuffer(source.pixelTag, buf), nil
}

// newStagedFragmentSequence references every staged frame as one fragment and
// writes the offset table that describes the resulting layout.
func (t *Transcoder) newStagedFragmentSequence(
	ds *dataset.Dataset,
	pixelTag *tag.Tag,
	path string,
	staged stagedStream,
) (element.Element, error) {
	var sequence *element.FragmentSequence
	var pixelDataElement element.Element
	// PS3.5 8.2 requires OB for encapsulated Pixel Data; compatibility mode keeps
	// OW for multi-byte samples so writers that do not follow the standard read it.
	if t.pixelDataWriteMode == pixeldata.PixelDataStandard || staged.info.BitDepth.BitsAllocated <= 8 {
		otherByte := element.NewOtherByteFragment(pixelTag)
		sequence = otherByte.FragmentSequence
		pixelDataElement = otherByte
	} else {
		otherWord := element.NewOtherWordFragment(pixelTag)
		sequence = otherWord.FragmentSequence
		pixelDataElement = otherWord
	}

	for i, length := range staged.lengths {
		if length > maxEvenValueLength {
			return nil, fmt.Errorf("frame %d is %d bytes, past the 32-bit fragment length limit of DICOM (PS3.5 6.2.2)", i, length)
		}
		fragment, err := buffer.NewFileAt(path, staged.filePos[i], uint32(length)) //nolint:gosec // range checked above
		if err != nil {
			return nil, err
		}
		sequence.AddFragment(fragment)
	}
	order := t.outputSyntax.Endian().ByteOrder()
	if err := setFrameOffsetTables(ds, sequence, staged.offsets, staged.lengths, order); err != nil {
		return nil, err
	}
	return pixelDataElement, nil
}

// setFrameOffsetTables writes the Basic Offset Table, or the Extended Offset
// Table plus its lengths when an offset no longer fits 32 bits. Both tables
// describe the encoded fragment stream starting at the first fragment item tag,
// and lengths exclude the item pad byte (PS3.3 C.7.6.3.1.8).
func setFrameOffsetTables(
	ds *dataset.Dataset,
	sequence *element.FragmentSequence,
	offsets, lengths []uint64,
	order binary.ByteOrder,
) error {
	if len(offsets) != len(lengths) || len(offsets) == 0 {
		return fmt.Errorf("offset table needs one offset and length per frame, got %d offsets and %d lengths", len(offsets), len(lengths))
	}
	// Only the offsets have to fit the Basic Offset Table, not the total length of
	// the fragment stream; 0xFFFFFFFF is the undefined-length marker, so the last
	// addressable offset stays below it.
	if last := offsets[len(offsets)-1]; last < math.MaxUint32 {
		basic := make([]uint32, len(offsets))
		for i, offset := range offsets {
			basic[i] = uint32(offset) //nolint:gosec // every offset is below the checked last
		}
		sequence.SetOffsetTable(basic)
		ds.Remove(tag.ExtendedOffsetTable)
		ds.Remove(tag.ExtendedOffsetTableLengths)
		return nil
	}

	// A 32-bit Basic Offset Table cannot address the last frame, so the offsets
	// move to the Extended Offset Table and the Basic Offset Table stays empty.
	sequence.SetOffsetTable(nil)
	if err := ds.AddOrUpdate(stagedUint64Element(tag.ExtendedOffsetTable, offsets, order)); err != nil {
		return fmt.Errorf("set extended offset table: %w", err)
	}
	if err := ds.AddOrUpdate(stagedUint64Element(tag.ExtendedOffsetTableLengths, lengths, order)); err != nil {
		return fmt.Errorf("set extended offset table lengths: %w", err)
	}
	return nil
}

func stagedUint64Element(t *tag.Tag, values []uint64, order binary.ByteOrder) element.Element {
	data := make([]byte, len(values)*8)
	for i, value := range values {
		order.PutUint64(data[i*8:], value)
	}
	elem := element.NewOtherVeryLong(t, data)
	element.SetByteOrder(elem, order)
	return elem
}

func prepareStreamParameters(c codec.Codec, params codec.Parameters) (codec.Parameters, error) {
	if c == nil {
		return nil, nil
	}
	return codec.PrepareParameters(c, params)
}

func validateStreamOutput(srcInfo, outputInfo codec.FrameInfo, outputTS *transfer.Syntax) error {
	if err := validateOutputFrameInfo(outputInfo, outputTS); err != nil {
		return err
	}
	if err := validateFrameInfoCompatibility(srcInfo, outputInfo); err != nil {
		return err
	}
	return validateBitDepthForSyntax(outputInfo.BitDepth, outputTS)
}

func sameFrameLayout(a, b codec.FrameInfo) bool {
	return a.Width == b.Width &&
		a.Height == b.Height &&
		a.BitDepth == b.BitDepth &&
		a.SamplesPerPixel == b.SamplesPerPixel &&
		a.PixelRepresentation == b.PixelRepresentation &&
		a.PlanarConfiguration == b.PlanarConfiguration &&
		a.PhotometricInterpretation.Value == b.PhotometricInterpretation.Value
}

func sameByteOrder(a, b binary.ByteOrder) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Uint16(byteOrderProbe[:]) == b.Uint16(byteOrderProbe[:])
}

// byteOrderProbe is the two-byte value sameByteOrder and isLittleEndian compare
// through the binary.ByteOrder interface. A package-level array keeps it off the
// heap; a per-call slice literal escapes and allocates once per frame.
var byteOrderProbe = [2]byte{0x01, 0x02}

func evenLength(length uint64) uint64 {
	if length%2 != 0 {
		return length + 1
	}
	return length
}

// uncompressedFrameSize returns the byte length of one native frame. 1-bit
// samples are padded to a whole byte here; every other layout follows
// pixeldata.Info.UncompressedFrameSize, which packs native YBR_FULL_422 and
// YBR_PARTIAL_422 pixel pairs into 4 bytes for 8-bit samples (2 bytes per
// pixel; PS3.3 C.7.6.3.1.2).
func uncompressedFrameSize(info codec.FrameInfo) int {
	samples := frameSamples(info)
	if info.BitDepth.BitsAllocated == 1 {
		return (samples + 7) / 8
	}
	if samples <= 0 || info.BitDepth.BitsAllocated == 0 {
		return 0
	}
	return (&pixeldata.Info{
		Width:                     info.Width,
		Height:                    info.Height,
		BitsAllocated:             info.BitDepth.BitsAllocated,
		SamplesPerPixel:           info.SamplesPerPixel,
		PhotometricInterpretation: &info.PhotometricInterpretation,
	}).UncompressedFrameSize()
}

// nativeStreamSize returns the byte length the staged native Pixel Data will
// hold. 1-bit frames share one continuous bit stream, so they are not rounded up
// to a whole byte per frame (PS3.5 8.1.1 / A.2) the way uncompressedFrameSize
// rounds a single frame.
func nativeStreamSize(frames int, info codec.FrameInfo) int64 {
	if info.BitDepth.BitsAllocated == 1 {
		return (int64(frames)*int64(frameSamples(info)) + 7) / 8
	}
	return int64(frames) * int64(uncompressedFrameSize(info))
}

// frameSamples returns the number of samples one frame holds.
func frameSamples(info codec.FrameInfo) int {
	return int(info.Width) * int(info.Height) * int(info.SamplesPerPixel)
}

const bitPackerBufferSize = 32 * 1024

// bitPacker appends frame samples to one continuous least-significant-bit-first
// stream. Native 1-bit Pixel Data is a single bit stream shared by every frame
// (PS3.5 8.1.1 / A.2), so a frame must not be padded to a byte boundary before
// the next one; only the last byte of the stream is padded.
type bitPacker struct {
	w       io.Writer
	buf     []byte
	current byte
	used    uint8
	written int64
}

// WriteSamples appends the first samples bits of frame to the stream.
func (p *bitPacker) WriteSamples(frame []byte, samples int) error {
	whole, tail := samples/8, samples%8
	var tailValue uint16
	if tail > 0 {
		tailValue = uint16(frame[whole]) & (1<<uint(tail) - 1)
	}
	if p.used == 0 {
		if whole > 0 {
			if err := p.flush(); err != nil {
				return err
			}
			if err := p.write(frame[:whole]); err != nil {
				return err
			}
		}
		p.current, p.used = byte(tailValue), uint8(tail)
		return nil
	}
	carry, shift := p.current, uint8(8)-p.used
	for _, b := range frame[:whole] {
		if err := p.appendOut(carry | b<<p.used); err != nil {
			return err
		}
		carry = b >> shift
	}
	p.current = carry
	if tail > 0 {
		combined := uint16(p.current) | tailValue<<p.used
		total := int(p.used) + tail
		if total >= 8 {
			if err := p.appendOut(byte(combined)); err != nil {
				return err
			}
			combined >>= 8
			total -= 8
		}
		p.current, p.used = byte(combined), uint8(total)
	}
	return nil
}

// Close writes the final partial byte, padded with zero bits.
func (p *bitPacker) Close() error {
	if p.used != 0 {
		if err := p.appendOut(p.current); err != nil {
			return err
		}
		p.current, p.used = 0, 0
	}
	return p.flush()
}

func (p *bitPacker) appendOut(b byte) error {
	if p.buf == nil {
		p.buf = make([]byte, 0, bitPackerBufferSize)
	}
	p.buf = append(p.buf, b)
	if len(p.buf) < cap(p.buf) {
		return nil
	}
	return p.flush()
}

func (p *bitPacker) flush() error {
	if len(p.buf) == 0 {
		return nil
	}
	err := p.write(p.buf)
	p.buf = p.buf[:0]
	return err
}

// write performs one Write and counts accepted bytes.
func (p *bitPacker) write(data []byte) error {
	n, err := p.w.Write(data)
	n = min(max(n, 0), len(data))
	p.written += int64(n)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	return err
}

// metaUsable returns the source File Meta Information when the writer can reuse
// it, or nil when the writer should synthesize a minimal meta group. A reusable
// meta needs the Type 1 values the writer cannot invent and must not hold a VR UN
// value (PS3.10 Table 7.1-1, PS3.5 6.2.2). Readers must ignore every version bit
// except bit 0 of the second byte; a compatible non-canonical version is
// normalized on a shallow clone without mutating the source.
func metaUsable(meta *dataset.Dataset) *dataset.Dataset {
	if meta == nil || meta.Count() == 0 {
		return nil
	}
	version, ok := meta.Get(tag.FileMetaInformationVersion)
	if !ok || version.Buffer() == nil || version.Buffer().Size() == 0 {
		return nil
	}
	data := version.Buffer().Data()
	if len(data) != 2 || data[1]&0x01 == 0 {
		return nil
	}
	if implementationClass, ok := meta.GetString(tag.ImplementationClassUID); !ok || implementationClass == "" {
		return nil
	}
	for _, elem := range meta.Elements() {
		if valueRepresentation := elem.ValueRepresentation(); valueRepresentation != nil && valueRepresentation.Code() == vr.CodeUN {
			return nil
		}
	}
	if data[0] == 0x00 && data[1] == 0x01 {
		return meta
	}
	normalized := meta.Clone()
	if err := normalized.AddOrUpdate(element.NewOtherByte(tag.FileMetaInformationVersion, []byte{0x00, 0x01})); err != nil {
		return nil
	}
	return normalized
}

// readSourceFileMeta reads the File Meta Information of srcPath without reading
// the image: the parse stops before Pixel Data, so a deflated source only
// decompresses its metadata. It is used when the dataset itself was inflated
// into a scratch file that starts at the first dataset element.
func readSourceFileMeta(ctx context.Context, srcPath string) (*dataset.Dataset, error) {
	res, err := parser.ParseFile(srcPath,
		parser.WithContext(ctx),
		parser.WithReadOption(parser.SkipLargeTags),
		parser.WithStopBeforePixelData(),
	)
	if err != nil {
		return nil, fmt.Errorf("read file meta information of %s: %w", srcPath, err)
	}
	return metaUsable(res.FileMetaInformationDataset()), nil
}
