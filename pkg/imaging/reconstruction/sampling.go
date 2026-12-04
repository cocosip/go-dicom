// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package reconstruction

import (
	"context"
	"fmt"
	"math"
	"sort"
	"sync"

	"github.com/cocosip/go-dicom/pkg/imaging/math3d"
)

// CutSpec describes one output plane in DICOM patient coordinates.
type CutSpec struct {
	TopLeft             math3d.Point3
	RowDirection        math3d.Vector3
	ColumnDirection     math3d.Vector3
	Rows                int
	Columns             int
	PixelSpacingRows    float64
	PixelSpacingColumns float64
}

// CutOptions controls deterministic cut materialization.
type CutOptions struct {
	// Workers defaults to one. Values above the row count are capped.
	Workers int
}

// Slice is a materialized patient-space cut. Valid distinguishes samples that
// are outside the volume or depend on padding from genuine numeric zero.
type Slice struct {
	Spec   CutSpec
	Values []float64
	Valid  []bool
}

// Sample performs bilinear interpolation in source frames and linear
// interpolation between the two adjacent, actual slice positions.
func (volume *VolumeData) Sample(point math3d.Point3) (float64, bool, error) {
	if volume == nil || len(volume.images) < 2 || len(volume.slicePositions) != len(volume.images) {
		return 0, false, fmt.Errorf("volume is not initialized")
	}
	position := point.Dot(volume.normal)
	first := volume.slicePositions[0]
	last := volume.slicePositions[len(volume.slicePositions)-1]
	if position < first-volumeGeometryTolerance || position > last+volumeGeometryTolerance {
		return 0, false, nil
	}
	if math.Abs(position-first) <= volumeGeometryTolerance {
		return bilinearImageSample(volume.images[0], point)
	}
	if math.Abs(position-last) <= volumeGeometryTolerance {
		return bilinearImageSample(volume.images[len(volume.images)-1], point)
	}

	upper := sort.Search(len(volume.slicePositions), func(index int) bool {
		return volume.slicePositions[index] >= position
	})
	if upper <= 0 || upper >= len(volume.images) {
		return 0, false, nil
	}
	lower := upper - 1
	if math.Abs(position-volume.slicePositions[lower]) <= volumeGeometryTolerance {
		return bilinearImageSample(volume.images[lower], point)
	}
	if math.Abs(position-volume.slicePositions[upper]) <= volumeGeometryTolerance {
		return bilinearImageSample(volume.images[upper], point)
	}
	lowerValue, lowerValid, err := bilinearImageSample(volume.images[lower], point)
	if err != nil || !lowerValid {
		return 0, false, err
	}
	upperValue, upperValid, err := bilinearImageSample(volume.images[upper], point)
	if err != nil || !upperValid {
		return 0, false, err
	}
	span := volume.slicePositions[upper] - volume.slicePositions[lower]
	weight := (position - volume.slicePositions[lower]) / span
	return lowerValue*(1-weight) + upperValue*weight, true, nil
}

// Cut materializes an arbitrary plane with deterministic, bounded parallelism.
func (volume *VolumeData) Cut(ctx context.Context, spec CutSpec, options CutOptions) (*Slice, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	normalized, err := normalizeCutSpec(spec)
	if err != nil {
		return nil, err
	}
	count := normalized.Rows * normalized.Columns
	workers := options.Workers
	if workers <= 0 {
		workers = 1
	}
	// Workers own whole rows, so more workers than rows only spawn goroutines
	// that immediately find nothing to do. Cap by rows, not pixels: a 4096x4096
	// cut (maxCutPixels) would otherwise allow 16.7M goroutines.
	if workers > normalized.Rows {
		workers = normalized.Rows
	}
	slice := &Slice{
		Spec:   normalized,
		Values: make([]float64, count),
		Valid:  make([]bool, count),
	}
	// Record only the first failure per worker instead of one error slot per
	// pixel; the lowest index across workers still wins, deterministically.
	type workerFailure struct {
		index int
		err   error
	}
	failures := make([]workerFailure, workers)
	for worker := range failures {
		failures[worker].index = -1
	}

	// Each worker owns a contiguous block of rows. Walking row-major blocks
	// keeps output writes and client-space points sequential in memory, unlike
	// a strided per-pixel workload sharing.
	rowsPerWorker := (normalized.Rows + workers - 1) / workers

	var wait sync.WaitGroup
	wait.Add(workers)
	for worker := 0; worker < workers; worker++ {
		go func(worker int) {
			defer wait.Done()
			startRow := worker * rowsPerWorker
			endRow := min(startRow+rowsPerWorker, normalized.Rows)
			for row := startRow; row < endRow; row++ {
				if err := ctx.Err(); err != nil {
					failures[worker] = workerFailure{index: row * normalized.Columns, err: err}
					return
				}
				// The row term is constant for the whole row, so it is computed
				// once. The column term stays an exact multiplication of column
				// and spacing: accumulating it would drift the floating-point
				// result away from the per-pixel formula.
				rowTerm := normalized.ColumnDirection.Scale(float64(row) * normalized.PixelSpacingRows)
				index := row * normalized.Columns
				for column := 0; column < normalized.Columns; column++ {
					point := normalized.TopLeft.
						Add(normalized.RowDirection.Scale(float64(column) * normalized.PixelSpacingColumns)).
						Add(rowTerm)
					value, valid, err := volume.Sample(point)
					if err != nil {
						if failures[worker].index < 0 {
							failures[worker] = workerFailure{index: index, err: err}
						}
						index++
						continue
					}
					slice.Values[index] = value
					slice.Valid[index] = valid
					index++
				}
			}
		}(worker)
	}
	wait.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	firstFailure := workerFailure{index: -1}
	for _, failure := range failures {
		if failure.index >= 0 && (firstFailure.index < 0 || failure.index < firstFailure.index) {
			firstFailure = failure
		}
	}
	if firstFailure.index >= 0 {
		return nil, fmt.Errorf("calculate output pixel %d: %w", firstFailure.index, firstFailure.err)
	}
	return slice, nil
}

