// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package colorconv

import (
	"encoding/binary"
	"fmt"
	"math"

	"github.com/cocosip/go-dicom/pkg/dicom/pixel"
)

const photometricYBRICT = "YBR_ICT"

// RGBToYBRFull converts RGB to YBR_FULL color space
// Y = +0.299*R + 0.587*G + 0.114*B
// Cb = -0.168736*R - 0.331264*G + 0.5*B + 128
// Cr = +0.5*R - 0.418688*G - 0.081312*B + 128
func RGBToYBRFull(r, g, b uint8) (y, cb, cr uint8) {
	rf, gf, bf := float64(r), float64(g), float64(b)

	yf := 0.299*rf + 0.587*gf + 0.114*bf
	cbf := -0.168736*rf - 0.331264*gf + 0.5*bf + 128
	crf := 0.5*rf - 0.418688*gf - 0.081312*bf + 128

	y = clampUint8(yf)
	cb = clampUint8(cbf)
	cr = clampUint8(crf)
	return
}

// YBRFullToRGB converts YBR_FULL to RGB color space
// R = Y + 1.402 * (Cr - 128)
// G = Y - 0.344136 * (Cb - 128) - 0.714136 * (Cr - 128)
// B = Y + 1.772 * (Cb - 128)
func YBRFullToRGB(y, cb, cr uint8) (r, g, b uint8) {
	yf, cbf, crf := float64(y), float64(cb), float64(cr)

	cbShift := cbf - 128
	crShift := crf - 128

	rf := yf + 1.402*crShift
	gf := yf - 0.344136*cbShift - 0.714136*crShift
	bf := yf + 1.772*cbShift

	r = clampUint8(rf)
	g = clampUint8(gf)
	b = clampUint8(bf)
	return
}

// RGBToYBRFull422 converts RGB to YBR_FULL_422 color space (4:2:2 subsampling)
// Same conversion as YBR_FULL but with horizontal chroma subsampling
func RGBToYBRFull422(r1, g1, b1, r2, g2, b2 uint8) (y1, y2, cb, cr uint8) {
	// Convert both pixels to YCbCr
	y1Val, cb1, cr1 := RGBToYBRFull(r1, g1, b1)
	y2Val, cb2, cr2 := RGBToYBRFull(r2, g2, b2)

	// Average the chroma values
	y1 = y1Val
	y2 = y2Val
	cb = uint8((int(cb1) + int(cb2)) / 2) // #nosec G115 -- averaging stays in uint8 range
	cr = uint8((int(cr1) + int(cr2)) / 2) // #nosec G115 -- averaging stays in uint8 range
	return
}

// YBRFull422ToRGB converts YBR_FULL_422 to RGB (4:2:2 subsampling)
// Both pixels share the same Cb and Cr values
func YBRFull422ToRGB(y1, y2, cb, cr uint8) (r1, g1, b1, r2, g2, b2 uint8) {
	r1, g1, b1 = YBRFullToRGB(y1, cb, cr)
	r2, g2, b2 = YBRFullToRGB(y2, cb, cr)
	return
}

// RGBToYBRPartial422 converts RGB to YBR_PARTIAL_422
// This uses the BT.601 limited range encoding
// Y' = 0.2568*R + 0.5041*G + 0.0979*B + 16
// Cb = -0.1482*R - 0.2910*G + 0.4392*B + 128
// Cr = 0.4392*R - 0.3678*G - 0.0714*B + 128
func RGBToYBRPartial422(r, g, b uint8) (y, cb, cr uint8) {
	rf, gf, bf := float64(r), float64(g), float64(b)

	yf := 0.2568*rf + 0.5041*gf + 0.0979*bf + 16
	cbf := -0.1482*rf - 0.2910*gf + 0.4392*bf + 128
	crf := 0.4392*rf - 0.3678*gf - 0.0714*bf + 128

	y = clampUint8(yf)
	cb = clampUint8(cbf)
	cr = clampUint8(crf)
	return
}

