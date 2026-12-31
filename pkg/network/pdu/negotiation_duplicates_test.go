// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package pdu

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func appendNegotiationItems(first, second []byte) []byte {
	return append(append([]byte(nil), first...), second...)
}

func rawExtendedItem(uid string, appInfo []byte) []byte {
	data := make([]byte, 2, 2+len(uid)+len(appInfo))
	binary.BigEndian.PutUint16(data, uint16(len(uid)))
	data = append(data, uid...)
	data = append(data, appInfo...)
	return encodeTestItem(ItemTypeExtendedNegotiation, data)
}

func rawCommonExtendedItem(sopClassUID, serviceClassUID string, related ...string) []byte {
	var data, relatedData bytes.Buffer
	writeUID := func(w *bytes.Buffer, uid string) {
		_ = binary.Write(w, binary.BigEndian, uint16(len(uid)))
		w.WriteString(uid)
	}
	writeUID(&data, sopClassUID)
	writeUID(&data, serviceClassUID)
	for _, uid := range related {
		writeUID(&relatedData, uid)
	}
	_ = binary.Write(&data, binary.BigEndian, uint16(relatedData.Len()))
	data.Write(relatedData.Bytes())
	return encodeTestItem(ItemTypeCommonExtendedNegotiation, data.Bytes())
}

func mustDecodeUserInformation(t *testing.T, data []byte, request bool) *UserInformation {
	t.Helper()
	ui, err := decodeUserInformationItems(data, request, nil)
	if err != nil {
		t.Fatalf("request=%v: decodeUserInformationItems() error = %v", request, err)
	}
	return ui
}

func TestDecodeCoalescesIdenticalNegotiationSubItems(t *testing.T) {
	roleData := appendNegotiationItems(encodeRoleSelectionTestItem(t, testCTImageStorageUID+"\x00", 1, 0), encodeRoleSelectionTestItem(t, testCTImageStorageUID+" ", 1, 0))
	appInfo := []byte{0x01, 0x00, 0x20}
	extData := appendNegotiationItems(rawExtendedItem(testExtendedSOPClassUID+"\x00", appInfo), rawExtendedItem(testExtendedSOPClassUID+" ", appInfo))
	for _, request := range []bool{true, false} {
		ui := mustDecodeUserInformation(t, roleData, request)
		if got := ui.SCPSCURoleSelections; len(got) != 1 || got[0].SOPClassUID != testCTImageStorageUID || got[0].SCURole != 1 || got[0].SCPRole != 0 {
			t.Fatalf("request=%v: role selections = %#v", request, got)
		}
		ui = mustDecodeUserInformation(t, extData, request)
		if got := ui.ExtendedNegotiations; len(got) != 1 || got[0].SOPClassUID != testExtendedSOPClassUID || !bytes.Equal(got[0].ServiceClassAppInfo, appInfo) {
			t.Fatalf("request=%v: extended negotiations = %#v", request, got)
		}
	}
	emptyData := appendNegotiationItems(rawExtendedItem(testExtendedSOPClassUID, nil), rawExtendedItem(testExtendedSOPClassUID+"\x00", []byte{}))
	ui := mustDecodeUserInformation(t, emptyData, true)
	if got := ui.ExtendedNegotiations; len(got) != 1 || got[0].ServiceClassAppInfo == nil || len(got[0].ServiceClassAppInfo) != 0 {
		t.Fatalf("empty app info = %#v, want one non-nil empty value", got)
	}
	commonData := appendNegotiationItems(
		rawCommonExtendedItem(testExtendedSOPClassUID+"\x00", testExtendedServiceClassUID+" ", testRelatedGeneralSOPClassUID1+" "),
		rawCommonExtendedItem(testExtendedSOPClassUID+" ", testExtendedServiceClassUID+"\x00", testRelatedGeneralSOPClassUID1+"\x00"),
	)
	ui = mustDecodeUserInformation(t, commonData, true)
	if got := ui.CommonExtendedNegotiations; len(got) != 1 || got[0].SOPClassUID != testExtendedSOPClassUID ||
		got[0].ServiceClassUID != testExtendedServiceClassUID || len(got[0].RelatedGeneralSOPClassUIDs) != 1 ||
		got[0].RelatedGeneralSOPClassUIDs[0] != testRelatedGeneralSOPClassUID1 {
		t.Fatalf("common extended negotiations = %#v", got)
	}
	both := appendNegotiationItems(rawExtendedItem(testExtendedSOPClassUID, appInfo), rawCommonExtendedItem(testExtendedSOPClassUID, testExtendedServiceClassUID))
	ui = mustDecodeUserInformation(t, both, true)
	if len(ui.ExtendedNegotiations) != 1 || len(ui.CommonExtendedNegotiations) != 1 {
		t.Fatalf("distinct 0x56/0x57 = %#v", ui)
	}
}

