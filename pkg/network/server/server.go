// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

// Package server provides DICOM SCP (Service Class Provider) server functionality.
// It handles incoming DICOM connections, negotiates associations, and processes DIMSE requests.
package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/cocosip/go-dicom/pkg/dicom/codec"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/imaging/transcode"
	"github.com/cocosip/go-dicom/pkg/network/association"
	"github.com/cocosip/go-dicom/pkg/network/dimse"
	"github.com/cocosip/go-dicom/pkg/network/observability"
	"github.com/cocosip/go-dicom/pkg/network/pdu"
	"github.com/cocosip/go-dicom/pkg/network/service"
	"github.com/cocosip/go-dicom/pkg/network/transport"
)

// Server represents a DICOM SCP (Service Class Provider) server.
// It listens for incoming DICOM connections and handles DIMSE requests.
//
// Example usage:
//
//	server := server.New(
//	    server.WithPort(104),
//	)
//
//	// Set handlers for DIMSE operations
//	server.SetCEchoHandler(func(ctx context.Context, req *dimse.CEchoRequest) (*dimse.CEchoResponse, error) {
//	    return dimse.NewCEchoResponseFromRequest(req, 0x0000), nil
//	})
//
//	// Set custom association negotiator (optional, for AE validation, etc.)
//	server.SetAssociationNegotiatorFunc(func(ctx context.Context, assoc *association.Association, responder service.AssociationResponder) error {
//	    // Validate AE titles, presentation contexts, etc.
//	    // For example, check CallingAE from database
//	    for _, pc := range assoc.PresentationContexts {
//	        if len(pc.ProposedTransferSyntaxes) > 0 {
//	            pc.Accept(pc.ProposedTransferSyntaxes[0])
//	        }
//	    }
//	    return responder.SendAccept(ctx, assoc)
//	})
//
//	// Start the server
//	if err := server.ListenAndServe(ctx); err != nil {
//	    log.Fatal(err)
//	}
type Server struct {
	// Configuration
	config *Config

	// Network listener
	listener serverListener
	listenFn listenerFactory

	// Active connections
	connections   map[string]*serverConnection
	connectionsMu sync.RWMutex

	// pendingConnections holds accepted raw connections still in the
	// association-negotiation phase (before they are moved into connections).
	// Tracking them lets Close() terminate a peer that stalls before
	// A-ASSOCIATE-RQ completes, closing the connection/goroutine leak window.
	pendingConnections map[string]net.Conn

	// inflightConnections counts accepted connections that have not finished,
	// including ones still negotiating the association. MaxConnections is
	// enforced against this count so a peer cannot exceed the limit by opening
	// many connections that never complete negotiation.
	inflightConnections int

	// rejectSlots bounds concurrent over-limit reject negotiations. Without it a
	// connection flood could spawn unbounded goroutines while each waits for an
	// A-ASSOCIATE-RQ (up to rejectNegotiationTimeout). Nil when MaxConnections is
	// unlimited, in which case the reject path is never taken.
	rejectSlots chan struct{}

	// Service options to apply to each connection
	serviceOptions []service.Option
	optionsMu      sync.RWMutex

	// Server state
	running    bool
	starting   bool
	runningMu  sync.RWMutex
	startDone  chan struct{}
	acceptDone chan struct{}

	// Context for server lifecycle
	ctx    context.Context
	cancel context.CancelFunc

	// Wait group for active connections
	wg sync.WaitGroup
}

type serverListener interface {
	Accept(context.Context) (net.Conn, error)
	Close() error
}

type listenerFactory func(string, string, ...transport.ListenOption) (serverListener, error)

func defaultListenerFactory(network, address string, opts ...transport.ListenOption) (serverListener, error) {
	return transport.Listen(network, address, opts...)
}