// YBRPartial422ToRGB converts YBR_PARTIAL_422 to RGB
// This uses the BT.601 limited range decoding
// R = 1.1644*(Y' - 16) + 1.5960*(Cr - 128)
// G = 1.1644*(Y' - 16) - 0.3918*(Cb - 128) - 0.8130*(Cr - 128)
// B = 1.1644*(Y' - 16) + 2.0172*(Cb - 128)
func YBRPartial422ToRGB(y, cb, cr uint8) (r, g, b uint8) {
	yf, cbf, crf := float64(y), float64(cb), float64(cr)

	yShift := yf - 16
	cbShift := cbf - 128
	crShift := crf - 128

	rf := 1.1644*yShift + 1.5960*crShift
	gf := 1.1644*yShift - 0.3918*cbShift - 0.8130*crShift
	bf := 1.1644*yShift + 2.0172*cbShift

	r = clampUint8(rf)
	g = clampUint8(gf)
	b = clampUint8(bf)
	return
}

// RGBToYBRICT converts RGB to YBR_ICT, the irreversible JPEG 2000 color
// transform (PS3.3 C.7.6.3.1.3):
// Y = +0.299*R + 0.587*G + 0.114*B
// Cb = -0.1687*R - 0.3313*G + 0.5*B
// Cr = +0.5*R - 0.4187*G - 0.0813*B
// The chroma components are centered on zero.
func RGBToYBRICT(r, g, b uint8) (y, cb, cr int16) {
	rf, gf, bf := float64(r), float64(g), float64(b)

	y = int16(math.Round(0.299*rf + 0.587*gf + 0.114*bf))
	cb = int16(math.Round(-0.1687*rf - 0.3313*gf + 0.5*bf))
	cr = int16(math.Round(0.5*rf - 0.4187*gf - 0.0813*bf))
	return
}

// YBRICTToRGB converts YBR_ICT to RGB using the inverse irreversible transform
// (PS3.3 C.7.6.3.1.3):
// R = Y + 1.402*Cr
// G = Y - 0.344136*Cb - 0.714136*Cr
// B = Y + 1.772*Cb
func YBRICTToRGB(y, cb, cr int16) (r, g, b uint8) {
	yf, cbf, crf := float64(y), float64(cb), float64(cr)

	rf := yf + 1.402*crf
	gf := yf - 0.344136*cbf - 0.714136*crf
	bf := yf + 1.772*cbf

	r = clampUint8(rf)
	g = clampUint8(gf)
	b = clampUint8(bf)
	return
}

// RGBToYBRRCT converts RGB to YBR_RCT (Reversible Color Transform, used in JPEG 2000 lossless)
// Y = ⌊(R + 2*G + B) / 4⌋
// Cb = B - G
// Cr = R - G
func RGBToYBRRCT(r, g, b uint8) (y, cb, cr int16) {
	ri, gi, bi := int16(r), int16(g), int16(b)

	y = (ri + 2*gi + bi) >> 2 // Floor division by 4
	cb = bi - gi
	cr = ri - gi
	return
}

// YBRRCTToRGB converts YBR_RCT to RGB
// G = Y - ⌊(Cb + Cr) / 4⌋
// R = Cr + G
// B = Cb + G
func YBRRCTToRGB(y, cb, cr int16) (r, g, b uint8) {
	g16 := y - ((cb + cr) >> 2)
	r16 := cr + g16
	b16 := cb + g16

	r = clampUint8(float64(r16))
	g = clampUint8(float64(g16))
	b = clampUint8(float64(b16))
	return
}

// ConvertToRGB converts 8-bit pixel data from various color spaces to RGB.
// photometric specifies the source color space
// planarConfig indicates if color channels are interleaved (0) or planar (1)
func ConvertToRGB(data []byte, width, height int, photometric pixel.PhotometricInterpretation, planarConfig pixel.PlanarConfiguration) ([]byte, error) {
	return ConvertToRGBWithBytesPerSample(data, width, height, photometric, planarConfig, 1)
}

