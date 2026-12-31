// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

// Package association provides DICOM association negotiation and management.
// It handles the initial association request, response, and context negotiation.
package association

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/dicom/uid"
	"github.com/cocosip/go-dicom/pkg/network/pdu"
)

// DefaultImplementationClassUID identifies the go-dicom implementation in the
// A-ASSOCIATE-RQ / A-ASSOCIATE-AC User Information item (PS3.7 D.3.3.2) when
// the local AE does not configure its own.
const DefaultImplementationClassUID = pdu.DefaultImplementationClassUID

// DefaultImplementationVersionName is derived from the go-dicom build version.
var DefaultImplementationVersionName = pdu.DefaultImplementationVersionName

// Association represents a DICOM association between two Application Entities.
// This is a pure data structure that describes the negotiated parameters of an association.
// It does not contain any network I/O logic.
type Association struct {
	// Basic information
	CallingAE string // Calling Application Entity Title
	CalledAE  string // Called Application Entity Title

	// calledAETitleRaw and callingAETitleRaw retain the 16-byte AE Title fields
	// exactly as received, so an A-ASSOCIATE-AC can echo them unchanged
	// (PS3.8 Table 9-17).
	calledAETitleRaw  []byte
	callingAETitleRaw []byte

	// Remote endpoint (for informational purposes)
	RemoteHost string
	RemotePort int

	// Protocol negotiation
	ProtocolVersion uint16 // Usually 0x0001
	// MaxPDULength is the peer's advertised maximum PDU length, i.e. the limit
	// on what the remote AE can receive. Maximum PDU length is a per-direction
	// receive limit (PS3.7 D.3.3.1), so it is not a value both sides must share.
	MaxPDULength uint32

	// Implementation identification of the remote AE (as received in the
	// A-ASSOCIATE-RQ or A-ASSOCIATE-AC).
	ImplementationClassUID    string // Implementation Class UID
	ImplementationVersionName string // Implementation Version Name (optional)

	// Local implementation identification. These values are written into the
	// A-ASSOCIATE-AC so that the acceptor identifies itself, never the
	// requestor (PS3.7 D.3.3.2.2). Empty values fall back to the go-dicom
	// defaults.
	LocalImplementationClassUID    string
	LocalImplementationVersionName string

	// LocalMaxPDULength is the local AE's own receive limit, written into an
	// A-ASSOCIATE-RQ built from this Association. MaxPDULength is the peer's
	// limit. NewAssociation defaults it to 16384; zero means unlimited
	// (PS3.7 D.3.3.1) and is never replaced by the peer's limit.
	LocalMaxPDULength uint32

	// Presentation Contexts
	PresentationContexts []*PresentationContext

	// Extended Negotiation (optional)
	ExtendedNegotiations []*ExtendedNegotiation

	// SCP/SCU Role Selection (optional)
	RoleSelections []*pdu.SCPSCURoleSelection
	// RequestedRoleSelections retains the roles proposed by the requestor.
	RequestedRoleSelections []*pdu.SCPSCURoleSelection

	// User Identity (optional)
	UserIdentity *UserIdentity

	// Asynchronous Operations Window (optional)
	AsynchronousOperations *pdu.AsynchronousOperationsWindow
	// RequestedAsynchronousOperations retains the requestor's proposed values.
	RequestedAsynchronousOperations *pdu.AsynchronousOperationsWindow

	// Association state
	IsEstablished bool

	// Thread safety
	mu sync.RWMutex
}

// NewAssociation creates a new Association with default values.
func NewAssociation(callingAE, calledAE string) *Association {
	return &Association{
		CallingAE:                 callingAE,
		CalledAE:                  calledAE,
		ProtocolVersion:           0x0001,
		MaxPDULength:              16384, // 16KB default
		LocalMaxPDULength:         16384, // 16KB default
		ImplementationClassUID:    DefaultImplementationClassUID,
		ImplementationVersionName: DefaultImplementationVersionName,
		PresentationContexts:      make([]*PresentationContext, 0),
		ExtendedNegotiations:      make([]*ExtendedNegotiation, 0),
		RoleSelections:            make([]*pdu.SCPSCURoleSelection, 0),
		RequestedRoleSelections:   make([]*pdu.SCPSCURoleSelection, 0),
		IsEstablished:             false,
	}
}

// AddPresentationContext adds a presentation context to the association.
// For A-ASSOCIATE-RQ, this adds a proposed context.
// For A-ASSOCIATE-AC, this adds an accepted/rejected context.
func (a *Association) AddPresentationContext(pc *PresentationContext) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	// Verify context ID is odd
	if pc.ID%2 == 0 {
		return fmt.Errorf("presentation context ID must be odd, got %d", pc.ID)
	}

	// Check for duplicate IDs
	for _, existing := range a.PresentationContexts {
		if existing.ID == pc.ID {
			return fmt.Errorf("presentation context ID %d already exists", pc.ID)
		}
	}

	a.PresentationContexts = append(a.PresentationContexts, pc)
	return nil
}

// FindPresentationContextByID finds a presentation context by its ID.
func (a *Association) FindPresentationContextByID(id byte) *PresentationContext {
	a.mu.RLock()
	defer a.mu.RUnlock()

	for _, pc := range a.PresentationContexts {
		if pc.ID == id {
			return pc
		}
	}
	return nil
}

// FindPresentationContextByAbstractSyntax finds the first accepted presentation context
// for the given abstract syntax (SOP Class UID).
func (a *Association) FindPresentationContextByAbstractSyntax(abstractSyntax string) *PresentationContext {
	a.mu.RLock()
	defer a.mu.RUnlock()

	for _, pc := range a.PresentationContexts {
		if pc.AbstractSyntax == abstractSyntax && pc.IsAccepted() {
			return pc
		}
	}
	return nil
}

// AddExtendedNegotiation adds an extended negotiation item.
func (a *Association) AddExtendedNegotiation(en *ExtendedNegotiation) {
	if en == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, existing := range a.ExtendedNegotiations {
		if existing != nil && existing.SOPClassUID == en.SOPClassUID {
			mergeExtendedNegotiation(existing, en)
			return
		}
	}
	a.ExtendedNegotiations = append(a.ExtendedNegotiations, en)
}

// FindExtendedNegotiation finds extended negotiation by SOP Class UID.
func (a *Association) FindExtendedNegotiation(sopClassUID string) *ExtendedNegotiation {
	a.mu.RLock()
	defer a.mu.RUnlock()

	for _, en := range a.ExtendedNegotiations {
		if en.SOPClassUID == sopClassUID {
			return en
		}
	}
	return nil
}

// AddRoleSelection adds a role selection item.
func (a *Association) AddRoleSelection(rs *pdu.SCPSCURoleSelection) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.RoleSelections = append(a.RoleSelections, rs)
}

// FindRoleSelection finds role selection by SOP Class UID.
func (a *Association) FindRoleSelection(sopClassUID string) *pdu.SCPSCURoleSelection {
	a.mu.RLock()
	defer a.mu.RUnlock()

	for _, rs := range a.RoleSelections {
		if rs.SOPClassUID == sopClassUID {
			return rs
		}
	}
	return nil
}