// Config contains configuration options for the DICOM server.
type Config struct {
	// EventObserver receives connection, association, and DIMSE lifecycle events.
	EventObserver observability.EventObserver

	// MetricsObserver receives vendor-neutral network metrics.
	MetricsObserver observability.MetricsObserver

	// TranscodeManager selects codecs for C-STORE Dataset transcoding.
	TranscodeManager *transcode.Manager

	// TransferSyntaxRegistry resolves standard and application-defined syntaxes
	// during association negotiation.
	TransferSyntaxRegistry *transfer.Registry

	// SupportedSOPClasses lists the SOP Class UIDs this SCP implements. When
	// non-empty, A-ASSOCIATE negotiation rejects any other abstract syntax with
	// result 3 (abstract-syntax-not-supported) and inbound requests for other
	// SOP Classes are refused with 0x0122. Empty means no restriction.
	SupportedSOPClasses []string

	// Port is the TCP port to listen on
	// Default: 104 (standard DICOM port)
	Port int

	// MaxPDULength is the maximum PDU length to accept
	// Default: 16384 bytes
	MaxPDULength uint32

	// MaxMessageSize bounds the total reassembled size of a single inbound
	// DIMSE message. A peer streaming unlimited fragments for one message
	// cannot exceed this bound. Zero disables the bound.
	// Default: 512 MiB
	MaxMessageSize uint32

	// AsynchronousOperations is the local SCP operation window.
	// A value of zero means unlimited operations in that direction.
	AsynchronousOperations *pdu.AsynchronousOperationsWindow

	// AcceptTimeout is the timeout for accepting new connections
	// Default: no timeout
	AcceptTimeout time.Duration

	// AssociationTimeout is the timeout for association negotiation.
	// It does not apply after the association is established.
	// Default: 10 seconds
	AssociationTimeout time.Duration

	// RequestTimeout is the default response idle timeout for outgoing
	// DIMSE requests initiated by the server-side service.
	// Default: 30 seconds
	RequestTimeout time.Duration

	// TransportReadTimeout limits a single PDU read. It is refreshed by every
	// received PDU, so an association stays open while it is active but an idle
	// or fragment-dribbling peer cannot hold it forever.
	// Default: service.DefaultReadTimeout (5 minutes). Zero disables it.
	TransportReadTimeout time.Duration

	// TransportWriteTimeout limits a single PDU write.
	// Default: 30 seconds
	TransportWriteTimeout time.Duration

	// ImplementationClassUID identifies the implementation
	// Default: association.DefaultImplementationClassUID
	ImplementationClassUID string

	// ImplementationVersionName identifies the implementation version
	// Default: association.DefaultImplementationVersionName
	ImplementationVersionName string

	// MaxConnections limits the number of concurrent connections, counting
	// connections that are still negotiating an association.
	// 0 means no limit
	// Default: 0 (no limit)
	MaxConnections int

	// TLSConfig for secure connections (optional)
	TLSConfig *tls.Config

	// ConvertWrongLengthToUN decodes received data set values whose fixed-width
	// VR byte length is not a whole multiple of the value unit as UN while
	// preserving the raw wire bytes. Command sets are always decoded strictly.
	// Default: true
	ConvertWrongLengthToUN bool
}

// Option is a function that modifies server configuration.
type Option func(*Config)

// WithEventObserver sets the network lifecycle event observer.
func WithEventObserver(observer observability.EventObserver) Option {
	return func(o *Config) { o.EventObserver = observer }
}

// WithMetricsObserver sets the vendor-neutral network metrics observer.
func WithMetricsObserver(observer observability.MetricsObserver) Option {
	return func(o *Config) { o.MetricsObserver = observer }
}

// WithTranscodeManager sets the Manager passed to each network Service.
func WithTranscodeManager(manager *transcode.Manager) Option {
	return func(o *Config) {
		o.TranscodeManager = manager
	}
}

// WithTransferSyntaxRegistry sets the isolated registry used during association negotiation.
func WithTransferSyntaxRegistry(registry *transfer.Registry) Option {
	return func(o *Config) {
		o.TransferSyntaxRegistry = registry
	}
}

// WithSupportedSOPClasses declares the SOP Class UIDs this SCP implements.
// When at least one UID is given, unsupported abstract syntaxes are rejected
// during A-ASSOCIATE negotiation (result 3, PS3.8 9.3.3.2) and inbound requests
// for other SOP Classes are refused with 0x0122. A zero-length list keeps the
// default accept-all behaviour.
func WithSupportedSOPClasses(uids ...string) Option {
	return func(o *Config) {
		o.SupportedSOPClasses = append([]string(nil), uids...)
	}
}

// WithPort sets the listening port.
func WithPort(port int) Option {
	return func(o *Config) {
		o.Port = port
	}
}

// WithMaxPDULength sets the maximum PDU length.
func WithMaxPDULength(length uint32) Option {
	return func(o *Config) {
		o.MaxPDULength = length
	}
}

// WithMaxMessageSize bounds the reassembled size of a single inbound DIMSE
// message. Zero disables the bound.
func WithMaxMessageSize(size uint32) Option {
	return func(o *Config) {
		o.MaxMessageSize = size
	}
}

// WithConvertWrongLengthToUN controls whether received data set values whose
// fixed-width VR byte length is not a whole multiple of the value unit are
// decoded as UN while preserving the raw wire bytes. Command sets are always
// decoded strictly. Default: true.
func WithConvertWrongLengthToUN(convert bool) Option {
	return func(o *Config) {
		o.ConvertWrongLengthToUN = convert
	}
}

