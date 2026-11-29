// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package pixeldata

import (
	"fmt"

	"github.com/cocosip/go-dicom/pkg/imaging/lut"
	"github.com/cocosip/go-dicom/pkg/imaging/pixel"
)

// applyWindowTo8bit maps pixel data to 8-bit frames using the default LINEAR VOI window.
func applyWindowTo8bit(pd *Data, center, width float64, ignorePadding bool) ([][]byte, error) {
	return applyWindowTo8bitWithModality(pd, center, width, ignorePadding, nil, lut.VOILUTFunctionLinear)
}

func applyWindowTo8bitWithModality(pd *Data, center, width float64, ignorePadding bool, modality lut.LUT, function lut.VOILUTFunction) ([][]byte, error) {
	transform, err := windowTransform(pd, center, width, function, modality)
	if err != nil {
		return nil, err
	}
	return mapSamplesTo8bit(pd, transform, ignorePadding)
}

// windowTransform validates the pixel data and builds the stored-value → 8-bit
// mapping chain (the modality LUT, then the VOI window). It is separate from
// mapping so a caller can build the chain once for frames that share it.
func windowTransform(pd *Data, center, width float64, function lut.VOILUTFunction, modality lut.LUT) (lut.LUT, error) {
	if pd.Info == nil {
		return nil, fmt.Errorf("pixel data info is nil")
	}
	if pd.Info.Encapsulated {
		return nil, fmt.Errorf("cannot apply window on encapsulated data; decode first")
	}

	// Build the VOI LUT using shared lut package to avoid duplicated window math.
	// Function-specific width rules (LINEAR >= 1, LINEAR_EXACT/SIGMOID > 0) are
	// validated here so dataset-driven callers cannot silently fall back.
	if function == "" {
		function = lut.VOILUTFunctionLinear
	}
	voiLUT, err := lut.CreateValidatedVOILUT(function, center, width)
	if err != nil {
		return nil, err
	}

	bytesPerSample := pd.Info.BytesAllocated()
	if bytesPerSample != 1 && bytesPerSample != 2 && bytesPerSample != 4 {
		return nil, fmt.Errorf("unsupported BytesAllocated=%d for windowing", bytesPerSample)
	}

	// Build the mapping chain once: the modality LUT (if any) shifts the stored
	// values, then the VOI LUT maps them to 0..255.
	chain := lut.LUT(voiLUT)
	if modality != nil {
		composite := lut.NewCompositeLUT()
		composite.Add(modality)
		composite.Add(voiLUT)
		chain = composite
	}
	return precalculateStoredValues(pd.Info, chain), nil
}

// precalculateStoredValues wraps chain in a precalculated LUT over the stored
// value domain when that domain fits a table.
//
// The domain is the value decodePixelSampleLE produces, which is also what a
// modality LUT consumes: a modality transform maps stored values onward instead
// of re-indexing them, so one table still covers the whole chain. A domain
// wider than a table stays uncalculated because clamping it would mis-map the
// upper part (e.g. BitsStored > 16).
func precalculateStoredValues(info *Info, chain lut.LUT) lut.LUT {
	minimum, maximum, ok := storedValueTableRange(info)
	if !ok {
		return chain
	}
	return lut.NewPrecalculatedLUT(chain, minimum, maximum)
}

// storedValueTableRange returns the stored-value domain and reports whether it
// is small enough to precalculate a lookup table.
func storedValueTableRange(info *Info) (minimum, maximum int, ok bool) {
	if info.BitsStored == 0 || info.BitsStored > 16 {
		return 0, 0, false
	}
	if info.PixelRepresentation == pixel.SignedPixels {
		maximum = (1 << (info.BitsStored - 1)) - 1
		minimum = -maximum - 1
	} else {
		minimum = 0
		maximum = (1 << info.BitsStored) - 1
	}
	return minimum, maximum, maximum-minimum <= 65536
}

