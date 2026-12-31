// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

// Package client provides a DICOM SCU (Service Class User) client implementation.
// It supports association negotiation, DIMSE operations, and graceful release.
package client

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
	"github.com/cocosip/go-dicom/pkg/dicom/uid"
	"github.com/cocosip/go-dicom/pkg/imaging/transcode"
	"github.com/cocosip/go-dicom/pkg/network/association"
	"github.com/cocosip/go-dicom/pkg/network/dimse"
	"github.com/cocosip/go-dicom/pkg/network/observability"
	"github.com/cocosip/go-dicom/pkg/network/pdu"
	"github.com/cocosip/go-dicom/pkg/network/service"
	"github.com/cocosip/go-dicom/pkg/network/transport"
)

// Client represents a DICOM SCU (Service Class User) client.
// It provides a high-level API for connecting to DICOM servers
// and performing DIMSE operations.
//
// Example usage:
//
//	client := client.New(client.WithCallingAE("MY_SCU"))
//	client.AddPresentationContext("1.2.840.10008.1.1", // Verification SOP Class
//	    transfer.ImplicitVRLittleEndian.UID)
//
//	if err := client.Connect(ctx, "192.168.1.100", 104); err != nil {
//	    return err
//	}
//	defer client.Close()
//
//	if err := client.CEcho(ctx); err != nil {
//	    return err
//	}
type Client struct {
	connectionID observability.ConnectionID

	// Network connection
	conn net.Conn

	// Service layer
	service *service.Service

	// Association information
	assoc *association.Association

	// Configuration options
	config *Config

	// Presentation contexts to negotiate
	presentationContexts []*pdu.PresentationContextRQ

	// Connection state. All fields below are protected by mu.
	mu             sync.Mutex
	connected      bool
	state          clientState
	connectCancel  context.CancelFunc
	transitionDone chan struct{}
}

type clientState uint8

const (
	clientDisconnected clientState = iota
	clientConnecting
	clientConnected
	clientClosing
)

// Config contains configuration options for the DICOM client.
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

	// CallingAE is the AE Title of this client (SCU)
	CallingAE string

	// CalledAE is the AE Title of the remote server (SCP)
	CalledAE string

	// MaxPDULength is the maximum PDU length this client advertises it can
	// receive (0 = unlimited). It is a per-direction limit (PS3.7 D.3.3.1); the
	// peer advertises its own receive limit independently.
	// Default: 16384 bytes
	MaxPDULength uint32

	// MaxMessageSize bounds the total reassembled size of a single inbound
	// DIMSE message. Zero disables the bound.
	// Default: 512 MiB
	MaxMessageSize uint32

	// ConnectTimeout is the timeout for TCP connection
	// Default: 10 seconds
	ConnectTimeout time.Duration

	// RequestTimeout is the default timeout for DIMSE requests
	// Default: 30 seconds
	RequestTimeout time.Duration

	// TransportReadTimeout limits a single PDU read. It is refreshed by every
	// received PDU, so an association stays open while it is active but an idle
	// or fragment-dribbling peer cannot hold it forever.
	// Default: service.DefaultReadTimeout (5 minutes). Zero disables it.
	TransportReadTimeout time.Duration

	// TransportWriteTimeout limits a single PDU write.
	// Default: 30 seconds.
	TransportWriteTimeout time.Duration

	// AssociationTimeout is the timeout for association negotiation
	// Default: 10 seconds
	AssociationTimeout time.Duration

	// TLSConfig enables TLS when non-nil. The configuration is caller-owned
	// and is cloned by the transport layer before use.
	// Default: nil (plain TCP)
	TLSConfig *tls.Config

	// ImplementationClassUID identifies the implementation
	// Default: association.DefaultImplementationClassUID
	ImplementationClassUID string

	// ImplementationVersionName identifies the implementation version
	// Default: association.DefaultImplementationVersionName
	ImplementationVersionName string

	// CStoreHandler handles incoming C-STORE requests on this connection.
	// Required for C-GET: the SCP sends C-STORE sub-operations back over the
	// same association, so this handler must be set to receive the images.
	CStoreHandler func(context.Context, *dimse.CStoreRequest) (*dimse.CStoreResponse, error)

	// AsynchronousOperations requests the DIMSE asynchronous operations window.
	AsynchronousOperations *pdu.AsynchronousOperationsWindow

	// RoleSelections requests SCU/SCP roles by SOP Class UID.
	RoleSelections []*pdu.SCPSCURoleSelection

	// ExtendedNegotiations contains requested SOP Class application information
	// and optional SOP Class Common Extended Negotiation values.
	ExtendedNegotiations []*association.ExtendedNegotiation

	// UserIdentity contains the optional association user identity request.
	UserIdentity *association.UserIdentity

	// RequireSuccessfulUserIdentityNegotiation rejects an association when a
	// requested positive user identity response is omitted.
	RequireSuccessfulUserIdentityNegotiation bool

	// ConvertWrongLengthToUN decodes received data set values whose fixed-width
	// VR byte length is not a whole multiple of the value unit as UN while
	// preserving the raw wire bytes. Command sets are always decoded strictly.
	// Default: true
	ConvertWrongLengthToUN bool
}

