// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.
package service

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/dicom/uid"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/network/dimse"
	"github.com/cocosip/go-dicom/pkg/network/pdu"
	"github.com/cocosip/go-dicom/pkg/network/status"
)

const (
	cfindTestDescription       = "Dose Report"
	cfindTestDescriptionPadded = "Dose Report "
	cfindTestSOPInstanceUID    = "1.2.3.4.5.6"
	cfindTestUTF8Description   = "剂量报告1"
	cfindTestUTF8Padded        = "剂量报告1 "
	cfindTestPatientID         = "NEXT"
)

type cfindPaddingCase struct {
	name      string
	target    *tag.Tag
	wantVR    *vr.VR
	text      string
	wantWire  []byte
	legacyPN  bool
	newString bool
	utf8      bool
	follow    bool
}

func requireCFindNoError(t *testing.T, err error) {
	t.Helper()

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func cfindTagBytes(target *tag.Tag) []byte {
	wire := binary.LittleEndian.AppendUint16(nil, target.Group())
	return binary.LittleEndian.AppendUint16(wire, target.Element())
}

// cfindElementWire encodes an element for the short-length VRs used in these tests.
func cfindElementWire(explicit bool, target *tag.Tag, wantVR *vr.VR, want []byte) []byte {
	wire := cfindTagBytes(target)
	if explicit {
		wire = append(wire, wantVR.Code()...)
		wire = binary.LittleEndian.AppendUint16(wire, uint16(len(want)))
	} else {
		wire = binary.LittleEndian.AppendUint32(wire, uint32(len(want)))
	}

	return append(wire, want...)
}

func assertCFindElement(t *testing.T, data []byte, explicit bool, target *tag.Tag, wantVR *vr.VR, want []byte, follow bool) {
	t.Helper()

	off := bytes.Index(data, cfindTagBytes(target))
	if off < 0 {
		t.Fatalf("tag %s missing in %x", target, data)
	}

	if len(data)-off < 8 {
		t.Fatalf("element header for %s is truncated: %x", target, data[off:])
	}

	if explicit {
		gotVR := string(data[off+4 : off+6])
		if gotVR != wantVR.Code() {
			t.Fatalf("VR for %s = %q, want %q", target, gotVR, wantVR.Code())
		}

		gotVL := int(binary.LittleEndian.Uint16(data[off+6 : off+8]))
		if gotVL != len(want) {
			t.Fatalf("VL for %s = %d, want %d", target, gotVL, len(want))
		}
	} else {
		gotVL := int(binary.LittleEndian.Uint32(data[off+4 : off+8]))
		if gotVL != len(want) {
			t.Fatalf("VL for %s = %d, want %d", target, gotVL, len(want))
		}
	}

	end := off + 8 + len(want)
	if end > len(data) {
		t.Fatalf("value for %s extends past encoded data: end=%d len=%d", target, end, len(data))
	}

	got := data[off+8 : end]
	if !bytes.Equal(got, want) {
		t.Fatalf("value for %s = %x, want %x", target, got, want)
	}

	wantElement := cfindElementWire(explicit, target, wantVR, want)
	if follow {
		wantTail := cfindElementWire(explicit, tag.PatientID, vr.LO, []byte(cfindTestPatientID))
		if !bytes.Equal(data[end:], wantTail) {
			t.Fatalf("element after %s = %x, want %x", target, data[end:], wantTail)
		}
		return
	}

	if end != len(data) {
		t.Fatalf("bytes after %s VL: end=%d len=%d tail=%x", target, end, len(data), data[end:])
	}

	if !bytes.Equal(data[off:], wantElement) {
		t.Fatalf("wire bytes for %s = %x, want %x", target, data[off:], wantElement)
	}
}

func roundTripCFindFragments(t *testing.T, data []byte, isCommand bool, maxPDU uint32) []byte {
	t.Helper()

	pdvs := pdu.FragmentData(data, 1, isCommand, maxPDU)
	if len(pdvs) <= 1 {
		t.Fatalf("FragmentData() produced %d fragments for %d bytes, want more than one", len(pdvs), len(data))
	}

	out := make([]byte, 0, len(data))
	for i, pdv := range pdvs {
		encoded := pdv.Encode()
		if len(encoded) < 6 {
			t.Fatalf("fragment %d encoded length = %d, want at least 6", i, len(encoded))
		}

		if len(encoded) > int(maxPDU) {
			t.Fatalf("fragment %d encoded length = %d, want at most %d", i, len(encoded), maxPDU)
		}

		if (len(encoded)-6)%2 != 0 {
			t.Fatalf("fragment %d payload length = %d, want even", i, len(encoded)-6)
		}

		wantLast := i == len(pdvs)-1
		if pdv.IsLastFragment != wantLast {
			t.Fatalf("fragment %d IsLastFragment = %v, want %v", i, pdv.IsLastFragment, wantLast)
		}

		raw, err := pdu.CreatePDataTFPDU([]*pdu.PDV{pdv})
		requireCFindNoError(t, err)

		parsed, err := pdu.ParsePDataTFPDU(raw)
		requireCFindNoError(t, err)
		if len(parsed) != 1 {
			t.Fatalf("ParsePDataTFPDU() returned %d PDVs, want 1", len(parsed))
		}

		if parsed[0].IsCommand != isCommand {
			t.Fatalf("parsed fragment %d IsCommand = %v, want %v", i, parsed[0].IsCommand, isCommand)
		}

		if parsed[0].IsLastFragment != wantLast {
			t.Fatalf("parsed fragment %d IsLastFragment = %v, want %v", i, parsed[0].IsLastFragment, wantLast)
		}

		out = append(out, parsed[0].Data...)
	}

	return out
}

func newCFindPaddingDataset(t *testing.T, testCase cfindPaddingCase) *dataset.Dataset {
	t.Helper()

	ds := dataset.New()
	if testCase.utf8 {
		requireCFindNoError(t, ds.SetSpecificCharacterSet("ISO_IR 192"))
	}

	if testCase.legacyPN {
		ds.SetAutoValidate(false)
		err := ds.Add(element.NewPersonName(testCase.target, []string{testCase.text}))
		ds.SetAutoValidate(true)
		requireCFindNoError(t, err)
	} else if testCase.newString {
		requireCFindNoError(t, ds.Add(element.NewString(testCase.target, testCase.wantVR, []string{testCase.text})))
	} else {
		requireCFindNoError(t, ds.AddValue(testCase.target, testCase.text))
	}

	if testCase.follow {
		requireCFindNoError(t, ds.AddValue(tag.PatientID, cfindTestPatientID))
	}

	return ds
}

func verifyCFindPendingPadding(t *testing.T, ts *transfer.Syntax, testCase cfindPaddingCase) {
	t.Helper()

	ds := newCFindPaddingDataset(t, testCase)
	response := dimse.NewCFindResponse(7, status.CFindPending, uid.StudyRootQueryRetrieveInformationModelFind.UID(), ds)
	cmd, data, err := EncodeDIMSEMessage(response, ts)
	requireCFindNoError(t, err)

	assertCFindElement(t, data, ts.IsExplicitVR(), testCase.target, testCase.wantVR, testCase.wantWire, testCase.follow)
	if testCase.legacyPN {
		elem, ok := ds.Get(testCase.target)
		if !ok {
			t.Fatalf("encoded identifier lost %s", testCase.target)
		}
		pn, ok := elem.(*element.PersonName)
		if !ok {
			t.Fatalf("encoded identifier mutated %s to %T, want *element.PersonName", testCase.target, elem)
		}
		if pn.ValueRepresentation() != vr.PN || pn.GetValue(0) != testCase.text || pn.Length() != uint32(len(testCase.text)) {
			t.Fatalf("encoded identifier mutated %s: VR=%s value=%q length=%d", testCase.target, pn.ValueRepresentation(), pn.GetValue(0), pn.Length())
		}
	}

	gotCmd := roundTripCFindFragments(t, cmd, true, 15)
	gotData := roundTripCFindFragments(t, data, false, 15)
	if !bytes.Equal(gotCmd, cmd) {
		t.Fatalf("command wire changed after fragment roundtrip: got %x, want %x", gotCmd, cmd)
	}

	if !bytes.Equal(gotData, data) {
		t.Fatalf("dataset wire changed after fragment roundtrip: got %x, want %x", gotData, data)
	}

	decCmd, decData, err := DecodeDIMSEMessage(gotCmd, gotData, ts)
	requireCFindNoError(t, err)

	code, err := decCmd.GetUInt16(tag.Status, 0)
	requireCFindNoError(t, err)
	if code != status.CFindPending.Code {
		t.Fatalf("decoded status = 0x%04X, want 0x%04X", code, status.CFindPending.Code)
	}

	if decData == nil {
		t.Fatal("decoded pending response has no identifier dataset")
	}

	gotText, ok := decData.GetString(testCase.target)
	if !ok {
		t.Fatalf("decoded identifier is missing %s", testCase.target)
	}

	if gotText != testCase.text {
		t.Fatalf("decoded %s = %q, want %q", testCase.target, gotText, testCase.text)
	}

	gotNext, hasNext := decData.GetString(tag.PatientID)
	if testCase.follow {
		if !hasNext || gotNext != cfindTestPatientID {
			t.Fatalf("decoded PatientID = %q, %v, want %q, true", gotNext, hasNext, cfindTestPatientID)
		}
		return
	}

	if hasNext {
		t.Fatalf("decoded identifier unexpectedly has PatientID %q", gotNext)
	}
}

func TestCFindPendingPadding(t *testing.T) {
	cases := []cfindPaddingCase{
		{
			name:     "AddValue/Study",
			target:   tag.StudyDescription,
			wantVR:   vr.LO,
			text:     cfindTestDescription,
			wantWire: []byte(cfindTestDescriptionPadded),
			follow:   true,
		},
		{
			name:     "AddValue/Series",
			target:   tag.SeriesDescription,
			wantVR:   vr.LO,
			text:     cfindTestDescription,
			wantWire: []byte(cfindTestDescriptionPadded),
			follow:   true,
		},
		{
			name:      "NewString/Study",
			target:    tag.StudyDescription,
			wantVR:    vr.LO,
			text:      cfindTestDescription,
			wantWire:  []byte(cfindTestDescriptionPadded),
			newString: true,
			follow:    true,
		},
		{
			name:      "NewString/Series",
			target:    tag.SeriesDescription,
			wantVR:    vr.LO,
			text:      cfindTestDescription,
			wantWire:  []byte(cfindTestDescriptionPadded),
			newString: true,
			follow:    true,
		},
		{
			name:     "LegacyPN/Study",
			target:   tag.StudyDescription,
			wantVR:   vr.LO,
			text:     cfindTestDescription,
			wantWire: []byte(cfindTestDescriptionPadded),
			legacyPN: true,
			follow:   true,
		},
		{
			name:     "LegacyPN/Series",
			target:   tag.SeriesDescription,
			wantVR:   vr.LO,
			text:     cfindTestDescription,
			wantWire: []byte(cfindTestDescriptionPadded),
			legacyPN: true,
			follow:   true,
		},
		{
			name:     "UI-NUL",
			target:   tag.SOPInstanceUID,
			wantVR:   vr.UI,
			text:     cfindTestSOPInstanceUID,
			wantWire: []byte(cfindTestSOPInstanceUID + "\x00"),
			follow:   true,
		},
		{
			name:     "UTF8-odd",
			target:   tag.SeriesDescription,
			wantVR:   vr.LO,
			text:     cfindTestUTF8Description,
			wantWire: []byte(cfindTestUTF8Padded),
			utf8:     true,
			follow:   true,
		},
		{
			name:     "SeriesDescription/Last",
			target:   tag.SeriesDescription,
			wantVR:   vr.LO,
			text:     cfindTestDescription,
			wantWire: []byte(cfindTestDescriptionPadded),
		},
	}

	for _, ts := range []*transfer.Syntax{transfer.ExplicitVRLittleEndian, transfer.ImplicitVRLittleEndian} {
		for _, testCase := range cases {
			t.Run(ts.UID().UID()+"/"+testCase.name, func(t *testing.T) {
				verifyCFindPendingPadding(t, ts, testCase)
			})
		}
	}
}

func TestCFindFinalSuccessHasNoIdentifier(t *testing.T) {
	final := dimse.NewCFindResponseSuccess(7, uid.StudyRootQueryRetrieveInformationModelFind.UID())
	if final.HasIdentifier() {
		t.Fatal("final success response unexpectedly has an identifier")
	}

	cmd, data, err := EncodeDIMSEMessage(final, transfer.ExplicitVRLittleEndian)
	requireCFindNoError(t, err)
	if len(data) != 0 {
		t.Fatalf("final success carries identifier data %x", data)
	}

	if pdvs := pdu.FragmentData(data, 1, false, 16384); len(pdvs) != 0 {
		t.Fatalf("FragmentData() returned %d PDVs for empty data, want 0", len(pdvs))
	}

	decCmd, decData, err := DecodeDIMSEMessage(cmd, data, transfer.ExplicitVRLittleEndian)
	requireCFindNoError(t, err)
	if decData != nil {
		t.Fatalf("decoded final success data = %v, want nil", decData)
	}

	if got := decCmd.TryGetUInt16(tag.Status, 0); got != status.Success.Code {
		t.Fatalf("decoded status = 0x%04X, want 0x%04X", got, status.Success.Code)
	}

	if got := decCmd.TryGetUInt16(tag.CommandDataSetType, 0); got != 0x0101 {
		t.Fatalf("decoded CommandDataSetType = 0x%04X, want 0x0101", got)
	}
}
