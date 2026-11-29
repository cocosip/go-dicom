// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package transcode

import (
	"context"
	"encoding/binary"
	"fmt"
	"log/slog"
	"math"
	"time"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/encapsulated"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/imaging/codec"
	"github.com/cocosip/go-dicom/pkg/imaging/pixel"
	"github.com/cocosip/go-dicom/pkg/imaging/pixeldata"
	"github.com/cocosip/go-dicom/pkg/io/buffer"
	"github.com/cocosip/go-dicom/pkg/logging"
)

const transcodeLogComponent = "imaging.codec"

// pixelDataTags lists the Pixel Data family tags in tag order. A dataset carries
// at most one of them: Pixel Data for integer samples, Float Pixel Data for
// 32-bit float samples and Double Float Pixel Data for 64-bit float samples
// (PS3.3 C.7.6.3.1.3). Only Pixel Data may be encapsulated (PS3.5 8.2).
var pixelDataTags = [...]*tag.Tag{tag.PixelData, tag.FloatPixelData, tag.DoubleFloatPixelData}

// pixelDataElement returns the dataset's pixel data element and its tag.
func pixelDataElement(ds *dataset.Dataset) (element.Element, *tag.Tag, bool) {
	for _, pixelTag := range pixelDataTags {
		if elem, ok := ds.Get(pixelTag); ok {
			return elem, pixelTag, true
		}
	}
	return nil, nil, false
}

// floatPixelDataSampleSize returns the bytes per sample of Float Pixel Data or
// Double Float Pixel Data, or 0 for the integer Pixel Data VRs.
func floatPixelDataSampleSize(pixelTag *tag.Tag) int {
	switch {
	case pixelTag == nil:
		return 0
	case tag.FloatPixelData.Equals(pixelTag):
		return 4
	case tag.DoubleFloatPixelData.Equals(pixelTag):
		return 8
	default:
		return 0
	}
}

func isFloatPixelDataTag(pixelTag *tag.Tag) bool {
	return floatPixelDataSampleSize(pixelTag) != 0
}

// Transcoder handles transcoding of DICOM datasets between different transfer syntaxes.
// It can compress, decompress, and convert pixel data formats.
type Transcoder struct {
	inputSyntax        *transfer.Syntax
	outputSyntax       *transfer.Syntax
	inputCodec         codec.Codec
	outputCodec        codec.Codec
	inputParams        codec.Parameters
	outputParams       codec.Parameters
	manager            *Manager
	pixelDataReadMode  pixeldata.VRMode
	pixelDataWriteMode pixeldata.VRMode
}

// Option configures a Transcoder created by Manager.
type Option func(*Transcoder)

// WithInputParameters sets the input codec parameters.
func WithInputParameters(params codec.Parameters) Option {
	return func(t *Transcoder) {
		t.inputParams = params
	}
}

// WithOutputParameters sets the output codec parameters.
func WithOutputParameters(params codec.Parameters) Option {
	return func(t *Transcoder) {
		t.outputParams = params
	}
}

// WithStrictDICOMVR controls VR selection for encapsulated pixel data.
// When true (default), encapsulated data always uses OB as required by PS3.5
// Section 8.2. When false, 16-bit encapsulated data uses the non-standard OW
// VR for compatibility with systems that emit or expect that representation.
//
// Native pixel data is independent of this option: Implicit VR Little Endian
// uses OW (PS3.5 A.1), while explicit VR uses OW above 8 Bits Allocated and
// may use OB or OW at 8 Bits Allocated or below.
func WithStrictDICOMVR(strict bool) Option {
	return func(t *Transcoder) {
		if strict {
			t.pixelDataWriteMode = pixeldata.PixelDataStandard
			return
		}
		t.pixelDataWriteMode = pixeldata.PixelDataCompatible
	}
}

// WithPixelDataReadMode controls validation of Pixel Data VRs read by the transcoder.
func WithPixelDataReadMode(mode pixeldata.VRMode) Option {
	return func(t *Transcoder) {
		t.pixelDataReadMode = mode
	}
}

// WithPixelDataWriteMode controls Pixel Data VR selection for transcoder output.
func WithPixelDataWriteMode(mode pixeldata.VRMode) Option {
	return func(t *Transcoder) {
		t.pixelDataWriteMode = mode
	}
}

func validPixelDataVRMode(mode pixeldata.VRMode) bool {
	return mode == pixeldata.PixelDataCompatible || mode == pixeldata.PixelDataStandard
}

func (t *Transcoder) validatePixelDataReadVR(
	ctx context.Context,
	ds *dataset.Dataset,
	syntax *transfer.Syntax,
) error {
	if !validPixelDataVRMode(t.pixelDataReadMode) {
		return fmt.Errorf("unsupported Pixel Data VR mode: %d", t.pixelDataReadMode)
	}
	if ds == nil || syntax == nil {
		return fmt.Errorf("dataset and transfer syntax must not be nil")
	}
	pixelData, pixelTag, ok := pixelDataElement(ds)
	if !ok {
		return nil
	}
	if isFloatPixelDataTag(pixelTag) {
		// Native float samples cannot be carried by an encapsulated syntax
		// (PS3.5 8.2), and no VR rule applies to OF/OD Pixel Data.
		if syntax.IsEncapsulated() {
			return fmt.Errorf("%s cannot be encapsulated in %s (PS3.5 8.2)", pixelTag, syntax.UID().UID())
		}
		return nil
	}

	if syntax.IsEncapsulated() {
		if _, nonstandard := pixelData.(*element.OtherWordFragment); !nonstandard {
			return nil
		}
		if t.pixelDataReadMode == pixeldata.PixelDataStandard {
			return fmt.Errorf("encapsulated Pixel Data uses OW; DICOM PS3.5 Section 8.2 requires OB")
		}
		logging.Emit(ctx, logging.Record{
			Level:     slog.LevelWarn,
			Component: transcodeLogComponent,
			Event:     "nonstandard_encapsulated_pixel_data_vr",
			Message:   "accepting non-standard encapsulated OW Pixel Data in compatibility mode",
			Attrs: []slog.Attr{
				slog.String("transfer_syntax", syntax.UID().UID()),
			},
		})
		return nil
	}

	if _, nonstandard := pixelData.(*element.OtherByte); !nonstandard {
		return nil
	}
	bitsAllocated := ds.TryGetUInt16(tag.BitsAllocated, 0)
	var violation string
	switch {
	case !syntax.IsExplicitVR():
		violation = "implicit VR native Pixel Data uses OB; DICOM PS3.5 requires OW"
	case bitsAllocated > 8:
		violation = fmt.Sprintf("native Pixel Data uses OB with Bits Allocated=%d; DICOM PS3.5 requires OW", bitsAllocated)
	default:
		return nil
	}
	if t.pixelDataReadMode == pixeldata.PixelDataStandard {
		return fmt.Errorf("%s", violation)
	}

	logging.Emit(ctx, logging.Record{
		Level:     slog.LevelWarn,
		Component: transcodeLogComponent,
		Event:     "nonstandard_native_pixel_data_vr",
		Message:   "accepting non-standard native OB Pixel Data in compatibility mode",
		Attrs: []slog.Attr{
			slog.String("transfer_syntax", syntax.UID().UID()),
			slog.Int("bits_allocated", int(bitsAllocated)),
		},
	})
	return nil
}

