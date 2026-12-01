// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package service

import (
	"fmt"
	"strings"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/network/dimse"
	"github.com/cocosip/go-dicom/pkg/network/status"
)

// createMessageFromDatasets creates a DIMSE message from command and data datasets.
// This factory function examines the CommandField to determine the message type
// and constructs the appropriate request or response object.
func createMessageFromDatasets(commandDS, dataDS *dataset.Dataset) (dimse.Message, error) {
	// Get CommandField to determine message type
	commandField, err := commandDS.GetUInt16(tag.CommandField, 0)
	if err != nil {
		return nil, fmt.Errorf("failed to get CommandField: %w", err)
	}
	if err := validateMessageID(commandDS, dimse.CommandField(commandField)); err != nil {
		return nil, err
	}

	// Dispatch based on command type
	switch dimse.CommandField(commandField) {
	// C-ECHO
	case dimse.CommandCEchoRQ:
		return createCEchoRequest(commandDS)
	case dimse.CommandCEchoRSP:
		return createCEchoResponse(commandDS)

	// C-STORE
	case dimse.CommandCStoreRQ:
		return createCStoreRequest(commandDS, dataDS)
	case dimse.CommandCStoreRSP:
		return createCStoreResponse(commandDS)

	// C-FIND
	case dimse.CommandCFindRQ:
		return createCFindRequest(commandDS, dataDS)
	case dimse.CommandCFindRSP:
		return createCFindResponse(commandDS, dataDS)

	// C-GET
	case dimse.CommandCGetRQ:
		return createCGetRequest(commandDS, dataDS)
	case dimse.CommandCGetRSP:
		return createCGetResponse(commandDS)

	// C-MOVE
	case dimse.CommandCMoveRQ:
		return createCMoveRequest(commandDS, dataDS)
	case dimse.CommandCMoveRSP:
		return createCMoveResponse(commandDS)

	// N-EVENT-REPORT
	case dimse.CommandNEventReportRQ:
		return createNEventReportRequest(commandDS, dataDS)
	case dimse.CommandNEventReportRSP:
		return createNEventReportResponse(commandDS, dataDS)

	// N-GET
	case dimse.CommandNGetRQ:
		return createNGetRequest(commandDS)
	case dimse.CommandNGetRSP:
		return createNGetResponse(commandDS, dataDS)

	// N-SET
	case dimse.CommandNSetRQ:
		return createNSetRequest(commandDS, dataDS)
	case dimse.CommandNSetRSP:
		return createNSetResponse(commandDS, dataDS)

	// N-ACTION
	case dimse.CommandNActionRQ:
		return createNActionRequest(commandDS, dataDS)
	case dimse.CommandNActionRSP:
		return createNActionResponse(commandDS, dataDS)

	// N-CREATE
	case dimse.CommandNCreateRQ:
		return createNCreateRequest(commandDS, dataDS)
	case dimse.CommandNCreateRSP:
		return createNCreateResponse(commandDS, dataDS)

	// N-DELETE
	case dimse.CommandNDeleteRQ:
		return createNDeleteRequest(commandDS)
	case dimse.CommandNDeleteRSP:
		return createNDeleteResponse(commandDS)

	// C-CANCEL
	case dimse.CommandCCancelRQ:
		return dimse.NewCCancelRequestFromCommand(commandDS), nil

	default:
		return nil, fmt.Errorf("unsupported command type: 0x%04X", commandField)
	}
}

func validateMessageID(commandDS *dataset.Dataset, commandField dimse.CommandField) error {
	// C-CANCEL-RQ is the one request that carries MessageIDBeingRespondedTo
	// (PS3.7 9.3.5); every other request carries MessageID.
	field := tag.MessageIDBeingRespondedTo
	if commandField != dimse.CommandCCancelRQ && commandField.IsRequest() {
		field = tag.MessageID
	}
	messageID, err := commandDS.GetUInt16(field, 0)
	if err != nil {
		return fmt.Errorf("failed to get MessageID: %w", err)
	}
	if messageID == 0 {
		return fmt.Errorf("invalid MessageID 0 for %s", commandField)
	}
	return nil
}

