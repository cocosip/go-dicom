// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package service

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/network/dimse"
	"github.com/cocosip/go-dicom/pkg/network/pdu"
)

// TestSendMessageCStoreWriterValidationErrorSendsNothing covers a local data
// set validation failure before the writer produces bytes: no command set, data
// fragment, or A-ABORT may reach the wire and the association stays usable.
func TestSendMessageCStoreWriterValidationErrorSendsNothing(t *testing.T) {
	assoc := createTestAssociation()
	conn := &recordingConn{}
	service := acceptedService(t, conn, assoc, WithAssociationRequestor(true))
	t.Cleanup(func() { _ = service.Close() })

	ds := dataset.NewWithTransferSyntax(transfer.ExplicitVRLittleEndian)
	for _, elem := range []element.Element{
		element.NewString(tag.SOPClassUID, vr.UI, []string{testCTImageStorageUID}),
		element.NewString(tag.SOPInstanceUID, vr.UI, []string{testStudyInstanceUID}),
		element.NewString(tag.PatientName, vr.PN, []string{"Müller"}),
	} {
		if err := ds.Add(elem); err != nil {
			t.Fatalf("Dataset.Add(%s) error = %v", elem.Tag(), err)
		}
	}
	msg, err := dimse.NewCStoreRequest(ds)
	if err != nil {
		t.Fatalf("NewCStoreRequest() error = %v", err)
	}
	if err := msg.SetMessageID(7); err != nil {
		t.Fatalf("SetMessageID() error = %v", err)
	}

	err = service.sendMessage(&sendRequest{message: msg, resultCh: make(chan error, 1)})
	if err == nil || !strings.Contains(err.Error(), "Specific Character Set is not declared") {
		t.Fatalf("sendMessage() error = %v, want writer character-set validation error", err)
	}
	if len(conn.writes) != 0 {
		t.Fatalf("sendMessage() wrote %d chunks before validation succeeded, want none", len(conn.writes))
	}
	if state := service.GetState(); state != StateAssociationAccepted {
		t.Fatalf("service state = %s, want %s without an abort", state, StateAssociationAccepted)
	}
}

// TestSendMessageCStoreEmptyDatasetFailsBeforeCommand verifies that a C-STORE
// with no data set bytes is rejected by Finish without emitting the command.
func TestSendMessageCStoreEmptyDatasetFailsBeforeCommand(t *testing.T) {
	assoc := createTestAssociation()
	conn := &recordingConn{}
	service := acceptedService(t, conn, assoc, WithAssociationRequestor(true))
	t.Cleanup(func() { _ = service.Close() })

	ds := dataset.NewWithTransferSyntax(transfer.ExplicitVRLittleEndian)
	msg, err := dimse.NewCStoreRequestWithUIDs(testCTImageStorageUID, testStudyInstanceUID, ds)
	if err != nil {
		t.Fatalf("NewCStoreRequestWithUIDs() error = %v", err)
	}
	if err := msg.SetMessageID(8); err != nil {
		t.Fatalf("SetMessageID() error = %v", err)
	}

	err = service.sendMessage(&sendRequest{message: msg, resultCh: make(chan error, 1)})
	if err == nil || !strings.Contains(err.Error(), "requires a non-empty data set") {
		t.Fatalf("sendMessage() error = %v, want empty data set error", err)
	}
	if len(conn.writes) != 0 {
		t.Fatalf("sendMessage() wrote %d chunks for an empty C-STORE data set, want none", len(conn.writes))
	}
	if state := service.GetState(); state != StateAssociationAccepted {
		t.Fatalf("service state = %s, want %s without an abort", state, StateAssociationAccepted)
	}
}

// cstoreFailOnceConn fails one Write call and lets later calls (such as the
// A-ABORT that follows) through so tests can inspect what reached the peer.
type cstoreFailOnceConn struct {
	*recordingConn
	failAt   int
	attempts int
	failed   bool
}

func (c *cstoreFailOnceConn) Write(p []byte) (int, error) {
	c.attempts++
	if !c.failed && c.attempts == c.failAt {
		c.failed = true
		return 0, errors.New("injected connection write failure")
	}
	return c.recordingConn.Write(p)
}

