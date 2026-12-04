// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package render

import (
	"math"
	"sync"

	"github.com/cocosip/go-dicom/pkg/imaging/lut"
)

// Pipeline defines the interface for rendering pipelines
type Pipeline interface {
	// LUT returns the composite LUT of the pipeline
	LUT() lut.LUT
	// ClearCache removes all cached data and only keeps configuration data
	ClearCache()
}

// PipelineCloner is implemented by pipelines that can copy their mutable configuration.
type PipelineCloner interface {
	ClonePipeline() Pipeline
}

// GrayscalePipeline implements a grayscale rendering pipeline
// The pipeline consists of: Modality LUT -> VOI LUT -> Output LUT -> (optional) Invert LUT
type GrayscalePipeline struct {
	mu sync.RWMutex

	modalityLUT     lut.LUT
	voiLUT          lut.VOILUT
	voiSequenceLUT  lut.LUT
	presentationLUT lut.LUT
	invertLUT       lut.LUT
	compositeLUT    lut.LUT
	// precalculated caches the stored-value table derived from compositeLUT.
	// invalidate drops it whenever the pipeline LUT may have changed.
	precalculated       *lut.PrecalculatedLUT
	precalculatedSource lut.LUT
	precalculatedBits   int
	precalculatedSigned bool
	windowWidth         float64
	windowCenter        float64
	invert              bool
	// presentationInverse records that the presentation stage is a
	// Presentation LUT Shape of INVERSE, which encodes display polarity.
	presentationInverse bool
	minInputValue       float64
	maxInputValue       float64
	rescaleSlope        float64
	rescaleIntercept    float64
	voiLUTFunction      lut.VOILUTFunction
	useVOILUT           bool
}

// NewGrayscalePipeline creates a new grayscale rendering pipeline
func NewGrayscalePipeline(rescaleSlope, rescaleIntercept, windowCenter, windowWidth, minInput, maxInput float64, invert bool) *GrayscalePipeline {
	p := &GrayscalePipeline{
		windowWidth:      clampWindowWidth(windowWidth),
		windowCenter:     windowCenter,
		invert:           invert,
		minInputValue:    minInput,
		maxInputValue:    maxInput,
		rescaleSlope:     rescaleSlope,
		rescaleIntercept: rescaleIntercept,
		voiLUTFunction:   lut.VOILUTFunctionLinear,
	}
	p.buildPipeline()
	return p
}

// clampWindowWidth enforces the PS3.3 C.11.2.1.2 LINEAR rule that Window Width
// is at least 1. A smaller width inverts the display mapping, and NaN would
// propagate into the LUT, so both are replaced by the smallest valid width.
func clampWindowWidth(width float64) float64 {
	if math.IsNaN(width) || width < 1 {
		return 1
	}
	return width
}

// ClonePipeline copies pipeline configuration without sharing mutable cache state.
func (p *GrayscalePipeline) ClonePipeline() Pipeline {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return &GrayscalePipeline{
		modalityLUT:     p.modalityLUT,
		voiSequenceLUT:  p.voiSequenceLUT,
		presentationLUT: p.presentationLUT,
		windowWidth:     p.windowWidth,
		windowCenter:    p.windowCenter,
		invert:          p.invert,

		presentationInverse: p.presentationInverse,
		minInputValue:       p.minInputValue,
		maxInputValue:       p.maxInputValue,
		rescaleSlope:        p.rescaleSlope,
		rescaleIntercept:    p.rescaleIntercept,
		voiLUTFunction:      p.voiLUTFunction,
		useVOILUT:           p.useVOILUT,
	}
}

// SetVOILUTFunction updates the DICOM VOI windowing function.
func (p *GrayscalePipeline) SetVOILUTFunction(function lut.VOILUTFunction) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.voiLUTFunction != function {
		p.voiLUTFunction = function
		p.invalidate()
	}
}

// SetModalityLUT replaces rescale slope/intercept with an explicit Modality LUT.
func (p *GrayscalePipeline) SetModalityLUT(modalityLUT lut.LUT) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.modalityLUT = modalityLUT
	p.invalidate()
}

// SetVOILUT replaces windowing with an explicit VOI LUT Sequence pipeline.
func (p *GrayscalePipeline) SetVOILUT(voiLUT lut.LUT) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.voiSequenceLUT = voiLUT
	p.useVOILUT = voiLUT != nil
	p.invalidate()
}

// SetPresentationLUT replaces the presentation stage applied after VOI.
func (p *GrayscalePipeline) SetPresentationLUT(presentationLUT lut.LUT) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.presentationLUT = presentationLUT
	// A Presentation LUT Shape of INVERSE is represented as an InvertLUT. It
	// carries the same display polarity as MONOCHROME1, so renderers must not
	// apply that polarity a second time.
	_, p.presentationInverse = presentationLUT.(*lut.InvertLUT)
	p.invalidate()
}

// Inverts reports whether the pipeline output is already inverted, either by an
// explicit SetInvert(true) or by a Presentation LUT Shape of INVERSE.
func (p *GrayscalePipeline) Inverts() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.invert || p.presentationInverse
}