// WithAsynchronousOperations sets the local SCP asynchronous operation window.
// A value of zero means unlimited operations in that direction.
func WithAsynchronousOperations(maxInvoked, maxPerformed uint16) Option {
	return func(o *Config) {
		o.AsynchronousOperations = association.NewAsynchronousOperationsWindow(maxInvoked, maxPerformed)
	}
}

// WithAcceptTimeout sets the accept timeout.
func WithAcceptTimeout(timeout time.Duration) Option {
	return func(o *Config) {
		o.AcceptTimeout = timeout
	}
}

// WithAssociationTimeout sets the association timeout.
func WithAssociationTimeout(timeout time.Duration) Option {
	return func(o *Config) {
		o.AssociationTimeout = timeout
	}
}

// WithRequestTimeout sets the default response idle timeout for outgoing
// DIMSE requests initiated by the server-side service.
func WithRequestTimeout(timeout time.Duration) Option {
	return func(o *Config) {
		o.RequestTimeout = timeout
	}
}

// WithTransportReadTimeout sets the timeout for each transport PDU read.
// It does not affect association negotiation or an individual DIMSE request.
// Set it to zero to let an established association remain idle until it is
// released or closed.
func WithTransportReadTimeout(timeout time.Duration) Option {
	return func(o *Config) {
		o.TransportReadTimeout = timeout
	}
}

// WithTransportWriteTimeout sets the timeout for each transport PDU write.
// It does not affect association negotiation or an individual DIMSE request.
func WithTransportWriteTimeout(timeout time.Duration) Option {
	return func(o *Config) {
		o.TransportWriteTimeout = timeout
	}
}

// WithImplementationClassUID sets the implementation class UID.
func WithImplementationClassUID(uid string) Option {
	return func(o *Config) {
		o.ImplementationClassUID = uid
	}
}

// WithImplementationVersionName sets the implementation version name.
func WithImplementationVersionName(name string) Option {
	return func(o *Config) {
		o.ImplementationVersionName = name
	}
}

// WithMaxConnections sets the maximum number of concurrent connections.
func WithMaxConnections(maxConnections int) Option {
	return func(o *Config) {
		o.MaxConnections = maxConnections
	}
}

// WithTLSConfig sets the TLS configuration for secure connections.
func WithTLSConfig(tlsConfig *tls.Config) Option {
	return func(o *Config) {
		o.TLSConfig = tlsConfig
	}
}

// defaultServerConfig returns the default server configuration.
func defaultServerConfig() *Config {
	manager, err := transcode.NewManager(codec.GlobalRegistry())
	if err != nil {
		panic(fmt.Sprintf("create default transcode manager: %v", err))
	}
	return &Config{
		Port:                      104,
		MaxPDULength:              16384,
		MaxMessageSize:            512 << 20,
		ConvertWrongLengthToUN:    true,
		AsynchronousOperations:    association.NewAsynchronousOperationsWindow(1, 1),
		AcceptTimeout:             0, // No timeout
		AssociationTimeout:        10 * time.Second,
		RequestTimeout:            30 * time.Second,
		TransportReadTimeout:      service.DefaultReadTimeout,
		TransportWriteTimeout:     30 * time.Second,
		ImplementationClassUID:    association.DefaultImplementationClassUID,
		ImplementationVersionName: association.DefaultImplementationVersionName,
		MaxConnections:            0, // No limit
		TLSConfig:                 nil,
		TranscodeManager:          manager,
		TransferSyntaxRegistry:    transfer.NewRegistry(),
	}
}

// New creates a new DICOM server with the specified options.
func New(opts ...Option) *Server {
	config := defaultServerConfig()
	for _, opt := range opts {
		opt(config)
	}

	srv := &Server{
		config:             config,
		connections:        make(map[string]*serverConnection),
		pendingConnections: make(map[string]net.Conn),
		serviceOptions:     make([]service.Option, 0),
		listenFn:           defaultListenerFactory,
	}
	if config.MaxConnections > 0 {
		srv.rejectSlots = make(chan struct{}, config.MaxConnections)
	}
	return srv
}

// serverConnection represents an active client connection.
type serverConnection struct {
	conn    net.Conn
	service *service.Service
	assoc   *association.Association
	id      string
}

// GetConfig returns the server configuration.
func (s *Server) GetConfig() *Config {
	return s.config
}

// SetCEchoHandler sets the C-ECHO request handler.
func (s *Server) SetCEchoHandler(handler func(context.Context, *dimse.CEchoRequest) (*dimse.CEchoResponse, error)) {
	s.optionsMu.Lock()
	defer s.optionsMu.Unlock()
	s.serviceOptions = append(s.serviceOptions, service.WithCEchoHandler(handler))
}