func TestDecodeRejectsAmbiguousNegotiationSubItems(t *testing.T) {
	tests := []struct {
		name string
		ac   bool
		data []byte
	}{
		{"role conflict", true, appendNegotiationItems(encodeRoleSelectionTestItem(t, testCTImageStorageUID, 1, 0), encodeRoleSelectionTestItem(t, testCTImageStorageUID, 1, 1))},
		{"role invalid flag", true, encodeRoleSelectionTestItem(t, testCTImageStorageUID, 2, 0)},
		{"role truncated", true, encodeTestItem(ItemTypeSCPSCURoleSelection, []byte{0, 8, '1'})},
		{"role empty UID", true, encodeRoleSelectionTestItem(t, " \x00", 1, 0)},
		{"extended conflicting app info", false, appendNegotiationItems(rawExtendedItem(testExtendedSOPClassUID, []byte{1, 0}), rawExtendedItem(testExtendedSOPClassUID, []byte{1, 0, 0}))},
		{"extended empty UID", false, rawExtendedItem(" \x00", []byte{1})},
		{"common conflicting service", false, appendNegotiationItems(rawCommonExtendedItem(testExtendedSOPClassUID, "4.5"), rawCommonExtendedItem(testExtendedSOPClassUID, "4.6"))},
		{"common conflicting related", false, appendNegotiationItems(rawCommonExtendedItem(testExtendedSOPClassUID, testExtendedServiceClassUID, testRelatedGeneralSOPClassUID1), rawCommonExtendedItem(testExtendedSOPClassUID, testExtendedServiceClassUID, testRelatedGeneralSOPClassUID2))},
		{"common truncated", false, encodeTestItem(ItemTypeCommonExtendedNegotiation, []byte{0, 3, '1'})},
		{"common empty SOP UID", false, rawCommonExtendedItem(" \x00", testExtendedServiceClassUID)},
		{"common empty related UID", false, rawCommonExtendedItem(testExtendedSOPClassUID, testExtendedServiceClassUID, " \x00")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := decodeUserInformationItems(tt.data, true, nil); err == nil {
				t.Fatalf("RQ decodeUserInformationItems() accepted %s", tt.name)
			}
			if tt.ac {
				if _, err := decodeUserInformationItems(tt.data, false, nil); err == nil {
					t.Fatalf("AC decodeUserInformationItems() accepted %s", tt.name)
				}
			}
		})
	}
}

func newNegotiationTestRQ() *AAssociateRQ {
	rq := NewAAssociateRQ()
	rq.CalledAETitle = testCalledAETitle
	rq.CallingAETitle = testCallingAETitle
	rq.PresentationContexts = testProposedContexts()
	return rq
}

