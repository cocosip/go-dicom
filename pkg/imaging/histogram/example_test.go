// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package histogram_test

import (
	"fmt"

	"github.com/cocosip/go-dicom/pkg/imaging/histogram"
)

func ExampleHistogram_ApplyPercentWindow() {
	hist, err := histogram.NewHistogram(0, 3)
	if err != nil {
		panic(err)
	}
	for _, value := range []int{0, 1, 1, 2, 2, 2, 3, 3, 3, 3} {
		hist.Add(value)
	}

	if err := hist.ApplyPercentWindow(60); err != nil {
		panic(err)
	}
	fmt.Printf("percent: %d..%d, count=%d\n", hist.WindowStart(), hist.WindowEnd(), hist.WindowTotal())

	if err := hist.ApplyWindow(1, 2); err != nil {
		panic(err)
	}
	fmt.Printf("explicit: %d..%d, count=%d\n", hist.WindowStart(), hist.WindowEnd(), hist.WindowTotal())
	// Output:
	// percent: 0..2, count=6
	// explicit: 1..2, count=5
}
