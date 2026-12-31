// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package service

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/network/dimse"
	"github.com/cocosip/go-dicom/pkg/network/status"
)

func wrongLengthATDataset(value []byte) []byte {
	raw := cfindElementWire(true, tag.FrameIncrementPointer, vr.AT, value)
	return append(raw, cfindElementWire(true, tag.PatientID, vr.LO, []byte(cfindTestPatientID))...)
}

func malformedATCommandBytes() []byte {
	command := cfindElementWire(false, tag.CommandField, vr.US, []byte{0x01, 0x00})
	return append(command, cfindElementWire(false, tag.AttributeIdentifierList, vr.AT, []byte{0x08, 0x00, 0x00})...)
}

func assertConvertedToUnknown(t *testing.T, ds *dataset.Dataset, raw []byte) {
	t.Helper()
	elem, ok := ds.Get(tag.FrameIncrementPointer)
	if !ok {
		t.Fatal("FrameIncrementPointer missing")
	}
	if _, ok := elem.(*element.Unknown); !ok {
		t.Fatalf("FrameIncrementPointer type = %T, want *element.Unknown", elem)
	}
	if got := elem.ValueRepresentation().Code(); got != vr.CodeUN {
		t.Fatalf("FrameIncrementPointer VR = %s, want UN", got)
	}
	if got := elem.Buffer().Data(); !bytes.Equal(got, raw) {
		t.Fatalf("FrameIncrementPointer buffer = % x, want % x", got, raw)
	}
	if got, ok := ds.GetString(tag.PatientID); !ok || got != cfindTestPatientID {
		t.Fatalf("following PatientID = %q, exists=%v, want %q", got, ok, cfindTestPatientID)
	}
}

func TestDecodeDIMSEMessageWrongLengthToUN(t *testing.T) {
	malformedValue := []byte{0x28, 0x00, 0x10}
	malformed := wrongLengthATDataset(malformedValue)

	t.Run("malformed dataset converts to UN by default", func(t *testing.T) {
		_, decoded, err := DecodeDIMSEMessage(nil, malformed, transfer.ExplicitVRLittleEndian)
		if err != nil {
			t.Fatalf("DecodeDIMSEMessage() error = %v", err)
		}
		assertConvertedToUnknown(t, decoded, malformedValue)
	})

	t.Run("malformed dataset opt-out fails", func(t *testing.T) {
		if _, _, err := decodeDIMSEMessage(nil, malformed, transfer.ExplicitVRLittleEndian, false); err == nil ||
			!strings.Contains(err.Error(), "failed to decode data dataset") {
			t.Fatalf("decodeDIMSEMessage(convert=false) error = %v", err)
		}
	})

	valid := wrongLengthATDataset([]byte{0x28, 0x00, 0x10, 0x00})
	t.Run("valid AT stays normal", func(t *testing.T) {
		for _, convert := range []bool{true, false} {
			_, decoded, err := decodeDIMSEMessage(nil, valid, transfer.ExplicitVRLittleEndian, convert)
			if err != nil {
				t.Fatalf("decodeDIMSEMessage(convert=%v) error = %v", convert, err)
			}
			elem, ok := decoded.Get(tag.FrameIncrementPointer)
			if !ok {
				t.Fatal("FrameIncrementPointer missing")
			}
			if _, ok := elem.(*element.Unknown); ok {
				t.Fatalf("valid AT converted to UN with convert=%v", convert)
			}
			if got := elem.ValueRepresentation().Code(); got != vr.CodeAT {
				t.Fatalf("valid AT VR = %s, want AT", got)
			}
		}
		_, decoded, err := DecodeDIMSEMessage(nil, valid, transfer.ExplicitVRLittleEndian)
		if err != nil {
			t.Fatalf("DecodeDIMSEMessage(valid) error = %v", err)
		}
		if got, ok := decoded.GetString(tag.PatientID); !ok || got != cfindTestPatientID {
			t.Fatalf("following PatientID = %q, exists=%v", got, ok)
		}
	})

	command := malformedATCommandBytes()
	t.Run("malformed command fails both settings", func(t *testing.T) {
		for _, convert := range []bool{false, true} {
			_, _, err := decodeDIMSEMessage(command, malformed, transfer.ExplicitVRLittleEndian, convert)
			if err == nil || !strings.Contains(err.Error(), "failed to decode command dataset") {
				t.Fatalf("decodeDIMSEMessage(convert=%v) error = %v, want command decode error", convert, err)
			}
		}
		if _, _, err := DecodeDIMSEMessage(command, malformed, transfer.ExplicitVRLittleEndian); err == nil ||
			!strings.Contains(err.Error(), "failed to decode command dataset") {
			t.Fatalf("DecodeDIMSEMessage(command) error = %v, want command decode error", err)
		}
	})
}

