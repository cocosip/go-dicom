// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

// Package service provides DICOM Service Class User (SCU) and Service Class Provider (SCP) implementations.
package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/cocosip/go-dicom/pkg/network/dimse"
	"github.com/cocosip/go-dicom/pkg/network/observability"
)

// Send sends a DIMSE message synchronously and waits for completion.
// Returns an error if the message fails to send or if the service is closed.
//
// This is a blocking call that will wait until:
// - The message is successfully sent
// - An error occurs
// - The context is cancelled
// - The service is closed
//
// Example:
//
//	req := dimse.NewCEchoRequest()
//	req.SetMessageID(1)
//	err := service.Send(ctx, req)
//	if err != nil {
//	    log.Fatalf("Failed to send C-ECHO: %v", err)
//	}
func (s *Service) Send(ctx context.Context, msg dimse.Message) error {
	if msg == nil {
		return fmt.Errorf("cannot send a nil DIMSE message")
	}
	// Check if service is running
	if s.IsClosed() {
		return ErrServiceClosed
	}

	// Check state allows sending
	if !s.GetState().CanSendDIMSE() {
		return fmt.Errorf("cannot send DIMSE message in state %s", s.GetState())
	}

	// Requests must carry a Message ID (PS3.7 9.3.1). Assign one when the caller
	// did not; C-CANCEL uses MessageIDBeingRespondedTo instead.
	if request, ok := msg.(dimse.Request); ok {
		if _, isCancel := request.(*dimse.CCancelRequest); !isCancel {
			if _, err := s.messageIDGenerator.AssignMessageID(request); err != nil {
				return fmt.Errorf("failed to assign Message ID: %w", err)
			}
		}
	}

	// Create result channel
	resultCh := make(chan error, 1)

	// Create send request
	req := &sendRequest{
		message:   msg,
		resultCh:  resultCh,
		ctx:       ctx,
		lifecycle: s.lifecycleForSend(msg),
	}
	if req.lifecycle != nil {
		req.lifecycle.setParentOperationID(operationIDFromContext(ctx))
	}

	// Send to queue
	select {
	case s.sendQueue <- req:
		// Successfully queued
	case <-ctx.Done():
		return ctx.Err()
	case <-s.closeCh:
		return s.CloseError()
	}

	// Wait for result
	select {
	case err := <-resultCh:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-s.closeCh:
		return s.CloseError()
	}
}

// SendWithTimeout sends a DIMSE message with a timeout.
// This is a convenience wrapper around Send() that creates a context with timeout.
//
// Example:
//
//	req := dimse.NewCEchoRequest()
//	req.SetMessageID(1)
//	err := service.SendWithTimeout(req, 30*time.Second)
func (s *Service) SendWithTimeout(msg dimse.Message, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return s.Send(ctx, msg)
}

// SendCCancel sends a C-CANCEL-RQ for a pending C-FIND, C-MOVE, or C-GET request.
// C-CANCEL has no response; callers must pass the presentation context ID used
// by the original request because the cancel command has no SOP Class UID.
func (s *Service) SendCCancel(ctx context.Context, messageIDBeingRespondedTo uint16, presentationContextID byte) error {
	assoc := s.GetAssociation()
	if assoc == nil {
		return fmt.Errorf("no association available")
	}
	if presentationContextID == 0 {
		return fmt.Errorf("presentation context ID is required for C-CANCEL")
	}
	if messageIDBeingRespondedTo == 0 {
		return fmt.Errorf("C-CANCEL requires a non-zero MessageIDBeingRespondedTo")
	}
	req := dimse.NewCCancelRequest(messageIDBeingRespondedTo)
	req.SetPresentationContextID(presentationContextID)
	return s.Send(ctx, req)
}