// InputSyntax returns the input transfer syntax.
func (t *Transcoder) InputSyntax() *transfer.Syntax {
	return t.inputSyntax
}

// OutputSyntax returns the output transfer syntax.
func (t *Transcoder) OutputSyntax() *transfer.Syntax {
	return t.outputSyntax
}

// Transcode converts a Dataset and associates logging and cancellation with ctx.
func (t *Transcoder) Transcode(ctx context.Context, ds *dataset.Dataset) (result *dataset.Dataset, err error) {
	if ds == nil {
		return nil, fmt.Errorf("dataset must not be nil")
	}
	logDebug := logging.Enabled(ctx, slog.LevelDebug)
	logError := logging.Enabled(ctx, slog.LevelError)
	if logDebug || logError {
		started := time.Now()
		defer func() {
			level := slog.LevelDebug
			event := "transcode_completed"
			message := "DICOM transcode completed"
			if err != nil {
				level = slog.LevelError
				event = "transcode_failed"
				message = "DICOM transcode failed"
			}
			if !logging.Enabled(ctx, level) {
				return
			}
			frameCount := 0
			if _, _, hasPixelData := pixelDataElement(ds); hasPixelData {
				frameCount = pixeldata.FrameCountFromDataset(ds)
			}
			attrs := []slog.Attr{
				slog.String("input_transfer_syntax", t.inputSyntax.UID().UID()),
				slog.String("output_transfer_syntax", t.outputSyntax.UID().UID()),
				slog.Int("frame_count", frameCount),
				slog.Duration("duration", time.Since(started)),
			}
			if err != nil {
				attrs = append(attrs,
					slog.String("failure_stage", "transcode"),
					slog.String("error_type", fmt.Sprintf("%T", err)),
				)
			}
			logging.Emit(ctx, logging.Record{
				Level: level, Component: transcodeLogComponent, Event: event, Message: message, Attrs: attrs,
			})
		}()
	}

	// Check if dataset contains pixel data. Float and Double Float Pixel Data are
	// pixel data as well (PS3.5 8.2), so they must not take the "no pixel data"
	// path; they are handled natively because no codec can encode them.
	_, pixelTag, hasPixelData := pixelDataElement(ds)
	if !hasPixelData {
		// No pixel data - just clone and update transfer syntax
		newDS := ds.Clone()
		newDS.SetInternalTransferSyntax(t.outputSyntax)
		return newDS, nil
	}
	if isFloatPixelDataTag(pixelTag) {
		if t.outputSyntax.IsEncapsulated() {
			return nil, fmt.Errorf("%s cannot be converted to encapsulated transfer syntax %s: no codec encodes float pixel data (PS3.5 8.2)",
				pixelTag, t.outputSyntax.UID().UID())
		}
		if t.inputSyntax.IsEncapsulated() {
			return nil, fmt.Errorf("dataset holds %s but the input transfer syntax %s is encapsulated (PS3.5 8.2)",
				pixelTag, t.inputSyntax.UID().UID())
		}
	}

	// Get current transfer syntax from dataset (simplified - would come from file meta info)
	inputEncapsulated := t.inputSyntax.IsEncapsulated()
	outputEncapsulated := t.outputSyntax.IsEncapsulated()

	if !inputEncapsulated && !outputEncapsulated {
		// Uncompressed to uncompressed
		return t.transcodeUncompressedToUncompressed(ctx, ds)
	}

	if inputEncapsulated && outputEncapsulated {
		// Compressed to compressed (decompress then compress)
		tempDS, err := t.decode(ctx, ds, transfer.ExplicitVRLittleEndian)
		if err != nil {
			return nil, fmt.Errorf("failed to decode: %w", err)
		}
		return t.encode(ctx, tempDS, t.outputSyntax)
	}

	if inputEncapsulated {
		// Compressed to uncompressed
		return t.decode(ctx, ds, t.outputSyntax)
	}

	if outputEncapsulated {
		// Uncompressed to compressed
		return t.encode(ctx, ds, t.outputSyntax)
	}

	return nil, fmt.Errorf("unable to determine transcode path from %s to %s",
		t.inputSyntax.UID().UID(), t.outputSyntax.UID().UID())
}

// TranscodeWithMetadata transcodes a Dataset while preserving File Meta Information.
func (t *Transcoder) TranscodeWithMetadata(
	ctx context.Context,
	ds *dataset.Dataset,
	sourceMeta *dataset.FileMetaInformation,
) (*dataset.Dataset, *dataset.FileMetaInformation, error) {
	// Transcode the dataset
	newDS, err := t.Transcode(ctx, ds)
	if err != nil {
		return nil, nil, err
	}

	// If no source metadata provided, create a new minimal one
	if sourceMeta == nil {
		newMeta, err := dataset.NewFileMetaInformationFromMainDataset(newDS, t.outputSyntax)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to create file meta information: %w", err)
		}
		return newDS, newMeta, nil
	}

	// Clone the source File Meta Information by creating a new one from the cloned dataset
	newMeta := dataset.NewFileMetaInformationFromDataset(sourceMeta.Dataset().Clone())

	// Update Transfer Syntax UID to match the output transfer syntax
	if err := newMeta.SetTransferSyntax(t.outputSyntax); err != nil {
		return nil, nil, fmt.Errorf("failed to update transfer syntax: %w", err)
	}

	return newDS, newMeta, nil
}

