// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package colorconv

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestInterleavedToPlanar24(t *testing.T) {
	// Input: RGB RGB RGB (interleaved)
	input := []byte{
		255, 0, 0, // Red pixel
		0, 255, 0, // Green pixel
		0, 0, 255, // Blue pixel
	}

	result, err := InterleavedToPlanar(input, 3, 1)
	if err != nil {
		t.Fatalf("InterleavedToPlanar() error = %v", err)
	}

	// Expected: RRR GGG BBB (planar)
	expected := []byte{
		255, 0, 0, // R channel
		0, 255, 0, // G channel
		0, 0, 255, // B channel
	}

	if !bytes.Equal(result, expected) {
		t.Errorf("InterleavedToPlanar24 failed.\nExpected: %v\nGot: %v", expected, result)
	}
}

func TestPlanarToInterleaved24(t *testing.T) {
	// Input: RRR GGG BBB (planar)
	input := []byte{
		255, 0, 0, // R channel
		0, 255, 0, // G channel
		0, 0, 255, // B channel
	}

	result, err := PlanarToInterleaved(input, 3, 1)
	if err != nil {
		t.Fatalf("PlanarToInterleaved() error = %v", err)
	}

	// Expected: RGB RGB RGB (interleaved)
	expected := []byte{
		255, 0, 0, // Red pixel
		0, 255, 0, // Green pixel
		0, 0, 255, // Blue pixel
	}

	if !bytes.Equal(result, expected) {
		t.Errorf("PlanarToInterleaved24 failed.\nExpected: %v\nGot: %v", expected, result)
	}
}

func TestInterleavedPlanarRoundTrip(t *testing.T) {
	original := []byte{
		100, 150, 200,
		50, 75, 25,
		255, 128, 64,
	}

	planar, err := InterleavedToPlanar(original, 3, 1)
	if err != nil {
		t.Fatalf("InterleavedToPlanar() error = %v", err)
	}
	backToInterleaved, err := PlanarToInterleaved(planar, 3, 1)
	if err != nil {
		t.Fatalf("PlanarToInterleaved() error = %v", err)
	}

	if !bytes.Equal(original, backToInterleaved) {
		t.Errorf("Round trip failed.\nOriginal: %v\nResult: %v", original, backToInterleaved)
	}
}

func TestPlanarToInterleavedSupportsSixteenBitSamples(t *testing.T) {
	planar := []byte{
		0x02, 0x01, 0x04, 0x03,
		0x06, 0x05, 0x08, 0x07,
		0x0a, 0x09, 0x0c, 0x0b,
	}
	want := []byte{
		0x02, 0x01, 0x06, 0x05, 0x0a, 0x09,
		0x04, 0x03, 0x08, 0x07, 0x0c, 0x0b,
	}

	got, err := PlanarToInterleaved(planar, 3, 2)
	if err != nil {
		t.Fatalf("PlanarToInterleaved() error = %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("PlanarToInterleaved() = %v, want %v", got, want)
	}

	roundTrip, err := InterleavedToPlanar(got, 3, 2)
	if err != nil {
		t.Fatalf("InterleavedToPlanar() error = %v", err)
	}
	if !bytes.Equal(roundTrip, planar) {
		t.Fatalf("InterleavedToPlanar() = %v, want %v", roundTrip, planar)
	}
}

func TestPlanarConversionRejectsPartialPixels(t *testing.T) {
	for name, convert := range map[string]func([]byte, int, int) ([]byte, error){
		"planar to interleaved": PlanarToInterleaved,
		"interleaved to planar": InterleavedToPlanar,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := convert([]byte{1, 2, 3, 4}, 3, 1); err == nil {
				t.Fatal("conversion accepted data ending with a partial pixel")
			}
		})
	}
}

func TestConvertMono1ToMono2RejectsInvalidStoredBitLayout(t *testing.T) {
	for _, test := range []struct {
		name           string
		data           []byte
		bitsStored     uint16
		highBit        uint16
		bytesPerSample int
	}{
		{name: "zero stored bits", data: []byte{0}, bitsStored: 0, highBit: 0, bytesPerSample: 1},
		{name: "stored bits exceed allocation", data: []byte{0}, bitsStored: 9, highBit: 8, bytesPerSample: 1},
		{name: "partial sample", data: []byte{0}, bitsStored: 12, highBit: 11, bytesPerSample: 2},
		{name: "high bit above allocation", data: []byte{0}, bitsStored: 8, highBit: 12, bytesPerSample: 1},
		{name: "high bit below stored bits", data: []byte{0}, bitsStored: 12, highBit: 5, bytesPerSample: 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := ConvertMono1ToMono2(test.data, test.bitsStored, test.highBit, test.bytesPerSample, false); err == nil {
				t.Fatal("ConvertMono1ToMono2() accepted an invalid stored-bit layout")
			}
		})
	}
}