// Option is a function that modifies client configuration.
type Option func(*Config)

var (
	// ErrTooManyPresentationContexts reports an attempt to configure more than
	// the 128 presentation contexts permitted in one DICOM association.
	ErrTooManyPresentationContexts = pdu.ErrTooManyPresentationContexts
	// ErrInvalidPresentationContext reports a context with no abstract syntax
	// or no usable transfer syntax.
	ErrInvalidPresentationContext = pdu.ErrInvalidPresentationContext
	// ErrClientConnecting indicates that an association attempt is already in progress.
	ErrClientConnecting = errors.New("client is connecting")
	// ErrClientConnected indicates that the client already owns an established association.
	ErrClientConnected = errors.New("client is already connected")
	// ErrClientClosing indicates that the client is releasing or cancelling an association.
	ErrClientClosing = errors.New("client is closing")
	// ErrClientNotConnected indicates that no usable association is established.
	ErrClientNotConnected = errors.New("client not connected")
	// ErrNoAcceptedPresentationContext reports a well-formed A-ASSOCIATE-AC
	// (PS3.8 Table 9-17) that rejected every proposed presentation context.
	// The association is established but unusable, so Connect releases it
	// normally and returns this error.
	ErrNoAcceptedPresentationContext = errors.New("no presentation context was accepted")
)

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

// WithCallingAE sets the calling AE title.
func WithCallingAE(ae string) Option {
	return func(o *Config) {
		o.CallingAE = ae
	}
}

// WithCalledAE sets the called AE title.
func WithCalledAE(ae string) Option {
	return func(o *Config) {
		o.CalledAE = ae
	}
}

// WithMaxPDULength sets the maximum PDU length this client advertises it can
// receive (PS3.7 D.3.3.1 per-direction limit). Default: 16384 bytes; 0 means
// unlimited.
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

// WithConnectTimeout sets the connection timeout.
func WithConnectTimeout(timeout time.Duration) Option {
	return func(o *Config) {
		o.ConnectTimeout = timeout
	}
}

// WithRequestTimeout sets the request timeout.
func WithRequestTimeout(timeout time.Duration) Option {
	return func(o *Config) {
		o.RequestTimeout = timeout
	}
}

// WithTransportReadTimeout sets the timeout for each transport PDU read.
// It does not affect the lifetime of an individual DIMSE request.
// Set it to zero to let an established association remain idle until it is
// released or closed.
func WithTransportReadTimeout(timeout time.Duration) Option {
	return func(o *Config) {
		o.TransportReadTimeout = timeout
	}
}

// WithTransportWriteTimeout sets the timeout for each transport PDU write.
// It does not affect the lifetime of an individual DIMSE request.
func WithTransportWriteTimeout(timeout time.Duration) Option {
	return func(o *Config) {
		o.TransportWriteTimeout = timeout
	}
}

// WithAssociationTimeout sets the association timeout.
func WithAssociationTimeout(timeout time.Duration) Option {
	return func(o *Config) {
		o.AssociationTimeout = timeout
	}
}

