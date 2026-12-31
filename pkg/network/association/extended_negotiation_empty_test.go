// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package association

import (
	"bytes"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/network/pdu"
)

func checkAppInfo(t *testing.T, name string, got, want []byte) {
	t.Helper()
	if (got == nil) != (want == nil) || !bytes.Equal(got, want) {
		t.Fatalf("%s = %#v, want %#v", name, got, want)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestExtendedNegotiationApplicationInfo(t *testing.T) {
	for _, info := range [][]byte{nil, {}, {1, 0, 1}} {
		negotiation := NewExtendedNegotiation(testExtendedSOPClassUID, info)
		checkAppInfo(t, "requested", negotiation.RequestedApplicationInfo, info)
		negotiation.AcceptApplicationInfo(info)
		checkAppInfo(t, "accepted", negotiation.AcceptedApplicationInfo, info)
		clone := negotiation.Clone()
		checkAppInfo(t, "clone requested", clone.RequestedApplicationInfo, info)
		checkAppInfo(t, "clone accepted", clone.AcceptedApplicationInfo, info)
	}
	input := []byte{1, 0, 1}
	negotiation := NewExtendedNegotiation(testExtendedSOPClassUID, input)
	negotiation.AcceptApplicationInfo(input)
	input[0] = 9
	checkAppInfo(t, "constructor owns", negotiation.RequestedApplicationInfo, []byte{1, 0, 1})
	checkAppInfo(t, "accept owns", negotiation.AcceptedApplicationInfo, []byte{1, 0, 1})
}

func TestAddExtendedNegotiationMerge(t *testing.T) {
	common := NewCommonExtendedNegotiation(testExtendedSOPClassUID, testExtendedServiceClassUID, testRelatedGeneralSOPClassUID1)
	existing := func() *ExtendedNegotiation {
		n := NewExtendedNegotiation(testExtendedSOPClassUID, []byte{1, 1})
		n.AcceptApplicationInfo([]byte{1, 0})
		return n
	}
	tests := []struct {
		name                        string
		add                         []*ExtendedNegotiation
		wantRequested, wantAccepted []byte
	}{
		{"empty replaces", []*ExtendedNegotiation{existing(), {SOPClassUID: testExtendedSOPClassUID, RequestedApplicationInfo: []byte{}, AcceptedApplicationInfo: []byte{}}}, []byte{}, []byte{}},
		{"nil keeps", []*ExtendedNegotiation{existing(), {SOPClassUID: testExtendedSOPClassUID}}, []byte{1, 1}, []byte{1, 0}},
		{"nonempty replaces", []*ExtendedNegotiation{existing(), {SOPClassUID: testExtendedSOPClassUID, RequestedApplicationInfo: []byte{2}, AcceptedApplicationInfo: []byte{3}}}, []byte{2}, []byte{3}},
		{"common after empty", []*ExtendedNegotiation{NewExtendedNegotiation(testExtendedSOPClassUID, []byte{}), common}, []byte{}, nil},
		{"empty after common", []*ExtendedNegotiation{NewCommonExtendedNegotiation(testExtendedSOPClassUID, testExtendedServiceClassUID, testRelatedGeneralSOPClassUID1), NewExtendedNegotiation(testExtendedSOPClassUID, []byte{})}, []byte{}, nil},
	}
	for _, tt := range tests {
		assoc := NewAssociation("EXTSCU", "EXTSCP")
		for _, n := range tt.add {
			assoc.AddExtendedNegotiation(n)
		}
		merged := assoc.FindExtendedNegotiation(testExtendedSOPClassUID)
		checkAppInfo(t, tt.name+" requested", merged.RequestedApplicationInfo, tt.wantRequested)
		checkAppInfo(t, tt.name+" accepted", merged.AcceptedApplicationInfo, tt.wantAccepted)
	}
}

func newExtendedTestAssociation(t *testing.T, negotiation *ExtendedNegotiation) *Association {
	t.Helper()
	assoc := NewAssociation("EXTSCU", "EXTSCP")
	assoc.AddExtendedNegotiation(negotiation)
	must(t, assoc.AddPresentationContext(NewPresentationContext(1, testStorageSOPClassUID, transfer.ExplicitVRLittleEndian)))
	return assoc
}

func TestExtendedNegotiationRQRoundTrip(t *testing.T) {
	tests := []struct {
		name          string
		negotiation   *ExtendedNegotiation
		items, common int
		appInfo       []byte
	}{
		{"nil omits", NewExtendedNegotiation(testExtendedSOPClassUID, nil), 0, 0, nil},
		{"empty present", NewExtendedNegotiation(testExtendedSOPClassUID, []byte{}), 1, 0, []byte{}},
		{"nonempty present", NewExtendedNegotiation(testExtendedSOPClassUID, []byte{1, 0, 1}), 1, 0, []byte{1, 0, 1}},
		{"common-only omits", NewCommonExtendedNegotiation(testExtendedSOPClassUID, testExtendedServiceClassUID, testRelatedGeneralSOPClassUID1), 0, 1, nil},
	}
	for _, tt := range tests {
		encoded, err := ToAAssociateRQ(newExtendedTestAssociation(t, tt.negotiation)).Encode()
		must(t, err)
		decoded := &pdu.AAssociateRQ{}
		must(t, decoded.Decode(encoded))
		ui := decoded.UserInformation
		if len(ui.ExtendedNegotiations) != tt.items || len(ui.CommonExtendedNegotiations) != tt.common {
			t.Fatalf("%s: RQ counts = %d/%d, want %d/%d", tt.name, len(ui.ExtendedNegotiations), len(ui.CommonExtendedNegotiations), tt.items, tt.common)
		}
		if tt.items == 1 {
			checkAppInfo(t, tt.name+" RQ app info", ui.ExtendedNegotiations[0].ServiceClassAppInfo, tt.appInfo)
		}
		negotiation := FromAAssociateRQ(decoded, transfer.NewRegistry()).FindExtendedNegotiation(testExtendedSOPClassUID)
		if (negotiation == nil) != (tt.items+tt.common == 0) {
			t.Fatalf("%s: round-trip negotiation = %#v", tt.name, negotiation)
		}
		if negotiation != nil {
			checkAppInfo(t, tt.name+" round-trip requested", negotiation.RequestedApplicationInfo, tt.appInfo)
		}
	}
	rq := pdu.NewAAssociateRQ()
	rq.UserInformation.ExtendedNegotiations = []pdu.ExtendedNegotiation{{SOPClassUID: testExtendedSOPClassUID}}
	present := FromAAssociateRQ(rq, transfer.NewRegistry()).FindExtendedNegotiation(testExtendedSOPClassUID)
	if present == nil {
		t.Fatal("present RQ item was dropped")
	}
	checkAppInfo(t, "hand-built RQ item", present.RequestedApplicationInfo, []byte{})
}

func TestExtendedNegotiationACRoundTripAndUnsolicited(t *testing.T) {
	tests := []struct {
		name                string
		negotiation         *ExtendedNegotiation
		accept, unsolicited []byte
		items, wire         int
		accepted            []byte
	}{
		{"explicit empty", NewExtendedNegotiation(testExtendedSOPClassUID, []byte{}), []byte{}, nil, 1, 1, []byte{}},
		{"nonempty", NewExtendedNegotiation(testExtendedSOPClassUID, []byte{}), []byte{1, 0, 1}, nil, 1, 1, []byte{1, 0, 1}},
		{"omitted", NewExtendedNegotiation(testExtendedSOPClassUID, []byte{}), nil, nil, 0, 0, nil},
		{"nil request omits", NewExtendedNegotiation(testExtendedSOPClassUID, nil), []byte{1, 0, 1}, nil, 0, 0, nil},
		{"common-only omits", NewCommonExtendedNegotiation(testExtendedSOPClassUID, testExtendedServiceClassUID, testRelatedGeneralSOPClassUID1), []byte{1, 0, 1}, nil, 0, 0, nil},
		{"unsolicited absent ignored", nil, nil, []byte{1, 0, 1}, 0, 1, nil},
		{"unsolicited common-only ignored", NewCommonExtendedNegotiation(testExtendedSOPClassUID, testExtendedServiceClassUID, testRelatedGeneralSOPClassUID1), nil, []byte{1, 0, 1}, 0, 1, nil},
	}
	for _, tt := range tests {
		assoc := newExtendedTestAssociation(t, tt.negotiation)
		assoc.PresentationContexts[0].Accept(transfer.ExplicitVRLittleEndian)
		if tt.accept != nil {
			assoc.FindExtendedNegotiation(testExtendedSOPClassUID).AcceptApplicationInfo(tt.accept)
		}
		ac := ToAAssociateACWithMaxPDULength(assoc, assoc.MaxPDULength)
		if got := ac.UserInformation.ExtendedNegotiations; len(got) != tt.items {
			t.Fatalf("%s: AC items = %#v, want %d", tt.name, got, tt.items)
		} else if tt.items == 1 {
			checkAppInfo(t, tt.name+" AC app info", got[0].ServiceClassAppInfo, tt.accepted)
		}
		if tt.unsolicited != nil {
			ac.UserInformation.ExtendedNegotiations = append(ac.UserInformation.ExtendedNegotiations, pdu.ExtendedNegotiation{SOPClassUID: testExtendedSOPClassUID, ServiceClassAppInfo: tt.unsolicited})
		}
		encoded, err := ac.Encode()
		must(t, err)
		decoded := &pdu.AAssociateAC{}
		must(t, decoded.Decode(encoded))
		if got := decoded.UserInformation.ExtendedNegotiations; len(got) != tt.wire {
			t.Fatalf("%s: decoded AC items = %#v, want %d", tt.name, got, tt.wire)
		}
		registry := transfer.NewRegistry()
		request := FromAAssociateRQ(ToAAssociateRQ(assoc), registry)
		must(t, ApplyAAssociateAC(request, decoded, registry))
		got := request.FindExtendedNegotiation(testExtendedSOPClassUID)
		if got == nil {
			if tt.accepted != nil {
				t.Fatalf("%s: applied association lost negotiation", tt.name)
			}
			continue
		}
		checkAppInfo(t, tt.name+" applied accepted", got.AcceptedApplicationInfo, tt.accepted)
	}
	request := NewAssociation("EXTSCU", "EXTSCP")
	request.AddExtendedNegotiation(NewExtendedNegotiation(testExtendedSOPClassUID, []byte{}))
	ac := pdu.NewAAssociateAC()
	ac.UserInformation.ExtendedNegotiations = []pdu.ExtendedNegotiation{{SOPClassUID: testExtendedSOPClassUID}}
	must(t, ApplyAAssociateAC(request, ac, transfer.NewRegistry()))
	checkAppInfo(t, "hand-built AC item", request.FindExtendedNegotiation(testExtendedSOPClassUID).AcceptedApplicationInfo, []byte{})
}

const (
	testQuerySOPClassUID          = "1.2.840.10008.5.1.4.1.2.1.1"
	testSimilarPrivateSOPClassUID = "1.2.840.100080.1.2.3"
)

func TestExtendedNegotiationEmissionPolicy(t *testing.T) {
	tests := []struct {
		name        string
		sopClassUID string
		appInfo     []byte
		wantEmit    bool
	}{
		{"standard CT empty omits", testStorageSOPClassUID, []byte{}, false},
		{"standard query empty omits", testQuerySOPClassUID, []byte{}, false},
		{"similar private prefix empty emits", testSimilarPrivateSOPClassUID, []byte{}, true},
		{"nil omits", testStorageSOPClassUID, nil, false},
		{"private explicit empty emits", testExtendedSOPClassUID, []byte{}, true},
		{"standard nonempty emits unchanged", testStorageSOPClassUID, []byte{1, 0, 1}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assoc := NewAssociation("EXTSCU", "EXTSCP")
			assoc.AddExtendedNegotiation(NewExtendedNegotiation(tt.sopClassUID, tt.appInfo))
			must(t, assoc.AddPresentationContext(NewPresentationContext(1, tt.sopClassUID, transfer.ExplicitVRLittleEndian)))
			assoc.PresentationContexts[0].Accept(transfer.ExplicitVRLittleEndian)
			assoc.FindExtendedNegotiation(tt.sopClassUID).AcceptApplicationInfo(tt.appInfo)

			wantCount := 0
			if tt.wantEmit {
				wantCount = 1
			}
			rq := ToAAssociateRQ(assoc)
			if got := len(rq.UserInformation.ExtendedNegotiations); got != wantCount {
				t.Fatalf("RQ extended negotiations = %#v, want %d item(s)", rq.UserInformation.ExtendedNegotiations, wantCount)
			}
			ac := ToAAssociateACWithMaxPDULength(assoc, assoc.MaxPDULength)
			if got := len(ac.UserInformation.ExtendedNegotiations); got != wantCount {
				t.Fatalf("AC extended negotiations = %#v, want %d item(s)", ac.UserInformation.ExtendedNegotiations, wantCount)
			}
			if tt.wantEmit {
				if rq.UserInformation.ExtendedNegotiations[0].SOPClassUID != tt.sopClassUID {
					t.Fatalf("RQ SOPClassUID = %q, want %q", rq.UserInformation.ExtendedNegotiations[0].SOPClassUID, tt.sopClassUID)
				}
				checkAppInfo(t, "RQ app info", rq.UserInformation.ExtendedNegotiations[0].ServiceClassAppInfo, tt.appInfo)
				checkAppInfo(t, "AC app info", ac.UserInformation.ExtendedNegotiations[0].ServiceClassAppInfo, tt.appInfo)
			}
		})
	}
}

func TestExtendedNegotiationLegacyStandardEmptyPreservedAndResponseWithheld(t *testing.T) {
	registry := transfer.NewRegistry()
	for _, sopClassUID := range []string{testStorageSOPClassUID, testQuerySOPClassUID} {
		t.Run(sopClassUID, func(t *testing.T) {
			rq := pdu.NewAAssociateRQ()
			rq.PresentationContexts = []pdu.PresentationContextRQ{{
				ID:               1,
				AbstractSyntax:   sopClassUID,
				TransferSyntaxes: []string{testExplicitVRLittleEndianUID},
			}}
			rq.UserInformation.ExtendedNegotiations = []pdu.ExtendedNegotiation{{
				SOPClassUID:         sopClassUID,
				ServiceClassAppInfo: []byte{},
			}}

			assoc := FromAAssociateRQ(rq, registry)
			negotiation := assoc.FindExtendedNegotiation(sopClassUID)
			if negotiation == nil {
				t.Fatal("legacy standard-root RQ item was dropped")
			}
			checkAppInfo(t, "inbound requested", negotiation.RequestedApplicationInfo, []byte{})
			if got := ToAAssociateRQ(assoc).UserInformation.ExtendedNegotiations; len(got) != 0 {
				t.Fatalf("legacy standard-root empty offer was re-emitted: %#v", got)
			}

			assoc.PresentationContexts[0].Accept(transfer.ExplicitVRLittleEndian)
			negotiation.AcceptApplicationInfo([]byte{1, 0, 1})
			if got := ToAAssociateACWithMaxPDULength(assoc, assoc.MaxPDULength).UserInformation.ExtendedNegotiations; len(got) != 0 {
				t.Fatalf("proactively responded to legacy standard-root empty offer: %#v", got)
			}
			negotiation.AcceptApplicationInfo(nil)

			ac := pdu.NewAAssociateAC()
			ac.PresentationContexts = []pdu.PresentationContextAC{{
				ID:             1,
				Result:         pdu.ResultAcceptance,
				TransferSyntax: testExplicitVRLittleEndianUID,
			}}
			ac.UserInformation.ExtendedNegotiations = []pdu.ExtendedNegotiation{{
				SOPClassUID:         sopClassUID,
				ServiceClassAppInfo: []byte{1, 0, 1},
			}}
			must(t, ApplyAAssociateAC(assoc, ac, registry))
			checkAppInfo(t, "withheld accepted", negotiation.AcceptedApplicationInfo, nil)
		})
	}
}

func TestExtendedNegotiationProposedStandardOfferPreservesLegacyEmptyAC(t *testing.T) {
	registry := transfer.NewRegistry()
	rq := pdu.NewAAssociateRQ()
	rq.PresentationContexts = []pdu.PresentationContextRQ{{
		ID:               1,
		AbstractSyntax:   testStorageSOPClassUID,
		TransferSyntaxes: []string{testExplicitVRLittleEndianUID},
	}}
	rq.UserInformation.ExtendedNegotiations = []pdu.ExtendedNegotiation{{
		SOPClassUID:         testStorageSOPClassUID,
		ServiceClassAppInfo: []byte{1, 0, 1},
	}}
	assoc := FromAAssociateRQ(rq, registry)
	ac := pdu.NewAAssociateAC()
	ac.PresentationContexts = []pdu.PresentationContextAC{{
		ID:             1,
		Result:         pdu.ResultAcceptance,
		TransferSyntax: testExplicitVRLittleEndianUID,
	}}
	ac.UserInformation.ExtendedNegotiations = []pdu.ExtendedNegotiation{{
		SOPClassUID:         testStorageSOPClassUID,
		ServiceClassAppInfo: []byte{},
	}}
	must(t, ApplyAAssociateAC(assoc, ac, registry))
	negotiation := assoc.FindExtendedNegotiation(testStorageSOPClassUID)
	if negotiation == nil {
		t.Fatal("proposed standard-root negotiation was dropped")
	}
	checkAppInfo(t, "accepted legacy empty", negotiation.AcceptedApplicationInfo, []byte{})
}
