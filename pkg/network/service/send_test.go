// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/cocosip/go-dicom/pkg/dicom/codec"
	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/dicom/uid"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/imaging/transcode"
	"github.com/cocosip/go-dicom/pkg/io/buffer"
	"github.com/cocosip/go-dicom/pkg/network/association"
	"github.com/cocosip/go-dicom/pkg/network/dimse"
	"github.com/cocosip/go-dicom/pkg/network/pdu"
)

// acceptedService returns a Service in the established state for tests that
// exercise encoding/transmission without running the association handshake.
func acceptedService(t *testing.T, conn net.Conn, assoc *association.Association, opts ...Option) *Service {
	t.Helper()
	svc := NewService(conn, assoc, opts...)
	if err := svc.setState(StateAssociationAccepted); err != nil {
		t.Fatalf("setState() error = %v", err)
	}
	return svc
}

func newServiceTranscodeManager(t *testing.T, codecs ...codec.Codec) *transcode.Manager {
	t.Helper()
	registry := codec.NewRegistry()
	for _, registered := range codecs {
		if _, err := registry.Replace(registered); err != nil {
			t.Fatalf("Registry.Replace() error = %v", err)
		}
	}
	manager, err := transcode.NewManager(registry)
	if err != nil {
		t.Fatalf("transcode.NewManager() error = %v", err)
	}
	return manager
}

func TestEncodeDIMSEMessage(t *testing.T) {
	// Create a C-ECHO request
	req := dimse.NewCEchoRequest()
	if err := req.SetMessageID(1); err != nil {
		t.Fatalf("SetMessageID failed: %v", err)
	}

	// Encode the message
	commandData, datasetData, err := EncodeDIMSEMessage(req, transfer.ExplicitVRLittleEndian)
	if err != nil {
		t.Fatalf("EncodeDIMSEMessage failed: %v", err)
	}

	// Command data should not be empty
	if len(commandData) == 0 {
		t.Error("Command data is empty")
	}

	// C-ECHO should not have dataset
	if datasetData != nil {
		t.Error("C-ECHO should not have dataset")
	}
}

func TestGroupPDVsIntoPDUsUsesVariableFieldMaximum(t *testing.T) {
	service := NewService(nil, nil, WithMaxPDULength(16))
	t.Cleanup(func() { _ = service.Close() })
	groups := service.groupPDVsIntoPDUs([]*pdu.PDV{
		{PresentationContextID: 1, IsCommand: true, Data: []byte{1, 2}},
		{PresentationContextID: 1, IsCommand: true, Data: []byte{3, 4}},
	})
	if len(groups) != 1 || len(groups[0]) != 2 {
		t.Fatalf("groups = %#v, want one PDU containing two PDVs", groups)
	}
}

func TestEncodeDIMSEMessageWithDataset(t *testing.T) {
	t.Skip("Skipping test - CreateTestDataset helper not yet implemented")
	// TODO: Implement this test once we have a test dataset creation helper
	// Create a C-STORE request with dataset
	// ds := dimse.CreateTestDataset() // Helper to create test dataset
	// req, err := dimse.NewCStoreRequest(ds)
	// if err != nil {
	// 	t.Skip("Skipping test - NewCStoreRequest requires valid dataset")
	// 	return
	// }
	//
	// req.SetMessageID(1)
	//
	// // Encode the message
	// commandData, datasetData, err := EncodeDIMSEMessage(req, transfer.ExplicitVRLittleEndian)
	// if err != nil {
	// 	t.Fatalf("EncodeDIMSEMessage failed: %v", err)
	// }
	//
	// // Both command and dataset should be present
	// if len(commandData) == 0 {
	// 	t.Error("Command data is empty")
	// }
	//
	// if len(datasetData) == 0 {
	// 	t.Error("Dataset data is empty for C-STORE")
	// }
}

func TestServiceStart(t *testing.T) {
	// Create a pipe connection
	server, client := net.Pipe()
	defer func() { _ = server.Close() }()
	defer func() { _ = client.Close() }()

	// Create service
	service := NewService(client, nil)
	defer func() { _ = service.Close() }()

	// Start service
	err := service.Start()
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	// Give goroutines time to start
	time.Sleep(50 * time.Millisecond)

	// Close service
	_ = service.Close()

	// Give goroutines time to stop
	time.Sleep(50 * time.Millisecond)
}

func TestSendMessage(t *testing.T) {
	// Create a pipe connection
	server, client := net.Pipe()
	defer func() { _ = server.Close() }()
	defer func() { _ = client.Close() }()

	// Create an association with a presentation context for C-ECHO
	assoc := createTestAssociation()

	// Create service with association
	service := acceptedService(t, client, assoc, WithAssociationRequestor(true))
	defer func() { _ = service.Close() }()

	// Create a send request
	req := dimse.NewCEchoRequest()
	if err := req.SetMessageID(1); err != nil {
		t.Fatalf("SetMessageID failed: %v", err)
	}

	sendReq := &sendRequest{
		message:  req,
		resultCh: make(chan error, 1),
	}

	// Start a goroutine to read from server side
	go func() {
		// Just read and discard data to prevent blocking
		buf := make([]byte, 4096)
		for {
			_, err := server.Read(buf)
			if err != nil {
				return
			}
		}
	}()

	// Send message
	err := service.sendMessage(sendReq)
	if err != nil {
		t.Fatalf("sendMessage failed: %v", err)
	}
	if got := req.PresentationContextID(); got != 1 {
		t.Fatalf("PresentationContextID = %d, want negotiated context 1", got)
	}
}

