// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package anonymizer

import (
	"math"
	"strings"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
)

const (
	anonymizedString        = "ANONYMOUS"
	customPatientName       = "ANONYMOUS^PATIENT"
	customPatientID         = "ANON-ID-001"
	explicitlyKeptPatientID = "patient-123"
	ctImageStorageUID       = "1.2.840.10008.5.1.4.1.1.2"
	temporalInfoModified    = "MODIFIED"
)

func TestNewAnonymizer(t *testing.T) {
	// Test with nil profile (should use default BasicProfile)
	anon := NewAnonymizer(nil)
	if anon == nil {
		t.Fatal("NewAnonymizer returned nil")
		return
	}
	if anon.Profile == nil {
		t.Fatal("Profile is nil")
	}
	if anon.ReplacedUIDs == nil {
		t.Fatal("ReplacedUIDs map is nil")
	}

	// Test with custom profile
	customProfile := NewSecurityProfile(BasicProfile | RetainUIDs)
	anon2 := NewAnonymizer(customProfile)
	if anon2.Profile != customProfile {
		t.Error("Custom profile not set correctly")
	}
}

// TestNewAnonymizerNilSharesCachedProfile verifies that the default profile is
// parsed once and shared, and that modifications through one anonymizer detach
// its own copy instead of leaking into another anonymizer or the cached profile.
func TestNewAnonymizerNilSharesCachedProfile(t *testing.T) {
	cached := basicSecurityProfile()
	first := NewAnonymizer(nil)
	second := NewAnonymizer(nil)
	if first.Profile == second.Profile || first.Profile == cached {
		t.Fatal("NewAnonymizer(nil) must return an independent profile view")
	}
	if len(first.Profile.rules) == 0 || &first.Profile.rules[0] != &cached.rules[0] {
		t.Fatal("NewAnonymizer(nil) re-parsed the default profile instead of sharing it")
	}

	action, found := first.Profile.FindAction(tag.PatientName)
	if !found || action != ActionZ {
		t.Fatalf("Patient Name action = %v, found = %v, want Z, true", action, found)
	}
	if action, found := first.Profile.FindAction(tag.SOPInstanceUID); !found || action != ActionU {
		t.Fatalf("SOP Instance UID action = %v, found = %v, want U, true", action, found)
	}

	custom := tag.New(0x0010, 0x0001)
	if _, found := cached.FindAction(custom); found {
		t.Fatal("test tag unexpectedly has a default action")
	}
	if err := first.Profile.AddRule("0010,0001", ActionK); err != nil {
		t.Fatalf("AddRule() error = %v", err)
	}
	first.Profile.OverrideAction(tag.PatientName, ActionK)
	if err := first.Profile.LoadFromReader(strings.NewReader("0010,0002;K\n"), BasicProfile); err != nil {
		t.Fatalf("LoadFromReader() error = %v", err)
	}

	if _, found := second.Profile.FindAction(custom); found {
		t.Fatal("AddRule on one default profile leaked into another")
	}
	if _, found := cached.FindAction(custom); found {
		t.Fatal("AddRule modified the cached Basic Profile")
	}
	if _, found := second.Profile.FindAction(tag.New(0x0010, 0x0002)); found {
		t.Fatal("LoadFromReader on one default profile leaked into another")
	}
	if action, found := second.Profile.FindAction(tag.PatientName); !found || action != ActionZ {
		t.Fatalf("OverrideAction leaked into another profile: action = %v, found = %v", action, found)
	}
}

// TestIsPrivateTagExcludesCommandGroups pins the shared definition of a private
// element: groups 0001, 0003, 0005 and 0007 are odd but belong to the command
// set, so treating them as private data elements would make the anonymizer drop
// or hash them under a safe-private profile.
func TestIsPrivateTagExcludesCommandGroups(t *testing.T) {
	for _, privateTag := range []*tag.Tag{tag.New(0x0009, 0x0010), tag.New(0x000B, 0x0001), tag.New(0x7FE1, 0x0010)} {
		if !isPrivateTag(privateTag) {
			t.Fatalf("isPrivateTag(%s) = false, want true", privateTag)
		}
	}
	for _, commandTag := range []*tag.Tag{
		tag.New(0x0001, 0x0000), tag.New(0x0003, 0x0000), tag.New(0x0005, 0x0000), tag.New(0x0007, 0x0010),
	} {
		if isPrivateTag(commandTag) {
			t.Fatalf("isPrivateTag(%s) = true, want false for a command set element", commandTag)
		}
	}
}

func TestNewSecurityProfile(t *testing.T) {
	profile := NewSecurityProfile(BasicProfile)
	if profile == nil {
		t.Fatal("NewSecurityProfile returned nil")
		return
	}
	if len(profile.rules) == 0 {
		t.Error("Profile has no rules loaded")
	}
}

func TestSecurityProfileAddRule(t *testing.T) {
	profile := &SecurityProfile{rules: make([]profileRule, 0)}

	// Test valid pattern
	err := profile.AddRule("0010,0010", ActionX)
	if err != nil {
		t.Errorf("AddRule failed: %v", err)
	}

	// Test invalid pattern
	err = profile.AddRule("[invalid", ActionX)
	if err == nil {
		t.Error("AddRule should fail for invalid regex pattern")
	}
}

func TestSecurityProfileFindAction(t *testing.T) {
	profile := &SecurityProfile{rules: make([]profileRule, 0)}
	_ = profile.AddRule("0010,0010", ActionX) // PatientName - Remove
	_ = profile.AddRule("0010,0020", ActionZ) // PatientID - Zero
	_ = profile.AddRule("0008,0018", ActionU) // SOPInstanceUID - UID replacement

	tests := []struct {
		name         string
		tag          *tag.Tag
		expectAction SecurityProfileAction
		expectFound  bool
	}{
		{"PatientName", tag.PatientName, ActionX, true},
		{"PatientID", tag.PatientID, ActionZ, true},
		{"SOPInstanceUID", tag.SOPInstanceUID, ActionU, true},
		{"Unmatched", tag.Rows, 0, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			action, found := profile.FindAction(tt.tag)
			if found != tt.expectFound {
				t.Errorf("FindAction found = %v, want %v", found, tt.expectFound)
			}
			if found && action != tt.expectAction {
				t.Errorf("FindAction action = %v, want %v", action, tt.expectAction)
			}
		})
	}
}

func TestAnonymizerRemoveAction(t *testing.T) {
	ds := dataset.New()
	_ = ds.Add(element.NewString(tag.PatientName, vr.PN, []string{testPatientName}))
	_ = ds.Add(element.NewString(tag.PatientID, vr.LO, []string{"12345"}))
	_ = ds.Add(element.NewString(tag.StudyDescription, vr.LO, []string{testStudyDescription}))

	profile := &SecurityProfile{rules: make([]profileRule, 0)}
	_ = profile.AddRule("0010,0010", ActionX) // Remove PatientName

	anon := NewAnonymizer(profile)
	err := anon.AnonymizeInPlace(ds)
	if err != nil {
		t.Fatalf("AnonymizeInPlace failed: %v", err)
	}

	// PatientName should be removed
	if _, exists := ds.GetString(tag.PatientName); exists {
		t.Error("PatientName should have been removed")
	}

	// PatientID should still exist
	if _, exists := ds.GetString(tag.PatientID); !exists {
		t.Error("PatientID should still exist")
	}
}