// GetAcceptedPresentationContexts returns all accepted presentation contexts.
func (a *Association) GetAcceptedPresentationContexts() []*PresentationContext {
	a.mu.RLock()
	defer a.mu.RUnlock()

	var accepted []*PresentationContext
	for _, pc := range a.PresentationContexts {
		if pc.IsAccepted() {
			accepted = append(accepted, pc)
		}
	}
	return accepted
}

// GetTransferSyntaxForAbstractSyntax returns the accepted transfer syntax for the given abstract syntax.
func (a *Association) GetTransferSyntaxForAbstractSyntax(abstractSyntax string) *transfer.Syntax {
	pc := a.FindPresentationContextByAbstractSyntax(abstractSyntax)
	if pc != nil && pc.AcceptedTransferSyntax != nil {
		return pc.AcceptedTransferSyntax
	}
	return nil
}

// SetEstablished marks the association as established.
func (a *Association) SetEstablished(isEstablished bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.IsEstablished = isEstablished
}

func (a *Association) String() string {
	a.mu.RLock()
	defer a.mu.RUnlock()

	acceptedCount := 0
	for _, pc := range a.PresentationContexts {
		if pc.IsAccepted() {
			acceptedCount++
		}
	}

	return fmt.Sprintf("Association[%s -> %s, %d/%d contexts accepted, MaxPDU=%d]",
		a.CallingAE, a.CalledAE, acceptedCount, len(a.PresentationContexts), a.MaxPDULength)
}

// PresentationContext represents a presentation context in an association.
type PresentationContext struct {
	// ID is the presentation context ID (odd numbers: 1, 3, 5, ...)
	ID byte

	// AbstractSyntax is the SOP Class UID
	AbstractSyntax string

	// ProposedTransferSyntaxes is the list of proposed transfer syntaxes (for A-ASSOCIATE-RQ)
	ProposedTransferSyntaxes []*transfer.Syntax

	// AcceptedTransferSyntax is the accepted transfer syntax (for A-ASSOCIATE-AC)
	AcceptedTransferSyntax *transfer.Syntax

	// Result indicates the acceptance status (for A-ASSOCIATE-AC)
	// 0 = acceptance
	// 1 = user-rejection
	// 2 = no-reason (provider rejection)
	// 3 = abstract-syntax-not-supported (provider rejection)
	// 4 = transfer-syntaxes-not-supported (provider rejection)
	Result byte

	// RequestedRole is the role selection proposed for this abstract syntax.
	RequestedRole *pdu.SCPSCURoleSelection

	// AcceptedRole is the role selection returned by the association acceptor.
	AcceptedRole *pdu.SCPSCURoleSelection
}

// Acceptance result codes
const (
	ResultAcceptance                   = pdu.ResultAcceptance
	ResultUserRejection                = pdu.ResultUserRejection
	ResultNoReason                     = pdu.ResultNoReason
	ResultAbstractSyntaxNotSupported   = pdu.ResultAbstractSyntaxNotSupported
	ResultTransferSyntaxesNotSupported = pdu.ResultTransferSyntaxesNotSupported
	ResultNotNegotiated                = pdu.ResultNotNegotiated
)

// NewPresentationContext creates a new presentation context for A-ASSOCIATE-RQ.
func NewPresentationContext(id byte, abstractSyntax string, transferSyntaxes ...*transfer.Syntax) *PresentationContext {
	return &PresentationContext{
		ID:                       id,
		AbstractSyntax:           abstractSyntax,
		ProposedTransferSyntaxes: transferSyntaxes,
		Result:                   ResultNotNegotiated,
	}
}

// NewPresentationContextFromUID creates a presentation context using UID objects.
func NewPresentationContextFromUID(
	registry *transfer.Registry,
	id byte,
	abstractSyntaxUID *uid.UID,
	transferSyntaxUIDs ...*uid.UID,
) (*PresentationContext, error) {
	if abstractSyntaxUID == nil {
		return nil, fmt.Errorf("abstract syntax UID is nil")
	}
	// Convert abstract syntax UID
	abstractSyntax := abstractSyntaxUID.UID()

	// Convert transfer syntax UIDs to TransferSyntax objects
	transferSyntaxes := make([]*transfer.Syntax, len(transferSyntaxUIDs))
	for i, tsUID := range transferSyntaxUIDs {
		if tsUID == nil {
			return nil, fmt.Errorf("transfer syntax UID at index %d is nil", i)
		}
		ts, err := lookupTransferSyntax(registry, tsUID)
		if err != nil {
			return nil, fmt.Errorf("unknown transfer syntax: %s: %w", tsUID.UID(), err)
		}
		transferSyntaxes[i] = ts
	}

	return NewPresentationContext(id, abstractSyntax, transferSyntaxes...), nil
}

// Accept accepts this presentation context with the given transfer syntax.
func (pc *PresentationContext) Accept(transferSyntax *transfer.Syntax) {
	pc.Result = ResultAcceptance
	pc.AcceptedTransferSyntax = transferSyntax
}

// Reject rejects this presentation context with the given reason.
func (pc *PresentationContext) Reject(result byte) {
	pc.Result = result
	pc.AcceptedTransferSyntax = nil
}

// SetResult sets the result and optionally the accepted transfer syntax.
// This is a convenience method similar to fo-dicom's SetResult.
//
// Example:
//
//	pc.SetResult(ResultAcceptance, transferSyntax)
//	pc.SetResult(ResultAbstractSyntaxNotSupported, nil)
func (pc *PresentationContext) SetResult(result byte, transferSyntax *transfer.Syntax) {
	pc.Result = result
	if result == ResultAcceptance {
		pc.AcceptedTransferSyntax = transferSyntax
	} else {
		pc.AcceptedTransferSyntax = nil
	}
}

// AcceptTransferSyntaxes compares accepted transfer syntaxes against the proposed transfer syntaxes.
// Returns true if a matching transfer syntax was found and accepted, false otherwise.
//
// This method is similar to fo-dicom's AcceptTransferSyntaxes method.
// If scpPriority is false, transfer syntaxes are accepted in the order proposed by the SCU.
// If scpPriority is true, transfer syntaxes are accepted in the order specified by acceptedTransferSyntaxes.
//
// Example:
//
//	// Accept in SCU-proposed order (prefer SCU's preference)
//	if pc.AcceptTransferSyntaxes(false, ts1, ts2, ts3) {
//	    // Accepted
//	}
//
//	// Accept in SCP-specified order (prefer SCP's preference)
//	if pc.AcceptTransferSyntaxes(true, ts1, ts2, ts3) {
//	    // Accepted
//	}
func (pc *PresentationContext) AcceptTransferSyntaxes(scpPriority bool, acceptedTransferSyntaxes ...*transfer.Syntax) bool {
	// If already accepted, return true
	if pc.IsAccepted() {
		return true
	}

	if scpPriority {
		// SCP decides priority - iterate through SCP's preferred order
		for _, ts := range acceptedTransferSyntaxes {
			if ts != nil && pc.HasTransferSyntax(ts) {
				pc.SetResult(ResultAcceptance, ts)
				return true
			}
		}
	} else {
		// SCU priority - iterate through proposed transfer syntaxes in order.
		// A nil entry cannot match a proposed syntax, so skip it instead of
		// dereferencing it (the scpPriority branch above has the same guard).
		for _, proposedTS := range pc.ProposedTransferSyntaxes {
			if proposedTS == nil {
				continue
			}
			for _, acceptedTS := range acceptedTransferSyntaxes {
				if acceptedTS != nil && proposedTS.UID().UID() == acceptedTS.UID().UID() {
					pc.SetResult(ResultAcceptance, acceptedTS)
					return true
				}
			}
		}
	}

	// No matching transfer syntax found
	pc.SetResult(ResultTransferSyntaxesNotSupported, nil)
	return false
}

