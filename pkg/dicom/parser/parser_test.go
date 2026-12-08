// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

//revive:disable:var-naming // package name must match public import path (pkg/dicom/parser)
package parser

import (
	"bytes"
	"compress/flate"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"testing"
	"testing/iotest"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/io/buffer"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/simplifiedchinese"
)

const testCycleSOPInstanceUID = "1.2.3.4"

func TestParseIgnoresZeroTrailingPadding(t *testing.T) {
	var file bytes.Buffer
	file.Write(make([]byte, 128))
	file.WriteString("DICM")
	writeExplicitStringElement(&file, tag.TransferSyntaxUID, "UI", []byte(testExplicitVRLittleLE+"\x00"))
	writeExplicitStringElement(&file, tag.PatientName, "PN", []byte(testPatientName))
	file.Write(make([]byte, 16))

	result, err := Parse(bytes.NewReader(file.Bytes()))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	got, ok := result.Dataset.GetString(tag.PatientName)
	if !ok {
		t.Fatal("PatientName not found")
	}
	if got != testPatientName {
		t.Fatalf("PatientName = %q, want %q", got, testPatientName)
	}
}

const (
	testExplicitVRLittleLE = "1.2.840.10008.1.2.1"
	testExplicitVRBigE     = "1.2.840.10008.1.2.2"
	testImplicitVRLittleLE = "1.2.840.10008.1.2"
	testPatientName        = "Doe^John"
)

// TestReadPreamble tests preamble reading
func TestReadPreamble(t *testing.T) {
	t.Run("ValidPreamble", func(t *testing.T) {
		// Create valid preamble + DICM
		buf := bytes.NewBuffer(nil)
		buf.Write(make([]byte, 128)) // 128 zero bytes
		buf.WriteString("DICM")      // DICM prefix

		ctx := newParseContext()
		ctx.reader = buf
		if err := ctx.readPreamble(); err != nil {
			t.Errorf("readPreamble() error = %v", err)
		}
	})

	t.Run("InvalidDICMPrefix", func(t *testing.T) {
		buf := bytes.NewBuffer(nil)
		buf.Write(make([]byte, 128))
		buf.WriteString("XXXX") // Invalid prefix

		ctx := newParseContext()
		ctx.reader = buf
		if err := ctx.readPreamble(); err == nil {
			t.Error("readPreamble() should return error for invalid DICM prefix")
		}
	})

	t.Run("ShortPreamble", func(t *testing.T) {
		buf := bytes.NewBuffer(nil)
		buf.Write(make([]byte, 50)) // Too short

		ctx := newParseContext()
		ctx.reader = buf
		if err := ctx.readPreamble(); err == nil {
			t.Error("readPreamble() should return error for short preamble")
		}
	})
}

func TestParseDeflatedExplicitVRLittleEndian(t *testing.T) {
	var datasetBuf bytes.Buffer
	writeExplicitStringElement(&datasetBuf, tag.PatientName, "PN", []byte("Deflated^Patient"))

	var compressed bytes.Buffer
	flateWriter, err := flate.NewWriter(&compressed, flate.DefaultCompression)
	if err != nil {
		t.Fatalf("flate.NewWriter() error = %v", err)
	}
	if _, err := flateWriter.Write(datasetBuf.Bytes()); err != nil {
		t.Fatalf("deflate write error = %v", err)
	}
	if err := flateWriter.Close(); err != nil {
		t.Fatalf("deflate close error = %v", err)
	}

	var file bytes.Buffer
	file.Write(make([]byte, 128))
	file.WriteString("DICM")
	writeExplicitStringElement(&file, tag.TransferSyntaxUID, "UI", []byte(transfer.DeflatedExplicitVRLittleEndian.UID().String()+"\x00"))
	file.Write(compressed.Bytes())

	result, err := Parse(bytes.NewReader(file.Bytes()))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	got, ok := result.Dataset.GetString(tag.PatientName)
	if !ok {
		t.Fatal("PatientName not found")
	}
	if got != "Deflated^Patient" {
		t.Fatalf("PatientName = %q, want %q", got, "Deflated^Patient")
	}
}

func TestParseUsesSpecificCharacterSetCodeExtensions(t *testing.T) {
	encodedName, err := japanese.ISO2022JP.NewEncoder().Bytes([]byte("Yamada^日本"))
	if err != nil {
		t.Fatalf("ISO2022JP encode error = %v", err)
	}

	var file bytes.Buffer
	file.Write(make([]byte, 128))
	file.WriteString("DICM")
	writeExplicitStringElement(&file, tag.TransferSyntaxUID, "UI", []byte(testExplicitVRLittleLE+"\x00"))
	writeExplicitStringElement(&file, tag.SpecificCharacterSet, "CS", []byte("ISO 2022 IR 6\\ISO 2022 IR 87"))
	writeExplicitStringElement(&file, tag.PatientName, "PN", encodedName)

	result, err := Parse(bytes.NewReader(file.Bytes()))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	got, ok := result.Dataset.GetString(tag.PatientName)
	if !ok {
		t.Fatal("PatientName not found")
	}
	if got != "Yamada^日本" {
		t.Fatalf("PatientName = %q, want %q", got, "Yamada^日本")
	}
}

func TestParseUsesFallbackEncodingWhenSpecificCharacterSetIsAbsent(t *testing.T) {
	encoded, err := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte("中文"))
	if err != nil {
		t.Fatalf("encode fixture: %v", err)
	}
	var raw bytes.Buffer
	writeImplicitElement(&raw, tag.PatientName.Group(), tag.PatientName.Element(), encoded)
	result, err := Parse(bytes.NewReader(raw.Bytes()),
		WithAssumedTransferSyntax(transfer.ImplicitVRLittleEndian),
		WithFallbackEncodings(simplifiedchinese.GB18030),
	)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if got, ok := result.Dataset.GetString(tag.PatientName); !ok || got != "中文" {
		t.Fatalf("PatientName = %q, %v; want 中文, true", got, ok)
	}
}

func TestParseDecodesDICOMChineseAndKoreanCodeExtensions(t *testing.T) {
	tests := []struct {
		name      string
		character string
		encoded   []byte
		want      string
	}{
		{
			name:      "Chinese IR 58",
			character: "ISO 2022 IR 58",
			encoded:   []byte{'A', 0x1b, '$', ')', 'A', 0xd5, 0xc5, 0xc8, 0xfd, 0x1b, '(', 'B', 'Z'},
			want:      "A张三Z",
		},
		{
			name:      "Korean IR 149",
			character: "ISO 2022 IR 149",
			encoded:   []byte{'A', 0x1b, '$', ')', 'C', 0xb1, 0xe8, 0xc8, 0xf1, 0xc1, 0xdf, 0x1b, '(', 'B', 'Z'},
			want:      "A김희중Z",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var file bytes.Buffer
			file.Write(make([]byte, 128))
			file.WriteString("DICM")
			writeExplicitStringElement(&file, tag.TransferSyntaxUID, "UI", []byte(testExplicitVRLittleLE+"\x00"))
			writeExplicitStringElement(&file, tag.SpecificCharacterSet, "CS", []byte(tt.character))
			writeExplicitStringElement(&file, tag.PatientName, "PN", tt.encoded)

			result, err := Parse(bytes.NewReader(file.Bytes()))
			if err != nil {
				t.Fatalf("Parse() error = %v", err)
			}
			got, ok := result.Dataset.GetString(tag.PatientName)
			if !ok || got != tt.want {
				t.Fatalf("PatientName = %q, %v; want %q", got, ok, tt.want)
			}
		})
	}
}

