// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package transcode

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"os"

	"github.com/cocosip/go-dicom/pkg/dicom/codec"
	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/encapsulated"
	"github.com/cocosip/go-dicom/pkg/dicom/parser"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/dicom/writer"
	"github.com/cocosip/go-dicom/pkg/imaging/pixeldata"
	"github.com/cocosip/go-dicom/pkg/io/buffer"
)

// streamSource is a parsed file whose pixel data stays in the file.
type streamSource struct {
	ds           *dataset.Dataset
	pixelTag     *tag.Tag
	encapsulated *encapsulated.PixelData
	info         codec.FrameInfo
	frames       int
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
// The output carries a Basic Offset Table when every frame offset fits in 32
// bits, and the Extended Offset Table plus its lengths past 4 GiB, where 32-bit
// Basic Offset Table entries can no longer address a frame (PS3.3 C.7.6.3.1.8).
//
// A deflated source is inflated into a scratch file first, since a deflate
// stream cannot be read lazily; WithScratchDir chooses where that file and the
// staged frames live.
func (t *Transcoder) TranscodeFile(ctx context.Context, srcPath, dstPath string) error {
	if t == nil {
		return fmt.Errorf("transcoder must not be nil")
	}
	if srcPath == "" || dstPath == "" {
		return fmt.Errorf("source and destination paths must not be empty")
	}
	if err := ctx.Err(); err != nil {
		return err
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
	if !t.outputSyntax.IsEncapsulated() {
		// Fail before staging a series whose native Pixel Data could never be
		// written: a DICOM element value length is 32 bits (PS3.5 6.2.2).
		if total := int64(source.frames) * int64(uncompressedFrameSize(source.info)); total > math.MaxUint32 {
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
	if err := writer.WriteFile(dstPath, newDS, writer.WithTransferSyntax(t.outputSyntax)); err != nil {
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

	_, pixelTag, hasPixelData := pixelDataElement(res.Dataset)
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

	source := &streamSource{ds: res.Dataset, pixelTag: pixelTag, info: info, frames: frames}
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

		if _, err := staging.Write(frame); err != nil {
			return staged, fmt.Errorf("stage frame %d: %w", i, err)
		}
		if t.outputSyntax.IsEncapsulated() {
			staged.offsets = append(staged.offsets, running)
			staged.filePos = append(staged.filePos, staged.bytes)
			staged.lengths = append(staged.lengths, uint64(len(frame)))
			running += 8 + evenLength(uint64(len(frame)))
		}
		staged.bytes += int64(len(frame))
	}
	return staged, nil
}

// buildStreamDataset writes the output dataset around the staged frames.
func (t *Transcoder) buildStreamDataset(source *streamSource, staged stagedStream, stagingPath string) (*dataset.Dataset, error) {
	newDS := newOutputDataset(source.ds, t.outputSyntax)
	if err := copyDatasetElements(newDS, source.ds); err != nil {
		return nil, err
	}
	if err := newDS.AddOrUpdate(element.NewIntegerStringFromInt(tag.NumberOfFrames, []int{source.frames})); err != nil {
		return nil, fmt.Errorf("set number of frames: %w", err)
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
		pixelDataElement, err = t.newStagedNativePixelData(source.pixelTag, stagingPath, staged.bytes, staged.info)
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
		sampleWidth := sampleByteWidth(frameInfo.BitDepth.BitsAllocated)
		if floatWidth := pixeldata.FloatPixelDataSampleSize(source.pixelTag); floatWidth > 0 {
			sampleWidth = floatWidth
		}
		if sampleWidth > 1 {
			if len(frame)%sampleWidth != 0 {
				return nil, frameInfo, fmt.Errorf("frame length %d is not aligned to %d-byte samples", len(frame), sampleWidth)
			}
			swapNativeSamples(frame, sampleWidth)
		}
	}
	return frame, frameInfo, nil
}

// sourceFrame returns frame index as stored in the source pixel data: the
// compressed bytes for an encapsulated source, native samples otherwise.
func (t *Transcoder) sourceFrame(ctx context.Context, source *streamSource, index int) ([]byte, error) {
	if source.encapsulated == nil {
		return t.extractUncompressedFrame(source.ds, index)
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
	pixelTag *tag.Tag,
	path string,
	staged int64,
	info codec.FrameInfo,
) (element.Element, error) {
	if staged > math.MaxUint32 {
		return nil, fmt.Errorf("native Pixel Data would be %d bytes, past the 32-bit element length limit of DICOM (PS3.5 6.2.2); transcode to an encapsulated transfer syntax instead", staged)
	}
	buf, err := buffer.NewFileAt(path, 0, uint32(staged)) //nolint:gosec // range checked above
	if err != nil {
		return nil, err
	}
	if floatSize := pixeldata.FloatPixelDataSampleSize(pixelTag); floatSize > 0 {
		if floatSize != 4 {
			return nil, fmt.Errorf("%s samples are %d-bit, which the frame-level API does not model", pixelTag, floatSize*8)
		}
		// Float samples keep their OF VR; they are not word-swapped as OW.
		return element.NewOtherFloatFromBuffer(pixelTag, buf), nil
	}
	if info.BitDepth.BitsAllocated > 8 || !t.outputSyntax.IsExplicitVR() {
		return element.NewOtherWordFromBuffer(pixelTag, buf), nil
	}
	return element.NewOtherByteFromBuffer(pixelTag, buf), nil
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
		if length > math.MaxUint32 {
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
	end := offsets[len(offsets)-1] + 8 + evenLength(lengths[len(lengths)-1])
	if end <= math.MaxUint32 {
		basic := make([]uint32, len(offsets))
		for i, offset := range offsets {
			basic[i] = uint32(offset) //nolint:gosec // every offset is below the checked end
		}
		sequence.SetOffsetTable(basic)
		ds.Remove(tag.ExtendedOffsetTable)
		ds.Remove(tag.ExtendedOffsetTableLengths)
		return nil
	}

	// A 32-bit Basic Offset Table cannot address a frame past 4 GiB.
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
	return a.Uint16([]byte{1, 2}) == b.Uint16([]byte{1, 2})
}

func evenLength(length uint64) uint64 {
	if length%2 != 0 {
		return length + 1
	}
	return length
}

func sampleByteWidth(bitsAllocated uint16) int {
	if bitsAllocated <= 8 {
		return 1
	}
	return int(bitsAllocated) / 8
}

func uncompressedFrameSize(info codec.FrameInfo) int {
	samples := int(info.Width) * int(info.Height) * int(info.SamplesPerPixel)
	if info.BitDepth.BitsAllocated == 1 {
		return (samples + 7) / 8
	}
	return samples * sampleByteWidth(info.BitDepth.BitsAllocated)
}