// mapSamplesTo8bit maps every sample of every frame to 8 bits through transform.
// Windowing and LUT-sequence mapping share this loop; the caller has already
// validated the pixel data and assembled the transform chain, including any
// output scaling. DICOM VOI transforms apply to grayscale only (PS3.3 C.11.1),
// so multi-sample (color) data is rejected instead of being windowed per
// channel and relabelled as grayscale.
func mapSamplesTo8bit(pd *Data, transform lut.LUT, ignorePadding bool) ([][]byte, error) {
	if pd == nil || pd.Info == nil {
		return nil, fmt.Errorf("pixel data info is nil")
	}
	if pd.Info.SamplesPerPixel != 1 {
		return nil, fmt.Errorf("VOI mapping requires exactly 1 sample per pixel, got %d", pd.Info.SamplesPerPixel)
	}
	hasPadding := ignorePadding && pd.Info.PixelPaddingValue != nil
	padMin, padMax, _ := pixelPaddingRange(pd.Info)
	precalculated, _ := transform.(*lut.PrecalculatedLUT)
	decoder, typed := prepareSamples(pd.Info)

	result := make([][]byte, len(pd.frames))

	for fi, frame := range pd.frames {
		out := make([]byte, frameSampleCount(frame, pd.Info))

		if typed {
			for idx := range out {
				value := decoder.value(frame, idx)
				if hasPadding && value >= padMin && value <= padMax {
					continue
				}
				out[idx] = mapSampleTo8bit(transform, precalculated, value)
			}
			result[fi] = out
			continue
		}

		bytesPerSample := pd.Info.BytesAllocated()
		for idx := 0; idx < len(out); idx++ {
			off := sampleOffset(idx, pd.Info)
			if pd.Info.BitsAllocated != 1 && off+bytesPerSample > len(frame) {
				break
			}
			val, ok := decodePixelSampleLE(frame, off, pd.Info)
			if !ok {
				continue
			}

			if hasPadding && val >= padMin && val <= padMax {
				out[idx] = 0
				continue
			}

			out[idx] = clampByte(int(transform.Transform(float64(val)) + 0.5))
		}

		result[fi] = out
	}

	return result, nil
}

// mapSampleTo8bit maps one decoded sample, using the precalculated table lookup
// when the chain was precalculated (TransformByte rounds and clamps exactly like
// clampByte(int(Transform(v)+0.5))).
func mapSampleTo8bit(transform lut.LUT, precalculated *lut.PrecalculatedLUT, value int64) uint8 {
	if precalculated != nil {
		return precalculated.TransformByte(value)
	}
	return clampByte(int(transform.Transform(float64(value)) + 0.5))
}

// minMaxSamples returns min/max sample values across frames, optionally ignoring padding.
func minMaxSamples(pd *Data, ignorePadding bool) (float64, float64, error) {
	if pd.Info == nil {
		return 0, 0, fmt.Errorf("pixel data info is nil")
	}
	if pd.Info.Encapsulated {
		return 0, 0, fmt.Errorf("min/max on encapsulated data requires decode first")
	}

	bytesPerSample := pd.Info.BytesAllocated()
	if bytesPerSample != 1 && bytesPerSample != 2 && bytesPerSample != 4 {
		return 0, 0, fmt.Errorf("unsupported BytesAllocated=%d for min/max", bytesPerSample)
	}

	hasPadding := ignorePadding && pd.Info.PixelPaddingValue != nil
	padMin, padMax, _ := pixelPaddingRange(pd.Info)
	decoder, typed := prepareSamples(pd.Info)

	var (
		found bool
		vmin  float64
		vmax  float64
	)

	for _, frame := range pd.frames {
		if typed {
			for sampleIndex := 0; sampleIndex < frameSampleCount(frame, pd.Info); sampleIndex++ {
				value := decoder.value(frame, sampleIndex)
				if hasPadding && value >= padMin && value <= padMax {
					continue
				}
				sample := float64(value)
				if !found {
					vmin, vmax = sample, sample
					found = true
					continue
				}
				if sample < vmin {
					vmin = sample
				}
				if sample > vmax {
					vmax = sample
				}
			}
			continue
		}

		sampleCount := len(frame) / bytesPerSample
		if pd.Info.BitsAllocated == 1 {
			sampleCount = int(pd.Info.Width) * int(pd.Info.Height) * int(pd.Info.SamplesPerPixel)
		}
		for sampleIndex := 0; sampleIndex < sampleCount; sampleIndex++ {
			off := sampleOffset(sampleIndex, pd.Info)
			val, ok := decodePixelSampleLE(frame, off, pd.Info)
			if !ok {
				continue
			}

			if hasPadding && val >= padMin && val <= padMax {
				continue
			}

			if !found {
				vmin, vmax = float64(val), float64(val)
				found = true
			} else {
				if float64(val) < vmin {
					vmin = float64(val)
				}
				if float64(val) > vmax {
					vmax = float64(val)
				}
			}
		}
	}

	if !found {
		return 0, 0, fmt.Errorf("no samples found (possibly all padding)")
	}

	return vmin, vmax, nil
}
