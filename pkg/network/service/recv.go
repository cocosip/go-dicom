// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package service

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/network/association"
	"github.com/cocosip/go-dicom/pkg/network/dimse"
	"github.com/cocosip/go-dicom/pkg/network/observability"
	"github.com/cocosip/go-dicom/pkg/network/pdu"
	"github.com/cocosip/go-dicom/pkg/network/transport"
)

// recvLoop runs the receive goroutine that processes incoming PDUs after association establishment.
//
// Design Note:
// This implementation uses a two-phase approach (different from fo-dicom):
//
//	Phase 1: Association negotiation (before recvLoop starts)
//	  - Client: Connect() → SendAssociationRequest → ReceiveAssociationResponse
//	  - Server: ReceiveAssociationRequest → SendAssociationAccept/Reject
//	Phase 2: Data transfer (recvLoop running)
//	  - P-DATA-TF: DIMSE message exchange
//	  - A-RELEASE-RQ/RP: Association release
//	  - A-ABORT: Abnormal termination
//
// PDU handling in recvLoop:
//   - P-DATA-TF (0x04): Parse PDVs, reassemble and decode DIMSE messages ✓
//   - A-RELEASE-RQ (0x05): Handle release request, send response ✓
//   - A-RELEASE-RP (0x06): Handle release response, close connection ✓
//   - A-ABORT (0x07): Handle abort notification ✓
//   - A-ASSOCIATE-RQ/AC/RJ (0x01/0x02/0x03): Protocol error (already handled in Phase 1)
//   - Unknown PDU: Send A-ABORT with UnrecognizedPDU reason
//
// The loop continues until:
// - The context is cancelled
// - The closeCh channel is closed
// - An error occurs (including receiving A-ABORT or A-RELEASE-RP)
func (s *Service) recvLoop(ctx context.Context) error {
	// Message reassembly state, kept across PDUs for this association.
	reassembly := newDIMSEReassembly()
	// payloadBuffer is the PDU payload buffer handed to the next read. The
	// receive loop is the only reader, and the decoded DIMSE message copies its
	// element values out of the payload, so the buffer is dead once the PDU has
	// been handled. See retainPDUPayloadBuffer for the size bound.
	var payloadBuffer []byte

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()

		case <-s.closeCh:
			return nil

		default:
			// Read PDU from connection
			rawPDU, err := transport.ReadPDUMaxLengthInto(s.conn, readTimeoutFromContext(ctx, s.config.readTimeout), s.config.maxPDULength, payloadBuffer)
			if err != nil {
				switch {
				case errors.Is(err, transport.ErrUnrecognizedPDUType):
					// PS3.8 9.3.8: unrecognized PDU -> A-ABORT(unrecognized-PDU).
					_ = s.Abort(ctx, pdu.AbortSourceServiceProvider, pdu.AbortReasonServiceProviderUnrecognizedPDU)
				case errors.Is(err, transport.ErrPDULengthExceeded):
					// PS3.8 Table 9-26: a PDU length outside the negotiated
					// maximum is an invalid PDU parameter value.
					_ = s.Abort(ctx, pdu.AbortSourceServiceProvider, pdu.AbortReasonServiceProviderInvalidPDUParam)
				}
				return fmt.Errorf("failed to read PDU: %w", err)
			}
			s.emitPDUBytes(ctx, observability.DirectionInbound, rawPDU)

			// Handle different PDU types
			switch rawPDU.Type {
			case pdu.TypePDataTF:
				// Handle P-DATA-TF: Parse PDVs and process DIMSE messages
				if err := s.handlePDataTF(rawPDU, reassembly); err != nil {
					if !s.GetState().IsTerminal() {
						_ = s.Abort(ctx, pdu.AbortSourceServiceProvider, pdu.AbortReasonServiceProviderInvalidPDUParam)
					}
					return fmt.Errorf("failed to handle P-DATA-TF: %w", err)
				}

			case pdu.TypeAReleaseRQ:
				// Handle A-RELEASE-RQ
				if err := s.handleReleaseRequest(ctx); err != nil {
					return fmt.Errorf("failed to handle A-RELEASE-RQ: %w", err)
				}

			case pdu.TypeAReleaseRP:
				// Handle A-RELEASE-RP: only valid as the peer's confirmation
				// after a locally requested release (PS3.8 Sta7).
				if err := s.handleReleaseResponse(ctx); err != nil {
					return fmt.Errorf("failed to handle A-RELEASE-RP: %w", err)
				}
				return nil

			case pdu.TypeAAbort:
				// Handle A-ABORT
				abort := &pdu.AAbort{}
				if err := abort.Decode(rawPDU); err != nil {
					return fmt.Errorf("failed to decode A-ABORT: %w", err)
				}
				s.handleAbort(ctx, abort)
				return fmt.Errorf("received A-ABORT: source=%d, reason=%d", abort.Source, abort.Reason)

			case pdu.TypeAAssociateRQ:
				// Handle A-ASSOCIATE-RQ (typically for server side)
				// This can happen in recvLoop if server is listening
				// The current implementation uses ReceiveAssociationRequest() before starting recvLoop,
				// so receiving it here might indicate a protocol error or re-negotiation attempt.
				// For now, treat as unexpected (following current architecture)
				_ = s.Abort(ctx, pdu.AbortSourceServiceProvider, pdu.AbortReasonServiceProviderUnexpectedPDU)
				return fmt.Errorf("unexpected A-ASSOCIATE-RQ in recvLoop (association already established)")

			case pdu.TypeAAssociateAC, pdu.TypeAAssociateRJ:
				// Handle A-ASSOCIATE-AC/RJ (typically for client side)
				// The current implementation uses ReceiveAssociationResponse() before starting recvLoop,
				// so receiving it here might indicate a protocol error.
				// For now, treat as unexpected (following current architecture)
				_ = s.Abort(ctx, pdu.AbortSourceServiceProvider, pdu.AbortReasonServiceProviderUnexpectedPDU)
				return fmt.Errorf("unexpected A-ASSOCIATE-AC/RJ in recvLoop (association already established)")

			default:
				// Unknown PDU type - send A-ABORT
				_ = s.Abort(ctx, pdu.AbortSourceServiceProvider, pdu.AbortReasonServiceProviderUnrecognizedPDU)
				return fmt.Errorf("unexpected PDU type in recvLoop: 0x%02X", rawPDU.Type)
			}

			// Every handler above has finished with the payload by now, so its
			// buffer can be reused for the next PDU.
			payloadBuffer = retainPDUPayloadBuffer(rawPDU.Data, payloadBuffer)
		}
	}
}