func TestParseImplicitVRResolvesSignedPixelValueFromPixelRepresentation(t *testing.T) {
	var raw bytes.Buffer
	writeImplicitElement(&raw, 0x0028, 0x0106, []byte{0xff, 0xff})
	writeImplicitElement(&raw, 0x0028, 0x0103, []byte{1, 0}) // Pixel Representation = signed
	result, err := Parse(bytes.NewReader(raw.Bytes()), WithAssumedTransferSyntax(transfer.ImplicitVRLittleEndian))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	elem, ok := result.Dataset.Get(tag.SmallestImagePixelValue)
	if !ok {
		t.Fatal("SmallestImagePixelValue not found")
	}
	signed, ok := elem.(*element.SignedShort)
	if !ok {
		t.Fatalf("SmallestImagePixelValue type = %T, want *element.SignedShort", elem)
	}
	value, err := signed.GetValue(0)
	if err != nil {
		t.Fatalf("GetValue() error = %v", err)
	}
	if value != -1 {
		t.Fatalf("SmallestImagePixelValue = %d, want -1", value)
	}
}

func TestParseImplicitVRResolvesSignedPixelValueInNestedItem(t *testing.T) {
	var raw bytes.Buffer
	writeImplicitElement(&raw, tag.PixelRepresentation.Group(), tag.PixelRepresentation.Element(), []byte{1, 0})
	var item bytes.Buffer
	writeImplicitElement(&item, tag.SmallestImagePixelValue.Group(), tag.SmallestImagePixelValue.Element(), []byte{0xff, 0xff})
	writeImplicitSequence(&raw, tag.RequestAttributesSequence, item.Bytes())

	result, err := Parse(bytes.NewReader(raw.Bytes()), WithAssumedTransferSyntax(transfer.ImplicitVRLittleEndian))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	seq, ok := result.Dataset.Get(tag.RequestAttributesSequence)
	if !ok {
		t.Fatal("RequestAttributesSequence not found")
	}
	sequence, ok := seq.(*dataset.Sequence)
	if !ok || sequence.Count() != 1 {
		t.Fatalf("sequence = %T, count %d; want one item", seq, sequence.Count())
	}
	nested, ok := sequence.GetItem(0).Get(tag.SmallestImagePixelValue)
	if !ok {
		t.Fatal("nested SmallestImagePixelValue not found")
	}
	signed, ok := nested.(*element.SignedShort)
	if !ok {
		t.Fatalf("nested value type = %T, want *element.SignedShort", nested)
	}
	value, err := signed.GetValue(0)
	if err != nil || value != -1 {
		t.Fatalf("nested value = %d, error %v; want -1", value, err)
	}
}

func TestParseImplicitVRResolvesSignedLUTDescriptor(t *testing.T) {
	var raw bytes.Buffer
	writeImplicitElement(&raw, 0x0028, 0x0103, []byte{1, 0}) // Pixel Representation = signed
	// LUT Descriptor {3, -1, 8}: entries=3, first mapped=-1, bits=8.
	writeImplicitElement(&raw, 0x0028, 0x3002, []byte{3, 0, 0xff, 0xff, 8, 0})
	result, err := Parse(bytes.NewReader(raw.Bytes()), WithAssumedTransferSyntax(transfer.ImplicitVRLittleEndian))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	elem, ok := result.Dataset.Get(tag.LUTDescriptor)
	if !ok {
		t.Fatal("LUTDescriptor not found")
	}
	signed, ok := elem.(*element.SignedShort)
	if !ok {
		t.Fatalf("LUTDescriptor type = %T, want *element.SignedShort", elem)
	}
	values, err := signed.GetValues()
	if err != nil {
		t.Fatalf("GetValues() error = %v", err)
	}
	if len(values) != 3 || values[0] != 3 || values[1] != -1 || values[2] != 8 {
		t.Fatalf("LUTDescriptor = %v, want [3 -1 8]", values)
	}
}

func TestParseCreatesTypedDecimalStringForDS(t *testing.T) {
	var raw bytes.Buffer
	writeImplicitElement(&raw, tag.RescaleSlope.Group(), tag.RescaleSlope.Element(), []byte("1.5 "))
	result, err := Parse(bytes.NewReader(raw.Bytes()), WithAssumedTransferSyntax(transfer.ImplicitVRLittleEndian))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	elem, ok := result.Dataset.Get(tag.RescaleSlope)
	if !ok {
		t.Fatal("RescaleSlope not found")
	}
	decimal, ok := elem.(*element.DecimalString)
	if !ok {
		t.Fatalf("RescaleSlope type = %T, want *element.DecimalString", elem)
	}
	value, err := decimal.GetFloat(0)
	if err != nil {
		t.Fatalf("RescaleSlope.GetFloat() error = %v", err)
	}
	if value != 1.5 {
		t.Fatalf("RescaleSlope = %v, want 1.5", value)
	}
}

func TestParseExplicitVRRemainsAuthoritativeForPixelValue(t *testing.T) {
	var file bytes.Buffer
	file.Write(make([]byte, 128))
	file.WriteString("DICM")
	writeExplicitStringElement(&file, tag.TransferSyntaxUID, "UI", []byte(testExplicitVRLittleLE+"\x00"))
	writeExplicitStringElement(&file, tag.PixelRepresentation, "US", []byte{1, 0})
	writeExplicitStringElement(&file, tag.SmallestImagePixelValue, "US", []byte{0xff, 0xff})
	result, err := Parse(bytes.NewReader(file.Bytes()))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	elem, ok := result.Dataset.Get(tag.SmallestImagePixelValue)
	if !ok {
		t.Fatal("SmallestImagePixelValue not found")
	}
	if _, ok := elem.(*element.UnsignedShort); !ok {
		t.Fatalf("SmallestImagePixelValue type = %T, want *element.UnsignedShort", elem)
	}
}

func writeExplicitStringElement(buf *bytes.Buffer, tg *tag.Tag, vrCode string, value []byte) {
	_ = binary.Write(buf, binary.LittleEndian, tg.Group())
	_ = binary.Write(buf, binary.LittleEndian, tg.Element())
	buf.WriteString(vrCode)
	_ = binary.Write(buf, binary.LittleEndian, uint16(len(value)))
	buf.Write(value)
}

func writeExplicitLongValueElement(buf *bytes.Buffer, tg *tag.Tag, vrCode string, value []byte) {
	_ = binary.Write(buf, binary.LittleEndian, tg.Group())
	_ = binary.Write(buf, binary.LittleEndian, tg.Element())
	buf.WriteString(vrCode)
	_ = binary.Write(buf, binary.LittleEndian, uint16(0))
	_ = binary.Write(buf, binary.LittleEndian, uint32(len(value)))
	buf.Write(value)
}