func TestSendMessageRejectsExplicitUnacceptedPresentationContext(t *testing.T) {
	assoc := association.NewAssociation("TEST-SCU", "TEST-SCP")
	pc := association.NewPresentationContext(1, uid.Verification.UID(), transfer.ExplicitVRLittleEndian)
	pc.Reject(association.ResultAbstractSyntaxNotSupported)
	if err := assoc.AddPresentationContext(pc); err != nil {
		t.Fatalf("AddPresentationContext() error = %v", err)
	}

	service := NewService(nil, assoc, WithAssociationRequestor(true))
	t.Cleanup(func() { _ = service.Close() })
	req := dimse.NewCEchoRequest()
	req.SetPresentationContextID(1)

	err := service.sendMessage(&sendRequest{message: req, resultCh: make(chan error, 1)})
	if err == nil {
		t.Fatal("sendMessage() error = nil, want rejected presentation context error")
	}
}

func TestSendMessageRejectsUnknownExplicitPresentationContext(t *testing.T) {
	// A response must use the presentation context of its request, so an unknown
	// explicit ID is an error rather than an invitation to switch contexts.
	assoc := createTestAssociation()

	service := acceptedService(t, &recordingConn{}, assoc, WithAssociationRequestor(true))
	t.Cleanup(func() { _ = service.Close() })
	resp := dimse.NewCEchoResponseSuccess(1)
	resp.SetPresentationContextID(99)

	err := service.sendMessage(&sendRequest{message: resp, resultCh: make(chan error, 1)})
	if err == nil || !strings.Contains(err.Error(), "not part of the association") {
		t.Fatalf("sendMessage() error = %v, want unknown presentation context error", err)
	}
}

func TestSendMessageRequestFallsBackFromStalePresentationContextID(t *testing.T) {
	// A request object reused on a second association can carry the context ID
	// negotiated by the first one. Requests may still resolve by abstract
	// syntax; only responses are pinned to the request's context (PS3.7 9.3).
	assoc := association.NewAssociation("TEST-SCU", "TEST-SCP")
	pc := association.NewPresentationContext(3, uid.Verification.UID(), transfer.ExplicitVRLittleEndian)
	pc.Accept(transfer.ExplicitVRLittleEndian)
	if err := assoc.AddPresentationContext(pc); err != nil {
		t.Fatalf("AddPresentationContext() error = %v", err)
	}

	service := acceptedService(t, &recordingConn{}, assoc, WithAssociationRequestor(true))
	t.Cleanup(func() { _ = service.Close() })
	req := dimse.NewCEchoRequest()
	req.SetPresentationContextID(1)

	if err := service.sendMessage(&sendRequest{message: req, resultCh: make(chan error, 1)}); err != nil {
		t.Fatalf("sendMessage() error = %v, want abstract-syntax fallback", err)
	}
	if got, want := req.PresentationContextID(), uint8(3); got != want {
		t.Fatalf("PresentationContextID() = %d, want negotiated ID %d", got, want)
	}
}

func TestSendMessageUsesNegotiatedRemoteMaxPDULength(t *testing.T) {
	assoc := createTestAssociation()
	assoc.MaxPDULength = 256

	conn := &recordingConn{}
	service := acceptedService(t, conn, assoc, WithAssociationRequestor(true), WithMaxPDULength(4096))

	ds := dataset.NewWithTransferSyntax(transfer.ExplicitVRLittleEndian)
	_ = ds.Add(element.NewString(tag.SOPClassUID, vr.UI, []string{testCTImageStorageUID}))
	_ = ds.Add(element.NewString(tag.SOPInstanceUID, vr.UI, []string{testStudyInstanceUID}))
	_ = ds.Add(element.NewOtherByte(tag.PixelData, bytes.Repeat([]byte{0x7f}, 2048)))

	msg, err := dimse.NewCStoreRequest(ds)
	if err != nil {
		t.Fatalf("NewCStoreRequest() error = %v", err)
	}
	if err := msg.SetMessageID(1); err != nil {
		t.Fatalf("SetMessageID() error = %v", err)
	}

	sendReq := &sendRequest{
		message:  msg,
		resultCh: make(chan error, 1),
	}

	if err := service.sendMessage(sendReq); err != nil {
		t.Fatalf("sendMessage() error = %v", err)
	}
	if len(conn.writes) < 2 {
		t.Fatalf("sendMessage() wrote %d PDU(s), want fragmentation", len(conn.writes))
	}
	for i, write := range conn.writes {
		if len(write) > int(assoc.MaxPDULength) {
			t.Fatalf("PDU %d length = %d, exceeds negotiated remote maximum %d", i, len(write), assoc.MaxPDULength)
		}
	}
}

func TestSendMessagePrefersCStoreSourceTransferSyntax(t *testing.T) {
	assoc := association.NewAssociation("TEST-SCU", "TEST-SCP")
	addAcceptedPresentationContext(t, assoc, 3, transfer.ExplicitVRBigEndian)
	addAcceptedPresentationContext(t, assoc, 5, transfer.ExplicitVRLittleEndian)

	originalPixelData := []byte{0x34, 0x12}
	ds := newCStorePixelDataset(t, transfer.ExplicitVRLittleEndian, originalPixelData)
	msg, err := dimse.NewCStoreRequest(ds)
	if err != nil {
		t.Fatalf("NewCStoreRequest() error = %v", err)
	}

	conn := &recordingConn{}
	service := acceptedService(t, conn, assoc, WithAssociationRequestor(true))
	if err := service.sendMessage(&sendRequest{message: msg, resultCh: make(chan error, 1)}); err != nil {
		t.Fatalf("sendMessage() error = %v", err)
	}

	pdvs := readRecordedPDVs(t, conn)
	if len(pdvs) == 0 {
		t.Fatal("sendMessage() wrote no PDVs")
	}
	for i, pdv := range pdvs {
		if pdv.PresentationContextID != 5 {
			t.Fatalf("PDV %d presentation context ID = %d, want 5 for the source transfer syntax", i, pdv.PresentationContextID)
		}
	}

	pixelData, ok := ds.Get(tag.PixelData)
	if !ok {
		t.Fatal("source dataset lost PixelData")
	}
	if got := pixelData.(*element.OtherWord).GetData(); !bytes.Equal(got, originalPixelData) {
		t.Fatalf("source PixelData = %v, want unchanged %v", got, originalPixelData)
	}
}