// maxRetainedBufferBytes bounds the buffers kept between PDUs/messages so a
// single very large instance cannot pin its full size for the association
// lifetime. Larger buffers are dropped and reallocated on demand.
//
// ponytail: the bound is per buffer, so an association that negotiated many
// presentation contexts can pin up to twice this per context. Add a global
// per-association budget if a peer can negotiate many contexts and is untrusted.
const maxRetainedBufferBytes = 1 << 20 // 1 MiB

// retainPDUPayloadBuffer returns the buffer to use for the next PDU payload.
// The read payload is retained when it stays within the bound; otherwise the
// previous (smaller) buffer is kept, because a payload larger than the bound was
// freshly allocated and must not be pinned.
func retainPDUPayloadBuffer(read, previous []byte) []byte {
	if cap(read) > 0 && cap(read) <= maxRetainedBufferBytes {
		return read[:0]
	}
	return previous
}

type dimseMessageFragments struct {
	command         []byte
	dataset         []byte
	commandComplete bool
	expectsDataset  bool

	// association is the association transferSyntax was resolved from, and
	// transferSyntax the accepted syntax of this presentation context. The
	// mapping is fixed for the association lifetime, so it is resolved once per
	// context instead of once per PDV (each lookup takes two RLocks and scans
	// every presented context).
	association    *association.Association
	transferSyntax *transfer.Syntax
}

// dimseReassembly is the per-association reassembly state for inbound
// P-DATA-TF fragments. bufferBytes is the number of bytes buffered across every
// presentation context, so a peer cannot keep one incomplete message per
// context and grow memory by limit x contexts (up to 128 contexts).
type dimseReassembly struct {
	fragments   map[byte]*dimseMessageFragments
	bufferBytes uint64
}

func newDIMSEReassembly() *dimseReassembly {
	return &dimseReassembly{fragments: make(map[byte]*dimseMessageFragments)}
}

