// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package dicomlut

import (
	"encoding/binary"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
)

func TestReadLUTDataReadsSingleEightBitBigEndianCompactWord(t *testing.T) {
	ds := dataset.New()
	if err := ds.Add(element.NewOtherWord(tag.LUTData, []byte{0xab, 0x00})); err != nil {
		t.Fatalf("add LUT Data: %v", err)
	}

	got, err := ReadData(ds, tag.LUTData, Descriptor{EntryCount: 1, BitsPerEntry: 8}, binary.BigEndian)
	if err != nil {
		t.Fatalf("ReadData() error = %v", err)
	}
	if len(got) != 1 || got[0] != 0xab {
		t.Fatalf("ReadData() = %v, want [171]", got)
	}
}

func TestReadLUTDataRejectsAmbiguousEightBitWordLength(t *testing.T) {
	ds := dataset.New()
	if err := ds.Add(element.NewOtherWord(tag.LUTData, []byte{1, 2, 3, 4, 5, 6})); err != nil {
		t.Fatalf("add LUT Data: %v", err)
	}

	if _, err := ReadData(ds, tag.LUTData, Descriptor{EntryCount: 4, BitsPerEntry: 8}, binary.LittleEndian); err == nil {
		t.Fatal("ReadData() accepted a length that is neither compact nor one-word-per-entry")
	}
}

func TestReadLUTDataUsesElementNumericByteOrder(t *testing.T) {
	ds := dataset.New()
	data := element.NewOtherWord(tag.LUTData, []byte{0x12, 0x34})
	element.SetByteOrder(data, binary.BigEndian)
	if err := ds.Add(data); err != nil {
		t.Fatalf("add LUT Data: %v", err)
	}

	got, err := ReadData(ds, tag.LUTData, Descriptor{EntryCount: 1, BitsPerEntry: 16}, binary.LittleEndian)
	if err != nil {
		t.Fatalf("ReadData() error = %v", err)
	}
	if len(got) != 1 || got[0] != 0x1234 {
		t.Fatalf("ReadData() = %v, want [4660]", got)
	}
}

func TestReadLUTDataFallsBackToDatasetByteOrderForUnspecifiedElementOrder(t *testing.T) {
	ds := dataset.New()
	data := element.NewOtherWord(tag.LUTData, []byte{0x12, 0x34})
	if err := ds.Add(data); err != nil {
		t.Fatalf("add LUT Data: %v", err)
	}

	got, err := ReadData(ds, tag.LUTData, Descriptor{EntryCount: 1, BitsPerEntry: 16}, binary.BigEndian)
	if err != nil {
		t.Fatalf("ReadData() error = %v", err)
	}
	if len(got) != 1 || got[0] != 0x1234 {
		t.Fatalf("ReadData() = %v, want [4660]", got)
	}
}

func TestReadLUTDataRejectsValuesOutsideDeclaredRange(t *testing.T) {
	tests := []struct {
		name string
		data element.Element
	}{
		{
			name: "US",
			data: element.NewUnsignedShort(tag.LUTData, []uint16{0, 1024}),
		},
		{
			name: "OW",
			data: element.NewOtherWord(tag.LUTData, []byte{0, 0, 0, 4}),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ds := dataset.New()
			if err := ds.Add(tt.data); err != nil {
				t.Fatalf("add LUT Data: %v", err)
			}

			if _, err := ReadData(ds, tag.LUTData, Descriptor{EntryCount: 2, BitsPerEntry: 10}, binary.LittleEndian); err == nil {
				t.Fatal("ReadData() accepted value 1024 for a 10-bit LUT")
			}
		})
	}
}

func TestReadLUTDataRejectsSignedShortVR(t *testing.T) {
	ds := dataset.New()
	ds.SetAutoValidate(false)
	if err := ds.Add(element.NewSignedShort(tag.LUTData, []int16{1})); err != nil {
		t.Fatalf("add LUT Data: %v", err)
	}
	if _, err := ReadData(ds, tag.LUTData, Descriptor{EntryCount: 1, BitsPerEntry: 16}, binary.LittleEndian); err == nil {
		t.Fatal("ReadData() accepted LUT Data with non-standard SS VR")
	}
}

func TestReadLUTDataStrictRejectsOtherByteVR(t *testing.T) {
	ds := dataset.New()
	ds.SetAutoValidate(false)
	if err := ds.Add(element.NewOtherByte(tag.LUTData, []byte{1})); err != nil {
		t.Fatalf("add LUT Data: %v", err)
	}
	if _, err := ReadDataStrict(ds, tag.LUTData, Descriptor{EntryCount: 1, BitsPerEntry: 8}, binary.LittleEndian); err == nil {
		t.Fatal("ReadDataStrict() accepted LUT Data with non-standard OB VR")
	}
}

func TestByteOrderAndLUTDataUseDatasetEndianForGEPrivateSyntax(t *testing.T) {
	ds := dataset.NewWithTransferSyntax(transfer.GEPrivateImplicitVRBigEndian)
	if got := ByteOrder(ds); got != binary.LittleEndian {
		t.Fatalf("ByteOrder(GE private) = %v, want LittleEndian", got)
	}

	ow := element.NewOtherWord(tag.LUTData, []byte{0x12, 0x34})
	if err := ds.Add(ow); err != nil {
		t.Fatalf("add OW LUT Data: %v", err)
	}
	got, err := ReadData(ds, tag.LUTData, Descriptor{EntryCount: 1, BitsPerEntry: 16}, ByteOrder(ds))
	if err != nil {
		t.Fatalf("ReadData(OW) error = %v", err)
	}
	if len(got) != 1 || got[0] != 0x3412 {
		t.Fatalf("ReadData(OW) = %v, want [0x3412]", got)
	}

	obDataset := dataset.NewWithTransferSyntax(transfer.GEPrivateImplicitVRBigEndian)
	obDataset.SetAutoValidate(false)
	if err := obDataset.Add(element.NewOtherByte(tag.LUTData, []byte{0x12, 0x34})); err != nil {
		t.Fatalf("add OB LUT Data: %v", err)
	}
	got, err = ReadData(obDataset, tag.LUTData, Descriptor{EntryCount: 1, BitsPerEntry: 16}, ByteOrder(obDataset))
	if err != nil {
		t.Fatalf("ReadData(OB) error = %v", err)
	}
	if len(got) != 1 || got[0] != 0x3412 {
		t.Fatalf("ReadData(OB) = %v, want [0x3412]", got)
	}
}