func TestAnonymizerReplaceString(t *testing.T) {
	ds := dataset.New()
	_ = ds.Add(element.NewString(tag.PatientName, vr.PN, []string{testPatientName}))
	_ = ds.Add(element.NewString(tag.InstitutionName, vr.LO, []string{"Test Hospital"}))

	profile := &SecurityProfile{rules: make([]profileRule, 0)}
	_ = profile.AddRule("0010,0010", ActionD) // Dummy value for PatientName
	_ = profile.AddRule("0008,0080", ActionC) // Clean InstitutionName

	anon := NewAnonymizer(profile)
	err := anon.AnonymizeInPlace(ds)
	if err != nil {
		t.Fatalf("AnonymizeInPlace failed: %v", err)
	}

	// Both should be replaced with ANONYMOUS
	patientName, _ := ds.GetString(tag.PatientName)
	if patientName != anonymizedString {
		t.Errorf("PatientName = %q, want ANONYMOUS", patientName)
	}

	institutionName, _ := ds.GetString(tag.InstitutionName)
	if institutionName != anonymizedString {
		t.Errorf("InstitutionName = %q, want ANONYMOUS", institutionName)
	}
}

func TestAnonymizerReplaceUID(t *testing.T) {
	ds := dataset.New()
	sopInstanceUID := "1.2.3.4.5.6.7"
	studyInstanceUID := "1.2.3.4.5.6.8"
	_ = ds.Add(element.NewString(tag.SOPInstanceUID, vr.UI, []string{sopInstanceUID}))
	_ = ds.Add(element.NewString(tag.StudyInstanceUID, vr.UI, []string{studyInstanceUID}))

	profile := &SecurityProfile{rules: make([]profileRule, 0)}
	_ = profile.AddRule("0008,0018", ActionU) // Replace SOPInstanceUID
	_ = profile.AddRule("0020,000D", ActionU) // Replace StudyInstanceUID

	anon := NewAnonymizer(profile)
	err := anon.AnonymizeInPlace(ds)
	if err != nil {
		t.Fatalf("AnonymizeInPlace failed: %v", err)
	}

	// UIDs should be replaced
	newSOPUID, _ := ds.GetString(tag.SOPInstanceUID)
	if newSOPUID == sopInstanceUID {
		t.Error("SOPInstanceUID should have been replaced")
	}
	if newSOPUID == "" {
		t.Error("SOPInstanceUID should not be empty")
	}

	newStudyUID, _ := ds.GetString(tag.StudyInstanceUID)
	if newStudyUID == studyInstanceUID {
		t.Error("StudyInstanceUID should have been replaced")
	}

	// Check UID consistency - same UID should get same replacement
	ds2 := dataset.New()
	_ = ds2.Add(element.NewString(tag.SOPInstanceUID, vr.UI, []string{sopInstanceUID}))

	err = anon.AnonymizeInPlace(ds2)
	if err != nil {
		t.Fatalf("Second AnonymizeInPlace failed: %v", err)
	}

	newSOPUID2, _ := ds2.GetString(tag.SOPInstanceUID)
	if newSOPUID2 != newSOPUID {
		t.Error("Same UID should get same replacement across multiple calls")
	}
}

func TestAnonymizerBlankItemZero(t *testing.T) {
	ds := dataset.New()
	_ = ds.Add(element.NewString(tag.PatientID, vr.LO, []string{"12345"}))
	_ = ds.Add(element.NewUnsignedShort(tag.Rows, []uint16{512}))

	profile := &SecurityProfile{rules: make([]profileRule, 0)}
	_ = profile.AddRule("0010,0020", ActionZ) // Zero-length PatientID
	_ = profile.AddRule("0028,0010", ActionZ) // Zero-length Rows

	anon := NewAnonymizer(profile)
	err := anon.AnonymizeInPlace(ds)
	if err != nil {
		t.Fatalf("AnonymizeInPlace failed: %v", err)
	}

	// PatientID should be empty
	patientID, exists := ds.GetString(tag.PatientID)
	if !exists {
		t.Error("PatientID element should exist")
	}
	if patientID != "" {
		t.Errorf("PatientID should be empty, got %q", patientID)
	}
}

func TestAnonymizerSequence(t *testing.T) {
	// Create dataset with sequence
	ds := dataset.New()
	_ = ds.Add(element.NewString(tag.PatientName, vr.PN, []string{testPatientName}))

	seq := dataset.NewSequence(tag.ReferencedStudySequence)
	item := dataset.New()
	_ = item.Add(element.NewString(tag.StudyInstanceUID, vr.UI, []string{testStudyUID}))
	_ = item.Add(element.NewString(tag.StudyDescription, vr.LO, []string{testStudyDescription}))
	seq.AddItem(item)
	_ = ds.Add(seq)

	profile := &SecurityProfile{rules: make([]profileRule, 0)}
	_ = profile.AddRule("0010,0010", ActionX) // Remove PatientName
	_ = profile.AddRule("0020,000D", ActionU) // Replace StudyInstanceUID in sequence
	_ = profile.AddRule("0008,1030", ActionC) // Clean StudyDescription

	anon := NewAnonymizer(profile)
	err := anon.AnonymizeInPlace(ds)
	if err != nil {
		t.Fatalf("AnonymizeInPlace failed: %v", err)
	}

	// PatientName should be removed
	if _, exists := ds.GetString(tag.PatientName); exists {
		t.Error("PatientName should have been removed")
	}

	// Check sequence item was anonymized
	seqElem, exists := ds.Get(tag.ReferencedStudySequence)
	if !exists {
		t.Fatal("Sequence should still exist")
	}

	seqAnon, ok := seqElem.(*dataset.Sequence)
	if !ok {
		t.Fatal("Element is not a sequence")
	}

	if seqAnon.Count() != 1 {
		t.Fatal("Sequence should have 1 item")
	}

	itemAnon := seqAnon.GetItem(0)

	// StudyInstanceUID should be replaced
	studyUID, _ := itemAnon.GetString(tag.StudyInstanceUID)
	if studyUID == testStudyUID {
		t.Error("StudyInstanceUID in sequence should have been replaced")
	}

	// StudyDescription should be cleaned
	studyDesc, _ := itemAnon.GetString(tag.StudyDescription)
	if studyDesc == testStudyDescription {
		t.Error("StudyDescription should have been anonymized")
	}
}

