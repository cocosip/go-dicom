// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

// Package sr provides support for DICOM Structured Reports (SR).
//
// DICOM Structured Reports are used to encode clinical findings, measurements,
// and observations in a structured, machine-readable format. They represent
// information as a tree of content items with defined relationships.
//
// # Key Concepts
//
// **Content Items**: The building blocks of an SR. Each item has:
//   - A concept name (coded entry describing what the item represents)
//   - A value type (TEXT, NUM, CODE, IMAGE, CONTAINER, etc.)
//   - A relationship type (CONTAINS, HAS PROPERTIES, INFERRED FROM, etc.)
//   - An optional value
//
// **Value Types**:
//   - TEXT: Text values
//   - NUM: Numeric measurements with units
//   - CODE: Coded concepts
//   - CONTAINER: Grouping of other content items
//   - IMAGE: Reference to an image SOP instance
//   - COMPOSITE: Reference to a composite SOP instance
//   - WAVEFORM: Reference to a waveform SOP instance
//   - PNAME: Person name
//   - DATE, TIME, DATETIME: Temporal values
//   - UIDREF: UID reference
//   - SCOORD: Two-dimensional spatial coordinates
//   - TCOORD: Temporal coordinates
//   - TABLE: Tabulated values (row/column counts plus cell values)
//
// Nested CONTAINER items may omit the Concept Name Code Sequence; the root
// CONTAINER and the TEXT, NUM, CODE, DATE, TIME, DATETIME, UIDREF, TABLE and
// PNAME value types require one (PS3.3 Table C.17-5, Type 1C). For COMPOSITE,
// IMAGE, WAVEFORM, SCOORD and TCOORD it is only required when the Purpose of
// Reference is conveyed in the concept name, so its absence is tolerated.
//
// **Relationship Types**:
//   - CONTAINS: Parent-child containment
//   - HAS PROPERTIES: Describes properties
//   - INFERRED FROM: Indicates source
//   - SELECTED FROM: Selection from options
//   - HAS OBS CONTEXT: Observation context
//   - HAS ACQ CONTEXT: Acquisition context
//   - HAS CONCEPT MOD: Concept modifier
//
// # Basic Usage
//
//	// Create a new structured report
//	rootCode := sr.NewCodeItem("113704", "DCM", "SR Document")
//	report, err := sr.NewStructuredReport(rootCode)
//	if err != nil {
//		log.Fatal(err)
//	}
//
//	// Add a text finding
//	findingCode := sr.NewCodeItem("121071", "DCM", "Finding")
//	if err := report.AddText(findingCode, sr.RelationshipContains, "No abnormalities detected"); err != nil {
//		log.Fatal(err)
//	}
//
//	// Add a numeric measurement
//	measureCode := sr.NewCodeItem("33728-7", "LN", "Size")
//	units := sr.NewCodeItem("mm", "UCUM", "millimeter")
//	value := sr.NewMeasuredValue(25.5, units)
//	if err := report.AddNumeric(measureCode, sr.RelationshipContains, value); err != nil {
//		log.Fatal(err)
//	}
//
//	// Save to file
//	err := report.Save("report.dcm")
//
// # Reference
//
// Based on:
//   - DICOM Part 3: Information Object Definitions, Annex A (SR IOD)
//   - fo-dicom StructuredReport package
//   - https://dicom.nema.org/medical/dicom/current/output/chtml/part03/sect_A.35.html
package sr
