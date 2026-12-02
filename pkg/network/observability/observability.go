// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

// Package observability defines vendor-neutral hooks for DICOM network logs,
// lifecycle events, and metrics. Records contain protocol metadata only; they
// never contain DIMSE datasets or raw PDU payloads.
package observability

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cocosip/go-dicom/pkg/network/pdu"
)

// ConnectionID uniquely identifies a connection within the current process.
type ConnectionID uint64

// AssociationID uniquely identifies an association within the current process.
type AssociationID uint64

var (
	nextConnectionID  atomic.Uint64
	nextAssociationID atomic.Uint64
	nextOperationID   atomic.Uint64
)

// NewConnectionID returns a new non-zero process-local connection identifier.
func NewConnectionID() ConnectionID {
	return ConnectionID(nextConnectionID.Add(1))
}

// NewOperationID returns a new non-zero process-local DIMSE operation identifier.
func NewOperationID() uint64 {
	return nextOperationID.Add(1)
}

// NewAssociationID returns a new non-zero process-local association identifier.
func NewAssociationID() AssociationID {
	return AssociationID(nextAssociationID.Add(1))
}

// Level classifies the severity of a structured log record.
type Level string

const (
	// LevelDebug enables detailed diagnostic records.
	LevelDebug Level = "debug"
	// LevelInfo reports ordinary lifecycle records.
	LevelInfo Level = "info"
	// LevelWarn reports recoverable or forward-compatible conditions.
	LevelWarn Level = "warn"
	// LevelError reports failed operations.
	LevelError Level = "error"
)

// Direction identifies whether an observation entered or left the local AE.
type Direction string

const (
	// DirectionNone indicates that direction does not apply.
	DirectionNone Direction = ""
	// DirectionInbound identifies data received by the local AE.
	DirectionInbound Direction = "inbound"
	// DirectionOutbound identifies data sent by the local AE.
	DirectionOutbound Direction = "outbound"
)

// Outcome classifies the result of an observed operation.
type Outcome string

const (
	// OutcomeNone indicates that an outcome does not apply.
	OutcomeNone Outcome = ""
	// OutcomeSuccess indicates successful completion.
	OutcomeSuccess Outcome = "success"
	// OutcomePending indicates that more responses may follow.
	OutcomePending Outcome = "pending"
	// OutcomeWarning indicates completion with a warning.
	OutcomeWarning Outcome = "warning"
	// OutcomeFailure indicates unsuccessful completion.
	OutcomeFailure Outcome = "failure"
	// OutcomeTimeout indicates deadline expiry.
	OutcomeTimeout Outcome = "timeout"
	// OutcomeCancelled indicates cancellation.
	OutcomeCancelled Outcome = "cancelled"
	// OutcomeRejected indicates association rejection.
	OutcomeRejected Outcome = "rejected"
	// OutcomeAborted indicates association abort.
	OutcomeAborted Outcome = "aborted"
)

// EventKind identifies a connection, association, or DIMSE lifecycle event.
type EventKind string

const (
	// EventConnectionAttempted reports an outbound connection attempt.
	EventConnectionAttempted EventKind = "connection_attempted"
	// EventConnectionOpened reports an established connection.
	EventConnectionOpened EventKind = "connection_opened"
	// EventConnectionClosed reports a closed connection.
	EventConnectionClosed EventKind = "connection_closed"
	// EventAssociationRequested reports an association request.
	EventAssociationRequested EventKind = "association_requested"
	// EventAssociationAccepted reports association acceptance.
	EventAssociationAccepted EventKind = "association_accepted"
	// EventAssociationRejected reports association rejection.
	EventAssociationRejected EventKind = "association_rejected"
	// EventAssociationReleased reports graceful association release.
	EventAssociationReleased EventKind = "association_released"
	// EventAssociationAborted reports association abort.
	EventAssociationAborted EventKind = "association_aborted"
	// EventRequestSent reports a fully written outbound DIMSE request.
	EventRequestSent EventKind = "request_sent"
	// EventRequestReceived reports an inbound DIMSE request.
	EventRequestReceived EventKind = "request_received"
	// EventRequestPending reports a pending DIMSE response.
	EventRequestPending EventKind = "request_pending"
	// EventRequestCompleted reports a terminal DIMSE response.
	EventRequestCompleted EventKind = "request_completed"
	// EventRequestTimedOut reports a request deadline expiry.
	EventRequestTimedOut EventKind = "request_timed_out"
	// EventRequestCancelled reports a cancelled request.
	EventRequestCancelled EventKind = "request_cancelled"
	// EventRequestFailed reports a failed request.
	EventRequestFailed EventKind = "request_failed"
	// EventDecodeWarning reports a forward-compatible decode warning.
	EventDecodeWarning EventKind = "decode_warning"
)

