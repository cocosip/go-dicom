// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package writer

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/io/buffer"
)

func wrongLengthUnknown(t *testing.T, tagValue *tag.Tag, original *vr.VR, data []byte) *element.Unknown {
	t.Helper()
	unknown := element.NewWrongLengthUnknownFromBuffer(tagValue, original, buffer.NewMemory(data))
	if unknown.WrongLengthVR() != original {
		t.Fatalf("WrongLengthVR() = %v, want %v", unknown.WrongLengthVR(), original)
	}
	return unknown
}

func TestWriteRejectsWrongLengthUnknown(t *testing.T) {
	wrongTag := tag.New(0x7777, 0x0010)
	wrong := func(t *testing.T) element.Element {
		return wrongLengthUnknown(t, wrongTag, vr.US, []byte{0x41, 0x42, 0x43})
	}
	for _, tt := range []struct {
		name string
		ts   *transfer.Syntax
		make func(*testing.T) *dataset.Dataset
	}{
		{
			name: "explicit",
			ts:   transfer.ExplicitVRLittleEndian,
			make: func(t *testing.T) *dataset.Dataset {
				ds := dataset.New()
				ds.SetAutoValidate(false)
				if err := ds.Add(wrong(t)); err != nil {
					t.Fatalf("Add() error = %v", err)
				}
				return ds
			},
		},
		{
			name: "implicit",
			ts:   transfer.ImplicitVRLittleEndian,
			make: func(t *testing.T) *dataset.Dataset {
				ds := dataset.New()
				ds.SetAutoValidate(false)
				if err := ds.Add(wrong(t)); err != nil {
					t.Fatalf("Add() error = %v", err)
				}
				return ds
			},
		},
		{
			name: "nested",
			ts:   transfer.ExplicitVRLittleEndian,
			make: func(t *testing.T) *dataset.Dataset {
				item := dataset.New()
				item.SetAutoValidate(false)
				if err := item.Add(wrong(t)); err != nil {
					t.Fatalf("Add() error = %v", err)
				}
				seq := dataset.NewSequence(tag.ReferencedImageSequence)
				seq.AddItem(item)
				ds := dataset.New()
				if err := ds.Add(seq); err != nil {
					t.Fatalf("Add() error = %v", err)
				}
				return ds
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ds := tt.make(t)
			var out bytes.Buffer
			err := Write(&out, ds, WithoutPreamble(), WithTransferSyntax(tt.ts))
			if err == nil {
				t.Fatal("Write() succeeded for a wrong-length UN element")
			}
			for _, want := range []string{wrongTag.String(), "US", "3"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err, want)
				}
			}
			if strings.Contains(err.Error(), "ABC") {
				t.Errorf("error %q exposes the value bytes", err)
			}
			if out.Len() != 0 {
				t.Errorf("rejected write emitted %d bytes", out.Len())
			}
		})
	}

	t.Run("file", func(t *testing.T) {
		ds := dataset.New()
		ds.SetAutoValidate(false)
		if err := ds.Add(wrongLengthUnknown(t, tag.New(0x7777, 0x0011), vr.UL, []byte{1, 2, 3})); err != nil {
			t.Fatalf("Add() error = %v", err)
		}
		path := filepath.Join(t.TempDir(), "wrong-length.dcm")
		err := WriteFile(path, ds)
		if err == nil {
			t.Fatal("WriteFile() succeeded for a wrong-length UN element")
		}
		if !strings.Contains(err.Error(), "UL") || !strings.Contains(err.Error(), "3") {
			t.Fatalf("WriteFile() error %q lacks original VR or length", err)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("rejected WriteFile() left %s behind", path)
		}
	})
}

func TestWriteAllowsOrdinaryUnknown(t *testing.T) {
	ds := dataset.New()
	if err := ds.Add(element.NewUnknown(tag.New(0x7777, 0x0020), []byte{0x41, 0x42, 0x43})); err != nil {
		t.Fatalf("Add() error = %v", err)
	}
	var out bytes.Buffer
	if err := Write(&out, ds, WithoutPreamble(), WithTransferSyntax(transfer.ImplicitVRLittleEndian)); err != nil {
		t.Fatalf("Write() rejected an ordinary UN element: %v", err)
	}
	if out.Len() == 0 {
		t.Fatal("Write() wrote no bytes")
	}
}

type failOnceWriter struct {
	err    error
	failed bool
}