// SetCStoreHandler sets the C-STORE request handler.
func (s *Server) SetCStoreHandler(handler func(context.Context, *dimse.CStoreRequest) (*dimse.CStoreResponse, error)) {
	s.optionsMu.Lock()
	defer s.optionsMu.Unlock()
	s.serviceOptions = append(s.serviceOptions, service.WithCStoreHandler(handler))
}

// SetCFindHandler sets a C-FIND handler that sends results as they become available.
func (s *Server) SetCFindHandler(handler func(context.Context, service.CFindOperation) error) {
	s.optionsMu.Lock()
	defer s.optionsMu.Unlock()
	s.serviceOptions = append(s.serviceOptions, service.WithCFindHandler(handler))
}

// SetCMoveHandler sets the C-MOVE handler via a CMoveOperation interface.
// The handler calls op.SendPending after each sub-operation and finishes with
// op.SendSuccess(), op.SendWarning(), or op.SendFailure(code).
func (s *Server) SetCMoveHandler(handler func(ctx context.Context, op service.CMoveOperation) error) {
	s.optionsMu.Lock()
	defer s.optionsMu.Unlock()
	s.serviceOptions = append(s.serviceOptions, service.WithCMoveHandler(handler))
}

// SetCGetHandler sets the C-GET handler via a CGetOperation interface.
// The handler calls op.SendCStore for each file, op.SendPending after each result,
// and finishes with op.SendSuccess(), op.SendWarning(), or op.SendFailure(code).
func (s *Server) SetCGetHandler(handler func(ctx context.Context, op service.CGetOperation) error) {
	s.optionsMu.Lock()
	defer s.optionsMu.Unlock()
	s.serviceOptions = append(s.serviceOptions, service.WithCGetHandler(handler))
}

// SetAssociationNegotiator sets the association negotiator for this server.
// The negotiator controls which associations are accepted.
func (s *Server) SetAssociationNegotiator(negotiator service.AssociationNegotiator) {
	s.optionsMu.Lock()
	defer s.optionsMu.Unlock()
	// Append new option (later options override earlier ones in Service.NewService)
	s.serviceOptions = append(s.serviceOptions, service.WithAssociationNegotiator(negotiator))
}

// SetAssociationReleaseHandler sets the association release handler for this server.
func (s *Server) SetAssociationReleaseHandler(handler service.AssociationReleaseHandler) {
	s.optionsMu.Lock()
	defer s.optionsMu.Unlock()
	s.serviceOptions = append(s.serviceOptions, service.WithAssociationReleaseHandler(handler))
}

// SetConnectionLifecycleHandler sets the connection lifecycle handler for this server.
func (s *Server) SetConnectionLifecycleHandler(handler service.ConnectionLifecycleHandler) {
	s.optionsMu.Lock()
	defer s.optionsMu.Unlock()
	s.serviceOptions = append(s.serviceOptions, service.WithConnectionLifecycleHandler(handler))
}

// SetAssociationNegotiatorFunc is a convenience method that accepts a function and wraps it
// as an AssociationNegotiator. This allows using a simple function instead of implementing the interface.
//
// Example:
//
//	server.SetAssociationNegotiatorFunc(func(ctx context.Context, assoc *association.Association, responder service.AssociationResponder) error {
//	    // Validate and negotiate
//	    for _, pc := range assoc.PresentationContexts {
//	        if len(pc.ProposedTransferSyntaxes) > 0 {
//	            pc.Accept(pc.ProposedTransferSyntaxes[0])
//	        }
//	    }
//	    return responder.SendAccept(ctx, assoc)
//	})
func (s *Server) SetAssociationNegotiatorFunc(fn func(context.Context, *association.Association, service.AssociationResponder) error) {
	s.SetAssociationNegotiator(service.FuncAssociationNegotiator(fn))
}

// SetAssociationReleaseHandlerFunc is a convenience method that accepts a function and wraps it
// as an AssociationReleaseHandler.
//
// Example:
//
//	server.SetAssociationReleaseHandlerFunc(func(ctx context.Context) error {
//	    // Perform cleanup
//	    return nil // Accept release
//	})
func (s *Server) SetAssociationReleaseHandlerFunc(fn func(context.Context) error) {
	s.SetAssociationReleaseHandler(service.FuncAssociationReleaseHandler(fn))
}

// SetConnectionLifecycleHandlerFuncs is a convenience method that accepts individual functions
// for connection lifecycle events.
//
// Example:
//
//	server.SetConnectionLifecycleHandlerFuncs(
//	    func(ctx context.Context, source, reason byte) {
//	        log.Printf("Aborted: source=%d, reason=%d", source, reason)
//	    },
//	    func(ctx context.Context, err error) {
//	        log.Printf("Closed: %v", err)
//	    },
//	)
func (s *Server) SetConnectionLifecycleHandlerFuncs(onAbort func(context.Context, byte, byte), onConnectionClosed func(context.Context, error)) {
	handler := &service.ConnectionLifecycleHandlerFuncs{
		OnAbortFunc:            onAbort,
		OnConnectionClosedFunc: onConnectionClosed,
	}
	s.SetConnectionLifecycleHandler(handler)
}