func TestEncodeCoalescesAndNormalizesNegotiationSubItems(t *testing.T) {
	rq := newNegotiationTestRQ()
	rq.UserInformation.SCPSCURoleSelections = []SCPSCURoleSelection{
		{SOPClassUID: testCTImageStorageUID + "\x00", SCURole: 1},
		{SOPClassUID: testCTImageStorageUID + " ", SCURole: 1},
	}
	rq.UserInformation.ExtendedNegotiations = []ExtendedNegotiation{
		{SOPClassUID: testExtendedSOPClassUID + "\x00", ServiceClassAppInfo: []byte{1, 0, ' '}},
		{SOPClassUID: testExtendedSOPClassUID + " ", ServiceClassAppInfo: []byte{1, 0, ' '}},
	}
	rq.UserInformation.CommonExtendedNegotiations = []CommonExtendedNegotiation{
		{SOPClassUID: testExtendedSOPClassUID + "\x00", ServiceClassUID: testExtendedServiceClassUID + " ", RelatedGeneralSOPClassUIDs: []string{testRelatedGeneralSOPClassUID1 + " "}},
		{SOPClassUID: testExtendedSOPClassUID + " ", ServiceClassUID: testExtendedServiceClassUID + "\x00", RelatedGeneralSOPClassUIDs: []string{testRelatedGeneralSOPClassUID1 + "\x00"}},
	}
	raw, err := rq.Encode()
	if err != nil {
		t.Fatalf("Encode() error = %v", err)
	}
	if rq.UserInformation.SCPSCURoleSelections[0].SOPClassUID != testCTImageStorageUID+"\x00" ||
		rq.UserInformation.ExtendedNegotiations[0].SOPClassUID != testExtendedSOPClassUID+"\x00" ||
		rq.UserInformation.CommonExtendedNegotiations[0].RelatedGeneralSOPClassUIDs[0] != testRelatedGeneralSOPClassUID1+" " {
		t.Fatal("Encode() mutated caller-owned negotiation values")
	}
	decoded := &AAssociateRQ{}
	if err := decoded.Decode(raw); err != nil {
		t.Fatalf("Decode() error = %v", err)
	}
	ui := decoded.UserInformation
	if len(ui.SCPSCURoleSelections) != 1 || ui.SCPSCURoleSelections[0].SOPClassUID != testCTImageStorageUID {
		t.Fatalf("role selections = %#v", ui.SCPSCURoleSelections)
	}
	if len(ui.ExtendedNegotiations) != 1 || ui.ExtendedNegotiations[0].SOPClassUID != testExtendedSOPClassUID ||
		!bytes.Equal(ui.ExtendedNegotiations[0].ServiceClassAppInfo, []byte{1, 0, ' '}) {
		t.Fatalf("extended negotiations = %#v", ui.ExtendedNegotiations)
	}
	if got := ui.CommonExtendedNegotiations; len(got) != 1 || got[0].SOPClassUID != testExtendedSOPClassUID ||
		got[0].ServiceClassUID != testExtendedServiceClassUID || len(got[0].RelatedGeneralSOPClassUIDs) != 1 ||
		got[0].RelatedGeneralSOPClassUIDs[0] != testRelatedGeneralSOPClassUID1 {
		t.Fatalf("common extended negotiations = %#v", got)
	}
}

func TestEncodeRejectsInvalidOrConflictingNegotiationSubItems(t *testing.T) {
	tests := []struct {
		name   string
		roles  []SCPSCURoleSelection
		ext    []ExtendedNegotiation
		common []CommonExtendedNegotiation
	}{
		{"role conflict", []SCPSCURoleSelection{{SOPClassUID: testCTImageStorageUID, SCURole: 1}, {SOPClassUID: testCTImageStorageUID + "\x00", SCURole: 0}}, nil, nil},
		{"role SCU > 1", []SCPSCURoleSelection{{SOPClassUID: testCTImageStorageUID, SCURole: 2}}, nil, nil},
		{"role SCP > 1", []SCPSCURoleSelection{{SOPClassUID: testCTImageStorageUID, SCPRole: 2}}, nil, nil},
		{"extended conflicting app info", nil, []ExtendedNegotiation{{SOPClassUID: testExtendedSOPClassUID, ServiceClassAppInfo: []byte{1, 0}}, {SOPClassUID: testExtendedSOPClassUID + " ", ServiceClassAppInfo: []byte{1, 0, 0}}}, nil},
		{"common conflicting service", nil, nil, []CommonExtendedNegotiation{{SOPClassUID: testExtendedSOPClassUID, ServiceClassUID: testExtendedServiceClassUID}, {SOPClassUID: testExtendedSOPClassUID, ServiceClassUID: "4.6"}}},
		{"common conflicting related", nil, nil, []CommonExtendedNegotiation{{SOPClassUID: testExtendedSOPClassUID, ServiceClassUID: testExtendedServiceClassUID, RelatedGeneralSOPClassUIDs: []string{testRelatedGeneralSOPClassUID1}}, {SOPClassUID: testExtendedSOPClassUID + " ", ServiceClassUID: testExtendedServiceClassUID, RelatedGeneralSOPClassUIDs: []string{testRelatedGeneralSOPClassUID2}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rq := newNegotiationTestRQ()
			rq.UserInformation.SCPSCURoleSelections = tt.roles
			rq.UserInformation.ExtendedNegotiations = tt.ext
			rq.UserInformation.CommonExtendedNegotiations = tt.common
			if _, err := rq.Encode(); err == nil {
				t.Fatalf("Encode() accepted %s", tt.name)
			}
		})
	}
}
