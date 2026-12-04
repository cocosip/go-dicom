// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package service

import (
	"bytes"
	"testing"

	"github.com/cocosip/go-dicom/pkg/network/pdu"
)

// TestHandlePDataTFEnforcesConfiguredMaxMessageSize verifies the optional
// per-message reassembly bound rejects an oversized fragmented message.
func TestHandlePDataTFEnforcesConfiguredMaxMessageSize(t *testing.T) {
	svc := NewService(nil, createTestAssociation(), WithMaxMessageSize(8))
	defer func() { _ = svc.Close() }()

	raw, err := pdu.CreatePDataTFPDU([]*pdu.PDV{{
		PresentationContextID: 1,
		IsCommand:             true,
		IsLastFragment:        false,
		Data:                  bytes.Repeat([]byte{0}, 32),
	}})
	if err != nil {
		t.Fatalf("pdu.CreatePDataTFPDU() error = %v", err)
	}

	if err := svc.handlePDataTF(raw, newDIMSEReassembly()); err == nil {
		t.Fatal("handlePDataTF() error = nil, want reassembly size error")
	}
}

// TestHandlePDataTFUnlimitedByDefault verifies that a large fragmented message is
// not rejected when WithMaxMessageSize is unset, so big instances keep working.
func TestHandlePDataTFUnlimitedByDefault(t *testing.T) {
	svc := NewService(nil, createTestAssociation())
	defer func() { _ = svc.Close() }()

	raw, err := pdu.CreatePDataTFPDU([]*pdu.PDV{{
		PresentationContextID: 1,
		IsCommand:             true,
		IsLastFragment:        false,
		Data:                  bytes.Repeat([]byte{0}, 32),
	}})
	if err != nil {
		t.Fatalf("pdu.CreatePDataTFPDU() error = %v", err)
	}

	// A single non-final command PDV is an incomplete message, not an error.
	if err := svc.handlePDataTF(raw, newDIMSEReassembly()); err != nil {
		t.Fatalf("handlePDataTF() error = %v, want nil (unlimited by default)", err)
	}
}

// TestHandlePDataTFMessageSizeLimitIsPerAssociation verifies that the limit
// bounds all buffered fragments together, not each presentation context
// separately: two incomplete messages that each fit but sum past the limit must
// be rejected. Per-context accounting would let a peer buffer limit x 128.
func TestHandlePDataTFMessageSizeLimitIsPerAssociation(t *testing.T) {
	svc := NewService(nil, createTestAssociation(), WithMaxMessageSize(100))
	defer func() { _ = svc.Close() }()

	reassembly := newDIMSEReassembly()
	first, err := pdu.CreatePDataTFPDU([]*pdu.PDV{{
		PresentationContextID: 1,
		IsCommand:             true,
		IsLastFragment:        false,
		Data:                  bytes.Repeat([]byte{0}, 60),
	}})
	if err != nil {
		t.Fatalf("pdu.CreatePDataTFPDU() error = %v", err)
	}
	if err := svc.handlePDataTF(first, reassembly); err != nil {
		t.Fatalf("first context handlePDataTF() error = %v, want nil (60 < 100)", err)
	}

	second, err := pdu.CreatePDataTFPDU([]*pdu.PDV{{
		PresentationContextID: 3,
		IsCommand:             true,
		IsLastFragment:        false,
		Data:                  bytes.Repeat([]byte{0}, 60),
	}})
	if err != nil {
		t.Fatalf("pdu.CreatePDataTFPDU() error = %v", err)
	}
	if err := svc.handlePDataTF(second, reassembly); err == nil {
		t.Fatal("handlePDataTF() error = nil, want the per-association limit to reject 60+60 > 100")
	}
}

// TestHandlePDataTFMessageSizeAccountingResets verifies the buffered-byte total
// is released when a message completes, so a long association can keep
// receiving messages that each fit under the limit.
func TestHandlePDataTFMessageSizeAccountingResets(t *testing.T) {
	svc := NewService(&recordingConn{}, createTestAssociation(), WithMaxMessageSize(100))
	defer func() { _ = svc.Close() }()
	if err := svc.setState(StateAssociationAccepted); err != nil {
		t.Fatalf("setState() error = %v", err)
	}
	go func() { _ = svc.sendLoop(svc.ctx) }()

	reassembly := newDIMSEReassembly()
	for i := 0; i < 3; i++ {
		if err := svc.handlePDataTF(echoRequestPDU(t, uint16(i+1)), reassembly); err != nil {
			t.Fatalf("handlePDataTF() #%d error = %v, want nil", i, err)
		}
		if reassembly.bufferBytes != 0 {
			t.Fatalf("bufferBytes after completed message = %d, want 0", reassembly.bufferBytes)
		}
	}
}