// ConvertToRGBWithBytesPerSample converts pixel data with 1- or 2-byte samples
// into 8-bit interleaved RGB. The result is always width*height*3 bytes.
//
// Two-byte samples are treated as the full 16-bit range and reduced to 8-bit by
// keeping the high byte (the low byte is dropped, which is equivalent to v>>8).
// Supported 8-bit YBR conversions reject 16-bit input. Use
// ConvertToRGBWithBitDepth when the samples declare a narrower stored width.
func ConvertToRGBWithBytesPerSample(data []byte, width, height int, photometric pixel.PhotometricInterpretation, planarConfig pixel.PlanarConfiguration, bytesPerSample int) ([]byte, error) {
	return convertToRGB(data, width, height, photometric, planarConfig, bytesPerSample, bytesPerSample*8, bytesPerSample*8-1)
}

// ConvertToRGBWithBitDepth converts color pixel data into 8-bit interleaved RGB,
// honoring BitsStored and HighBit for 16-bit samples. Stored values are shifted
// down to the 8-bit display range instead of blindly keeping the high byte.
func ConvertToRGBWithBitDepth(data []byte, width, height int, photometric pixel.PhotometricInterpretation, planarConfig pixel.PlanarConfiguration, bitsAllocated, bitsStored, highBit int) ([]byte, error) {
	bytesPerSample := (bitsAllocated + 7) / 8
	return convertToRGB(data, width, height, photometric, planarConfig, bytesPerSample, bitsStored, highBit)
}

func convertToRGB(data []byte, width, height int, photometric pixel.PhotometricInterpretation, planarConfig pixel.PlanarConfiguration, bytesPerSample, bitsStored, highBit int) ([]byte, error) {
	if width <= 0 || height <= 0 {
		return nil, fmt.Errorf("image dimensions must be positive, got %dx%d", width, height)
	}
	if bytesPerSample != 1 && bytesPerSample != 2 {
		return nil, fmt.Errorf("unsupported BytesAllocated=%d for RGB conversion", bytesPerSample)
	}
	expectedLength := width * height * 3 * bytesPerSample

	value := photometric.Value
	if parsed, err := pixel.ParsePhotometricInterpretation(value); err == nil {
		value = parsed.Value
	}
	switch value {
	case "RGB":
		if len(data) < expectedLength {
			return nil, fmt.Errorf("RGB: data length %d, need at least %d for %dx%d", len(data), expectedLength, width, height)
		}
		data = data[:expectedLength]
		if planarConfig == pixel.PlanarPlanar {
			interleaved, err := PlanarToInterleaved(data, 3, bytesPerSample)
			if err != nil {
				return nil, err
			}
			data = interleaved
		} else if planarConfig != pixel.InterleavedPlanar {
			return nil, fmt.Errorf("RGB has invalid planar configuration %d", planarConfig)
		}
		return toRGB8(data, bytesPerSample, bitsStored, highBit), nil

	case "YBR_FULL":
		if bytesPerSample != 1 {
			return nil, fmt.Errorf("YBR_FULL conversion supports 8-bit samples only")
		}
		expectedLength := width * height * 3
		if len(data) != expectedLength {
			return nil, fmt.Errorf("YBR_FULL: data length %d, want %d for %dx%d", len(data), expectedLength, width, height)
		}
		if planarConfig == pixel.PlanarPlanar {
			interleaved, err := PlanarToInterleaved(data, 3, 1)
			if err != nil {
				return nil, err
			}
			data = interleaved
		}
		return ConvertYBRFullToRGB(data)

	case "YBR_FULL_422":
		if planarConfig != pixel.InterleavedPlanar {
			return nil, fmt.Errorf("YBR_FULL_422 requires interleaved planar configuration")
		}
		result, err := ConvertYBRFull422ToRGB(data, width)
		if err != nil {
			return nil, err
		}
		if len(result) != width*height*3 {
			return nil, fmt.Errorf("YBR_FULL_422: decoded length %d, want %d for %dx%d", len(result), width*height*3, width, height)
		}
		return result, nil

	case "YBR_PARTIAL_422":
		if planarConfig != pixel.InterleavedPlanar {
			return nil, fmt.Errorf("YBR_PARTIAL_422 requires interleaved planar configuration")
		}
		result, err := ConvertYBRPartial422ToRGB(data, width)
		if err != nil {
			return nil, err
		}
		if len(result) != width*height*3 {
			return nil, fmt.Errorf("YBR_PARTIAL_422: decoded length %d, want %d for %dx%d", len(result), width*height*3, width, height)
		}
		return result, nil

	case "YBR_PARTIAL_420", photometricYBRICT, "YBR_RCT":
		return convertYBRSpecialToRGB(
			value, data, width, height, planarConfig, bytesPerSample, bitsStored, highBit,
		)

	case "HSV", "CMYK":
		return nil, fmt.Errorf("%s conversion to RGB is not implemented", value)

	default:
		return nil, fmt.Errorf("unsupported photometric interpretation %q for RGB conversion", photometric.Value)
	}
}

