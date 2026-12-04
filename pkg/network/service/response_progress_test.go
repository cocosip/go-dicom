// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package service

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/network/dimse"
	"github.com/cocosip/go-dicom/pkg/network/pdu"
	"github.com/cocosip/go-dicom/pkg/network/transport"
)

// rawCEchoResponseCommand encodes a C-ECHO-RSP command set (Implicit VR Little
// Endian) by hand. The production encoder refuses non-Success C-ECHO statuses,
// so the PENDING response that the buggy implementation returned as the answer
// has to be written as raw bytes.
func rawCEchoResponseCommand(messageID, statusCode uint16) []byte {
	elements := []struct{ group, element, value uint16 }{
		{0x0000, 0x0100, 0x8030}, // Command Field: C-ECHO-RSP
		{0x0000, 0x0120, messageID},
		{0x0000, 0x0800, 0x0101}, // Command Data Set Type: no data set
		{0x0000, 0x0900, statusCode},
	}
	var command bytes.Buffer
	for _, elem := range elements {
		_ = binary.Write(&command, binary.LittleEndian, elem.group)
		_ = binary.Write(&command, binary.LittleEndian, elem.element)
		_ = binary.Write(&command, binary.LittleEndian, uint32(2))
		_ = binary.Write(&command, binary.LittleEndian, elem.value)
	}
	return command.Bytes()
}

// writeRawCEchoResponse writes one C-ECHO-RSP with the given status on
// presentation context 1.
func writeRawCEchoResponse(conn net.Conn, messageID, statusCode uint16) error {
	raw, err := pdu.CreatePDataTFPDU([]*pdu.PDV{{
		PresentationContextID: 1,
		IsCommand:             true,
		IsLastFragment:        true,
		Data:                  rawCEchoResponseCommand(messageID, statusCode),
	}})
	if err != nil {
		return fmt.Errorf("create P-DATA-TF PDU: %w", err)
	}
	if err := transport.WritePDU(conn, 2*time.Second, raw); err != nil {
		return fmt.Errorf("write P-DATA-TF PDU: %w", err)
	}
	return nil
}

// TestSendCEchoReturnsFinalResponseAfterPending verifies PS3.7 9.1: a pending
// response is progress, not the answer. A peer that sends PENDING (0xFF00) and
// then Success must make SendCEcho return the Success status, not 0xFF00.
func TestSendCEchoReturnsFinalResponseAfterPending(t *testing.T) {
	clientConn, peerConn := net.Pipe()
	t.Cleanup(func() {
		_ = clientConn.Close()
		_ = peerConn.Close()
	})

	service := acceptedService(t, clientConn, createTestAssociation(), WithAssociationRequestor(true))
	t.Cleanup(func() { _ = service.Close() })
	if err := service.Start(); err != nil {
		t.Fatalf("Start() error = %v", err)
	}

	peerDone := make(chan error, 1)
	go func() {
		command, err := readNextDIMSECommand(peerConn, 2*time.Second)
		if err != nil {
			peerDone <- fmt.Errorf("read C-ECHO-RQ: %w", err)
			return
		}
		messageID, err := command.GetUInt16(tag.MessageID, 0)
		if err != nil {
			peerDone <- fmt.Errorf("read Message ID: %w", err)
			return
		}
		if err := writeRawCEchoResponse(peerConn, messageID, 0xFF00); err != nil {
			peerDone <- fmt.Errorf("write PENDING C-ECHO-RSP: %w", err)
			return
		}
		if err := writeRawCEchoResponse(peerConn, messageID, 0x0000); err != nil {
			peerDone <- fmt.Errorf("write Success C-ECHO-RSP: %w", err)
			return
		}
		peerDone <- nil
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resp, err := service.SendCEcho(ctx, dimse.NewCEchoRequest())
	if err != nil {
		select {
		case peerErr := <-peerDone:
			t.Fatalf("SendCEcho() error = %v (peer = %v)", err, peerErr)
		default:
			t.Fatalf("SendCEcho() error = %v", err)
		}
	}
	if got := resp.StatusCode(); got != 0x0000 {
		t.Fatalf("SendCEcho() status = 0x%04X, want 0x0000 (the final response, not the 0xFF00 pending one)", got)
	}

	select {
	case err := <-peerDone:
		if err != nil {
			t.Fatalf("peer error = %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("peer did not finish")
	}
}