func TestSendMessageTranscodesCStoreToAcceptedTransferSyntax(t *testing.T) {
	assoc := association.NewAssociation("TEST-SCU", "TEST-SCP")
	addAcceptedPresentationContext(t, assoc, 3, transfer.ExplicitVRBigEndian)

	originalPixelData := []byte{0x34, 0x12}
	ds := newCStorePixelDataset(t, transfer.ExplicitVRLittleEndian, originalPixelData)
	msg, err := dimse.NewCStoreRequest(ds)
	if err != nil {
		t.Fatalf("NewCStoreRequest() error = %v", err)
	}

	conn := &recordingConn{}
	service := acceptedService(t, conn, assoc,
		WithAssociationRequestor(true),
		WithTranscodeManager(newServiceTranscodeManager(t)),
	)
	if err := service.sendMessage(&sendRequest{message: msg, resultCh: make(chan error, 1)}); err != nil {
		t.Fatalf("sendMessage() error = %v", err)
	}

	commandData, datasetData := recordedDIMSEData(t, conn)
	_, sentDataset, err := DecodeDIMSEMessage(commandData, datasetData, transfer.ExplicitVRBigEndian)
	if err != nil {
		t.Fatalf("DecodeDIMSEMessage() error = %v", err)
	}
	sentPixelData, ok := sentDataset.Get(tag.PixelData)
	if !ok {
		t.Fatal("sent dataset has no PixelData")
	}
	if got := sentPixelData.(*element.OtherWord).GetData(); !bytes.Equal(got, []byte{0x12, 0x34}) {
		t.Fatalf("sent PixelData = %v, want Big Endian bytes [18 52]", got)
	}

	if ds.InternalTransferSyntax() != transfer.ExplicitVRLittleEndian {
		t.Fatalf("source transfer syntax = %v, want unchanged Explicit VR Little Endian", ds.InternalTransferSyntax())
	}
	sourcePixelData, _ := ds.Get(tag.PixelData)
	if got := sourcePixelData.(*element.OtherWord).GetData(); !bytes.Equal(got, originalPixelData) {
		t.Fatalf("source PixelData = %v, want unchanged %v", got, originalPixelData)
	}
}

func TestSendMessageRejectsCStoreTranscodingWithoutManager(t *testing.T) {
	assoc := association.NewAssociation("TEST-SCU", "TEST-SCP")
	addAcceptedPresentationContext(t, assoc, 3, transfer.ExplicitVRBigEndian)
	ds := newCStorePixelDataset(t, transfer.ExplicitVRLittleEndian, []byte{0x34, 0x12})
	msg, err := dimse.NewCStoreRequest(ds)
	if err != nil {
		t.Fatal(err)
	}

	service := acceptedService(t, &recordingConn{}, assoc, WithAssociationRequestor(true))
	err = service.sendMessage(&sendRequest{message: msg, resultCh: make(chan error, 1)})
	if !errors.Is(err, ErrTranscodeManagerUnavailable) {
		t.Fatalf("sendMessage() error = %v, want ErrTranscodeManagerUnavailable", err)
	}
}

func TestSendMessageRejectsCStoreWithoutUsableTransferSyntax(t *testing.T) {
	assoc := association.NewAssociation("TEST-SCU", "TEST-SCP")
	addAcceptedPresentationContext(t, assoc, 3, transfer.ExplicitVRLittleEndian)

	ds := newCStorePixelDataset(t, transfer.JPEG2000Lossless, []byte{0x00, 0x00})
	fragments := element.NewOtherByteFragment(tag.PixelData)
	fragments.AddFragment(buffer.NewMemory([]byte{0xff, 0x4f, 0xff, 0x51}))
	if err := ds.AddOrUpdate(fragments); err != nil {
		t.Fatalf("Dataset.AddOrUpdate(PixelData) error = %v", err)
	}
	msg, err := dimse.NewCStoreRequest(ds)
	if err != nil {
		t.Fatalf("NewCStoreRequest() error = %v", err)
	}

	conn := &recordingConn{}
	service := acceptedService(t, conn, assoc,
		WithAssociationRequestor(true),
		WithTranscodeManager(newServiceTranscodeManager(t)),
	)
	err = service.sendMessage(&sendRequest{message: msg, resultCh: make(chan error, 1)})
	if err == nil {
		t.Fatal("sendMessage() error = nil, want untranscodable transfer syntax error")
	}
	if !errors.Is(err, transcode.ErrCodecUnavailable) {
		t.Fatalf("sendMessage() error = %v, want ErrCodecUnavailable", err)
	}
	for _, want := range []string{
		testCTImageStorageUID,
		transfer.JPEG2000Lossless.UID().UID(),
		transfer.ExplicitVRLittleEndian.UID().UID(),
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("sendMessage() error = %q, want it to contain %q", err, want)
		}
	}
	if len(conn.writes) != 0 {
		t.Fatalf("sendMessage() wrote %d network chunks before rejecting the dataset", len(conn.writes))
	}
}