// WithTLSConfig sets the TLS configuration for secure connections.
// A nil configuration keeps plain TCP as the default.
func WithTLSConfig(tlsConfig *tls.Config) Option {
	return func(o *Config) {
		o.TLSConfig = tlsConfig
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

// WithCStoreHandler sets a handler for incoming C-STORE requests on the client connection.
// This is required for C-GET operations: the SCP sends C-STORE sub-operations back
// over the same association, and without this handler the images are silently accepted
// but discarded.
func WithCStoreHandler(handler func(context.Context, *dimse.CStoreRequest) (*dimse.CStoreResponse, error)) Option {
	return func(o *Config) {
		o.CStoreHandler = handler
	}
}

// WithAsynchronousOperations requests an asynchronous operations window.
// A value of zero means unlimited operations in that direction.
func WithAsynchronousOperations(maxInvoked, maxPerformed uint16) Option {
	return func(o *Config) {
		o.AsynchronousOperations = association.NewAsynchronousOperationsWindow(maxInvoked, maxPerformed)
	}
}

// WithRoleSelection adds or replaces the requested roles for a SOP Class UID.
// The last explicit selection wins; a conflicting SCU/SCP selection for the
// same UID emits a structured non-PHI warning through pkg/logging. Repeating
// the same flags does not warn.
func WithRoleSelection(selection *pdu.SCPSCURoleSelection) Option {
	return func(o *Config) {
		updated, previous := upsertRoleSelection(o.RoleSelections, selection)
		o.RoleSelections = updated
		if previous != nil {
			warnRoleSelectionConflict(previous, selection, "WithRoleSelection")
		}
	}
}

// WithExtendedNegotiation adds or merges negotiation values for a SOP Class UID.
func WithExtendedNegotiation(negotiation *association.ExtendedNegotiation) Option {
	return func(o *Config) {
		o.ExtendedNegotiations = upsertExtendedNegotiation(o.ExtendedNegotiations, negotiation)
	}
}

// WithUserIdentity configures association user identity negotiation.
func WithUserIdentity(identity *association.UserIdentity) Option {
	return func(o *Config) {
		o.UserIdentity = identity.Clone()
	}
}

// WithRequireSuccessfulUserIdentityNegotiation controls whether an omitted
// positive identity response rejects association establishment.
func WithRequireSuccessfulUserIdentityNegotiation(require bool) Option {
	return func(o *Config) {
		o.RequireSuccessfulUserIdentityNegotiation = require
	}
}

// defaultClientConfig returns the default client configuration.
func defaultClientConfig() *Config {
	manager, err := transcode.NewManager(codec.GlobalRegistry())
	if err != nil {
		panic(fmt.Sprintf("create default transcode manager: %v", err))
	}
	return &Config{
		CallingAE:                                "GO_DICOM_SCU",
		CalledAE:                                 "ANY_SCP",
		MaxPDULength:                             16384,
		MaxMessageSize:                           512 << 20,
		ConvertWrongLengthToUN:                   true,
		ConnectTimeout:                           10 * time.Second,
		RequestTimeout:                           30 * time.Second,
		TransportWriteTimeout:                    30 * time.Second,
		TransportReadTimeout:                     service.DefaultReadTimeout,
		AssociationTimeout:                       10 * time.Second,
		ImplementationClassUID:                   association.DefaultImplementationClassUID,
		ImplementationVersionName:                association.DefaultImplementationVersionName,
		AsynchronousOperations:                   association.NewAsynchronousOperationsWindow(1, 1),
		RoleSelections:                           make([]*pdu.SCPSCURoleSelection, 0),
		ExtendedNegotiations:                     make([]*association.ExtendedNegotiation, 0),
		RequireSuccessfulUserIdentityNegotiation: true,
		TranscodeManager:                         manager,
		TransferSyntaxRegistry:                   transfer.NewRegistry(),
	}
}

// New creates a new DICOM client with the specified options.
func New(opts ...Option) *Client {
	config := defaultClientConfig()
	for _, opt := range opts {
		opt(config)
	}

	return &Client{
		config:               config,
		presentationContexts: make([]*pdu.PresentationContextRQ, 0),
	}
}

// AddPresentationContext adds a presentation context to be negotiated
// during association.
//
// Parameters:
//   - abstractSyntax: The SOP Class UID (e.g., "1.2.840.10008.1.1" for Verification)
//   - transferSyntaxes: List of transfer syntax UIDs to propose
//
// The presentation context ID will be automatically assigned (odd numbers: 1, 3, 5, ...).
func (c *Client) AddPresentationContext(abstractSyntax string, transferSyntaxes ...string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.addPresentationContextLocked(abstractSyntax, transferSyntaxes...)
}

func (c *Client) addPresentationContextLocked(abstractSyntax string, transferSyntaxes ...string) error {
	if err := c.configurationStateErrorLocked(); err != nil {
		return err
	}

	if len(c.presentationContexts) >= 128 {
		return fmt.Errorf("%w: got %d, maximum is 128", ErrTooManyPresentationContexts, len(c.presentationContexts)+1)
	}
	if abstractSyntax == "" {
		return fmt.Errorf("%w: abstract syntax is empty", ErrInvalidPresentationContext)
	}
	if len(transferSyntaxes) == 0 {
		return fmt.Errorf("%w: transfer syntaxes are empty", ErrInvalidPresentationContext)
	}
	for _, transferSyntax := range transferSyntaxes {
		if transferSyntax == "" {
			return fmt.Errorf("%w: transfer syntax is empty", ErrInvalidPresentationContext)
		}
	}
	// The count is bounded above, so this conversion cannot wrap.
	contextID := byte(len(c.presentationContexts)*2 + 1) // #nosec G115 -- bounded by the 128-context limit

	pc := &pdu.PresentationContextRQ{
		ID:               contextID,
		AbstractSyntax:   abstractSyntax,
		TransferSyntaxes: transferSyntaxes,
	}

	c.presentationContexts = append(c.presentationContexts, pc)
	return nil
}

// AddPresentationContextWithRoles adds a presentation context and requests the
// calling AE's SCU and SCP roles for its abstract syntax. Role selection is
// stored once per SOP Class UID (last explicit selection wins); a conflicting
// selection warns after the client mutex is released, while rejected contexts
// leave roles unchanged.
func (c *Client) AddPresentationContextWithRoles(
	abstractSyntax string,
	scuRole, scpRole bool,
	transferSyntaxes ...string,
) error {
	c.mu.Lock()
	if err := c.addPresentationContextLocked(abstractSyntax, transferSyntaxes...); err != nil {
		c.mu.Unlock()
		return err
	}
	selection := association.NewRoleSelection(abstractSyntax, boolByte(scuRole), boolByte(scpRole))
	updated, previous := upsertRoleSelection(c.config.RoleSelections, selection)
	c.config.RoleSelections = updated
	c.mu.Unlock()
	if previous != nil {
		warnRoleSelectionConflict(previous, selection, "AddPresentationContextWithRoles")
	}
	return nil
}

// AddStoragePresentationContexts proposes Storage SOP Classes for receiving
// C-STORE sub-operations, requesting the SCP role for each one. This is the
// setup required before a C-GET (or a C-MOVE whose destination is this AE):
// the peer may only push instances back over the same association when the
// requestor has negotiated the Storage SOP Class with the SCP role.
//
// The supplied transfer syntaxes must be decodable by the CStoreHandler
// configured with WithCStoreHandler.
func (c *Client) AddStoragePresentationContexts(sopClassUIDs []string, transferSyntaxes ...string) error {
	if len(transferSyntaxes) == 0 {
		transferSyntaxes = defaultStorageTransferSyntaxes()
	}
	return c.AddPresentationContexts(StoragePresentationContextSpecsFor(sopClassUIDs, transferSyntaxes...))
}

// AddStoragePresentationContextsByCategory proposes every active standard
// Storage SOP Class in category with the SCP role. It is the direct equivalent
// of fo-dicom's DicomPresentationContext.GetScpRolePresentationContextsFromStorageUids,
// so a C-GET setup stays a one-liner:
//
//	c.AddStoragePresentationContextsByCategory(uid.StorageCategoryImage, ts...)
//
// Beware that all matching contexts count towards the 128 presentation context
// limit of a single association.
func (c *Client) AddStoragePresentationContextsByCategory(category uid.StorageCategory, transferSyntaxes ...string) error {
	if len(transferSyntaxes) == 0 {
		transferSyntaxes = defaultStorageTransferSyntaxes()
	}
	return c.AddPresentationContexts(StoragePresentationContextSpecs(category, transferSyntaxes...))
}

func defaultStorageTransferSyntaxes() []string {
	return []string{
		transfer.ImplicitVRLittleEndian.UID().UID(),
		transfer.ExplicitVRLittleEndian.UID().UID(),
	}
}

// GetConfig returns the client configuration.
func (c *Client) GetConfig() *Config {
	return c.config
}

// GetAssociation returns the current association.
// Returns nil if not connected.
func (c *Client) GetAssociation() *association.Association {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.assoc
}

// IsConnected returns true if the client is connected.
func (c *Client) IsConnected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.connected && c.state != clientClosing
}

func (c *Client) activeService() (*service.Service, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.connected || c.service == nil {
		return nil, ErrClientNotConnected
	}
	return c.service, nil
}

// Close closes the client connection.
// If connected, it attempts a graceful release first using a short timeout.
// If the peer does not acknowledge the release in time, Close returns that
// error after cleaning up the local connection state.
func (c *Client) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return c.teardown(ctx, func(ctx context.Context, svc *service.Service) error {
		return svc.GracefulRelease(ctx)
	})
}