// DecodeFrame decodes one frame and associates logging and cancellation with ctx.
func (t *Transcoder) DecodeFrame(ctx context.Context, ds *dataset.Dataset, frameIndex int) (decoded []byte, err error) {
	logDebug := logging.Enabled(ctx, slog.LevelDebug)
	logError := logging.Enabled(ctx, slog.LevelError)
	if logDebug || logError {
		started := time.Now()
		defer func() {
			level := slog.LevelDebug
			event := "frame_decode_completed"
			message := "DICOM frame decode completed"
			if err != nil {
				level = slog.LevelError
				event = "frame_decode_failed"
				message = "DICOM frame decode failed"
			}
			if !logging.Enabled(ctx, level) {
				return
			}
			attrs := []slog.Attr{
				slog.String("input_transfer_syntax", t.inputSyntax.UID().UID()),
				slog.Int("frame", frameIndex),
				slog.Duration("duration", time.Since(started)),
			}
			if err != nil {
				attrs = append(attrs,
					slog.String("failure_stage", "frame_decode"),
					slog.String("error_type", fmt.Sprintf("%T", err)),
				)
			} else {
				attrs = append(attrs, slog.Int("output_bytes", len(decoded)))
			}
			logging.Emit(ctx, logging.Record{
				Level: level, Component: transcodeLogComponent, Event: event, Message: message, Attrs: attrs,
			})
		}()
	}

	// Check if pixel data exists
	if _, _, hasPixelData := pixelDataElement(ds); !hasPixelData {
		return nil, fmt.Errorf("dataset does not contain pixel data")
	}
	if err := t.validatePixelDataReadVR(ctx, ds, t.inputSyntax); err != nil {
		return nil, err
	}

	// If already uncompressed, extract the frame directly
	if !t.inputSyntax.IsEncapsulated() {
		return t.extractUncompressedFrame(ds, frameIndex)
	}

	frameCount := pixeldata.FrameCountFromDataset(ds)
	encapsulatedData, err := encapsulated.OpenDataset(ds)
	if err != nil {
		return nil, err
	}
	compressedFrame, err := encapsulatedData.Frame(frameCount, frameIndex)
	if err != nil {
		return nil, err
	}
	compressedFrame = codec.StripTrailingPadding(compressedFrame)

	// Decode using input codec
	if t.inputCodec == nil {
		return nil, fmt.Errorf("no codec available for input transfer syntax %s",
			t.inputSyntax.UID().UID())
	}

	// Build frame info from dataset
	frameInfo, err := t.buildFrameInfoFromDataset(ds)
	if err != nil {
		return nil, fmt.Errorf("failed to build frame info: %w", err)
	}

	oldPixelData, err := newFrameData(frameInfo, true)
	if err != nil {
		return nil, fmt.Errorf("create compressed frame source: %w", err)
	}
	if err := oldPixelData.AddFrame(ctx, compressedFrame); err != nil {
		return nil, fmt.Errorf("failed to add frame: %w", err)
	}

	newPixelData, err := newFrameData(frameInfo, false)
	if err != nil {
		return nil, fmt.Errorf("create decoded frame sink: %w", err)
	}

	// Decode using high-level codec method
	parameters, err := codec.PrepareParameters(t.inputCodec, t.inputParams)
	if err != nil {
		return nil, err
	}
	if err := t.inputCodec.Decode(ctx, oldPixelData, newPixelData, parameters); err != nil {
		return nil, fmt.Errorf("failed to decode frame: %w", err)
	}

	// Return the decoded frame
	return newPixelData.Frame(ctx, 0)
}

// transcodeUncompressedToUncompressed handles conversion between uncompressed formats.
// This includes byte order conversion, planar configuration changes, etc.
func (t *Transcoder) transcodeUncompressedToUncompressed(ctx context.Context, ds *dataset.Dataset) (*dataset.Dataset, error) {
	if err := t.validatePixelDataReadVR(ctx, ds, t.inputSyntax); err != nil {
		return nil, err
	}

	pixelDataElem, pixelTag, exists := pixelDataElement(ds)
	if !exists {
		newDS := ds.Clone()
		newDS.SetInternalTransferSyntax(t.outputSyntax)
		return newDS, nil
	}

	bitsAllocated := ds.TryGetUInt16(tag.BitsAllocated, 0)
	floatSampleSize := floatPixelDataSampleSize(pixelTag)
	var (
		pixelData      []byte
		inputUsesWords bool
	)
	switch elem := pixelDataElem.(type) {
	case *element.OtherByte:
		pixelData = elem.GetData()
		inputUsesWords = !t.inputSyntax.IsExplicitVR() || bitsAllocated > 8
	case *element.OtherWord:
		pixelData = elem.GetData()
		inputUsesWords = true
	case *element.OtherFloat:
		pixelData = elem.GetData()
		inputUsesWords = true
	case *element.OtherDouble:
		pixelData = elem.GetData()
		inputUsesWords = true
	default:
		return nil, fmt.Errorf("unexpected pixel data element type %T for uncompressed data", pixelDataElem)
	}

	outputUsesWords := inputUsesWords || !t.outputSyntax.IsExplicitVR() || bitsAllocated > 8
	sampleSize := 2
	switch {
	case floatSampleSize != 0:
		// Float samples are numeric values ordered by the transfer syntax and
		// keep their OF/OD VR instead of becoming OW.
		sampleSize = floatSampleSize
		outputUsesWords = true
	case bitsAllocated == 32:
		sampleSize = 4
	}
	inputWordsAreBigEndian := inputUsesWords && nativeWordsAreBigEndian(t.inputSyntax)
	outputWordsAreBigEndian := outputUsesWords && nativeWordsAreBigEndian(t.outputSyntax)
	if inputWordsAreBigEndian != outputWordsAreBigEndian && len(pixelData)%sampleSize != 0 {
		return nil, fmt.Errorf("pixel data length is not aligned to %d-byte samples", sampleSize)
	}

	// Only copy when the byte order actually changes; the output dataset shares
	// non-pixel elements with the input, so sharing unchanged pixel data too
	// keeps a full-size allocation out of every same-endian transcode.
	convertedData := pixelData
	if inputWordsAreBigEndian != outputWordsAreBigEndian {
		convertedData = append([]byte(nil), pixelData...)
		for offset := 0; offset+sampleSize <= len(convertedData); offset += sampleSize {
			for i, j := offset, offset+sampleSize-1; i < j; i, j = i+1, j-1 {
				convertedData[i], convertedData[j] = convertedData[j], convertedData[i]
			}
		}
	}

	newDS := newOutputDataset(ds, t.outputSyntax)
	if err := copyDatasetElements(newDS, ds); err != nil {
		return nil, err
	}
	// copyDatasetElements skips only the integer Pixel Data family, so a float
	// pixel data element has to make way for the converted value.
	newDS.Remove(pixelTag)

	var convertedPixelData element.Element
	switch {
	case floatSampleSize == 4:
		convertedPixelData = element.NewOtherFloat(pixelTag, convertedData)
	case floatSampleSize == 8:
		convertedPixelData = element.NewOtherDouble(pixelTag, convertedData)
	case outputUsesWords:
		convertedPixelData = element.NewOtherWord(pixelTag, convertedData)
	default:
		convertedPixelData = element.NewOtherByte(pixelTag, convertedData)
	}
	if outputUsesWords {
		element.SetByteOrder(convertedPixelData, t.outputSyntax.PixelDataByteOrder())
	}
	if err := newDS.Add(convertedPixelData); err != nil {
		return nil, fmt.Errorf("add converted pixel data: %w", err)
	}

	return newDS, nil
}