// SendCEcho sends a C-ECHO request and returns the response.
// C-ECHO is used to verify connectivity to a DICOM node.
//
// The request's MessageID will be automatically assigned if not already set.
//
// Example:
//
//	req := dimse.NewCEchoRequest()
//	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
//	defer cancel()
//	resp, err := service.SendCEcho(ctx, req)
//	if err != nil {
//	    log.Fatalf("C-ECHO failed: %v", err)
//	}
//	if resp.IsSuccess() {
//	    log.Println("C-ECHO successful")
//	}
func (s *Service) SendCEcho(ctx context.Context, req *dimse.CEchoRequest) (*dimse.CEchoResponse, error) {
	return sendSimpleRequest[*dimse.CEchoRequest, *dimse.CEchoResponse](ctx, s, req)
}

// SendCStore sends a C-STORE request to store a DICOM dataset.
//
// The request's MessageID will be automatically assigned if not already set.
//
// Example:
//
//	req, err := dimse.NewCStoreRequest(dicomDataset)
//	if err != nil {
//	    log.Fatalf("Failed to create C-STORE request: %v", err)
//	}
//	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
//	defer cancel()
//	resp, err := service.SendCStore(ctx, req)
//	if err != nil {
//	    log.Fatalf("C-STORE failed: %v", err)
//	}
//	if resp.IsSuccess() {
//	    log.Println("C-STORE successful")
//	}
func (s *Service) SendCStore(ctx context.Context, req *dimse.CStoreRequest) (*dimse.CStoreResponse, error) {
	return sendSimpleRequest[*dimse.CStoreRequest, *dimse.CStoreResponse](ctx, s, req)
}

// SendNCreate sends an N-CREATE request and waits for its response.
func (s *Service) SendNCreate(ctx context.Context, req *dimse.NCreateRequest) (*dimse.NCreateResponse, error) {
	if req == nil {
		return nil, fmt.Errorf("N-CREATE request is nil")
	}
	return sendSimpleRequest[*dimse.NCreateRequest, *dimse.NCreateResponse](ctx, s, req)
}

// SendNGet sends an N-GET request and waits for its response.
func (s *Service) SendNGet(ctx context.Context, req *dimse.NGetRequest) (*dimse.NGetResponse, error) {
	if req == nil {
		return nil, fmt.Errorf("N-GET request is nil")
	}
	return sendSimpleRequest[*dimse.NGetRequest, *dimse.NGetResponse](ctx, s, req)
}

// SendNSet sends an N-SET request and waits for its response.
func (s *Service) SendNSet(ctx context.Context, req *dimse.NSetRequest) (*dimse.NSetResponse, error) {
	if req == nil {
		return nil, fmt.Errorf("N-SET request is nil")
	}
	return sendSimpleRequest[*dimse.NSetRequest, *dimse.NSetResponse](ctx, s, req)
}

// SendNAction sends an N-ACTION request and waits for its response.
func (s *Service) SendNAction(ctx context.Context, req *dimse.NActionRequest) (*dimse.NActionResponse, error) {
	if req == nil {
		return nil, fmt.Errorf("N-ACTION request is nil")
	}
	return sendSimpleRequest[*dimse.NActionRequest, *dimse.NActionResponse](ctx, s, req)
}

// SendNDelete sends an N-DELETE request and waits for its response.
func (s *Service) SendNDelete(ctx context.Context, req *dimse.NDeleteRequest) (*dimse.NDeleteResponse, error) {
	if req == nil {
		return nil, fmt.Errorf("N-DELETE request is nil")
	}
	return sendSimpleRequest[*dimse.NDeleteRequest, *dimse.NDeleteResponse](ctx, s, req)
}

// SendNEventReport sends an N-EVENT-REPORT request and waits for its response.
func (s *Service) SendNEventReport(ctx context.Context, req *dimse.NEventReportRequest) (*dimse.NEventReportResponse, error) {
	if req == nil {
		return nil, fmt.Errorf("N-EVENT-REPORT request is nil")
	}
	return sendSimpleRequest[*dimse.NEventReportRequest, *dimse.NEventReportResponse](ctx, s, req)
}