// Abort aborts the association and closes the connection.
func (c *Client) Abort(ctx context.Context) error {
	return c.teardown(ctx, func(ctx context.Context, svc *service.Service) error {
		// Source 0 = service-user (SCU initiated), reason 0 = not-specified.
		return svc.Abort(ctx, 0, 0)
	})
}

// teardown performs the state transitions shared by Close and Abort: it stops a
// pending connect, waits for an in-flight transition, detaches the service and
// connection, and finalizes the transition. finish runs the association
// release/abort on the detached service; a nil service means the connection is
// closed directly.
func (c *Client) teardown(ctx context.Context, finish func(context.Context, *service.Service) error) error {
	c.mu.Lock()
	if c.state == clientConnecting {
		cancel := c.connectCancel
		conn := c.conn
		done := c.transitionDone
		c.state = clientClosing
		c.connected = false
		c.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		if conn != nil {
			_ = conn.Close()
		}
		if done != nil {
			<-done
		}
		return nil
	}
	if c.state == clientClosing {
		done := c.transitionDone
		c.mu.Unlock()
		if done != nil {
			<-done
		}
		return nil
	}
	if !c.connected {
		c.mu.Unlock()
		return nil
	}
	svc := c.service
	conn := c.conn
	c.connected = false
	c.service = nil
	c.assoc = nil
	c.conn = nil
	c.state = clientClosing
	c.transitionDone = make(chan struct{})
	done := c.transitionDone
	c.mu.Unlock()

	var err error
	if svc != nil {
		err = finish(ctx, svc)
		// The service layer closes the connection on release/abort; avoid a
		// double close.
		conn = nil
	}

	if conn != nil {
		if closeErr := conn.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
	}

	c.finishTransition(done)
	return err
}