// HasTransferSyntax checks if this presentation context has the specified transfer syntax
// in its proposed transfer syntaxes.
func (pc *PresentationContext) HasTransferSyntax(ts *transfer.Syntax) bool {
	for _, proposedTS := range pc.ProposedTransferSyntaxes {
		if proposedTS == nil {
			continue
		}
		if proposedTS.UID().UID() == ts.UID().UID() {
			return true
		}
	}
	return false
}

// IsAccepted returns true if this presentation context is accepted.
func (pc *PresentationContext) IsAccepted() bool {
	return pc.Result == ResultAcceptance && pc.AcceptedTransferSyntax != nil
}

// String returns a compact summary of the presentation context negotiation.
func (pc *PresentationContext) String() string {
	if pc == nil {
		return "<nil presentation context>"
	}
	proposed := make([]string, 0, len(pc.ProposedTransferSyntaxes))
	for _, syntax := range pc.ProposedTransferSyntaxes {
		if syntax != nil {
			proposed = append(proposed, syntax.String())
		}
	}
	state := "not-negotiated"
	switch {
	case pc.IsAccepted():
		state = "accepted"
	case pc.Result == ResultAcceptance:
		state = "accepted (no transfer syntax)"
	case pc.Result != ResultNotNegotiated:
		state = "rejected (" + pdu.ResultString(pc.Result) + ")"
	}
	return fmt.Sprintf("PC[%d] %s -> [%s] [%s]",
		pc.ID, pc.AbstractSyntax, strings.Join(proposed, ", "), state)
}

// ExtendedNegotiation represents SOP Class Extended Negotiation.
//
// For both application-information fields, a nil slice omits the SOP Class
// Extended Negotiation Sub-item, including for common-only negotiations, and a
// nonempty slice is copied unchanged. A non-nil empty slice is emitted only
// for private SOP Classes (outside the DICOM reserved root "1.2.840.10008.");
// for standard-root SOP Classes the high-level Association APIs omit it when
// writing RQ/AC. This emission rule is go-dicom policy, not a general DICOM
// requirement (PS3.7 D.3.3.5 delegates 0x56 to the Service Class; PS3.4 B.3.1
// and C.5 make nonempty fields meaningful). Inbound zero-length values are
// still preserved on the Association for inspection.
type ExtendedNegotiation struct {
	// SOPClassUID is the SOP Class UID
	SOPClassUID string

	// RequestedApplicationInfo is the application information proposed by the requestor.
	RequestedApplicationInfo []byte

	// AcceptedApplicationInfo is the application information returned by the acceptor.
	AcceptedApplicationInfo []byte

	// ServiceClassUID is the optional Common Service Class UID requested through
	// SOP Class Common Extended Negotiation.
	ServiceClassUID string

	// RelatedGeneralSOPClassUIDs contains the ordered Related General SOP Class UIDs.
	RelatedGeneralSOPClassUIDs []string
}

// NewExtendedNegotiation creates a new extended negotiation item.
// appInfo is copied; see ExtendedNegotiation (PS3.7 D.3.3.5).
func NewExtendedNegotiation(sopClassUID string, appInfo []byte) *ExtendedNegotiation {
	return &ExtendedNegotiation{
		SOPClassUID:              sopClassUID,
		RequestedApplicationInfo: slices.Clone(appInfo),
	}
}

// NewCommonExtendedNegotiation creates a SOP Class Common Extended Negotiation item.
func NewCommonExtendedNegotiation(
	sopClassUID, serviceClassUID string,
	relatedGeneralSOPClassUIDs ...string,
) *ExtendedNegotiation {
	return &ExtendedNegotiation{
		SOPClassUID:                sopClassUID,
		ServiceClassUID:            serviceClassUID,
		RelatedGeneralSOPClassUIDs: append([]string{}, relatedGeneralSOPClassUIDs...),
	}
}

// HasCommonExtendedNegotiation reports whether the common negotiation values
// were explicitly configured, including an invalid empty Service Class UID.
func (e *ExtendedNegotiation) HasCommonExtendedNegotiation() bool {
	return e != nil && (e.ServiceClassUID != "" || e.RelatedGeneralSOPClassUIDs != nil)
}

// Clone returns an ownership-independent copy of the negotiation.
func (e *ExtendedNegotiation) Clone() *ExtendedNegotiation {
	if e == nil {
		return nil
	}
	var relatedGeneralSOPClassUIDs []string
	if e.RelatedGeneralSOPClassUIDs != nil {
		relatedGeneralSOPClassUIDs = append([]string{}, e.RelatedGeneralSOPClassUIDs...)
	}
	return &ExtendedNegotiation{
		SOPClassUID:                e.SOPClassUID,
		RequestedApplicationInfo:   slices.Clone(e.RequestedApplicationInfo),
		AcceptedApplicationInfo:    slices.Clone(e.AcceptedApplicationInfo),
		ServiceClassUID:            e.ServiceClassUID,
		RelatedGeneralSOPClassUIDs: relatedGeneralSOPClassUIDs,
	}
}

// mergeExtendedNegotiation merges non-nil incoming fields into existing.
func mergeExtendedNegotiation(existing, incoming *ExtendedNegotiation) {
	if incoming.RequestedApplicationInfo != nil {
		existing.RequestedApplicationInfo = slices.Clone(incoming.RequestedApplicationInfo)
	}
	if incoming.AcceptedApplicationInfo != nil {
		existing.AcceptedApplicationInfo = slices.Clone(incoming.AcceptedApplicationInfo)
	}
	if incoming.HasCommonExtendedNegotiation() {
		existing.ServiceClassUID = incoming.ServiceClassUID
		existing.RelatedGeneralSOPClassUIDs = append([]string{}, incoming.RelatedGeneralSOPClassUIDs...)
	}
}

// AcceptApplicationInfo records the accepted application information.
// appInfo is copied; see ExtendedNegotiation (PS3.7 D.3.3.5).
func (e *ExtendedNegotiation) AcceptApplicationInfo(appInfo []byte) {
	if e == nil {
		return
	}
	e.AcceptedApplicationInfo = slices.Clone(appInfo)
}