// TestSendMessageCStoreMidStreamWriteErrorAborts verifies that a write error
// after the command and at least one data PDU were emitted aborts the
// association instead of leaving the peer waiting for the remaining fragments.
func TestSendMessageCStoreMidStreamWriteErrorAborts(t *testing.T) {
	assoc := createTestAssociation()
	assoc.MaxPDULength = 512
	conn := &cstoreFailOnceConn{recordingConn: &recordingConn{}, failAt: 5}
	service := acceptedService(t, conn, assoc, WithAssociationRequestor(true))
	t.Cleanup(func() { _ = service.Close() })

	ds := newCStorePixelDataset(t, transfer.ExplicitVRLittleEndian, bytes.Repeat([]byte{0x34, 0x12}, 50000))
	msg, err := dimse.NewCStoreRequest(ds)
	if err != nil {
		t.Fatalf("NewCStoreRequest() error = %v", err)
	}
	if err := msg.SetMessageID(9); err != nil {
		t.Fatalf("SetMessageID() error = %v", err)
	}

	err = service.sendMessage(&sendRequest{message: msg, resultCh: make(chan error, 1)})
	if err == nil || !strings.Contains(err.Error(), "injected connection write failure") {
		t.Fatalf("sendMessage() error = %v, want injected write failure", err)
	}
	if !conn.failed {
		t.Fatal("injected connection write failure was not triggered")
	}
	if state := service.GetState(); state != StateAborted {
		t.Fatalf("service state = %s, want %s after a mid-stream write error", state, StateAborted)
	}

	var pdvs []*pdu.PDV
	sawAbort := false
	for _, raw := range cstoreReadRecordedPDUs(t, conn.writes) {
		switch raw.Type {
		case pdu.TypePDataTF:
			parsed, err := pdu.ParsePDataTFPDU(raw)
			if err != nil {
				t.Fatalf("ParsePDataTFPDU() error = %v", err)
			}
			pdvs = append(pdvs, parsed...)
		case pdu.TypeAAbort:
			sawAbort = true
		}
	}
	if !sawAbort {
		t.Fatal("no A-ABORT was recorded after the mid-stream write error")
	}
	if len(pdvs) < 2 {
		t.Fatalf("recorded %d PDVs before the write error, want a command and data PDV", len(pdvs))
	}
	if !pdvs[0].IsCommand {
		fatalPDVOrder(t, pdvs)
	}
	if pdvs[1].IsCommand {
		fatalPDVOrder(t, pdvs)
	}
}

// TestSendMessageCStoreLateValidationErrorSendsNothing covers a data-set
// validation failure that occurs after earlier elements, including a large
// Pixel Data value. A streaming-only pass would already have emitted the
// command and several data PDUs; the message must instead fail before any byte
// reaches the wire and leave the association usable.
func TestSendMessageCStoreLateValidationErrorSendsNothing(t *testing.T) {
	assoc := createTestAssociation()
	assoc.MaxPDULength = 512
	conn := &recordingConn{}
	service := acceptedService(t, conn, assoc, WithAssociationRequestor(true))
	t.Cleanup(func() { _ = service.Close() })

	ds := newCStorePixelDataset(t, transfer.ExplicitVRLittleEndian, bytes.Repeat([]byte{0x34, 0x12}, 50000))
	ds.SetAutoValidate(false)
	// This tag sorts after Pixel Data (7FE0,0010), so the encoder reaches it
	// only after streaming the large pixel value. A 3-byte OD value is invalid
	// because its byte-swap unit is 8 bytes.
	invalid := element.NewOtherDouble(tag.New(0x7FE0, 0x0020), []byte{0x01, 0x02, 0x03})
	if err := ds.Add(invalid); err != nil {
		t.Fatalf("Dataset.Add(%s) error = %v", invalid.Tag(), err)
	}
	msg, err := dimse.NewCStoreRequest(ds)
	if err != nil {
		t.Fatalf("NewCStoreRequest() error = %v", err)
	}
	if err := msg.SetMessageID(10); err != nil {
		t.Fatalf("SetMessageID() error = %v", err)
	}

	err = service.sendMessage(&sendRequest{message: msg, resultCh: make(chan error, 1)})
	if err == nil || !strings.Contains(err.Error(), "not divisible") {
		t.Fatalf("sendMessage() error = %v, want late byte-swap validation error", err)
	}
	if len(conn.writes) != 0 {
		t.Fatalf("sendMessage() wrote %d chunks before the late validation error, want none", len(conn.writes))
	}
	if state := service.GetState(); state != StateAssociationAccepted {
		t.Fatalf("service state = %s, want %s without an abort", state, StateAssociationAccepted)
	}
}