func requiredString(commandDS *dataset.Dataset, fieldName string, fieldTag *tag.Tag) (string, error) {
	value, ok := commandDS.GetString(fieldTag)
	if !ok {
		return "", fmt.Errorf("%s not found", fieldName)
	}
	// A present but zero-length element is still a missing required value: it
	// must not be accepted (and echoed back) as if it were negotiated.
	value = strings.TrimSpace(value)
	if value == "" {
		return "", fmt.Errorf("%s is empty", fieldName)
	}
	return value, nil
}

func requiredUInt16(commandDS *dataset.Dataset, fieldName string, fieldTag *tag.Tag) (uint16, error) {
	value, err := commandDS.GetUInt16(fieldTag, 0)
	if err != nil {
		return 0, fmt.Errorf("failed to get %s: %w", fieldName, err)
	}
	return value, nil
}

func optionalUInt16(commandDS *dataset.Dataset, fieldTag *tag.Tag) (uint16, error) {
	if !commandDS.Contains(fieldTag) {
		return 0, nil
	}
	return commandDS.GetUInt16(fieldTag, 0)
}

func optionalPriority(commandDS *dataset.Dataset) (uint16, error) {
	priority, err := optionalUInt16(commandDS, tag.Priority)
	if err != nil {
		return 0, fmt.Errorf("failed to get Priority: %w", err)
	}
	if !dimse.IsValidPriority(priority) {
		return 0, fmt.Errorf("invalid DICOM Priority 0x%04X", priority)
	}
	return priority, nil
}

// responseCommandFields extracts the command fields shared by every DIMSE
// response: the Message ID being responded to, the Status, and the optional
// Affected SOP Class/Instance UIDs (PS3.7 9.1). Each response type passes the
// subset it needs to its dimse constructor.
func responseCommandFields(commandDS *dataset.Dataset) (messageID, statusCode uint16, sopClassUID, sopInstanceUID string, err error) {
	messageID, err = commandDS.GetUInt16(tag.MessageIDBeingRespondedTo, 0)
	if err != nil {
		return 0, 0, "", "", fmt.Errorf("failed to get MessageIDBeingRespondedTo: %w", err)
	}
	statusCode, err = commandDS.GetUInt16(tag.Status, 0)
	if err != nil {
		return 0, 0, "", "", fmt.Errorf("failed to get Status: %w", err)
	}
	sopClassUID, _ = commandDS.GetString(tag.AffectedSOPClassUID)
	sopInstanceUID, _ = commandDS.GetString(tag.AffectedSOPInstanceUID)
	return messageID, statusCode, sopClassUID, sopInstanceUID, nil
}

// copyOptionalCommandElements preserves the optional diagnostic command
// elements that a rebuilt response would otherwise drop (PS3.7 Annex C).
func copyOptionalCommandElements(src, dst *dataset.Dataset) {
	if src == nil || dst == nil {
		return
	}
	for _, t := range []*tag.Tag{tag.ErrorComment, tag.ErrorID, tag.OffendingElement} {
		if elem, ok := src.Get(t); ok {
			_ = dst.AddOrUpdate(elem)
		}
	}
}

// moveOriginatorFromCommand returns the C-MOVE originator fields of a C-STORE-RQ.
func moveOriginatorFromCommand(commandDS *dataset.Dataset) (string, uint16, bool) {
	aet, ok := commandDS.GetString(tag.MoveOriginatorApplicationEntityTitle)
	if !ok || aet == "" {
		return "", 0, false
	}
	messageID, err := commandDS.GetUInt16(tag.MoveOriginatorMessageID, 0)
	if err != nil {
		return "", 0, false
	}
	return aet, messageID, true
}

// createCEchoRequest creates a C-ECHO-RQ from datasets.
func createCEchoRequest(commandDS *dataset.Dataset) (*dimse.CEchoRequest, error) {
	// Get MessageID
	messageID, err := commandDS.GetUInt16(tag.MessageID, 0)
	if err != nil {
		return nil, fmt.Errorf("failed to get MessageID: %w", err)
	}

	req := dimse.NewCEchoRequest()
	if err := req.SetMessageID(messageID); err != nil {
		return nil, fmt.Errorf("failed to set MessageID: %w", err)
	}
	return req, nil
}