func writeImplicitSequence(buf *bytes.Buffer, tg *tag.Tag, item []byte) {
	_ = binary.Write(buf, binary.LittleEndian, tg.Group())
	_ = binary.Write(buf, binary.LittleEndian, tg.Element())
	_ = binary.Write(buf, binary.LittleEndian, uint32(0xFFFFFFFF))
	_ = binary.Write(buf, binary.LittleEndian, uint16(0xFFFE))
	_ = binary.Write(buf, binary.LittleEndian, uint16(0xE000))
	_ = binary.Write(buf, binary.LittleEndian, uint32(len(item)))
	buf.Write(item)
	_ = binary.Write(buf, binary.LittleEndian, uint16(0xFFFE))
	_ = binary.Write(buf, binary.LittleEndian, uint16(0xE0DD))
	_ = binary.Write(buf, binary.LittleEndian, uint32(0))
}

type cancelAfterFirstReadSeeker struct {
	*bytes.Reader
	cancel context.CancelFunc
	reads  int
}

func (r *cancelAfterFirstReadSeeker) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	r.reads++
	if r.reads == 1 {
		r.cancel()
	}
	return n, err
}

func rawExplicitDataset() []byte {
	var buf bytes.Buffer
	writeExplicitStringElement(&buf, tag.PatientName, "PN", []byte(testPatientName))
	return buf.Bytes()
}

func TestParseExplicitVRRestoresVeryLongNumericElements(t *testing.T) {
	tests := []struct {
		name   string
		tag    *tag.Tag
		vrCode string
		write  func(*bytes.Buffer)
		assert func(*testing.T, element.Element)
	}{
		{
			name:   "signed very long",
			tag:    tag.New(0x0011, 0x1010),
			vrCode: "SV",
			write: func(buf *bytes.Buffer) {
				_ = binary.Write(buf, binary.LittleEndian, int64(-9223372036854775807))
			},
			assert: func(t *testing.T, elem element.Element) {
				t.Helper()
				typed, ok := elem.(*element.SignedVeryLong)
				if !ok {
					t.Fatalf("element type = %T, want *element.SignedVeryLong", elem)
				}
				values, err := typed.GetValues()
				if err != nil {
					t.Fatalf("GetValues() error = %v", err)
				}
				if len(values) != 1 || values[0] != -9223372036854775807 {
					t.Fatalf("values = %v, want [-9223372036854775807]", values)
				}
			},
		},
		{
			name:   "unsigned very long",
			tag:    tag.New(0x0011, 0x1011),
			vrCode: "UV",
			write: func(buf *bytes.Buffer) {
				_ = binary.Write(buf, binary.LittleEndian, uint64(18446744073709551614))
			},
			assert: func(t *testing.T, elem element.Element) {
				t.Helper()
				typed, ok := elem.(*element.UnsignedVeryLong)
				if !ok {
					t.Fatalf("element type = %T, want *element.UnsignedVeryLong", elem)
				}
				values, err := typed.GetValues()
				if err != nil {
					t.Fatalf("GetValues() error = %v", err)
				}
				if len(values) != 1 || values[0] != 18446744073709551614 {
					t.Fatalf("values = %v, want [18446744073709551614]", values)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var value bytes.Buffer
			tt.write(&value)

			var raw bytes.Buffer
			writeExplicitLongValueElement(&raw, tt.tag, tt.vrCode, value.Bytes())

			result, err := Parse(bytes.NewReader(raw.Bytes()),
				WithAssumedTransferSyntax(transfer.ExplicitVRLittleEndian),
			)
			if err != nil {
				t.Fatalf("Parse() error = %v", err)
			}
			elem, ok := result.Dataset.Get(tt.tag)
			if !ok {
				t.Fatalf("tag %s not found", tt.tag)
			}
			tt.assert(t, elem)
		})
	}
}

func rawExplicitDatasetLongerThanPreambleProbe() []byte {
	var buf bytes.Buffer
	writeExplicitStringElement(&buf, tag.PatientName, "PN", []byte(testPatientName))
	longValue := bytes.Repeat([]byte{'A'}, 160)
	writeExplicitStringElement(&buf, tag.StudyDescription, "LO", longValue)
	return buf.Bytes()
}

func TestParseWithContextCanceledAfterSeekableProbe(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	reader := &cancelAfterFirstReadSeeker{
		Reader: bytes.NewReader(rawExplicitDatasetLongerThanPreambleProbe()),
		cancel: cancel,
	}

	_, err := Parse(reader,
		WithContext(ctx),
		WithAssumedTransferSyntax(transfer.ExplicitVRLittleEndian),
	)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Parse() error = %v, want context.Canceled", err)
	}
}

func TestParseWithNilContextUsesBackground(t *testing.T) {
	var result *ParseResult
	var err error
	var nilContext context.Context
	func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				t.Fatalf("Parse() panicked with nil context: %v", recovered)
			}
		}()
		result, err = Parse(bytes.NewReader(rawExplicitDataset()),
			WithContext(nilContext),
			WithAssumedTransferSyntax(transfer.ExplicitVRLittleEndian),
		)
	}()
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	got, ok := result.Dataset.GetString(tag.PatientName)
	if !ok {
		t.Fatal("PatientName not found")
	}
	if got != testPatientName {
		t.Fatalf("PatientName = %q, want %q", got, testPatientName)
	}
}

// TestReadTag tests tag reading
func TestReadTag(t *testing.T) {
	t.Run("ReadValidTag", func(t *testing.T) {
		buf := bytes.NewBuffer(nil)
		_ = binary.Write(buf, binary.LittleEndian, uint16(0x0002)) // Group
		_ = binary.Write(buf, binary.LittleEndian, uint16(0x0000)) // Element

		ctx := newParseContext()
		ctx.reader = buf
		ctx.byteOrder = binary.LittleEndian

		tag, err := ctx.readTag()
		if err != nil {
			t.Fatalf("readTag() error = %v", err)
		}

		if tag.Group() != 0x0002 {
			t.Errorf("tag.Group() = %04X, want 0002", tag.Group())
		}
		if tag.Element() != 0x0000 {
			t.Errorf("tag.Element() = %04X, want 0000", tag.Element())
		}
	})

	t.Run("ReadTagBigEndian", func(t *testing.T) {
		buf := bytes.NewBuffer(nil)
		_ = binary.Write(buf, binary.BigEndian, uint16(0x0002))
		_ = binary.Write(buf, binary.BigEndian, uint16(0x0010))

		ctx := newParseContext()
		ctx.reader = buf
		ctx.byteOrder = binary.BigEndian

		tag, err := ctx.readTag()
		if err != nil {
			t.Fatalf("readTag() error = %v", err)
		}

		if tag.Group() != 0x0002 || tag.Element() != 0x0010 {
			t.Errorf("tag = %s, want (0002,0010)", tag)
		}
	})

	t.Run("ReadTagEOF", func(t *testing.T) {
		buf := bytes.NewBuffer([]byte{0x00}) // Too short

		ctx := newParseContext()
		ctx.reader = buf
		ctx.byteOrder = binary.LittleEndian

		_, err := ctx.readTag()
		if err == nil {
			t.Error("readTag() should return error for EOF")
		}
	})
}