// convertYBRSpecialToRGB handles the JPEG 2000 / 4:2:0 YBR photometric
// interpretations that need a dedicated conversion path.
func convertYBRSpecialToRGB(
	value string,
	data []byte,
	width, height int,
	planarConfig pixel.PlanarConfiguration,
	bytesPerSample, bitsStored, highBit int,
) ([]byte, error) {
	switch value {
	case "YBR_PARTIAL_420":
		if bytesPerSample != 1 {
			return nil, fmt.Errorf("YBR_PARTIAL_420 conversion supports 8-bit samples only")
		}
		if planarConfig != pixel.InterleavedPlanar {
			return nil, fmt.Errorf("YBR_PARTIAL_420 requires interleaved planar configuration")
		}
		result, err := ConvertYBRPartial420ToRGB(data, width, height)
		if err != nil {
			return nil, err
		}
		if len(result) != width*height*3 {
			return nil, fmt.Errorf("YBR_PARTIAL_420: decoded length %d, want %d for %dx%d", len(result), width*height*3, width, height)
		}
		return result, nil
	case photometricYBRICT, "YBR_RCT":
		if planarConfig != pixel.InterleavedPlanar {
			return nil, fmt.Errorf("%s requires interleaved planar configuration", value)
		}
		expectedLength := width * height * 3 * bytesPerSample
		if len(data) < expectedLength {
			return nil, fmt.Errorf("%s: data length %d, need at least %d for %dx%d",
				value, len(data), expectedLength, width, height)
		}
		data = data[:expectedLength]
		result := convertYBRToRGB8(value, data, width*height, bytesPerSample, bitsStored, highBit)
		if len(result) != width*height*3 {
			return nil, fmt.Errorf("%s: decoded length %d, want %d for %dx%d",
				value, len(result), width*height*3, width, height)
		}
		return result, nil
	default:
		return nil, fmt.Errorf("unsupported YBR photometric interpretation %q", value)
	}
}

// toRGB8 reduces interleaved color samples of the given byte width to 8-bit.
// The stored value is extracted using BitsStored/HighBit (PS3.5 8.1.1) and
// scaled to the 8-bit range instead of assuming a full-width sample whose high
// byte is the approximation.
func toRGB8(data []byte, bytesPerSample, bitsStored, highBit int) []byte {
	bitsStored, shift, mask := storedBitLayout(bytesPerSample, bitsStored, highBit)
	if bytesPerSample == 1 && bitsStored == 8 {
		return data
	}
	scale := bitsStored - 8
	result := make([]byte, len(data)/bytesPerSample)
	for i, j := 0, 0; i+bytesPerSample <= len(data); i, j = i+bytesPerSample, j+1 {
		stored := readStoredSample(data[i:], bytesPerSample, shift, mask)
		if scale >= 0 {
			result[j] = byte(stored >> uint(scale))
		} else {
			result[j] = byte(stored << uint(-scale))
		}
	}
	return result
}

// storedBitLayout validates and normalizes the stored-bit range described by
// BitsStored and HighBit (PS3.5 8.1.1), returning the shift needed to
// right-justify the stored value and the mask selecting its bits.
func storedBitLayout(bytesPerSample, bitsStored, highBit int) (int, uint, uint16) {
	widthBits := bytesPerSample * 8
	if bitsStored <= 0 || bitsStored > widthBits {
		bitsStored = widthBits
	}
	if highBit+1 < bitsStored || highBit >= widthBits {
		highBit = bitsStored - 1
	}
	shift := uint(highBit + 1 - bitsStored)
	mask := uint16(uint32(1)<<uint(bitsStored) - 1)
	return bitsStored, shift, mask
}