func TestAnonymizerCleanSequencePreservesItems(t *testing.T) {
	ds := dataset.New()
	seq := dataset.NewSequence(tag.ReferencedStudySequence)
	item := dataset.New()
	_ = item.Add(element.NewString(tag.StudyDescription, vr.LO, []string{testStudyDescription}))
	seq.AddItem(item)
	_ = ds.Add(seq)

	profile := &SecurityProfile{rules: make([]profileRule, 0)}
	_ = profile.AddRule("0008,1110", ActionC)
	_ = profile.AddRule("0008,1030", ActionD)

	if err := NewAnonymizer(profile).AnonymizeInPlace(ds); err != nil {
		t.Fatalf("AnonymizeInPlace() error = %v", err)
	}

	got, ok := ds.GetOrNil(tag.ReferencedStudySequence).(*dataset.Sequence)
	if !ok {
		t.Fatalf("cleaned sequence = %T, want *dataset.Sequence", got)
	}
	if got.Count() != 1 {
		t.Fatalf("cleaned sequence has %d items, want one", got.Count())
	}
	if value, _ := got.GetItem(0).GetString(tag.StudyDescription); value != anonymizedString {
		t.Errorf("StudyDescription = %q, want ANONYMOUS", value)
	}
	if got.GetItem(0).Contains(tag.PatientIdentityRemoved) {
		t.Error("nested sequence item contains top-level de-identification declaration")
	}
}

func TestAnonymizerDummySequencePreservesItems(t *testing.T) {
	ds := dataset.New()
	seq := dataset.NewSequence(tag.ReferencedStudySequence)
	item := dataset.New()
	_ = item.Add(element.NewString(tag.PatientName, vr.PN, []string{testPatientName}))
	seq.AddItem(item)
	_ = ds.Add(seq)

	profile := &SecurityProfile{rules: make([]profileRule, 0)}
	_ = profile.AddRule("0008,1110", ActionD)
	_ = profile.AddRule("0010,0010", ActionD)

	if err := NewAnonymizer(profile).AnonymizeInPlace(ds); err != nil {
		t.Fatalf("AnonymizeInPlace() error = %v", err)
	}

	got, ok := ds.GetOrNil(tag.ReferencedStudySequence).(*dataset.Sequence)
	if !ok {
		t.Fatalf("dummy sequence = %T, want *dataset.Sequence", got)
	}
	if got.Count() != 1 {
		t.Fatalf("dummy sequence has %d items, want one", got.Count())
	}
	if value, _ := got.GetItem(0).GetString(tag.PatientName); value != anonymizedString {
		t.Errorf("PatientName = %q, want ANONYMOUS", value)
	}
}

func TestAnonymizerDummyStringsAreValidForVR(t *testing.T) {
	ds := dataset.New()
	values := []struct {
		tag   *tag.Tag
		vr    *vr.VR
		input string
		want  string
	}{
		{tag: tag.StudyDate, vr: vr.DA, input: "20260829", want: "19000101"},
		{tag: tag.AcquisitionDateTime, vr: vr.DT, input: "20260829120000", want: "19000101000000"},
		{tag: tag.StudyTime, vr: vr.TM, input: "120000", want: "000000"},
		{tag: tag.PatientAge, vr: vr.AS, input: "042Y", want: "000Y"},
		{tag: tag.PatientWeight, vr: vr.DS, input: "70.5", want: "0"},
		{tag: tag.InstanceNumber, vr: vr.IS, input: "7", want: "0"},
	}
	profile := &SecurityProfile{rules: make([]profileRule, 0)}
	for _, value := range values {
		_ = ds.Add(element.NewString(value.tag, value.vr, []string{value.input}))
		tagText := value.tag.String()
		_ = profile.AddRule(tagText[1:len(tagText)-1], ActionD)
	}

	if err := NewAnonymizer(profile).AnonymizeInPlace(ds); err != nil {
		t.Fatalf("AnonymizeInPlace() error = %v", err)
	}
	for _, value := range values {
		if got, _ := ds.GetString(value.tag); got != value.want {
			t.Errorf("%s = %q, want %q", value.tag, got, value.want)
		}
	}
}

func TestAnonymizerAddsTopLevelDeidentificationDeclaration(t *testing.T) {
	ds := dataset.New()
	_ = ds.Add(element.NewString(tag.PatientName, vr.PN, []string{testPatientName}))

	if err := NewAnonymizer(nil).AnonymizeInPlace(ds); err != nil {
		t.Fatalf("AnonymizeInPlace() error = %v", err)
	}
	if got, _ := ds.GetString(tag.PatientIdentityRemoved); got != testPatientRemovedYes {
		t.Errorf("PatientIdentityRemoved = %q, want YES", got)
	}
	if got, _ := ds.GetString(tag.DeidentificationMethod); got == "" {
		t.Error("DeidentificationMethod is empty")
	}
}

func TestAnonymizeFileInPlaceRebuildsFileMetaInformation(t *testing.T) {
	const (
		sopClassUID       = ctImageStorageUID
		originalSOPUID    = "1.2.826.0.1.3680043.10.999.1"
		oldImplementation = "1.2.826.0.1.3680043.10.999.2"
	)
	ds := dataset.NewWithTransferSyntax(transfer.ExplicitVRLittleEndian)
	_ = ds.Add(element.NewString(tag.SOPClassUID, vr.UI, []string{ctImageStorageUID}))
	_ = ds.Add(element.NewString(tag.SOPInstanceUID, vr.UI, []string{originalSOPUID}))
	_ = ds.Add(element.NewString(tag.PatientName, vr.PN, []string{testPatientName}))

	source := dataset.NewDefaultFileMetaInformation()
	_ = source.SetMediaStorageSOPClassUID(sopClassUID)
	_ = source.SetMediaStorageSOPInstanceUID(originalSOPUID)
	_ = source.SetTransferSyntax(transfer.ExplicitVRLittleEndian)
	_ = source.SetImplementationClassUID(oldImplementation)
	_ = source.SetImplementationVersionName("OLD_VERSION")
	_ = source.SetSourceApplicationEntityTitle("SOURCE_AE")
	_ = source.SetSendingApplicationEntityTitle("SENDING_AE")
	_ = source.SetReceivingApplicationEntityTitle("RECEIVING_AE")
	_ = source.SetPrivateInformationCreatorUID(oldImplementation)
	_ = source.SetPrivateInformation([]byte("patient-linked private metadata"))

	profile := &SecurityProfile{rules: make([]profileRule, 0)}
	_ = profile.AddRule("0008,0018", ActionU)
	fresh, err := NewAnonymizer(profile).AnonymizeFileInPlace(ds, source)
	if err != nil {
		t.Fatalf("AnonymizeFileInPlace() error = %v", err)
	}
	if fresh == source {
		t.Fatal("AnonymizeFileInPlace() reused input File Meta Information")
	}
	wantSOPUID, _ := ds.GetString(tag.SOPInstanceUID)
	if wantSOPUID == originalSOPUID {
		t.Fatal("SOPInstanceUID was not anonymized")
	}
	if got, _ := fresh.MediaStorageSOPInstanceUID(); got != wantSOPUID {
		t.Errorf("MediaStorageSOPInstanceUID = %q, want %q", got, wantSOPUID)
	}
	if got, _ := fresh.TransferSyntaxUID(); got != transfer.ExplicitVRLittleEndian.UID().UID() {
		t.Errorf("TransferSyntaxUID = %q, want Explicit VR Little Endian", got)
	}
	for _, identifyingTag := range []*tag.Tag{
		tag.SourceApplicationEntityTitle,
		tag.SendingApplicationEntityTitle,
		tag.ReceivingApplicationEntityTitle,
		tag.PrivateInformationCreatorUID,
		tag.PrivateInformation,
	} {
		if fresh.Dataset().Contains(identifyingTag) {
			t.Errorf("fresh File Meta Information contains %s", identifyingTag)
		}
	}
	if got, _ := fresh.ImplementationClassUID(); got == oldImplementation {
		t.Errorf("ImplementationClassUID retained source value %q", got)
	}
}

