// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

// Package writer provides DICOM file writing functionality.
//
// This package implements writing DICOM files in Part 10 format.
// It handles:
//   - File preamble and DICM prefix
//   - File Meta Information (Group 0002)
//   - Dataset encoding based on Transfer Syntax
//   - Element writing (Tag, VR, Length, Value)
//   - Sequence and nested dataset handling
//
// # Basic Usage
//
//	ds := dataset.New()
//	ds.Add(element.NewString(tag.PatientName, vr.PN, []string{"Doe^John"}))
//	ds.Add(element.NewUnsignedShort(tag.Rows, []uint16{512}))
//
//	// Write to file (simplest form)
//	err := writer.WriteFile("output.dcm", ds)
//
// # With Options
//
//	err := writer.WriteFile("output.dcm", ds,
//	    writer.WithTransferSyntax(transfer.ExplicitVRLittleEndian),
//	    writer.WithImplementationClassUID("1.2.840.12345.1"),
//	    writer.WithImplementationVersionName("MyApp_1.0"))
//
// # Advanced Usage
//
//	// Write to stream
//	file, err := os.Create("output.dcm")
//	if err != nil {
//	    log.Fatal(err)
//	}
//	defer file.Close()
//
//	err = writer.Write(file, ds,
//	    writer.WithTransferSyntax(transfer.ExplicitVRLittleEndian))
//
//	// Write without preamble (for network transmission)
//	err := writer.Write(w, ds, writer.WithoutPreamble())
//
//	// Write a file and stop if the caller cancels the write
//	err := writer.WriteFileContext(ctx, "output.dcm", ds)
//
//	// Custom File Meta Information. Caller-supplied File Meta Information must
//	// contain the PS3.10 Type 1 elements the writer does not synthesize,
//	// including FileMetaInformationVersion and ImplementationClassUID.
//	fileMetaInfo := dataset.New()
//	fileMetaInfo.Add(element.NewOtherByte(tag.FileMetaInformationVersion, []byte{0x00, 0x01}))
//	fileMetaInfo.Add(element.NewString(tag.ImplementationClassUID, vr.UI,
//	    []string{"1.2.840.12345.1.2.3"}))
//	fileMetaInfo.Add(element.NewString(tag.SourceApplicationEntityTitle, vr.AE,
//	    []string{"MY_WORKSTATION"}))
//	err := writer.Write(w, ds, writer.WithFileMetaInfo(fileMetaInfo))
//
// # Transfer Syntax
//
// The writer automatically handles:
//   - Explicit VR vs Implicit VR encoding
//   - Little Endian vs Big Endian byte order
//   - File Meta Information (always Explicit VR Little Endian)
//
// # Pixel Data VR
//
// Native Pixel Data with Bits Allocated above 8 is written as OW and corrects
// a declared OB locally without mutating the source dataset. Under explicit VR
// output, native OB or OW with Bits Allocated 8 or below keeps its VR; implicit
// VR output writes OW. OW is a stream of 16-bit words (PS3.5 Section 6.2), so
// byte order conversion exchanges each 2-byte word for every integer bit depth,
// including 24- and 32-bit samples, matching fo-dicom DicomReader/DicomWriter.
// An odd logical stream is padded once before a word-order conversion; a
// partial word is rejected. Float Pixel Data keeps its OF/OD sample width.
// The legacy whole-sample OW swap is removed and cannot be selected.
// Byte order is not validated, so an explicit OB above 8 with incorrect byte
// order cannot be auto-detected.
//
// Encapsulated Pixel Data is always written with VR OB (PS3.5 A.4), even when
// the in-memory element carries OW. Fragment bytes are opaque and are never
// byte-swapped.
//
// # Value Representation Rules
//
// Study Description (0008,1030) and Series Description (0008,103E) are written
// with VR LO (PS3.6) even when the source element declares PN, without
// modifying the element or its raw bytes. Attribute Tag (AT) values must have a
// length divisible by 4; other lengths are rejected before writing the tag in
// every transfer syntax.
//
// Malformed fixed-width numeric and Other values that the parser converted to
// UN because of an invalid value length are rejected before any bytes are
// written. The error identifies the tag, the original VR, and the actual
// length without exposing the value bytes. This applies to top-level and nested
// elements under every transfer syntax, including file and network writes. An
// ordinary UN element has no original VR and is written unchanged.
//
// # Implementation Information (RECOMMENDED APPROACH)
//
// Configure implementation information globally at application startup:
//
//	func main() {
//	    // Set once at startup
//	    writer.SetDefaultImplementationClassUID("1.2.840.12345.1.2.3")
//	    writer.SetDefaultImplementationVersionName("MyDicomApp_2.1.0")
//
//	    // Now all files automatically use these settings
//	    writer.WriteFile("file1.dcm", ds1)
//	    writer.WriteFile("file2.dcm", ds2)
//	    // etc...
//	}
//
// You can also override on a per-file basis if needed (rare):
//
//	writer.WriteFile("special.dcm", ds,
//	    writer.WithImplementationClassUID("1.2.840.99999.1"))
//
// This is useful for identifying files created by your application and for
// compliance with your organization's UID scheme.
package writer