func (c *Client) finishTransition(done chan struct{}) {
	c.mu.Lock()
	c.state = clientDisconnected
	c.connected = false
	c.connectCancel = nil
	if c.transitionDone == done {
		c.transitionDone = nil
	}
	c.mu.Unlock()
	if done != nil {
		close(done)
	}
}

// handleServiceClosed receives the lifecycle notification emitted by the
// current service. The identity check prevents an old association's receive
// loop from clearing a newer client session.
func (c *Client) handleServiceClosed(closed *service.Service) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.service != closed {
		return
	}
	c.service = nil
	c.assoc = nil
	c.conn = nil
	c.connected = false
	if c.state == clientConnected {
		c.state = clientDisconnected
	}
}

func (c *Client) configurationStateErrorLocked() error {
	switch c.state {
	case clientConnecting:
		return ErrClientConnecting
	case clientConnected:
		return ErrClientConnected
	case clientClosing:
		return ErrClientClosing
	}
	if c.connected {
		return ErrClientConnected
	}
	return nil
}

// proposedAssociation builds the Association the client offers in
// A-ASSOCIATE-RQ. Building the model first lets association.ToAAssociateRQ own
// the PDU encoding, so the client cannot drift from the acceptor side.
func (c *Client) proposedAssociation() (*association.Association, error) {
	registry := c.config.TransferSyntaxRegistry
	assoc := association.NewAssociation(c.config.CallingAE, c.config.CalledAE)
	assoc.MaxPDULength = c.config.MaxPDULength
	assoc.LocalMaxPDULength = c.config.MaxPDULength
	assoc.LocalImplementationClassUID = c.config.ImplementationClassUID
	assoc.LocalImplementationVersionName = c.config.ImplementationVersionName
	assoc.AsynchronousOperations = c.config.AsynchronousOperations
	for _, role := range c.config.RoleSelections {
		assoc.AddRoleSelection(cloneRoleSelection(role))
	}
	for _, negotiation := range c.config.ExtendedNegotiations {
		assoc.AddExtendedNegotiation(cloneExtendedNegotiation(negotiation))
	}
	assoc.UserIdentity = cloneUserIdentity(c.config.UserIdentity)

	for index, pc := range c.presentationContexts {
		transferSyntaxes := make([]*transfer.Syntax, 0, len(pc.TransferSyntaxes))
		for _, value := range pc.TransferSyntaxes {
			ts, err := registry.Parse(value)
			if err != nil {
				return nil, fmt.Errorf("presentation context %d transfer syntax %q: %w",
					index, value, err)
			}
			transferSyntaxes = append(transferSyntaxes, ts)
		}
		// The context ID assigned when the context was added is authoritative;
		// NewPresentationContext derives it from the slice position instead.
		added := association.NewPresentationContext(pc.ID, pc.AbstractSyntax, transferSyntaxes...)
		assoc.PresentationContexts = append(assoc.PresentationContexts, added)
	}
	return assoc, nil
}

func cloneRoleSelection(value *pdu.SCPSCURoleSelection) *pdu.SCPSCURoleSelection {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}

func cloneExtendedNegotiation(value *association.ExtendedNegotiation) *association.ExtendedNegotiation {
	if value == nil {
		return nil
	}
	return value.Clone()
}

func cloneUserIdentity(value *association.UserIdentity) *association.UserIdentity {
	if value == nil {
		return nil
	}
	return value.Clone()
}

func boolByte(value bool) byte {
	if value {
		return 1
	}
	return 0
}

// upsertRoleSelection replaces or appends selection by SOP Class UID and returns
// the earlier conflicting selection, or nil when there is no conflict.
func upsertRoleSelection(values []*pdu.SCPSCURoleSelection, selection *pdu.SCPSCURoleSelection) ([]*pdu.SCPSCURoleSelection, *pdu.SCPSCURoleSelection) {
	if selection == nil {
		return values, nil
	}
	copySelection := association.NewRoleSelection(selection.SOPClassUID, selection.SCURole, selection.SCPRole)
	for i, value := range values {
		if value == nil || value.SOPClassUID != selection.SOPClassUID {
			continue
		}
		previous := value
		if value.SCURole == selection.SCURole && value.SCPRole == selection.SCPRole {
			previous = nil
		}
		values[i] = copySelection
		return values, previous
	}
	return append(values, copySelection), nil
}

