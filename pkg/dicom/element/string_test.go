// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package element_test

import (
	"bytes"
	"strings"
	"sync"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/charset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/io/buffer"
)

const testPatientName = "Doe^John"

// TestStringElement_Single tests single-valued string elements
func TestStringElement_Single(t *testing.T) {
	elem := element.NewString(tag.PatientName, vr.PN, []string{testPatientName})

	t.Run("Count", func(t *testing.T) {
		if elem.Count() != 1 {
			t.Errorf("Count() = %d, want 1", elem.Count())
		}
	})

	t.Run("GetString", func(t *testing.T) {
		got := elem.GetString()
		want := testPatientName
		if got != want {
			t.Errorf("GetString() = %q, want %q", got, want)
		}
	})

	t.Run("GetValue", func(t *testing.T) {
		got := elem.GetValue(0)
		want := testPatientName
		if got != want {
			t.Errorf("GetValue(0) = %q, want %q", got, want)
		}
	})

	t.Run("GetValues", func(t *testing.T) {
		values := elem.GetValues()
		if len(values) != 1 {
			t.Errorf("len(GetValues()) = %d, want 1", len(values))
		}
		if values[0] != testPatientName {
			t.Errorf("GetValues()[0] = %q, want %q", values[0], testPatientName)
		}
	})
}

// TestStringElement_Multiple tests multi-valued string elements
func TestStringElement_Multiple(t *testing.T) {
	elem := element.NewString(tag.ImageType, vr.CS, []string{testImageTypeOriginal, testImageTypePrimary, testImageTypeAXIAL})

	t.Run("Count", func(t *testing.T) {
		if elem.Count() != 3 {
			t.Errorf("Count() = %d, want 3", elem.Count())
		}
	})

	t.Run("GetString", func(t *testing.T) {
		got := elem.GetString()
		want := testImageTypeMultiText
		if got != want {
			t.Errorf("GetString() = %q, want %q", got, want)
		}
	})

	t.Run("GetValue", func(t *testing.T) {
		tests := []struct {
			index int
			want  string
		}{
			{0, testImageTypeOriginal},
			{1, testImageTypePrimary},
			{2, testImageTypeAXIAL},
		}
		for _, tt := range tests {
			got := elem.GetValue(tt.index)
			if got != tt.want {
				t.Errorf("GetValue(%d) = %q, want %q", tt.index, got, tt.want)
			}
		}
	})

	t.Run("GetValues", func(t *testing.T) {
		values := elem.GetValues()
		want := []string{testImageTypeOriginal, testImageTypePrimary, testImageTypeAXIAL}
		if len(values) != len(want) {
			t.Errorf("len(GetValues()) = %d, want %d", len(values), len(want))
		}
		for i, v := range values {
			if v != want[i] {
				t.Errorf("GetValues()[%d] = %q, want %q", i, v, want[i])
			}
		}
	})
}

// TestStringElement_Empty tests empty string elements
func TestStringElement_Empty(t *testing.T) {
	elem := element.NewString(tag.PatientComments, vr.LT, []string{})

	t.Run("Count", func(t *testing.T) {
		if elem.Count() != 0 {
			t.Errorf("Count() = %d, want 0", elem.Count())
		}
	})

	t.Run("GetString", func(t *testing.T) {
		if elem.GetString() != "" {
			t.Errorf("GetString() = %q, want empty string", elem.GetString())
		}
	})

	t.Run("GetValues", func(t *testing.T) {
		values := elem.GetValues()
		if values != nil {
			t.Errorf("GetValues() = %v, want nil", values)
		}
	})
}

// TestStringElement_WithSpaces tests string with trailing spaces
func TestStringElement_WithSpaces(t *testing.T) {
	// DICOM removes trailing spaces
	elem := element.NewString(tag.StudyDescription, vr.LO, []string{"Brain Study   "})

	got := elem.GetString()
	want := "Brain Study"
	if got != want {
		t.Errorf("GetString() = %q, want %q (trailing spaces should be removed)", got, want)
	}
}

