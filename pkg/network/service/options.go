// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package service

import (
	"context"
	"strings"
	"time"

	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/imaging/transcode"
	"github.com/cocosip/go-dicom/pkg/network/association"
	"github.com/cocosip/go-dicom/pkg/network/dimse"
	"github.com/cocosip/go-dicom/pkg/network/observability"
	"github.com/cocosip/go-dicom/pkg/network/pdu"
)

// DefaultReadTimeout is the idle bound applied to each PDU read on an
// established association. A peer that stays connected but stops sending (or
// dribbles out a fragmented message) cannot pin the receive goroutine forever.
// The deadline is armed per PDU read and refreshed by every received PDU, so an
// association stays open while both sides keep exchanging PDUs within it.
const DefaultReadTimeout = 5 * time.Minute

// Option configures a Service.
type Option func(*serviceConfig)

// Settings is the connection-level configuration a client or server shares with
// every Service it creates. Both endpoints configure these fields identically,
// so they live in one value object: a new setting is added once and cannot be
// wired on one side only.
type Settings struct {
	ConnectionID              observability.ConnectionID
	EventObserver             observability.EventObserver
	MetricsObserver           observability.MetricsObserver
	TranscodeManager          *transcode.Manager
	TransferSyntaxRegistry    *transfer.Registry
	ImplementationClassUID    string
	ImplementationVersionName string
	MaxPDULength              uint32
	MaxMessageSize            uint32
	RequestTimeout            time.Duration
	ReadTimeout               time.Duration
	WriteTimeout              time.Duration
	SupportedSOPClasses       []string
	AsynchronousOperations    *pdu.AsynchronousOperationsWindow
	AssociationRequestor      bool
	// DisableConvertWrongLengthToUN disables decoding received data set values
	// with a wrong-length fixed-width VR as UN. The zero value keeps the default
	// conversion enabled.
	DisableConvertWrongLengthToUN bool
}

// Options returns the service options described by s.
func (s Settings) Options() []Option {
	options := []Option{
		WithConnectionID(s.ConnectionID),
		WithTranscodeManager(s.TranscodeManager),
		WithTransferSyntaxRegistry(s.TransferSyntaxRegistry),
		WithEventObserver(s.EventObserver),
		WithMetricsObserver(s.MetricsObserver),
		WithMaxPDULength(s.MaxPDULength),
		WithMaxMessageSize(s.MaxMessageSize),
		WithConvertWrongLengthToUN(!s.DisableConvertWrongLengthToUN),
		WithImplementationClassUID(s.ImplementationClassUID),
		WithImplementationVersionName(s.ImplementationVersionName),
		WithRequestTimeout(s.RequestTimeout),
		WithReadTimeout(s.ReadTimeout),
		WithWriteTimeout(s.WriteTimeout),
	}
	if len(s.SupportedSOPClasses) != 0 {
		options = append(options, WithSupportedSOPClasses(s.SupportedSOPClasses...))
	}
	if s.AsynchronousOperations != nil {
		options = append(options, WithAsynchronousOperations(
			s.AsynchronousOperations.MaxInvokedOperations,
			s.AsynchronousOperations.MaxPerformedOperations,
		))
	}
	if s.AssociationRequestor {
		options = append(options, WithAssociationRequestor(true))
	}
	return options
}