func TestAnonymizerCustomPatientInfo(t *testing.T) {
	ds := dataset.New()
	_ = ds.Add(element.NewString(tag.PatientName, vr.PN, []string{testPatientName}))
	_ = ds.Add(element.NewString(tag.PatientID, vr.LO, []string{"12345"}))

	profile := NewSecurityProfile(BasicProfile)
	profile.PatientName = customPatientName
	profile.PatientID = customPatientID

	anon := NewAnonymizer(profile)
	err := anon.AnonymizeInPlace(ds)
	if err != nil {
		t.Fatalf("AnonymizeInPlace failed: %v", err)
	}

	// Check custom patient name
	patientName, _ := ds.GetString(tag.PatientName)
	if patientName != customPatientName {
		t.Errorf("PatientName = %q, want ANONYMOUS^PATIENT", patientName)
	}

	// Check custom patient ID
	patientID, _ := ds.GetString(tag.PatientID)
	if patientID != customPatientID {
		t.Errorf("PatientID = %q, want ANON-ID-001", patientID)
	}
}

func TestSecurityProfileOverrideActionKeepsPatientID(t *testing.T) {
	const sopInstanceUID = "1.2.840.10008.1.2.3.4"

	ds := dataset.New()
	_ = ds.Add(element.NewString(tag.PatientName, vr.PN, []string{testPatientName}))
	_ = ds.Add(element.NewString(tag.PatientID, vr.LO, []string{explicitlyKeptPatientID}))
	_ = ds.Add(element.NewString(tag.SOPInstanceUID, vr.UI, []string{sopInstanceUID}))

	profile := NewSecurityProfile(BasicProfile | RetainUIDs)
	profile.OverrideAction(tag.PatientID, ActionK)

	if err := NewAnonymizer(profile).AnonymizeInPlace(ds); err != nil {
		t.Fatalf("AnonymizeInPlace() error = %v", err)
	}

	if patientID, _ := ds.GetString(tag.PatientID); patientID != explicitlyKeptPatientID {
		t.Errorf("PatientID = %q, want original value", patientID)
	}
	if patientName, _ := ds.GetString(tag.PatientName); patientName != "" {
		t.Errorf("PatientName = %q, want empty", patientName)
	}
	if got, _ := ds.GetString(tag.SOPInstanceUID); got != sopInstanceUID {
		t.Errorf("SOPInstanceUID = %q, want original value", got)
	}
	if got, _ := ds.GetString(tag.PatientIdentityRemoved); got != "YES" {
		t.Errorf("PatientIdentityRemoved = %q, want YES", got)
	}
	if got, _ := ds.GetString(tag.DeidentificationMethod); !strings.Contains(got, tag.PatientID.String()) {
		t.Errorf("DeidentificationMethod = %q, want retained PatientID override", got)
	}
}

func TestExplicitKeepWithConfiguredReplacementReportsIdentityRemoved(t *testing.T) {
	ds := dataset.New()
	_ = ds.Add(element.NewString(tag.PatientID, vr.LO, []string{explicitlyKeptPatientID}))
	profile := NewSecurityProfile(BasicProfile)
	profile.OverrideAction(tag.PatientID, ActionK)
	profile.PatientID = customPatientID

	if err := NewAnonymizer(profile).AnonymizeInPlace(ds); err != nil {
		t.Fatalf("AnonymizeInPlace() error = %v", err)
	}
	if got, _ := ds.GetString(tag.PatientID); got != profile.PatientID {
		t.Errorf("PatientID = %q, want configured replacement", got)
	}
	if got, _ := ds.GetString(tag.PatientIdentityRemoved); got != testPatientRemovedYes {
		t.Errorf("PatientIdentityRemoved = %q, want YES", got)
	}
}

func TestAnonymizeDeepClonesSequenceItems(t *testing.T) {
	item := dataset.New()
	_ = item.Add(element.NewString(tag.PatientID, vr.LO, []string{explicitlyKeptPatientID}))
	seq := dataset.NewSequence(tag.ReferencedStudySequence)
	seq.AddItem(item)
	ds := dataset.New()
	_ = ds.Add(seq)

	profile := &SecurityProfile{rules: make([]profileRule, 0)}
	_ = profile.AddRule("0010,0020", ActionD)
	got, err := NewAnonymizer(profile).Anonymize(ds)
	if err != nil {
		t.Fatalf("Anonymize() error = %v", err)
	}

	gotSeq := got.GetOrNil(tag.ReferencedStudySequence).(*dataset.Sequence)
	if value, _ := gotSeq.GetItem(0).GetString(tag.PatientID); value == explicitlyKeptPatientID {
		t.Fatal("anonymized sequence item retained the original PatientID")
	}
	if value, _ := item.GetString(tag.PatientID); value != explicitlyKeptPatientID {
		t.Errorf("original sequence PatientID = %q, want patient-123", value)
	}
}

func TestCustomPatientReplacementsSurviveRemoveAction(t *testing.T) {
	profile := &SecurityProfile{
		rules:       make([]profileRule, 0),
		PatientName: customPatientName,
		PatientID:   customPatientID,
	}
	_ = profile.AddRule("0010,0010", ActionX)
	_ = profile.AddRule("0010,0020", ActionX)
	ds := dataset.New()
	_ = ds.Add(element.NewString(tag.PatientName, vr.PN, []string{testPatientName}))
	_ = ds.Add(element.NewString(tag.PatientID, vr.LO, []string{explicitlyKeptPatientID}))

	if err := NewAnonymizer(profile).AnonymizeInPlace(ds); err != nil {
		t.Fatalf("AnonymizeInPlace() error = %v", err)
	}
	if got, _ := ds.GetString(tag.PatientName); got != profile.PatientName {
		t.Errorf("PatientName = %q, want %q", got, profile.PatientName)
	}
	if got, _ := ds.GetString(tag.PatientID); got != profile.PatientID {
		t.Errorf("PatientID = %q, want %q", got, profile.PatientID)
	}

	absent := dataset.New()
	if err := NewAnonymizer(profile).AnonymizeInPlace(absent); err != nil {
		t.Fatalf("AnonymizeInPlace(absent) error = %v", err)
	}
	if absent.Contains(tag.PatientName) || absent.Contains(tag.PatientID) {
		t.Fatal("custom replacements added patient attributes that were absent")
	}
}

func TestAnonymizeFileInPlaceAppliesSourceTransferSyntaxToDataset(t *testing.T) {
	ds := dataset.New()
	_ = ds.Add(element.NewString(tag.SOPClassUID, vr.UI, []string{ctImageStorageUID}))
	_ = ds.Add(element.NewString(tag.SOPInstanceUID, vr.UI, []string{"1.2.826.0.1.3680043.10.999.1"}))
	source := dataset.NewDefaultFileMetaInformation()
	_ = source.SetTransferSyntax(transfer.ExplicitVRBigEndian)

	fmi, err := NewAnonymizer(&SecurityProfile{}).AnonymizeFileInPlace(ds, source)
	if err != nil {
		t.Fatalf("AnonymizeFileInPlace() error = %v", err)
	}
	if ds.InternalTransferSyntax() != transfer.ExplicitVRBigEndian {
		t.Fatalf("Dataset transfer syntax = %v, want Explicit VR Big Endian", ds.InternalTransferSyntax())
	}
	if got, _ := fmi.TransferSyntax(); got != transfer.ExplicitVRBigEndian {
		t.Fatalf("File Meta transfer syntax = %v, want Explicit VR Big Endian", got)
	}
}