func (w *failOnceWriter) Write(p []byte) (int, error) {
	if !w.failed {
		w.failed = true
		return 0, w.err
	}
	return len(p), nil
}

func TestWriteContextPooledBufferFailureAndNextWrite(t *testing.T) {
	failedDS := dataset.New()
	addTestSOPUIDs(t, failedDS)
	if err := failedDS.Add(element.NewOtherByte(tag.New(0x0009, 0x1001), bytes.Repeat([]byte{'X'}, 512))); err != nil {
		t.Fatalf("Add() error = %v", err)
	}
	wantErr := errors.New("destination failed")
	if err := Write(&failOnceWriter{err: wantErr}, failedDS); !errors.Is(err, wantErr) {
		t.Fatalf("Write() error = %v, want %v", err, wantErr)
	}

	cleanDS := dataset.New()
	addTestSOPUIDs(t, cleanDS)
	if err := cleanDS.Add(element.NewString(tag.PatientID, vr.LO, []string{"12345"})); err != nil {
		t.Fatalf("Add() error = %v", err)
	}
	var want bytes.Buffer
	if err := Write(&want, cleanDS); err != nil {
		t.Fatalf("reference Write() error = %v", err)
	}
	var got bytes.Buffer
	if err := Write(&got, cleanDS); err != nil {
		t.Fatalf("Write() after failure error = %v", err)
	}
	if !bytes.Equal(got.Bytes(), want.Bytes()) {
		t.Fatalf("write after failure differs from a clean write (%d vs %d bytes)", got.Len(), want.Len())
	}

	ds := dataset.New()
	addTestSOPUIDs(t, ds)
	if err := ds.Add(element.NewString(tag.PatientID, vr.LO, []string{"12345"})); err != nil {
		t.Fatalf("Add() error = %v", err)
	}
	var deflated bytes.Buffer
	if err := Write(&deflated, ds, WithTransferSyntax(transfer.DeflatedExplicitVRLittleEndian)); err != nil {
		t.Fatalf("deflated Write() error = %v", err)
	}
	if deflated.Len() <= 132 {
		t.Fatalf("deflated Write() produced %d bytes", deflated.Len())
	}
}

func TestWriteContextPreservesCallerBufferedWriter(t *testing.T) {
	ds := dataset.New()
	if err := ds.Add(element.NewString(tag.PatientID, vr.LO, []string{"12345"})); err != nil {
		t.Fatalf("Add() error = %v", err)
	}
	var want bytes.Buffer
	if err := Write(&want, ds, WithoutPreamble()); err != nil {
		t.Fatalf("reference Write() error = %v", err)
	}

	var underlying bytes.Buffer
	caller := bufio.NewWriterSize(&underlying, 8192)
	if _, err := caller.WriteString("PREFIX"); err != nil {
		t.Fatalf("caller prefix Write() error = %v", err)
	}
	if err := WriteContext(context.Background(), caller, ds, WithoutPreamble()); err != nil {
		t.Fatalf("WriteContext() error = %v", err)
	}
	if underlying.Len() != 0 {
		t.Fatalf("WriteContext() flushed the caller-owned bufio.Writer (%d bytes)", underlying.Len())
	}
	if err := caller.Flush(); err != nil {
		t.Fatalf("caller Flush() error = %v", err)
	}
	if got := underlying.Bytes(); !bytes.Equal(got, append([]byte("PREFIX"), want.Bytes()...)) {
		t.Fatalf("caller output mismatch: got %d bytes, want PREFIX plus %d bytes", len(got), want.Len())
	}
}

func TestWriteContextPooledBufferConcurrent(t *testing.T) {
	ds := dataset.New()
	addTestSOPUIDs(t, ds)
	if err := ds.Add(element.NewString(tag.PatientID, vr.LO, []string{"12345"})); err != nil {
		t.Fatalf("Add() error = %v", err)
	}
	var want bytes.Buffer
	if err := Write(&want, ds, WithoutPreamble()); err != nil {
		t.Fatalf("reference Write() error = %v", err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < cap(errs); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var out bytes.Buffer
			if err := Write(&out, ds, WithoutPreamble()); err != nil {
				errs <- err
				return
			}
			if !bytes.Equal(out.Bytes(), want.Bytes()) {
				errs <- fmt.Errorf("concurrent output differs (%d vs %d bytes)", out.Len(), want.Len())
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}