// createCEchoResponse creates a C-ECHO-RSP from datasets.
func createCEchoResponse(commandDS *dataset.Dataset) (*dimse.CEchoResponse, error) {
	messageID, statusCode, _, _, err := responseCommandFields(commandDS)
	if err != nil {
		return nil, err
	}
	// A C-ECHO-RSP Status is normally Success (0000H), but a peer (including this
	// library, whose handler emits ErrorProcessingFailure when the handler fails)
	// may legitimately report a failure. Surface the status to the caller instead
	// of rejecting the message, which would abort the association on a mere failed
	// echo (the client turns a non-success status into a StatusError).
	return dimse.NewCEchoResponse(messageID, status.LookupStatus(statusCode)), nil
}

// createCStoreRequest creates a C-STORE-RQ from datasets.
func createCStoreRequest(commandDS, dataDS *dataset.Dataset) (*dimse.CStoreRequest, error) {
	if dataDS == nil {
		return nil, fmt.Errorf("C-STORE-RQ requires data dataset")
	}

	// Get MessageID
	messageID, err := commandDS.GetUInt16(tag.MessageID, 0)
	if err != nil {
		return nil, fmt.Errorf("failed to get MessageID: %w", err)
	}

	// The command set is authoritative for the identifiers (PS3.7 9.1.1.1);
	// the dataset is only the payload. A missing command element falls back to
	// the dataset value for lenient peers, but a present-but-empty element is
	// always invalid. Resolving the identifiers first also keeps a peer that
	// leaves the SOP Common attributes out of the payload from aborting the
	// whole association instead of failing just that instance.
	sopClassUID, err := commandOrDatasetUID(commandDS, dataDS,
		tag.AffectedSOPClassUID, tag.SOPClassUID, "AffectedSOPClassUID")
	if err != nil {
		return nil, err
	}
	sopInstanceUID, err := commandOrDatasetUID(commandDS, dataDS,
		tag.AffectedSOPInstanceUID, tag.SOPInstanceUID, "AffectedSOPInstanceUID")
	if err != nil {
		return nil, err
	}

	// Create request from the resolved identifiers and the payload dataset
	req, err := dimse.NewCStoreRequestWithUIDs(sopClassUID, sopInstanceUID, dataDS)
	if err != nil {
		return nil, fmt.Errorf("failed to create C-STORE request: %w", err)
	}

	if err := req.SetMessageID(messageID); err != nil {
		return nil, fmt.Errorf("failed to set MessageID: %w", err)
	}
	if aet, originatorID, ok := moveOriginatorFromCommand(commandDS); ok {
		if err := req.SetMoveOriginator(aet, originatorID); err != nil {
			return nil, fmt.Errorf("failed to set Move Originator: %w", err)
		}
	}
	priority, err := optionalPriority(commandDS)
	if err != nil {
		return nil, err
	}
	req.SetPriority(priority)
	return req, nil
}

// commandOrDatasetUID resolves a C-STORE-RQ identifier. The command-set value
// is authoritative (PS3.7 9.1.1.1) and the payload is the fallback for peers
// that only populate the data set.
func commandOrDatasetUID(commandDS, dataDS *dataset.Dataset, commandTag, dataTag *tag.Tag, name string) (string, error) {
	if uid, ok := commandDS.GetString(commandTag); ok {
		uid = strings.TrimSpace(uid)
		if uid == "" {
			return "", fmt.Errorf("%s is empty", name)
		}
		return uid, nil
	}
	if uid, ok := dataDS.GetString(dataTag); ok {
		uid = strings.TrimSpace(uid)
		if uid == "" {
			return "", fmt.Errorf("%s is empty in the payload data set", name)
		}
		return uid, nil
	}
	return "", fmt.Errorf("%s is missing from both the command set and the payload data set", name)
}