func TestAnonymizerClone(t *testing.T) {
	ds := dataset.New()
	_ = ds.Add(element.NewString(tag.PatientName, vr.PN, []string{testPatientName}))
	_ = ds.Add(element.NewString(tag.PatientID, vr.LO, []string{"12345"}))

	profile := &SecurityProfile{rules: make([]profileRule, 0)}
	_ = profile.AddRule("0010,0010", ActionX) // Remove PatientName

	anon := NewAnonymizer(profile)
	anonDS, err := anon.Anonymize(ds)
	if err != nil {
		t.Fatalf("Anonymize failed: %v", err)
	}

	// Original should be unchanged
	if _, exists := ds.GetString(tag.PatientName); !exists {
		t.Error("Original dataset should not be modified")
	}

	// Clone should be anonymized
	if _, exists := anonDS.GetString(tag.PatientName); exists {
		t.Error("Cloned dataset should have PatientName removed")
	}
}

func TestSecurityProfileActions(t *testing.T) {
	tests := []struct {
		action   SecurityProfileAction
		expected string
	}{
		{ActionD, "D"},
		{ActionZ, "Z"},
		{ActionX, "X"},
		{ActionK, "K"},
		{ActionC, "C"},
		{ActionU, "U"},
	}

	for _, tt := range tests {
		t.Run(tt.expected, func(t *testing.T) {
			str := tt.action.String()
			if str != tt.expected {
				t.Errorf("String() = %q, want %q", str, tt.expected)
			}
		})
	}
}

func TestSecurityProfileOptions(t *testing.T) {
	// Test combined options
	options := BasicProfile | RetainUIDs | RetainDeviceIdent

	profile := NewSecurityProfile(options)
	if profile == nil {
		t.Fatal("NewSecurityProfile returned nil")
		return
	}
	if len(profile.rules) == 0 {
		t.Error("Profile with combined options should have rules")
	}
}

func TestAnonymizerBlankItemPreservesBinaryVR(t *testing.T) {
	tests := []struct {
		name  string
		elem  element.Element
		want  *vr.VR
		units int
	}{
		{"OB", element.NewOtherByte(tag.New(0x0028, 0x9001), []byte{1, 2}), vr.OB, 2},
		{"OW", element.NewOtherWord(tag.New(0x0028, 0x9002), []byte{1, 2}), vr.OW, 2},
		{"OD", element.NewOtherDouble(tag.New(0x0028, 0x9003), make([]byte, 8)), vr.OD, 8},
		{"OF", element.NewOtherFloat(tag.New(0x0028, 0x9004), make([]byte, 4)), vr.OF, 4},
		{"OL", element.NewOtherLong(tag.New(0x0028, 0x9005), make([]byte, 4)), vr.OL, 4},
		{"OV", element.NewOtherVeryLong(tag.New(0x0028, 0x9006), make([]byte, 8)), vr.OV, 8},
		{"UN", element.NewUnknown(tag.New(0x0028, 0x9007), []byte{1, 2}), vr.UN, 2},
	}

	for _, tt := range tests {
		for _, action := range []SecurityProfileAction{ActionD, ActionZ} {
			t.Run(tt.name+"/"+action.String(), func(t *testing.T) {
				ds := dataset.New()
				ds.SetAutoValidate(false)
				if err := ds.Add(tt.elem); err != nil {
					t.Fatalf("Add() error = %v", err)
				}
				profile := &SecurityProfile{}
				tagText := tt.elem.Tag().String()
				if err := profile.AddRule(tagText[1:len(tagText)-1], action); err != nil {
					t.Fatalf("AddRule() error = %v", err)
				}
				if err := NewAnonymizer(profile).AnonymizeInPlace(ds); err != nil {
					t.Fatalf("AnonymizeInPlace() error = %v", err)
				}

				got, ok := ds.Get(tt.elem.Tag())
				if !ok {
					t.Fatal("element missing after anonymization")
				}
				if got.ValueRepresentation() != tt.want {
					t.Fatalf("VR = %s, want %s", got.ValueRepresentation(), tt.want)
				}
				wantLen := 0
				if action == ActionD {
					wantLen = tt.units
				}
				if got.Length() != uint32(wantLen) {
					t.Fatalf("length = %d, want %d", got.Length(), wantLen)
				}
			})
		}
	}
}

func TestAnonymizerShiftsRetainedDatesAndMarksModified(t *testing.T) {
	ds := dataset.New()
	if err := ds.Add(element.NewString(tag.AcquisitionDate, vr.DA, []string{"20200101"})); err != nil {
		t.Fatal(err)
	}
	if err := ds.Add(element.NewString(tag.SOPClassUID, vr.UI, []string{ctImageStorageUID})); err != nil {
		t.Fatal(err)
	}

	anon := NewAnonymizer(NewSecurityProfile(BasicProfile | RetainLongModifDates))
	if err := anon.AnonymizeInPlace(ds); err != nil {
		t.Fatalf("AnonymizeInPlace() error = %v", err)
	}
	got, _ := ds.GetString(tag.AcquisitionDate)
	if got == "20200101" || got == "19000101" {
		t.Fatalf("AcquisitionDate = %q, want a shifted date", got)
	}
	if modified, ok := ds.GetString(tag.LongitudinalTemporalInformationModified); !ok || modified != temporalInfoModified {
		t.Fatalf("(0028,0303) = %q,%v, want MODIFIED", modified, ok)
	}
}

func TestAnonymizerRemovesGroup0004(t *testing.T) {
	ds := dataset.New()
	if err := ds.Add(element.NewString(tag.SOPClassUID, vr.UI, []string{ctImageStorageUID})); err != nil {
		t.Fatal(err)
	}
	group4 := tag.New(0x0004, 0x0002)
	if err := ds.Add(element.NewOtherByte(group4, []byte{0, 0})); err != nil {
		t.Fatal(err)
	}
	anon := NewAnonymizer(NewSecurityProfile(BasicProfile))
	if err := anon.AnonymizeInPlace(ds); err != nil {
		t.Fatalf("AnonymizeInPlace() error = %v", err)
	}
	if ds.Contains(group4) {
		t.Fatal("Group 0004 element was not removed")
	}
}