// reset clears the reassembled message while keeping the backing buffers, so a
// long-lived association does not allocate and grow them again per message. The
// caller must not use the buffers after reset: the parser copies every element
// value out of them, which is what makes the reuse safe. The buffered-byte
// total is decremented by whatever the two buffers held.
func (f *dimseMessageFragments) reset(buffered *uint64) {
	*buffered -= uint64(len(f.command) + len(f.dataset))
	f.command = retainReassemblyBuffer(f.command)
	f.dataset = retainReassemblyBuffer(f.dataset)
	f.commandComplete = false
	f.expectsDataset = false
}

func retainReassemblyBuffer(buffer []byte) []byte {
	if cap(buffer) == 0 || cap(buffer) > maxRetainedBufferBytes {
		return nil
	}
	return buffer[:0]
}

// transferSyntaxForContext returns the accepted transfer syntax for the context,
// resolving it at most once per association.
func (f *dimseMessageFragments) transferSyntaxForContext(assoc *association.Association, contextID byte) (*transfer.Syntax, error) {
	if f.transferSyntax != nil {
		return f.transferSyntax, nil
	}
	syntax, err := acceptedTransferSyntaxForContext(assoc, contextID)
	if err != nil {
		return nil, err
	}
	f.transferSyntax = syntax
	return syntax, nil
}

// validateCommandDataset enforces the PS3.7 rule that the command set only
// contains group 0000 elements and that the mandatory Command Field is present.
func validateCommandDataset(ds *dataset.Dataset) error {
	if ds == nil {
		return fmt.Errorf("command dataset is nil")
	}
	if _, ok := ds.GetString(tag.CommandField); !ok {
		return fmt.Errorf("missing Command Field (0000,0001)")
	}
	for _, elem := range ds.Elements() {
		if elem.Tag().Group() != 0x0000 {
			return fmt.Errorf("element %s is not a command element (group 0000)", elem.Tag())
		}
	}
	return nil
}

// messageSizeLimit returns the maximum reassembled DIMSE message size.
// Zero means unlimited.
func (s *Service) messageSizeLimit() uint32 {
	return s.config.maxMessageSize
}

// getTransferSyntaxForContext gets the transfer syntax for a presentation context ID.
func (s *Service) getTransferSyntaxForContext(contextID byte) *transfer.Syntax {
	assoc := s.GetAssociation()
	if assoc == nil {
		return nil
	}

	pc := assoc.FindPresentationContextByID(contextID)
	if pc == nil || !pc.IsAccepted() {
		return nil
	}

	return pc.AcceptedTransferSyntax
}

// acceptedTransferSyntaxForContext returns the accepted transfer syntax for a
// presentation context of the given association.
func acceptedTransferSyntaxForContext(assoc *association.Association, contextID byte) (*transfer.Syntax, error) {
	if assoc == nil {
		return nil, fmt.Errorf("presentation context ID %d is not negotiated", contextID)
	}
	pc := assoc.FindPresentationContextByID(contextID)
	if pc == nil || !pc.IsAccepted() {
		return nil, fmt.Errorf("presentation context ID %d is not accepted", contextID)
	}
	return pc.AcceptedTransferSyntax, nil
}

// processReceivedMessage decodes and dispatches a received DIMSE message.
func (s *Service) processReceivedMessage(commandData, datasetData []byte, transferSyntax *transfer.Syntax, contextID byte) error {
	// Decode command and data datasets
	commandDS, dataDS, err := decodeDIMSEMessage(commandData, datasetData, transferSyntax, s.config.convertWrongLengthToUN)
	if err != nil {
		return fmt.Errorf("failed to decode DIMSE message: %w", err)
	}
	if err := validateCommandDataset(commandDS); err != nil {
		return fmt.Errorf("invalid command dataset: %w", err)
	}

	// Create DIMSE message object from datasets
	msg, err := createMessageFromDatasets(commandDS, dataDS)
	if err != nil {
		return fmt.Errorf("failed to create message from datasets: %w", err)
	}
	// Preserve optional diagnostic command elements (Error Comment/ID,
	// Offending Element) that the rebuilt response command set would drop.
	if resp, ok := msg.(dimse.Response); ok {
		copyOptionalCommandElements(commandDS, resp.CommandDataset())
	}

	// Store the presentation context ID so responses can be sent on the same context.
	// This is required by the DICOM standard: a response must use the same
	// presentation context ID as the corresponding request.
	msg.SetPresentationContextID(contextID)

	// Dispatch to handler
	if err := s.handleReceivedMessage(s.ctx, msg); err != nil {
		// If handling failed (e.g., couldn't send response due to missing presentation context),
		// send A-ABORT to notify the peer instead of silently failing. Do not
		// send a second abort when the handler already terminated the association.
		// The handling error is recorded as the close error so pending callers
		// and CloseError report the actual protocol violation instead of a
		// generic "service closed".
		if !s.GetState().IsTerminal() {
			_ = s.abort(s.ctx, pdu.AbortSourceServiceProvider, pdu.AbortReasonServiceProviderNotSpecified, err, true)
		}
		return fmt.Errorf("failed to handle received message: %w", err)
	}

	return nil
}

