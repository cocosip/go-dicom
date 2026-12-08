// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package service

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"

	"github.com/cocosip/go-dicom/pkg/network/pdu"
)

func TestCommandHasDataset(t *testing.T) {
	t.Run("no dataset present", func(t *testing.T) {
		var command bytes.Buffer
		if err := binary.Write(&command, binary.LittleEndian, uint16(0x0000)); err != nil {
			t.Fatalf("failed to write group: %v", err)
		}
		if err := binary.Write(&command, binary.LittleEndian, uint16(0x0800)); err != nil {
			t.Fatalf("failed to write element: %v", err)
		}
		if err := binary.Write(&command, binary.LittleEndian, uint32(2)); err != nil {
			t.Fatalf("failed to write length: %v", err)
		}
		if err := binary.Write(&command, binary.LittleEndian, uint16(0x0101)); err != nil {
			t.Fatalf("failed to write CommandDataSetType: %v", err)
		}

		hasData, err := new(Service).inspectCommandHasDataset(command.Bytes())
		if err != nil {
			t.Fatalf("inspectCommandHasDataset() error = %v", err)
		}
		if hasData {
			t.Fatal("expected no dataset to be present")
		}
	})

	t.Run("treats any non-0x0101 value as dataset present", func(t *testing.T) {
		for _, value := range []uint16{0x0000, 0x0001, 0x0102, 0xFFFF} {
			var command bytes.Buffer
			_ = binary.Write(&command, binary.LittleEndian, uint16(0x0000))
			_ = binary.Write(&command, binary.LittleEndian, uint16(0x0800))
			_ = binary.Write(&command, binary.LittleEndian, uint32(2))
			_ = binary.Write(&command, binary.LittleEndian, value)

			hasData, err := new(Service).inspectCommandHasDataset(command.Bytes())
			if err != nil {
				t.Fatalf("CommandDataSetType 0x%04X: unexpected error %v", value, err)
			}
			if !hasData {
				t.Fatalf("CommandDataSetType 0x%04X should be treated as data set present (PS3.7 Table E.1-1)", value)
			}
		}
	})

	t.Run("truncated command data returns error", func(t *testing.T) {
		hasData, err := new(Service).inspectCommandHasDataset([]byte{0x00, 0x00, 0x00})
		if err == nil {
			t.Fatal("expected truncated command data to be reported as an error")
		}
		if hasData {
			t.Fatal("expected malformed command data to be treated as not having a dataset")
		}
	})
}

func TestHandlePDataTFReturnsErrorForMalformedCommandFragments(t *testing.T) {
	rawPDU, err := pdu.CreatePDataTFPDU([]*pdu.PDV{
		{
			PresentationContextID: 1,
			IsCommand:             true,
			IsLastFragment:        true,
			Data:                  []byte{0x00, 0x00, 0x00},
		},
	})
	if err != nil {
		t.Fatalf("CreatePDataTFPDU failed: %v", err)
	}

	assoc := createTestAssociation()
	service := NewService(nil, assoc)
	t.Cleanup(func() { _ = service.Close() })
	err = service.handlePDataTF(rawPDU, newDIMSEReassembly())
	if err == nil {
		t.Fatal("expected malformed command fragments to return an error")
	}
	if !strings.Contains(err.Error(), "CommandDataSetType") {
		t.Fatalf("expected CommandDataSetType error, got %v", err)
	}
}

func TestHandlePDataTFKeepsFragmentsPerPresentationContext(t *testing.T) {
	rawPDU, err := pdu.CreatePDataTFPDU([]*pdu.PDV{
		{PresentationContextID: 1, IsCommand: true, Data: []byte{1, 2}},
		{PresentationContextID: 3, IsCommand: true, Data: []byte{3, 4}},
	})
	if err != nil {
		t.Fatalf("CreatePDataTFPDU failed: %v", err)
	}

	service := NewService(nil, createTestAssociation())
	t.Cleanup(func() { _ = service.Close() })
	reassembly := newDIMSEReassembly()
	if err := service.handlePDataTF(rawPDU, reassembly); err != nil {
		t.Fatalf("handlePDataTF() error = %v", err)
	}
	if len(reassembly.fragments) != 2 ||
		len(reassembly.fragments[1].command) != 2 || len(reassembly.fragments[3].command) != 2 {
		t.Fatalf("fragments = %#v, want independent state for contexts 1 and 3", reassembly.fragments)
	}
}

func TestHandlePDataTFRejectsUnknownPresentationContext(t *testing.T) {
	rawPDU, err := pdu.CreatePDataTFPDU([]*pdu.PDV{{
		PresentationContextID: 5,
		IsCommand:             true,
		IsLastFragment:        false,
		Data:                  []byte{1},
	}})
	if err != nil {
		t.Fatalf("CreatePDataTFPDU failed: %v", err)
	}

	service := NewService(nil, createTestAssociation())
	t.Cleanup(func() { _ = service.Close() })
	if err := service.handlePDataTF(rawPDU, newDIMSEReassembly()); err == nil {
		t.Fatal("handlePDataTF() error = nil, want unknown presentation context error")
	}
}