// registerPendingRequest registers a pending request to receive its response.
func (s *Service) registerPendingRequest(messageID uint16, request dimse.Request, respCh chan dimse.Response) (*pendingRequest, error) {
	s.pendingRequestsMu.Lock()
	defer s.pendingRequestsMu.Unlock()
	if _, exists := s.pendingRequests[messageID]; exists {
		return nil, fmt.Errorf("message ID %d is already pending", messageID)
	}

	pending := &pendingRequest{
		request:                 request,
		responseCh:              respCh,
		doneCh:                  make(chan error, 1),
		cancelCh:                make(chan struct{}),
		lifecycle:               newRequestLifecycle(s, observability.DirectionOutbound, request),
		expectedResponseCommand: request.CommandField() | 0x8000,
	}
	s.pendingRequests[messageID] = pending
	return pending, nil
}

// setPendingSentContextID records the presentation context the request was
// actually written on, so handleResponse can reject a response that arrives on
// another context (PS3.7 9.3). Send resolves the context, so this is only known
// after it returns; a transport that does not run the send loop leaves it 0,
// which disables the check.
func (s *Service) setPendingSentContextID(messageID uint16, pending *pendingRequest, contextID byte) {
	s.pendingRequestsMu.Lock()
	defer s.pendingRequestsMu.Unlock()
	current, exists := s.pendingRequests[messageID]
	if !exists || current != pending {
		return
	}
	pending.sentContextID = contextID
}

// recordPendingSentContextID stores the presentation context a request is about
// to be written on. sendMessage calls it before writing, so handleResponse can
// validate the context even when the response arrives before Send returns (an
// in-memory transport can deliver it that quickly).
func (s *Service) recordPendingSentContextID(messageID uint16, contextID byte) {
	s.pendingRequestsMu.Lock()
	defer s.pendingRequestsMu.Unlock()
	if pending, exists := s.pendingRequests[messageID]; exists {
		pending.sentContextID = contextID
	}
}

// unregisterPendingRequest removes a pending request.
func (s *Service) unregisterPendingRequest(messageID uint16) {
	s.pendingRequestsMu.Lock()
	defer s.pendingRequestsMu.Unlock()

	if pending, exists := s.pendingRequests[messageID]; exists {
		if pending.timeoutTimer != nil {
			pending.timeoutTimer.Stop()
		}
		close(pending.cancelCh)
		delete(s.pendingRequests, messageID)
	}
}

// armPendingRequestTimeout starts the default response idle timeout only once
// the complete request has been written to the transport.
func (s *Service) armPendingRequestTimeout(ctx context.Context, messageID uint16, pending *pendingRequest) {
	timeout := s.requestTimeoutForContext(ctx)
	if timeout <= 0 {
		return
	}
	s.resetPendingRequestTimeout(messageID, pending, timeout)
}

func (s *Service) requestTimeoutForContext(ctx context.Context) time.Duration {
	timeout := s.config.requestTimeout
	if timeout <= 0 {
		return 0
	}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= timeout {
		// The caller's earlier deadline owns the terminal error.
		return 0
	}
	return timeout
}

func (s *Service) resetPendingRequestTimeout(messageID uint16, pending *pendingRequest, timeout time.Duration) {
	s.pendingRequestsMu.Lock()
	defer s.pendingRequestsMu.Unlock()
	s.schedulePendingRequestTimeoutLocked(messageID, pending, timeout)
}

func (s *Service) resetPendingRequestTimeoutLocked(messageID uint16, pending *pendingRequest) {
	if pending.timeoutTimer == nil || s.config.requestTimeout <= 0 {
		return
	}
	s.schedulePendingRequestTimeoutLocked(messageID, pending, s.config.requestTimeout)
}

func (s *Service) schedulePendingRequestTimeoutLocked(messageID uint16, pending *pendingRequest, timeout time.Duration) {
	if current, exists := s.pendingRequests[messageID]; !exists || current != pending {
		return
	}
	if pending.timeoutTimer != nil {
		pending.timeoutTimer.Stop()
	}
	pending.timeoutVersion++
	version := pending.timeoutVersion
	pending.timeoutTimer = time.AfterFunc(timeout, func() {
		s.expirePendingRequest(messageID, pending, version, timeout)
	})
}