func bilinearImageSample(image *ImageData, patient math3d.Point3) (float64, bool, error) {
	point, err := image.geometry.PatientToImage(patient)
	if err != nil {
		return 0, false, err
	}
	maximumX := float64(image.geometry.Columns - 1)
	maximumY := float64(image.geometry.Rows - 1)
	if point.X < -volumeGeometryTolerance || point.Y < -volumeGeometryTolerance ||
		point.X > maximumX+volumeGeometryTolerance || point.Y > maximumY+volumeGeometryTolerance {
		return 0, false, nil
	}
	point.X = math.Max(0, math.Min(maximumX, point.X))
	point.Y = math.Max(0, math.Min(maximumY, point.Y))
	x0, y0 := int(math.Floor(point.X)), int(math.Floor(point.Y))
	x1 := min(x0+1, image.geometry.Columns-1)
	y1 := min(y0+1, image.geometry.Rows-1)
	dx, dy := point.X-float64(x0), point.Y-float64(y0)
	oneMinusDX, oneMinusDY := 1-dx, 1-dy
	// Accumulate the four neighbors in a fixed order with their bilinear
	// weights. Zero-weight neighbors are skipped, so an integer coordinate does
	// not depend on the far neighbor being valid.
	value := 0.0
	weight := oneMinusDX * oneMinusDY
	if weight > 0 {
		entry, valid, err := image.ValueAt(x0, y0)
		if err != nil {
			return 0, false, err
		}
		if !valid {
			return 0, false, nil
		}
		value += entry * weight
	}
	weight = dx * oneMinusDY
	if weight > 0 {
		entry, valid, err := image.ValueAt(x1, y0)
		if err != nil {
			return 0, false, err
		}
		if !valid {
			return 0, false, nil
		}
		value += entry * weight
	}
	weight = oneMinusDX * dy
	if weight > 0 {
		entry, valid, err := image.ValueAt(x0, y1)
		if err != nil {
			return 0, false, err
		}
		if !valid {
			return 0, false, nil
		}
		value += entry * weight
	}
	weight = dx * dy
	if weight > 0 {
		entry, valid, err := image.ValueAt(x1, y1)
		if err != nil {
			return 0, false, err
		}
		if !valid {
			return 0, false, nil
		}
		value += entry * weight
	}
	return value, true, nil
}

func normalizeCutSpec(spec CutSpec) (CutSpec, error) {
	if spec.Rows <= 0 || spec.Columns <= 0 {
		return CutSpec{}, fmt.Errorf("cut dimensions must be positive")
	}
	if spec.Rows > maxCutDimension || spec.Columns > maxCutDimension {
		return CutSpec{}, fmt.Errorf("cut dimensions %dx%d exceed DICOM limit %d", spec.Rows, spec.Columns, maxCutDimension)
	}
	if int64(spec.Rows)*int64(spec.Columns) > maxCutPixels {
		return CutSpec{}, fmt.Errorf("cut dimensions %dx%d exceed pixel limit %d", spec.Rows, spec.Columns, maxCutPixels)
	}
	if spec.PixelSpacingRows <= 0 || spec.PixelSpacingColumns <= 0 ||
		math.IsNaN(spec.PixelSpacingRows) || math.IsNaN(spec.PixelSpacingColumns) ||
		math.IsInf(spec.PixelSpacingRows, 0) || math.IsInf(spec.PixelSpacingColumns, 0) {
		return CutSpec{}, fmt.Errorf("cut pixel spacing must be positive and finite")
	}
	row, err := spec.RowDirection.Normalize()
	if err != nil {
		return CutSpec{}, fmt.Errorf("cut row direction: %w", err)
	}
	column, err := spec.ColumnDirection.Normalize()
	if err != nil {
		return CutSpec{}, fmt.Errorf("cut column direction: %w", err)
	}
	if math.Abs(row.Dot(column)) > volumeGeometryTolerance {
		return CutSpec{}, fmt.Errorf("cut row and column directions must be perpendicular")
	}
	spec.RowDirection = row
	spec.ColumnDirection = column
	return spec, nil
}