func TestStringElement_DoesNotReturnUTF8AsLatin1Mojibake(t *testing.T) {
	elem := element.NewString(tag.PatientName, vr.PN, []string{"张三"})
	got := elem.GetString()
	if strings.Contains(got, "å") {
		t.Fatalf("GetString() = %q, contains UTF-8-as-Latin-1 mojibake", got)
	}
	explicit := element.NewStringWithEncoding(tag.PatientName, vr.PN, []string{"张三"}, charset.Default)
	if _, err := explicit.GetStringWithError(); err == nil {
		t.Fatal("GetStringWithError() error = nil, want an explicit encoding failure")
	}
}

func TestStringElement_DefaultEncodingRequiresCharacterSetForWrite(t *testing.T) {
	elem := element.NewString(tag.PatientName, vr.PN, []string{"张三"})
	if !elem.NeedsCharacterSet() {
		t.Fatal("NeedsCharacterSet() = false, want true")
	}
}

func TestStringElementRoundTripsDICOMISO2022Chinese(t *testing.T) {
	elem := element.NewStringWithEncoding(tag.PatientName, vr.PN, []string{"张三"}, charset.GetEncoding("ISO 2022 IR 58"))
	if got := elem.GetString(); got != "张三" {
		t.Fatalf("GetString() = %q, want 张三", got)
	}
}

// TestStringElement_Validation tests string validation
func TestStringElement_Validation(t *testing.T) {
	// Create a string that's too long for CS (Code String, max 16 chars)
	longValue := "THIS_IS_A_VERY_LONG_CODE_STRING"
	elem := element.NewString(tag.Modality, vr.CS, []string{longValue})

	err := elem.Validate()
	if err == nil {
		t.Error("Validate() should return error for string exceeding max length")
	}
}

// TestStringElement_ValidateAppliesMaximumLengthPerValue verifies that a VR
// maximum length applies to each value, excluding the Value Field separators
// and trailing padding.
func TestStringElement_ValidateAppliesMaximumLengthPerValue(t *testing.T) {
	tests := []struct {
		name      string
		tag       *tag.Tag
		vr        *vr.VR
		rawValue  string
		wantError bool
	}{
		{
			name:     "CS multiple values",
			tag:      tag.ImageType,
			vr:       vr.CS,
			rawValue: "ORIGINAL\\PRIMARY\\AXIAL\\HELICAL",
		},
		{
			name:     "DS multiple values with padding",
			tag:      tag.SliceLocation,
			vr:       vr.DS,
			rawValue: "-211.810811\\-187.648651\\-756.099976 ",
		},
		{
			name:     "DS multiple values exceeding one value limit",
			tag:      tag.PixelSpacing,
			vr:       vr.DS,
			rawValue: "0.767578\\0.767578 ",
		},
		{
			name:      "single DS exceeding maximum length",
			tag:       tag.SliceLocation,
			vr:        vr.DS,
			rawValue:  "12345678901234567",
			wantError: true,
		},
		{
			name:      "private SH exceeding maximum length",
			tag:       tag.New(0x01f1, 0x104e),
			vr:        vr.SH,
			rawValue:  "Abdomen Routine_Helical ",
			wantError: true,
		},
		{
			name:     "private DS multiple values use encoded VR",
			tag:      tag.New(0x01f1, 0x100c),
			vr:       vr.DS,
			rawValue: "-0.038959\\-0.022523 ",
		},
		{
			name:      "private DS invalid format uses encoded VR",
			tag:       tag.New(0x01f1, 0x100c),
			vr:        vr.DS,
			rawValue:  "invalid",
			wantError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			elem := element.NewStringFromBuffer(
				tt.tag,
				tt.vr,
				buffer.NewMemory([]byte(tt.rawValue)),
				charset.Default,
			)

			err := elem.Validate()
			if tt.wantError && err == nil {
				t.Fatal("Validate() error = nil, want error")
			}
			if !tt.wantError && err != nil {
				t.Fatalf("Validate() error = %v, want nil", err)
			}
		})
	}
}

