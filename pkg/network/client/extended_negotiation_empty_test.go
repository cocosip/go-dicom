// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package client

import (
	"bytes"
	"testing"

	"github.com/cocosip/go-dicom/pkg/network/association"
)

const testPrivateExtendedSOPClassUID = "1.2.840.100080.1.2.3"

func TestWithExtendedNegotiationPreservesNilVersusEmptyApplicationInfo(t *testing.T) {
	tests := []struct {
		name                  string
		sopClassUID           string
		negotiation           *association.ExtendedNegotiation
		wantApp               []byte
		wantItems, wantCommon int
	}{
		{"private explicit empty", testPrivateExtendedSOPClassUID, association.NewExtendedNegotiation(testPrivateExtendedSOPClassUID, []byte{}), []byte{}, 1, 0},
		{"standard CT legacy empty omits item", testCTImageStorageUID, association.NewExtendedNegotiation(testCTImageStorageUID, []byte{}), []byte{}, 0, 0},
		{"non-empty control", testCTImageStorageUID, association.NewExtendedNegotiation(testCTImageStorageUID, []byte{1, 0, 1}), []byte{1, 0, 1}, 1, 0},
		{"nil omits item", testCTImageStorageUID, association.NewExtendedNegotiation(testCTImageStorageUID, nil), nil, 0, 0},
		{"common-only omits application item", testCTImageStorageUID, association.NewCommonExtendedNegotiation(testCTImageStorageUID, "1.2.3.4", "5.6", "7.8"), nil, 0, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := New(WithExtendedNegotiation(tt.negotiation))
			if err := c.AddPresentationContext(tt.sopClassUID, testExplicitVRLittleEndianUID); err != nil {
				t.Fatal(err)
			}
			rq := mustBuildAssociateRQ(t, c)
			if got := len(rq.UserInformation.ExtendedNegotiations); got != tt.wantItems {
				t.Fatalf("extended negotiations = %d, want %d", got, tt.wantItems)
			}
			if tt.wantItems == 1 {
				appInfo := rq.UserInformation.ExtendedNegotiations[0].ServiceClassAppInfo
				if appInfo == nil || !bytes.Equal(appInfo, tt.wantApp) {
					t.Fatalf("ServiceClassAppInfo = %#v, want non-nil %v", appInfo, tt.wantApp)
				}
			}
			if got := len(rq.UserInformation.CommonExtendedNegotiations); got != tt.wantCommon {
				t.Fatalf("common extended negotiations = %d, want %d", got, tt.wantCommon)
			}
			configured := c.GetConfig().ExtendedNegotiations
			if len(configured) != 1 || (configured[0].RequestedApplicationInfo == nil) != (tt.wantApp == nil) || !bytes.Equal(configured[0].RequestedApplicationInfo, tt.wantApp) {
				t.Fatalf("configured negotiation = %#v, want RequestedApplicationInfo %#v", configured, tt.wantApp)
			}
		})
	}
}

func TestWithExtendedNegotiationMergesEmptyApplicationInfoInEitherOrder(t *testing.T) {
	for _, order := range []struct {
		name             string
		applicationFirst bool
	}{{"application then common", true}, {"common then application", false}} {
		t.Run(order.name, func(t *testing.T) {
			application := association.NewExtendedNegotiation(testPrivateExtendedSOPClassUID, []byte{})
			common := association.NewCommonExtendedNegotiation(testPrivateExtendedSOPClassUID, "1.2.3.4", "5.6", "7.8")
			options := []Option{WithExtendedNegotiation(application), WithExtendedNegotiation(common)}
			if !order.applicationFirst {
				options[0], options[1] = options[1], options[0]
			}
			c := New(options...)
			if err := c.AddPresentationContext(testPrivateExtendedSOPClassUID, testExplicitVRLittleEndianUID); err != nil {
				t.Fatal(err)
			}
			common.RelatedGeneralSOPClassUIDs[0] = "changed"
			rq := mustBuildAssociateRQ(t, c)
			if got := rq.UserInformation.ExtendedNegotiations; len(got) != 1 || got[0].SOPClassUID != testPrivateExtendedSOPClassUID || got[0].ServiceClassAppInfo == nil || len(got[0].ServiceClassAppInfo) != 0 {
				t.Fatalf("extended negotiations = %#v, want one explicit empty item", got)
			}
			if got := rq.UserInformation.CommonExtendedNegotiations; len(got) != 1 || got[0].ServiceClassUID != "1.2.3.4" || len(got[0].RelatedGeneralSOPClassUIDs) != 2 || got[0].RelatedGeneralSOPClassUIDs[0] != "5.6" || got[0].RelatedGeneralSOPClassUIDs[1] != "7.8" {
				t.Fatalf("common extended negotiations = %#v", got)
			}
			configured := c.GetConfig().ExtendedNegotiations
			if len(configured) != 1 || configured[0].RequestedApplicationInfo == nil || len(configured[0].RequestedApplicationInfo) != 0 || configured[0].ServiceClassUID != "1.2.3.4" || len(configured[0].RelatedGeneralSOPClassUIDs) != 2 || configured[0].RelatedGeneralSOPClassUIDs[0] != "5.6" {
				t.Fatalf("configured negotiation = %#v", configured)
			}
		})
	}
}