// createCStoreResponse creates a C-STORE-RSP from datasets.
func createCStoreResponse(commandDS *dataset.Dataset) (*dimse.CStoreResponse, error) {
	messageID, statusCode, sopClassUID, sopInstanceUID, err := responseCommandFields(commandDS)
	if err != nil {
		return nil, err
	}
	// Affected SOP Class/Instance UID are optional in C-STORE-RSP (PS3.7
	// 9.1.1.1.3/9.1.1.1.4: "may be included in the response"). A conformant
	// peer may omit them, so a missing element is not a protocol violation.
	return dimse.NewCStoreResponse(messageID, status.LookupStatus(statusCode), sopClassUID, sopInstanceUID), nil
}

// createCFindRequest creates a C-FIND-RQ from datasets.
func createCFindRequest(commandDS, dataDS *dataset.Dataset) (*dimse.CFindRequest, error) {
	if dataDS == nil {
		return nil, fmt.Errorf("C-FIND-RQ requires data dataset (query identifier)")
	}

	// Get MessageID
	messageID, err := commandDS.GetUInt16(tag.MessageID, 0)
	if err != nil {
		return nil, fmt.Errorf("failed to get MessageID: %w", err)
	}

	// Get QueryRetrieveLevel from data dataset
	levelStr, ok := dataDS.GetString(tag.QueryRetrieveLevel)
	if !ok {
		return nil, fmt.Errorf("QueryRetrieveLevel not found in identifier")
	}
	level := dimse.QueryRetrieveLevel(levelStr)
	sopClassUID, err := requiredString(commandDS, "AffectedSOPClassUID", tag.AffectedSOPClassUID)
	if err != nil {
		return nil, err
	}

	// Create request
	var req *dimse.CFindRequest
	switch sopClassUID {
	case "1.2.840.10008.5.1.4.1.2.1.1":
		req = dimse.NewCFindRequestPatientRoot(level, dataDS)
	case "1.2.840.10008.5.1.4.1.2.2.1":
		req = dimse.NewCFindRequestStudyRoot(level, dataDS)
	default:
		req = dimse.NewCFindRequest(level, dataDS)
	}
	// Preserve the SOP Class UID the peer actually sent (PS3.7 9.1.1); the default
	// constructor above may use a standard root UID that differs from a custom one.
	req.SetAffectedSOPClassUID(sopClassUID)
	if err := req.SetMessageID(messageID); err != nil {
		return nil, fmt.Errorf("failed to set MessageID: %w", err)
	}
	priority, err := optionalPriority(commandDS)
	if err != nil {
		return nil, err
	}
	req.SetPriority(priority)
	return req, nil
}

func createCGetRequest(commandDS, dataDS *dataset.Dataset) (*dimse.CGetRequest, error) {
	if dataDS == nil {
		return nil, fmt.Errorf("C-GET-RQ requires data dataset (identifier)")
	}

	messageID, err := commandDS.GetUInt16(tag.MessageID, 0)
	if err != nil {
		return nil, fmt.Errorf("failed to get MessageID: %w", err)
	}

	levelStr, ok := dataDS.GetString(tag.QueryRetrieveLevel)
	if !ok {
		return nil, fmt.Errorf("QueryRetrieveLevel not found in identifier")
	}
	level := dimse.QueryRetrieveLevel(levelStr)
	sopClassUID, err := requiredString(commandDS, "AffectedSOPClassUID", tag.AffectedSOPClassUID)
	if err != nil {
		return nil, err
	}

	var req *dimse.CGetRequest
	switch sopClassUID {
	case "1.2.840.10008.5.1.4.1.2.1.3":
		req = dimse.NewCGetRequestPatientRoot(level, dataDS)
	case "1.2.840.10008.5.1.4.1.2.2.3":
		req = dimse.NewCGetRequestStudyRoot(level, dataDS)
	default:
		req = dimse.NewCGetRequest(level, dataDS)
	}
	// Preserve the SOP Class UID the peer actually sent.
	req.SetAffectedSOPClassUID(sopClassUID)
	if err := req.SetMessageID(messageID); err != nil {
		return nil, fmt.Errorf("failed to set MessageID: %w", err)
	}
	priority, err := optionalPriority(commandDS)
	if err != nil {
		return nil, err
	}
	req.SetPriority(priority)
	return req, nil
}