// presentApplicationInfo treats a present PDU item with nil application
// information as an explicit zero-length value.
func presentApplicationInfo(appInfo []byte) []byte {
	if appInfo == nil {
		return []byte{}
	}
	return appInfo
}

// dicomReservedSOPClassRoot includes the trailing component separator so a
// private UID such as "1.2.840.100080.1" is not treated as standard-root.
const dicomReservedSOPClassRoot = "1.2.840.10008."

func isStandardRootSOPClassUID(sopClassUID string) bool {
	return strings.HasPrefix(sopClassUID, dicomReservedSOPClassRoot)
}

// shouldEmitApplicationInfo applies go-dicom's high-level Association policy
// for optional Service Class Application Information (PS3.7 D.3.3.5). Nil is
// omitted and nonempty values are emitted unchanged. Empty values are emitted
// only for private SOP Classes; standard-root empty values are omitted
// conservatively for legacy compatibility. This is go-dicom policy, not a
// general DICOM requirement.
func shouldEmitApplicationInfo(sopClassUID string, appInfo []byte) bool {
	if appInfo == nil {
		return false
	}
	return len(appInfo) > 0 || !isStandardRootSOPClassUID(sopClassUID)
}

// ServiceApplicationInfo encapsulates the Service Class Application Information field
// for the SOP Class Extended Negotiation Sub-item.
// See: http://dicom.nema.org/medical/dicom/current/output/chtml/part07/sect_D.3.3.5.html
type ServiceApplicationInfo struct {
	fields map[byte]byte
}

// NewServiceApplicationInfo creates a new ServiceApplicationInfo from raw bytes.
func NewServiceApplicationInfo(data []byte) *ServiceApplicationInfo {
	info := &ServiceApplicationInfo{
		fields: make(map[byte]byte),
	}
	for i, b := range data {
		info.fields[byte(i+1)] = b
	}
	return info
}

// NewServiceApplicationInfoEmpty creates an empty ServiceApplicationInfo.
func NewServiceApplicationInfoEmpty() *ServiceApplicationInfo {
	return &ServiceApplicationInfo{
		fields: make(map[byte]byte),
	}
}

// Count returns the number of fields.
func (s *ServiceApplicationInfo) Count() int {
	return len(s.fields)
}

// Get returns the value at the given index (1-based).
func (s *ServiceApplicationInfo) Get(index byte) (byte, bool) {
	v, ok := s.fields[index]
	return v, ok
}

// Set sets the value at the given index.
func (s *ServiceApplicationInfo) Set(index byte, value byte) error {
	if index == 0 {
		return fmt.Errorf("index 0 is not valid")
	}
	s.fields[index] = value
	s.fillGaps()
	return nil
}

// SetBool sets a boolean value at the given index.
func (s *ServiceApplicationInfo) SetBool(index byte, value bool) error {
	if value {
		return s.Set(index, 1)
	}
	return s.Set(index, 0)
}

// Contains returns true if the index exists.
func (s *ServiceApplicationInfo) Contains(index byte) bool {
	_, ok := s.fields[index]
	return ok
}

// GetBool returns the value as a boolean, or the default if not present.
func (s *ServiceApplicationInfo) GetBool(index byte, defaultValue bool) bool {
	if v, ok := s.fields[index]; ok {
		return v == 1
	}
	return defaultValue
}

// Remove removes the field at the given index.
func (s *ServiceApplicationInfo) Remove(index byte) bool {
	if _, ok := s.fields[index]; ok {
		delete(s.fields, index)
		return true
	}
	return false
}

// Values returns the raw bytes representation.
func (s *ServiceApplicationInfo) Values() []byte {
	if len(s.fields) == 0 {
		return nil
	}

	maxKey := byte(0)
	for k := range s.fields {
		if k > maxKey {
			maxKey = k
		}
	}

	result := make([]byte, maxKey)
	for k, v := range s.fields {
		result[k-1] = v
	}
	return result
}

// String returns a string representation.
func (s *ServiceApplicationInfo) String() string {
	if len(s.fields) == 0 {
		return ""
	}

	keys := make([]byte, 0, len(s.fields))
	for k := range s.fields {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })

	result := ""
	for i, k := range keys {
		if i > 0 {
			result += ", "
		}
		result += fmt.Sprintf("%d", s.fields[k])
	}
	return result
}

// fillGaps ensures sequential fields from 1 to max index.
func (s *ServiceApplicationInfo) fillGaps() {
	if len(s.fields) == 0 {
		return
	}

	maxKey := byte(0)
	for k := range s.fields {
		if k > maxKey {
			maxKey = k
		}
	}

	for i := byte(1); i < maxKey; i++ {
		if _, ok := s.fields[i]; !ok {
			s.fields[i] = 0
		}
	}
}

// NewRoleSelection creates a new role selection item.
func NewRoleSelection(sopClassUID string, scuRole, scpRole byte) *pdu.SCPSCURoleSelection {
	return &pdu.SCPSCURoleSelection{
		SOPClassUID: sopClassUID,
		SCURole:     scuRole,
		SCPRole:     scpRole,
	}
}

// toPDU converts an association user identity into the PDU form. An identity the
// peer would reject (PS3.7 Table D.3-14) yields nil, so both the RQ and AC paths
// drop it instead of emitting an invalid sub-item.
func (u *UserIdentity) toPDU() *pdu.UserIdentityNegotiation {
	if u == nil {
		return nil
	}
	if err := u.Validate(); err != nil {
		return nil
	}
	requested := byte(0)
	if u.PositiveResponseRequested {
		requested = 1
	}
	return &pdu.UserIdentityNegotiation{
		UserIdentityType:          u.Type,
		PositiveResponseRequested: requested,
		PrimaryField:              append([]byte(nil), u.PrimaryField...),
		SecondaryField:            append([]byte(nil), u.SecondaryField...),
	}
}

// userIdentityFromPDU copies a PDU user identity into the association form,
// dropping one that is not valid so the Association never aliases the PDU.
func userIdentityFromPDU(value *pdu.UserIdentityNegotiation) *UserIdentity {
	if value == nil {
		return nil
	}
	identity := &UserIdentity{
		Type:                      value.UserIdentityType,
		PositiveResponseRequested: value.PositiveResponseRequested != 0,
		PrimaryField:              append([]byte(nil), value.PrimaryField...),
		SecondaryField:            append([]byte(nil), value.SecondaryField...),
	}
	if err := identity.Validate(); err != nil {
		return nil
	}
	return identity
}

// UserIdentity represents User Identity Negotiation.
type UserIdentity struct {
	// Type indicates the type of user identity:
	//   1 = Username
	//   2 = Username + Password
	//   3 = Kerberos Service Ticket
	//   4 = SAML Assertion
	//   5 = JSON Web Token (JWT)
	Type byte

	// PositiveResponseRequested indicates if a positive response is requested
	PositiveResponseRequested bool

	// PrimaryField contains:
	//   - Username (Type=1,2)
	//   - Kerberos ticket (Type=3)
	//   - SAML assertion (Type=4)
	//   - JWT (Type=5)
	PrimaryField []byte

	// SecondaryField contains the password (only for Type=2)
	SecondaryField []byte

	// ServerResponse contains the server's response (if PositiveResponseRequested=true)
	ServerResponse []byte
}

