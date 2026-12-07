// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package transcode

import (
	"strings"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/pixel"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
)

// TestValidateBitDepthForSyntax covers the destination-syntax bit-depth limits
// from PS3.5 Tables 8.2.1-1 (lossy) and 8.2.1-2 (lossless). Lossless JPEG is
// the regression: it carries 1-16 stored bits and must not inherit the 12-bit
// cap of JPEG Extended.
func TestValidateBitDepthForSyntax(t *testing.T) {
	tests := []struct {
		name   string
		depth  pixel.BitDepth
		syntax *transfer.Syntax
		want   string
	}{
		{name: "lossless 8-bit", depth: *pixel.NewBitDepth(8, 8, 7, false), syntax: transfer.JPEGLossless},
		{name: "lossless 12-bit", depth: *pixel.NewBitDepth(16, 12, 11, false), syntax: transfer.JPEGLossless},
		{name: "lossless 16-bit", depth: *pixel.NewBitDepth(16, 16, 15, false), syntax: transfer.JPEGLossless},
		{name: "lossless sv1 16-bit", depth: *pixel.NewBitDepth(16, 16, 15, false), syntax: transfer.JPEGLosslessSV1},
		{name: "extended 8-bit", depth: *pixel.NewBitDepth(8, 8, 7, false), syntax: transfer.JPEGExtended12Bit},
		{name: "extended 12-bit", depth: *pixel.NewBitDepth(16, 12, 11, false), syntax: transfer.JPEGExtended12Bit},
		{name: "extended 16-bit", depth: *pixel.NewBitDepth(16, 16, 15, false), syntax: transfer.JPEGExtended12Bit, want: "supports at most 12 bits stored"},
		{name: "baseline 8-bit", depth: *pixel.NewBitDepth(8, 8, 7, false), syntax: transfer.JPEGBaseline8Bit},
		{name: "baseline 12-bit", depth: *pixel.NewBitDepth(16, 12, 11, false), syntax: transfer.JPEGBaseline8Bit, want: "requires BitsAllocated=8"},
		{name: "jpeg 2000 16-bit", depth: *pixel.NewBitDepth(16, 16, 15, false), syntax: transfer.JPEG2000Lossless},
		{name: "no destination syntax", depth: *pixel.NewBitDepth(16, 16, 15, false), syntax: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateBitDepthForSyntax(tt.depth, tt.syntax)
			if tt.want == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected an error containing %q, got nil", tt.want)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error %q does not contain %q", err, tt.want)
			}
		})
	}
}