// MetricKind identifies a vendor-neutral network measurement.
type MetricKind string

const (
	// MetricConnection counts connection lifecycle observations.
	MetricConnection MetricKind = "connection"
	// MetricAssociation counts association lifecycle observations.
	MetricAssociation MetricKind = "association"
	// MetricDIMSE counts DIMSE lifecycle observations.
	MetricDIMSE MetricKind = "dimse"
	// MetricBytes records complete PDU byte counts.
	MetricBytes MetricKind = "bytes"
	// MetricError counts classified errors.
	MetricError MetricKind = "error"
	// MetricLatency records terminal request duration.
	MetricLatency MetricKind = "latency"
)

// ErrorKind classifies an error without tying it to a telemetry vendor.
type ErrorKind string

const (
	// ErrorNone indicates that error classification does not apply.
	ErrorNone ErrorKind = ""
	// ErrorConnection classifies connection setup or teardown errors.
	ErrorConnection ErrorKind = "connection"
	// ErrorAssociation classifies association negotiation errors.
	ErrorAssociation ErrorKind = "association"
	// ErrorTransport classifies network transport errors.
	ErrorTransport ErrorKind = "transport"
	// ErrorProtocol classifies malformed or unexpected protocol data.
	ErrorProtocol ErrorKind = "protocol"
	// ErrorDIMSE classifies DIMSE operation errors.
	ErrorDIMSE ErrorKind = "dimse"
)

// Association is a safe immutable snapshot used to correlate observations.
type Association struct {
	ConnectionID                     ConnectionID
	AssociationID                    AssociationID
	CallingAE                        string
	CalledAE                         string
	LocalAddr                        string
	RemoteAddr                       string
	RemoteHost                       string
	RemotePort                       int
	ImplementationClassUID           string
	ImplementationVersionName        string
	MaxPDULength                     uint32
	AsyncOpsInvoked                  uint16
	AsyncOpsPerformed                uint16
	PresentationContextCount         uint16
	AcceptedPresentationContextCount uint16
	// PresentationContexts summarizes every negotiated presentation context.
	PresentationContexts PresentationContexts
}

// PresentationContext is a safe summary of one negotiated presentation context.
type PresentationContext struct {
	ID               byte     `json:"id"`
	AbstractSyntax   string   `json:"abstract_syntax,omitempty"`
	TransferSyntaxes []string `json:"transfer_syntaxes,omitempty"`
	Result           byte     `json:"result"`
}

// PresentationContexts is a list of negotiated presentation contexts. It
// renders as compact text for text log handlers and as a JSON array for JSON
// log handlers.
type PresentationContexts []PresentationContext

// String returns a compact single-line summary of the negotiation.
func (contexts PresentationContexts) String() string {
	if len(contexts) == 0 {
		return ""
	}
	parts := make([]string, 0, len(contexts))
	for _, context := range contexts {
		parts = append(parts, context.String())
	}
	return strings.Join(parts, "; ")
}

// String returns a compact summary of one presentation context.
func (context PresentationContext) String() string {
	abstractSyntax := context.AbstractSyntax
	if abstractSyntax == "" {
		abstractSyntax = "<unknown>"
	}
	transferSyntaxes := "<none>"
	if len(context.TransferSyntaxes) > 0 {
		transferSyntaxes = strings.Join(context.TransferSyntaxes, "/")
	}
	return fmt.Sprintf("%d:%s -> %s [%s]",
		context.ID, abstractSyntax, transferSyntaxes, presentationContextResultName(context.Result))
}