// serviceConfig contains configuration options for a DICOM service.
type serviceConfig struct {
	// Observability hooks are optional and silent by default.
	eventObserver          observability.EventObserver
	metricsObserver        observability.MetricsObserver
	connectionID           observability.ConnectionID
	transcodeManager       *transcode.Manager
	transferSyntaxRegistry *transfer.Registry

	// supportedSOPClasses is the set of SOP Class UIDs this SCP implements.
	// A non-empty set drives A-ASSOCIATE negotiation (unsupported abstract
	// syntaxes are rejected with result 3) and the request-time 0x0122
	// fallback. An empty set means "no restriction" (accept all).
	supportedSOPClasses map[string]struct{}

	// associationRequestor indicates that the local AE initiated the association.
	// The default is false for services accepting inbound associations.
	associationRequestor bool

	// maxPDULength is the maximum PDU length this AE advertises it can receive.
	// It is a per-direction limit (PS3.7 D.3.3.1); the peer advertises its own.
	// Default: 16384 (16 KB). DICOM allows up to 2^32-1, but practical limits are lower.
	maxPDULength uint32

	// maxMessageSize bounds the total reassembled size of a single inbound DIMSE
	// message spread across many PDVs. A peer that keeps sending fragments for
	// one message cannot grow memory beyond this bound.
	// Default: 512 MiB (0 means unlimited).
	maxMessageSize uint32

	// convertWrongLengthToUN decodes received data set values whose fixed-width
	// VR byte length is not a multiple of the value unit as UN while preserving
	// the raw wire bytes. Command sets are always decoded strictly.
	// Default: true.
	convertWrongLengthToUN bool

	// implementationClassUID / implementationVersionName identify the local AE
	// in the A-ASSOCIATE-RQ and A-ASSOCIATE-AC (PS3.7 D.3.3.2). They never take
	// the remote AE's values.
	implementationClassUID    string
	implementationVersionName string

	// maxConcurrentRequests bounds the number of inbound request handler
	// goroutines. Exceeding it aborts the association instead of letting a peer
	// spawn unbounded goroutines. Zero means unlimited.
	maxConcurrentRequests int

	// asynchronousOperations is the local AE's negotiated operation window.
	asynchronousOperations *pdu.AsynchronousOperationsWindow

	// readTimeout is the idle timeout for reading one PDU from the connection.
	// Default: DefaultReadTimeout (5 minutes)
	// Set to 0 (or a negative value) to disable the timeout.
	readTimeout time.Duration

	// writeTimeout is the timeout for writing PDUs to the connection.
	// Default: 30 seconds
	// Set to 0 to disable timeout.
	writeTimeout time.Duration

	// requestTimeout is the default response idle timeout for an outgoing
	// DIMSE request. It does not set a transport socket deadline.
	requestTimeout time.Duration

	// handlerShutdownTimeout bounds Close while inbound request handlers unwind.
	// It does not control outgoing request/response timeouts.
	handlerShutdownTimeout time.Duration

	// sendQueueSize is the size of the send queue channel.
	// Default: 100
	sendQueueSize int

	// Lifecycle callbacks (optional)
	associationNegotiator      AssociationNegotiator
	associationReleaseHandler  AssociationReleaseHandler
	connectionLifecycleHandler ConnectionLifecycleHandler

	// DIMSE message handlers (optional)
	handlers *Handlers
}

// WithTranscodeManager sets the Dataset transcode manager used when a C-STORE
// dataset does not match any accepted transfer syntax directly.
func WithTranscodeManager(manager *transcode.Manager) Option {
	return func(c *serviceConfig) {
		c.transcodeManager = manager
	}
}

// WithTransferSyntaxRegistry sets the isolated registry used to resolve
// presentation-context Transfer Syntax UIDs.
func WithTransferSyntaxRegistry(registry *transfer.Registry) Option {
	return func(c *serviceConfig) {
		c.transferSyntaxRegistry = registry
	}
}

// WithSupportedSOPClasses declares the SOP Class UIDs this SCP implements. When
// at least one UID is given, A-ASSOCIATE negotiation rejects any other abstract
// syntax with abstract-syntax-not-supported (result 3, PS3.8 9.3.3.2) and inbound
// requests for other SOP Classes are refused with 0x0122. A zero-length list
// keeps the default accept-all behaviour.
func WithSupportedSOPClasses(uids ...string) Option {
	return func(c *serviceConfig) {
		c.supportedSOPClasses = normalizeSOPClassSet(uids)
	}
}

// WithAsynchronousOperations sets the local AE's asynchronous operation window.
// A value of zero means unlimited operations in that direction.
func WithAsynchronousOperations(maxInvoked, maxPerformed uint16) Option {
	return func(c *serviceConfig) {
		c.asynchronousOperations = association.NewAsynchronousOperationsWindow(maxInvoked, maxPerformed)
	}
}

// WithEventObserver sets the network lifecycle event observer.
func WithEventObserver(observer observability.EventObserver) Option {
	return func(c *serviceConfig) {
		c.eventObserver = observer
	}
}

// WithMetricsObserver sets the vendor-neutral network metrics observer.
func WithMetricsObserver(observer observability.MetricsObserver) Option {
	return func(c *serviceConfig) {
		c.metricsObserver = observer
	}
}

// WithConnectionID assigns the process-local identifier used to correlate
// observations for this service. A zero value causes NewService to allocate one.
func WithConnectionID(id observability.ConnectionID) Option {
	return func(c *serviceConfig) {
		c.connectionID = id
	}
}