func nativeWordsAreBigEndian(syntax *transfer.Syntax) bool {
	return syntax != nil && syntax.PixelDataByteOrder() == binary.BigEndian
}

// decode decompresses pixel data from a dataset using the high-level codec.Decode method.
// This follows the fo-dicom pattern of creating complete PixelData objects and using
// the codec's Decode method instead of frame-by-frame processing.
//
// Note: This method uses internal frame ports and converts their output back to DICOM elements.
func (t *Transcoder) decode(ctx context.Context, ds *dataset.Dataset, outputSyntax *transfer.Syntax) (*dataset.Dataset, error) {
	if t.inputCodec == nil {
		return nil, fmt.Errorf("no codec available for decoding %s", t.inputSyntax.UID().UID())
	}

	// Build frame info from dataset
	frameInfo, err := t.buildFrameInfoFromDataset(ds)
	if err != nil {
		return nil, err
	}

	if err := t.validatePixelDataReadVR(ctx, ds, t.inputSyntax); err != nil {
		return nil, err
	}
	frameCount := pixeldata.FrameCountFromDataset(ds)
	encapsulatedData, err := encapsulated.OpenDataset(ds)
	if err != nil {
		return nil, err
	}
	compressedFrames, err := encapsulatedData.Frames(frameCount)
	if err != nil {
		return nil, err
	}
	for i := range compressedFrames {
		compressedFrames[i] = codec.StripTrailingPadding(compressedFrames[i])
	}

	oldPixelData, err := newFrameData(frameInfo, true)
	if err != nil {
		return nil, fmt.Errorf("create compressed frame source: %w", err)
	}
	for _, frame := range compressedFrames {
		if err := oldPixelData.AddFrame(ctx, frame); err != nil {
			return nil, fmt.Errorf("failed to add frame to oldPixelData: %w", err)
		}
	}

	newPixelData, err := newFrameData(frameInfo, false)
	if err != nil {
		return nil, fmt.Errorf("create decoded frame sink: %w", err)
	}

	// Use the high-level codec.Decode method
	parameters, err := codec.PrepareParameters(t.inputCodec, t.inputParams)
	if err != nil {
		return nil, err
	}
	if err := t.inputCodec.Decode(ctx, oldPixelData, newPixelData, parameters); err != nil {
		return nil, fmt.Errorf("failed to decode pixel data: %w", err)
	}
	if err := validateFrameInfoCompatibility(frameInfo, newPixelData.FrameInfo()); err != nil {
		return nil, err
	}

	// Reconstruct uncompressed pixel data from decoded frames. Every compressed
	// fragment and decoded frame is still live here, so size the destination once
	// from the codec output instead of growing it frame by frame.
	outputInfo := newPixelData.FrameInfo()
	decodedFrameCount := newPixelData.FrameCount()
	frameSize := (&pixeldata.Info{
		Width:                     outputInfo.Width,
		Height:                    outputInfo.Height,
		BitsAllocated:             outputInfo.BitDepth.BitsAllocated,
		SamplesPerPixel:           outputInfo.SamplesPerPixel,
		PhotometricInterpretation: &outputInfo.PhotometricInterpretation,
	}).UncompressedFrameSize()
	capacity := decodedFrameCount * frameSize
	if capacity < 0 {
		// Overflow on 32-bit platforms: fall back to append growth.
		capacity = 0
	}
	uncompressedData := make([]byte, 0, capacity)
	for i := 0; i < decodedFrameCount; i++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// FrameView aliases the decoded frame and append copies it once;
		// newPixelData outlives this loop, so the view stays valid.
		frameData, err := newPixelData.FrameView(i)
		if err != nil {
			return nil, fmt.Errorf("failed to get decoded frame %d: %w", i, err)
		}
		uncompressedData = append(uncompressedData, frameData...)
	}

	// Codec output frames use the native little-endian pixel representation.
	// Build that intermediate Dataset first, then convert it to the requested
	// native syntax so 16-bit pixels are swapped when Big Endian was negotiated.
	newDS := newOutputDataset(ds, transfer.ExplicitVRLittleEndian)

	// Copy all elements except PixelData
	if err := copyDatasetElements(newDS, ds); err != nil {
		return nil, err
	}

	// Add uncompressed pixel data
	if frameInfo.BitDepth.BitsAllocated <= 8 {
		if err := newDS.Add(element.NewOtherByte(tag.PixelData, uncompressedData)); err != nil {
			return nil, fmt.Errorf("add decoded pixel data: %w", err)
		}
	} else {
		if err := newDS.Add(element.NewOtherWord(tag.PixelData, uncompressedData)); err != nil {
			return nil, fmt.Errorf("add decoded pixel data: %w", err)
		}
	}
	if err := validateOutputFrameInfo(newPixelData.FrameInfo(), outputSyntax); err != nil {
		return nil, err
	}
	if err := applyOutputFrameInfo(newDS, newPixelData.FrameInfo()); err != nil {
		return nil, err
	}

	if outputSyntax.UID().UID() == transfer.ExplicitVRLittleEndian.UID().UID() {
		return newDS, nil
	}

	nativeTranscoder, err := t.manager.NewTranscoder(transfer.ExplicitVRLittleEndian, outputSyntax)
	if err != nil {
		return nil, err
	}
	return nativeTranscoder.Transcode(ctx, newDS)
}