// TestConvertMono1ToMono2HonorsHighBit verifies PS3.3 C.7.6.3: the stored value
// occupies High Bit down to HighBit-BitsStored+1, so inversion must keep that
// alignment instead of right-justifying the samples.
func TestConvertMono1ToMono2HonorsHighBit(t *testing.T) {
	// 12 stored bits left-justified in 16-bit words (HighBit 15).
	rawValues := []uint16{0x0000, 0x7FF0, 0xFFF0} // stored 0, 2047, 4095
	wantValues := []uint16{0xFFF0, 0x8000, 0x0000}
	data := make([]byte, len(rawValues)*2)
	for i, value := range rawValues {
		binary.LittleEndian.PutUint16(data[i*2:], value)
	}
	got, err := ConvertMono1ToMono2(data, 12, 15, 2, false)
	if err != nil {
		t.Fatalf("ConvertMono1ToMono2() error = %v", err)
	}
	for i, want := range wantValues {
		if value := binary.LittleEndian.Uint16(got[i*2:]); value != want {
			t.Fatalf("sample %d = 0x%04X, want 0x%04X", i, value, want)
		}
	}
}

func TestConvertMono1ToMono2Signed(t *testing.T) {
	// 12 stored bits inside 16-bit words: signed values -2048..2047.
	// Inversion in the signed domain maps v -> -1-v.
	rawValues := []uint16{0x0000, 0x07FF, 0x0800, 0x0FFE}  // 0, 2047, -2048, -2
	wantValues := []uint16{0x0FFF, 0x0800, 0x07FF, 0x0001} // 4095, 2048, 2047, 1
	data := make([]byte, len(rawValues)*2)
	for i, value := range rawValues {
		binary.LittleEndian.PutUint16(data[i*2:], value)
	}
	got, err := ConvertMono1ToMono2(data, 12, 11, 2, true)
	if err != nil {
		t.Fatalf("ConvertMono1ToMono2() error = %v", err)
	}
	for i, want := range wantValues {
		if value := binary.LittleEndian.Uint16(got[i*2:]); value != want {
			t.Fatalf("sample %d = 0x%03X, want 0x%03X", i, value, want)
		}
	}
}

func TestConvertMono1ToMono2SignedEightBit(t *testing.T) {
	data := []byte{0x00, 0x7F, 0x80, 0xFF} // 0, 127, -128, -1
	want := []byte{0xFF, 0x80, 0x7F, 0x00}
	got, err := ConvertMono1ToMono2(data, 8, 7, 1, true)
	if err != nil {
		t.Fatalf("ConvertMono1ToMono2() error = %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("ConvertMono1ToMono2() = %v, want %v", got, want)
	}
}

func TestConvertYBRFullToRGBBuffer(t *testing.T) {
	// YBR_FULL test data (approximate grayscale values)
	input := []byte{
		128, 128, 128, // Neutral gray
		0, 128, 128, // Black
		255, 128, 128, // White
	}

	result, err := ConvertYBRFullToRGB(input)
	if err != nil {
		t.Fatalf("ConvertYBRFullToRGB() error = %v", err)
	}

	// Check that results are in valid range
	// Note: byte values are always in range [0, 255] by definition
	_ = result // Verify result is not nil

	// Black should stay close to black
	if result[3] > 10 || result[4] > 10 || result[5] > 10 {
		t.Errorf("Black pixel not converted correctly: RGB(%d, %d, %d)", result[3], result[4], result[5])
	}

	// White should stay close to white
	if result[6] < 245 || result[7] < 245 || result[8] < 245 {
		t.Errorf("White pixel not converted correctly: RGB(%d, %d, %d)", result[6], result[7], result[8])
	}
}

func TestConvertRGBToYBRFullBuffer(t *testing.T) {
	input := []byte{
		0, 0, 0, // Black
		255, 255, 255, // White
		128, 128, 128, // Gray
	}

	result, err := ConvertRGBToYBRFull(input)
	if err != nil {
		t.Fatalf("ConvertRGBToYBRFull() error = %v", err)
	}

	// Check that results are in valid range
	// Note: byte values are always in range [0, 255] by definition
	_ = result // Verify result is not nil

	// Black: Y should be ~0, Cb/Cr should be ~128
	if result[0] > 10 {
		t.Errorf("Black Y should be near 0, got %d", result[0])
	}

	// White: Y should be ~255, Cb/Cr should be ~128
	if result[3] < 245 {
		t.Errorf("White Y should be near 255, got %d", result[3])
	}
}

func TestYBRFullRoundTrip(t *testing.T) {
	original := []byte{
		100, 150, 200,
		50, 75, 25,
		255, 128, 64,
	}

	ybr, err := ConvertRGBToYBRFull(original)
	if err != nil {
		t.Fatalf("ConvertRGBToYBRFull() error = %v", err)
	}
	backToRGB, err := ConvertYBRFullToRGB(ybr)
	if err != nil {
		t.Fatalf("ConvertYBRFullToRGB() error = %v", err)
	}

	// Allow small rounding errors
	for i := 0; i < len(original); i++ {
		diff := int(original[i]) - int(backToRGB[i])
		if diff < -2 || diff > 2 {
			t.Errorf("Round trip failed at index %d: original=%d, result=%d, diff=%d",
				i, original[i], backToRGB[i], diff)
		}
	}
}

func TestClampByte(t *testing.T) {
	testCases := []struct {
		input    int
		expected byte
	}{
		{-10, 0},
		{0, 0},
		{128, 128},
		{255, 255},
		{300, 255},
	}

	for _, tc := range testCases {
		result := clampByte(tc.input)
		if result != tc.expected {
			t.Errorf("clampByte(%d): expected %d, got %d", tc.input, tc.expected, result)
		}
	}
}

func BenchmarkInterleavedToPlanar24(b *testing.B) {
	data := make([]byte, 1920*1080*3) // Full HD RGB image

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = InterleavedToPlanar(data, 3, 1)
	}
}