func (s *Service) expirePendingRequest(messageID uint16, pending *pendingRequest, version uint64, timeout time.Duration) {
	s.pendingRequestsMu.Lock()
	current, exists := s.pendingRequests[messageID]
	if !exists || current != pending || pending.timeoutVersion != version {
		s.pendingRequestsMu.Unlock()
		return
	}
	delete(s.pendingRequests, messageID)
	close(pending.cancelCh)
	s.pendingRequestsMu.Unlock()

	// Ask the peer to stop streaming: without C-CANCEL the SCP keeps working on
	// an operation whose responses this side now drops as late responses.
	s.cancelPendingRequest(pending, messageID)

	err := &RequestTimeoutError{
		MessageID: messageID,
		Command:   dimse.CommandField(pending.request.CommandField()),
		Timeout:   timeout,
	}
	pending.lifecycle.finishError(context.Background(), err)
	pending.doneCh <- err
}

// sendBestEffortCCancel sends a C-CANCEL-RQ for a C-FIND/C-MOVE/C-GET request
// that is being abandoned locally (context cancellation or response timeout).
// The operation is already finished from this side's point of view, so every
// error is ignored and the send is bounded by a short timeout.
func (s *Service) sendBestEffortCCancel(messageID uint16, presentationContextID byte) {
	if presentationContextID == 0 || !s.GetState().CanSendDIMSE() {
		return
	}
	cancel := dimse.NewCCancelRequest(messageID)
	cancel.SetPresentationContextID(presentationContextID)
	ctx, cancelCtx := context.WithTimeout(context.Background(), time.Second)
	defer cancelCtx()
	_ = s.Send(ctx, cancel)
}

// cancelPendingRequest sends at most one best-effort C-CANCEL when a progressive
// request is abandoned. The response timeout and a context cancellation can
// race, so the per-request cancelSent guard keeps the wire behavior single.
func (s *Service) cancelPendingRequest(pending *pendingRequest, messageID uint16) {
	if !isCancellableRequest(pending.request) {
		return
	}
	pending.cancelSent.Do(func() {
		presentationContextID := pending.request.PresentationContextID()
		// Asynchronous: a stalled transport must not delay the terminal event.
		go s.sendBestEffortCCancel(messageID, presentationContextID)
	})
}

// sendSimpleRequest is a generic helper for sending simple request-response DIMSE operations (C-ECHO, C-STORE).
// It handles message ID assignment, response waiting, and type assertion.
func sendSimpleRequest[Req dimse.Request, Resp dimse.Response](
	ctx context.Context,
	s *Service,
	req Req,
) (Resp, error) {
	var zero Resp
	assoc := s.GetAssociation()
	if assoc == nil {
		return zero, fmt.Errorf("no association available")
	}
	release, err := s.acquireAsyncOperation(ctx)
	if err != nil {
		return zero, err
	}
	defer release()
	msgID, err := s.messageIDGenerator.AssignMessageID(req)
	if err != nil {
		return zero, fmt.Errorf("failed to assign message ID: %w", err)
	}
	respCh := make(chan dimse.Response, 1)
	pending, err := s.registerPendingRequest(msgID, req, respCh)
	if err != nil {
		return zero, err
	}
	defer s.unregisterPendingRequest(msgID)
	if err := s.Send(ctx, req); err != nil {
		pending.lifecycle.finishContext(ctx, err)
		return zero, err
	}
	s.setPendingSentContextID(msgID, pending, req.PresentationContextID())
	s.armPendingRequestTimeout(ctx, msgID, pending)
	for {
		select {
		case respMsg := <-respCh:
			resp, ok := respMsg.(Resp)
			if !ok {
				return zero, fmt.Errorf("unexpected response type: %T", respMsg)
			}
			// PS3.7 9.1: a pending response is progress, not the answer. Keep
			// waiting for the response whose status is non-pending, exactly as
			// sendRequestWithProgress does for multi-response operations.
			if progress, ok := any(resp).(pendingResponse); ok && progress.IsPending() {
				continue
			}
			return resp, nil
		case <-ctx.Done():
			pending.lifecycle.finishContext(ctx, ctx.Err())
			return zero, ctx.Err()
		case err := <-pending.doneCh:
			return zero, err
		case <-s.closeCh:
			err := s.CloseError()
			pending.lifecycle.finishError(ctx, err)
			return zero, err
		}
	}
}