// encode compresses pixel data from a dataset using the high-level codec.Encode method.
// This follows the fo-dicom pattern of creating complete PixelData objects and using
// the codec's Encode method instead of frame-by-frame processing.
//
//nolint:gocyclo // the encode pipeline has many sequential validation branches
func (t *Transcoder) encode(ctx context.Context, ds *dataset.Dataset, outputTS *transfer.Syntax) (*dataset.Dataset, error) {
	if t.outputCodec == nil {
		return nil, fmt.Errorf("no codec available for encoding to %s", outputTS.UID().UID())
	}

	sourceDS := ds
	sourceSyntax := ds.InternalTransferSyntax()
	if sourceSyntax == nil {
		sourceSyntax = t.inputSyntax
	}
	if sourceSyntax != nil && sourceSyntax.UID().UID() != transfer.ExplicitVRLittleEndian.UID().UID() {
		nativeTranscoder, err := t.manager.NewTranscoder(
			sourceSyntax,
			transfer.ExplicitVRLittleEndian,
			WithPixelDataReadMode(t.pixelDataReadMode),
			WithPixelDataWriteMode(pixeldata.PixelDataStandard),
		)
		if err != nil {
			return nil, err
		}
		normalizedDS, err := nativeTranscoder.Transcode(ctx, ds)
		if err != nil {
			return nil, fmt.Errorf("failed to normalize pixel data for encoding: %w", err)
		}
		sourceDS = normalizedDS
	} else if err := t.validatePixelDataReadVR(ctx, sourceDS, sourceSyntax); err != nil {
		return nil, err
	}

	// Build frame info from dataset
	frameInfo, err := t.buildFrameInfoFromDataset(sourceDS)
	if err != nil {
		return nil, err
	}

	// Extract uncompressed pixel data
	pixelDataElem, _, _ := pixelDataElement(sourceDS)
	var pixelData []byte
	switch elem := pixelDataElem.(type) {
	case *element.OtherByte:
		pixelData = elem.GetData()
	case *element.OtherWord:
		pixelData = elem.GetData()
	default:
		return nil, fmt.Errorf("unexpected pixel data element type for uncompressed data")
	}

	// Determine frame count
	// Note: NumberOfFrames has VR of IS (Integer String) per DICOM standard
	frameCount := pixeldata.FrameCountFromDataset(sourceDS)

	oldPixelData, err := newFrameData(frameInfo, false)
	if err != nil {
		return nil, fmt.Errorf("create native frame source: %w", err)
	}
	for i := 0; i < frameCount; i++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// nativeFrameBytes returns a freshly allocated frame, so the ownership
		// can move into oldPixelData without AddFrame's copy.
		frameData, err := nativeFrameBytes(pixelData, i, frameCount, frameInfo)
		if err != nil {
			return nil, fmt.Errorf("native frame %d: %w", i, err)
		}
		if err := oldPixelData.AddFrameOwned(frameData); err != nil {
			return nil, fmt.Errorf("failed to add frame to oldPixelData: %w", err)
		}
	}
	if oldPixelData.FrameCount() != frameCount {
		return nil, fmt.Errorf("native pixel data frame count = %d, want %d", oldPixelData.FrameCount(), frameCount)
	}

	newPixelData, err := newFrameData(frameInfo, true)
	if err != nil {
		return nil, fmt.Errorf("create encoded frame sink: %w", err)
	}

	// Use the high-level codec.Encode method
	parameters, err := codec.PrepareParameters(t.outputCodec, t.outputParams)
	if err != nil {
		return nil, err
	}
	if err := t.outputCodec.Encode(ctx, oldPixelData, newPixelData, parameters); err != nil {
		return nil, fmt.Errorf("failed to encode pixel data: %w", err)
	}
	if newPixelData.FrameCount() != frameCount {
		return nil, fmt.Errorf("encoded pixel data frame count = %d, want %d", newPixelData.FrameCount(), frameCount)
	}
	if err := validateFrameInfoCompatibility(frameInfo, newPixelData.FrameInfo()); err != nil {
		return nil, err
	}

	// Collect encoded frames and build fragment sequence
	var frameFragments [][]byte
	for i := 0; i < newPixelData.FrameCount(); i++ {
		// The fragment sequence takes ownership of each frame buffer, and
		// newPixelData is not used for pixel bytes afterwards, so a view avoids
		// copying every encoded frame.
		frameData, err := newPixelData.FrameView(i)
		if err != nil {
			return nil, fmt.Errorf("failed to get encoded frame %d: %w", i, err)
		}
		frameFragments = append(frameFragments, frameData)
	}

	fragSeq, err := buildFragmentSequence(frameFragments, frameInfo.BitDepth.BitsAllocated, t.pixelDataWriteMode)
	if err != nil {
		return nil, err
	}

	// Create new dataset with the output transfer syntax
	// Clone preserves the original transfer syntax, so we need to create a new one
	newDS := newOutputDataset(sourceDS, outputTS)

	// Copy all elements except PixelData
	if err := copyDatasetElements(newDS, sourceDS); err != nil {
		return nil, err
	}

	// Add encoded pixel data
	if err := newDS.Add(fragSeq); err != nil {
		return nil, fmt.Errorf("add encoded pixel data: %w", err)
	}
	if err := validateOutputFrameInfo(newPixelData.FrameInfo(), outputTS); err != nil {
		return nil, err
	}
	if err := applyOutputFrameInfo(newDS, newPixelData.FrameInfo()); err != nil {
		return nil, err
	}
	if err := applyLossyImageCompressionMetadata(ctx, newDS, outputTS, oldPixelData, newPixelData); err != nil {
		return nil, err
	}

	return newDS, nil
}

// validateOutputFrameInfo rejects output pixel formats that are not permitted
// for the destination transfer syntax (PS3.3 C.7.6.3.1 and PS3.5 8.2).
func validateOutputFrameInfo(output codec.FrameInfo, outputTS *transfer.Syntax) error {
	if err := output.Validate(); err != nil {
		return fmt.Errorf("invalid codec output frame info: %w", err)
	}
	pi := output.PhotometricInterpretation.Value
	switch pi {
	case pixel.Monochrome1.Value, pixel.Monochrome2.Value, pixel.PaletteColor.Value:
		if output.SamplesPerPixel != 1 {
			return fmt.Errorf("%s requires SamplesPerPixel=1, got %d", pi, output.SamplesPerPixel)
		}
	case pixel.RGBPhotometric.Value, pixel.YbrFull.Value, pixel.YbrFull422.Value, pixel.YbrPartial422.Value:
		if output.SamplesPerPixel != 3 {
			return fmt.Errorf("%s requires SamplesPerPixel=3, got %d", pi, output.SamplesPerPixel)
		}
	case pixel.YbrIct.Value, pixel.YbrRct.Value, pixel.YbrPartial420.Value:
		if output.SamplesPerPixel != 3 {
			return fmt.Errorf("%s requires SamplesPerPixel=3, got %d", pi, output.SamplesPerPixel)
		}
		if outputTS == nil || !outputTS.IsEncapsulated() {
			return fmt.Errorf("%s is only permitted for encapsulated Pixel Data (PS3.5 8.2)", pi)
		}
	}
	if output.SamplesPerPixel > 1 && output.PlanarConfiguration != pixel.InterleavedPlanar && output.PlanarConfiguration != pixel.PlanarPlanar {
		return fmt.Errorf("color image requires a valid Planar Configuration, got %d", output.PlanarConfiguration)
	}
	if err := validateBitDepthForSyntax(output.BitDepth, outputTS); err != nil {
		return err
	}
	return nil
}

// photometricClass returns the PS3.3 C.7.6.3.1.2 class of a photometric
// interpretation: monochrome, palette, or colour.
func photometricClass(interpretation pixel.PhotometricInterpretation) string {
	switch {
	case interpretation.IsPalette:
		return "palette"
	case interpretation.IsColor:
		return "colour"
	default:
		return "monochrome"
	}
}