// User identity types
const (
	UserIdentityTypeUsername         byte = 1
	UserIdentityTypeUsernamePassword byte = 2
	UserIdentityTypeKerberos         byte = 3
	UserIdentityTypeSAML             byte = 4
	UserIdentityTypeJWT              byte = 5
)

// NewUserIdentityUsername creates a username-only user identity.
func NewUserIdentityUsername(username string, responseRequested bool) *UserIdentity {
	return NewUserIdentity(UserIdentityTypeUsername, []byte(username), nil, responseRequested)
}

// NewUserIdentityUsernamePassword creates a username+password user identity.
func NewUserIdentityUsernamePassword(username, password string) *UserIdentity {
	return NewUserIdentityUsernamePasswordWithResponse(username, password, false)
}

// NewUserIdentityUsernamePasswordWithResponse creates a username and password identity.
func NewUserIdentityUsernamePasswordWithResponse(username, password string, responseRequested bool) *UserIdentity {
	return NewUserIdentity(UserIdentityTypeUsernamePassword, []byte(username), []byte(password), responseRequested)
}

// NewUserIdentityKerberos creates a Kerberos service ticket identity.
func NewUserIdentityKerberos(ticket []byte, responseRequested bool) *UserIdentity {
	return NewUserIdentity(UserIdentityTypeKerberos, ticket, nil, responseRequested)
}

// NewUserIdentitySAML creates a SAML assertion identity.
func NewUserIdentitySAML(assertion []byte, responseRequested bool) *UserIdentity {
	return NewUserIdentity(UserIdentityTypeSAML, assertion, nil, responseRequested)
}

// NewUserIdentityJWT creates a JSON Web Token identity.
func NewUserIdentityJWT(token []byte, responseRequested bool) *UserIdentity {
	return NewUserIdentity(UserIdentityTypeJWT, token, nil, responseRequested)
}

// NewUserIdentity creates a user identity from raw fields.
func NewUserIdentity(identityType byte, primary, secondary []byte, responseRequested bool) *UserIdentity {
	return &UserIdentity{
		Type:                      identityType,
		PositiveResponseRequested: responseRequested,
		PrimaryField:              append([]byte(nil), primary...),
		SecondaryField:            append([]byte(nil), secondary...),
	}
}

// Validate checks the user identity type and field combination.
func (u *UserIdentity) Validate() error {
	if u == nil {
		return fmt.Errorf("user identity cannot be nil")
	}
	if u.Type < UserIdentityTypeUsername || u.Type > UserIdentityTypeJWT {
		return fmt.Errorf("unsupported user identity type %d", u.Type)
	}
	// PS3.7 Table D.3-14: the secondary field carries the passcode for
	// username/password and shall be non-zero only for that type. An empty
	// passcode for type 2 is not forbidden by the standard.
	if u.Type != UserIdentityTypeUsernamePassword && len(u.SecondaryField) != 0 {
		return fmt.Errorf("secondary user identity field is only valid for username and password")
	}
	return nil
}

// Clone returns a defensive copy of the identity fields and server response.
func (u *UserIdentity) Clone() *UserIdentity {
	if u == nil {
		return nil
	}
	return &UserIdentity{
		Type:                      u.Type,
		PositiveResponseRequested: u.PositiveResponseRequested,
		PrimaryField:              append([]byte(nil), u.PrimaryField...),
		SecondaryField:            append([]byte(nil), u.SecondaryField...),
		ServerResponse:            append([]byte(nil), u.ServerResponse...),
	}
}

// NewAsynchronousOperationsWindow creates a new asynchronous operations window.
func NewAsynchronousOperationsWindow(maxInvoked, maxPerformed uint16) *pdu.AsynchronousOperationsWindow {
	return &pdu.AsynchronousOperationsWindow{
		MaxInvokedOperations:   maxInvoked,
		MaxPerformedOperations: maxPerformed,
	}
}

// FromAAssociateRQ creates an Association from an A-ASSOCIATE-RQ PDU.
// This is typically used by an SCP (server) after receiving a connection request from an SCU (client).
// The returned Association will have all presentation contexts in "Proposed" state (ResultNotNegotiated).
// The server should then negotiate these contexts (accept/reject) before sending A-ASSOCIATE-AC.
// An invalid User Identity sub-item is not copied into the returned Association.
// A present Extended Negotiation Sub-item is treated as explicitly carrying its
// application information, even when a hand-constructed PDU leaves it nil, and
// a zero-length value (including a legacy standard-root one) is retained as a
// non-nil empty slice for inspection.
func FromAAssociateRQ(rq *pdu.AAssociateRQ, registry *transfer.Registry) *Association {
	assoc := NewAssociation(rq.CallingAETitle, rq.CalledAETitle)
	assoc.ProtocolVersion = rq.ProtocolVersion
	assoc.calledAETitleRaw = append([]byte(nil), rq.CalledAETitleRaw...)
	assoc.callingAETitleRaw = append([]byte(nil), rq.CallingAETitleRaw...)

	// Set user information
	if rq.UserInformation != nil {
		assoc.MaxPDULength = rq.UserInformation.MaximumLength
		assoc.ImplementationClassUID = rq.UserInformation.ImplementationClassUID
		assoc.ImplementationVersionName = rq.UserInformation.ImplementationVersionName

		// Asynchronous operations
		if rq.UserInformation.AsynchronousOperations != nil {
			requested := &pdu.AsynchronousOperationsWindow{
				MaxInvokedOperations:   rq.UserInformation.AsynchronousOperations.MaxInvokedOperations,
				MaxPerformedOperations: rq.UserInformation.AsynchronousOperations.MaxPerformedOperations,
			}
			assoc.RequestedAsynchronousOperations = requested
			assoc.AsynchronousOperations = cloneAsynchronousOperationsWindow(requested)
		}

		// Role selections
		for _, rs := range rq.UserInformation.SCPSCURoleSelections {
			requested := &pdu.SCPSCURoleSelection{
				SOPClassUID: rs.SOPClassUID,
				SCURole:     rs.SCURole,
				SCPRole:     rs.SCPRole,
			}
			assoc.RequestedRoleSelections = append(assoc.RequestedRoleSelections, requested)
			assoc.AddRoleSelection(cloneRoleSelection(requested))
		}

		// Extended negotiations
		for _, en := range rq.UserInformation.ExtendedNegotiations {
			assoc.AddExtendedNegotiation(NewExtendedNegotiation(en.SOPClassUID, presentApplicationInfo(en.ServiceClassAppInfo)))
		}
		for _, en := range rq.UserInformation.CommonExtendedNegotiations {
			assoc.AddExtendedNegotiation(NewCommonExtendedNegotiation(
				en.SOPClassUID,
				en.ServiceClassUID,
				en.RelatedGeneralSOPClassUIDs...,
			))
		}

		// User identity. Copy the fields so the Association does not alias the
		// PDU, and drop an identity that is not valid per PS3.7 Table D.3-14
		// (the PDU decoder already rejects one, but a hand-built PDU can still
		// carry it).
		assoc.UserIdentity = userIdentityFromPDU(rq.UserInformation.UserIdentity)
	}

	// Convert presentation contexts (from RQ)
	for _, pcRQ := range rq.PresentationContexts {
		// Parse transfer syntaxes
		transferSyntaxes := make([]*transfer.Syntax, 0, len(pcRQ.TransferSyntaxes))
		for _, tsUID := range pcRQ.TransferSyntaxes {
			ts, err := parseTransferSyntax(registry, tsUID)
			if err != nil {
				// Skip invalid transfer syntaxes
				continue
			}
			transferSyntaxes = append(transferSyntaxes, ts)
		}

		pc := &PresentationContext{
			ID:                       pcRQ.ID,
			AbstractSyntax:           pcRQ.AbstractSyntax,
			ProposedTransferSyntaxes: transferSyntaxes,
			Result:                   ResultNotNegotiated,
		}

		_ = assoc.AddPresentationContext(pc)
	}
	for _, role := range assoc.RequestedRoleSelections {
		for _, pc := range assoc.PresentationContexts {
			if pc.AbstractSyntax == role.SOPClassUID {
				pc.RequestedRole = cloneRoleSelection(role)
			}
		}
	}

	return assoc
}