// defaultServiceConfig returns the default service configuration.
func defaultServiceConfig() *serviceConfig {
	return &serviceConfig{
		maxPDULength:              16384, // 16 KB
		maxMessageSize:            512 << 20,
		convertWrongLengthToUN:    true,
		maxConcurrentRequests:     1024,
		implementationClassUID:    association.DefaultImplementationClassUID,
		implementationVersionName: association.DefaultImplementationVersionName,
		asynchronousOperations:    association.NewAsynchronousOperationsWindow(1, 1),
		transferSyntaxRegistry:    transfer.NewRegistry(),
		readTimeout:               DefaultReadTimeout,
		writeTimeout:              30 * time.Second,
		handlerShutdownTimeout:    60 * time.Second,
		sendQueueSize:             100,
	}
}

// WithImplementationClassUID sets the Implementation Class UID the local AE
// advertises in the User Information item (PS3.7 D.3.3.2).
func WithImplementationClassUID(uid string) Option {
	return func(c *serviceConfig) {
		c.implementationClassUID = uid
	}
}

// WithImplementationVersionName sets the Implementation Version Name the local
// AE advertises in the User Information item.
func WithImplementationVersionName(name string) Option {
	return func(c *serviceConfig) {
		c.implementationVersionName = name
	}
}

// WithMaxConcurrentRequests bounds the number of concurrently running inbound
// request handlers. When the limit is exceeded the association is aborted with
// A-ABORT instead of spawning more goroutines. Zero disables the limit.
// Default: 1024.
func WithMaxConcurrentRequests(limit int) Option {
	return func(c *serviceConfig) {
		c.maxConcurrentRequests = limit
	}
}

// WithMaxPDULength sets the maximum PDU length this AE advertises it can
// receive. Outgoing PDUs are fragmented to the smaller of this value and the
// peer's advertised limit. Default: 16384 bytes (16 KB); 0 means unlimited.
func WithMaxPDULength(length uint32) Option {
	return func(c *serviceConfig) {
		c.maxPDULength = length
	}
}

// WithMaxMessageSize bounds the total reassembled size of a single inbound DIMSE
// message spread across many PDVs. The default is 512 MiB. Zero disables the
// bound, which is only safe when every peer is trusted.
func WithMaxMessageSize(size uint32) Option {
	return func(c *serviceConfig) {
		c.maxMessageSize = size
	}
}

// WithConvertWrongLengthToUN controls whether received data set values whose
// fixed-width VR byte length is not a whole multiple of the value unit are
// decoded as UN while preserving the raw wire bytes. Default: true. Command
// sets are always decoded strictly and are not affected by this option.
func WithConvertWrongLengthToUN(convert bool) Option {
	return func(c *serviceConfig) {
		c.convertWrongLengthToUN = convert
	}
}

// WithReadTimeout sets the idle timeout for reading one PDU from the connection.
// The deadline is armed per PDU read and refreshed by every received PDU, so it
// bounds an idle association without limiting how long an active one lives.
// Default: DefaultReadTimeout (5 minutes). Set to 0 (or a negative value) to
// disable the timeout.
func WithReadTimeout(timeout time.Duration) Option {
	return func(c *serviceConfig) {
		c.readTimeout = timeout
	}
}

// WithWriteTimeout sets the write timeout for PDU operations.
// Default: 30 seconds. Set to 0 to disable timeout.
func WithWriteTimeout(timeout time.Duration) Option {
	return func(c *serviceConfig) {
		c.writeTimeout = timeout
	}
}

// WithRequestTimeout sets the default response idle timeout for outgoing
// DIMSE requests. Set it to zero to rely only on the caller's context.
func WithRequestTimeout(timeout time.Duration) Option {
	return func(c *serviceConfig) {
		c.requestTimeout = timeout
	}
}

// WithHandlerShutdownTimeout sets the time Close waits for inbound request
// handlers to return before completing shutdown. Set it to zero to use the
// default bounded wait.
func WithHandlerShutdownTimeout(timeout time.Duration) Option {
	return func(c *serviceConfig) {
		c.handlerShutdownTimeout = timeout
	}
}

// WithSendQueueSize sets the size of the send queue channel.
// Default: 100.
func WithSendQueueSize(size int) Option {
	return func(c *serviceConfig) {
		c.sendQueueSize = size
	}
}

