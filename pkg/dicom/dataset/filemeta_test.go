// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package dataset

import (
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/dicom/uid"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
)

func TestNewFileMetaInformation(t *testing.T) {
	fmi := NewFileMetaInformation()
	if fmi == nil {
		t.Fatal("NewFileMetaInformation returned nil")
	}
	if fmi.dataset == nil {
		t.Fatal("FileMetaInformation dataset is nil")
	}
}

func TestNewDefaultFileMetaInformation(t *testing.T) {
	fmi := NewDefaultFileMetaInformation()
	if fmi == nil {
		t.Fatal("NewDefaultFileMetaInformation returned nil")
	}

	// Check version
	version, ok := fmi.Version()
	if !ok {
		t.Error("Version not set")
	} else if len(version) != 2 || version[0] != 0x00 || version[1] != 0x01 {
		t.Errorf("Expected version {0x00, 0x01}, got %v", version)
	}

	// Check implementation class UID
	implClassUID, ok := fmi.ImplementationClassUID()
	if !ok {
		t.Error("ImplementationClassUID not set")
	} else if implClassUID != uid.GoDicomImplementationClassUID {
		t.Errorf("Expected ImplementationClassUID %s, got %s", uid.GoDicomImplementationClassUID, implClassUID)
	}

	// Check implementation version name
	implVersionName, ok := fmi.ImplementationVersionName()
	if !ok {
		t.Error("ImplementationVersionName not set")
	} else if implVersionName != uid.GoDicomImplementationVersionName {
		t.Errorf("Expected ImplementationVersionName %s, got %s", uid.GoDicomImplementationVersionName, implVersionName)
	}
}

func TestFileMetaInformationSetAndGet(t *testing.T) {
	fmi := NewFileMetaInformation()

	// Test MediaStorageSOPClassUID
	testUID := testSOPClassUID
	_ = fmi.SetMediaStorageSOPClassUID(testUID)
	retrievedUID, ok := fmi.MediaStorageSOPClassUID()
	if !ok {
		t.Error("MediaStorageSOPClassUID not retrieved")
	} else if retrievedUID != testUID {
		t.Errorf("Expected MediaStorageSOPClassUID %s, got %s", testUID, retrievedUID)
	}

	// Test MediaStorageSOPInstanceUID
	testInstanceUID := testMediaStorageSOPInstanceUID
	_ = fmi.SetMediaStorageSOPInstanceUID(testInstanceUID)
	retrievedInstanceUID, ok := fmi.MediaStorageSOPInstanceUID()
	if !ok {
		t.Error("MediaStorageSOPInstanceUID not retrieved")
	} else if retrievedInstanceUID != testInstanceUID {
		t.Errorf("Expected MediaStorageSOPInstanceUID %s, got %s", testInstanceUID, retrievedInstanceUID)
	}

	// Test TransferSyntaxUID
	testTSUID := transfer.ExplicitVRLittleEndian.UID().UID()
	_ = fmi.SetTransferSyntaxUID(testTSUID)
	retrievedTSUID, ok := fmi.TransferSyntaxUID()
	if !ok {
		t.Error("TransferSyntaxUID not retrieved")
	} else if retrievedTSUID != testTSUID {
		t.Errorf("Expected TransferSyntaxUID %s, got %s", testTSUID, retrievedTSUID)
	}
}

func TestFileMetaInformationTransferSyntax(t *testing.T) {
	fmi := NewFileMetaInformation()
	_ = fmi.SetTransferSyntax(transfer.ExplicitVRLittleEndian)

	ts, ok := fmi.TransferSyntax()
	if !ok {
		t.Fatal("TransferSyntax not retrieved")
	}
	if ts.UID().UID() != transfer.ExplicitVRLittleEndian.UID().UID() {
		t.Errorf("Expected transfer syntax %s, got %s",
			transfer.ExplicitVRLittleEndian.UID().UID(),
			ts.UID().UID())
	}
}