// TestStringElement_VRValidation tests VR-specific validation
func TestStringElement_VRValidation(t *testing.T) {
	tests := []struct {
		name      string
		tag       *tag.Tag
		vr        *vr.VR
		values    []string
		wantError bool
		desc      string
	}{
		{
			name:      "CS valid uppercase",
			tag:       tag.Modality,
			vr:        vr.CS,
			values:    []string{"CT"},
			wantError: false,
			desc:      "CS should accept valid uppercase code",
		},
		{
			name:      "CS invalid lowercase",
			tag:       tag.Modality,
			vr:        vr.CS,
			values:    []string{"ct"},
			wantError: true,
			desc:      "CS should reject lowercase",
		},
		{
			name:      "UI valid UID",
			tag:       tag.SOPClassUID,
			vr:        vr.UI,
			values:    []string{"1.2.840.10008.5.1.4.1.1.2"},
			wantError: false,
			desc:      "UI should accept valid UID format",
		},
		{
			name:      "UI invalid UID",
			tag:       tag.SOPClassUID,
			vr:        vr.UI,
			values:    []string{"invalid.uid.format"},
			wantError: true,
			desc:      "UI should reject invalid UID format",
		},
		{
			name:      "AE valid title",
			tag:       tag.New(0x0002, 0x0016),
			vr:        vr.AE,
			values:    []string{"STORESCU"},
			wantError: false,
			desc:      "AE should accept valid AE title",
		},
		{
			name:      "AE too long",
			tag:       tag.New(0x0002, 0x0016),
			vr:        vr.AE,
			values:    []string{"THIS_IS_TOO_LONG_FOR_AE"},
			wantError: true,
			desc:      "AE should reject title exceeding 16 chars",
		},
		{
			name:      "DA valid date",
			tag:       tag.StudyDate,
			vr:        vr.DA,
			values:    []string{"20230515"},
			wantError: false,
			desc:      "DA should accept valid date format",
		},
		{
			name:      "DA invalid date",
			tag:       tag.StudyDate,
			vr:        vr.DA,
			values:    []string{"2023-05-15"},
			wantError: true,
			desc:      "DA should reject invalid date format",
		},
		{
			name:      "TM valid time",
			tag:       tag.StudyTime,
			vr:        vr.TM,
			values:    []string{"143052"},
			wantError: false,
			desc:      "TM should accept valid time format",
		},
		{
			name:      "TM invalid time",
			tag:       tag.StudyTime,
			vr:        vr.TM,
			values:    []string{"14:30:52"},
			wantError: true,
			desc:      "TM should reject invalid time format",
		},
		{
			name:      "AS valid age",
			tag:       tag.PatientAge,
			vr:        vr.AS,
			values:    []string{"045Y"},
			wantError: false,
			desc:      "AS should accept valid age string",
		},
		{
			name:      "AS invalid age",
			tag:       tag.PatientAge,
			vr:        vr.AS,
			values:    []string{"45"},
			wantError: true,
			desc:      "AS should reject invalid age format",
		},
		{
			name:      "PN valid name",
			tag:       tag.PatientName,
			vr:        vr.PN,
			values:    []string{"Doe^John"},
			wantError: false,
			desc:      "PN should accept valid person name",
		},
		{
			name:      "Multiple values mixed validity",
			tag:       tag.ImageType,
			vr:        vr.CS,
			values:    []string{testImageTypeOriginal, "primary"},
			wantError: true,
			desc:      "Should fail if any value is invalid",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			elem := element.NewString(tt.tag, tt.vr, tt.values)
			err := elem.Validate()

			if tt.wantError && err == nil {
				t.Errorf("Validate() error = nil, want error: %s", tt.desc)
			}
			if !tt.wantError && err != nil {
				t.Errorf("Validate() error = %v, want nil: %s", err, tt.desc)
			}
		})
	}
}