func fatalPDVOrder(t *testing.T, pdvs []*pdu.PDV) {
	t.Helper()
	flags := make([]bool, len(pdvs))
	for i, pdv := range pdvs {
		flags[i] = pdv.IsCommand
	}
	t.Fatalf("recorded PDV command flags = %v, want command followed by data", flags)
}

func cstoreReadRecordedPDUs(t *testing.T, writes [][]byte) []*pdu.RawPDU {
	t.Helper()
	var stream bytes.Buffer
	for _, write := range writes {
		_, _ = stream.Write(write)
	}
	var result []*pdu.RawPDU
	for stream.Len() > 0 {
		raw, err := pdu.ReadPDU(&stream)
		if err != nil {
			t.Fatalf("read recorded PDU %d: %v", len(result), err)
		}
		result = append(result, raw)
	}
	return result
}

// TestDatasetPDUWriterDelaysCommandUntilNonEmptyWrite verifies the command set
// is not written for empty Write calls and precedes the first data fragment.
func TestDatasetPDUWriterDelaysCommandUntilNonEmptyWrite(t *testing.T) {
	assoc := createTestAssociation()
	conn := &recordingConn{}
	service := acceptedService(t, conn, assoc, WithAssociationRequestor(true))
	t.Cleanup(func() { _ = service.Close() })

	commandData := []byte{0x01, 0x02, 0x03, 0x04}
	stream, err := newDatasetPDUWriter(context.Background(), service, 3, 512, commandData)
	if err != nil {
		t.Fatalf("newDatasetPDUWriter() error = %v", err)
	}
	for _, empty := range [][]byte{nil, []byte{}} {
		n, err := stream.Write(empty)
		if err != nil || n != 0 {
			t.Fatalf("Write(empty) = (%d, %v), want (0, nil)", n, err)
		}
	}
	if len(conn.writes) != 0 {
		t.Fatalf("writer emitted %d chunks before non-empty data, want none", len(conn.writes))
	}
	if stream.commandSent {
		t.Fatal("commandSent = true before non-empty data was written")
	}

	if n, err := stream.Write([]byte{0x10, 0x20, 0x30}); err != nil || n != 3 {
		t.Fatalf("Write(data) = (%d, %v), want (3, nil)", n, err)
	}
	pdvs := readRecordedPDVs(t, conn)
	if len(pdvs) != 1 || !pdvs[0].IsCommand {
		t.Fatalf("PDVs after first Write = %#v, want only the command PDV", pdvs)
	}
	if !bytes.Equal(pdvs[0].Data, commandData) {
		t.Fatalf("command PDV data = %v, want %v", pdvs[0].Data, commandData)
	}

	if err := stream.Finish(); err != nil {
		t.Fatalf("Finish() error = %v", err)
	}
	pdvs = readRecordedPDVs(t, conn)
	if len(pdvs) != 2 {
		t.Fatalf("recorded %d PDVs after Finish, want command plus one data PDV", len(pdvs))
	}
	if !pdvs[0].IsCommand || pdvs[1].IsCommand {
		t.Fatalf("PDV command flags = [%v %v], want [true false]", pdvs[0].IsCommand, pdvs[1].IsCommand)
	}
	if !pdvs[1].IsLastFragment {
		t.Fatal("data PDV is not marked as the last fragment")
	}
	if !bytes.Equal(pdvs[1].Data, []byte{0x10, 0x20, 0x30, 0x00}) {
		t.Fatalf("data PDV payload = %v, want padded [16 32 48 0]", pdvs[1].Data)
	}
}