// presentationContextResultName renders a PS3.8 Table 9-18 result code. The
// codes come from pdu so there is one source of truth for their values; the
// wording is deliberately log-friendly rather than the PDU wording.
func presentationContextResultName(result byte) string {
	switch result {
	case pdu.ResultAcceptance:
		return "acceptance"
	case pdu.ResultUserRejection:
		return "user-rejection"
	case pdu.ResultNoReason:
		return "no-reason"
	case pdu.ResultAbstractSyntaxNotSupported:
		return "abstract-syntax-not-supported"
	case pdu.ResultTransferSyntaxesNotSupported:
		return "transfer-syntaxes-not-supported"
	case pdu.ResultNotNegotiated:
		return "not-negotiated"
	default:
		return fmt.Sprintf("unknown(%d)", result)
	}
}

// Event describes one network lifecycle transition.
type Event struct {
	Timestamp              time.Time
	Kind                   EventKind
	Association            Association
	Direction              Direction
	MessageID              uint16
	Command                uint16
	CommandName            string
	Operation              string
	OperationID            uint64
	ParentOperationID      uint64
	SOPClassUID            string
	TransferSyntax         string
	QueryRetrieveLevel     string
	MoveDestinationAE      string
	PresentationContextID  byte
	SubOperationCounts     bool
	RemainingSubOperations uint16
	CompletedSubOperations uint16
	FailedSubOperations    uint16
	WarningSubOperations   uint16
	ResultCount            uint64
	StatusCode             uint16
	StatusState            string
	Duration               time.Duration
	Outcome                Outcome
	Error                  error
}

// LogRecord is a structured logger input.
type LogRecord struct {
	Level    Level
	Message  string
	Code     string
	ItemType byte
	Event    Event
}

// Metric describes one count, byte, error, or latency observation.
type Metric struct {
	Timestamp   time.Time
	Kind        MetricKind
	Association Association
	Direction   Direction
	Command     uint16
	StatusCode  uint16
	Outcome     Outcome
	ErrorKind   ErrorKind
	Value       int64
	Duration    time.Duration
}

// EventObserver accepts structured lifecycle events.
//
// DIMSE request lifecycle events are delivered asynchronously by a drainer
// goroutine, in the order the library produced them, so a slow implementation
// delays its own telemetry instead of PDU processing; those events may arrive
// after the API call that produced them has returned. Association and
// connection events are delivered synchronously by the producing goroutine.
// Implementations must be safe for concurrent use and must not be used to
// sequence application work. A panicking implementation is recovered and the
// event is dropped (see EmitEvent), so a failure cannot take the association
// down.
type EventObserver interface {
	ObserveEvent(context.Context, Event)
}

// EventObserverFunc adapts a function to EventObserver.
type EventObserverFunc func(context.Context, Event)

// ObserveEvent delivers an event to the adapted function.
func (f EventObserverFunc) ObserveEvent(ctx context.Context, event Event) { f(ctx, event) }

// NopEventObserver discards all lifecycle events.
type NopEventObserver struct{}

// ObserveEvent discards the event.
func (NopEventObserver) ObserveEvent(context.Context, Event) {}

// MetricsObserver accepts vendor-neutral network metrics.
//
// Request lifecycle metrics share the asynchronous, ordered delivery of
// EventObserver.ObserveEvent; per-PDU byte metrics are delivered synchronously
// by the producing goroutine. Implementations must be safe for concurrent use;
// a panicking implementation is recovered and the metric is dropped.
type MetricsObserver interface {
	ObserveMetric(context.Context, Metric)
}

// MetricsObserverFunc adapts a function to MetricsObserver.
type MetricsObserverFunc func(context.Context, Metric)

// ObserveMetric delivers a metric to the adapted function.
func (f MetricsObserverFunc) ObserveMetric(ctx context.Context, metric Metric) { f(ctx, metric) }

// NopMetricsObserver discards all metrics.
type NopMetricsObserver struct{}

// ObserveMetric discards the metric.
func (NopMetricsObserver) ObserveMetric(context.Context, Metric) {}