func TestFileMetaInformationAETitles(t *testing.T) {
	fmi := NewFileMetaInformation()

	// Test SourceApplicationEntityTitle
	sourceAET := "SOURCE_AET"
	_ = fmi.SetSourceApplicationEntityTitle(sourceAET)
	retrieved, ok := fmi.SourceApplicationEntityTitle()
	if !ok {
		t.Error("SourceApplicationEntityTitle not retrieved")
	} else if retrieved != sourceAET {
		t.Errorf("Expected SourceApplicationEntityTitle %s, got %s", sourceAET, retrieved)
	}

	// Test SendingApplicationEntityTitle
	sendingAET := "SENDING_AET"
	_ = fmi.SetSendingApplicationEntityTitle(sendingAET)
	retrieved, ok = fmi.SendingApplicationEntityTitle()
	if !ok {
		t.Error("SendingApplicationEntityTitle not retrieved")
	} else if retrieved != sendingAET {
		t.Errorf("Expected SendingApplicationEntityTitle %s, got %s", sendingAET, retrieved)
	}

	// Test ReceivingApplicationEntityTitle
	receivingAET := "RECV_AET"
	_ = fmi.SetReceivingApplicationEntityTitle(receivingAET)
	retrieved, ok = fmi.ReceivingApplicationEntityTitle()
	if !ok {
		t.Error("ReceivingApplicationEntityTitle not retrieved")
	} else if retrieved != receivingAET {
		t.Errorf("Expected ReceivingApplicationEntityTitle %s, got %s", receivingAET, retrieved)
	}
}

func TestFileMetaInformationPrivateInformation(t *testing.T) {
	fmi := NewFileMetaInformation()

	// Test PrivateInformationCreatorUID
	privUID := "1.2.3.4.5.6"
	_ = fmi.SetPrivateInformationCreatorUID(privUID)
	retrieved, ok := fmi.PrivateInformationCreatorUID()
	if !ok {
		t.Error("PrivateInformationCreatorUID not retrieved")
	} else if retrieved != privUID {
		t.Errorf("Expected PrivateInformationCreatorUID %s, got %s", privUID, retrieved)
	}

	// Test PrivateInformation
	privData := []byte{0x01, 0x02, 0x03, 0x04}
	_ = fmi.SetPrivateInformation(privData)
	retrievedData, ok := fmi.PrivateInformation()
	if !ok {
		t.Error("PrivateInformation not retrieved")
	} else {
		if len(retrievedData) != len(privData) {
			t.Errorf("Expected PrivateInformation length %d, got %d", len(privData), len(retrievedData))
		}
		for i := range privData {
			if retrievedData[i] != privData[i] {
				t.Errorf("PrivateInformation byte %d: expected 0x%02X, got 0x%02X", i, privData[i], retrievedData[i])
			}
		}
	}
}

func TestFileMetaInformationValidate(t *testing.T) {
	// Test valid FileMetaInformation
	fmi := NewDefaultFileMetaInformation()
	_ = fmi.SetMediaStorageSOPClassUID(testSOPClassUID)
	_ = fmi.SetMediaStorageSOPInstanceUID(testMediaStorageSOPInstanceUID)
	_ = fmi.SetTransferSyntaxUID(transfer.ExplicitVRLittleEndian.UID().UID())

	if err := fmi.Validate(); err != nil {
		t.Errorf("Validate failed for valid FileMetaInformation: %v", err)
	}

	// Test missing required element
	fmi2 := NewFileMetaInformation()
	_ = fmi2.SetVersion([]byte{0x00, 0x01})
	if err := fmi2.Validate(); err == nil {
		t.Error("Validate should fail for FileMetaInformation missing required elements")
	}

	// Test invalid group
	fmi3 := NewDefaultFileMetaInformation()
	_ = fmi3.SetMediaStorageSOPClassUID(testSOPClassUID)
	_ = fmi3.SetMediaStorageSOPInstanceUID(testMediaStorageSOPInstanceUID)
	_ = fmi3.SetTransferSyntaxUID(transfer.ExplicitVRLittleEndian.UID().UID())
	// Add element from wrong group
	_ = fmi3.dataset.Add(element.NewString(tag.PatientName, vr.PN, []string{"Test"}))
	if err := fmi3.Validate(); err == nil {
		t.Error("Validate should fail for FileMetaInformation with non-0002 group tag")
	}
}