// TestStringElement_ValidationDisabled tests validation can be disabled
func TestStringElement_ValidationDisabled(t *testing.T) {
	// Save current state
	oldValidation := vr.PerformValidation
	defer func() {
		vr.PerformValidation = oldValidation
	}()

	// Disable validation
	vr.PerformValidation = false

	// Create element with invalid value
	elem := element.NewString(tag.Modality, vr.CS, []string{"invalid_lowercase"})

	// Should not error when validation is disabled
	err := elem.Validate()
	if err != nil {
		t.Errorf("Validate() error = %v, want nil when validation disabled", err)
	}
}

func TestValidateValueIgnoresGlobalSwitch(t *testing.T) {
	oldValidation := vr.PerformValidation
	t.Cleanup(func() { vr.PerformValidation = oldValidation })

	vr.PerformValidation = false
	elem := element.NewString(tag.StudyInstanceUID, vr.UI, []string{"1.2..3"})

	if err := elem.Validate(); err != nil {
		t.Fatalf("legacy Validate() should honor the disabled global switch, got %v", err)
	}
	if err := element.ValidateValue(elem); err == nil {
		t.Fatal("ValidateValue() should reject an invalid UID regardless of the global switch")
	}
}

func TestValidateValueIgnoresGlobalSwitchForStringWrappers(t *testing.T) {
	oldValidation := vr.PerformValidation
	t.Cleanup(func() { vr.PerformValidation = oldValidation })
	vr.PerformValidation = false

	tests := []struct {
		name string
		elem element.Element
	}{
		{name: "date", elem: element.NewDate(tag.StudyDate, []string{"20241301"})},
		{name: "time", elem: element.NewTime(tag.StudyTime, []string{"250000"})},
		{name: "date time", elem: element.NewDateTime(tag.AcquisitionDateTime, []string{"202"})},
		{name: "decimal string", elem: element.NewDecimalString(tag.SliceThickness, []string{"abc"})},
		{name: "integer string", elem: element.NewIntegerString(tag.SeriesNumber, []string{"abc"})},
		{name: "person name", elem: element.NewPersonName(tag.PatientName, []string{strings.Repeat("A", 65)})},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := element.ValidateValue(tt.elem); err == nil {
				t.Fatal("ValidateValue() should reject the invalid value regardless of the global switch")
			}
		})
	}
}

// TestStringGetStringFallsBackToLosslessLatin1 verifies that a decode failure
// does not turn the value into an empty string, while GetStringWithError keeps
// reporting the failure.
func TestStringGetStringFallsBackToLosslessLatin1(t *testing.T) {
	// ISO 2022 IR 159 is recognized but has no codec, so the decoder fails.
	enc := charset.GetEncoding("ISO 2022 IR 159")
	elem := element.NewStringFromBuffer(tag.StudyDescription, vr.LO, buffer.NewMemory([]byte{'C', 'a', 'f', 0xe9}), enc)

	if _, err := elem.GetStringWithError(); err == nil {
		t.Fatal("GetStringWithError() error = nil, want a decode failure")
	}
	if got, want := elem.GetString(), "Café"; got != want {
		t.Fatalf("GetString() = %q, want the lossless ISO-8859-1 fallback %q", got, want)
	}
}