// applyAcceptedPresentationContexts copies the accepted results onto the
// request's presentation contexts (PS3.7 D.3.3.2).
func applyAcceptedPresentationContexts(assoc *Association, ac *pdu.AAssociateAC, registry *transfer.Registry) error {
	seenContexts := make(map[byte]struct{}, len(ac.PresentationContexts))
	for i := range ac.PresentationContexts {
		accepted := &ac.PresentationContexts[i]
		if _, duplicate := seenContexts[accepted.ID]; duplicate {
			return fmt.Errorf("A-ASSOCIATE-AC contains duplicate presentation context ID %d", accepted.ID)
		}
		seenContexts[accepted.ID] = struct{}{}
		pc := assoc.FindPresentationContextByID(accepted.ID)
		if pc == nil {
			return fmt.Errorf("A-ASSOCIATE-AC contains unknown presentation context ID %d", accepted.ID)
		}
		pc.Result = accepted.Result
		pc.AcceptedTransferSyntax = nil
		if accepted.Result == pdu.ResultAcceptance {
			if accepted.TransferSyntax == "" {
				return fmt.Errorf("accepted presentation context %d has no transfer syntax", accepted.ID)
			}
			syntax, err := parseTransferSyntax(registry, accepted.TransferSyntax)
			if err != nil {
				return fmt.Errorf("accepted presentation context %d transfer syntax: %w", accepted.ID, err)
			}
			if !pc.HasTransferSyntax(syntax) {
				return fmt.Errorf("presentation context %d accepted an unproposed transfer syntax", accepted.ID)
			}
			pc.AcceptedTransferSyntax = syntax
		}
	}
	if len(seenContexts) != len(assoc.PresentationContexts) {
		return fmt.Errorf("A-ASSOCIATE-AC returned %d presentation contexts, want %d", len(seenContexts), len(assoc.PresentationContexts))
	}
	return nil
}

// applyAcceptedRoleSelections applies the accepted SCP/SCU role selections.
// PS3.7 D.3.3.4: the requestor ignores role selections for SOP Classes it did
// not propose, and an acceptor may not grant more than was requested, so
// over-granted roles are clamped to the proposed values.
func applyAcceptedRoleSelections(assoc *Association, ac *pdu.AAssociateAC) error {
	assoc.RoleSelections = assoc.RoleSelections[:0]
	for _, pc := range assoc.PresentationContexts {
		pc.AcceptedRole = nil
	}
	for _, accepted := range ac.UserInformation.SCPSCURoleSelections {
		if accepted.SCURole > 1 || accepted.SCPRole > 1 {
			return fmt.Errorf("A-ASSOCIATE-AC returned invalid role values for SOP Class %s", accepted.SOPClassUID)
		}
		requested := findRoleSelection(assoc.RequestedRoleSelections, accepted.SOPClassUID)
		if requested == nil {
			continue
		}
		scuRole := accepted.SCURole
		if scuRole > requested.SCURole {
			scuRole = requested.SCURole
		}
		scpRole := accepted.SCPRole
		if scpRole > requested.SCPRole {
			scpRole = requested.SCPRole
		}
		role := &pdu.SCPSCURoleSelection{SOPClassUID: accepted.SOPClassUID, SCURole: scuRole, SCPRole: scpRole}
		assoc.RoleSelections = append(assoc.RoleSelections, role)
		for _, pc := range assoc.PresentationContexts {
			if pc.AbstractSyntax == accepted.SOPClassUID {
				pc.AcceptedRole = cloneRoleSelection(role)
			}
		}
	}
	return nil
}

// ApplyAAssociateAC merges an association acceptance into the original request
// association so callers can inspect both proposed and accepted values.
// Unsolicited Extended Negotiation responses, including those for common-only
// entries or offers omitted by the outbound emission policy, are ignored
// (PS3.7 D.3.3.5).
func ApplyAAssociateAC(assoc *Association, ac *pdu.AAssociateAC, registry *transfer.Registry) error {
	if assoc == nil || ac == nil {
		return fmt.Errorf("association request and acceptance cannot be nil")
	}
	if ac.UserInformation == nil {
		return fmt.Errorf("A-ASSOCIATE-AC User Information is missing")
	}

	assoc.ProtocolVersion = ac.ProtocolVersion
	assoc.MaxPDULength = ac.UserInformation.MaximumLength
	assoc.ImplementationClassUID = ac.UserInformation.ImplementationClassUID
	assoc.ImplementationVersionName = ac.UserInformation.ImplementationVersionName

	if err := applyAcceptedPresentationContexts(assoc, ac, registry); err != nil {
		return err
	}

	// PS3.7 D.3.3.3: the Asynchronous Operations Window may only be returned
	// when the request proposed it, and the accepted values must not exceed the
	// offered ones. The absent case defaults to one operation in each direction.
	assoc.AsynchronousOperations = &pdu.AsynchronousOperationsWindow{MaxInvokedOperations: 1, MaxPerformedOperations: 1}
	if async := ac.UserInformation.AsynchronousOperations; async != nil {
		requested := assoc.RequestedAsynchronousOperations
		if requested == nil {
			return fmt.Errorf("A-ASSOCIATE-AC contains an Asynchronous Operations Window that was not proposed")
		}
		if asyncOperationExceedsOffer(async.MaxInvokedOperations, requested.MaxInvokedOperations) ||
			asyncOperationExceedsOffer(async.MaxPerformedOperations, requested.MaxPerformedOperations) {
			return fmt.Errorf(
				"A-ASSOCIATE-AC accepted an Asynchronous Operations Window above the proposal (got %d,%d, offered %d,%d)",
				async.MaxInvokedOperations, async.MaxPerformedOperations,
				requested.MaxInvokedOperations, requested.MaxPerformedOperations)
		}
		assoc.AsynchronousOperations = &pdu.AsynchronousOperationsWindow{
			MaxInvokedOperations:   async.MaxInvokedOperations,
			MaxPerformedOperations: async.MaxPerformedOperations,
		}
	}

	if err := applyAcceptedRoleSelections(assoc, ac); err != nil {
		return err
	}

	for _, accepted := range ac.UserInformation.ExtendedNegotiations {
		requested := assoc.FindExtendedNegotiation(accepted.SOPClassUID)
		if requested == nil || !shouldEmitApplicationInfo(requested.SOPClassUID, requested.RequestedApplicationInfo) {
			continue
		}
		requested.AcceptApplicationInfo(presentApplicationInfo(accepted.ServiceClassAppInfo))
	}
	if assoc.UserIdentity != nil {
		response := ac.UserInformation.UserIdentityResponse
		if response == nil && ac.UserInformation.UserIdentity != nil && ac.UserInformation.UserIdentity.PositiveResponseRequested == 1 {
			response = &pdu.UserIdentityNegotiationResponse{ServerResponse: ac.UserInformation.UserIdentity.PrimaryField}
		}
		if response != nil {
			assoc.UserIdentity.ServerResponse = append([]byte{}, response.ServerResponse...)
		}
	}

	assoc.IsEstablished = true
	return nil
}