func TestSendMessageUsesRegisteredCodecForCStoreTranscoding(t *testing.T) {
	assoc := association.NewAssociation("TEST-SCU", "TEST-SCP")
	addAcceptedPresentationContext(t, assoc, 3, transfer.ExplicitVRLittleEndian)

	ds := newCStorePixelDataset(t, transfer.JPEG2000Lossless, []byte{0x00, 0x00})
	fragments := element.NewOtherByteFragment(tag.PixelData)
	fragments.AddFragment(buffer.NewMemory([]byte{0x34, 0x12}))
	if err := ds.AddOrUpdate(fragments); err != nil {
		t.Fatalf("Dataset.AddOrUpdate(PixelData) error = %v", err)
	}
	msg, err := dimse.NewCStoreRequest(ds)
	if err != nil {
		t.Fatalf("NewCStoreRequest() error = %v", err)
	}

	conn := &recordingConn{}
	service := acceptedService(t, conn, assoc,
		WithAssociationRequestor(true),
		WithTranscodeManager(newServiceTranscodeManager(t,
			passthroughCodec{syntax: transfer.JPEG2000Lossless},
		)),
	)
	if err := service.sendMessage(&sendRequest{message: msg, resultCh: make(chan error, 1)}); err != nil {
		t.Fatalf("sendMessage() error = %v", err)
	}

	commandData, datasetData := recordedDIMSEData(t, conn)
	_, sentDataset, err := DecodeDIMSEMessage(commandData, datasetData, transfer.ExplicitVRLittleEndian)
	if err != nil {
		t.Fatalf("DecodeDIMSEMessage() error = %v", err)
	}
	sentPixelData, ok := sentDataset.Get(tag.PixelData)
	if !ok {
		t.Fatal("sent dataset has no PixelData")
	}
	if got := sentPixelData.(*element.OtherWord).GetData(); !bytes.Equal(got, []byte{0x34, 0x12}) {
		t.Fatalf("sent PixelData = %v, want decoded bytes [52 18]", got)
	}
	if _, ok := ds.Get(tag.PixelData); !ok {
		t.Fatal("source dataset lost PixelData")
	}
}

func TestSendMessageConvertsDecodedCStorePixelsToAcceptedBigEndian(t *testing.T) {
	assoc := association.NewAssociation("TEST-SCU", "TEST-SCP")
	addAcceptedPresentationContext(t, assoc, 3, transfer.ExplicitVRBigEndian)
	ds := newCStorePixelDataset(t, transfer.JPEG2000Lossless, []byte{0x00, 0x00})
	fragments := element.NewOtherByteFragment(tag.PixelData)
	fragments.AddFragment(buffer.NewMemory([]byte{0x34, 0x12}))
	if err := ds.AddOrUpdate(fragments); err != nil {
		t.Fatalf("Dataset.AddOrUpdate(PixelData) error = %v", err)
	}
	msg, err := dimse.NewCStoreRequest(ds)
	if err != nil {
		t.Fatalf("NewCStoreRequest() error = %v", err)
	}

	conn := &recordingConn{}
	service := acceptedService(t, conn, assoc,
		WithAssociationRequestor(true),
		WithTranscodeManager(newServiceTranscodeManager(t,
			passthroughCodec{syntax: transfer.JPEG2000Lossless},
		)),
	)
	if err := service.sendMessage(&sendRequest{message: msg, resultCh: make(chan error, 1)}); err != nil {
		t.Fatalf("sendMessage() error = %v", err)
	}

	commandData, datasetData := recordedDIMSEData(t, conn)
	_, sentDataset, err := DecodeDIMSEMessage(commandData, datasetData, transfer.ExplicitVRBigEndian)
	if err != nil {
		t.Fatalf("DecodeDIMSEMessage() error = %v", err)
	}
	sentPixelData, ok := sentDataset.Get(tag.PixelData)
	if !ok {
		t.Fatal("sent dataset has no PixelData")
	}
	if got := sentPixelData.(*element.OtherWord).GetData(); !bytes.Equal(got, []byte{0x12, 0x34}) {
		t.Fatalf("sent PixelData = %v, want Big Endian bytes [18 52]", got)
	}
}

type passthroughCodec struct {
	syntax *transfer.Syntax
}

func (c passthroughCodec) Name() string {
	return "passthrough"
}

func (c passthroughCodec) TransferSyntax() *transfer.Syntax {
	return c.syntax
}

func (passthroughCodec) DefaultParameters() codec.Parameters {
	return codec.NoParameters{}
}

func (passthroughCodec) Encode(
	ctx context.Context,
	oldPixelData codec.FrameSource,
	newPixelData codec.FrameSink,
	_ codec.Parameters,
) error {
	return copyPixelFrames(ctx, oldPixelData, newPixelData)
}

func (passthroughCodec) Decode(
	ctx context.Context,
	oldPixelData codec.FrameSource,
	newPixelData codec.FrameSink,
	_ codec.Parameters,
) error {
	return copyPixelFrames(ctx, oldPixelData, newPixelData)
}

func copyPixelFrames(ctx context.Context, oldPixelData codec.FrameSource, newPixelData codec.FrameSink) error {
	for i := 0; i < oldPixelData.FrameCount(); i++ {
		frame, err := oldPixelData.Frame(ctx, i)
		if err != nil {
			return err
		}
		if err := newPixelData.AddFrame(ctx, frame); err != nil {
			return err
		}
	}
	return nil
}

func TestSendMessageRejectsCStorePixelDataWithoutSourceTransferSyntax(t *testing.T) {
	assoc := association.NewAssociation("TEST-SCU", "TEST-SCP")
	addAcceptedPresentationContext(t, assoc, 3, transfer.ExplicitVRLittleEndian)

	ds := newCStorePixelDataset(t, transfer.ExplicitVRLittleEndian, []byte{0x34, 0x12})
	ds.SetInternalTransferSyntax(nil)
	msg, err := dimse.NewCStoreRequest(ds)
	if err != nil {
		t.Fatalf("NewCStoreRequest() error = %v", err)
	}

	conn := &recordingConn{}
	service := acceptedService(t, conn, assoc, WithAssociationRequestor(true))
	err = service.sendMessage(&sendRequest{message: msg, resultCh: make(chan error, 1)})
	if err == nil {
		t.Fatal("sendMessage() error = nil, want missing source transfer syntax error")
	}
	if !strings.Contains(err.Error(), "source transfer syntax is unknown") {
		t.Fatalf("sendMessage() error = %q, want unknown source transfer syntax context", err)
	}
	if len(conn.writes) != 0 {
		t.Fatalf("sendMessage() wrote %d network chunks before rejecting the dataset", len(conn.writes))
	}
}