// validateFrameInfoCompatibility rejects codec output that changes the pixel
// format class of its input. A codec may convert between colour spaces of the
// same class (RGB for a JPEG encoder, YBR_RCT to RGB for a decoder) and may
// change the bit depth (lossy JPEG), but it must not drop or invent samples,
// change the planarity, or turn colour into grayscale and back.
func validateFrameInfoCompatibility(source, output codec.FrameInfo) error {
	sourceClass := photometricClass(source.PhotometricInterpretation)
	if outputClass := photometricClass(output.PhotometricInterpretation); sourceClass != outputClass {
		return fmt.Errorf("codec changed the photometric interpretation class from %s (%s) to %s (%s)",
			sourceClass, source.PhotometricInterpretation.Value, outputClass, output.PhotometricInterpretation.Value)
	}
	if source.SamplesPerPixel != output.SamplesPerPixel {
		return fmt.Errorf("codec changed SamplesPerPixel from %d to %d",
			source.SamplesPerPixel, output.SamplesPerPixel)
	}
	if source.SamplesPerPixel > 1 && source.PlanarConfiguration != output.PlanarConfiguration {
		return fmt.Errorf("codec changed PlanarConfiguration from %d to %d",
			source.PlanarConfiguration, output.PlanarConfiguration)
	}
	return nil
}

// validateBitDepthForSyntax enforces the bit-depth limits of the destination
// transfer syntax (e.g. JPEG Baseline is 8-bit, PS3.5 A.4.1).
func validateBitDepthForSyntax(depth pixel.BitDepth, outputTS *transfer.Syntax) error {
	if outputTS == nil {
		return nil
	}
	var maxStored, exactAlloc uint16
	switch outputTS.UID().UID() {
	case "1.2.840.10008.1.2.4.50", // JPEG Baseline (Process 1)
		"1.2.840.10008.1.2.4.100", "1.2.840.10008.1.2.4.101", "1.2.840.10008.1.2.4.102":
		maxStored, exactAlloc = 8, 8
	case "1.2.840.10008.1.2.4.51", // JPEG Extended (Process 2 & 4)
		"1.2.840.10008.1.2.4.57", "1.2.840.10008.1.2.4.70":
		maxStored = 12
	case "1.2.840.10008.1.2.4.80", "1.2.840.10008.1.2.4.81", // JPEG-LS
		"1.2.840.10008.1.2.4.90", "1.2.840.10008.1.2.4.91": // JPEG 2000
		maxStored = 16
	default:
		return nil
	}
	if exactAlloc != 0 && depth.BitsAllocated != exactAlloc {
		return fmt.Errorf("%s requires BitsAllocated=%d, got %d", outputTS.UID().UID(), exactAlloc, depth.BitsAllocated)
	}
	if maxStored != 0 && depth.BitsStored > maxStored {
		return fmt.Errorf("%s supports at most %d bits stored, got %d", outputTS.UID().UID(), maxStored, depth.BitsStored)
	}
	return nil
}

func applyOutputFrameInfo(ds *dataset.Dataset, output codec.FrameInfo) error {
	updates := []struct {
		tag   *tag.Tag
		value uint16
		name  string
	}{
		{tag.Rows, output.Height, "rows"},
		{tag.Columns, output.Width, "columns"},
		{tag.BitsAllocated, output.BitDepth.BitsAllocated, "bits allocated"},
		{tag.BitsStored, output.BitDepth.BitsStored, "bits stored"},
		{tag.HighBit, output.BitDepth.HighBit, "high bit"},
		{tag.SamplesPerPixel, output.SamplesPerPixel, "samples per pixel"},
		{tag.PixelRepresentation, uint16(output.PixelRepresentation), "pixel representation"},
	}
	for _, update := range updates {
		if err := ds.AddOrUpdate(element.NewUnsignedShort(update.tag, []uint16{update.value})); err != nil {
			return fmt.Errorf("update %s: %w", update.name, err)
		}
	}
	// Planar Configuration shall only be present for multi-sample pixels
	// (PS3.3 C.7.6.3.1.3).
	if output.SamplesPerPixel > 1 {
		if err := ds.AddOrUpdate(element.NewUnsignedShort(tag.PlanarConfiguration, []uint16{uint16(output.PlanarConfiguration)})); err != nil {
			return fmt.Errorf("update planar configuration: %w", err)
		}
	} else {
		ds.Remove(tag.PlanarConfiguration)
	}
	if output.PhotometricInterpretation.Value == "" {
		return fmt.Errorf("codec output photometric interpretation is empty")
	}
	if err := ds.AddOrUpdate(element.NewString(tag.PhotometricInterpretation, vr.CS, []string{output.PhotometricInterpretation.Value})); err != nil {
		return fmt.Errorf("update photometric interpretation: %w", err)
	}
	return nil
}

func applyLossyImageCompressionMetadata(
	ctx context.Context,
	ds *dataset.Dataset,
	outputTS *transfer.Syntax,
	inputPixelData, outputPixelData codec.FrameSource,
) error {
	if !outputTS.IsLossy() || outputPixelData.FrameCount() == 0 {
		return nil
	}

	inputBytes, err := pixelDataSize(ctx, inputPixelData)
	if err != nil {
		return fmt.Errorf("measure uncompressed pixel data: %w", err)
	}
	outputBytes, err := pixelDataSize(ctx, outputPixelData)
	if err != nil {
		return fmt.Errorf("measure compressed pixel data: %w", err)
	}
	if inputBytes == 0 || outputBytes == 0 {
		return fmt.Errorf("invalid compression sizes: uncompressed=%d compressed=%d", inputBytes, outputBytes)
	}

	if err := ds.AddOrUpdate(element.NewString(tag.LossyImageCompression, vr.CS, []string{"01"})); err != nil {
		return fmt.Errorf("set lossy image compression: %w", err)
	}
	methods, _ := ds.GetStrings(tag.LossyImageCompressionMethod)
	methods = append(methods, outputTS.LossyCompressionMethod())
	if err := ds.AddOrUpdate(element.NewString(tag.LossyImageCompressionMethod, vr.CS, methods)); err != nil {
		return fmt.Errorf("set lossy image compression method: %w", err)
	}
	ratios, _ := ds.GetStrings(tag.LossyImageCompressionRatio)
	ratios = append(ratios, fmt.Sprintf("%.3f", float64(inputBytes)/float64(outputBytes)))
	if err := ds.AddOrUpdate(element.NewString(tag.LossyImageCompressionRatio, vr.DS, ratios)); err != nil {
		return fmt.Errorf("set lossy image compression ratio: %w", err)
	}
	return nil
}

// frameViewer is implemented by frame sources that lend a frame buffer instead
// of copying it (pkg/imaging/pixeldata.Data).
type frameViewer interface {
	FrameView(int) ([]byte, error)
}