// IsRunning returns true if the server is running.
func (s *Server) IsRunning() bool {
	s.runningMu.RLock()
	defer s.runningMu.RUnlock()
	return s.running
}

// ActiveConnections returns the number of active connections.
func (s *Server) ActiveConnections() int {
	s.connectionsMu.RLock()
	defer s.connectionsMu.RUnlock()
	return len(s.connections)
}

// acquireConnectionSlot reserves a connection slot when MaxConnections is set.
// It reports false when the limit is already reached.
func (s *Server) acquireConnectionSlot() bool {
	s.connectionsMu.Lock()
	defer s.connectionsMu.Unlock()
	if s.config.MaxConnections > 0 && s.inflightConnections >= s.config.MaxConnections {
		return false
	}
	s.inflightConnections++
	return true
}

// releaseConnectionSlot returns a slot reserved by acquireConnectionSlot.
func (s *Server) releaseConnectionSlot() {
	s.connectionsMu.Lock()
	if s.inflightConnections > 0 {
		s.inflightConnections--
	}
	s.connectionsMu.Unlock()
}

// tryAcquireRejectSlot reserves one of the bounded over-limit reject
// negotiations. It reports false when that bound is reached, in which case the
// caller must drop the new connection instead of spawning another goroutine.
func (s *Server) tryAcquireRejectSlot() bool {
	if s.rejectSlots == nil {
		return false
	}
	select {
	case s.rejectSlots <- struct{}{}:
		return true
	default:
		return false
	}
}

// releaseRejectSlot returns a slot reserved by tryAcquireRejectSlot.
func (s *Server) releaseRejectSlot() {
	<-s.rejectSlots
}

// connectionLimitReached reports whether MaxConnections currently applies.
func (s *Server) connectionLimitReached() bool {
	s.connectionsMu.RLock()
	defer s.connectionsMu.RUnlock()
	return s.config.MaxConnections > 0 && s.inflightConnections >= s.config.MaxConnections
}

// buildUserInformation builds the UserInformation structure for A-ASSOCIATE-AC.
func (s *Server) buildUserInformation() *pdu.UserInformation {
	return &pdu.UserInformation{
		MaximumLength:             s.config.MaxPDULength,
		ImplementationClassUID:    s.config.ImplementationClassUID,
		ImplementationVersionName: s.config.ImplementationVersionName,
	}
}

// ListenAndServe starts the server and blocks until it's stopped or an error occurs.
func (s *Server) ListenAndServe(ctx context.Context) error {
	s.runningMu.Lock()
	if s.running || s.starting {
		s.runningMu.Unlock()
		return fmt.Errorf("server is already running")
	}
	startDone := make(chan struct{})
	s.starting = true
	s.startDone = startDone
	s.runningMu.Unlock()

	runCtx, cancel := context.WithCancel(ctx)
	address := fmt.Sprintf(":%d", s.config.Port)
	listenOptions := make([]transport.ListenOption, 0, 1)
	if s.config.TLSConfig != nil {
		listenOptions = append(listenOptions, transport.WithListenTLSConfig(s.config.TLSConfig))
	}
	listenFn := s.listenFn
	if listenFn == nil {
		listenFn = defaultListenerFactory
	}
	listener, err := listenFn("tcp", address, listenOptions...)
	if err != nil {
		cancel()
		s.runningMu.Lock()
		if s.startDone == startDone {
			s.starting = false
			s.startDone = nil
			close(startDone)
		}
		s.runningMu.Unlock()
		s.emitServerError(runCtx, "listener_failed", err)
		return fmt.Errorf("failed to start listener: %w", err)
	}
	acceptDone := make(chan struct{})
	s.runningMu.Lock()
	s.ctx = runCtx
	s.cancel = cancel
	s.listener = listener
	s.acceptDone = acceptDone
	s.running = true
	s.starting = false
	s.startDone = nil
	close(startDone)
	s.runningMu.Unlock()

	err = s.acceptLoop(runCtx, listener)
	close(acceptDone)
	s.wg.Wait()
	_ = listener.Close()
	cancel()

	s.runningMu.Lock()
	if s.acceptDone == acceptDone {
		s.running = false
		s.ctx = nil
		s.cancel = nil
		s.listener = nil
		s.acceptDone = nil
	}
	s.runningMu.Unlock()
	// A stop driven by context cancellation (Shutdown or the caller's ctx) is a
	// normal shutdown, not a failure: return nil so callers using
	// "if err := ListenAndServe(); err != nil { log.Fatal }" do not treat an
	// orderly stop as an error.
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

// Accept-loop backoff bounds. A persistent accept error (for example the
// listener out of file descriptors) must not spin the loop at full speed.
const (
	initialAcceptBackoff = 5 * time.Millisecond
	maxAcceptBackoff     = time.Second
)

func (s *Server) acceptLoop(ctx context.Context, listener serverListener) error {
	backoff := time.Duration(0)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		acceptCtx, cancelAccept := s.acceptContext(ctx)
		conn, err := listener.Accept(acceptCtx)
		cancelAccept()
		if err != nil {
			select {
			case <-ctx.Done():
				return ctx.Err()
			default:
			}
			// A per-accept timeout is a polling deadline, not a listener
			// failure: loop again without reporting an error or backing off.
			if errors.Is(err, context.DeadlineExceeded) {
				continue
			}
			s.emitServerError(ctx, "accept_failed", err)
			if backoff == 0 {
				backoff = initialAcceptBackoff
			} else {
				backoff *= 2
				if backoff > maxAcceptBackoff {
					backoff = maxAcceptBackoff
				}
			}
			if !waitAcceptBackoff(ctx, backoff) {
				return ctx.Err()
			}
			continue
		}
		backoff = 0
		if err := ctx.Err(); err != nil {
			_ = conn.Close()
			return err
		}

		// Always accept and serve. handleConnection reserves a slot when one is
		// available; over-limit connections are accepted, read their
		// A-ASSOCIATE-RQ, rejected with A-ASSOCIATE-RJ, and never registered.
		s.wg.Add(1)
		go s.handleConnection(conn)
	}
}