func TestAnonymizerRetainSafePrivateKeepsCreatorRemovesData(t *testing.T) {
	ds := dataset.New()
	creatorTag := tag.New(0x0009, 0x0010)
	dataTag := tag.New(0x0009, 0x1001)
	if err := ds.Add(element.NewString(creatorTag, vr.LO, []string{testPrivateCreatorName})); err != nil {
		t.Fatal(err)
	}
	if err := ds.Add(element.NewString(dataTag, vr.LO, []string{"secret"})); err != nil {
		t.Fatal(err)
	}
	anon := NewAnonymizer(NewSecurityProfile(BasicProfile | RetainSafePrivate))
	if err := anon.AnonymizeInPlace(ds); err != nil {
		t.Fatalf("AnonymizeInPlace() error = %v", err)
	}
	if got, ok := ds.GetString(creatorTag); !ok || got != testPrivateCreatorName {
		t.Fatalf("Private Creator = %q,%v; want kept value", got, ok)
	}
	if ds.Contains(dataTag) {
		t.Fatal("unsafe private data element was not removed")
	}
}

func TestAnonymizerOverrideActionBeatsRetainSafePrivate(t *testing.T) {
	ds := dataset.New()
	creatorTag := tag.New(0x0009, 0x0010)
	numericTag := tag.New(0x0009, 0x1001)
	if err := ds.Add(element.NewString(creatorTag, vr.LO, []string{testPrivateCreatorName})); err != nil {
		t.Fatal(err)
	}
	if err := ds.Add(element.NewUnsignedShort(numericTag, []uint16{7})); err != nil {
		t.Fatal(err)
	}

	profile := NewSecurityProfile(BasicProfile | RetainSafePrivate)
	// A private numeric VR would be kept by Retain Safe Private, but the
	// documented precedence puts an explicit caller override first.
	profile.OverrideAction(numericTag, ActionX)

	if err := NewAnonymizer(profile).AnonymizeInPlace(ds); err != nil {
		t.Fatalf("AnonymizeInPlace() error = %v", err)
	}
	if ds.Contains(numericTag) {
		t.Fatal("override ActionX did not remove the private numeric element")
	}
	if got, ok := ds.GetString(creatorTag); !ok || got != testPrivateCreatorName {
		t.Fatalf("Private Creator = %q,%v; want kept value", got, ok)
	}
}

func TestAnonymizerExactProfileRuleBeatsRetainSafePrivate(t *testing.T) {
	ds := dataset.New()
	dataTag := tag.New(0x0009, 0x1001)
	if err := ds.Add(element.NewString(dataTag, vr.LO, []string{"secret"})); err != nil {
		t.Fatal(err)
	}

	profile := &SecurityProfile{options: BasicProfile | RetainSafePrivate}
	if err := profile.AddRule("0009,1001", ActionD); err != nil {
		t.Fatalf("AddRule() error = %v", err)
	}

	if err := NewAnonymizer(profile).AnonymizeInPlace(ds); err != nil {
		t.Fatalf("AnonymizeInPlace() error = %v", err)
	}
	// The exact profile row wins over the option's textual-private removal.
	if got, ok := ds.GetString(dataTag); !ok || got != anonymizedString {
		t.Fatalf("private data = %q,%v; want %q from ActionD", got, ok, anonymizedString)
	}
}

func TestAnonymizerKeepsGroup0004ForDICOMDIR(t *testing.T) {
	ds := dataset.New()
	if err := ds.Add(dataset.NewSequence(tag.DirectoryRecordSequence)); err != nil {
		t.Fatal(err)
	}
	group4 := tag.New(0x0004, 0x1130) // FileSetID-like group 0004 element
	if err := ds.Add(element.NewString(group4, vr.CS, []string{"FILESET"})); err != nil {
		t.Fatal(err)
	}
	anon := NewAnonymizer(NewSecurityProfile(BasicProfile))
	if err := anon.AnonymizeInPlace(ds); err != nil {
		t.Fatalf("AnonymizeInPlace() error = %v", err)
	}
	if !ds.Contains(group4) || !ds.Contains(tag.DirectoryRecordSequence) {
		t.Fatal("DICOMDIR Group 0004 attributes must be preserved")
	}
}

func TestAnonymizerRetainFullDatesKeepsValuesAndMarksUnmodified(t *testing.T) {
	ds := dataset.New()
	if err := ds.Add(element.NewString(tag.StudyDate, vr.DA, []string{"20200101"})); err != nil {
		t.Fatal(err)
	}
	anon := NewAnonymizer(NewSecurityProfile(BasicProfile | RetainLongFullDates))
	if err := anon.AnonymizeInPlace(ds); err != nil {
		t.Fatalf("AnonymizeInPlace() error = %v", err)
	}
	if got, _ := ds.GetString(tag.StudyDate); got != "20200101" {
		t.Fatalf("StudyDate = %q, want unchanged 20200101", got)
	}
	if got, ok := ds.GetString(tag.LongitudinalTemporalInformationModified); !ok || got != "UNMODIFIED" {
		t.Fatalf("(0028,0303) = %q,%v, want UNMODIFIED", got, ok)
	}
}

func TestAnonymizerAddsTemporalMarkerWithoutDateAttribute(t *testing.T) {
	tests := []struct {
		name   string
		option SecurityProfileOptions
		want   string
	}{
		{name: "modified", option: RetainLongModifDates, want: temporalInfoModified},
		{name: "unmodified", option: RetainLongFullDates, want: "UNMODIFIED"},
	}
	for _, tt := range tests {
		t.Run(tt.name+"/no-date", func(t *testing.T) {
			ds := dataset.New()
			if err := ds.Add(element.NewString(tag.SOPClassUID, vr.UI, []string{ctImageStorageUID})); err != nil {
				t.Fatal(err)
			}
			if err := NewAnonymizer(NewSecurityProfile(BasicProfile | tt.option)).AnonymizeInPlace(ds); err != nil {
				t.Fatalf("AnonymizeInPlace() error = %v", err)
			}
			if got, ok := ds.GetString(tag.LongitudinalTemporalInformationModified); !ok || got != tt.want {
				t.Fatalf("(0028,0303) = %q,%v, want %s", got, ok, tt.want)
			}
		})
		t.Run(tt.name+"/instance-creation-date-only", func(t *testing.T) {
			ds := dataset.New()
			if err := ds.Add(element.NewString(tag.InstanceCreationDate, vr.DA, []string{"20200101"})); err != nil {
				t.Fatal(err)
			}
			if err := NewAnonymizer(NewSecurityProfile(BasicProfile | tt.option)).AnonymizeInPlace(ds); err != nil {
				t.Fatalf("AnonymizeInPlace() error = %v", err)
			}
			if got, ok := ds.GetString(tag.LongitudinalTemporalInformationModified); !ok || got != tt.want {
				t.Fatalf("(0028,0303) = %q,%v, want %s", got, ok, tt.want)
			}
		})
	}
}

func TestAnonymizerTemporalMarkerOnlyAtTopLevel(t *testing.T) {
	item := dataset.New()
	if err := item.Add(element.NewString(tag.InstanceCreationDate, vr.DA, []string{"20200101"})); err != nil {
		t.Fatal(err)
	}
	ds := dataset.New()
	if err := ds.Add(dataset.NewSequenceWithItems(tag.ProcedureCodeSequence, []*dataset.Dataset{item})); err != nil {
		t.Fatal(err)
	}
	profile := NewSecurityProfile(BasicProfile | RetainLongModifDates)
	profile.OverrideAction(tag.ProcedureCodeSequence, ActionK)
	if err := NewAnonymizer(profile).AnonymizeInPlace(ds); err != nil {
		t.Fatalf("AnonymizeInPlace() error = %v", err)
	}
	if got, ok := ds.GetString(tag.LongitudinalTemporalInformationModified); !ok || got != temporalInfoModified {
		t.Fatalf("top-level (0028,0303) = %q,%v, want MODIFIED", got, ok)
	}
	if item.Contains(tag.LongitudinalTemporalInformationModified) {
		t.Fatal("sequence item must not receive (0028,0303)")
	}
}