// TestReadValueData verifies the chunked exact read used for element values.
func TestReadValueData(t *testing.T) {
	t.Run("ExactMultiChunk", func(t *testing.T) {
		payload := make([]byte, 3*parseReadBufferSize+17)
		for i := range payload {
			payload[i] = byte(i % 251)
		}
		ctx := newParseContext()
		// OneByteReader forces many short reads, the case that made the old
		// io.ReadAll path allocate growing chunks and a final copy.
		ctx.reader = iotest.OneByteReader(bytes.NewReader(payload))

		data, err := ctx.readValueData(uint32(len(payload)))
		if err != nil {
			t.Fatalf("readValueData() error = %v", err)
		}
		if !bytes.Equal(data, payload) {
			t.Fatalf("readValueData() returned %d bytes, want %d identical bytes", len(data), len(payload))
		}
	})

	t.Run("SmallerThanChunk", func(t *testing.T) {
		payload := []byte("exact value")
		ctx := newParseContext()
		ctx.reader = bytes.NewReader(payload)

		data, err := ctx.readValueData(uint32(len(payload)))
		if err != nil {
			t.Fatalf("readValueData() error = %v", err)
		}
		if !bytes.Equal(data, payload) {
			t.Fatalf("readValueData() = %q, want %q", data, payload)
		}
	})

	t.Run("DeclaredLongerThanStream", func(t *testing.T) {
		ctx := newParseContext()
		ctx.reader = bytes.NewReader(make([]byte, 100))

		_, err := ctx.readValueData(parseReadBufferSize * 2)
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("readValueData() error = %v, want io.ErrUnexpectedEOF", err)
		}
	})

	t.Run("DeclaredValueOnEmptyStream", func(t *testing.T) {
		ctx := newParseContext()
		ctx.reader = bytes.NewReader(nil)

		_, err := ctx.readValueData(4)
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("readValueData() error = %v, want io.ErrUnexpectedEOF", err)
		}
	})

	t.Run("ZeroLength", func(t *testing.T) {
		ctx := newParseContext()
		ctx.reader = bytes.NewReader(nil)

		data, err := ctx.readValueData(0)
		if err != nil {
			t.Fatalf("readValueData(0) error = %v", err)
		}
		if len(data) != 0 {
			t.Fatalf("readValueData(0) returned %d bytes, want 0", len(data))
		}
	})
}

// TestReadVR tests VR reading
func TestReadVR(t *testing.T) {
	t.Run("ExplicitVR", func(t *testing.T) {
		buf := bytes.NewBuffer([]byte("PN"))

		ctx := newParseContext()
		ctx.reader = buf
		ctx.isExplicitVR = true

		vr, err := ctx.readVR(tag.PatientName)
		if err != nil {
			t.Fatalf("readVR() error = %v", err)
		}

		if vr.String() != "PN" {
			t.Errorf("vr = %s, want PN", vr)
		}
	})

	t.Run("ImplicitVR", func(t *testing.T) {
		ctx := newParseContext()
		ctx.isExplicitVR = false

		vrResult, err := ctx.readVR(tag.PatientName)
		if err != nil {
			t.Fatalf("readVR() error = %v", err)
		}

		// Should automatically use default dictionary and return PN
		if vrResult.Code() != "PN" {
			t.Errorf("vr = %s, want PN", vrResult)
		}
	})
}

// TestReadLength tests length reading
func TestReadLength(t *testing.T) {
	t.Run("ExplicitVR16BitLength", func(t *testing.T) {
		buf := bytes.NewBuffer(nil)
		_ = binary.Write(buf, binary.LittleEndian, uint16(100))

		ctx := newParseContext()
		ctx.reader = buf
		ctx.byteOrder = binary.LittleEndian
		ctx.isExplicitVR = true

		length, err := ctx.readLength(vr.PN)
		if err != nil {
			t.Fatalf("readLength() error = %v", err)
		}

		if length != 100 {
			t.Errorf("length = %d, want 100", length)
		}
	})

	t.Run("ExplicitVR32BitLength", func(t *testing.T) {
		buf := bytes.NewBuffer(nil)
		_ = binary.Write(buf, binary.LittleEndian, uint16(0)) // Reserved
		_ = binary.Write(buf, binary.LittleEndian, uint32(1000))

		ctx := newParseContext()
		ctx.reader = buf
		ctx.byteOrder = binary.LittleEndian
		ctx.isExplicitVR = true

		length, err := ctx.readLength(vr.SQ)
		if err != nil {
			t.Fatalf("readLength() error = %v", err)
		}

		if length != 1000 {
			t.Errorf("length = %d, want 1000", length)
		}
	})

	t.Run("ImplicitVR", func(t *testing.T) {
		buf := bytes.NewBuffer(nil)
		_ = binary.Write(buf, binary.LittleEndian, uint32(2000))

		ctx := newParseContext()
		ctx.reader = buf
		ctx.byteOrder = binary.LittleEndian
		ctx.isExplicitVR = false

		length, err := ctx.readLength(vr.PN)
		if err != nil {
			t.Fatalf("readLength() error = %v", err)
		}

		if length != 2000 {
			t.Errorf("length = %d, want 2000", length)
		}
	})

	t.Run("UndefinedLength", func(t *testing.T) {
		buf := bytes.NewBuffer(nil)
		_ = binary.Write(buf, binary.LittleEndian, uint16(0)) // Reserved
		_ = binary.Write(buf, binary.LittleEndian, uint32(0xFFFFFFFF))

		ctx := newParseContext()
		ctx.reader = buf
		ctx.byteOrder = binary.LittleEndian
		ctx.isExplicitVR = true

		length, err := ctx.readLength(vr.SQ)
		if err != nil {
			t.Fatalf("readLength() error = %v", err)
		}

		if length != 0xFFFFFFFF {
			t.Errorf("length = %08X, want FFFFFFFF", length)
		}
	})
}

func TestParseRawDatasetRequiresAssumedTransferSyntax(t *testing.T) {
	raw := bytes.NewBuffer(nil)
	_ = binary.Write(raw, binary.BigEndian, uint16(0x0028))
	_ = binary.Write(raw, binary.BigEndian, uint16(0x0010))
	raw.WriteString("US")
	_ = binary.Write(raw, binary.BigEndian, uint16(2))
	_ = binary.Write(raw, binary.BigEndian, uint16(123))

	if _, err := Parse(bytes.NewReader(raw.Bytes())); err == nil {
		t.Fatal("Parse() error = nil, want error for raw dataset without assumed transfer syntax")
	}

	result, err := Parse(bytes.NewReader(raw.Bytes()), WithAssumedTransferSyntax(transfer.ExplicitVRBigEndian))
	if err != nil {
		t.Fatalf("Parse() with assumed transfer syntax error = %v", err)
	}
	if result.Format != FormatDICOM3NoFileMetaInfo {
		t.Fatalf("Format = %s, want %s", result.Format, FormatDICOM3NoFileMetaInfo)
	}

	rows, err := result.Dataset.GetUInt16(tag.Rows, 0)
	if err != nil {
		t.Fatalf("GetUInt16(Rows) error = %v", err)
	}
	if rows != 123 {
		t.Fatalf("Rows = %d, want 123", rows)
	}
}