// createCGetResponse creates a C-GET-RSP from datasets.
func createCGetResponse(commandDS *dataset.Dataset) (*dimse.CGetResponse, error) {
	messageID, statusCode, sopClassUID, _, err := responseCommandFields(commandDS)
	if err != nil {
		return nil, err
	}

	remaining, err := optionalUInt16(commandDS, tag.NumberOfRemainingSuboperations)
	if err != nil {
		return nil, fmt.Errorf("failed to get NumberOfRemainingSuboperations: %w", err)
	}
	completed, err := optionalUInt16(commandDS, tag.NumberOfCompletedSuboperations)
	if err != nil {
		return nil, fmt.Errorf("failed to get NumberOfCompletedSuboperations: %w", err)
	}
	failed, err := optionalUInt16(commandDS, tag.NumberOfFailedSuboperations)
	if err != nil {
		return nil, fmt.Errorf("failed to get NumberOfFailedSuboperations: %w", err)
	}
	warning, err := optionalUInt16(commandDS, tag.NumberOfWarningSuboperations)
	if err != nil {
		return nil, fmt.Errorf("failed to get NumberOfWarningSuboperations: %w", err)
	}

	if statusCode == status.CGetPending.Code {
		return dimse.NewCGetResponsePending(messageID, sopClassUID, remaining, completed, failed, warning), nil
	}
	resp := dimse.NewCGetResponse(messageID, status.LookupStatus(statusCode), sopClassUID)
	resp.SetSubOperationCounts(remaining, completed, failed, warning)
	return resp, nil
}

// createCMoveRequest creates a C-MOVE-RQ from datasets.
func createCMoveRequest(commandDS, dataDS *dataset.Dataset) (*dimse.CMoveRequest, error) {
	if dataDS == nil {
		return nil, fmt.Errorf("C-MOVE-RQ requires data dataset (identifier)")
	}

	messageID, err := commandDS.GetUInt16(tag.MessageID, 0)
	if err != nil {
		return nil, fmt.Errorf("failed to get MessageID: %w", err)
	}

	moveDestination, err := requiredString(commandDS, "MoveDestination", tag.MoveDestination)
	if err != nil {
		return nil, err
	}
	levelStr, ok := dataDS.GetString(tag.QueryRetrieveLevel)
	if !ok {
		return nil, fmt.Errorf("QueryRetrieveLevel not found in identifier")
	}
	level := dimse.QueryRetrieveLevel(levelStr)
	sopClassUID, err := requiredString(commandDS, "AffectedSOPClassUID", tag.AffectedSOPClassUID)
	if err != nil {
		return nil, err
	}

	var req *dimse.CMoveRequest
	switch sopClassUID {
	case "1.2.840.10008.5.1.4.1.2.1.2":
		req = dimse.NewCMoveRequestPatientRoot(level, moveDestination, dataDS)
	case "1.2.840.10008.5.1.4.1.2.2.2":
		req = dimse.NewCMoveRequestStudyRoot(level, moveDestination, dataDS)
	default:
		req = dimse.NewCMoveRequest(level, moveDestination, dataDS)
	}
	// Preserve the SOP Class UID the peer actually sent.
	req.SetAffectedSOPClassUID(sopClassUID)
	if err := req.SetMessageID(messageID); err != nil {
		return nil, fmt.Errorf("failed to set MessageID: %w", err)
	}
	priority, err := optionalPriority(commandDS)
	if err != nil {
		return nil, err
	}
	req.SetPriority(priority)
	return req, nil
}

