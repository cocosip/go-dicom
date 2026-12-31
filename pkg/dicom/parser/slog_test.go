// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package parser

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/logging"
)

func TestParseWritesSafeSlogRecord(t *testing.T) {
	var output bytes.Buffer
	if err := logging.Configure(logging.Config{
		Handler: slog.NewJSONHandler(&output, &slog.HandlerOptions{Level: slog.LevelDebug}),
	}); err != nil {
		t.Fatalf("Configure() error = %v", err)
	}
	t.Cleanup(logging.Disable)

	var file bytes.Buffer
	file.Write(make([]byte, 128))
	file.WriteString("DICM")
	writeExplicitStringElement(&file, tag.TransferSyntaxUID, "UI", []byte(testExplicitVRLittleLE+"\x00"))
	writeExplicitStringElement(&file, tag.PatientName, "PN", []byte("Private^Patient"))
	if _, err := Parse(bytes.NewReader(file.Bytes())); err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	got := output.String()
	for _, want := range []string{
		`"component":"dicom.parser"`,
		`"event":"parse_completed"`,
		`"transfer_syntax":"1.2.840.10008.1.2.1"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("slog output missing %q: %s", want, got)
		}
	}
	if strings.Contains(got, "Private^Patient") {
		t.Fatalf("slog output leaked patient data: %s", got)
	}
}

func TestParseWrongLengthToUNLogsSafeRecord(t *testing.T) {
	var output bytes.Buffer
	if err := logging.Configure(logging.Config{
		Handler: slog.NewJSONHandler(&output, &slog.HandlerOptions{Level: slog.LevelDebug}),
	}); err != nil {
		t.Fatalf("Configure() error = %v", err)
	}
	t.Cleanup(logging.Disable)

	raw := []byte("SECRET")
	file := buildExplicitVRFile(func(buf *bytes.Buffer) {
		writeExplicitVRValue(buf, tag.New(0x0028, 0x9000), "FD", raw)
	})
	if _, err := Parse(bytes.NewReader(file)); err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	got := output.String()
	for _, want := range []string{
		`"component":"dicom.parser"`,
		`"event":"wrong_length_to_un"`,
		`"tag":"(0028,9000)"`,
		`"original_vr":"FD"`,
		`"vl":6`,
		`"unit":8`,
		`"action":"converted_to_un"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("slog output missing %q: %s", want, got)
		}
	}
	for _, leaked := range []string{"SECRET", "U0VDUkVU"} {
		if strings.Contains(got, leaked) {
			t.Fatalf("slog output leaked element data %q: %s", leaked, got)
		}
	}
}

func TestParseUnknownVRToleratedLogsSafeRecord(t *testing.T) {
	tests := []struct {
		name     string
		code     string
		wantAttr string
	}{
		{name: "printable code", code: "ZZ", wantAttr: `"vr":"ZZ"`},
		{name: "unsafe delimiters", code: "Z\"", wantAttr: `"vr":"0x5a22"`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var output bytes.Buffer
			if err := logging.Configure(logging.Config{
				Handler: slog.NewJSONHandler(&output, &slog.HandlerOptions{Level: slog.LevelDebug}),
			}); err != nil {
				t.Fatalf("Configure() error = %v", err)
			}
			t.Cleanup(logging.Disable)

			file := buildExplicitVRFile(func(buf *bytes.Buffer) {
				writeUnknownVRElement(buf, tag.New(0x0008, 0x0001), tt.code, []byte("SECRETVALUE"))
			})
			if _, err := Parse(bytes.NewReader(file)); err != nil {
				t.Fatalf("Parse() error = %v", err)
			}

			got := output.String()
			for _, want := range []string{
				`"event":"unknown_vr_tolerated"`,
				`"tag":"(0008,0001)"`,
				tt.wantAttr,
			} {
				if !strings.Contains(got, want) {
					t.Errorf("slog output missing %q: %s", want, got)
				}
			}
			if strings.Contains(got, "SECRETVALUE") {
				t.Fatalf("slog output leaked element value: %s", got)
			}
		})
	}
}
