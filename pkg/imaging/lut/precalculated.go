// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package lut

import "math"

// PrecalculatedLUT is a performance optimization that pre-computes
// all LUT values for a given input range.
//
// Instead of applying the LUT transformation for each pixel,
// this calculates all possible outputs once and stores them in a table.
// Subsequent lookups are O(1) array accesses.
//
// The table stores 8-bit display values: it is built for the render pipeline,
// whose output is clamped to 0..255. A source LUT that maps outside that range
// has its table entries clamped. For 16-bit input this keeps the table at
// 64 KiB instead of 512 KiB.
//
// This is particularly useful when:
// - Applying complex LUT pipelines to large images
// - The input value range is known and limited (e.g., 12-bit or 16-bit)
// - The same LUT will be applied to many pixels
//
// Based on fo-dicom PrecalculatedLUT
type PrecalculatedLUT struct {
	sourceLUT   LUT
	minValue    int
	maxValue    int
	offset      int
	table       []uint8
	initialized bool
}

// NewPrecalculatedLUT creates a new precalculated LUT wrapping the source LUT.
//
// Parameters:
//   - sourceLUT: The LUT to precalculate
//   - minValue: Minimum input value to precalculate
//   - maxValue: Maximum input value to precalculate
//
// The table will have (maxValue - minValue + 1) entries.
// For example, for 12-bit data: minValue=0, maxValue=4095 → 4096 entries
func NewPrecalculatedLUT(sourceLUT LUT, minValue, maxValue int) *PrecalculatedLUT {
	p := &PrecalculatedLUT{
		sourceLUT: sourceLUT,
		minValue:  minValue,
		maxValue:  maxValue,
		offset:    -minValue,
		table:     make([]uint8, maxValue-minValue+1),
	}

	// Pre-calculate all values immediately
	p.Recalculate()

	return p
}

// IsValid returns the validity of the source LUT
func (p *PrecalculatedLUT) IsValid() bool {
	if p.sourceLUT == nil {
		return false
	}
	return p.initialized && p.sourceLUT.IsValid()
}

// MinimumOutputValue returns the minimum output value from the source LUT
func (p *PrecalculatedLUT) MinimumOutputValue() float64 {
	if p.sourceLUT == nil {
		return 0
	}
	return p.sourceLUT.MinimumOutputValue()
}

// MaximumOutputValue returns the maximum output value from the source LUT
func (p *PrecalculatedLUT) MaximumOutputValue() float64 {
	if p.sourceLUT == nil {
		return 0
	}
	return p.sourceLUT.MaximumOutputValue()
}

// Transform performs a fast table lookup.
//
// Input values outside [minValue, maxValue] are clamped to the
// nearest table entry.
func (p *PrecalculatedLUT) Transform(input float64) float64 {
	index := int(input) + p.offset

	// Clamp to table bounds
	if index < 0 {
		return float64(p.table[0])
	}
	if index >= len(p.table) {
		return float64(p.table[len(p.table)-1])
	}

	return float64(p.table[index])
}

// TransformByte returns the precalculated 8-bit table entry for an integer
// input, clamping inputs outside [minValue, maxValue] exactly like Transform.
//
// It is intended for per-pixel loops: it avoids the float conversion and the
// LUT interface call of Transform.
func (p *PrecalculatedLUT) TransformByte(input int64) uint8 {
	if len(p.table) == 0 {
		return 0
	}
	index := int(input) + p.offset
	if index < 0 {
		return p.table[0]
	}
	if index >= len(p.table) {
		return p.table[len(p.table)-1]
	}
	return p.table[index]
}

// Recalculate rebuilds the precalculated table.
//
// This should be called if the source LUT parameters change
// (e.g., window/level adjusted for a VOILUT).
func (p *PrecalculatedLUT) Recalculate() {
	if p.sourceLUT == nil {
		return
	}

	// A valid source does not imply that this LUT's table has been initialized.
	if p.initialized && p.sourceLUT.IsValid() {
		return
	}

	// Force source LUT to recalculate
	p.sourceLUT.Recalculate()

	// Pre-calculate all values in range
	for i := p.minValue; i <= p.maxValue; i++ {
		tableIndex := i + p.offset
		p.table[tableIndex] = clampTableValue(p.sourceLUT.Transform(float64(i)))
	}
	p.initialized = true
}

// clampTableValue rounds a source LUT output to the 8-bit table domain.
func clampTableValue(value float64) uint8 {
	rounded := math.Round(value)
	if math.IsNaN(rounded) || rounded <= 0 {
		return 0
	}
	if rounded >= 255 {
		return 255
	}
	return uint8(rounded)
}

// TableSize returns the size of the precalculated table
func (p *PrecalculatedLUT) TableSize() int {
	return len(p.table)
}

// MinValue returns the minimum input value in the table
func (p *PrecalculatedLUT) MinValue() int {
	return p.minValue
}

// MaxValue returns the maximum input value in the table
func (p *PrecalculatedLUT) MaxValue() int {
	return p.maxValue
}