// TestStringGetValueUsesCachedDecode verifies that repeated accessors do not
// decode the value again.
func TestStringGetValueUsesCachedDecode(t *testing.T) {
	elem := element.NewString(tag.ImageType, vr.CS, []string{testImageTypeOriginal, testImageTypePrimary, testImageTypeAXIAL})
	if got := elem.GetValue(1); got != testImageTypePrimary {
		t.Fatalf("GetValue(1) = %q, want %s", got, testImageTypePrimary)
	}

	allocs := testing.AllocsPerRun(100, func() { _ = elem.GetValue(1) })
	t.Logf("GetValue(1) allocations per call: %.2f", allocs)
	if allocs > 0 {
		t.Fatalf("GetValue(1) allocates %.2f per call after warm-up, want 0", allocs)
	}
}

func TestStringConcurrentAccessorsAreRaceFree(_ *testing.T) {
	elem := element.NewString(tag.PatientName, vr.PN, []string{"Doe^John", "Smith^Jane"})

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				_ = elem.GetString()
				_ = elem.GetValue(1)
				_ = elem.GetValues()
				_ = elem.Count()
				_, _ = elem.GetStringWithError()
			}
		}()
	}
	wg.Wait()
}

// TestStringDecodesPersonNameDelimiterWithoutReset verifies PS3.5 6.1.2.5.3:
// the default repertoire is active at a person name delimiter even when the
// encoder omitted the redundant ESC ( B, so the components must not merge.
func TestStringDecodesPersonNameDelimiterWithoutReset(t *testing.T) {
	encodings := charset.GetEncodings([]string{"ISO 2022 IR 87"})
	const personName = "Yamada^Tarou=山田^太郎"
	encoded, err := charset.EncodeValueSet(personName, "PN", encodings)
	if err != nil {
		t.Fatalf("EncodeValueSet() error = %v", err)
	}
	withoutReset := bytes.Replace(encoded, []byte{0x1b, '(', 'B', '^'}, []byte{'^'}, 1)
	if bytes.Equal(withoutReset, encoded) {
		t.Fatalf("test fixture has no reset before ^: %x", encoded)
	}

	elem := element.NewStringFromBufferWithEncodings(tag.PatientName, vr.PN, buffer.NewMemory(withoutReset), encodings)
	if got := elem.GetString(); got != personName {
		t.Fatalf("GetString() = %q, want %q", got, personName)
	}
	values := elem.GetValues()
	if len(values) != 1 || values[0] != personName {
		t.Fatalf("GetValues() = %q, want one value %q", values, personName)
	}
}

// stringElementSink keeps constructed elements alive so the allocation test
// measures heap allocations instead of stack-allocated, dead values.
var stringElementSink *element.String

// TestNewStringFromBufferAllocations verifies that the encodings slice is not
// copied for every text element.
func TestNewStringFromBufferAllocations(t *testing.T) {
	buf := buffer.NewMemory([]byte(testPatientName))
	enc := charset.Default

	allocs := testing.AllocsPerRun(100, func() {
		stringElementSink = element.NewStringFromBuffer(tag.PatientName, vr.PN, buf, enc)
	})
	t.Logf("NewStringFromBuffer allocations per element: %.0f", allocs)
	if stringElementSink == nil {
		t.Fatal("NewStringFromBuffer() returned nil")
	}
	if allocs > 2 {
		t.Fatalf("NewStringFromBuffer() allocates %.0f per element, want 2 (element + buffer)", allocs)
	}
}

// TestStringEncodingsReturnsCopy verifies that callers cannot mutate the
// stored encodings slice, which may be shared with the constructor caller.
func TestStringEncodingsReturnsCopy(t *testing.T) {
	encodings := charset.GetEncodings([]string{testCharsetISOIR100})
	elem := element.NewStringFromBufferWithEncodings(tag.PatientName, vr.PN, buffer.NewMemory([]byte(testPatientName)), encodings)

	got := elem.Encodings()
	if len(got) != 1 || got[0] != encodings[0] {
		t.Fatalf("Encodings() = %v, want %v", got, encodings)
	}
	got[0] = nil
	if elem.Encodings()[0] != encodings[0] {
		t.Fatal("Encodings() exposed the stored encoding slice")
	}
}