// handlePDataTF processes a P-DATA-TF PDU.
// It parses PDVs, accumulates fragments, and decodes complete DIMSE messages.
func (s *Service) handlePDataTF(rawPDU *pdu.RawPDU, reassembly *dimseReassembly) error {
	fragments := reassembly.fragments
	// Parse PDVs from P-DATA-TF PDU
	pdvs, err := pdu.ParsePDataTFPDU(rawPDU)
	if err != nil {
		return fmt.Errorf("failed to parse P-DATA-TF PDU: %w", err)
	}

	// Read the association once per PDU: the presentation-context lookup below is
	// then served from the per-context cache instead of per PDV.
	assoc := s.GetAssociation()

	// Process each PDV
	for _, pdv := range pdvs {
		if pdv.PresentationContextID == 0 || pdv.PresentationContextID%2 == 0 {
			return fmt.Errorf("invalid presentation context ID %d", pdv.PresentationContextID)
		}
		state := fragments[pdv.PresentationContextID]
		if state == nil || state.association != assoc {
			if state != nil {
				// Discarding a partial message on a stale association must not
				// leave its bytes counted against the association budget.
				reassembly.bufferBytes -= uint64(len(state.command) + len(state.dataset))
			}
			state = &dimseMessageFragments{association: assoc}
			fragments[pdv.PresentationContextID] = state
		}
		transferSyntax, err := state.transferSyntaxForContext(assoc, pdv.PresentationContextID)
		if err != nil {
			return err
		}
		// Bound the total bytes buffered for incomplete messages when configured,
		// so a peer cannot exhaust memory by streaming unlimited fragments, and
		// cannot multiply the limit by leaving a partial message on each of the
		// (up to 128) presentation contexts. Unlimited by default: a single
		// instance may legitimately be very large.
		if limit := s.messageSizeLimit(); limit > 0 &&
			reassembly.bufferBytes+uint64(len(pdv.Data)) > uint64(limit) {
			return fmt.Errorf("reassembled DIMSE messages exceed maximum size %d bytes on presentation context %d", limit, pdv.PresentationContextID)
		}
		if pdv.IsCommand {
			if state.commandComplete {
				return fmt.Errorf("received a new command before dataset completed on presentation context %d", pdv.PresentationContextID)
			}
			state.command = append(state.command, pdv.Data...)
		} else {
			if !state.commandComplete || !state.expectsDataset {
				return fmt.Errorf("received dataset before command completed on presentation context %d", pdv.PresentationContextID)
			}
			state.dataset = append(state.dataset, pdv.Data...)
		}
		reassembly.bufferBytes += uint64(len(pdv.Data))
		if pdv.IsLastFragment {
			if pdv.IsCommand {
				hasData, err := s.inspectCommandHasDataset(state.command)
				if err != nil {
					return fmt.Errorf("failed to inspect CommandDataSetType: %w", err)
				}
				if !hasData {
					if err := s.processReceivedMessage(state.command, state.dataset, transferSyntax, pdv.PresentationContextID); err != nil {
						return fmt.Errorf("failed to process received message: %w", err)
					}
					state.reset(&reassembly.bufferBytes)
				} else {
					state.commandComplete = true
					state.expectsDataset = true
				}
			} else {
				if err := s.processReceivedMessage(state.command, state.dataset, transferSyntax, pdv.PresentationContextID); err != nil {
					return fmt.Errorf("failed to process received message: %w", err)
				}
				state.reset(&reassembly.bufferBytes)
			}
		}
	}

	return nil
}