func readStoredSample(data []byte, bytesPerSample int, shift uint, mask uint16) uint16 {
	var raw uint16
	if bytesPerSample == 1 {
		raw = uint16(data[0])
	} else {
		raw = binary.LittleEndian.Uint16(data)
	}
	return (raw >> shift) & mask
}

// signExtendStoredComponent interprets the low bits of value as a
// two's-complement signed integer. YBR_ICT and YBR_RCT chrominance components
// are signed while luminance stays unsigned (PS3.3 C.7.6.3.1.3).
func signExtendStoredComponent(value uint16, bits int) int32 {
	if bits <= 0 || bits > 16 {
		return int32(value)
	}
	shift := uint(16 - bits)
	return int32(int16(value<<shift) >> shift)
}

// convertYBRToRGB8 converts YBR_ICT or YBR_RCT samples directly to 8-bit RGB.
// The Y/Cb/Cr components are extracted using BitsStored/HighBit before the
// inverse transform so right-justified and non-default alignments (PS3.5 8.1.1)
// produce the same signed chrominance values, and the transformed RGB result is
// scaled from BitsStored to the 8-bit display range.
func convertYBRToRGB8(value string, data []byte, pixels, bytesPerSample, bitsStored, highBit int) []byte {
	bitsStored, shift, mask := storedBitLayout(bytesPerSample, bitsStored, highBit)
	maxValue := int32(uint32(1)<<uint(bitsStored) - 1)
	result := make([]byte, pixels*3)
	for i, j := 0, 0; i+3*bytesPerSample <= len(data); i, j = i+3*bytesPerSample, j+3 {
		y := int32(readStoredSample(data[i:], bytesPerSample, shift, mask))
		cb := signExtendStoredComponent(readStoredSample(data[i+bytesPerSample:], bytesPerSample, shift, mask), bitsStored)
		cr := signExtendStoredComponent(readStoredSample(data[i+2*bytesPerSample:], bytesPerSample, shift, mask), bitsStored)
		if value == photometricYBRICT {
			yf, cbf, crf := float64(y), float64(cb), float64(cr)
			r := yf + 1.40200*crf
			g := yf - 0.344136*cbf - 0.714136*crf
			b := yf + 1.77200*cbf
			result[j] = storedTo8(clampStoredFloat(r, maxValue), bitsStored)
			result[j+1] = storedTo8(clampStoredFloat(g, maxValue), bitsStored)
			result[j+2] = storedTo8(clampStoredFloat(b, maxValue), bitsStored)
			continue
		}
		// PS3.3 C.7.6.3.1.3 reversible transform:
		// G = Y - floor((Cb + Cr) / 4), R = Cr + G, B = Cb + G.
		g := y - ((cb + cr) >> 2)
		r := cr + g
		b := cb + g
		result[j] = storedTo8(clampStoredInt(r, maxValue), bitsStored)
		result[j+1] = storedTo8(clampStoredInt(g, maxValue), bitsStored)
		result[j+2] = storedTo8(clampStoredInt(b, maxValue), bitsStored)
	}
	return result
}

func clampStoredFloat(value float64, maxValue int32) int32 {
	if !(value > 0) {
		return 0
	}
	if value > float64(maxValue) {
		return maxValue
	}
	return int32(value + 0.5)
}

func clampStoredInt(value, maxValue int32) int32 {
	if value < 0 {
		return 0
	}
	if value > maxValue {
		return maxValue
	}
	return value
}

func storedTo8(value int32, bitsStored int) byte {
	if bitsStored >= 8 {
		return byte(value >> uint(bitsStored-8))
	}
	return byte(value << uint(8-bitsStored))
}

// clampUint8 clamps a float64 value to the uint8 range [0, 255] and rounds
// halves up. NaN and negative values map to 0 through the inverted comparison;
// this matches math.Round without a call in the per-pixel conversion paths.
func clampUint8(value float64) uint8 {
	if !(value > 0) {
		return 0
	}
	if value >= 255 {
		return 255
	}
	return uint8(value + 0.5)
}
