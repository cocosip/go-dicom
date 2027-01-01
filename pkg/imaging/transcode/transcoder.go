// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package transcode

import (
	"context"
	"encoding/binary"
	"fmt"
	"log/slog"
	"time"

	"github.com/cocosip/go-dicom/pkg/dicom/codec"
	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/encapsulated"
	"github.com/cocosip/go-dicom/pkg/dicom/pixel"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/imaging/pixeldata"
	"github.com/cocosip/go-dicom/pkg/io/buffer"
	"github.com/cocosip/go-dicom/pkg/logging"
)

const transcodeLogComponent = "imaging.codec"

// pixelDataElement returns the dataset's pixel data element and its tag.
func pixelDataElement(ds *dataset.Dataset) (element.Element, *tag.Tag, bool) {
	return pixeldata.FindPixelDataElement(ds)
}

func isFloatPixelDataTag(pixelTag *tag.Tag) bool {
	return pixeldata.IsFloatPixelDataTag(pixelTag)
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
	scratchDir         string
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

// WithScratchDir sets the directory for the temporary files a streaming
// transcode uses. An empty value keeps the os.TempDir default.
//
// Streaming writes every transcoded frame to a scratch file before the writer
// streams it into the output, and a deflated source is inflated into a scratch
// file first. Point the directory at a disk with room for the staged output when
// the system temporary directory is too small.
func WithScratchDir(dir string) Option {
	return func(t *Transcoder) {
		t.scratchDir = dir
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

func (t *Transcoder) validatePixelDataReadVR(
	ctx context.Context,
	ds *dataset.Dataset,
	syntax *transfer.Syntax,
) error {
	if !t.pixelDataReadMode.Valid() {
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
	bitsAllocated, err := datasetOptionalUInt16(ds, tag.BitsAllocated)
	if err != nil {
		return err
	}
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
				slog.String("entry_point", "transcode"),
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
	frameInfo, err := pixeldata.FrameInfoFromDataset(ds)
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

	bitsAllocated, err := datasetOptionalUInt16(ds, tag.BitsAllocated)
	if err != nil {
		return nil, err
	}
	floatSampleSize := pixeldata.FloatPixelDataSampleSize(pixelTag)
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
	// OW is a stream of 16-bit words regardless of the native sample width:
	// 16-, 24- and 32-bit integer samples exchange word pairs (PS3.5 6.2,
	// fo-dicom DicomReader/DicomWriter). Float Pixel Data keeps its OF/OD VR and
	// converts whole 32-/64-bit numeric samples instead.
	swapUnit := 2
	if floatSampleSize != 0 {
		swapUnit = floatSampleSize
		outputUsesWords = true
	}
	convertedData := pixelData
	convertedOwned := false
	inputWordsAreBigEndian := inputUsesWords && nativeWordsAreBigEndian(t.inputSyntax)
	if elem, ok := pixelDataElem.(*element.OtherByte); ok && bitsAllocated > 8 {
		inputWordsAreBigEndian = !isLittleEndian(nativeOBByteOrder(elem, t.inputSyntax))
	}
	outputWordsAreBigEndian := outputUsesWords && nativeWordsAreBigEndian(t.outputSyntax)
	if floatSampleSize == 0 && (inputUsesWords || outputUsesWords) {
		var err error
		convertedData, convertedOwned, err = prepareNativeIntegerTranscodeData(
			ds, bitsAllocated, convertedData, inputWordsAreBigEndian, outputUsesWords,
		)
		if err != nil {
			return nil, err
		}
	}
	if floatSampleSize != 0 && inputWordsAreBigEndian != outputWordsAreBigEndian && len(convertedData)%swapUnit != 0 {
		return nil, fmt.Errorf("pixel data length is not aligned to %d-byte samples", swapUnit)
	}
	// Only copy when the byte order actually changes; the output dataset shares
	// non-pixel elements with the input, so sharing unchanged pixel data too
	// keeps a full-size allocation out of every same-endian transcode.
	if inputWordsAreBigEndian != outputWordsAreBigEndian {
		convertedData = copyAndSwapSamples(convertedData, convertedOwned, swapUnit)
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

func oddOWPadAllowed(bitsAllocated uint16) bool {
	return bitsAllocated == 1 || bitsAllocated == 8 || bitsAllocated == 24
}

func prepareNativeIntegerTranscodeData(
	ds *dataset.Dataset,
	bitsAllocated uint16,
	data []byte,
	inputBigEndian, outputUsesWords bool,
) ([]byte, bool, error) {
	if err := validateNativeIntegerPixelData(ds, bitsAllocated, data, inputBigEndian); err != nil {
		return nil, false, err
	}
	if !outputUsesWords || len(data)%2 == 0 {
		return data, false, nil
	}
	if !oddOWPadAllowed(bitsAllocated) {
		return nil, false, fmt.Errorf("native OW Pixel Data length %d cannot be padded for Bits Allocated %d",
			len(data), bitsAllocated)
	}
	// OW is word ordered across the whole stream and its value length must be
	// even, so pad the logical byte stream exactly once. This covers subword and
	// odd 24-bit sample streams, not whole OF/OD samples.
	padded := make([]byte, len(data)+1)
	copy(padded, data)
	return padded, true, nil
}

// validateNativeIntegerPixelData rejects partial native integer samples before
// any byte-order conversion. A single even-length padding byte is permitted
// only for odd-size logical streams of 1-, 8-, and 24-bit data (PS3.5 7.1.1).
func validateNativeIntegerPixelData(ds *dataset.Dataset, bitsAllocated uint16, data []byte, inputBigEndian bool) error {
	expected, expectedKnown := expectedNativeIntegerSize(ds, bitsAllocated)
	if expectedKnown {
		switch {
		case len(data) == expected:
			return nil
		case len(data) == expected+1 && expected%2 == 1 && oddOWPadAllowed(bitsAllocated):
			if pad := owPaddingByte(data, inputBigEndian); pad != 0 {
				return fmt.Errorf("native OW Pixel Data padding byte is %#02x, want 0x00", pad)
			}
			return nil
		default:
			if expected%2 == 1 && oddOWPadAllowed(bitsAllocated) {
				return fmt.Errorf("native Pixel Data has %d bytes, expected %d or %d (one even-length padding byte)",
					len(data), expected, expected+1)
			}
			return fmt.Errorf("native Pixel Data has %d bytes, expected %d", len(data), expected)
		}
	}

	switch bitsAllocated {
	case 16:
		if len(data)%2 != 0 {
			return fmt.Errorf("native Pixel Data length %d is not aligned to 2-byte samples", len(data))
		}
	case 24:
		if len(data)%3 == 0 {
			return nil
		}
		if len(data)%6 == 4 {
			if pad := owPaddingByte(data, inputBigEndian); pad != 0 {
				return fmt.Errorf("native OW Pixel Data padding byte is %#02x, want 0x00", pad)
			}
			return nil
		}
		return fmt.Errorf("native Pixel Data length %d is not aligned to 3-byte samples", len(data))
	case 32:
		if len(data)%4 != 0 {
			return fmt.Errorf("native Pixel Data length %d is not aligned to 4-byte samples", len(data))
		}
	case 0:
		return nil
	default:
		if sampleBytes := int(bitsAllocated) / 8; sampleBytes > 1 && len(data)%sampleBytes != 0 {
			return fmt.Errorf("native Pixel Data length %d is not aligned to %d-byte samples", len(data), sampleBytes)
		}
	}
	return nil
}

func expectedNativeIntegerSize(ds *dataset.Dataset, bitsAllocated uint16) (int, bool) {
	if ds == nil || bitsAllocated == 0 {
		return 0, false
	}
	frameInfo, err := pixeldata.FrameInfoFromDataset(ds)
	if err != nil || frameInfo.Width <= 0 || frameInfo.Height <= 0 || frameInfo.SamplesPerPixel <= 0 {
		return 0, false
	}
	frames := pixeldata.FrameCountFromDataset(ds)
	if frames < 1 {
		frames = 1
	}
	if bitsAllocated == 1 {
		samples := int(frameInfo.Width) * int(frameInfo.Height) * int(frameInfo.SamplesPerPixel) * frames
		return (samples + 7) / 8, true
	}
	frameSize := (&pixeldata.Info{
		Width:                     frameInfo.Width,
		Height:                    frameInfo.Height,
		NumberOfFrames:            1,
		BitsAllocated:             bitsAllocated,
		BitsStored:                bitsAllocated,
		HighBit:                   bitsAllocated - 1,
		SamplesPerPixel:           frameInfo.SamplesPerPixel,
		PixelRepresentation:       frameInfo.PixelRepresentation,
		PhotometricInterpretation: &frameInfo.PhotometricInterpretation,
	}).UncompressedFrameSize()
	if frameSize <= 0 {
		return 0, false
	}
	return frameSize * frames, true
}

// owPaddingByte returns the logical trailing pad byte for an even-length
// little- or big-endian OW stream. In big-endian word order the logical last
// byte is stored in the second-to-last physical position.
func owPaddingByte(data []byte, bigEndian bool) byte {
	if len(data) == 0 {
		return 0
	}
	if bigEndian && len(data)%2 == 0 {
		return data[len(data)-2]
	}
	return data[len(data)-1]
}

// datasetOptionalUInt16 reads a uint16 dataset attribute when present. An
// absent element keeps the legacy zero default, while a present element that
// is not a readable UnsignedShort is an error instead of a silent zero.
func datasetOptionalUInt16(ds *dataset.Dataset, t *tag.Tag) (uint16, error) {
	if !ds.Contains(t) {
		return 0, nil
	}
	value, err := ds.GetUInt16(t, 0)
	if err != nil {
		return 0, fmt.Errorf("invalid %s tag: %w", t, err)
	}
	return value, nil
}

// copyAndSwapSamples copies data when it is still shared with the input, then
// reverses each sample's bytes in place.
func copyAndSwapSamples(data []byte, owned bool, sampleSize int) []byte {
	if !owned {
		data = append([]byte(nil), data...)
	}
	swapNativeSamples(data, sampleSize)
	return data
}

// nativeOBByteOrder returns the byte order of a mistagged native OB stream
// with Bits Allocated above 8: the order established on the element when it
// is known, otherwise the input transfer syntax pixel data order.
func nativeOBByteOrder(elem *element.OtherByte, syntax *transfer.Syntax) binary.ByteOrder {
	if order, known := element.NumericByteOrder(elem); known {
		return order
	}
	return syntax.PixelDataByteOrder()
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
	frameInfo, err := pixeldata.FrameInfoFromDataset(ds)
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
	var pixelElement element.Element
	if outputInfo.BitDepth.BitsAllocated <= 8 {
		pixelElement = element.NewOtherByte(tag.PixelData, uncompressedData)
	} else {
		pixelElement = element.NewOtherWord(tag.PixelData, uncompressedData)
	}
	// Codec output frames are native little-endian samples. Establish that
	// order explicitly so a writer targeting Big Endian swaps the words instead
	// of treating the buffer as already ordered for the destination syntax.
	element.SetByteOrder(pixelElement, binary.LittleEndian)
	if err := newDS.Add(pixelElement); err != nil {
		return nil, fmt.Errorf("add decoded pixel data: %w", err)
	}
	if err := validateOutputFrameInfo(outputInfo, outputSyntax); err != nil {
		return nil, err
	}
	if err := applyOutputFrameInfo(newDS, outputInfo); err != nil {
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
	frameInfo, err := pixeldata.FrameInfoFromDataset(sourceDS)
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
		frameData, err := nativeFrameBytes(buffer.NewMemory(pixelData), i, frameCount, frameInfo, false)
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

	outputInfo := newPixelData.FrameInfo()
	fragSeq, err := pixeldata.FragmentSequence(frameFragments, outputInfo.BitDepth.BitsAllocated, t.pixelDataWriteMode)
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
	if err := validateOutputFrameInfo(outputInfo, outputTS); err != nil {
		return nil, err
	}
	if err := applyOutputFrameInfo(newDS, outputInfo); err != nil {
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
// transfer syntax (e.g. JPEG Baseline is 8-bit, PS3.5 Table 8.2.1-1; lossless
// JPEG carries 1-16 stored bits, PS3.5 Table 8.2.1-2).
func validateBitDepthForSyntax(depth pixel.BitDepth, outputTS *transfer.Syntax) error {
	if outputTS == nil {
		return nil
	}
	var maxStored, exactAlloc uint16
	switch outputTS.UID().UID() {
	case "1.2.840.10008.1.2.4.50", // JPEG Baseline (Process 1)
		"1.2.840.10008.1.2.4.100", "1.2.840.10008.1.2.4.101", "1.2.840.10008.1.2.4.102":
		maxStored, exactAlloc = 8, 8
	case "1.2.840.10008.1.2.4.51": // JPEG Extended (Process 2 & 4)
		// PS3.5 Table 8.2.1-1: 8 bits, or 12 bits stored in 16 allocated.
		maxStored = 12
	case "1.2.840.10008.1.2.4.57", "1.2.840.10008.1.2.4.70": // JPEG Lossless (Process 14 / 14 SV1)
		// PS3.5 Table 8.2.1-2: lossless JPEG is not limited to 12 bits.
		maxStored = 16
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
	return applyLossyMetadataForSizes(ds, outputTS, int64(inputBytes), int64(outputBytes))
}

// applyLossyMetadataForSizes records the compression metadata from the measured
// payload sizes, so a streaming transcode that never holds the whole image can
// write the same attributes.
func applyLossyMetadataForSizes(ds *dataset.Dataset, outputTS *transfer.Syntax, inputBytes, outputBytes int64) error {
	if !outputTS.IsLossy() {
		return nil
	}
	if inputBytes == 0 || outputBytes == 0 {
		return fmt.Errorf("invalid compression sizes: uncompressed=%d compressed=%d", inputBytes, outputBytes)
	}

	if err := ds.AddOrUpdate(element.NewString(tag.LossyImageCompression, vr.CS, []string{"01"})); err != nil {
		return fmt.Errorf("set lossy image compression: %w", err)
	}
	methods, _ := ds.GetStrings(tag.LossyImageCompressionMethod)
	newMethod := outputTS.LossyCompressionMethod()
	// Every lossy encode is a new successive compression step (PS3.3
	// C.7.6.1.1.5), even when it uses the same method as the previous step, so
	// Method and Ratio always append one value per stage in matching order.
	methods = append(methods, newMethod)
	if err := ds.AddOrUpdate(element.NewString(tag.LossyImageCompressionMethod, vr.CS, methods)); err != nil {
		return fmt.Errorf("set lossy image compression method: %w", err)
	}
	ratios, _ := ds.GetStrings(tag.LossyImageCompressionRatio)
	newRatio := fmt.Sprintf("%.3f", float64(inputBytes)/float64(outputBytes))
	ratios = append(ratios, newRatio)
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

// extractUncompressedFrame extracts a single frame from uncompressed pixel data.
func (t *Transcoder) extractUncompressedFrame(ds *dataset.Dataset, frameIndex int) ([]byte, error) {
	frameInfo, err := pixeldata.FrameInfoFromDataset(ds)
	if err != nil {
		return nil, err
	}

	frameCount := pixeldata.FrameCountFromDataset(ds)
	return t.extractUncompressedFrameWithMetadata(ds, frameIndex, frameInfo, frameCount)
}

// extractUncompressedFrameWithMetadata extracts one native frame using frame
// metadata the caller already parsed. The streaming transcoder caches both
// values once per source, so it does not re-read the dataset attributes for
// every frame.
func (t *Transcoder) extractUncompressedFrameWithMetadata(
	ds *dataset.Dataset,
	frameIndex int,
	frameInfo codec.FrameInfo,
	frameCount int,
) ([]byte, error) {
	if frameIndex < 0 || frameIndex >= frameCount {
		return nil, fmt.Errorf("frame index %d out of range (0-%d)",
			frameIndex, frameCount-1)
	}

	// Extract pixel data
	pixelDataElem, _, _ := pixelDataElement(ds)
	var pixels buffer.ByteBuffer
	var sourceOrder binary.ByteOrder
	sourceOrderKnown := false
	swapWordOrder := false
	switch elem := pixelDataElem.(type) {
	case *element.OtherByte:
		pixels = elem.Buffer()
		if frameInfo.BitDepth.BitsAllocated > 8 {
			sourceOrder = nativeOBByteOrder(elem, t.inputSyntax)
			sourceOrderKnown = true
			swapWordOrder = !isLittleEndian(sourceOrder)
		}
	case *element.OtherWord:
		pixels = elem.Buffer()
		sourceOrder, sourceOrderKnown = element.NumericByteOrder(elem)
		// OW is a stream of 16-bit words for every native integer width. A
		// big-endian source must be swapped before frames are sliced so an odd
		// 24-bit frame can include the byte at the far side of its final word.
		swapWordOrder = sourceOrderKnown && !isLittleEndian(sourceOrder)
	case *element.OtherFloat:
		pixels = elem.Buffer()
		sourceOrder, sourceOrderKnown = element.NumericByteOrder(elem)
	case *element.OtherDouble:
		pixels = elem.Buffer()
		sourceOrder, sourceOrderKnown = element.NumericByteOrder(elem)
	default:
		return nil, fmt.Errorf("unexpected pixel data element type %T", pixelDataElem)
	}
	if pixels == nil || pixels.Size() == 0 {
		return nil, fmt.Errorf("pixel data is empty")
	}

	// Read only this frame's range: for a file-backed (large, lazy) Pixel Data the
	// whole element is never pulled into memory. The caller gets a frame it owns,
	// like the encapsulated and codec paths, so mutating it cannot alter the dataset.
	frame, err := nativeFrameBytes(pixels, frameIndex, frameCount, frameInfo, swapWordOrder)
	if err != nil {
		return nil, err
	}
	if _, isWord := pixelDataElem.(*element.OtherWord); isWord &&
		frameInfo.BitDepth.BitsAllocated >= 24 &&
		uncompressedFrameSize(frameInfo)%2 == 1 &&
		len(frame) == uncompressedFrameSize(frameInfo)+1 && frame[len(frame)-1] == 0 {
		// A word-based OW value has even length; for an odd-size 24-bit frame
		// that extra byte is the DICOM pad, not sample data.
		frame = frame[:len(frame)-1]
	}
	if sourceOrderKnown && !isLittleEndian(sourceOrder) && !swapWordOrder {
		// Decoded frames are always little-endian, like those returned by the
		// codec ports. Native OW is exchanged in 16-bit words, including
		// 24- and 32-bit samples; float pixel data uses its numeric width.
		_, pixelTag, _ := pixelDataElement(ds)
		swapUnit := 2
		if isFloatPixelDataTag(pixelTag) {
			swapUnit = frameInfo.BitDepth.BytesAllocated()
		}
		swapNativeSamples(frame, swapUnit)
	}
	return frame, nil
}

// isLittleEndian reports whether order encodes 0x0102 as 0x02, 0x01.
func isLittleEndian(order binary.ByteOrder) bool {
	return order.Uint16(byteOrderProbe[:]) == binary.LittleEndian.Uint16(byteOrderProbe[:])
}

// swapNativeSamples reverses the byte order of each group in place. Native OW
// passes 2 so every 16-bit word is exchanged; float OF/OD and 64-bit float
// paths pass their whole numeric sample width.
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
// starts its first sample at bit 0. When swapWords is set, the stream is a
// big-endian word-ordered OW stream: the enclosing aligned words are read,
// swapped and only then sliced to the requested logical range.
func nativeFrameBytes(pixels buffer.ByteBuffer, frameIndex, frameCount int, info codec.FrameInfo, swapWords bool) ([]byte, error) {
	if info.BitDepth.BitsAllocated == 1 {
		samplesPerFrame := int(info.Width) * int(info.Height) * int(info.SamplesPerPixel)
		if samplesPerFrame <= 0 {
			return nil, fmt.Errorf("invalid 1-bit frame size")
		}
		if samplesPerFrame*frameCount > int(pixels.Size())*8 {
			return nil, fmt.Errorf("missing native pixel data for frame %d", frameIndex)
		}
		// Only the bytes holding this frame's bits are read: frames share one
		// continuous bit stream, so the request is not byte aligned.
		firstBit := frameIndex * samplesPerFrame
		startByte := firstBit / 8
		endByte := (firstBit + samplesPerFrame + 7) / 8
		chunk, err := logicalPixelRange(pixels, startByte, endByte, swapWords)
		if err != nil {
			return nil, err
		}
		frame := make([]byte, (samplesPerFrame+7)/8)
		for sample := 0; sample < samplesPerFrame; sample++ {
			bit := firstBit + sample
			if chunk[bit/8-startByte]&(1<<uint(bit%8)) != 0 {
				frame[sample/8] |= 1 << uint(sample%8)
			}
		}
		return frame, nil
	}

	frameSize := uncompressedFrameSize(info)
	if frameSize <= 0 {
		return nil, fmt.Errorf("invalid frame size calculated")
	}
	offset := frameIndex * frameSize
	if offset >= int(pixels.Size()) {
		return nil, fmt.Errorf("missing native pixel data for frame %d", frameIndex)
	}
	end := offset + frameSize
	if end > int(pixels.Size()) {
		// A truncated final frame is malformed data, not a shorter frame: report
		// it (like extractUncompressedFrame) instead of transcoding a partial frame.
		return nil, fmt.Errorf("missing native pixel data for frame %d", frameIndex)
	}
	frame, err := logicalPixelRange(pixels, offset, end, swapWords)
	if err != nil {
		return nil, err
	}
	return frame, nil
}

// logicalPixelRange reads the bytes [start, end) of the logical native pixel
// stream. For a big-endian word-ordered OW subword stream the words span the
// whole pixel stream, so the enclosing even-aligned range is read and its
// adjacent bytes are swapped before slicing to the logical range.
func logicalPixelRange(pixels buffer.ByteBuffer, start, end int, swapWords bool) ([]byte, error) {
	if !swapWords {
		data := make([]byte, end-start)
		if err := pixels.GetByteRange(uint32(start), uint32(len(data)), data); err != nil { //nolint:gosec // offsets fit the buffer size
			return nil, err
		}
		return data, nil
	}
	readStart := start &^ 1
	readEnd := (end + 1) &^ 1
	if size := int(pixels.Size()); readEnd > size {
		readEnd = size
	}
	chunk := make([]byte, readEnd-readStart)
	if err := pixels.GetByteRange(uint32(readStart), uint32(len(chunk)), chunk); err != nil { //nolint:gosec // offsets fit the buffer size
		return nil, err
	}
	for i := 0; i+1 < len(chunk); i += 2 {
		chunk[i], chunk[i+1] = chunk[i+1], chunk[i]
	}
	from, to := start-readStart, end-readStart
	return chunk[from:to:to], nil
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