func (s *Service) inspectCommandHasDataset(commandData []byte) (bool, error) {
	// Quick check: decode just enough to read CommandDataSetType (0000,0800)
	// This is a simplified check using Implicit VR Little Endian (command dataset encoding)
	r := bytes.NewReader(commandData)
	byteOrder := binary.LittleEndian

	for r.Len() > 0 {
		if r.Len() < 8 {
			return false, fmt.Errorf("CommandDataSetType not readable: truncated command header")
		}

		var group, elem uint16
		if err := binary.Read(r, byteOrder, &group); err != nil {
			return false, fmt.Errorf("CommandDataSetType not readable: %w", err)
		}
		if err := binary.Read(r, byteOrder, &elem); err != nil {
			return false, fmt.Errorf("CommandDataSetType not readable: %w", err)
		}

		var valueLength uint32
		if err := binary.Read(r, byteOrder, &valueLength); err != nil {
			return false, fmt.Errorf("CommandDataSetType not readable: %w", err)
		}

		if group == 0x0000 && elem == 0x0800 {
			// Found CommandDataSetType
			if valueLength < 2 || r.Len() < 2 {
				return false, fmt.Errorf("CommandDataSetType not readable: truncated value")
			}
			var dataSetType uint16
			if err := binary.Read(r, byteOrder, &dataSetType); err != nil {
				return false, fmt.Errorf("CommandDataSetType not readable: %w", err)
			}
			// PS3.7 Table E.1-1: 0x0101 means no Data Set; any other value
			// indicates a Data Set is present.
			return dataSetType != 0x0101, nil
		}

		// Skip value
		if valueLength > 0 && valueLength != 0xFFFFFFFF {
			if int64(valueLength) > int64(r.Len()) {
				return false, fmt.Errorf("CommandDataSetType not readable: truncated element value")
			}
			if _, err := r.Seek(int64(valueLength), 1); err != nil {
				return false, fmt.Errorf("CommandDataSetType not readable: %w", err)
			}
		} else if valueLength == 0xFFFFFFFF {
			return false, fmt.Errorf("CommandDataSetType not readable: undefined length in command set")
		}
	}

	return false, fmt.Errorf("CommandDataSetType not found")
}

// handleReleaseRequest processes an A-RELEASE-RQ PDU.
// It calls the OnAssociationRelease callback (if set) and answers the peer's
// release request. After sending A-RELEASE-RP no further P-DATA may be sent
// (PS3.8 7.2.2), so the association is always closed.
func (s *Service) handleReleaseRequest(ctx context.Context) error {
	// Get release handler
	s.callbacksMu.RLock()
	releaseHandler := s.associationReleaseHandler
	s.callbacksMu.RUnlock()

	// Call OnAssociationRelease callback if set
	if releaseHandler != nil {
		if err := releaseHandler.OnAssociationRelease(ctx); err != nil {
			// Handler rejected the release, send abort instead
			return s.Abort(ctx, pdu.AbortSourceServiceUser, pdu.AbortReasonServiceUserNotSpecified)
		}
	}

	// A simultaneous release request is a release collision (PS3.8 7.2.2).
	if s.GetState() == StateReleaseRequested {
		return s.handleReleaseCollision(ctx)
	}

	// Give in-flight request handlers the chance to write their final responses
	// before the A-RELEASE-RP closes the association (PS3.8 7.2.2 puts the "no
	// outstanding operations" duty on the requestor, but a non-conformant peer
	// can release early). The RP must be the last PDU on the wire (PS3.8 9.3.5),
	// so waiting here keeps a response from being dropped.
	//
	// Operations are cancelled first: an inbound C-GET handler blocks in its
	// C-STORE sub-operation until the peer answers, and those answers reach it
	// only through this receive loop. Waiting without cancelling makes the drain
	// and the handler wait for each other until handlerShutdownTimeout expires.
	// Cancelling lets the handler emit its final response now, which is the
	// correct outcome once the peer has decided to release.
	s.cancelActiveOperations()
	s.waitForInboundRequestHandlers(ctx)

	if err := s.SendReleaseResponse(ctx); err != nil {
		return fmt.Errorf("failed to send A-RELEASE-RP: %w", err)
	}

	return s.initiateClose(StateClosed, nil)
}