func TestSendMessageDoesNotRequireCodecWithoutPixelData(t *testing.T) {
	assoc := association.NewAssociation("TEST-SCU", "TEST-SCP")
	addAcceptedPresentationContext(t, assoc, 3, transfer.ExplicitVRLittleEndian)
	ds := dataset.NewWithTransferSyntax(transfer.JPEG2000Lossless)
	_ = ds.Add(element.NewString(tag.SOPClassUID, vr.UI, []string{testCTImageStorageUID}))
	_ = ds.Add(element.NewString(tag.SOPInstanceUID, vr.UI, []string{testStudyInstanceUID}))
	_ = ds.Add(element.NewString(tag.PatientName, vr.PN, []string{"NoPixel^Object"}))
	msg, err := dimse.NewCStoreRequest(ds)
	if err != nil {
		t.Fatalf("NewCStoreRequest() error = %v", err)
	}

	conn := &recordingConn{}
	service := acceptedService(t, conn, assoc, WithAssociationRequestor(true))
	if err := service.sendMessage(&sendRequest{message: msg, resultCh: make(chan error, 1)}); err != nil {
		t.Fatalf("sendMessage() error = %v, want direct encoding without a pixel codec", err)
	}

	commandData, datasetData := recordedDIMSEData(t, conn)
	_, sentDataset, err := DecodeDIMSEMessage(commandData, datasetData, transfer.ExplicitVRLittleEndian)
	if err != nil {
		t.Fatalf("DecodeDIMSEMessage() error = %v", err)
	}
	if got, ok := sentDataset.GetString(tag.PatientName); !ok || got != "NoPixel^Object" {
		t.Fatalf("sent PatientName = %q, %v; want NoPixel^Object, true", got, ok)
	}
}

func TestSendMessageValidatesExplicitCStoreContextWithoutPixelData(t *testing.T) {
	tests := []struct {
		name    string
		context *association.PresentationContext
		wantErr string
	}{
		{
			name:    "rejected context",
			context: association.NewPresentationContext(3, testCTImageStorageUID, transfer.ExplicitVRLittleEndian),
			wantErr: "is not accepted",
		},
		{
			name: "wrong SOP Class",
			context: func() *association.PresentationContext {
				pc := association.NewPresentationContext(3, verificationSOPClassUID, transfer.ExplicitVRLittleEndian)
				pc.Accept(transfer.ExplicitVRLittleEndian)
				return pc
			}(),
			wantErr: "is for SOP Class",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assoc := association.NewAssociation("TEST-SCU", "TEST-SCP")
			if err := assoc.AddPresentationContext(tt.context); err != nil {
				t.Fatalf("AddPresentationContext() error = %v", err)
			}
			ds := dataset.New()
			_ = ds.Add(element.NewString(tag.SOPClassUID, vr.UI, []string{testCTImageStorageUID}))
			_ = ds.Add(element.NewString(tag.SOPInstanceUID, vr.UI, []string{testStudyInstanceUID}))
			msg, err := dimse.NewCStoreRequest(ds)
			if err != nil {
				t.Fatalf("NewCStoreRequest() error = %v", err)
			}
			msg.SetPresentationContextID(3)

			conn := &recordingConn{}
			service := acceptedService(t, conn, assoc, WithAssociationRequestor(true))
			err = service.sendMessage(&sendRequest{message: msg, resultCh: make(chan error, 1)})
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("sendMessage() error = %v, want error containing %q", err, tt.wantErr)
			}
			if len(conn.writes) != 0 {
				t.Fatalf("sendMessage() wrote %d network chunks before rejecting the context", len(conn.writes))
			}
		})
	}
}

func TestDecodedCStoreDatasetCanBeForwarded(t *testing.T) {
	source := newCStorePixelDataset(t, transfer.ExplicitVRLittleEndian, []byte{0x34, 0x12})
	sourceMessage, err := dimse.NewCStoreRequest(source)
	if err != nil {
		t.Fatalf("NewCStoreRequest(source) error = %v", err)
	}
	commandData, datasetData, err := EncodeDIMSEMessage(sourceMessage, transfer.ExplicitVRLittleEndian)
	if err != nil {
		t.Fatalf("EncodeDIMSEMessage() error = %v", err)
	}
	_, received, err := DecodeDIMSEMessage(commandData, datasetData, transfer.ExplicitVRLittleEndian)
	if err != nil {
		t.Fatalf("DecodeDIMSEMessage() error = %v", err)
	}
	if received.InternalTransferSyntax() != transfer.ExplicitVRLittleEndian {
		t.Fatalf("received transfer syntax = %v, want Explicit VR Little Endian", received.InternalTransferSyntax())
	}

	forwardMessage, err := dimse.NewCStoreRequest(received)
	if err != nil {
		t.Fatalf("NewCStoreRequest(received) error = %v", err)
	}
	assoc := association.NewAssociation("FORWARD-SCU", "DESTINATION-SCP")
	addAcceptedPresentationContext(t, assoc, 3, transfer.ExplicitVRLittleEndian)
	conn := &recordingConn{}
	service := acceptedService(t, conn, assoc, WithAssociationRequestor(true))
	if err := service.sendMessage(&sendRequest{message: forwardMessage, resultCh: make(chan error, 1)}); err != nil {
		t.Fatalf("forward sendMessage() error = %v", err)
	}
	if len(conn.writes) == 0 {
		t.Fatal("forward sendMessage() wrote no network data")
	}
}