// upsertExtendedNegotiation adds or merges an extended negotiation by SOP Class
// UID, preserving nil (omitted) versus non-nil empty RequestedApplicationInfo.
func upsertExtendedNegotiation(values []*association.ExtendedNegotiation, negotiation *association.ExtendedNegotiation) []*association.ExtendedNegotiation {
	if negotiation == nil {
		return values
	}
	copyNegotiation := negotiation.Clone()
	for i, value := range values {
		if value != nil && value.SOPClassUID == negotiation.SOPClassUID {
			merged := value.Clone()
			if copyNegotiation.RequestedApplicationInfo != nil {
				merged.RequestedApplicationInfo = copyNegotiation.RequestedApplicationInfo
			}
			if copyNegotiation.HasCommonExtendedNegotiation() {
				merged.ServiceClassUID = copyNegotiation.ServiceClassUID
				merged.RelatedGeneralSOPClassUIDs = append([]string{}, copyNegotiation.RelatedGeneralSOPClassUIDs...)
			}
			values[i] = merged
			return values
		}
	}
	return append(values, copyNegotiation)
}

// buildAssociateRQ builds an A-ASSOCIATE-RQ PDU with the configured
// presentation contexts and user information.
func (c *Client) buildAssociateRQ() (*pdu.AAssociateRQ, error) {
	assoc, err := c.proposedAssociation()
	if err != nil {
		return nil, err
	}
	return association.ToAAssociateRQ(assoc), nil
}

// validateAssociateAC validates the A-ASSOCIATE-AC response. PS3.8 Table 9-17
// requires one or more presentation context items; an AC that rejects every one
// of them is well-formed and is handled after the association is built.
func (c *Client) validateAssociateAC(ac *pdu.AAssociateAC) error {
	if len(ac.PresentationContexts) == 0 {
		return fmt.Errorf("no presentation contexts in A-ASSOCIATE-AC")
	}
	return nil
}

// hasAcceptedPresentationContext reports whether the acceptor left at least one
// presentation context usable.
func hasAcceptedPresentationContext(assoc *association.Association) bool {
	for _, pc := range assoc.PresentationContexts {
		if pc.IsAccepted() {
			return true
		}
	}
	return false
}

func (c *Client) buildAcceptedAssociation(rq *pdu.AAssociateRQ, ac *pdu.AAssociateAC) (*association.Association, error) {
	if err := c.validateAssociateAC(ac); err != nil {
		return nil, err
	}
	assoc := association.FromAAssociateRQ(rq, c.config.TransferSyntaxRegistry)
	if err := association.ApplyAAssociateAC(assoc, ac, c.config.TransferSyntaxRegistry); err != nil {
		return nil, err
	}
	identity := assoc.UserIdentity
	if c.config.RequireSuccessfulUserIdentityNegotiation && identity != nil &&
		identity.PositiveResponseRequested && identity.ServerResponse == nil {
		return nil, fmt.Errorf("positive user identity response was requested but not returned")
	}
	return assoc, nil
}

// dial establishes a TCP connection to the remote host.
func (c *Client) dial(ctx context.Context, host string, port int) error {
	address := net.JoinHostPort(host, fmt.Sprintf("%d", port))

	if c.config.TLSConfig != nil {
		dialCtx := ctx
		if c.config.ConnectTimeout > 0 {
			var cancel context.CancelFunc
			dialCtx, cancel = context.WithTimeout(ctx, c.config.ConnectTimeout)
			defer cancel()
		}

		conn, err := transport.DialTLS(dialCtx, "tcp", address,
			transport.WithTimeout(c.config.ConnectTimeout),
			transport.WithTLSConfig(c.config.TLSConfig),
		)
		if err != nil {
			return fmt.Errorf("failed to connect to %s: %w", address, err)
		}

		c.mu.Lock()
		if c.state == clientClosing {
			c.mu.Unlock()
			_ = conn.Close()
			return ErrClientClosing
		}
		c.conn = conn
		c.mu.Unlock()
		return nil
	}

	// Create dialer with timeout
	dialer := &net.Dialer{
		Timeout: c.config.ConnectTimeout,
	}

	conn, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return fmt.Errorf("failed to connect to %s: %w", address, err)
	}

	c.mu.Lock()
	if c.state == clientClosing {
		c.mu.Unlock()
		_ = conn.Close()
		return ErrClientClosing
	}
	c.conn = conn
	c.mu.Unlock()
	return nil
}