func TestFileMetaInformationValidateRejectsEmptyRequiredValues(t *testing.T) {
	newValidFMI := func() *FileMetaInformation {
		fmi := NewDefaultFileMetaInformation()
		_ = fmi.SetMediaStorageSOPClassUID(testSOPClassUID)
		_ = fmi.SetMediaStorageSOPInstanceUID(testMediaStorageSOPInstanceUID)
		_ = fmi.SetTransferSyntaxUID(transfer.ExplicitVRLittleEndian.UID().UID())
		return fmi
	}

	tests := []struct {
		name   string
		mutate func(*FileMetaInformation)
	}{
		{"empty FileMetaInformationVersion", func(fmi *FileMetaInformation) {
			_ = fmi.SetVersion(nil)
		}},
		{"empty MediaStorageSOPClassUID", func(fmi *FileMetaInformation) {
			_ = fmi.SetMediaStorageSOPClassUID("")
		}},
		{"empty MediaStorageSOPInstanceUID", func(fmi *FileMetaInformation) {
			_ = fmi.SetMediaStorageSOPInstanceUID("")
		}},
		{"empty TransferSyntaxUID", func(fmi *FileMetaInformation) {
			_ = fmi.SetTransferSyntaxUID("")
		}},
		{"empty ImplementationClassUID", func(fmi *FileMetaInformation) {
			_ = fmi.SetImplementationClassUID("")
		}},
		{"missing MediaStorageSOPClassUID", func(fmi *FileMetaInformation) {
			fmi.dataset.Remove(tag.MediaStorageSOPClassUID)
		}},
		{"missing MediaStorageSOPInstanceUID", func(fmi *FileMetaInformation) {
			fmi.dataset.Remove(tag.MediaStorageSOPInstanceUID)
		}},
		{"missing TransferSyntaxUID", func(fmi *FileMetaInformation) {
			fmi.dataset.Remove(tag.TransferSyntaxUID)
		}},
		{"missing ImplementationClassUID", func(fmi *FileMetaInformation) {
			fmi.dataset.Remove(tag.ImplementationClassUID)
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fmi := newValidFMI()
			tt.mutate(fmi)
			if err := fmi.Validate(); err == nil {
				t.Fatal("Validate() accepted invalid FileMetaInformation")
			}
		})
	}
}

func TestFileMetaInformationValidateAcceptsCompatibleFutureVersion(t *testing.T) {
	newValidFMI := func(version []byte) *FileMetaInformation {
		fmi := NewDefaultFileMetaInformation()
		_ = fmi.SetVersion(version)
		_ = fmi.SetMediaStorageSOPClassUID(testSOPClassUID)
		_ = fmi.SetMediaStorageSOPInstanceUID(testMediaStorageSOPInstanceUID)
		_ = fmi.SetTransferSyntaxUID(transfer.ExplicitVRLittleEndian.UID().UID())
		return fmi
	}

	for _, version := range [][]byte{{0x00, 0x01}, {0x00, 0x03}, {0x01, 0x01}, {0xff, 0xff}} {
		if err := newValidFMI(version).Validate(); err != nil {
			t.Errorf("Validate() rejected compatible version %x: %v", version, err)
		}
	}
	for _, version := range [][]byte{{0x00}, {0x00, 0x01, 0x00}, {0x00, 0x02}, {0x00, 0x00}} {
		if err := newValidFMI(version).Validate(); err == nil {
			t.Errorf("Validate() accepted incompatible version %x", version)
		}
	}
}

