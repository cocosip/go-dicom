// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package dimse

import (
	"fmt"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/network/status"
)

// NGetRequest represents an N-GET-RQ message.
// N-GET is used to retrieve attribute values from a managed SOP Instance.
type NGetRequest struct {
	*BaseRequest
	requestedSOPClassUID    string
	requestedSOPInstanceUID string
	attributeIdentifierList []*tag.Tag // Optional list of specific attributes to retrieve
}

// NewNGetRequest creates a new N-GET-RQ message.
// The MessageID will be automatically assigned by the Association/Client when sending.
//
// Parameters:
//   - requestedSOPClassUID: The SOP Class UID of the managed object
//   - requestedSOPInstanceUID: The SOP Instance UID of the managed object
//   - attributeIdentifierList: Optional list of attribute tags to retrieve (nil = all attributes)
func NewNGetRequest(
	requestedSOPClassUID string,
	requestedSOPInstanceUID string,
	attributeIdentifierList []*tag.Tag,
) *NGetRequest {
	// Create command dataset with MessageID=0 (unassigned)
	command := CreateCommandDataset(uint16(CommandNGetRQ), 0)

	// Set requested SOP Class UID and Instance UID
	_ = command.Add(element.NewString(tag.RequestedSOPClassUID, vr.UI, []string{requestedSOPClassUID}))
	_ = command.Add(element.NewString(tag.RequestedSOPInstanceUID, vr.UI, []string{requestedSOPInstanceUID}))

	// Set attribute identifier list if provided. A nil tag in the caller's list is
	// rejected by the element constructor rather than encoded as (0000,0000).
	if len(attributeIdentifierList) > 0 {
		if elem, err := element.NewAttributeTag(tag.AttributeIdentifierList, attributeIdentifierList); err == nil {
			_ = command.Add(elem)
		}
	}

	// CommandDataSetType - no dataset in request
	_ = command.AddOrUpdate(element.NewUnsignedShort(tag.CommandDataSetType, []uint16{0x0101}))

	return &NGetRequest{
		BaseRequest:             NewBaseRequest(command, nil),
		requestedSOPClassUID:    requestedSOPClassUID,
		requestedSOPInstanceUID: requestedSOPInstanceUID,
		attributeIdentifierList: attributeIdentifierList,
	}
}

// RequestedSOPClassUID returns the requested SOP Class UID.
func (r *NGetRequest) RequestedSOPClassUID() string {
	return r.requestedSOPClassUID
}

// RequestedSOPInstanceUID returns the requested SOP Instance UID.
func (r *NGetRequest) RequestedSOPInstanceUID() string {
	return r.requestedSOPInstanceUID
}

// AttributeIdentifierList returns the list of requested attributes.
// Returns nil if all attributes are requested.
func (r *NGetRequest) AttributeIdentifierList() []*tag.Tag {
	return r.attributeIdentifierList
}

// String returns a human-readable representation.
func (r *NGetRequest) String() string {
	attrInfo := "all attributes"
	if len(r.attributeIdentifierList) > 0 {
		attrInfo = fmt.Sprintf("%d specific attributes", len(r.attributeIdentifierList))
	}
	return fmt.Sprintf("N-GET-RQ [MessageID=%d, SOP Class=%s, SOP Instance=%s, %s]",
		r.MessageID(), r.requestedSOPClassUID, r.requestedSOPInstanceUID, attrInfo)
}

// NGetResponse represents an N-GET-RSP message.
type NGetResponse struct {
	*BaseResponse
	statusCode                uint16
	affectedSOPClassUID       string
	affectedSOPInstanceUID    string
	messageIDBeingRespondedTo uint16
}

// NewNGetResponse creates a new N-GET-RSP message.
//
// Parameters:
//   - messageIDBeingRespondedTo: MessageID of the request being responded to
//   - s: Status (use status.NGetSuccess, etc.)
//   - affectedSOPClassUID: The SOP Class UID
//   - affectedSOPInstanceUID: The SOP Instance UID
//   - attributeList: Dataset containing the requested attribute values. It is
//     attached on Success and on Warning 0x0107 (Attribute List Error), which
//     carries the attributes that could actually be read (PS3.7 10.1.2).
func NewNGetResponse(
	messageIDBeingRespondedTo uint16,
	s *status.Status,
	affectedSOPClassUID string,
	affectedSOPInstanceUID string,
	attributeList *dataset.Dataset,
) *NGetResponse {
	s = resolveStatus(s)
	command := createNResponseCommand(uint16(CommandNGetRSP), messageIDBeingRespondedTo,
		s, affectedSOPClassUID, affectedSOPInstanceUID, attributeList, true)
	return &NGetResponse{
		BaseResponse:              NewBaseResponse(command, nResponseData(s, attributeList, true)),
		statusCode:                s.Code,
		affectedSOPClassUID:       affectedSOPClassUID,
		affectedSOPInstanceUID:    affectedSOPInstanceUID,
		messageIDBeingRespondedTo: messageIDBeingRespondedTo,
	}
}