func TestAnonymizerTemporalMarkerDefaultUnaffected(t *testing.T) {
	ds := dataset.New()
	if err := ds.Add(element.NewString(tag.StudyDate, vr.DA, []string{"20200101"})); err != nil {
		t.Fatal(err)
	}
	if err := NewAnonymizer(nil).AnonymizeInPlace(ds); err != nil {
		t.Fatalf("AnonymizeInPlace() error = %v", err)
	}
	if ds.Contains(tag.LongitudinalTemporalInformationModified) {
		t.Fatal("default profile must not add (0028,0303)")
	}
}

func TestShiftDTValue(t *testing.T) {
	tests := []struct {
		name       string
		input      string
		offsetDays int
		want       string
		wantOK     bool
	}{
		// Legitimate full-precision values keep time, fraction, and timezone.
		{name: "full datetime with offset", input: "20260102120000+0800", offsetDays: -10000, want: "19980817120000+0800", wantOK: true},
		{name: "fractional seconds", input: "20260102120000.123456", offsetDays: -10000, want: "19980817120000.123456", wantOK: true},
		{name: "fraction and negative offset", input: "20260102120000.123456-0500", offsetDays: -10000, want: "19980817120000.123456-0500", wantOK: true},
		{name: "date only", input: "20260102", offsetDays: -10000, want: "19980817", wantOK: true},
		{name: "hour precision", input: "2026010212", offsetDays: -10000, want: "1998081712", wantOK: true},
		{name: "leap day minus one", input: "20240229120000.123+0800", offsetDays: -1, want: "20240228120000.123+0800", wantOK: true},
		{name: "leap day plus one", input: "20240229", offsetDays: 1, want: "20240301", wantOK: true},

		// Reduced precision anchors on the first day, shifts, then restores precision.
		{name: "year only", input: "2024", offsetDays: -10000, want: "1996", wantOK: true},
		{name: "year and positive timezone", input: "2024+0800", offsetDays: -10000, want: "1996+0800", wantOK: true},
		{name: "year and max offset", input: "2024+1400", offsetDays: -10000, want: "1996+1400", wantOK: true},
		{name: "year and min offset", input: "2024-1200", offsetDays: -10000, want: "1996-1200", wantOK: true},
		{name: "year month", input: "202401", offsetDays: -10000, want: "199608", wantOK: true},
		{name: "year month cross year backward", input: "202401", offsetDays: -1, want: "202312", wantOK: true},
		{name: "year month cross year forward", input: "202312", offsetDays: 31, want: "202401", wantOK: true},
		{name: "year month cross month through leap day", input: "202403", offsetDays: -1, want: "202402", wantOK: true},
		{name: "year month cross month forward", input: "202402", offsetDays: 30, want: "202403", wantOK: true},
		{name: "year month negative timezone", input: "202412-0500", offsetDays: -10000, want: "199707-0500", wantOK: true},
		{name: "year month positive timezone", input: "202412+0830", offsetDays: -10000, want: "199707+0830", wantOK: true},

		// Invalid reduced-precision input must fail rather than pass through.
		{name: "invalid month", input: "202413", offsetDays: -10000},
		{name: "zero month", input: "202400", offsetDays: -10000},
		{name: "invalid month with timezone", input: "202413+0800", offsetDays: -10000},
		{name: "invalid positive offset range", input: "2024+1500", offsetDays: -10000},
		{name: "invalid offset minutes", input: "2024+1401", offsetDays: -10000},
		{name: "invalid negative offset range", input: "2024-1300", offsetDays: -10000},
		{name: "negative zero offset", input: "2024-0000", offsetDays: -10000},
		{name: "short offset", input: "2024+08", offsetDays: -10000},
		{name: "odd precision", input: "20245", offsetDays: -10000},
		{name: "too short", input: "202", offsetDays: -10000},
		{name: "invalid full value hour", input: "20240101250000", offsetDays: -10000},
		{name: "invalid full calendar date", input: "20240230", offsetDays: -10000},
		{name: "too many fraction digits", input: "20240101120000.1234567", offsetDays: -10000},
		{name: "ampersand offset", input: "20240101120000&+0800", offsetDays: -10000},

		// Query ranges accepted by VR validation are not anonymizable values.
		{name: "date range", input: "20000101-20010101", offsetDays: -10000},
		{name: "open start range", input: "-20010101", offsetDays: -10000},
		{name: "open end range", input: "20000101-", offsetDays: -10000},
		{name: "reduced range", input: "202401-202403", offsetDays: -10000},
		{name: "year range", input: "2024-2025", offsetDays: -10000},

		// Shifting outside the four-digit DT year range must fail.
		{name: "underflow full datetime", input: "00010101000000", offsetDays: -10000},
		{name: "underflow year", input: "0001+0800", offsetDays: -10000},
		{name: "underflow month", input: "000101", offsetDays: -10000},
		{name: "overflow reduced year", input: "9999", offsetDays: 10000},
		{name: "overflow full date", input: "99991231", offsetDays: 1},
		{name: "overflow extreme offset", input: "2024", offsetDays: math.MaxInt},
		{name: "underflow extreme offset", input: "2024", offsetDays: math.MinInt},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := shiftDTValue(tt.input, tt.offsetDays)
			if ok != tt.wantOK {
				t.Fatalf("shiftDTValue(%q, %d) ok = %v, got %q, want ok %v", tt.input, tt.offsetDays, ok, got, tt.wantOK)
			}
			if got != tt.want {
				t.Errorf("shiftDTValue(%q, %d) = %q, want %q", tt.input, tt.offsetDays, got, tt.want)
			}
		})
	}
}

func TestAnonymizerShiftsDateTimeWithRetainLongModifDates(t *testing.T) {
	const dummyDateTime = "19000101000000"
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "reduced year positive timezone", input: "2024+0800", want: "1996+0800"},
		{name: "reduced year month negative timezone", input: "202412-0500", want: "199707-0500"},
		{name: "full precision fraction timezone", input: "20260102120000.123456+0800", want: "19980817120000.123456+0800"},
		{name: "full precision leap day", input: "20240229120000.123-0500", want: "19961013120000.123-0500"},
		{name: "invalid reduced month", input: "202413+0800", want: dummyDateTime},
		{name: "invalid reduced timezone", input: "2024+1500", want: dummyDateTime},
		{name: "query range", input: "20000101-20010101", want: dummyDateTime},
		{name: "underflow full datetime", input: "00010101000000", want: dummyDateTime},
		{name: "underflow reduced year", input: "0001+0800", want: dummyDateTime},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ds := dataset.New()
			ds.SetAutoValidate(false) // Invalid source values must reach the anonymizer.
			if err := ds.Add(element.NewString(tag.AcquisitionDateTime, vr.DT, []string{tt.input})); err != nil {
				t.Fatal(err)
			}
			anon := NewAnonymizer(NewSecurityProfile(BasicProfile | RetainLongModifDates))
			if err := anon.AnonymizeInPlace(ds); err != nil {
				t.Fatalf("AnonymizeInPlace() error = %v", err)
			}
			got, ok := ds.GetString(tag.AcquisitionDateTime)
			if !ok || got != tt.want {
				t.Errorf("AcquisitionDateTime = %q, %v; want %q", got, ok, tt.want)
			}
			if marker, ok := ds.GetString(tag.LongitudinalTemporalInformationModified); !ok || marker != temporalInfoModified {
				t.Errorf("(0028,0303) = %q, %v; want %q", marker, ok, temporalInfoModified)
			}
		})
	}
}