// waitAcceptBackoff sleeps for delay or until ctx is cancelled. It reports
// false when the context ended.
func waitAcceptBackoff(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (s *Server) acceptContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if s.config.AcceptTimeout <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, s.config.AcceptTimeout)
}

func (s *Server) associationContext() (context.Context, context.CancelFunc) {
	if s.config.AssociationTimeout <= 0 {
		return s.ctx, func() {}
	}
	return context.WithTimeout(s.ctx, s.config.AssociationTimeout)
}

// rejectNegotiationContext bounds how long an over-limit connection may wait for
// its A-ASSOCIATE-RQ: min(AssociationTimeout when enabled, rejectNegotiationTimeout).
func (s *Server) rejectNegotiationContext(parent context.Context) (context.Context, context.CancelFunc) {
	timeout := rejectNegotiationTimeout
	if configured := s.config.AssociationTimeout; configured > 0 && configured < timeout {
		timeout = configured
	}
	return context.WithTimeout(parent, timeout)
}

// Shutdown gracefully shuts down the server.
//
// It stops accepting new connections and waits for established associations to
// finish on their own; it does not send A-RELEASE or abort active associations.
// When the context expires, call Close to terminate them.
func (s *Server) Shutdown(ctx context.Context) error {
	if err := s.waitForStartup(ctx); err != nil {
		return err
	}
	acceptDone, stopErr := s.stopAccepting()
	if stopErr != nil {
		return stopErr
	}
	if acceptDone != nil {
		select {
		case <-acceptDone:
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	// Connections still negotiating (including over-limit rejects) are not
	// established associations and their reads are not interruptible by the
	// context alone; close them so Shutdown does not wait for the negotiation
	// bound of a silent peer.
	s.closePendingConnections()

	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Server) waitForStartup(ctx context.Context) error {
	for {
		s.runningMu.RLock()
		starting := s.starting
		startDone := s.startDone
		s.runningMu.RUnlock()
		if !starting || startDone == nil {
			return nil
		}
		select {
		case <-startDone:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// Close immediately closes the listener and all active inbound connections.
// It does not send an A-RELEASE-RQ or wait for active handlers to return.
// Close may be called after Shutdown returns because its context expired.
func (s *Server) Close() error {
	var errs []error
	if _, err := s.stopAccepting(); err != nil {
		errs = append(errs, err)
	}

	s.connectionsMu.RLock()
	connections := make([]*serverConnection, 0, len(s.connections))
	for _, connection := range s.connections {
		connections = append(connections, connection)
	}
	pending := make([]net.Conn, 0, len(s.pendingConnections))
	for _, conn := range s.pendingConnections {
		pending = append(pending, conn)
	}
	s.connectionsMu.RUnlock()

	for _, connection := range connections {
		if err := connection.conn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			errs = append(errs, err)
		}
	}
	// Also terminate connections still negotiating the association so a peer
	// that never sends A-ASSOCIATE-RQ cannot keep a goroutine (and slot) alive.
	for _, conn := range pending {
		if err := conn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}

func (s *Server) stopAccepting() (<-chan struct{}, error) {
	s.runningMu.RLock()
	if !s.running {
		s.runningMu.RUnlock()
		return nil, nil
	}
	cancel := s.cancel
	listener := s.listener
	acceptDone := s.acceptDone
	s.runningMu.RUnlock()

	if cancel != nil {
		cancel()
	}
	if listener == nil {
		return acceptDone, nil
	}
	if err := listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		return acceptDone, err
	}
	return acceptDone, nil
}

// rejectNegotiationTimeout bounds a connection rejected because MaxConnections
// is exhausted while it waits for its A-ASSOCIATE-RQ. Accepted connections keep
// using AssociationTimeout, which may be disabled; a rejected, silent peer must
// never be able to pin a goroutine indefinitely. It is a variable so tests can
// shorten the rejection bound without shrinking the accepted path's timeout.
var rejectNegotiationTimeout = 30 * time.Second

// connectionLimitNegotiator rejects an A-ASSOCIATE-RQ because the server-wide
// connection limit has been reached. It is installed after the caller's
// negotiator so the rejection wins.
//
// PS3.8 Table 9-21 places local-limit-exceeded under result=rejected-transient,
// source=service-provider-presentation, reason=local-limit-exceeded (2, 3, 2).
type connectionLimitNegotiator struct{}

func (connectionLimitNegotiator) OnAssociationRequest(
	ctx context.Context,
	_ *association.Association,
	responder service.AssociationResponder,
) error {
	return responder.SendReject(
		ctx,
		pdu.ResultRejectedTransient,
		pdu.SourceServiceProviderPresentation,
		pdu.ReasonServiceProviderPresentationLocalLimitExceeded,
	)
}

// handleConnection handles a single client connection. It reserves a
// MaxConnections slot before negotiating so connections that never complete
// negotiation still count against the limit; when no slot is available the
// connection is accepted but rejected with A-ASSOCIATE-RJ after its request is
// read, and it never becomes an active connection.
func (s *Server) handleConnection(conn net.Conn) {
	slotReserved := s.acquireConnectionSlot()
	if !slotReserved {
		// MaxConnections is exhausted: reject the association with an RJ, but
		// bound how many reject negotiations run at once so a connection flood
		// cannot spawn unbounded goroutines. Beyond the bound the connection is
		// dropped without reading its A-ASSOCIATE-RQ.
		if !s.tryAcquireRejectSlot() {
			_ = conn.Close()
			s.wg.Done()
			return
		}
		defer s.releaseRejectSlot()
	}
	s.serveConnection(conn, slotReserved)
}

func (s *Server) serveConnection(conn net.Conn, slotReserved bool) {
	defer s.wg.Done()
	if slotReserved {
		defer s.releaseConnectionSlot()
	}
	defer func() { _ = conn.Close() }()

	// Create connection ID
	connID := conn.RemoteAddr().String()
	observationConnectionID := observability.NewConnectionID()

	// Track the raw connection during the association-negotiation phase so that
	// Close() can terminate a peer that stalls before A-ASSOCIATE-RQ completes.
	s.trackPendingConnection(connID, conn)
	defer s.untrackPendingConnection(connID)
	if s.ctx != nil && s.ctx.Err() != nil {
		// Shutdown started while this connection was still being set up; do not
		// add a new negotiation wait after pending connections were closed.
		return
	}

	// Build service options from server configuration.
	svcOpts := s.serviceOptionsForConnection(observationConnectionID)

	// Add all configured service options (handlers, callbacks, etc.)
	s.optionsMu.RLock()
	svcOpts = append(svcOpts, s.serviceOptions...)
	s.optionsMu.RUnlock()

	if !slotReserved {
		// Appended last so it overrides any user negotiator: the request is
		// still read (the peer gets a timely, conformant rejection instead of
		// a hung TCP connection) but the association is never accepted.
		svcOpts = append(svcOpts, service.WithAssociationNegotiator(connectionLimitNegotiator{}))
	}

	// Create service with all options
	svc := service.NewService(conn, nil, svcOpts...)
	// The service emitted its opened event in NewService. Close it on every exit
	// path (including a rejected association, where it was never started) so the
	// closed event is always emitted and user lifecycle callbacks see a balanced
	// pair. Close is idempotent, so the accepted path's own shutdown is unaffected.
	defer func() { _ = svc.Close() }()

	// Receive A-ASSOCIATE-RQ and handle negotiation
	// The service will call the AssociationNegotiator callback (if set by user), which will:
	// - Validate the association (AE titles, presentation contexts, etc.)
	// - Send A-ASSOCIATE-AC or A-ASSOCIATE-RJ
	// - Set the association on the service if accepted
	// If no negotiator is set, the service uses DefaultAssociationNegotiator which accepts
	// all presentation contexts with their first proposed transfer syntax.
	// Accepted connections are limited by AssociationTimeout; 0 means no limit.
	// A connection that will be rejected because MaxConnections is exhausted is
	// additionally bounded so a silent peer cannot hold the reject goroutine
	// forever when AssociationTimeout is disabled.
	var assocCtx context.Context
	var assocCancel context.CancelFunc
	if slotReserved {
		assocCtx, assocCancel = s.associationContext()
	} else {
		assocCtx, assocCancel = s.rejectNegotiationContext(s.ctx)
	}
	defer assocCancel()

	_, err := svc.ReceiveAssociationRequest(assocCtx)
	if err != nil {
		// Association was rejected or failed. Rejections already sent an
		// A-ASSOCIATE-RJ; anything else (including a failed TLS handshake,
		// which now happens on the first read) is reported as a server error
		// instead of silently closing the connection.
		if !errors.Is(err, service.ErrAssociationRejected) {
			s.emitServerError(s.ctx, "association_failed", err)
		}
		return
	}

	// Get the negotiated association from the service
	// (it was set by the responder.SendAccept call in the negotiator)
	assoc := svc.GetAssociation()
	if assoc == nil || !slotReserved {
		// The reject negotiator must never accept, so a nil association (or a
		// stray acceptance without a slot) is never registered as active.
		return
	}

	// Register connection
	serverConn := &serverConnection{
		conn:    conn,
		service: svc,
		assoc:   assoc,
		id:      connID,
	}

	s.connectionsMu.Lock()
	if s.ctx != nil && s.ctx.Err() != nil {
		s.connectionsMu.Unlock()
		return
	}
	s.connections[connID] = serverConn
	delete(s.pendingConnections, connID)
	s.connectionsMu.Unlock()

	defer func() {
		s.connectionsMu.Lock()
		delete(s.connections, connID)
		s.connectionsMu.Unlock()
	}()

	// Start service loops
	if err := svc.Start(); err != nil {
		s.emitServerError(s.ctx, "service_start_failed", err)
		_ = svc.Close()
		return
	}

	// Wait for service to finish
	// The service will handle incoming DIMSE requests automatically
	// and call the registered handlers
	<-svc.Context().Done()
}

// closePendingConnections terminates raw connections still in the association
// negotiation phase. They are not established associations and have no graceful
// release path, so shutdown and Close can drop them immediately.
func (s *Server) closePendingConnections() {
	s.connectionsMu.RLock()
	pending := make([]net.Conn, 0, len(s.pendingConnections))
	for _, conn := range s.pendingConnections {
		pending = append(pending, conn)
	}
	s.connectionsMu.RUnlock()
	for _, conn := range pending {
		_ = conn.Close()
	}
}

// trackPendingConnection records a raw connection that is still negotiating the
// association so Close() can terminate it.
func (s *Server) trackPendingConnection(id string, conn net.Conn) {
	s.connectionsMu.Lock()
	s.pendingConnections[id] = conn
	s.connectionsMu.Unlock()
}

// untrackPendingConnection forgets a pending connection id.
func (s *Server) untrackPendingConnection(id string) {
	s.connectionsMu.Lock()
	delete(s.pendingConnections, id)
	s.connectionsMu.Unlock()
}

// serviceSettings maps the server configuration onto the connection-level
// settings every Service accepts.
func (s *Server) serviceSettings() service.Settings {
	return service.Settings{
		EventObserver:                 s.config.EventObserver,
		MetricsObserver:               s.config.MetricsObserver,
		TranscodeManager:              s.config.TranscodeManager,
		TransferSyntaxRegistry:        s.config.TransferSyntaxRegistry,
		ImplementationClassUID:        s.config.ImplementationClassUID,
		ImplementationVersionName:     s.config.ImplementationVersionName,
		MaxPDULength:                  s.config.MaxPDULength,
		MaxMessageSize:                s.config.MaxMessageSize,
		DisableConvertWrongLengthToUN: !s.config.ConvertWrongLengthToUN,
		RequestTimeout:                s.config.RequestTimeout,
		ReadTimeout:                   s.config.TransportReadTimeout,
		WriteTimeout:                  s.config.TransportWriteTimeout,
		SupportedSOPClasses:           s.config.SupportedSOPClasses,
		AsynchronousOperations:        s.config.AsynchronousOperations,
	}
}

func (s *Server) serviceOptionsForConnection(connectionID observability.ConnectionID) []service.Option {
	settings := s.serviceSettings()
	settings.ConnectionID = connectionID
	return settings.Options()
}
