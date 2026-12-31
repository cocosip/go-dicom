// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package element_test

import (
	"bytes"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/io/buffer"
)

func TestUnknownWrongLengthVR(t *testing.T) {
	raw := []byte{0x01, 0x02, 0x03}
	target := tag.New(0x0028, 0x9000)

	for name, ordinary := range map[string]*element.Unknown{
		"NewUnknown":           element.NewUnknown(target, raw),
		"NewUnknownFromBuffer": element.NewUnknownFromBuffer(target, buffer.NewMemory(raw)),
	} {
		t.Run(name, func(t *testing.T) {
			if got := ordinary.WrongLengthVR(); got != nil {
				t.Fatalf("WrongLengthVR() = %v, want nil for ordinary UN", got)
			}
			if got := ordinary.ValueRepresentation().Code(); got != vr.CodeUN {
				t.Fatalf("VR = %s, want UN", got)
			}
		})
	}

	t.Run("malformed conversion", func(t *testing.T) {
		converted := element.NewWrongLengthUnknownFromBuffer(target, vr.US, buffer.NewMemory(raw))
		if got := converted.WrongLengthVR(); got != vr.US {
			t.Fatalf("WrongLengthVR() = %v, want US", got)
		}
		if got := converted.ValueRepresentation().Code(); got != vr.CodeUN {
			t.Fatalf("VR = %s, want UN", got)
		}
		if got := converted.Length(); got != uint32(len(raw)) {
			t.Fatalf("Length() = %d, want %d", got, len(raw))
		}
		if got := converted.GetData(); !bytes.Equal(got, raw) {
			t.Fatalf("GetData() = % x, want % x", got, raw)
		}
	})

	t.Run("nil original", func(t *testing.T) {
		converted := element.NewWrongLengthUnknownFromBuffer(target, nil, buffer.NewMemory(raw))
		if got := converted.WrongLengthVR(); got != nil {
			t.Fatalf("WrongLengthVR() = %v, want nil", got)
		}
	})
}

func TestUnknownWrongLengthVRClonedByBothVariants(t *testing.T) {
	raw := []byte{0x01, 0x02, 0x03}
	target := tag.New(0x0028, 0x9000)
	cloners := []struct {
		name  string
		clone func(element.Element) (element.Element, error)
	}{
		{"DeepClone", func(elem element.Element) (element.Element, error) { return element.DeepClone(elem), nil }},
		{"DeepCloneChecked", element.DeepCloneChecked},
	}

	for _, cloner := range cloners {
		t.Run(cloner.name, func(t *testing.T) {
			for name, source := range map[string]*element.Unknown{
				"ordinary UN":     element.NewUnknownFromBuffer(target, buffer.NewMemory(raw)),
				"wrong-length UN": element.NewWrongLengthUnknownFromBuffer(target, vr.US, buffer.NewMemory(raw)),
			} {
				clonedElem, err := cloner.clone(source)
				if err != nil {
					t.Fatalf("%s clone error = %v", name, err)
				}
				cloned, ok := clonedElem.(*element.Unknown)
				if !ok {
					t.Fatalf("%s clone type = %T, want *element.Unknown", name, clonedElem)
				}
				if cloned.WrongLengthVR() != source.WrongLengthVR() {
					t.Fatalf("%s cloned WrongLengthVR = %v, want %v", name, cloned.WrongLengthVR(), source.WrongLengthVR())
				}
				if got := cloned.Length(); got != source.Length() {
					t.Fatalf("%s cloned Length = %d, want %d", name, got, source.Length())
				}
				if got := cloned.GetData(); !bytes.Equal(got, raw) {
					t.Fatalf("%s cloned data = % x, want % x", name, got, raw)
				}
			}
		})
	}
}