// asyncOperationExceedsOffer reports whether an accepted Asynchronous Operations
// Window value exceeds the offered one. Zero means unlimited (PS3.7 D.3.3.3): an
// unlimited offer accepts any value, while an unlimited acceptance exceeds any
// finite offer.
func asyncOperationExceedsOffer(accepted, offered uint16) bool {
	if offered == 0 {
		return false
	}
	return accepted == 0 || accepted > offered
}

func cloneAsynchronousOperationsWindow(value *pdu.AsynchronousOperationsWindow) *pdu.AsynchronousOperationsWindow {
	if value == nil {
		return nil
	}
	return &pdu.AsynchronousOperationsWindow{
		MaxInvokedOperations:   value.MaxInvokedOperations,
		MaxPerformedOperations: value.MaxPerformedOperations,
	}
}

func cloneRoleSelection(value *pdu.SCPSCURoleSelection) *pdu.SCPSCURoleSelection {
	if value == nil {
		return nil
	}
	return &pdu.SCPSCURoleSelection{SOPClassUID: value.SOPClassUID, SCURole: value.SCURole, SCPRole: value.SCPRole}
}

func findRoleSelection(values []*pdu.SCPSCURoleSelection, sopClassUID string) *pdu.SCPSCURoleSelection {
	for _, value := range values {
		if value != nil && value.SOPClassUID == sopClassUID {
			return value
		}
	}
	return nil
}

func parseTransferSyntax(registry *transfer.Registry, value string) (*transfer.Syntax, error) {
	if registry == nil {
		return transfer.Parse(value)
	}
	return registry.Parse(value)
}

func lookupTransferSyntax(registry *transfer.Registry, value *uid.UID) (*transfer.Syntax, error) {
	if registry == nil {
		if value == nil {
			return nil, fmt.Errorf("UID cannot be nil")
		}
		if value.Type() != uid.TypeTransferSyntax {
			return nil, fmt.Errorf("UID %s is not a transfer syntax type", value.UID())
		}
		return transfer.Parse(value.UID())
	}
	return registry.Lookup(value)
}

// ToAAssociateACWithMaxPDULength builds an A-ASSOCIATE-AC whose Maximum Length
// user information advertises the acceptor's own receive limit (PS3.8 D.1).
// assoc.MaxPDULength holds the requestor's limit, so a server must pass its own
// configured limit here instead of relying on the association value.
//
// The Implementation Class UID and Implementation Version Name in the AC come
// from assoc.LocalImplementationClassUID / LocalImplementationVersionName and
// therefore identify the acceptor, never the requestor (PS3.7 D.3.3.2.2).
// Empty values fall back to the go-dicom defaults.
//
// A SOP Class Extended Negotiation Sub-item is written only when both
// RequestedApplicationInfo and AcceptedApplicationInfo are emitted by
// shouldEmitApplicationInfo (PS3.7 D.3.3.5): nil omits, nonempty is copied
// unchanged, and standard-root empty application information is omitted.
func ToAAssociateACWithMaxPDULength(assoc *Association, maxPDULength uint32) *pdu.AAssociateAC {
	ac := pdu.NewAAssociateAC()
	ac.CallingAETitle = assoc.CallingAE
	ac.CalledAETitle = assoc.CalledAE
	ac.CallingAETitleRaw = append([]byte(nil), assoc.callingAETitleRaw...)
	ac.CalledAETitleRaw = append([]byte(nil), assoc.calledAETitleRaw...)
	// PS3.8 Table 9-17: the AC states the protocol version the acceptor supports
	// (only version 1 exists), not the value the requestor happened to send.
	ac.ProtocolVersion = 0x0001

	implementationClassUID := assoc.LocalImplementationClassUID
	if implementationClassUID == "" {
		implementationClassUID = DefaultImplementationClassUID
	}
	implementationVersionName := assoc.LocalImplementationVersionName
	if implementationVersionName == "" {
		implementationVersionName = DefaultImplementationVersionName
	}

	// Set user information
	ac.UserInformation = &pdu.UserInformation{
		MaximumLength:             maxPDULength,
		ImplementationClassUID:    implementationClassUID,
		ImplementationVersionName: implementationVersionName,
	}

	// Asynchronous operations
	if assoc.AsynchronousOperations != nil {
		ac.UserInformation.AsynchronousOperations = &pdu.AsynchronousOperationsWindow{
			MaxInvokedOperations:   assoc.AsynchronousOperations.MaxInvokedOperations,
			MaxPerformedOperations: assoc.AsynchronousOperations.MaxPerformedOperations,
		}
	}

	// Role selections
	for _, pc := range assoc.PresentationContexts {
		pc.AcceptedRole = nil
	}
	for _, rs := range assoc.RoleSelections {
		if rs == nil {
			continue
		}
		requested := findRoleSelection(assoc.RequestedRoleSelections, rs.SOPClassUID)
		if requested == nil {
			continue
		}
		accepted := &pdu.SCPSCURoleSelection{
			SOPClassUID: rs.SOPClassUID,
			SCURole:     rs.SCURole & requested.SCURole,
			SCPRole:     rs.SCPRole & requested.SCPRole,
		}
		for _, pc := range assoc.PresentationContexts {
			if pc.AbstractSyntax == accepted.SOPClassUID {
				pc.AcceptedRole = cloneRoleSelection(accepted)
			}
		}
		ac.UserInformation.SCPSCURoleSelections = append(ac.UserInformation.SCPSCURoleSelections, pdu.SCPSCURoleSelection{
			SOPClassUID: accepted.SOPClassUID,
			SCURole:     accepted.SCURole,
			SCPRole:     accepted.SCPRole,
		})
	}

	// Extended negotiations
	for _, en := range assoc.ExtendedNegotiations {
		if en == nil ||
			!shouldEmitApplicationInfo(en.SOPClassUID, en.RequestedApplicationInfo) ||
			!shouldEmitApplicationInfo(en.SOPClassUID, en.AcceptedApplicationInfo) {
			continue
		}
		ac.UserInformation.ExtendedNegotiations = append(ac.UserInformation.ExtendedNegotiations, pdu.ExtendedNegotiation{
			SOPClassUID:         en.SOPClassUID,
			ServiceClassAppInfo: slices.Clone(en.AcceptedApplicationInfo),
		})
	}

	// User identity response (if explicitly supplied by the acceptor).
	if assoc.UserIdentity != nil && assoc.UserIdentity.ServerResponse != nil {
		ac.UserInformation.UserIdentityResponse = &pdu.UserIdentityNegotiationResponse{
			ServerResponse: append([]byte{}, assoc.UserIdentity.ServerResponse...),
		}
	}

	// Convert presentation contexts
	for _, pc := range assoc.PresentationContexts {
		var transferSyntaxUID string
		if pc.AcceptedTransferSyntax != nil {
			transferSyntaxUID = pc.AcceptedTransferSyntax.UID().UID()
		}
		if transferSyntaxUID == "" {
			// A Transfer Syntax Sub-Item is mandatory even for a rejected
			// context (PS3.8 Table 9-18); use the first non-nil proposed syntax,
			// or the default Implicit VR Little Endian when none is available.
			for _, ts := range pc.ProposedTransferSyntaxes {
				if ts != nil {
					transferSyntaxUID = ts.UID().UID()
					break
				}
			}
			if transferSyntaxUID == "" {
				transferSyntaxUID = transfer.ImplicitVRLittleEndian.UID().UID()
			}
		}

		// A context the negotiator never accepted or rejected still has to be
		// encoded: PS3.8 Table 9-18 only allows result values 0..4, so
		// ResultNotNegotiated (0xFF) is a local sentinel that must not reach the
		// wire. Report a provider rejection ("no reason") instead of letting the
		// AC encoder fail and the connection drop without an A-ASSOCIATE-RJ.
		result := pc.Result
		if result == ResultNotNegotiated {
			result = pdu.ResultNoReason
		}

		ac.PresentationContexts = append(ac.PresentationContexts, pdu.PresentationContextAC{
			ID:             pc.ID,
			Result:         result,
			TransferSyntax: transferSyntaxUID,
		})
	}

	return ac
}