// TestParseWithOptions tests parser options
func TestParseWithOptions(t *testing.T) {
	t.Run("WithMaxElementSize", func(t *testing.T) {
		ctx := newParseContext(WithMaxElementSize(1000))
		if ctx.maxElementSize != 1000 {
			t.Errorf("maxElementSize = %d, want 1000", ctx.maxElementSize)
		}
	})

	t.Run("WithStopAtTag", func(t *testing.T) {
		stopTag := tag.PixelData
		ctx := newParseContext(WithStopAtTag(stopTag))
		if ctx.stopAtTag != stopTag {
			t.Errorf("stopAtTag = %v, want %v", ctx.stopAtTag, stopTag)
		}
	})
}

// createMiniDICOM creates a minimal valid DICOM file for testing
func createMiniDICOM() *bytes.Buffer {
	buf := bytes.NewBuffer(nil)

	// Preamble + DICM
	buf.Write(make([]byte, 128))
	buf.WriteString("DICM")

	// File Meta Information Group Length (0002,0000) - UL, Explicit VR
	_ = binary.Write(buf, binary.LittleEndian, uint16(0x0002)) // Group
	_ = binary.Write(buf, binary.LittleEndian, uint16(0x0000)) // Element
	buf.WriteString("UL")                                      // VR
	_ = binary.Write(buf, binary.LittleEndian, uint16(4))      // Length
	_ = binary.Write(buf, binary.LittleEndian, uint32(100))    // Value (placeholder)

	// Transfer Syntax UID (0002,0010) - UI, Explicit VR
	_ = binary.Write(buf, binary.LittleEndian, uint16(0x0002)) // Group
	_ = binary.Write(buf, binary.LittleEndian, uint16(0x0010)) // Element
	buf.WriteString("UI")                                      // VR
	tsUID := testExplicitVRLittleLE                            // Explicit VR Little Endian
	_ = binary.Write(buf, binary.LittleEndian, uint16(len(tsUID)))
	buf.WriteString(tsUID)

	// Patient Name (0010,0010) - PN, Explicit VR
	_ = binary.Write(buf, binary.LittleEndian, uint16(0x0010)) // Group
	_ = binary.Write(buf, binary.LittleEndian, uint16(0x0010)) // Element
	buf.WriteString("PN")                                      // VR
	name := testPatientName
	_ = binary.Write(buf, binary.LittleEndian, uint16(len(name)))
	buf.WriteString(name)

	return buf
}

func createBigEndianMiniDICOM() *bytes.Buffer {
	buf := bytes.NewBuffer(nil)

	// Preamble + DICM
	buf.Write(make([]byte, 128))
	buf.WriteString("DICM")

	// File Meta Information Group Length (0002,0000) - UL, Explicit VR Little Endian.
	_ = binary.Write(buf, binary.LittleEndian, uint16(0x0002))
	_ = binary.Write(buf, binary.LittleEndian, uint16(0x0000))
	buf.WriteString("UL")
	_ = binary.Write(buf, binary.LittleEndian, uint16(4))
	_ = binary.Write(buf, binary.LittleEndian, uint32(30))

	// Transfer Syntax UID (0002,0010) - UI, Explicit VR Little Endian.
	_ = binary.Write(buf, binary.LittleEndian, uint16(0x0002))
	_ = binary.Write(buf, binary.LittleEndian, uint16(0x0010))
	buf.WriteString("UI")
	_ = binary.Write(buf, binary.LittleEndian, uint16(len(testExplicitVRBigE)))
	buf.WriteString(testExplicitVRBigE)

	// Dataset encoded as Explicit VR Big Endian.
	_ = binary.Write(buf, binary.BigEndian, uint16(0x0028)) // Rows
	_ = binary.Write(buf, binary.BigEndian, uint16(0x0010))
	buf.WriteString("US")
	_ = binary.Write(buf, binary.BigEndian, uint16(2))
	_ = binary.Write(buf, binary.BigEndian, uint16(1))

	_ = binary.Write(buf, binary.BigEndian, uint16(0x0028)) // Columns
	_ = binary.Write(buf, binary.BigEndian, uint16(0x0011))
	buf.WriteString("US")
	_ = binary.Write(buf, binary.BigEndian, uint16(2))
	_ = binary.Write(buf, binary.BigEndian, uint16(0x1234))

	return buf
}

// TestParseMiniDICOM tests parsing a minimal DICOM file
func TestParseMiniDICOM(t *testing.T) {
	buf := createMiniDICOM()

	result, err := Parse(buf)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	if result == nil {
		t.Fatal("Parse() returned nil result")
	}

	// Check FileMetaInformation
	if result.FileMetaInformation == nil {
		t.Fatal("FileMetaInformation should not be nil")
	}

	// Check for Transfer Syntax UID in meta info
	tsUID, exists := result.FileMetaInformation.TransferSyntaxUID()
	if !exists {
		t.Error("FileMetaInformation should contain TransferSyntaxUID")
	}
	if tsUID != testExplicitVRLittleLE {
		t.Errorf("TransferSyntaxUID = %q, want %q", tsUID, testExplicitVRLittleLE)
	}

	// Check Dataset
	if result.Dataset == nil {
		t.Fatal("Dataset should not be nil")
	}

	// Check for Patient Name in main dataset
	name, exists := result.Dataset.GetString(tag.PatientName)
	if !exists {
		t.Error("Dataset should contain PatientName")
	}
	if name != testPatientName {
		t.Errorf("PatientName = %q, want %q", name, "Doe^John")
	}
}

func TestParseBigEndianFirstDatasetTag(t *testing.T) {
	result, err := Parse(createBigEndianMiniDICOM())
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	if result.TransferSyntax == nil {
		t.Fatal("TransferSyntax should not be nil")
	}
	if got := result.TransferSyntax.UID().String(); got != testExplicitVRBigE {
		t.Fatalf("TransferSyntax UID = %s, want %s", got, testExplicitVRBigE)
	}

	rows, err := result.Dataset.GetUInt16(tag.Rows, 0)
	if err != nil {
		t.Fatalf("Rows read failed: %v", err)
	}
	if rows != 1 {
		t.Fatalf("Rows = %d, want 1", rows)
	}

	cols, err := result.Dataset.GetUInt16(tag.Columns, 0)
	if err != nil {
		t.Fatalf("Columns read failed: %v", err)
	}
	if cols != 0x1234 {
		t.Fatalf("Columns = 0x%04X, want 0x1234", cols)
	}
}

func TestParseSetsDatasetInternalTransferSyntax(t *testing.T) {
	result, err := Parse(createMiniDICOM())
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	dsTS := result.Dataset.InternalTransferSyntax()
	if dsTS == nil {
		t.Fatal("Dataset.InternalTransferSyntax() should not be nil")
	}
	if got := dsTS.UID().String(); got != result.TransferSyntax.UID().String() {
		t.Fatalf("Dataset TS = %s, want %s", got, result.TransferSyntax.UID().String())
	}
}

func TestParseUsesConfiguredTransferSyntaxRegistry(t *testing.T) {
	registry := transfer.NewRegistry()
	replacement := transfer.NewBuilder(transfer.ExplicitVRLittleEndian.UID()).
		SetExplicitVR(true).
		Build()
	if _, err := registry.Replace(replacement); err != nil {
		t.Fatalf("Registry.Replace() error = %v", err)
	}

	result, err := Parse(createMiniDICOM(), WithTransferSyntaxRegistry(registry))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if result.TransferSyntax != replacement {
		t.Fatal("Parse() did not use the configured Transfer Syntax Registry")
	}
	if result.Dataset.InternalTransferSyntax() != replacement {
		t.Fatal("Dataset did not retain the configured Transfer Syntax object")
	}
}