func TestNewFileMetaInformationFromMainDataset(t *testing.T) {
	// Create main dataset
	ds := New()
	_ = ds.Add(element.NewString(tag.SOPClassUID, vr.UI, []string{testSOPClassUID}))
	_ = ds.Add(element.NewString(tag.SOPInstanceUID, vr.UI, []string{testMediaStorageSOPInstanceUID}))
	_ = ds.Add(element.NewString(tag.SourceApplicationEntityTitle, vr.AE, []string{"SOURCE"}))

	// Create FileMetaInformation from dataset
	fmi, err := NewFileMetaInformationFromMainDataset(ds, transfer.ExplicitVRLittleEndian)
	if err != nil {
		t.Fatalf("NewFileMetaInformationFromMainDataset failed: %v", err)
	}

	// Verify MediaStorageSOPClassUID
	sopClassUID, ok := fmi.MediaStorageSOPClassUID()
	if !ok {
		t.Error("MediaStorageSOPClassUID not set")
	} else if sopClassUID != testSOPClassUID {
		t.Errorf("Unexpected MediaStorageSOPClassUID: %s", sopClassUID)
	}

	// Verify MediaStorageSOPInstanceUID
	sopInstanceUID, ok := fmi.MediaStorageSOPInstanceUID()
	if !ok {
		t.Error("MediaStorageSOPInstanceUID not set")
	} else if sopInstanceUID != testMediaStorageSOPInstanceUID {
		t.Errorf("Unexpected MediaStorageSOPInstanceUID: %s", sopInstanceUID)
	}

	// Verify TransferSyntaxUID
	tsUID, ok := fmi.TransferSyntaxUID()
	if !ok {
		t.Error("TransferSyntaxUID not set")
	} else if tsUID != transfer.ExplicitVRLittleEndian.UID().UID() {
		t.Errorf("Unexpected TransferSyntaxUID: %s", tsUID)
	}

	// Verify SourceApplicationEntityTitle was copied
	sourceAET, ok := fmi.SourceApplicationEntityTitle()
	if !ok {
		t.Error("SourceApplicationEntityTitle not copied")
	} else if sourceAET != "SOURCE" {
		t.Errorf("Unexpected SourceApplicationEntityTitle: %s", sourceAET)
	}
}

func TestNewFileMetaInformationFromMainDatasetMissingUID(t *testing.T) {
	// Create main dataset without SOPClassUID
	ds := New()
	_ = ds.Add(element.NewString(tag.SOPInstanceUID, vr.UI, []string{testMediaStorageSOPInstanceUID}))

	_, err := NewFileMetaInformationFromMainDataset(ds, transfer.ExplicitVRLittleEndian)
	if err == nil {
		t.Error("NewFileMetaInformationFromMainDataset should fail without SOPClassUID")
	}

	// Create main dataset without SOPInstanceUID
	ds2 := New()
	_ = ds2.Add(element.NewString(tag.SOPClassUID, vr.UI, []string{testSOPClassUID}))

	_, err = NewFileMetaInformationFromMainDataset(ds2, transfer.ExplicitVRLittleEndian)
	if err == nil {
		t.Error("NewFileMetaInformationFromMainDataset should fail without SOPInstanceUID")
	}
}

func TestCreateDefaultSourceAET(t *testing.T) {
	aet := CreateDefaultSourceAET()
	if aet == "" {
		t.Error("CreateDefaultSourceAET returned empty string")
	}
	if len(aet) > 16 {
		t.Errorf("CreateDefaultSourceAET returned AET longer than 16 characters: %s", aet)
	}
}

func TestFileMetaInformationDataset(t *testing.T) {
	fmi := NewFileMetaInformation()
	_ = fmi.SetMediaStorageSOPClassUID(testStudyInstanceUID)

	ds := fmi.Dataset()
	if ds == nil {
		t.Fatal("Dataset() returned nil")
	}

	// Verify we can access the dataset directly
	sopClassUID, ok := ds.GetString(tag.MediaStorageSOPClassUID)
	if !ok {
		t.Error("Could not get MediaStorageSOPClassUID from dataset")
	} else if sopClassUID != testStudyInstanceUID {
		t.Errorf("Expected 1.2.3, got %s", sopClassUID)
	}
}