func TestShiftDAValue(t *testing.T) {
	tests := []struct {
		name       string
		input      string
		offsetDays int
		want       string
		wantOK     bool
	}{
		{name: "normal shift", input: "20260102", offsetDays: -10000, want: "19980817", wantOK: true},
		{name: "leap day minus one", input: "20240229", offsetDays: -1, want: "20240228", wantOK: true},
		{name: "leap day plus one", input: "20240229", offsetDays: 1, want: "20240301", wantOK: true},
		{name: "year zero forward", input: "00001231", offsetDays: 1, want: "00010101", wantOK: true},
		{name: "year zero backward", input: "00010101", offsetDays: -1, want: "00001231", wantOK: true},

		// Shifting outside the four-digit DA year range must fail.
		{name: "underflow", input: "00010101", offsetDays: -10000},
		{name: "underflow year zero", input: "00000101", offsetDays: -1},
		{name: "overflow", input: "99991231", offsetDays: 1},
		{name: "overflow large", input: "99991231", offsetDays: 10000},

		// Invalid input and extreme offsets must fail.
		{name: "invalid calendar date", input: "20240230", offsetDays: -10000},
		{name: "invalid format", input: "2024", offsetDays: -10000},
		{name: "query range", input: "20240101-20240201", offsetDays: -10000},
		{name: "overflow extreme offset", input: "20240101", offsetDays: math.MaxInt},
		{name: "underflow extreme offset", input: "20240101", offsetDays: math.MinInt},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := shiftDAValue(tt.input, tt.offsetDays)
			if ok != tt.wantOK {
				t.Fatalf("shiftDAValue(%q, %d) ok = %v, got %q, want ok %v", tt.input, tt.offsetDays, ok, got, tt.wantOK)
			}
			if got != tt.want {
				t.Errorf("shiftDAValue(%q, %d) = %q, want %q", tt.input, tt.offsetDays, got, tt.want)
			}
		})
	}
}

func TestAnonymizerRetainLongModifDatesShiftsDAUnderflowToDummy(t *testing.T) {
	for _, input := range []string{"00000101", "00010101"} {
		t.Run(input, func(t *testing.T) {
			ds := dataset.New()
			if err := ds.Add(element.NewString(tag.StudyDate, vr.DA, []string{input})); err != nil {
				t.Fatal(err)
			}
			anon := NewAnonymizer(NewSecurityProfile(BasicProfile | RetainLongModifDates))
			if err := anon.AnonymizeInPlace(ds); err != nil {
				t.Fatalf("AnonymizeInPlace() error = %v", err)
			}
			got, ok := ds.GetString(tag.StudyDate)
			if !ok || got != "19000101" {
				t.Errorf("StudyDate = %q, %v; want dummy 19000101", got, ok)
			}
			if marker, ok := ds.GetString(tag.LongitudinalTemporalInformationModified); !ok || marker != temporalInfoModified {
				t.Errorf("(0028,0303) = %q, %v; want %q", marker, ok, temporalInfoModified)
			}
		})
	}
}

func TestAnonymizerRetainLongModifDatesShiftsMultiValuedDA(t *testing.T) {
	tests := []struct {
		name       string
		values     []string
		want       []string
		offsetDays int
		validate   bool
	}{
		{
			name:       "valid values preserve VM",
			values:     []string{"20240101", "20240102"},
			want:       []string{"19960815", "19960816"},
			offsetDays: -10000,
			validate:   true,
		},
		{
			name:       "invalid and underflow components keep cardinality",
			values:     []string{"20240101", "00010101", "bogus"},
			want:       []string{"19960815", "19000101", "19000101"},
			offsetDays: -10000,
		},
		{
			name:       "overflow component keeps cardinality",
			values:     []string{"99991231", "20240101"},
			want:       []string{"19000101", "20240102"},
			offsetDays: 1,
			validate:   true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ds := dataset.New()
			ds.SetAutoValidate(tt.validate)
			if err := ds.Add(element.NewString(tag.DateOfLastCalibration, vr.DA, tt.values)); err != nil {
				t.Fatal(err)
			}
			anon := NewAnonymizer(NewSecurityProfile(BasicProfile | RetainLongModifDates))
			anon.dateOffsetDays = tt.offsetDays
			if err := anon.AnonymizeInPlace(ds); err != nil {
				t.Fatalf("AnonymizeInPlace() error = %v", err)
			}
			got, ok := ds.GetStrings(tag.DateOfLastCalibration)
			if !ok {
				t.Fatalf("GetStrings(%s) failed", tag.DateOfLastCalibration)
			}
			assertAnonymizerStringValues(t, got, tt.want)
		})
	}
}

func TestAnonymizerRetainLongModifDatesShiftsMultiValuedDT(t *testing.T) {
	tests := []struct {
		name       string
		values     []string
		want       []string
		offsetDays int
		validate   bool
	}{
		{
			name:       "valid values preserve VM",
			values:     []string{"20240101120000+0800", "20240102130000.123456-0500"},
			want:       []string{"19960815120000+0800", "19960816130000.123456-0500"},
			offsetDays: -10000,
			validate:   true,
		},
		{
			name:       "invalid and underflow components keep cardinality",
			values:     []string{"20240101120000", "00010101000000", "bogus"},
			want:       []string{"19960815120000", "19000101000000", "19000101000000"},
			offsetDays: -10000,
		},
		{
			name:       "overflow component keeps cardinality",
			values:     []string{"99991231", "20240101120000+0800"},
			want:       []string{"19000101000000", "20240102120000+0800"},
			offsetDays: 1,
			validate:   true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ds := dataset.New()
			ds.SetAutoValidate(tt.validate)
			if err := ds.Add(element.NewString(tag.SelectorDTValue, vr.DT, tt.values)); err != nil {
				t.Fatal(err)
			}
			anon := NewAnonymizer(NewSecurityProfile(BasicProfile | RetainLongModifDates))
			anon.dateOffsetDays = tt.offsetDays
			if err := anon.AnonymizeInPlace(ds); err != nil {
				t.Fatalf("AnonymizeInPlace() error = %v", err)
			}
			got, ok := ds.GetStrings(tag.SelectorDTValue)
			if !ok {
				t.Fatalf("GetStrings(%s) failed", tag.SelectorDTValue)
			}
			assertAnonymizerStringValues(t, got, tt.want)
		})
	}
}

func assertAnonymizerStringValues(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("values = %q, want %q (cardinality %d vs %d)", got, want, len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("value[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}