// ToAAssociateRQ converts an Association back to an A-ASSOCIATE-RQ PDU.
// This is useful for backward compatibility with deprecated APIs that expect the PDU format.
// Note: This creates a new RQ from the Association's current state, which may differ from
// the original request if the Association was modified after creation.
//
// A SOP Class Extended Negotiation Sub-item is written only when
// shouldEmitApplicationInfo accepts RequestedApplicationInfo (PS3.7 D.3.3.5):
// nil omits, nonempty is copied unchanged, and standard-root empty application
// information is omitted, including for common-only negotiated SOP Classes.
func ToAAssociateRQ(assoc *Association) *pdu.AAssociateRQ {
	rq := pdu.NewAAssociateRQ()
	rq.CallingAETitle = assoc.CallingAE
	rq.CalledAETitle = assoc.CalledAE
	rq.ProtocolVersion = assoc.ProtocolVersion
	rq.ApplicationContext = pdu.ApplicationContextUID

	// Convert presentation contexts
	for _, pc := range assoc.PresentationContexts {
		transferSyntaxes := make([]string, len(pc.ProposedTransferSyntaxes))
		for i, ts := range pc.ProposedTransferSyntaxes {
			if ts != nil {
				transferSyntaxes[i] = ts.UID().UID()
			}
		}
		rq.PresentationContexts = append(rq.PresentationContexts, pdu.PresentationContextRQ{
			ID:               pc.ID,
			AbstractSyntax:   pc.AbstractSyntax,
			TransferSyntaxes: transferSyntaxes,
		})
	}

	// Set user information. The RQ must identify the local AE and advertise the
	// local receive limit, never echo the peer's values back (PS3.7 D.3.3.1,
	// D.3.3.2.2).
	implementationClassUID := assoc.LocalImplementationClassUID
	if implementationClassUID == "" {
		implementationClassUID = DefaultImplementationClassUID
	}
	implementationVersionName := assoc.LocalImplementationVersionName
	if implementationVersionName == "" {
		implementationVersionName = DefaultImplementationVersionName
	}
	localMaxPDULength := assoc.LocalMaxPDULength
	rq.UserInformation = &pdu.UserInformation{
		MaximumLength:             localMaxPDULength,
		ImplementationClassUID:    implementationClassUID,
		ImplementationVersionName: implementationVersionName,
	}

	// Asynchronous operations. The window is optional (PS3.7 D.3.3.3) and one
	// operation in each direction is the default, so an offer that changes
	// nothing is left out instead of sending a redundant sub-item.
	if async := assoc.AsynchronousOperations; async != nil &&
		(async.MaxInvokedOperations != 1 || async.MaxPerformedOperations != 1) {
		rq.UserInformation.AsynchronousOperations = &pdu.AsynchronousOperationsWindow{
			MaxInvokedOperations:   async.MaxInvokedOperations,
			MaxPerformedOperations: async.MaxPerformedOperations,
		}
	}

	// Role selections
	for _, rs := range assoc.RoleSelections {
		rq.UserInformation.SCPSCURoleSelections = append(rq.UserInformation.SCPSCURoleSelections, pdu.SCPSCURoleSelection{
			SOPClassUID: rs.SOPClassUID,
			SCURole:     rs.SCURole,
			SCPRole:     rs.SCPRole,
		})
	}

	// Extended negotiations
	for _, en := range assoc.ExtendedNegotiations {
		if en == nil {
			continue
		}
		if shouldEmitApplicationInfo(en.SOPClassUID, en.RequestedApplicationInfo) {
			rq.UserInformation.ExtendedNegotiations = append(rq.UserInformation.ExtendedNegotiations, pdu.ExtendedNegotiation{
				SOPClassUID:         en.SOPClassUID,
				ServiceClassAppInfo: slices.Clone(en.RequestedApplicationInfo),
			})
		}
		if en.HasCommonExtendedNegotiation() {
			rq.UserInformation.CommonExtendedNegotiations = append(
				rq.UserInformation.CommonExtendedNegotiations,
				pdu.CommonExtendedNegotiation{
					SOPClassUID:                en.SOPClassUID,
					ServiceClassUID:            en.ServiceClassUID,
					RelatedGeneralSOPClassUIDs: append([]string(nil), en.RelatedGeneralSOPClassUIDs...),
				},
			)
		}
	}

	// User identity. Copy the slices and drop an identity the peer would
	// reject (PS3.7 Table D.3-14), matching FromAAssociateRQ.
	rq.UserInformation.UserIdentity = assoc.UserIdentity.toPDU()

	return rq
}