// waitForInboundRequestHandlers waits until no inbound request handler is
// running, bounded by the configured handler shutdown timeout so one stuck
// handler cannot block the release forever. It is only called from the receive
// loop, which is also the only source of new handlers, so no handler can start
// while the wait is in progress. requestWg.Wait also runs in the shutdown
// finalizer; concurrent Wait calls are safe, and a handler that calls Close
// still finishes because the finalizer bounds its own wait too.
func (s *Service) waitForInboundRequestHandlers(ctx context.Context) {
	done := make(chan struct{})
	go func() {
		s.requestWg.Wait()
		close(done)
	}()

	timeout := s.config.handlerShutdownTimeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case <-done:
	case <-timer.C:
	case <-ctx.Done():
	}
}

// handleReleaseCollision handles an A-RELEASE-RQ received while the local AE is
// waiting for its own A-RELEASE-RP (PS3.8 7.2.2, Table 9-8 AR-8).
//
// The association-requestor answers the peer's request immediately and keeps
// reading until its own confirmation arrives. The association-acceptor defers
// its response until the peer's A-RELEASE-RP confirms its own request (AR-10).
func (s *Service) handleReleaseCollision(ctx context.Context) error {
	if s.config.associationRequestor {
		return s.sendCollisionReleaseResponse(ctx)
	}
	s.releaseReplyPending.Store(true)
	return nil
}

// sendCollisionReleaseResponse writes an A-RELEASE-RP during a release
// collision without closing the association yet, so the peer's confirmation of
// the local A-RELEASE-RQ can still be read.
func (s *Service) sendCollisionReleaseResponse(ctx context.Context) error {
	if err := s.acquireSendPause(ctx); err != nil {
		return fmt.Errorf("failed to wait for in-flight send: %w", err)
	}
	defer s.sendPause.Unlock()

	if err := s.writeReleaseResponse(ctx); err != nil {
		return fmt.Errorf("failed to send A-RELEASE-RP: %w", err)
	}
	s.emitAssociationObservation(ctx, observability.EventAssociationReleased, observability.DirectionOutbound, observability.OutcomeSuccess, nil)
	return nil
}

// handleReleaseResponse processes an A-RELEASE-RP PDU.
//
// In Sta7 (StateReleaseRequested) it is the peer's confirmation of the local
// A-RELEASE-RQ and the association is closed (AR-3). Any other state means the
// peer sent a release response that was never requested, which is a protocol
// error: PS3.8 Table 9-10 routes it to AA-8 (A-ABORT service-provider source).
func (s *Service) handleReleaseResponse(ctx context.Context) error {
	if state := s.GetState(); state != StateReleaseRequested {
		_ = s.Abort(ctx, pdu.AbortSourceServiceProvider, pdu.AbortReasonServiceProviderUnexpectedPDU)
		return fmt.Errorf("unexpected A-RELEASE-RP in state %s", state)
	}

	// Release collision as association-acceptor: the peer's confirmation of the
	// local request has arrived, so answer the peer's request now (AR-10).
	if s.releaseReplyPending.CompareAndSwap(true, false) {
		if err := s.sendCollisionReleaseResponse(ctx); err != nil {
			return err
		}
	}

	s.emitAssociationObservation(ctx, observability.EventAssociationReleased, observability.DirectionInbound, observability.OutcomeSuccess, nil)

	select {
	case s.releaseCh <- struct{}{}:
	default:
	}

	_ = s.initiateClose(StateClosed, nil)
	return nil
}

// handleAbort processes an A-ABORT PDU.
// It calls the OnAbort callback (if set) for notification.
func (s *Service) handleAbort(ctx context.Context, abort *pdu.AAbort) {
	s.emitAssociationObservation(ctx, observability.EventAssociationAborted, observability.DirectionInbound, observability.OutcomeAborted, nil)
	// PS3.8: receiving A-ABORT moves the association into the Aborted terminal
	// state (not Closed).
	_ = s.setState(StateAborted)
	// Get lifecycle handler
	s.callbacksMu.RLock()
	lifecycleHandler := s.connectionLifecycleHandler
	s.callbacksMu.RUnlock()

	// Call OnAbort callback if set
	if lifecycleHandler != nil {
		lifecycleHandler.OnAbort(ctx, abort.Source, abort.Reason)
	}
}