// createCMoveResponse creates a C-MOVE-RSP from datasets.
func createCMoveResponse(commandDS *dataset.Dataset) (*dimse.CMoveResponse, error) {
	messageID, statusCode, sopClassUID, _, err := responseCommandFields(commandDS)
	if err != nil {
		return nil, err
	}

	remaining, err := optionalUInt16(commandDS, tag.NumberOfRemainingSuboperations)
	if err != nil {
		return nil, fmt.Errorf("failed to get NumberOfRemainingSuboperations: %w", err)
	}
	completed, err := optionalUInt16(commandDS, tag.NumberOfCompletedSuboperations)
	if err != nil {
		return nil, fmt.Errorf("failed to get NumberOfCompletedSuboperations: %w", err)
	}
	failed, err := optionalUInt16(commandDS, tag.NumberOfFailedSuboperations)
	if err != nil {
		return nil, fmt.Errorf("failed to get NumberOfFailedSuboperations: %w", err)
	}
	warning, err := optionalUInt16(commandDS, tag.NumberOfWarningSuboperations)
	if err != nil {
		return nil, fmt.Errorf("failed to get NumberOfWarningSuboperations: %w", err)
	}

	if statusCode == status.CMovePending.Code {
		return dimse.NewCMoveResponsePending(messageID, sopClassUID, remaining, completed, failed, warning), nil
	}
	resp := dimse.NewCMoveResponse(messageID, status.LookupStatus(statusCode), sopClassUID)
	resp.SetSubOperationCounts(remaining, completed, failed, warning)
	return resp, nil
}

// createCFindResponse creates a C-FIND-RSP from datasets.
func createCFindResponse(commandDS, dataDS *dataset.Dataset) (*dimse.CFindResponse, error) {
	// Affected SOP Class UID is optional in C-FIND-RSP (PS3.7 9.1.2.1.3:
	// "may be included in the response"). A conformant peer may omit it.
	messageID, statusCode, sopClassUID, _, err := responseCommandFields(commandDS)
	if err != nil {
		return nil, err
	}
	// dataDS is the identifier (may be nil for final response)
	return dimse.NewCFindResponse(messageID, status.LookupStatus(statusCode), sopClassUID, dataDS), nil
}

// createNEventReportRequest creates an N-EVENT-REPORT-RQ from datasets.
func createNEventReportRequest(commandDS, dataDS *dataset.Dataset) (*dimse.NEventReportRequest, error) {
	messageID, err := commandDS.GetUInt16(tag.MessageID, 0)
	if err != nil {
		return nil, fmt.Errorf("failed to get MessageID: %w", err)
	}

	affectedSOPClassUID, err := requiredString(commandDS, "AffectedSOPClassUID", tag.AffectedSOPClassUID)
	if err != nil {
		return nil, err
	}
	affectedSOPInstanceUID, err := requiredString(commandDS, "AffectedSOPInstanceUID", tag.AffectedSOPInstanceUID)
	if err != nil {
		return nil, err
	}
	eventTypeID, err := requiredUInt16(commandDS, "EventTypeID", tag.EventTypeID)
	if err != nil {
		return nil, err
	}

	req := dimse.NewNEventReportRequest(affectedSOPClassUID, affectedSOPInstanceUID, eventTypeID, dataDS)
	if err := req.SetMessageID(messageID); err != nil {
		return nil, fmt.Errorf("failed to set MessageID: %w", err)
	}
	return req, nil
}

// createNEventReportResponse creates an N-EVENT-REPORT-RSP from datasets.
func createNEventReportResponse(commandDS, dataDS *dataset.Dataset) (*dimse.NEventReportResponse, error) {
	messageID, statusCode, affectedSOPClassUID, affectedSOPInstanceUID, err := responseCommandFields(commandDS)
	if err != nil {
		return nil, err
	}

	eventTypeID, err := optionalUInt16(commandDS, tag.EventTypeID)
	if err != nil {
		return nil, fmt.Errorf("failed to get EventTypeID: %w", err)
	}

	return dimse.NewNEventReportResponse(messageID, status.LookupStatus(statusCode), affectedSOPClassUID, affectedSOPInstanceUID, eventTypeID, dataDS), nil
}

