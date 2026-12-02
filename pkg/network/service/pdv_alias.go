// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package service

import "github.com/cocosip/go-dicom/pkg/network/pdu"

// PDV is one Presentation Data Value of a P-DATA-TF PDU. The P-DATA-TF value
// codec is a DUL-layer concern, so the implementation now lives in
// pkg/network/pdu.
//
// Deprecated: use pdu.PDV. The declarations in this file keep the previously
// published service API working and are removed in the next major version.
type PDV = pdu.PDV

// DecodePDV decodes a PDV from bytes.
//
// Deprecated: use pdu.DecodePDV.
func DecodePDV(data []byte) (*PDV, error) { return pdu.DecodePDV(data) }

// CreatePDataTFPDU creates a P-DATA-TF PDU from a list of PDVs.
//
// Deprecated: use pdu.CreatePDataTFPDU.
func CreatePDataTFPDU(pdvs []*PDV) (*pdu.RawPDU, error) { return pdu.CreatePDataTFPDU(pdvs) }

// ParsePDataTFPDU parses PDVs from a P-DATA-TF PDU.
//
// Deprecated: use pdu.ParsePDataTFPDU.
func ParsePDataTFPDU(p *pdu.RawPDU) ([]*PDV, error) { return pdu.ParsePDataTFPDU(p) }

// FragmentData fragments data into PDVs that fit the maximum PDU length.
//
// Deprecated: use pdu.FragmentData.
func FragmentData(data []byte, contextID byte, isCommand bool, maxPDULength uint32) []*PDV {
	return pdu.FragmentData(data, contextID, isCommand, maxPDULength)
}