// pendingResponse is an interface for DIMSE responses that can be pending or final.
type pendingResponse interface {
	dimse.Response
	IsPending() bool
}

// ResponseEvent is one ordered event from a multi-response DIMSE request.
// Exactly one of Response or Err is set. An error is terminal; a final
// response is the last response event.
type ResponseEvent[T dimse.Response] struct {
	Response T
	Err      error
}

func sendRequestWithProgress[Req dimse.Request, Resp pendingResponse](
	ctx context.Context,
	s *Service,
	req Req,
	errMsg string,
) (<-chan ResponseEvent[Resp], error) {
	assoc := s.GetAssociation()
	if assoc == nil {
		return nil, fmt.Errorf("no association available")
	}
	release, err := s.acquireAsyncOperation(ctx)
	if err != nil {
		return nil, err
	}
	msgID, err := s.messageIDGenerator.AssignMessageID(req)
	if err != nil {
		release()
		return nil, fmt.Errorf("failed to assign message ID: %w", err)
	}
	eventCh := make(chan ResponseEvent[Resp], 10)
	respCh := make(chan dimse.Response, 10)
	pending, err := s.registerPendingRequest(msgID, req, respCh)
	if err != nil {
		release()
		return nil, fmt.Errorf("%s: %w", errMsg, err)
	}

	if err := s.Send(ctx, req); err != nil {
		// A cancelled send may still have put the request on the wire (the
		// write itself is not context-interruptible), so tell the peer once.
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			s.cancelPendingRequest(pending, msgID)
		}
		pending.lifecycle.finishContext(ctx, err)
		s.unregisterPendingRequest(msgID)
		release()
		return nil, fmt.Errorf("%s: %w", errMsg, err)
	}
	s.setPendingSentContextID(msgID, pending, req.PresentationContextID())
	s.armPendingRequestTimeout(ctx, msgID, pending)

	go func() {
		var cleanupOnce sync.Once
		cleanup := func() {
			cleanupOnce.Do(func() {
				s.unregisterPendingRequest(msgID)
				release()
			})
		}
		defer close(eventCh)
		defer cleanup()
		sendError := func(err error) {
			cleanup()
			// The terminal event is delivered whenever the channel has room,
			// even after the caller cancels: callers must drain the channel
			// until it closes. Delivery is deliberately not bounded by ctx, so
			// a cancelled-but-draining caller still gets it, and never blocks
			// past the service lifetime: once the service closes, a caller that
			// stopped draining cannot leak this goroutine.
			ev := ResponseEvent[Resp]{Err: err}
			select {
			case eventCh <- ev:
				return
			default:
			}
			select {
			case eventCh <- ev:
			case <-s.closeCh:
			}
		}
		cancelPeer := func() {
			s.cancelPendingRequest(pending, msgID)
		}
		for {
			select {
			case respMsg, ok := <-respCh:
				if !ok {
					sendError(fmt.Errorf("response stream closed before a final response"))
					return
				}
				resp, ok := respMsg.(Resp)
				if !ok {
					sendError(fmt.Errorf("unexpected response type: %T", respMsg))
					return
				}
				final := !resp.IsPending()
				if final {
					cleanup()
				}
				select {
				case eventCh <- ResponseEvent[Resp]{Response: resp}:
				case <-ctx.Done():
					if !final {
						cancelPeer()
					}
					pending.lifecycle.finishContext(ctx, ctx.Err())
					sendError(ctx.Err())
					return
				case <-s.closeCh:
					closeErr := s.CloseError()
					pending.lifecycle.finishError(ctx, closeErr)
					sendError(closeErr)
					return
				}
				if final {
					return
				}
			case <-ctx.Done():
				cancelPeer()
				pending.lifecycle.finishContext(ctx, ctx.Err())
				sendError(ctx.Err())
				return
			case terminalErr := <-pending.doneCh:
				sendError(terminalErr)
				return
			case <-s.closeCh:
				closeErr := s.CloseError()
				pending.lifecycle.finishError(ctx, closeErr)
				sendError(closeErr)
				return
			}
		}
	}()
	return eventCh, nil
}