func TestSendMessageHonorsExplicitCStorePresentationContext(t *testing.T) {
	assoc := association.NewAssociation("TEST-SCU", "TEST-SCP")
	addAcceptedPresentationContext(t, assoc, 3, transfer.ExplicitVRBigEndian)
	addAcceptedPresentationContext(t, assoc, 5, transfer.ExplicitVRLittleEndian)

	ds := newCStorePixelDataset(t, transfer.ExplicitVRLittleEndian, []byte{0x34, 0x12})
	msg, err := dimse.NewCStoreRequest(ds)
	if err != nil {
		t.Fatalf("NewCStoreRequest() error = %v", err)
	}
	msg.SetPresentationContextID(3)

	conn := &recordingConn{}
	service := acceptedService(t, conn, assoc,
		WithAssociationRequestor(true),
		WithTranscodeManager(newServiceTranscodeManager(t)),
	)
	if err := service.sendMessage(&sendRequest{message: msg, resultCh: make(chan error, 1)}); err != nil {
		t.Fatalf("sendMessage() error = %v", err)
	}

	commandData, datasetData := recordedDIMSEData(t, conn)
	_, sentDataset, err := DecodeDIMSEMessage(commandData, datasetData, transfer.ExplicitVRBigEndian)
	if err != nil {
		t.Fatalf("DecodeDIMSEMessage() error = %v", err)
	}
	sentPixelData, _ := sentDataset.Get(tag.PixelData)
	if got := sentPixelData.(*element.OtherWord).GetData(); !bytes.Equal(got, []byte{0x12, 0x34}) {
		t.Fatalf("sent PixelData = %v, want Big Endian bytes [18 52]", got)
	}
}

func addAcceptedPresentationContext(t *testing.T, assoc *association.Association, id byte, ts *transfer.Syntax) {
	t.Helper()
	pc := association.NewPresentationContext(id, testCTImageStorageUID, ts)
	pc.Accept(ts)
	if err := assoc.AddPresentationContext(pc); err != nil {
		t.Fatalf("AddPresentationContext() error = %v", err)
	}
}

func newCStorePixelDataset(t *testing.T, ts *transfer.Syntax, pixelData []byte) *dataset.Dataset {
	t.Helper()
	ds := dataset.NewWithTransferSyntax(ts)
	for _, elem := range []element.Element{
		element.NewString(tag.SOPClassUID, vr.UI, []string{testCTImageStorageUID}),
		element.NewString(tag.SOPInstanceUID, vr.UI, []string{testStudyInstanceUID}),
		element.NewUnsignedShort(tag.Rows, []uint16{1}),
		element.NewUnsignedShort(tag.Columns, []uint16{1}),
		element.NewUnsignedShort(tag.BitsAllocated, []uint16{16}),
		element.NewUnsignedShort(tag.BitsStored, []uint16{16}),
		element.NewUnsignedShort(tag.HighBit, []uint16{15}),
		element.NewUnsignedShort(tag.SamplesPerPixel, []uint16{1}),
		element.NewUnsignedShort(tag.PixelRepresentation, []uint16{0}),
		element.NewString(tag.PhotometricInterpretation, vr.CS, []string{testMonochrome2}),
		element.NewOtherWord(tag.PixelData, append([]byte(nil), pixelData...)),
	} {
		if err := ds.Add(elem); err != nil {
			t.Fatalf("Dataset.Add(%s) error = %v", elem.Tag(), err)
		}
	}
	return ds
}

func readRecordedPDVs(t *testing.T, conn *recordingConn) []*pdu.PDV {
	t.Helper()
	var stream bytes.Buffer
	for _, write := range conn.writes {
		_, _ = stream.Write(write)
	}

	var result []*pdu.PDV
	for i := 0; stream.Len() > 0; i++ {
		raw, err := pdu.ReadPDU(&stream)
		if err != nil {
			t.Fatalf("read recorded PDU %d: %v", i, err)
		}
		pdvs, err := pdu.ParsePDataTFPDU(raw)
		if err != nil {
			t.Fatalf("parse recorded PDU %d: %v", i, err)
		}
		result = append(result, pdvs...)
	}
	return result
}

func recordedDIMSEData(t *testing.T, conn *recordingConn) ([]byte, []byte) {
	t.Helper()
	const wantContextID byte = 3
	var commandData []byte
	var datasetData []byte
	for i, pdv := range readRecordedPDVs(t, conn) {
		if pdv.PresentationContextID != wantContextID {
			t.Fatalf("PDV %d presentation context ID = %d, want %d", i, pdv.PresentationContextID, wantContextID)
		}
		if pdv.IsCommand {
			commandData = append(commandData, pdv.Data...)
		} else {
			datasetData = append(datasetData, pdv.Data...)
		}
	}
	if len(commandData) == 0 || len(datasetData) == 0 {
		t.Fatalf("recorded DIMSE data has command=%d bytes, dataset=%d bytes", len(commandData), len(datasetData))
	}
	return commandData, datasetData
}

func TestSendMessageReturnsErrorWhenMaxPDUTooSmall(t *testing.T) {
	assoc := createTestAssociation()
	// MaximumLengthReceived excludes the six-byte PDU header. A value of 7
	// cannot hold the six-byte PDV header plus an even command fragment.
	assoc.MaxPDULength = 7

	service := acceptedService(t, &recordingConn{}, assoc, WithAssociationRequestor(true))

	req := dimse.NewCEchoRequest()
	if err := req.SetMessageID(1); err != nil {
		t.Fatalf("SetMessageID() error = %v", err)
	}
	sendReq := &sendRequest{
		message:  req,
		resultCh: make(chan error, 1),
	}

	err := service.sendMessage(sendReq)
	if err == nil {
		t.Fatal("sendMessage() error = nil, want max PDU length error")
	}
}

type recordingConn struct {
	writes [][]byte
}

func (c *recordingConn) Read(_ []byte) (int, error) {
	return 0, io.EOF
}

func (c *recordingConn) Write(p []byte) (int, error) {
	c.writes = append(c.writes, append([]byte(nil), p...))
	return len(p), nil
}

func (c *recordingConn) Close() error {
	return nil
}

func (c *recordingConn) LocalAddr() net.Addr {
	return dummyAddr("local")
}

func (c *recordingConn) RemoteAddr() net.Addr {
	return dummyAddr("remote")
}