func TestParseNoPreambleDICOM(t *testing.T) {
	full := createMiniDICOM().Bytes()
	if len(full) <= 132 {
		t.Fatal("test fixture too short")
	}

	noPreamble := bytes.NewReader(full[132:])
	result, err := Parse(noPreamble)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	if result.Format != FormatDICOM3NoPreamble {
		t.Fatalf("Format = %s, want %s", result.Format, FormatDICOM3NoPreamble)
	}

	name, exists := result.Dataset.GetString(tag.PatientName)
	if !exists {
		t.Fatal("Dataset should contain PatientName")
	}
	if name != testPatientName {
		t.Fatalf("PatientName = %q, want %q", name, testPatientName)
	}
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func TestParseStopAtTagStopsBeforePayload(t *testing.T) {
	buf := createMiniDICOM()

	// Add a large Pixel Data element after Patient Name.
	_ = binary.Write(buf, binary.LittleEndian, uint16(0x7FE0))
	_ = binary.Write(buf, binary.LittleEndian, uint16(0x0010))
	buf.WriteString("OB")
	_ = binary.Write(buf, binary.LittleEndian, uint16(0)) // Reserved

	pixelData := make([]byte, 1024*1024)
	_ = binary.Write(buf, binary.LittleEndian, uint32(len(pixelData)))
	buf.Write(pixelData)

	cr := &countingReader{r: bytes.NewReader(buf.Bytes())}
	result, err := Parse(cr, WithStopAtTag(tag.PixelData))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	if !result.IsPartial {
		t.Fatal("IsPartial should be true when stopAtTag stops parsing early")
	}

	if _, exists := result.Dataset.Get(tag.PixelData); exists {
		t.Fatal("PixelData should not be present when stopping at PixelData")
	}

	if cr.n >= int64(len(buf.Bytes())) {
		t.Fatalf("expected early termination to avoid full read, read=%d total=%d", cr.n, len(buf.Bytes()))
	}
}

func TestCreateElementSupportsAttributeAndBinaryVRs(t *testing.T) {
	ctx := newParseContext()
	testTag := tag.New(0x0008, 0x0001)

	tests := []struct {
		name string
		vr   *vr.VR
		data []byte
		want any
	}{
		{"AT", vr.AT, []byte{0x10, 0x00, 0x10, 0x00}, (*element.AttributeTag)(nil)},
		{"OD", vr.OD, make([]byte, 8), (*element.OtherDouble)(nil)},
		{"OF", vr.OF, make([]byte, 4), (*element.OtherFloat)(nil)},
		{"OL", vr.OL, make([]byte, 4), (*element.OtherLong)(nil)},
		{"OV", vr.OV, make([]byte, 8), (*element.OtherVeryLong)(nil)},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			el, err := ctx.createElement(testTag, tc.vr, buffer.NewMemory(tc.data))
			if err != nil {
				t.Fatalf("createElement() error = %v", err)
			}

			switch tc.want.(type) {
			case *element.AttributeTag:
				if _, ok := el.(*element.AttributeTag); !ok {
					t.Fatalf("got %T, want *element.AttributeTag", el)
				}
			case *element.OtherDouble:
				if _, ok := el.(*element.OtherDouble); !ok {
					t.Fatalf("got %T, want *element.OtherDouble", el)
				}
			case *element.OtherFloat:
				if _, ok := el.(*element.OtherFloat); !ok {
					t.Fatalf("got %T, want *element.OtherFloat", el)
				}
			case *element.OtherLong:
				if _, ok := el.(*element.OtherLong); !ok {
					t.Fatalf("got %T, want *element.OtherLong", el)
				}
			case *element.OtherVeryLong:
				if _, ok := el.(*element.OtherVeryLong); !ok {
					t.Fatalf("got %T, want *element.OtherVeryLong", el)
				}
			}
		})
	}
}

// TestParseInvalidFile tests error handling
func TestParseInvalidFile(t *testing.T) {
	t.Run("EmptyFile", func(t *testing.T) {
		buf := bytes.NewBuffer(nil)
		_, err := Parse(buf)
		if err == nil {
			t.Error("Parse() should return error for empty file")
		}
	})

	t.Run("NoDICMPrefix", func(t *testing.T) {
		buf := bytes.NewBuffer(nil)
		buf.Write(make([]byte, 128))
		buf.WriteString("XXXX")

		_, err := Parse(buf)
		if err == nil {
			t.Error("Parse() should return error for invalid DICM prefix")
		}
	})

	t.Run("TruncatedFile", func(t *testing.T) {
		// Create file with preamble and DICM but incomplete element
		buf := bytes.NewBuffer(nil)
		buf.Write(make([]byte, 128))
		buf.WriteString("DICM")

		// Start of Group 0002 element, but incomplete (no VR or value)
		_ = binary.Write(buf, binary.LittleEndian, uint16(0x0002)) // Group
		_ = binary.Write(buf, binary.LittleEndian, uint16(0x0000)) // Element
		// Missing VR and value - EOF will occur when trying to read VR

		_, err := Parse(buf)
		if err == nil {
			t.Error("Parse() should return error for truncated file with incomplete element")
		}
	})
}

