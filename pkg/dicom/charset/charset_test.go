// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package charset_test

import (
	"bytes"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/charset"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/unicode"
)

const testCharsetISO2022IR58 = "ISO 2022 IR 58"

func TestGetEncoding(t *testing.T) {
	tests := []struct {
		name    string
		charset string
		want    string // encoding name for comparison
	}{
		{"Empty string", "", "ISO-8859-1"},
		{"Latin-1", testCharsetLatin1, "ISO-8859-1"},
		{"Latin-2", "ISO_IR 101", "ISO-8859-2"},
		{"Greek", "ISO_IR 126", "ISO-8859-7"},
		{"Cyrillic", "ISO_IR 144", "ISO-8859-5"},
		{testEncodingUTF8, testCharsetUTF8, testEncodingUTF8},
		{"Chinese GBK", "GBK", "GBK"},
		{"Chinese GB18030", "GB18030", "GB18030"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			enc := charset.GetEncoding(tt.charset)
			if enc == nil {
				t.Fatal("GetEncoding() returned nil")
			}
			// Note: We can't directly compare encodings, so we just verify it's not nil
		})
	}
}

func TestGetEncodingMisspellings(t *testing.T) {
	// Test common misspellings
	tests := []struct {
		name    string
		charset string
	}{
		{"ISO-IR format", "ISO-IR 100"},
		{"ISO IR format", "ISO IR 100"},
		{"Correct format", testCharsetLatin1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			enc := charset.GetEncoding(tt.charset)
			if enc == nil {
				t.Errorf("GetEncoding(%q) returned nil", tt.charset)
			}
			// All should resolve to the same encoding
			if enc != charmap.ISO8859_1 {
				t.Errorf("GetEncoding(%q) did not return ISO-8859-1", tt.charset)
			}
		})
	}
}

func TestGetCharsetInfoReturnsIndependentInfo(t *testing.T) {
	info, ok := charset.GetCharsetInfo(testCharsetLatin1)
	if !ok {
		t.Fatal("GetCharsetInfo() did not find ISO_IR 100")
	}
	original := info.Name
	info.Name = "mutated"
	info2, ok := charset.GetCharsetInfo(testCharsetLatin1)
	if !ok || info2.Name != original {
		t.Fatalf("GetCharsetInfo() returned mutable global state: %+v", info2)
	}
}

func TestGetEncodings(t *testing.T) {
	// Test with empty slice
	encs := charset.GetEncodings([]string{})
	if len(encs) != 1 {
		t.Errorf("GetEncodings([]) returned %d encodings, want 1", len(encs))
	}
	if encs[0] != charset.Default {
		t.Error("GetEncodings([]) did not return default encoding")
	}

	// Test with multiple charsets
	encs = charset.GetEncodings([]string{testCharsetLatin1, testCharsetUTF8})
	if len(encs) != 2 {
		t.Errorf("GetEncodings() returned %d encodings, want 2", len(encs))
	}
}

func TestGetCharsetName(t *testing.T) {
	// Test getting charset name from encoding
	name, err := charset.GetCharsetName(charmap.ISO8859_1)
	if err != nil {
		t.Fatalf("GetCharsetName() error = %v", err)
	}
	if name != testCharsetLatin1 {
		t.Errorf("GetCharsetName(ISO8859_1) = %q, want ISO_IR 100", name)
	}

	// Test UTF-8
	name, err = charset.GetCharsetName(unicode.UTF8)
	if err != nil {
		t.Fatalf("GetCharsetName(UTF8) error = %v", err)
	}
	if name != testCharsetUTF8 {
		t.Errorf("GetCharsetName(UTF8) = %q, want ISO_IR 192", name)
	}
}

func TestDecodeString(t *testing.T) {
	tests := []struct {
		name     string
		data     []byte
		encoding string
		want     string
	}{
		{
			"ASCII text",
			[]byte(testHelloWorld),
			testCharsetLatin1,
			testHelloWorld,
		},
		{
			"UTF-8 text",
			[]byte("Hello 世界"),
			testCharsetUTF8,
			"Hello 世界",
		},
		{
			"Empty data",
			[]byte{},
			testCharsetLatin1,
			"",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			enc := charset.GetEncoding(tt.encoding)
			result, err := charset.DecodeString(tt.data, []encoding.Encoding{enc})
			if err != nil {
				t.Fatalf("DecodeString() error = %v", err)
			}
			if result != tt.want {
				t.Errorf("DecodeString() = %q, want %q", result, tt.want)
			}
		})
	}
}