// serviceSettings maps the client configuration onto the connection-level
// settings every Service accepts.
func (c *Client) serviceSettings() service.Settings {
	return service.Settings{
		ConnectionID:                  c.connectionID,
		EventObserver:                 c.config.EventObserver,
		MetricsObserver:               c.config.MetricsObserver,
		TranscodeManager:              c.config.TranscodeManager,
		TransferSyntaxRegistry:        c.config.TransferSyntaxRegistry,
		ImplementationClassUID:        c.config.ImplementationClassUID,
		ImplementationVersionName:     c.config.ImplementationVersionName,
		MaxPDULength:                  c.config.MaxPDULength,
		MaxMessageSize:                c.config.MaxMessageSize,
		DisableConvertWrongLengthToUN: !c.config.ConvertWrongLengthToUN,
		RequestTimeout:                c.config.RequestTimeout,
		ReadTimeout:                   c.config.TransportReadTimeout,
		WriteTimeout:                  c.config.TransportWriteTimeout,
		AsynchronousOperations:        c.config.AsynchronousOperations,
		AssociationRequestor:          true,
	}
}

// negotiateAssociation performs DICOM association negotiation.
func (c *Client) negotiateAssociation(ctx context.Context) error {
	// Create timeout context for association (0 disables the timeout, matching
	// the server-side AssociationTimeout semantics).
	assocCtx := ctx
	if c.config.AssociationTimeout > 0 {
		var cancel context.CancelFunc
		assocCtx, cancel = context.WithTimeout(ctx, c.config.AssociationTimeout)
		defer cancel()
	}

	// Create service
	svcOpts := c.serviceSettings().Options()
	if c.config.CStoreHandler != nil {
		svcOpts = append(svcOpts, service.WithCStoreHandler(c.config.CStoreHandler))
	}
	c.mu.Lock()
	conn := c.conn
	c.mu.Unlock()
	if conn == nil {
		return ErrClientNotConnected
	}
	var svc *service.Service
	svcOpts = append(svcOpts, service.WithConnectionLifecycleHandler(
		&service.ConnectionLifecycleHandlerFuncs{
			OnConnectionClosedFunc: func(_ context.Context, _ error) {
				c.handleServiceClosed(svc)
			},
		},
	))
	svc = service.NewService(conn, nil, svcOpts...)
	c.mu.Lock()
	c.service = svc
	c.mu.Unlock()

	// Build and send A-ASSOCIATE-RQ
	rq, err := c.buildAssociateRQ()
	if err != nil {
		return fmt.Errorf("build A-ASSOCIATE-RQ: %w", err)
	}
	// Keep the proposed contexts on the service so the accepted-association log
	// can merge AC results back onto their Abstract Syntax values.
	svc.SetAssociation(association.FromAAssociateRQ(rq, c.config.TransferSyntaxRegistry))
	if err := svc.SendAssociationRequest(assocCtx, rq); err != nil {
		return fmt.Errorf("failed to send A-ASSOCIATE-RQ: %w", err)
	}

	// Wait for A-ASSOCIATE-AC or A-ASSOCIATE-RJ
	ac, err := svc.ReceiveAssociationResponse(assocCtx)
	if err != nil {
		return fmt.Errorf("association rejected: %w", err)
	}

	// Validate and merge the response with the original request.
	acceptedAssociation, err := c.buildAcceptedAssociation(rq, ac)
	if err != nil {
		// PS3.8: an invalid A-ASSOCIATE-AC must be answered with A-ABORT (source
		// service-user), never a bare TCP close that leaves the acceptor
		// believing the association is established.
		_ = svc.Abort(assocCtx, pdu.AbortSourceServiceUser, pdu.AbortReasonServiceUserNotSpecified)
		return fmt.Errorf("invalid A-ASSOCIATE-AC: %w", err)
	}

	// Map abstract syntaxes from RQ to the accepted contexts in AC
	// (A-ASSOCIATE-AC doesn't include AbstractSyntax, so we need to restore it from RQ)
	for _, pcRQ := range rq.PresentationContexts {
		pcAssoc := acceptedAssociation.FindPresentationContextByID(pcRQ.ID)
		if pcAssoc != nil {
			pcAssoc.AbstractSyntax = pcRQ.AbstractSyntax
		}
	}

	svc.SetAssociation(acceptedAssociation)
	c.mu.Lock()
	if c.state == clientClosing {
		c.mu.Unlock()
		return ErrClientClosing
	}
	c.assoc = acceptedAssociation
	c.mu.Unlock()

	// PS3.8 Table 9-17: an AC that rejects every proposed presentation context
	// is a well-formed acceptance, so Table 9-10 (Sta8) establishes the
	// association. It carries nothing usable, so Connect releases it normally
	// and reports the condition instead of aborting a valid association.
	if !hasAcceptedPresentationContext(acceptedAssociation) {
		return fmt.Errorf("%w: all presentation contexts were rejected", ErrNoAcceptedPresentationContext)
	}

	return nil
}