// TestSequenceReading tests reading sequences with defined and undefined lengths
func TestSequenceReading(t *testing.T) {
	t.Run("UndefinedLengthSequence", func(t *testing.T) {
		buf := bytes.NewBuffer(nil)

		// Preamble + DICM
		buf.Write(make([]byte, 128))
		buf.WriteString("DICM")

		// Transfer Syntax UID (0002,0010) - required meta element
		_ = binary.Write(buf, binary.LittleEndian, uint16(0x0002))
		_ = binary.Write(buf, binary.LittleEndian, uint16(0x0010))
		buf.WriteString("UI")
		tsUID := testExplicitVRLittleLE
		_ = binary.Write(buf, binary.LittleEndian, uint16(len(tsUID)))
		buf.WriteString(tsUID)

		// Sequence element with undefined length (SQ)
		_ = binary.Write(buf, binary.LittleEndian, uint16(0x0008))     // Group
		_ = binary.Write(buf, binary.LittleEndian, uint16(0x1140))     // Element (Referenced Image Sequence)
		buf.WriteString("SQ")                                          // VR
		_ = binary.Write(buf, binary.LittleEndian, uint16(0))          // Reserved
		_ = binary.Write(buf, binary.LittleEndian, uint32(0xFFFFFFFF)) // Undefined length

		// Item 1 (FFFE,E000) with defined length
		_ = binary.Write(buf, binary.LittleEndian, uint16(0xFFFE))
		_ = binary.Write(buf, binary.LittleEndian, uint16(0xE000))
		itemData := bytes.NewBuffer(nil)
		// Add SOP Instance UID in item
		_ = binary.Write(itemData, binary.LittleEndian, uint16(0x0008))
		_ = binary.Write(itemData, binary.LittleEndian, uint16(0x1155))
		itemData.WriteString("UI")
		sopUID := testCycleSOPInstanceUID
		_ = binary.Write(itemData, binary.LittleEndian, uint16(len(sopUID)))
		itemData.WriteString(sopUID)
		_ = binary.Write(buf, binary.LittleEndian, uint32(itemData.Len()))
		buf.Write(itemData.Bytes())

		// Sequence Delimitation Item (FFFE,E0DD)
		_ = binary.Write(buf, binary.LittleEndian, uint16(0xFFFE))
		_ = binary.Write(buf, binary.LittleEndian, uint16(0xE0DD))
		_ = binary.Write(buf, binary.LittleEndian, uint32(0))

		result, err := Parse(buf)
		if err != nil {
			t.Fatalf("Parse() error = %v", err)
		}

		// Check sequence exists in main dataset
		elem, exists := result.Dataset.Get(tag.New(0x0008, 0x1140))
		if !exists {
			t.Fatal("Sequence element should exist")
		}

		seq, ok := elem.(*dataset.Sequence)
		if !ok {
			t.Fatal("Element should be a Sequence")
		}

		if seq.Count() != 1 {
			t.Errorf("Sequence should have 1 item, got %d", seq.Count())
		}
	})

	t.Run("DefinedLengthSequence", func(t *testing.T) {
		buf := bytes.NewBuffer(nil)

		// Preamble + DICM
		buf.Write(make([]byte, 128))
		buf.WriteString("DICM")

		// Transfer Syntax UID (0002,0010)
		_ = binary.Write(buf, binary.LittleEndian, uint16(0x0002))
		_ = binary.Write(buf, binary.LittleEndian, uint16(0x0010))
		buf.WriteString("UI")
		tsUID := testExplicitVRLittleLE
		_ = binary.Write(buf, binary.LittleEndian, uint16(len(tsUID)))
		buf.WriteString(tsUID)

		// Build sequence data first to know its length
		seqData := bytes.NewBuffer(nil)

		// Item 1 (FFFE,E000) with defined length
		_ = binary.Write(seqData, binary.LittleEndian, uint16(0xFFFE))
		_ = binary.Write(seqData, binary.LittleEndian, uint16(0xE000))
		itemData := bytes.NewBuffer(nil)
		// Add SOP Instance UID in item
		_ = binary.Write(itemData, binary.LittleEndian, uint16(0x0008))
		_ = binary.Write(itemData, binary.LittleEndian, uint16(0x1155))
		itemData.WriteString("UI")
		sopUID := testCycleSOPInstanceUID
		_ = binary.Write(itemData, binary.LittleEndian, uint16(len(sopUID)))
		itemData.WriteString(sopUID)
		_ = binary.Write(seqData, binary.LittleEndian, uint32(itemData.Len()))
		seqData.Write(itemData.Bytes())

		// Now write sequence element with defined length
		_ = binary.Write(buf, binary.LittleEndian, uint16(0x0008))
		_ = binary.Write(buf, binary.LittleEndian, uint16(0x1140))
		buf.WriteString("SQ")
		_ = binary.Write(buf, binary.LittleEndian, uint16(0))
		_ = binary.Write(buf, binary.LittleEndian, uint32(seqData.Len()))
		buf.Write(seqData.Bytes())

		result, err := Parse(buf)
		if err != nil {
			t.Fatalf("Parse() error = %v", err)
		}

		// Check sequence exists in main dataset
		elem, exists := result.Dataset.Get(tag.New(0x0008, 0x1140))
		if !exists {
			t.Fatal("Sequence element should exist")
		}

		seq, ok := elem.(*dataset.Sequence)
		if !ok {
			t.Fatal("Element should be a Sequence")
		}

		if seq.Count() != 1 {
			t.Errorf("Sequence should have 1 item, got %d", seq.Count())
		}

		// Verify item content
		item := seq.GetItem(0)
		if item == nil {
			t.Fatal("Item should not be nil")
		}

		sopUIDElem, exists := item.Get(tag.New(0x0008, 0x1155))
		if !exists {
			t.Fatal("SOP Instance UID should exist in item")
		}

		if sopUIDElem.Tag().ToUint32() != 0x00081155 {
			t.Errorf("Wrong tag: %s", sopUIDElem.Tag())
		}
	})

	t.Run("DefinedLengthSequenceWithLargeItemValue_StreamParsing", func(t *testing.T) {
		buf := bytes.NewBuffer(nil)

		// Preamble + DICM
		buf.Write(make([]byte, 128))
		buf.WriteString("DICM")

		// Transfer Syntax UID (0002,0010)
		_ = binary.Write(buf, binary.LittleEndian, uint16(0x0002))
		_ = binary.Write(buf, binary.LittleEndian, uint16(0x0010))
		buf.WriteString("UI")
		tsUID := testExplicitVRLittleLE
		_ = binary.Write(buf, binary.LittleEndian, uint16(len(tsUID)))
		buf.WriteString(tsUID)

		// Build sequence payload (defined length).
		seqData := bytes.NewBuffer(nil)
		_ = binary.Write(seqData, binary.LittleEndian, uint16(0xFFFE))
		_ = binary.Write(seqData, binary.LittleEndian, uint16(0xE000))

		itemData := bytes.NewBuffer(nil)
		largeValue := bytes.Repeat([]byte{0xAB}, 70*1024)
		_ = binary.Write(itemData, binary.LittleEndian, uint16(0x7FE1))
		_ = binary.Write(itemData, binary.LittleEndian, uint16(0x0010))
		itemData.WriteString("OB")
		_ = binary.Write(itemData, binary.LittleEndian, uint16(0))
		_ = binary.Write(itemData, binary.LittleEndian, uint32(len(largeValue)))
		_, _ = itemData.Write(largeValue)

		_ = binary.Write(seqData, binary.LittleEndian, uint32(itemData.Len()))
		seqData.Write(itemData.Bytes())

		// Sequence element (0008,1140) with defined length.
		_ = binary.Write(buf, binary.LittleEndian, uint16(0x0008))
		_ = binary.Write(buf, binary.LittleEndian, uint16(0x1140))
		buf.WriteString("SQ")
		_ = binary.Write(buf, binary.LittleEndian, uint16(0))
		_ = binary.Write(buf, binary.LittleEndian, uint32(seqData.Len()))
		buf.Write(seqData.Bytes())

		// Tail element after sequence to verify stream alignment.
		_ = binary.Write(buf, binary.LittleEndian, uint16(0x0010))
		_ = binary.Write(buf, binary.LittleEndian, uint16(0x0010))
		buf.WriteString("PN")
		tailName := "Tail^Marker"
		_ = binary.Write(buf, binary.LittleEndian, uint16(len(tailName)))
		buf.WriteString(tailName)

		result, err := Parse(buf,
			WithReadOption(ReadLargeOnDemand),
			WithLargeObjectSize(1024), // force large-object branch
		)
		if err != nil {
			t.Fatalf("Parse() error = %v", err)
		}

		elem, exists := result.Dataset.Get(tag.New(0x0008, 0x1140))
		if !exists {
			t.Fatal("Sequence element should exist")
		}

		seq, ok := elem.(*dataset.Sequence)
		if !ok {
			t.Fatalf("Element should be a Sequence, got %T", elem)
		}
		if seq.Count() != 1 {
			t.Fatalf("Sequence should have 1 item, got %d", seq.Count())
		}

		item := seq.GetItem(0)
		if item == nil {
			t.Fatal("Item should not be nil")
		}
		largeElem, exists := item.Get(tag.New(0x7FE1, 0x0010))
		if !exists {
			t.Fatal("Large OB element should exist in item")
		}
		if largeElem.Length() != uint32(len(largeValue)) {
			t.Fatalf("Large OB length = %d, want %d", largeElem.Length(), len(largeValue))
		}
		got := largeElem.Buffer().Data()
		if len(got) != len(largeValue) || got[0] != 0xAB || got[len(got)-1] != 0xAB {
			t.Fatalf("Large OB payload mismatch: len=%d first=%d last=%d", len(got), got[0], got[len(got)-1])
		}

		if name, ok := result.Dataset.GetString(tag.PatientName); !ok || name != tailName {
			t.Fatalf("tail element parse failed: got=%q exists=%v", name, ok)
		}
	})
}

