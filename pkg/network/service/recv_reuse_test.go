// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package service

import (
	"bytes"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/dicom/writer"
	"github.com/cocosip/go-dicom/pkg/network/dimse"
	"github.com/cocosip/go-dicom/pkg/network/pdu"
)

// TestDecodeDIMSEMessageCopiesElementValues pins the invariant that lets the
// receive loop reuse its PDU payload buffer and its reassembly buffers: the
// decoded dataset must own its bytes instead of aliasing the input. If this ever
// regresses, a reused buffer would silently corrupt the previous message.
func TestDecodeDIMSEMessageCopiesElementValues(t *testing.T) {
	item := dataset.New()
	if err := item.Add(element.NewString(tag.PatientID, vr.LO, []string{"12345"})); err != nil {
		t.Fatalf("Add(PatientID) error = %v", err)
	}
	pixelData := make([]byte, 4096)
	for i := range pixelData {
		pixelData[i] = byte(i)
	}
	ds := dataset.NewWithTransferSyntax(transfer.ExplicitVRLittleEndian)
	for _, elem := range []element.Element{
		element.NewString(tag.SOPClassUID, vr.UI, []string{testCTImageStorageUID}),
		dataset.NewSequenceWithItems(tag.ReferencedStudySequence, []*dataset.Dataset{item}),
		element.NewOtherWord(tag.PixelData, pixelData),
	} {
		if err := ds.Add(elem); err != nil {
			t.Fatalf("Dataset.Add(%s) error = %v", elem.Tag(), err)
		}
	}

	var encoded bytes.Buffer
	if err := writer.Write(&encoded, ds,
		writer.WithoutPreamble(),
		writer.WithTransferSyntax(transfer.ExplicitVRLittleEndian)); err != nil {
		t.Fatalf("writer.Write() error = %v", err)
	}

	payload := encoded.Bytes()
	_, decoded, err := DecodeDIMSEMessage(nil, payload, transfer.ExplicitVRLittleEndian)
	if err != nil {
		t.Fatalf("DecodeDIMSEMessage() error = %v", err)
	}

	// Reuse the input the way the receive loop does for the next PDU.
	for i := range payload {
		payload[i] = 0xFF
	}

	if got, ok := decoded.GetString(tag.SOPClassUID); !ok || got != testCTImageStorageUID {
		t.Fatalf("SOP Class UID = %q, exists = %v", got, ok)
	}
	sequenceElement, ok := decoded.Get(tag.ReferencedStudySequence)
	if !ok {
		t.Fatal("decoded dataset lost its sequence")
	}
	sequence, ok := sequenceElement.(*dataset.Sequence)
	if !ok || sequence.Count() != 1 {
		t.Fatalf("decoded sequence = %T with %#v", sequenceElement, sequenceElement)
	}
	if got, ok := sequence.GetItem(0).GetString(tag.PatientID); !ok || got != "12345" {
		t.Fatalf("Patient ID = %q, exists = %v", got, ok)
	}
	pixelElement, ok := decoded.Get(tag.PixelData)
	if !ok {
		t.Fatal("decoded dataset lost its pixel data")
	}
	if got := pixelElement.Buffer().Data(); !bytes.Equal(got, pixelData) {
		t.Fatalf("pixel data aliases the reused input: got %d bytes, want %d", len(got), len(pixelData))
	}
}