// WithAssociationRequestor identifies whether the local AE initiated the
// association. This controls the direction of negotiated SCU/SCP roles.
func WithAssociationRequestor(requestor bool) Option {
	return func(c *serviceConfig) {
		c.associationRequestor = requestor
	}
}

// WithAssociationNegotiator sets the association negotiator callback.
// The negotiator controls which associations are accepted and how presentation contexts are negotiated.
func WithAssociationNegotiator(negotiator AssociationNegotiator) Option {
	return func(c *serviceConfig) {
		c.associationNegotiator = negotiator
	}
}

// WithAssociationReleaseHandler sets the association release handler callback.
// The handler is called when an A-RELEASE-RQ is received.
func WithAssociationReleaseHandler(handler AssociationReleaseHandler) Option {
	return func(c *serviceConfig) {
		c.associationReleaseHandler = handler
	}
}

// WithConnectionLifecycleHandler sets the connection lifecycle handler callback.
// The handler is called for connection lifecycle events (abort, close).
func WithConnectionLifecycleHandler(handler ConnectionLifecycleHandler) Option {
	return func(c *serviceConfig) {
		c.connectionLifecycleHandler = handler
	}
}

// WithHandlers sets the DIMSE message handlers.
// The handlers process incoming DIMSE requests (C-ECHO, C-STORE, C-FIND, C-MOVE, C-GET).
func WithHandlers(handlers *Handlers) Option {
	return func(c *serviceConfig) {
		c.handlers = handlers
	}
}

// WithCEchoHandler sets the C-ECHO request handler.
func WithCEchoHandler(handler func(context.Context, *dimse.CEchoRequest) (*dimse.CEchoResponse, error)) Option {
	return func(c *serviceConfig) {
		if c.handlers == nil {
			c.handlers = &Handlers{}
		}
		c.handlers.CEchoHandler = handler
	}
}

// WithCStoreHandler sets the C-STORE request handler.
func WithCStoreHandler(handler func(context.Context, *dimse.CStoreRequest) (*dimse.CStoreResponse, error)) Option {
	return func(c *serviceConfig) {
		if c.handlers == nil {
			c.handlers = &Handlers{}
		}
		c.handlers.CStoreHandler = handler
	}
}

// WithCFindHandler sets the streaming C-FIND request handler.
func WithCFindHandler(handler func(context.Context, CFindOperation) error) Option {
	return func(c *serviceConfig) {
		if c.handlers == nil {
			c.handlers = &Handlers{}
		}
		c.handlers.CFindHandler = handler
	}
}

// WithCMoveHandler sets the C-MOVE request handler via a CMoveOperation interface.
// The handler calls op.SendPending after each sub-operation and finishes with
// op.SendSuccess(), op.SendWarning(), or op.SendFailure(code).
func WithCMoveHandler(handler func(ctx context.Context, op CMoveOperation) error) Option {
	return func(c *serviceConfig) {
		if c.handlers == nil {
			c.handlers = &Handlers{}
		}
		c.handlers.CMoveHandler = handler
	}
}

// WithCGetHandler sets the C-GET handler via a CGetOperation interface.
// The handler calls op.SendCStore for each file, op.SendPending after each result,
// and finishes with op.SendSuccess(), op.SendWarning(), or op.SendFailure(code).
func WithCGetHandler(handler func(ctx context.Context, op CGetOperation) error) Option {
	return func(c *serviceConfig) {
		if c.handlers == nil {
			c.handlers = &Handlers{}
		}
		c.handlers.CGetHandler = handler
	}
}

// normalizeSOPClassSet trims and indexes UIDs. A nil or empty result means "no
// restriction".
func normalizeSOPClassSet(uids []string) map[string]struct{} {
	if len(uids) == 0 {
		return nil
	}
	set := make(map[string]struct{}, len(uids))
	for _, sopClassUID := range uids {
		if sopClassUID = trimSOPClassUID(sopClassUID); sopClassUID != "" {
			set[sopClassUID] = struct{}{}
		}
	}
	if len(set) == 0 {
		return nil
	}
	return set
}

// trimSOPClassUID removes the padding and surrounding spaces from a UID read
// from a command/data set.
func trimSOPClassUID(sopClassUID string) string {
	return strings.TrimSpace(strings.TrimRight(sopClassUID, "\x00"))
}