// TestParseToleratesWrongFileMetaGroupLength verifies that a wrong
// FileMetaInformationGroupLength does not truncate the meta group. PS3.10
// requires the correct byte count, but files produced by converters and
// anonymizers are known to contain 0 or an understated value, and aborting the
// parse would lose the whole file (the transfer syntax is read from Group 0002).
func TestParseToleratesWrongFileMetaGroupLength(t *testing.T) {
	tests := []struct {
		name   string
		length uint32
	}{
		{name: "zero", length: 0},
		{name: "understated", length: 12},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data := createMiniDICOM().Bytes()
			// (0002,0000) value starts at 132 (preamble+DICM) + 8 (tag+VR+length).
			binary.LittleEndian.PutUint32(data[140:144], tt.length)

			result, err := Parse(bytes.NewReader(data))
			if err != nil {
				t.Fatalf("Parse() error = %v", err)
			}
			if got := result.TransferSyntax.UID().UID(); got != testExplicitVRLittleLE {
				t.Fatalf("TransferSyntax = %q, want %q", got, testExplicitVRLittleLE)
			}
			if got, ok := result.Dataset.GetString(tag.PatientName); !ok || got != testPatientName {
				t.Fatalf("PatientName = %q, ok = %v, want %q", got, ok, testPatientName)
			}
		})
	}
}

// Benchmark tests for Parser

// createBenchmarkDICOMData creates test DICOM data for benchmarking
func createBenchmarkDICOMData(numElements int) []byte {
	buf := bytes.NewBuffer(nil)

	// Write preamble
	buf.Write(make([]byte, 128))
	buf.WriteString("DICM")

	// Encode the Transfer Syntax UID element (0002,0010) first so the File Meta
	// Information Group Length can be the exact count of following bytes.
	tsUID := testExplicitVRLittleLE
	tsValueLength := len(tsUID)
	if tsValueLength%2 != 0 {
		tsValueLength++
	}
	var meta bytes.Buffer
	_ = binary.Write(&meta, binary.LittleEndian, uint16(0x0002))
	_ = binary.Write(&meta, binary.LittleEndian, uint16(0x0010))
	meta.WriteString("UI")
	_ = binary.Write(&meta, binary.LittleEndian, uint16(tsValueLength))
	meta.WriteString(tsUID)
	if len(tsUID)%2 != 0 {
		meta.WriteByte(0)
	}

	// Write File Meta Information Group Length (0002,0000)
	_ = binary.Write(buf, binary.LittleEndian, uint16(0x0002))
	_ = binary.Write(buf, binary.LittleEndian, uint16(0x0000))
	buf.WriteString("UL")
	_ = binary.Write(buf, binary.LittleEndian, uint16(4))
	_ = binary.Write(buf, binary.LittleEndian, uint32(meta.Len()))
	buf.Write(meta.Bytes())

	// Write some test elements. The value is even length so no pad byte is left
	// outside the declared length (PS3.5 6.2).
	value := "TestValue!"
	for i := 0; i < numElements; i++ {
		// Write tag
		_ = binary.Write(buf, binary.LittleEndian, uint16(0x0010))
		_ = binary.Write(buf, binary.LittleEndian, uint16(i))

		// Write VR (LO)
		buf.WriteString("LO")

		// Write value
		_ = binary.Write(buf, binary.LittleEndian, uint16(len(value)))
		buf.WriteString(value)
	}

	return buf.Bytes()
}

func BenchmarkParseSmallDataset(b *testing.B) {
	data := createBenchmarkDICOMData(10)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		reader := bytes.NewReader(data)
		if _, err := Parse(reader); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkParseMediumDataset(b *testing.B) {
	data := createBenchmarkDICOMData(100)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		reader := bytes.NewReader(data)
		if _, err := Parse(reader); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkParseLargeDataset(b *testing.B) {
	data := createBenchmarkDICOMData(500)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		reader := bytes.NewReader(data)
		if _, err := Parse(reader); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkReadTag(b *testing.B) {
	buf := bytes.NewBuffer(nil)
	for i := 0; i < 1000; i++ {
		_ = binary.Write(buf, binary.LittleEndian, uint16(0x0010))
		_ = binary.Write(buf, binary.LittleEndian, uint16(i))
	}
	data := buf.Bytes()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ctx := newParseContext()
		ctx.reader = bytes.NewReader(data)
		ctx.byteOrder = binary.LittleEndian
		_, _ = ctx.readTag()
	}
}

// TestSkipReadDeductsEnclosingBoundsOnce guards the non-seekable skip path:
// reading through the *io.LimitedReader chain already decrements every enclosing
// bound, so skipRead must not deduct the skipped bytes a second time. A double
// deduction makes the bounded item loops exit early and parses the rest of the
// item as elements of the parent dataset.
func TestSkipReadDeductsEnclosingBoundsOnce(t *testing.T) {
	ctx := newParseContext()
	ctx.reader = bytes.NewReader(make([]byte, 64))

	err := ctx.withBoundedReader(40, func(outer *io.LimitedReader) error {
		return ctx.withBoundedReader(30, func(inner *io.LimitedReader) error {
			if err := ctx.skipRead(20); err != nil {
				return err
			}
			if inner.N != 10 {
				t.Fatalf("inner bound after skipRead(20) = %d, want 10", inner.N)
			}
			if outer.N != 20 {
				t.Fatalf("outer bound after skipRead(20) = %d, want 20", outer.N)
			}
			return nil
		})
	})
	if err != nil {
		t.Fatalf("skipRead inside bounded readers: %v", err)
	}
}

func BenchmarkReadElement(b *testing.B) {
	// Create element data (PatientName with value "Doe^John")
	buf := bytes.NewBuffer(nil)
	for i := 0; i < 1000; i++ {
		_ = binary.Write(buf, binary.LittleEndian, uint16(0x0010))
		_ = binary.Write(buf, binary.LittleEndian, uint16(0x0010))
		buf.WriteString("PN")
		value := testPatientName
		_ = binary.Write(buf, binary.LittleEndian, uint16(len(value)))
		buf.WriteString(value)
	}
	data := buf.Bytes()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ctx := newParseContext()
		ctx.reader = bytes.NewReader(data)
		ctx.byteOrder = binary.LittleEndian
		ctx.isExplicitVR = true
		_, _ = ctx.readElementWithPrivateCreators(nil)
	}
}