// pixelDataSize returns the summed payload length of every frame, without the
// even-length padding that fragment item encoding adds. Frame sources that
// expose a view are measured in place; copying every frame only to take its
// length would double the transcode's memory traffic.
func pixelDataSize(ctx context.Context, pixelData codec.FrameSource) (int, error) {
	total := 0
	for frame := 0; frame < pixelData.FrameCount(); frame++ {
		length, err := frameLen(ctx, pixelData, frame)
		if err != nil {
			return 0, fmt.Errorf("read frame %d: %w", frame, err)
		}
		total += length
	}
	return total, nil
}

func frameLen(ctx context.Context, pixelData codec.FrameSource, frame int) (int, error) {
	if viewer, ok := pixelData.(frameViewer); ok {
		data, err := viewer.FrameView(frame)
		return len(data), err
	}
	data, err := pixelData.Frame(ctx, frame)
	return len(data), err
}

// buildFragmentSequence creates a fragment sequence from per-frame compressed data,
// populating the Basic Offset Table.
//
// VR Selection according to DICOM standard:
//   - For encapsulated (compressed) pixel data, DICOM Part 5 Section 8.2 specifies
//     that VR should always be OB (Other Byte), regardless of BitsAllocated.
//   - For native (uncompressed) pixel data, VR is selected based on BitsAllocated:
//     OB for <=8 bits, OW for >8 bits.
//
// Parameters:
//   - frames: Per-frame compressed data
//   - bitsAllocated: Bits allocated per pixel
//   - mode: Controls VR selection. Standard mode uses OB; compatibility mode
//     uses OW for multi-byte compressed payloads to interoperate with
//     non-standard writers. The payload remains an opaque byte stream.
func buildFragmentSequence(frames [][]byte, bitsAllocated uint16, mode pixeldata.VRMode) (element.Element, error) {
	if len(frames) == 0 {
		return nil, fmt.Errorf("no frame data provided for fragment sequence")
	}
	if !validPixelDataVRMode(mode) {
		return nil, fmt.Errorf("unsupported Pixel Data write VR mode: %d", mode)
	}

	// Build Basic Offset Table
	// According to DICOM standard, Basic Offset Table should contain at least one offset (0x00000000) for single-frame,
	// and all frame offsets for multi-frame images.
	var offsets []uint32
	var runningOffset uint32
	for i, frame := range frames {
		offsets = append(offsets, runningOffset)

		paddedSize := len(frame)
		if paddedSize%2 != 0 {
			paddedSize++
		}
		if uint64(paddedSize) > uint64(math.MaxUint32-8) {
			return nil, fmt.Errorf("fragment too large to represent in BOT at frame %d", i)
		}
		padded := uint32(paddedSize)
		if runningOffset > math.MaxUint32-8-padded {
			return nil, fmt.Errorf("fragment offset overflow at frame %d", i)
		}
		runningOffset += 8 + padded
	}

	if mode == pixeldata.PixelDataStandard {
		// According to DICOM Part 5 Section 8.2:
		// "If sent in an Encapsulated Format (i.e., other than the Native Format)
		//  the Value Representation OB is used."
		// This is the recommended and standard-compliant mode.
		obf := element.NewOtherByteFragment(tag.PixelData)
		for _, frame := range frames {
			obf.AddFragment(buffer.NewMemory(frame))
		}
		obf.SetOffsetTable(offsets)
		return obf, nil
	}

	// Compatibility mode selects VR based on Bits Allocated. This may be needed
	// to interoperate with non-standard writers such as fo-dicom versions that
	// emit OW for multi-byte encapsulated data. The fragments remain opaque
	// compressed bytes; their contents are never word-swapped.
	if bitsAllocated <= 8 {
		obf := element.NewOtherByteFragment(tag.PixelData)
		for _, frame := range frames {
			obf.AddFragment(buffer.NewMemory(frame))
		}
		obf.SetOffsetTable(offsets)
		return obf, nil
	}

	// BitsAllocated > 8: use OW
	owf := element.NewOtherWordFragment(tag.PixelData)
	for _, frame := range frames {
		owf.AddFragment(buffer.NewMemory(frame))
	}
	owf.SetOffsetTable(offsets)
	return owf, nil
}

// buildFrameInfoFromDataset extracts frame metadata from a dataset.
func (t *Transcoder) buildFrameInfoFromDataset(ds *dataset.Dataset) (codec.FrameInfo, error) {
	// Extract pixel data element to verify it exists
	_, pixelTag, exists := pixelDataElement(ds)
	if !exists {
		return codec.FrameInfo{}, fmt.Errorf("dataset does not contain pixel data")
	}

	// Extract image attributes using dataset accessors
	width := ds.TryGetUInt16(tag.Columns, 0)
	height := ds.TryGetUInt16(tag.Rows, 0)

	bitsAlloc := ds.TryGetUInt16(tag.BitsAllocated, 0)
	// Float Pixel Data and Double Float Pixel Data have a fixed sample width
	// even when Bits Allocated is absent (PS3.3 C.7.6.3.1.3).
	if floatSampleSize := floatPixelDataSampleSize(pixelTag); floatSampleSize != 0 && bitsAlloc < uint16(floatSampleSize)*8 {
		bitsAlloc = uint16(floatSampleSize) * 8
	}
	bitsStored := ds.TryGetUInt16(tag.BitsStored, 0)
	if bitsStored == 0 {
		bitsStored = bitsAlloc
	}

	highBit := ds.TryGetUInt16(tag.HighBit, 0)
	if highBit == 0 && bitsStored > 0 {
		highBit = bitsStored - 1
	}

	samplesPerPixel := ds.TryGetUInt16(tag.SamplesPerPixel, 0)
	if samplesPerPixel == 0 {
		samplesPerPixel = 1
	}

	pixelRep := ds.TryGetUInt16(tag.PixelRepresentation, 0)
	planarConfig := ds.TryGetUInt16(tag.PlanarConfiguration, 0)

	photometric := ds.TryGetString(tag.PhotometricInterpretation)
	if photometric == "" {
		photometric = pixel.Monochrome2.Value
	}

	photometricValue, err := pixel.ParsePhotometricInterpretation(photometric)
	if err != nil {
		return codec.FrameInfo{}, err
	}
	representation := pixel.Representation(pixelRep)
	return codec.FrameInfo{
		Width:                     width,
		Height:                    height,
		BitDepth:                  *pixel.NewBitDepth(bitsAlloc, bitsStored, highBit, representation.IsSigned()),
		SamplesPerPixel:           samplesPerPixel,
		PixelRepresentation:       representation,
		PlanarConfiguration:       pixel.PlanarConfiguration(planarConfig),
		PhotometricInterpretation: *photometricValue,
	}, nil
}