// createNGetRequest creates an N-GET-RQ from datasets.
func createNGetRequest(commandDS *dataset.Dataset) (*dimse.NGetRequest, error) {
	messageID, err := commandDS.GetUInt16(tag.MessageID, 0)
	if err != nil {
		return nil, fmt.Errorf("failed to get MessageID: %w", err)
	}

	requestedSOPClassUID, err := requiredString(commandDS, "RequestedSOPClassUID", tag.RequestedSOPClassUID)
	if err != nil {
		return nil, err
	}
	requestedSOPInstanceUID, err := requiredString(commandDS, "RequestedSOPInstanceUID", tag.RequestedSOPInstanceUID)
	if err != nil {
		return nil, err
	}

	// AttributeIdentifierList is optional
	var attrList []*tag.Tag
	if elem, ok := commandDS.Get(tag.AttributeIdentifierList); ok {
		if atElem, ok := elem.(*element.AttributeTag); ok {
			attrList, err = atElem.GetValues()
			if err != nil {
				return nil, fmt.Errorf("failed to get AttributeIdentifierList: %w", err)
			}
		} else {
			return nil, fmt.Errorf("AttributeIdentifierList is not AttributeTag")
		}
	}

	req := dimse.NewNGetRequest(requestedSOPClassUID, requestedSOPInstanceUID, attrList)
	if err := req.SetMessageID(messageID); err != nil {
		return nil, fmt.Errorf("failed to set MessageID: %w", err)
	}
	return req, nil
}

// createNGetResponse creates an N-GET-RSP from datasets.
func createNGetResponse(commandDS, dataDS *dataset.Dataset) (*dimse.NGetResponse, error) {
	messageID, statusCode, affectedSOPClassUID, affectedSOPInstanceUID, err := responseCommandFields(commandDS)
	if err != nil {
		return nil, err
	}

	return dimse.NewNGetResponse(messageID, status.LookupStatus(statusCode), affectedSOPClassUID, affectedSOPInstanceUID, dataDS), nil
}

// createNSetRequest creates an N-SET-RQ from datasets.
func createNSetRequest(commandDS, dataDS *dataset.Dataset) (*dimse.NSetRequest, error) {
	messageID, err := commandDS.GetUInt16(tag.MessageID, 0)
	if err != nil {
		return nil, fmt.Errorf("failed to get MessageID: %w", err)
	}

	requestedSOPClassUID, err := requiredString(commandDS, "RequestedSOPClassUID", tag.RequestedSOPClassUID)
	if err != nil {
		return nil, err
	}
	requestedSOPInstanceUID, err := requiredString(commandDS, "RequestedSOPInstanceUID", tag.RequestedSOPInstanceUID)
	if err != nil {
		return nil, err
	}

	req := dimse.NewNSetRequest(requestedSOPClassUID, requestedSOPInstanceUID, dataDS)
	if err := req.SetMessageID(messageID); err != nil {
		return nil, fmt.Errorf("failed to set MessageID: %w", err)
	}
	return req, nil
}

// createNSetResponse creates an N-SET-RSP from datasets.
func createNSetResponse(commandDS, dataDS *dataset.Dataset) (*dimse.NSetResponse, error) {
	messageID, statusCode, affectedSOPClassUID, affectedSOPInstanceUID, err := responseCommandFields(commandDS)
	if err != nil {
		return nil, err
	}

	return dimse.NewNSetResponse(messageID, status.LookupStatus(statusCode), affectedSOPClassUID, affectedSOPInstanceUID, dataDS), nil
}

// createNActionRequest creates an N-ACTION-RQ from datasets.
func createNActionRequest(commandDS, dataDS *dataset.Dataset) (*dimse.NActionRequest, error) {
	messageID, err := commandDS.GetUInt16(tag.MessageID, 0)
	if err != nil {
		return nil, fmt.Errorf("failed to get MessageID: %w", err)
	}

	requestedSOPClassUID, err := requiredString(commandDS, "RequestedSOPClassUID", tag.RequestedSOPClassUID)
	if err != nil {
		return nil, err
	}
	requestedSOPInstanceUID, err := requiredString(commandDS, "RequestedSOPInstanceUID", tag.RequestedSOPInstanceUID)
	if err != nil {
		return nil, err
	}
	actionTypeID, err := requiredUInt16(commandDS, "ActionTypeID", tag.ActionTypeID)
	if err != nil {
		return nil, err
	}

	req := dimse.NewNActionRequest(requestedSOPClassUID, requestedSOPInstanceUID, actionTypeID, dataDS)
	if err := req.SetMessageID(messageID); err != nil {
		return nil, fmt.Errorf("failed to set MessageID: %w", err)
	}
	return req, nil
}