// Connect establishes a connection to a DICOM server and negotiates association.
//
// Steps:
//  1. Establish TCP connection
//  2. Send A-ASSOCIATE-RQ with presentation contexts
//  3. Receive and validate A-ASSOCIATE-AC
//  4. Start the service send/receive loops
//
// Parameters:
//   - ctx: Context for cancellation and timeout
//   - host: Server hostname or IP address
//   - port: Server port (typically 104 for DICOM)
//
// Returns an error if connection or association fails.
func (c *Client) Connect(ctx context.Context, host string, port int) error {
	c.mu.Lock()
	if err := c.configurationStateErrorLocked(); err != nil {
		c.mu.Unlock()
		return err
	}
	if len(c.presentationContexts) == 0 {
		c.mu.Unlock()
		return fmt.Errorf("no presentation contexts configured (use AddPresentationContext)")
	}
	attemptCtx, cancel := context.WithCancel(ctx)
	c.connectCancel = cancel
	c.transitionDone = make(chan struct{})
	done := c.transitionDone
	c.state = clientConnecting
	c.connected = false
	c.connectionID = observability.NewConnectionID()
	c.mu.Unlock()
	defer cancel()
	c.emitConnectionAttempted(attemptCtx)

	fail := func(err error) error {
		c.finishConnectingAttempt(done)
		c.emitConnectionFailure(attemptCtx, err)
		return err
	}

	// Step 1: Establish TCP connection
	if err := c.dial(attemptCtx, host, port); err != nil {
		return fail(err)
	}

	// Step 2-3: Negotiate association
	if err := c.negotiateAssociation(attemptCtx); err != nil {
		if errors.Is(err, ErrNoAcceptedPresentationContext) {
			err = c.releaseAssociationWithoutContexts(attemptCtx, err)
		}
		return fail(err)
	}

	// Step 4: Start service loops
	c.mu.Lock()
	svc := c.service
	c.mu.Unlock()
	if err := svc.Start(); err != nil {
		return fail(fmt.Errorf("failed to start service: %w", err))
	}

	c.mu.Lock()
	if c.state != clientConnecting || c.transitionDone != done {
		c.mu.Unlock()
		return fail(ErrClientClosing)
	}
	c.connected = true
	c.state = clientConnected
	c.connectCancel = nil
	c.transitionDone = nil
	c.mu.Unlock()
	close(done)
	return nil
}

// releaseAssociationWithoutContexts performs a normal A-RELEASE-RQ/RP exchange
// for an association that was established without any usable presentation
// context, so the acceptor's state machine stays consistent (PS3.8 Table 9-10,
// Sta8), and returns cause.
func (c *Client) releaseAssociationWithoutContexts(ctx context.Context, cause error) error {
	c.mu.Lock()
	svc := c.service
	c.mu.Unlock()
	// The receive loop must be running for the A-RELEASE-RP to be observed.
	if svc == nil || svc.Start() != nil {
		return cause
	}
	releaseCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_ = svc.GracefulRelease(releaseCtx)
	return cause
}

func (c *Client) finishConnectingAttempt(done chan struct{}) {
	c.mu.Lock()
	conn := c.conn
	c.conn = nil
	c.service = nil
	c.assoc = nil
	c.connected = false
	c.state = clientDisconnected
	c.connectCancel = nil
	if c.transitionDone == done {
		c.transitionDone = nil
	}
	c.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
	if done != nil {
		close(done)
	}
}

// Dial is a convenience function that creates a new client, adds presentation contexts,
// connects to the server, and returns the connected client.
//
// This is useful for simple use cases where you just want to connect quickly.
//
// Example:
//
//	client, err := client.Dial(ctx, "192.168.1.100", 104,
//	    client.WithCallingAE("MY_SCU"),
//	    client.WithCalledAE("REMOTE_SCP"))
func Dial(ctx context.Context, host string, port int, opts ...Option) (*Client, error) {
	c := New(opts...)

	// Add default verification context if no contexts specified
	if len(c.presentationContexts) == 0 {
		if err := c.AddPresentationContext(
			"1.2.840.10008.1.1",   // Verification SOP Class
			"1.2.840.10008.1.2",   // Implicit VR Little Endian
			"1.2.840.10008.1.2.1", // Explicit VR Little Endian
		); err != nil {
			return nil, err
		}
	}

	if err := c.Connect(ctx, host, port); err != nil {
		return nil, err
	}

	return c, nil
}