func validCStoreCommand(t *testing.T) []byte {
	t.Helper()
	ds := dataset.New()
	if err := ds.Add(element.NewString(tag.SOPClassUID, vr.UI, []string{testCTImageStorageUID})); err != nil {
		t.Fatalf("add SOPClassUID: %v", err)
	}
	if err := ds.Add(element.NewString(tag.SOPInstanceUID, vr.UI, []string{testSOPInstanceUID})); err != nil {
		t.Fatalf("add SOPInstanceUID: %v", err)
	}
	req, err := dimse.NewCStoreRequest(ds)
	if err != nil {
		t.Fatalf("NewCStoreRequest() error = %v", err)
	}
	if err := req.SetMessageID(1); err != nil {
		t.Fatalf("SetMessageID() error = %v", err)
	}
	command, _, err := EncodeDIMSEMessage(req, transfer.ExplicitVRLittleEndian)
	if err != nil {
		t.Fatalf("EncodeDIMSEMessage() error = %v", err)
	}
	return command
}

func newCStoreReceiveService(t *testing.T, handler func(context.Context, *dimse.CStoreRequest) (*dimse.CStoreResponse, error), opts ...Option) *Service {
	t.Helper()
	opts = append([]Option{WithCStoreHandler(handler)}, opts...)
	svc := NewService(&recordingConn{}, createTestAssociation(), opts...)
	if err := svc.setState(StateAssociationAccepted); err != nil {
		t.Fatalf("setState() error = %v", err)
	}
	go func() {
		for {
			select {
			case req := <-svc.sendQueue:
				req.resultCh <- nil
			case <-svc.closeCh:
				return
			}
		}
	}()
	t.Cleanup(func() { _ = svc.Close() })
	return svc
}

func TestServiceReceiveConvertWrongLengthToUN(t *testing.T) {
	command := validCStoreCommand(t)
	malformedValue := []byte{0x28, 0x00, 0x10}
	malformed := wrongLengthATDataset(malformedValue)

	t.Run("default converts received C-STORE dataset", func(t *testing.T) {
		received := make(chan *dimse.CStoreRequest, 1)
		svc := newCStoreReceiveService(t, func(_ context.Context, req *dimse.CStoreRequest) (*dimse.CStoreResponse, error) {
			received <- req
			return dimse.NewCStoreResponseFromRequest(req, status.Success), nil
		})
		if err := svc.processReceivedMessage(command, malformed, transfer.ExplicitVRLittleEndian, 3); err != nil {
			t.Fatalf("processReceivedMessage() error = %v", err)
		}
		select {
		case req := <-received:
			assertConvertedToUnknown(t, req.DataDataset(), malformedValue)
		case <-time.After(time.Second):
			t.Fatal("C-STORE handler was not called")
		}
	})

	t.Run("opt-out rejects received C-STORE dataset", func(t *testing.T) {
		called := make(chan struct{}, 1)
		svc := newCStoreReceiveService(t, func(_ context.Context, req *dimse.CStoreRequest) (*dimse.CStoreResponse, error) {
			called <- struct{}{}
			return dimse.NewCStoreResponseFromRequest(req, status.Success), nil
		}, WithConvertWrongLengthToUN(false))
		err := svc.processReceivedMessage(command, malformed, transfer.ExplicitVRLittleEndian, 3)
		if err == nil || !strings.Contains(err.Error(), "failed to decode data dataset") {
			t.Fatalf("processReceivedMessage() error = %v, want data decode error", err)
		}
		select {
		case <-called:
			t.Fatal("C-STORE handler was called for malformed data set")
		default:
		}
	})

	t.Run("malformed command rejected with conversion enabled", func(t *testing.T) {
		svc := newCStoreReceiveService(t, func(_ context.Context, req *dimse.CStoreRequest) (*dimse.CStoreResponse, error) {
			return dimse.NewCStoreResponseFromRequest(req, status.Success), nil
		}, WithConvertWrongLengthToUN(true))
		err := svc.processReceivedMessage(malformedATCommandBytes(), malformed, transfer.ExplicitVRLittleEndian, 3)
		if err == nil || !strings.Contains(err.Error(), "failed to decode command dataset") {
			t.Fatalf("processReceivedMessage() error = %v, want command decode error", err)
		}
	})
}