// NewNGetResponseSuccess creates a successful N-GET-RSP message.
func NewNGetResponseSuccess(
	messageIDBeingRespondedTo uint16,
	affectedSOPClassUID string,
	affectedSOPInstanceUID string,
	attributeList *dataset.Dataset,
) *NGetResponse {
	return NewNGetResponse(messageIDBeingRespondedTo, status.NGetSuccess, affectedSOPClassUID,
		affectedSOPInstanceUID, attributeList)
}

// StatusCode returns the status code.
func (r *NGetResponse) StatusCode() uint16 {
	return r.statusCode
}

// AffectedSOPClassUID returns the affected SOP Class UID.
func (r *NGetResponse) AffectedSOPClassUID() string {
	return r.affectedSOPClassUID
}

// AffectedSOPInstanceUID returns the affected SOP Instance UID.
func (r *NGetResponse) AffectedSOPInstanceUID() string {
	return r.affectedSOPInstanceUID
}

// HasAttributeList returns true if this response contains an attribute list dataset.
func (r *NGetResponse) HasAttributeList() bool {
	return r.data != nil
}

// String returns a human-readable representation.
func (r *NGetResponse) String() string {
	st := r.Status()
	hasData := "no attributes"
	if r.HasAttributeList() {
		hasData = "with attributes"
	}
	return fmt.Sprintf("N-GET-RSP [MessageID=%d, Status=%s (0x%04X), %s]",
		r.MessageIDBeingRespondedTo(), st.State, r.statusCode, hasData)
}

// nResponseData returns the attribute list that may be attached to an
// N-GET-RSP, N-SET-RSP or N-CREATE-RSP. PS3.7 10.1.2 (N-GET) allows the list on
// Success and on Warning 0x0107 (Attribute List Error), where it carries the
// attributes that could be read. N-SET and N-CREATE may only attach it on
// Success (PS3.7 10.1.3).
func nResponseData(s *status.Status, attributeList *dataset.Dataset, allowAttributeListError bool) *dataset.Dataset {
	if attributeList == nil {
		return nil
	}
	if s.IsSuccess() {
		return attributeList
	}
	if allowAttributeListError && s.Code == status.AttributeListError.Code {
		return attributeList
	}
	return nil
}

// createNResponseCommand is a helper function to create N-GET-RSP or N-SET-RSP command datasets.
// This eliminates code duplication between NewNGetResponse and NewNSetResponse.
func createNResponseCommand(
	commandType uint16,
	messageIDBeingRespondedTo uint16,
	s *status.Status,
	affectedSOPClassUID string,
	affectedSOPInstanceUID string,
	attributeList *dataset.Dataset,
	allowAttributeListError bool,
) *dataset.Dataset {
	command := CreateCommandDataset(commandType, 0)
	_ = command.Add(element.NewString(tag.AffectedSOPClassUID, vr.UI, []string{affectedSOPClassUID}))
	_ = command.Add(element.NewString(tag.AffectedSOPInstanceUID, vr.UI, []string{affectedSOPInstanceUID}))
	_ = command.Add(element.NewUnsignedShort(tag.MessageIDBeingRespondedTo, []uint16{messageIDBeingRespondedTo}))
	_ = command.Add(element.NewUnsignedShort(tag.Status, []uint16{s.Code}))
	if nResponseData(s, attributeList, allowAttributeListError) != nil {
		_ = command.AddOrUpdate(element.NewUnsignedShort(tag.CommandDataSetType, []uint16{0x0001}))
	} else {
		_ = command.AddOrUpdate(element.NewUnsignedShort(tag.CommandDataSetType, []uint16{0x0101}))
	}
	return command
}