func (c *recordingConn) SetDeadline(_ time.Time) error {
	return nil
}

func (c *recordingConn) SetReadDeadline(_ time.Time) error {
	return nil
}

func (c *recordingConn) SetWriteDeadline(_ time.Time) error {
	return nil
}

type dummyAddr string

func (a dummyAddr) Network() string {
	return string(a)
}

func (a dummyAddr) String() string {
	return string(a)
}

// createTestAssociation creates a test association with common presentation contexts
func createTestAssociation() *association.Association {
	assoc := association.NewAssociation("TEST-SCU", "TEST-SCP")

	// Add presentation context for C-ECHO (Verification SOP Class)
	pc := association.NewPresentationContext(1, "1.2.840.10008.1.1", transfer.ExplicitVRLittleEndian)
	pc.AcceptedTransferSyntax = transfer.ExplicitVRLittleEndian
	pc.Result = association.ResultAcceptance
	_ = assoc.AddPresentationContext(pc)

	// Add presentation context for CT Image Storage (for C-STORE tests)
	pc2 := association.NewPresentationContext(3, testCTImageStorageUID, transfer.ExplicitVRLittleEndian)
	pc2.AcceptedTransferSyntax = transfer.ExplicitVRLittleEndian
	pc2.Result = association.ResultAcceptance
	_ = assoc.AddPresentationContext(pc2)

	assoc.SetEstablished(true)
	return assoc
}

func TestSendLoop_ContextCancellation(t *testing.T) {
	// Create a pipe connection
	server, client := net.Pipe()
	defer func() { _ = server.Close() }()
	defer func() { _ = client.Close() }()

	// Create service
	service := NewService(client, nil)
	defer func() { _ = service.Close() }()

	// Create a cancellable context
	ctx, cancel := context.WithCancel(context.Background())

	// Start send loop in goroutine
	errCh := make(chan error, 1)
	go func() {
		errCh <- service.sendLoop(ctx)
	}()

	// Give loop time to start
	time.Sleep(10 * time.Millisecond)

	// Cancel context
	cancel()

	// Wait for loop to exit
	select {
	case err := <-errCh:
		if err != context.Canceled {
			t.Errorf("Expected context.Canceled, got %v", err)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("sendLoop did not exit after context cancellation")
	}
}

func TestGroupPDVsIntoPDUs(t *testing.T) {
	assoc := createTestAssociation()
	service := NewService(nil, assoc, WithMaxPDULength(1000))

	tests := []struct {
		name           string
		pdvDataSizes   []int
		maxPDULength   uint32
		expectedGroups int
	}{
		{
			name:           "Single small PDV",
			pdvDataSizes:   []int{100},
			maxPDULength:   1000,
			expectedGroups: 1,
		},
		{
			name:           "Multiple small PDVs fit in one PDU",
			pdvDataSizes:   []int{100, 100, 100},
			maxPDULength:   1000,
			expectedGroups: 1,
		},
		{
			name:           "PDVs require multiple PDUs",
			pdvDataSizes:   []int{400, 400, 400},
			maxPDULength:   1000,
			expectedGroups: 2, // First: 6 (PDU) + 406 (PDV1) + 406 (PDV2) = 818; Second: 6 + 406 = 412
		},
		{
			name:           "Some PDVs can be packed",
			pdvDataSizes:   []int{300, 300, 100, 100},
			maxPDULength:   1000,
			expectedGroups: 1, // All fit: 6 (PDU) + 306*2 + 106*2 = 830
		},
		{
			name:           "Empty PDV list",
			pdvDataSizes:   []int{},
			maxPDULength:   1000,
			expectedGroups: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Create PDVs with specified data sizes
			var pdvs []*pdu.PDV
			for _, size := range tt.pdvDataSizes {
				pdv := &pdu.PDV{
					PresentationContextID: 1,
					IsCommand:             false,
					IsLastFragment:        false,
					Data:                  make([]byte, size),
				}
				pdvs = append(pdvs, pdv)
			}

			// Update service maxPDULength for this test
			service.config.maxPDULength = tt.maxPDULength

			// Group PDVs
			groups := service.groupPDVsIntoPDUs(pdvs)

			if len(groups) != tt.expectedGroups {
				t.Errorf("Expected %d groups, got %d", tt.expectedGroups, len(groups))
			}

			// Verify each group doesn't exceed max PDU length
			const pduHeaderSize = 6
			for i, group := range groups {
				totalSize := pduHeaderSize
				for _, pdv := range group {
					pdvSize := 4 + 1 + 1 + len(pdv.Data) // length + context ID + header + data
					totalSize += pdvSize
				}
				if totalSize > int(tt.maxPDULength) {
					t.Errorf("Group %d exceeds max PDU length: %d > %d", i, totalSize, tt.maxPDULength)
				}
			}

			// Verify all PDVs are included
			totalPDVs := 0
			for _, group := range groups {
				totalPDVs += len(group)
			}
			if totalPDVs != len(pdvs) {
				t.Errorf("Expected %d PDVs total, got %d", len(pdvs), totalPDVs)
			}
		})
	}
}