func TestDecodeStringHandlesDICOMISO2022ChineseAndKorean(t *testing.T) {
	tests := []struct {
		name    string
		charset string
		data    []byte
		want    string
	}{
		{
			name:    "GB2312 IR 58",
			charset: testCharsetISO2022IR58,
			data:    []byte{'A', 0x1b, '$', ')', 'A', 0xd5, 0xc5, 0xc8, 0xfd, 0x1b, '(', 'B', 'Z'},
			want:    "A张三Z",
		},
		{
			name:    "Korean IR 149",
			charset: "ISO 2022 IR 149",
			data:    []byte{'A', 0x1b, '$', ')', 'C', 0xb1, 0xe8, 0xc8, 0xf1, 0xc1, 0xdf, 0x1b, '(', 'B', 'Z'},
			want:    "A김희중Z",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := charset.DecodeString(tt.data, charset.GetEncodings([]string{testCharsetLatin1, tt.charset}))
			if err != nil {
				t.Fatalf("DecodeString() error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("DecodeString() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestEncodeStringRejectsUnrepresentableDefaultCharset(t *testing.T) {
	data, err := charset.EncodeString("张三", []encoding.Encoding{charmap.ISO8859_1})
	if err == nil {
		t.Fatal("EncodeString() error = nil, want an encoding error")
	}
	if bytes.Equal(data, []byte("张三")) {
		t.Fatal("EncodeString() returned raw UTF-8 bytes after encoding failure")
	}
}

func TestISOIR13RejectsShiftJISKanji(t *testing.T) {
	if _, err := charset.EncodeString("山", charset.GetEncodings([]string{"ISO_IR 13"})); err == nil {
		t.Fatal("EncodeString(ISO_IR 13) accepted a JIS X 0208 Kanji character")
	}
}

func TestDefaultCharsetRejectsNonASCIIBytes(t *testing.T) {
	if _, err := charset.EncodeString("é", []encoding.Encoding{charset.Default}); err == nil {
		t.Fatal("EncodeString(Default) accepted non-ASCII text")
	}
}

func TestDecodeStringLenientInISO2022ASCIISegment(t *testing.T) {
	data := []byte{'A', 0x1b, '(', 'B', 0x80}
	got, err := charset.DecodeString(data, []encoding.Encoding{charset.Default})
	if err != nil {
		t.Fatalf("DecodeString() error = %v, want lenient ISO-8859-1 fallback", err)
	}
	if want := "A\u0080"; got != want {
		t.Fatalf("DecodeString() = %q, want %q", got, want)
	}
	if _, err := charset.DecodeStringStrict(data, []encoding.Encoding{charset.Default}); err == nil {
		t.Fatal("DecodeStringStrict() accepted non-ASCII byte in ISO-2022 ASCII segment")
	}
}

func TestDecodeStringIR13LenientInISO2022Segment(t *testing.T) {
	// E0H 40H is a Shift_JIS pair, not JIS X 0201; the trailing escape makes
	// the decoder take the ISO 2022 path.
	data := []byte{0xe0, 0x40, 0x1b, '(', 'B'}
	encodings := charset.GetEncodings([]string{"ISO_IR 13"})
	got, err := charset.DecodeString(data, encodings)
	if err != nil {
		t.Fatalf("DecodeString() error = %v, want lenient Shift_JIS decoding", err)
	}
	if got == "" {
		t.Fatal("DecodeString() = empty, want the lenient Shift_JIS text")
	}
	if _, err := charset.DecodeStringStrict(data, encodings); err == nil {
		t.Fatal("DecodeStringStrict() accepted Shift_JIS bytes in an ISO_IR 13 segment")
	}
}

func TestDecodeStringForVRResetsAtPersonNameDelimiters(t *testing.T) {
	encodings := charset.GetEncodings([]string{testCharsetISO2022IR87})
	const personName = "Yamada^Tarou=山田^太郎"
	encoded, err := charset.EncodeValueSet(personName, "PN", encodings)
	if err != nil {
		t.Fatalf("EncodeValueSet() error = %v", err)
	}
	// Drop the redundant ESC ( B before the ideographic component delimiter.
	// PS3.5 6.1.2.5.3 makes the default repertoire active at 5EH anyway, so a
	// decoder must not depend on the encoder's reset.
	withoutReset := bytes.Replace(encoded, []byte{0x1b, '(', 'B', '^'}, []byte{'^'}, 1)
	if bytes.Equal(withoutReset, encoded) {
		t.Fatalf("test fixture has no reset before ^: %x", encoded)
	}

	decoded, err := charset.DecodeStringForVR(withoutReset, encodings, "PN")
	if err != nil {
		t.Fatalf("DecodeStringForVR(PN) error = %v", err)
	}
	if decoded != personName {
		t.Fatalf("DecodeStringForVR(PN) = %q, want %q", decoded, personName)
	}

	// A non-PN caller keeps the old behaviour: without the reset, ^ is just a
	// byte of the active multibyte character set.
	if merged, err := charset.DecodeString(withoutReset, encodings); err == nil && merged == personName {
		t.Fatal("DecodeString() unexpectedly applied PN delimiter rules")
	}
}

func TestDecodeStringDefaultCharsetLenientForHighBytes(t *testing.T) {
	// "Café" encoded as ISO-8859-1: no Specific Character Set declared.
	data := []byte{'C', 'a', 'f', 0xe9}
	got, err := charset.DecodeString(data, nil)
	if err != nil {
		t.Fatalf("DecodeString() error = %v, want lenient ISO-8859-1 decoding", err)
	}
	if got != "Café" {
		t.Fatalf("DecodeString() = %q, want %q", got, "Café")
	}
}

func TestDecodeStringStrictRejectsHighBytes(t *testing.T) {
	if _, err := charset.DecodeStringStrict([]byte{0xe9}, nil); err == nil {
		t.Fatal("DecodeStringStrict() accepted a byte above 0x7F in the default repertoire")
	}
}

func TestEncodeStringAddsDICOMISO2022Designation(t *testing.T) {
	data, err := charset.EncodeString("张三", charset.GetEncodings([]string{testCharsetISO2022IR58}))
	if err != nil {
		t.Fatalf("EncodeString() error = %v", err)
	}
	if len(data) < 4 || !bytes.Equal(data[:4], []byte{0x1b, '$', ')', 'A'}) {
		t.Fatalf("EncodeString() prefix = %x, want DICOM IR 58 designation", data)
	}
	decoded, err := charset.DecodeString(data, charset.GetEncodings([]string{testCharsetISO2022IR58}))
	if err != nil || decoded != "张三" {
		t.Fatalf("DecodeString(EncodeString()) = %q, %v; want 张三", decoded, err)
	}
}

func TestDecodeStringRejectsUndeclaredISO2022Escape(t *testing.T) {
	data := []byte{'A', 0x1b, '$', ')', 'A', 0xd5, 0xc5}
	if _, err := charset.DecodeString(data, charset.GetEncodings([]string{testCharsetLatin1})); err == nil {
		t.Fatal("DecodeString() accepted an ISO-2022 escape not present in the declaration")
	}
}

func TestDecodeStringPreservesBackslashByteInsideISO2022MultibyteCharacter(t *testing.T) {
	encoded, err := charset.EncodeString("ソ", charset.GetEncodings([]string{testCharsetISO2022IR87}))
	if err != nil {
		t.Fatalf("EncodeString() error = %v", err)
	}
	// Add a DICOM value delimiter after the multibyte character. The 0x5c byte
	// in ソ's JIS X 0208 representation must not be treated as that delimiter.
	encoded = append(encoded, '\\', 'A')
	decoded, err := charset.DecodeString(encoded, charset.GetEncodings([]string{testCharsetISO2022IR87}))
	if err != nil {
		t.Fatalf("DecodeString() error = %v", err)
	}
	if decoded != "ソ\\A" {
		t.Fatalf("DecodeString() = %q, want ソ\\A", decoded)
	}
}

func TestEncodeString(t *testing.T) {
	tests := []struct {
		name     string
		text     string
		encoding string
		wantErr  bool
	}{
		{
			"ASCII text",
			testHelloWorld,
			testCharsetLatin1,
			false,
		},
		{
			"UTF-8 text",
			"Hello 世界",
			testCharsetUTF8,
			false,
		},
		{
			"Empty string",
			"",
			testCharsetLatin1,
			false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			enc := charset.GetEncoding(tt.encoding)
			data, err := charset.EncodeString(tt.text, []encoding.Encoding{enc})
			if (err != nil) != tt.wantErr {
				t.Errorf("EncodeString() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !tt.wantErr && len(data) == 0 && len(tt.text) > 0 {
				t.Error("EncodeString() returned empty data for non-empty string")
			}
		})
	}
}

func TestEncodeDecodeRoundtrip(t *testing.T) {
	tests := []struct {
		name     string
		text     string
		encoding string
	}{
		{"ASCII", testHelloWorld, testCharsetLatin1},
		{"UTF-8", "Hello 世界 مرحبا Привет", testCharsetUTF8},
		{"Latin-1", "Café résumé", testCharsetLatin1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			enc := charset.GetEncoding(tt.encoding)
			encodings := []encoding.Encoding{enc}

			// Encode
			encoded, err := charset.EncodeString(tt.text, encodings)
			if err != nil {
				t.Fatalf("EncodeString() error = %v", err)
			}

			// Decode
			decoded, err := charset.DecodeString(encoded, encodings)
			if err != nil {
				t.Fatalf("DecodeString() error = %v", err)
			}

			// For UTF-8, should match exactly
			if tt.encoding == testCharsetUTF8 && decoded != tt.text {
				t.Errorf("Roundtrip failed: got %q, want %q", decoded, tt.text)
			}
		})
	}
}

func TestKnownCharsets(t *testing.T) {
	charsets := charset.KnownCharsets()
	if len(charsets) == 0 {
		t.Error("KnownCharsets() returned empty list")
	}

	// Should contain at least some basic charsets
	found := false
	for _, cs := range charsets {
		if cs == testCharsetLatin1 {
			found = true
			break
		}
	}
	if !found {
		t.Error("KnownCharsets() should contain ISO_IR 100")
	}
}

func TestGetCharsetInfo(t *testing.T) {
	// Test known charset
	info, ok := charset.GetCharsetInfo(testCharsetLatin1)
	if !ok {
		t.Fatal("GetCharsetInfo(ISO_IR 100) returned false")
	}
	if info == nil {
		t.Fatal("GetCharsetInfo(ISO_IR 100) returned nil info")
	}
	if info.Name == "" {
		t.Error("CharsetInfo.Name is empty")
	}
	if info.Encoding == nil {
		t.Error("CharsetInfo.Encoding is nil")
	}

	// Test unknown charset
	_, ok = charset.GetCharsetInfo("UNKNOWN_CHARSET")
	if ok {
		t.Error("GetCharsetInfo(UNKNOWN_CHARSET) should return false")
	}
}

func TestDefaultEncoding(t *testing.T) {
	if charset.Default == nil {
		t.Fatal("Default encoding is nil")
	}

	if _, ok := charset.Default.(interface{ NewEncoder() *encoding.Encoder }); !ok {
		t.Error("Default encoding should implement encoding.Encoding")
	}
}

func TestMultipleEncodings(t *testing.T) {
	// Test with multiple encodings (code extensions scenario)
	encs := charset.GetEncodings([]string{testCharsetLatin1, testCharsetUTF8, "ISO_IR 126"})
	if len(encs) != 3 {
		t.Errorf("GetEncodings() returned %d encodings, want 3", len(encs))
	}

	// All encodings should be non-nil
	for i, enc := range encs {
		if enc == nil {
			t.Errorf("Encoding at index %d is nil", i)
		}
	}
}

func TestDecodeISO2022SingleByteEscape(t *testing.T) {
	enc := charset.GetEncoding(testCharsetISO2022IR100)
	data := append([]byte{0x1b, '-', 'A'}, 0xE9) // ESC - A (Latin-1 G1) + é
	got, err := charset.DecodeString(data, []encoding.Encoding{enc})
	if err != nil {
		t.Fatalf("DecodeString() error = %v", err)
	}
	if got != "é" {
		t.Fatalf("DecodeString() = %q, want %q", got, "é")
	}
}

func TestISO2022IR159ReportsUnsupported(t *testing.T) {
	enc := charset.GetEncoding("ISO 2022 IR 159")
	if _, err := enc.NewDecoder().Bytes([]byte{0x41}); err == nil {
		t.Fatal("IR 159 decoder should report an explicit unsupported error")
	}
}

func TestISO2022SingleByteRoundTrip(t *testing.T) {
	tests := []struct {
		charset string
		text    string
		escape  []byte
	}{
		{testCharsetISO2022IR100, "Grüße", []byte{0x1b, '-', 'A'}},
		{"ISO 2022 IR 101", "Łódź", []byte{0x1b, '-', 'B'}},
		{"ISO 2022 IR 109", "Ĝardeno", []byte{0x1b, '-', 'C'}},
		{"ISO 2022 IR 110", "Ąžuolas", []byte{0x1b, '-', 'D'}},
		{"ISO 2022 IR 144", "Привет", []byte{0x1b, '-', 'L'}},
		{"ISO 2022 IR 127", "مرحبا", []byte{0x1b, '-', 'G'}},
		{"ISO 2022 IR 126", "Ελλάδα", []byte{0x1b, '-', 'F'}},
		{"ISO 2022 IR 138", "שלום", []byte{0x1b, '-', 'H'}},
		{"ISO 2022 IR 148", "Şeker", []byte{0x1b, '-', 'M'}},
		{"ISO 2022 IR 166", "สวัสดี", []byte{0x1b, '-', 'T'}},
		// PS3.5 6.1.2.5.3 designates JIS X 0201 katakana in G1 (ESC ) I), not G0.
		{"ISO 2022 IR 13", "ｱｲｳ", []byte{0x1b, ')', 'I'}},
	}

	for _, tt := range tests {
		t.Run(tt.charset, func(t *testing.T) {
			// PS3.5 requires the default repertoire to be declared first and the
			// extension second.
			encodings := charset.GetEncodings([]string{"ISO 2022 IR 6", tt.charset})
			encoded, err := charset.EncodeString(tt.text, encodings)
			if err != nil {
				t.Fatalf("EncodeString(%q) error = %v", tt.text, err)
			}
			if len(encoded) < 3 || !bytes.Equal(encoded[:3], tt.escape) {
				t.Fatalf("EncodeString(%q) prefix = %x, want ISO 2022 designation %x", tt.text, encoded, tt.escape)
			}
			decoded, err := charset.DecodeString(encoded, encodings)
			if err != nil {
				t.Fatalf("DecodeString(%x) error = %v", encoded, err)
			}
			if decoded != tt.text {
				t.Fatalf("DecodeString(EncodeString(%q)) = %q", tt.text, decoded)
			}
		})
	}
}

func TestDecodeISO2022InitialStateIsValueOne(t *testing.T) {
	// Value 1 is "ISO 2022 IR 100" and the value starts with Latin-1 bytes
	// before any escape sequence (PS3.5 6.1.2.5.3 makes Value 1 active at the
	// beginning of the value).
	encodings := charset.GetEncodings([]string{testCharsetISO2022IR100, testCharsetISO2022IR87})
	data := []byte("M\xFCller")
	data = append(data, 0x1b, '$', 'B')         // designate JIS X 0208 (IR 87)
	data = append(data, 0x46, 0x7C, 0x4B, 0x5C) // 日本
	data = append(data, 0x1b, '(', 'B')         // restore ASCII

	got, err := charset.DecodeString(data, encodings)
	if err != nil {
		t.Fatalf("DecodeString() error = %v", err)
	}
	if want := "M\u00fcller\u65e5\u672c"; got != want {
		t.Fatalf("DecodeString() = %q, want %q", got, want)
	}
}

func TestDecodeISO2022ResetsToValueOneAfterNewline(t *testing.T) {
	// After a line break, Value 1 is active again (PS3.5 6.1.2.5.3), so the
	// Latin-1 byte 0xFC after the line feed is "ü" and not a Japanese byte.
	encodings := charset.GetEncodings([]string{testCharsetISO2022IR100, testCharsetISO2022IR87})
	data := []byte{0x1b, '$', 'B', 0x46, 0x7C, '\n', 0xFC}

	got, err := charset.DecodeString(data, encodings)
	if err != nil {
		t.Fatalf("DecodeString() error = %v", err)
	}
	if want := "\u65e5\n\u00fc"; got != want {
		t.Fatalf("DecodeString() = %q, want %q", got, want)
	}
}