// TestHandlePDataTFReusesReassemblyStatePerContext verifies that the per-context
// reassembly state survives a completed message (buffers kept, flags cleared),
// that the accepted transfer syntax is resolved once, and that the next message
// on the same context reuses the kept buffer instead of allocating.
func TestHandlePDataTFReusesReassemblyStatePerContext(t *testing.T) {
	assoc := createTestAssociation()
	svc := NewService(&recordingConn{}, assoc)
	t.Cleanup(func() { _ = svc.Close() })
	if err := svc.setState(StateAssociationAccepted); err != nil {
		t.Fatalf("setState() error = %v", err)
	}
	// A send loop keeps the default C-ECHO handler from blocking in Send.
	go func() { _ = svc.sendLoop(svc.ctx) }()

	reassembly := newDIMSEReassembly()
	first := echoRequestPDU(t, 1)
	if err := svc.handlePDataTF(first, reassembly); err != nil {
		t.Fatalf("first handlePDataTF() error = %v", err)
	}

	state := reassembly.fragments[1]
	if state == nil {
		t.Fatal("reassembly state was dropped after the message completed")
	}
	if state.association != assoc {
		t.Fatal("reassembly state did not record its association")
	}
	if state.transferSyntax != transfer.ExplicitVRLittleEndian {
		t.Fatalf("cached transfer syntax = %v, want ExplicitVRLittleEndian", state.transferSyntax)
	}
	if len(state.command) != 0 || len(state.dataset) != 0 || state.commandComplete || state.expectsDataset {
		t.Fatalf("reassembly state was not reset: %#v", state)
	}
	firstCommand := state.command
	if cap(firstCommand) == 0 {
		t.Fatal("command buffer was dropped instead of retained")
	}

	if err := svc.handlePDataTF(echoRequestPDU(t, 3), reassembly); err != nil {
		t.Fatalf("second handlePDataTF() error = %v", err)
	}
	// Comparing element 0 of two len-0 slices with spare capacity proves the
	// buffer was not reallocated.
	if &state.command[:1][0] != &firstCommand[:1][0] {
		t.Fatal("command buffer was reallocated instead of reused")
	}
}

// TestObservationAssociationSnapshotIsCachedAndInvalidated verifies that the
// per-PDU metric path reuses one association snapshot and that association and
// identity changes drop it.
func TestObservationAssociationSnapshotIsCachedAndInvalidated(t *testing.T) {
	svc := NewService(&recordingConn{}, nil)
	t.Cleanup(func() { _ = svc.Close() })

	svc.observationAssociation()
	cached := svc.assocSnapshot.Load()
	if cached == nil {
		t.Fatal("association snapshot was not cached")
	}
	svc.observationAssociation()
	if svc.assocSnapshot.Load() != cached {
		t.Fatal("association snapshot was rebuilt for a second emission")
	}

	assoc := createTestAssociation()
	svc.SetAssociation(assoc)
	if svc.assocSnapshot.Load() != nil {
		t.Fatal("SetAssociation() did not invalidate the association snapshot")
	}
	updated := svc.observationAssociation()
	if updated.CallingAE != assoc.CallingAE || updated.CalledAE != assoc.CalledAE ||
		updated.PresentationContextCount != uint16(len(assoc.PresentationContexts)) ||
		len(updated.PresentationContexts) != len(assoc.PresentationContexts) {
		t.Fatalf("association snapshot after SetAssociation() = %#v", updated)
	}

	svc.ensureAssociationIdentity("NEW-CALLING", "NEW-CALLED")
	if svc.assocSnapshot.Load() != nil {
		t.Fatal("ensureAssociationIdentity() did not invalidate the association snapshot")
	}
	if got := svc.observationAssociation().CallingAE; got != "NEW-CALLING" {
		t.Fatalf("Calling AE = %q, want NEW-CALLING", got)
	}
}

// echoRequestPDU builds a P-DATA-TF PDU carrying a C-ECHO-RQ on presentation
// context 1.
func echoRequestPDU(t *testing.T, messageID uint16) *pdu.RawPDU {
	t.Helper()
	req := dimse.NewCEchoRequest()
	if err := req.SetMessageID(messageID); err != nil {
		t.Fatalf("SetMessageID() error = %v", err)
	}
	commandData, datasetData, err := EncodeDIMSEMessage(req, transfer.ExplicitVRLittleEndian)
	if err != nil {
		t.Fatalf("EncodeDIMSEMessage() error = %v", err)
	}
	pdvs := pdu.FragmentData(commandData, 1, true, 16384)
	if len(datasetData) > 0 {
		pdvs = append(pdvs, pdu.FragmentData(datasetData, 1, false, 16384)...)
	}
	raw, err := pdu.CreatePDataTFPDU(pdvs)
	if err != nil {
		t.Fatalf("pdu.CreatePDataTFPDU() error = %v", err)
	}
	return raw
}