func TestSendLoop_ServiceClose(t *testing.T) {
	// Create a pipe connection
	server, client := net.Pipe()
	defer func() { _ = server.Close() }()
	defer func() { _ = client.Close() }()

	// Create service
	service := NewService(client, nil)

	// Start send loop in goroutine
	errCh := make(chan error, 1)
	go func() {
		errCh <- service.sendLoop(service.ctx)
	}()

	// Give loop time to start
	time.Sleep(10 * time.Millisecond)

	// Close service
	_ = service.Close()

	// Wait for loop to exit
	select {
	case err := <-errCh:
		if err != nil && err != context.Canceled {
			t.Errorf("sendLoop returned unexpected error: %v", err)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("sendLoop did not exit after service close")
	}
}

// TestSendMessageStreamsCStoreDataset verifies the streamed C-STORE encoding is
// byte-identical to the buffered encoding, fragments evenly, and marks exactly
// one last data PDV (PS3.8 E.1/E.2).
func TestSendMessageStreamsCStoreDataset(t *testing.T) {
	assoc := createTestAssociation()
	assoc.MaxPDULength = 4096

	conn := &recordingConn{}
	service := acceptedService(t, conn, assoc, WithAssociationRequestor(true))
	t.Cleanup(func() { _ = service.Close() })

	pixelData := make([]byte, 100000)
	for i := range pixelData {
		pixelData[i] = byte(i * 7)
	}
	ds := dataset.NewWithTransferSyntax(transfer.ExplicitVRLittleEndian)
	for _, elem := range []element.Element{
		element.NewString(tag.SOPClassUID, vr.UI, []string{testCTImageStorageUID}),
		element.NewString(tag.SOPInstanceUID, vr.UI, []string{testStudyInstanceUID}),
		element.NewUnsignedShort(tag.Rows, []uint16{100}),
		element.NewUnsignedShort(tag.Columns, []uint16{100}),
		element.NewUnsignedShort(tag.BitsAllocated, []uint16{16}),
		element.NewUnsignedShort(tag.BitsStored, []uint16{16}),
		element.NewUnsignedShort(tag.HighBit, []uint16{15}),
		element.NewUnsignedShort(tag.SamplesPerPixel, []uint16{1}),
		element.NewUnsignedShort(tag.PixelRepresentation, []uint16{0}),
		element.NewString(tag.PhotometricInterpretation, vr.CS, []string{testMonochrome2}),
		element.NewOtherWord(tag.PixelData, pixelData),
	} {
		if err := ds.Add(elem); err != nil {
			t.Fatalf("Dataset.Add(%s) error = %v", elem.Tag(), err)
		}
	}
	msg, err := dimse.NewCStoreRequest(ds)
	if err != nil {
		t.Fatalf("NewCStoreRequest() error = %v", err)
	}
	if err := msg.SetMessageID(5); err != nil {
		t.Fatalf("SetMessageID() error = %v", err)
	}

	if err := service.sendMessage(&sendRequest{message: msg, resultCh: make(chan error, 1)}); err != nil {
		t.Fatalf("sendMessage() error = %v", err)
	}

	wantCommand, wantDataset, err := EncodeDIMSEMessage(msg, transfer.ExplicitVRLittleEndian)
	if err != nil {
		t.Fatalf("EncodeDIMSEMessage() error = %v", err)
	}
	gotCommand, gotDataset := recordedDIMSEData(t, conn)
	if !bytes.Equal(gotCommand, wantCommand) {
		t.Fatalf("command set = %d bytes, want %d identical bytes", len(gotCommand), len(wantCommand))
	}
	if !bytes.Equal(gotDataset, wantDataset) {
		t.Fatalf("data set = %d bytes, want %d identical bytes", len(gotDataset), len(wantDataset))
	}

	var dataPDVs int
	var lastDataPDVs int
	for index, pdv := range readRecordedPDVs(t, conn) {
		if pdv.IsCommand {
			continue
		}
		dataPDVs++
		if pdv.IsLastFragment {
			lastDataPDVs++
		}
		if len(pdv.Data)%2 != 0 {
			t.Fatalf("data PDV %d payload length = %d, want an even length", index, len(pdv.Data))
		}
	}
	if dataPDVs < 20 {
		t.Fatalf("data PDV count = %d, want many fragments", dataPDVs)
	}
	if lastDataPDVs != 1 {
		t.Fatalf("last-fragment data PDV count = %d, want exactly one", lastDataPDVs)
	}

	_, sentDataset, err := DecodeDIMSEMessage(gotCommand, gotDataset, transfer.ExplicitVRLittleEndian)
	if err != nil {
		t.Fatalf("DecodeDIMSEMessage() error = %v", err)
	}
	sentPixelData, ok := sentDataset.Get(tag.PixelData)
	if !ok {
		t.Fatal("decoded data set has no PixelData")
	}
	if !bytes.Equal(sentPixelData.(*element.OtherWord).GetData(), pixelData) {
		t.Fatal("decoded PixelData differs from the source")
	}
}

// BenchmarkSendCStoreStreamed measures a 1 MiB C-STORE data set sent over an
// in-memory connection, including the single copy into PDU fragments.
func BenchmarkSendCStoreStreamed(b *testing.B) {
	assoc := createTestAssociation()
	assoc.MaxPDULength = 16384
	conn := &recordingConn{}
	service := NewService(conn, assoc, WithAssociationRequestor(true))
	if err := service.setState(StateAssociationAccepted); err != nil {
		b.Fatalf("setState() error = %v", err)
	}

	pixelData := make([]byte, 1<<20)
	ds := dataset.NewWithTransferSyntax(transfer.ExplicitVRLittleEndian)
	for _, elem := range []element.Element{
		element.NewString(tag.SOPClassUID, vr.UI, []string{testCTImageStorageUID}),
		element.NewString(tag.SOPInstanceUID, vr.UI, []string{testStudyInstanceUID}),
		element.NewOtherWord(tag.PixelData, pixelData),
	} {
		if err := ds.Add(elem); err != nil {
			b.Fatalf("Dataset.Add(%s) error = %v", elem.Tag(), err)
		}
	}
	msg, err := dimse.NewCStoreRequest(ds)
	if err != nil {
		b.Fatalf("NewCStoreRequest() error = %v", err)
	}
	if err := msg.SetMessageID(1); err != nil {
		b.Fatalf("SetMessageID() error = %v", err)
	}

	b.SetBytes(1 << 20)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		conn.writes = conn.writes[:0]
		if err := service.sendMessage(&sendRequest{message: msg, resultCh: make(chan error, 1)}); err != nil {
			b.Fatalf("sendMessage() error = %v", err)
		}
	}
}