// TestPlanarConversionMatchesReference compares the channel-wise copy loops
// with the previous per-sample copy implementation for every supported sample
// width and frame layout.
func TestPlanarConversionMatchesReference(t *testing.T) {
	cases := []struct {
		samplesPerPixel int
		bytesPerSample  int
		pixels          int
	}{
		{3, 1, 37},
		{4, 1, 25},
		{3, 2, 37},
		{4, 2, 25},
	}
	for _, tc := range cases {
		interleaved := make([]byte, tc.pixels*tc.samplesPerPixel*tc.bytesPerSample)
		for i := range interleaved {
			interleaved[i] = byte(i*7 + 3)
		}
		planar := referenceInterleavedToPlanar(interleaved, tc.samplesPerPixel, tc.bytesPerSample)

		gotPlanar, err := InterleavedToPlanar(interleaved, tc.samplesPerPixel, tc.bytesPerSample)
		if err != nil {
			t.Fatalf("InterleavedToPlanar(%d samples, %d bytes) error = %v", tc.samplesPerPixel, tc.bytesPerSample, err)
		}
		if !bytes.Equal(gotPlanar, planar) {
			t.Fatalf("InterleavedToPlanar(%d samples, %d bytes) = %v, want %v",
				tc.samplesPerPixel, tc.bytesPerSample, gotPlanar, planar)
		}

		gotInterleaved, err := PlanarToInterleaved(planar, tc.samplesPerPixel, tc.bytesPerSample)
		if err != nil {
			t.Fatalf("PlanarToInterleaved(%d samples, %d bytes) error = %v", tc.samplesPerPixel, tc.bytesPerSample, err)
		}
		if !bytes.Equal(gotInterleaved, interleaved) {
			t.Fatalf("PlanarToInterleaved(%d samples, %d bytes) = %v, want %v",
				tc.samplesPerPixel, tc.bytesPerSample, gotInterleaved, interleaved)
		}
	}
}

// referenceInterleavedToPlanar is the previous per-sample copy implementation.
func referenceInterleavedToPlanar(data []byte, samplesPerPixel, bytesPerSample int) []byte {
	pixelCount := len(data) / (samplesPerPixel * bytesPerSample)
	dst := make([]byte, len(data))
	for i := 0; i < pixelCount; i++ {
		for s := 0; s < samplesPerPixel; s++ {
			srcOffset := (i*samplesPerPixel + s) * bytesPerSample
			dstOffset := (s*pixelCount + i) * bytesPerSample
			copy(dst[dstOffset:dstOffset+bytesPerSample], data[srcOffset:srcOffset+bytesPerSample])
		}
	}
	return dst
}

func BenchmarkYBRFullToRGB(b *testing.B) {
	data := make([]byte, 1920*1080*3) // Full HD image

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = ConvertYBRFullToRGB(data)
	}
}
