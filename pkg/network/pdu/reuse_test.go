// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package pdu

import (
	"bytes"
	"testing"
)

// TestReadPDUDataIntoReusesBuffer verifies the receive loop's per-PDU buffer
// reuse: with enough capacity the payload is read into the caller's buffer
// without allocating, and a too-small buffer falls back to an allocation.
func TestReadPDUDataIntoReusesBuffer(t *testing.T) {
	payload := []byte{0x01, 0x02, 0x03, 0x04}

	buffer := make([]byte, 8)
	data, err := ReadPDUDataInto(bytes.NewReader(payload), uint32(len(payload)), buffer)
	if err != nil {
		t.Fatalf("ReadPDUDataInto() error = %v", err)
	}
	if len(data) != len(payload) || !bytes.Equal(data, payload) {
		t.Fatalf("payload = %v, want %v", data, payload)
	}
	if &data[0] != &buffer[0] {
		t.Fatal("payload was not read into the provided buffer")
	}

	data, err = ReadPDUDataInto(bytes.NewReader(payload), uint32(len(payload)), make([]byte, 2))
	if err != nil || !bytes.Equal(data, payload) {
		t.Fatalf("ReadPDUDataInto() with a short buffer = %v, %v", data, err)
	}

	data, err = ReadPDUDataInto(bytes.NewReader(nil), 0, buffer)
	if err != nil || data != nil {
		t.Fatalf("ReadPDUDataInto(0) = %v, %v", data, err)
	}
}

// TestRawPDUReadMaxIntoReusesPayloadBuffer verifies the PDU-level entry point
// used by the receive loop.
func TestRawPDUReadMaxIntoReusesPayloadBuffer(t *testing.T) {
	written := NewRawPDU(TypePDataTF, bytes.Repeat([]byte{0xAA}, 32))
	var wire bytes.Buffer
	if err := written.Write(&wire); err != nil {
		t.Fatalf("Write() error = %v", err)
	}

	payload := make([]byte, 64)
	read := &RawPDU{}
	if err := read.ReadMaxInto(bytes.NewReader(wire.Bytes()), 0, payload); err != nil {
		t.Fatalf("ReadMaxInto() error = %v", err)
	}
	if !bytes.Equal(read.Data, written.Data) {
		t.Fatalf("data = %v, want %v", read.Data, written.Data)
	}
	if &read.Data[0] != &payload[0] {
		t.Fatal("payload buffer was not reused")
	}
}