// SendCFind sends a C-FIND request to query for DICOM objects.
//
// Returns a channel that will receive ordered response events. Each event contains
// either a pending/final response or a terminal error. The channel closes after a
// final response or terminal error.
//
// The caller must keep draining the channel until it closes, including after
// cancelling the context: the progress goroutine releases the pending request
// and async slot first, but it delivers the terminal event on the same channel
// and blocks until the channel has room. Cleanup does not wait for that
// delivery, but abandoning the channel leaks the progress goroutine once the
// buffer is full.
//
// The request's MessageID will be automatically assigned if not already set.
//
// Example:
//
//	query := dataset.New()
//	// Add query parameters to query
//	req := dimse.NewCFindRequest(dimse.QueryRetrieveLevelStudy, query)
//	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
//	defer cancel()
//	resultCh, err := service.SendCFind(ctx, req)
//	if err != nil {
//	    log.Fatalf("C-FIND failed: %v", err)
//	}
//	for resp := range resultCh {
//	    if resp.IsPending() {
//	        // Process pending result
//	    } else {
//	        // Final response
//	    }
//	}
func (s *Service) SendCFind(ctx context.Context, req *dimse.CFindRequest) (<-chan ResponseEvent[*dimse.CFindResponse], error) {
	return sendRequestWithProgress[*dimse.CFindRequest, *dimse.CFindResponse](ctx, s, req, "failed to send C-FIND request")
}

// SendCMove sends a C-MOVE request and returns a channel that will receive responses.
// C-MOVE is used to request that an SCP move DICOM instances to a specified destination.
//
// The returned channel will receive multiple responses:
//   - Pending (0xFF00) responses with sub-operation progress updates
//   - Final response (0x0000 = success, 0xB000 = warning, or error codes)
//
// The channel will be closed after the final response is received.
// The caller should read from the channel until it's closed.
//
// Common error codes:
//   - 0xA701: Out of resources - unable to calculate number of matches
//   - 0xA702: Out of resources - unable to perform sub-operations
//   - 0xA801: Move destination unknown
//   - 0xA900: Identifier does not match SOP Class
//   - 0xC000: Unable to process
func (s *Service) SendCMove(ctx context.Context, req *dimse.CMoveRequest) (<-chan ResponseEvent[*dimse.CMoveResponse], error) {
	return sendRequestWithProgress[*dimse.CMoveRequest, *dimse.CMoveResponse](ctx, s, req, "failed to send C-MOVE request")
}

// SendCGet sends a C-GET request and returns a channel that will receive responses.
// C-GET is used to request that an SCP retrieve DICOM instances and send them back
// to the requestor over the same association.
//
// The returned channel will receive multiple responses:
//   - Pending (0xFF00) responses with sub-operation progress updates
//   - Final response (0x0000 = success, 0xB000 = warning, or error codes)
//
// The channel will be closed after the final response is received.
// The caller should read from the channel until it's closed.
//
// Note: C-GET responses are accompanied by C-STORE sub-operations where the SCP
// sends the requested instances. The caller must have a C-STORE handler configured
// to receive the instances.
//
// Common error codes:
//   - 0xA701: Out of resources - unable to calculate number of matches
//   - 0xA702: Out of resources - unable to perform sub-operations
//   - 0xA900: Identifier does not match SOP Class
//   - 0xC000: Unable to process
func (s *Service) SendCGet(ctx context.Context, req *dimse.CGetRequest) (<-chan ResponseEvent[*dimse.CGetResponse], error) {
	return sendRequestWithProgress[*dimse.CGetRequest, *dimse.CGetResponse](ctx, s, req, "failed to send C-GET request")
}