// extractUncompressedFrame extracts a single frame from uncompressed pixel data.
func (t *Transcoder) extractUncompressedFrame(ds *dataset.Dataset, frameIndex int) ([]byte, error) {
	frameInfo, err := t.buildFrameInfoFromDataset(ds)
	if err != nil {
		return nil, err
	}

	// Get frame count
	frameCount := pixeldata.FrameCountFromDataset(ds)

	if frameIndex < 0 || frameIndex >= frameCount {
		return nil, fmt.Errorf("frame index %d out of range (0-%d)",
			frameIndex, frameCount-1)
	}

	// Extract pixel data
	pixelDataElem, _, _ := pixelDataElement(ds)
	var pixelData []byte
	var sourceOrder binary.ByteOrder
	sourceOrderKnown := false
	switch elem := pixelDataElem.(type) {
	case *element.OtherByte:
		pixelData = elem.GetData()
	case *element.OtherWord:
		pixelData = elem.GetData()
		sourceOrder, sourceOrderKnown = element.NumericByteOrder(elem)
	case *element.OtherFloat:
		pixelData = elem.GetData()
		sourceOrder, sourceOrderKnown = element.NumericByteOrder(elem)
	case *element.OtherDouble:
		pixelData = elem.GetData()
		sourceOrder, sourceOrderKnown = element.NumericByteOrder(elem)
	default:
		return nil, fmt.Errorf("unexpected pixel data element type %T", pixelDataElem)
	}

	// Calculate frame size
	frameSize := (&pixeldata.Info{
		Width:                     frameInfo.Width,
		Height:                    frameInfo.Height,
		BitsAllocated:             frameInfo.BitDepth.BitsAllocated,
		SamplesPerPixel:           frameInfo.SamplesPerPixel,
		PhotometricInterpretation: &frameInfo.PhotometricInterpretation,
	}).UncompressedFrameSize()
	if frameInfo.BitDepth.BitsAllocated == 1 {
		return nativeFrameBytes(pixelData, frameIndex, frameCount, frameInfo)
	}
	offset := frameIndex * frameSize

	if offset+frameSize > len(pixelData) {
		return nil, fmt.Errorf("frame data out of bounds")
	}

	// Always copy: the caller gets a frame it owns, like the encapsulated and
	// codec paths, so mutating the returned slice cannot alter the dataset.
	frame := append([]byte(nil), pixelData[offset:offset+frameSize]...)
	if sourceOrderKnown && !isLittleEndian(sourceOrder) {
		// Decoded frames are always little-endian, like those returned by the
		// codec ports.
		swapNativeSamples(frame, frameInfo.BitDepth.BytesAllocated())
	}
	return frame, nil
}

// isLittleEndian reports whether order encodes 0x0102 as 0x02, 0x01.
func isLittleEndian(order binary.ByteOrder) bool {
	probe := []byte{0x01, 0x02}
	return order.Uint16(probe) == binary.LittleEndian.Uint16(probe)
}

// swapNativeSamples reverses the byte order of each sample in place. A 32-bit
// sample spans two OW words and a 64-bit sample four, so the whole sample is
// reversed to preserve its numeric value.
func swapNativeSamples(data []byte, bytesPerSample int) {
	if bytesPerSample <= 1 {
		return
	}
	for offset := 0; offset+bytesPerSample <= len(data); offset += bytesPerSample {
		for i, j := offset, offset+bytesPerSample-1; i < j; i, j = i+1, j-1 {
			data[i], data[j] = data[j], data[i]
		}
	}
}

// nativeFrameBytes extracts one frame from native (uncompressed) Pixel Data.
// 1-bit samples share one continuous LSB-first bit stream across frames
// (PS3.5 8.1.1 / A.2), so their frames are not byte-aligned. The returned frame
// starts its first sample at bit 0.
func nativeFrameBytes(pixelData []byte, frameIndex, frameCount int, info codec.FrameInfo) ([]byte, error) {
	if info.BitDepth.BitsAllocated == 1 {
		samplesPerFrame := int(info.Width) * int(info.Height) * int(info.SamplesPerPixel)
		if samplesPerFrame <= 0 {
			return nil, fmt.Errorf("invalid 1-bit frame size")
		}
		totalSamples := samplesPerFrame * frameCount
		if totalSamples > len(pixelData)*8 {
			return nil, fmt.Errorf("missing native pixel data for frame %d", frameIndex)
		}
		frame := make([]byte, (samplesPerFrame+7)/8)
		for sample := 0; sample < samplesPerFrame; sample++ {
			bit := frameIndex*samplesPerFrame + sample
			if pixelData[bit/8]&(1<<uint(bit%8)) != 0 {
				frame[sample/8] |= 1 << uint(sample%8)
			}
		}
		return frame, nil
	}

	frameSize := (&pixeldata.Info{
		Width:                     info.Width,
		Height:                    info.Height,
		BitsAllocated:             info.BitDepth.BitsAllocated,
		SamplesPerPixel:           info.SamplesPerPixel,
		PhotometricInterpretation: &info.PhotometricInterpretation,
	}).UncompressedFrameSize()
	if frameSize <= 0 {
		return nil, fmt.Errorf("invalid frame size calculated")
	}
	offset := frameIndex * frameSize
	if offset >= len(pixelData) {
		return nil, fmt.Errorf("missing native pixel data for frame %d", frameIndex)
	}
	end := offset + frameSize
	if end > len(pixelData) {
		// A truncated final frame is malformed data, not a shorter frame: report
		// it (like extractUncompressedFrame) instead of transcoding a partial frame.
		return nil, fmt.Errorf("missing native pixel data for frame %d", frameIndex)
	}
	return append([]byte(nil), pixelData[offset:end]...), nil
}

func copyDatasetElements(dst, src *dataset.Dataset) error {
	// The source values were already accepted when they entered the Dataset (the
	// parser reads with automatic validation disabled), so re-validating them
	// here would reject files that parse: a transcoder preserves metadata as-is
	// instead of cleansing it. Explicit Dataset.Validate still reports the value.
	previous := dst.AutoValidate()
	dst.SetAutoValidate(false)
	defer dst.SetAutoValidate(previous)

	for _, elem := range src.Elements() {
		if encapsulated.IsPixelDataMetadataTag(elem.Tag()) {
			continue
		}
		if err := dst.Add(elem); err != nil {
			return fmt.Errorf("copy dataset element %s: %w", elem.Tag(), err)
		}
	}
	return nil
}

func newOutputDataset(source *dataset.Dataset, syntax *transfer.Syntax) *dataset.Dataset {
	result := dataset.NewWithTransferSyntax(syntax)
	result.SetAutoValidate(source.AutoValidate())
	return result
}