// UseVOILUT reports whether the VOI LUT Sequence is selected over windowing.
func (p *GrayscalePipeline) UseVOILUT() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.useVOILUT && p.voiSequenceLUT != nil
}

// SetUseVOILUT selects the VOI LUT Sequence when one is available.
func (p *GrayscalePipeline) SetUseVOILUT(value bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.useVOILUT != value {
		p.useVOILUT = value
		p.invalidate()
	}
}

// WindowWidth returns the current window width
func (p *GrayscalePipeline) WindowWidth() float64 {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.windowWidth
}

// SetWindowWidth updates the window width and rebuilds the pipeline
func (p *GrayscalePipeline) SetWindowWidth(width float64) {
	width = clampWindowWidth(width)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.windowWidth != width {
		p.windowWidth = width
		p.invalidate()
	}
}

// WindowCenter returns the current window center
func (p *GrayscalePipeline) WindowCenter() float64 {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.windowCenter
}

// SetWindowCenter updates the window center and rebuilds the pipeline
func (p *GrayscalePipeline) SetWindowCenter(center float64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.windowCenter != center {
		p.windowCenter = center
		p.invalidate()
	}
}

// SetWindow updates both window center and width
func (p *GrayscalePipeline) SetWindow(center, width float64) {
	width = clampWindowWidth(width)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.windowCenter != center || p.windowWidth != width {
		p.windowCenter = center
		p.windowWidth = width
		p.invalidate()
	}
}

// Invert returns whether the output is inverted
func (p *GrayscalePipeline) Invert() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.invert
}

// SetInvert sets whether to invert the output
func (p *GrayscalePipeline) SetInvert(invert bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.invert != invert {
		p.invert = invert
		p.invalidate()
	}
}

// LUT returns the composite LUT for the pipeline
func (p *GrayscalePipeline) LUT() lut.LUT {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lutLocked()
}

// PrecalculatedLUT returns a table-backed LUT over the stored value domain for
// the current pipeline LUT, reusing the table until the pipeline LUT changes.
// It returns nil for samples wider than 16 bits, where the table is too large.
// Callers that mutate a constituent LUT supplied through a setter must call
// ClearCache afterwards.
func (p *GrayscalePipeline) PrecalculatedLUT(bitsStored int, isSigned bool) *lut.PrecalculatedLUT {
	if bitsStored <= 0 || bitsStored > 16 {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	source := p.lutLocked()
	if p.precalculated != nil && p.precalculatedSource == source &&
		p.precalculatedBits == bitsStored && p.precalculatedSigned == isSigned &&
		p.precalculated.IsValid() {
		return p.precalculated
	}
	minValue, maxValue := 0, (1<<uint(bitsStored))-1
	if isSigned {
		half := 1 << uint(bitsStored-1)
		minValue, maxValue = -half, half-1
	}
	table := lut.NewPrecalculatedLUT(source, minValue, maxValue)
	p.precalculated = table
	p.precalculatedSource = source
	p.precalculatedBits = bitsStored
	p.precalculatedSigned = isSigned
	return table
}

// lutLocked returns the composite LUT, building it when absent. The caller
// must hold p.mu.
func (p *GrayscalePipeline) lutLocked() lut.LUT {
	if p.compositeLUT == nil {
		p.buildPipeline()
	}
	return p.compositeLUT
}

// invalidate drops cached values derived from the pipeline LUT. Every setter
// that can change the LUT must call it; the cached table's source is this
// composite LUT, and lut.IsValid detects direct mutation of a supplied LUT.
func (p *GrayscalePipeline) invalidate() {
	p.compositeLUT = nil
	p.precalculated = nil
	p.precalculatedSource = nil
}

// ClearCache clears the cached LUT
func (p *GrayscalePipeline) ClearCache() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.invalidate()
}

func (p *GrayscalePipeline) buildPipeline() {
	// Build the composite LUT chain
	luts := make([]lut.LUT, 0, 4)

	// 1. Modality LUT (rescale)
	if p.modalityLUT != nil {
		luts = append(luts, p.modalityLUT)
	} else if p.rescaleSlope != 1.0 || p.rescaleIntercept != 0.0 {
		luts = append(luts, lut.NewModalityRescaleLUT(p.rescaleSlope, p.rescaleIntercept, p.minInputValue, p.maxInputValue))
	}

	// 2. VOI LUT (windowing)
	if p.useVOILUT && p.voiSequenceLUT != nil {
		luts = append(luts, p.voiSequenceLUT)
	} else {
		p.voiLUT = lut.CreateVOILUT(p.voiLUTFunction, p.windowCenter, p.windowWidth)
		luts = append(luts, p.voiLUT)
	}

	// 3. Presentation LUT
	if p.presentationLUT != nil {
		luts = append(luts, p.presentationLUT)
	}

	// 4. Explicit final inversion (if requested)
	if p.invert {
		p.invertLUT = lut.NewInvertLUT(0, 255)
		luts = append(luts, p.invertLUT)
	}

	// Create composite LUT
	compositeLUT := lut.NewCompositeLUT()
	for _, lutItem := range luts {
		compositeLUT.Add(lutItem)
	}
	p.compositeLUT = compositeLUT
}