// createNActionResponse creates an N-ACTION-RSP from datasets.
func createNActionResponse(commandDS, dataDS *dataset.Dataset) (*dimse.NActionResponse, error) {
	messageID, statusCode, affectedSOPClassUID, affectedSOPInstanceUID, err := responseCommandFields(commandDS)
	if err != nil {
		return nil, err
	}

	actionTypeID, err := optionalUInt16(commandDS, tag.ActionTypeID)
	if err != nil {
		return nil, fmt.Errorf("failed to get ActionTypeID: %w", err)
	}

	return dimse.NewNActionResponse(messageID, status.LookupStatus(statusCode), affectedSOPClassUID, affectedSOPInstanceUID, actionTypeID, dataDS), nil
}

// createNCreateRequest creates an N-CREATE-RQ from datasets.
func createNCreateRequest(commandDS, dataDS *dataset.Dataset) (*dimse.NCreateRequest, error) {
	messageID, err := commandDS.GetUInt16(tag.MessageID, 0)
	if err != nil {
		return nil, fmt.Errorf("failed to get MessageID: %w", err)
	}

	affectedSOPClassUID, err := requiredString(commandDS, "AffectedSOPClassUID", tag.AffectedSOPClassUID)
	if err != nil {
		return nil, err
	}
	affectedSOPInstanceUID, _ := commandDS.GetString(tag.AffectedSOPInstanceUID)

	req := dimse.NewNCreateRequest(affectedSOPClassUID, affectedSOPInstanceUID, dataDS)
	if err := req.SetMessageID(messageID); err != nil {
		return nil, fmt.Errorf("failed to set MessageID: %w", err)
	}
	return req, nil
}

// createNCreateResponse creates an N-CREATE-RSP from datasets.
func createNCreateResponse(commandDS, dataDS *dataset.Dataset) (*dimse.NCreateResponse, error) {
	messageID, statusCode, affectedSOPClassUID, affectedSOPInstanceUID, err := responseCommandFields(commandDS)
	if err != nil {
		return nil, err
	}

	return dimse.NewNCreateResponse(messageID, status.LookupStatus(statusCode), affectedSOPClassUID, affectedSOPInstanceUID, dataDS), nil
}

// createNDeleteRequest creates an N-DELETE-RQ from datasets.
func createNDeleteRequest(commandDS *dataset.Dataset) (*dimse.NDeleteRequest, error) {
	messageID, err := commandDS.GetUInt16(tag.MessageID, 0)
	if err != nil {
		return nil, fmt.Errorf("failed to get MessageID: %w", err)
	}

	requestedSOPClassUID, err := requiredString(commandDS, "RequestedSOPClassUID", tag.RequestedSOPClassUID)
	if err != nil {
		return nil, err
	}
	requestedSOPInstanceUID, err := requiredString(commandDS, "RequestedSOPInstanceUID", tag.RequestedSOPInstanceUID)
	if err != nil {
		return nil, err
	}

	req := dimse.NewNDeleteRequest(requestedSOPClassUID, requestedSOPInstanceUID)
	if err := req.SetMessageID(messageID); err != nil {
		return nil, fmt.Errorf("failed to set MessageID: %w", err)
	}
	return req, nil
}

// createNDeleteResponse creates an N-DELETE-RSP from datasets.
func createNDeleteResponse(commandDS *dataset.Dataset) (*dimse.NDeleteResponse, error) {
	messageID, statusCode, affectedSOPClassUID, affectedSOPInstanceUID, err := responseCommandFields(commandDS)
	if err != nil {
		return nil, err
	}

	return dimse.NewNDeleteResponse(messageID, status.LookupStatus(statusCode), affectedSOPClassUID, affectedSOPInstanceUID), nil
}
