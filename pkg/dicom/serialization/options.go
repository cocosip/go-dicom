// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

// Package serialization provides options for DICOM JSON serialization and deserialization and xml serialization.
package serialization

import (
	"strings"

	"github.com/cocosip/go-dicom/pkg/dicom/dict"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
)

// NumberSerializationMode defines how DICOM numbers (IS, DS, SV, UV) should be serialized
type NumberSerializationMode int

const (
	// AsNumber always serializes DICOM numbers as JSON numbers.
	// This will return an error when a number can't be parsed.
	// Example: "00081160":{"vr":"IS","Value":[76]}
	AsNumber NumberSerializationMode = iota

	// AsString always serializes DICOM numbers as JSON strings.
	// Example: "00081160":{"vr":"IS","Value":["76"]}
	AsString

	// PreferablyAsNumber tries to serialize as JSON numbers, but falls back to strings
	// if parsing fails. This won't error on unparsable values.
	// Example: "00081160":{"vr":"IS","Value":[76]} or {"vr":"IS","Value":["invalid"]}
	PreferablyAsNumber
)

// BinaryValueMode selects how binary values (OB/OW/OF/OD/OL/OV/UN) are written.
//
// DICOM JSON metadata (PS3.18 F.2.6) is not meant to carry Pixel Data: a
// multi-frame series would produce hundreds of megabytes of Base64 per
// response. BulkDataURI is the member PS3.18 defines for exactly that case.
type BinaryValueMode int

const (
	// InlineBinaryBase64 writes binary values as base64 InlineBinary. This is
	// the PS3.18 representation for payloads that are meant to travel with the
	// document, such as the fo-dicom interop fixtures used in this module.
	InlineBinaryBase64 BinaryValueMode = iota

	// BulkDataURIPixelData writes Pixel Data (7FE0,0010) as a BulkDataURI
	// reference instead of embedding it. Every other element is unaffected;
	// Float Pixel Data (7FE0,0008) and Double Float Pixel Data (7FE0,0009) stay
	// inline because no standard URI addresses them.
	//
	// The reference follows PS3.18 F.2.6: "<baseURL>/studies/<uid>/series/<uid>/
	// instances/<uid>/frames/<frameList>", where the frame list covers every
	// frame of a multi-frame instance ("1-N"). Element values that are already a
	// BulkDataURI are written as they are.
	BulkDataURIPixelData
)

// jsonConfig configures JSON serialization/deserialization behavior
type jsonConfig struct {
	lookup dict.Lookup

	// binaryValueMode selects how binary values are written.
	binaryValueMode BinaryValueMode

	// bulkDataBaseURL is the DICOMweb base URL that BulkDataURIPixelData
	// references are built from. Empty means only already-lazy BulkDataURI
	// buffers produce a reference, which is the case when a dataset was read
	// from DICOMweb and is being written back unchanged.
	bulkDataBaseURL string

	// writeTagsAsKeywords writes DICOM keywords instead of tags as JSON keys.
	// This makes the JSON non-compliant to DICOM JSON standard.
	// Example: "PatientName" instead of "00100010"
	writeTagsAsKeywords bool

	// writeKeyword adds a "keyword" attribute to each element.
	// Note: This is non-standard and may break parsers!
	writeKeyword bool

	// writeName adds a "name" attribute to each element.
	// Note: This is non-standard and may break parsers!
	writeName bool

	// autoValidate enables validation when deserializing.
	// If true, elements will be validated according to DICOM rules.
	autoValidate bool

	// numberSerializationMode defines how numeric values (IS, DS, SV, UV) are serialized.
	numberSerializationMode NumberSerializationMode

	// indent specifies the indentation string for pretty-printing.
	// Empty string means no indentation (compact format).
	indent string

	// transferSyntax overrides the transfer syntax assigned to a dataset read
	// from a document. Nil means derive it from the document's File Meta
	// Information, falling back to Explicit VR Little Endian.
	transferSyntax *transfer.Syntax
}

// defaultJSONConfig returns the default configuration for DICOM JSON serialization.
// These options produce standard-compliant DICOM JSON.
func defaultJSONConfig() jsonConfig {
	return jsonConfig{
		lookup:                  dict.Default(),
		binaryValueMode:         InlineBinaryBase64,
		bulkDataBaseURL:         "",
		writeTagsAsKeywords:     false,
		writeKeyword:            false,
		writeName:               false,
		autoValidate:            false,
		numberSerializationMode: AsNumber,
		indent:                  "",
	}
}

// JSONOption is a functional option for configuring JSON serialization
type JSONOption func(*jsonConfig)

// WithJSONLookup selects the dictionary used for JSON keyword lookup.
func WithJSONLookup(lookup dict.Lookup) JSONOption {
	return func(c *jsonConfig) {
		if lookup != nil {
			c.lookup = lookup
		}
	}
}

// WithWriteTagsAsKeywords configures whether to write tags as keywords (non-standard)
func WithWriteTagsAsKeywords(enabled bool) JSONOption {
	return func(c *jsonConfig) {
		c.writeTagsAsKeywords = enabled
	}
}

// WithWriteKeyword configures whether to write keyword attribute (non-standard)
func WithWriteKeyword(enabled bool) JSONOption {
	return func(c *jsonConfig) {
		c.writeKeyword = enabled
	}
}

// WithWriteName configures whether to write name attribute (non-standard)
func WithWriteName(enabled bool) JSONOption {
	return func(c *jsonConfig) {
		c.writeName = enabled
	}
}

// WithAutoValidate configures whether to validate during deserialization
func WithAutoValidate(enabled bool) JSONOption {
	return func(c *jsonConfig) {
		c.autoValidate = enabled
	}
}

// WithNumberSerializationMode configures how numbers are serialized
func WithNumberSerializationMode(mode NumberSerializationMode) JSONOption {
	return func(c *jsonConfig) {
		c.numberSerializationMode = mode
	}
}

// WithIndent configures the indentation for pretty-printing
func WithIndent(indent string) JSONOption {
	return func(c *jsonConfig) {
		c.indent = indent
	}
}

// WithBinaryValueMode selects how binary values are written. The default,
// InlineBinaryBase64, keeps PS3.18 InlineBinary for every binary value.
func WithBinaryValueMode(mode BinaryValueMode) JSONOption {
	return func(c *jsonConfig) {
		c.binaryValueMode = mode
	}
}

// WithBulkDataBaseURL sets the DICOMweb base URL used to build BulkDataURI
// references, for example "https://pacs.example/dicomweb". It only has an
// effect together with WithBinaryValueMode(BulkDataURIPixelData).
//
// The dataset must carry Study, Series and SOP Instance UIDs; without them no
// reference can be built and Pixel Data keeps its InlineBinary form.
func WithBulkDataBaseURL(baseURL string) JSONOption {
	return func(c *jsonConfig) {
		c.bulkDataBaseURL = strings.TrimRight(baseURL, "/")
	}
}

// WithTransferSyntax sets the transfer syntax assigned to a dataset produced by
// FromJSON or FromXML. Without it the reader uses the document's Transfer
// Syntax UID when present and Explicit VR Little Endian otherwise.
//
// A document whose Pixel Data is encapsulated needs this option: the document
// does not identify the compression, and the reader refuses to guess one for
// the File Meta Information (PS3.10 Table 7.1-1). Without it the dataset has no
// transfer syntax and the writer rejects the encapsulated value.
func WithTransferSyntax(syntax *transfer.Syntax) JSONOption {
	return func(c *jsonConfig) {
		c.transferSyntax = syntax
	}
}

// xmlConfig configures XML serialization behavior
type xmlConfig struct {
	lookup dict.Lookup

	// binaryValueMode selects how binary values are written, matching the JSON
	// option so both representations can produce metadata-only documents.
	binaryValueMode BinaryValueMode

	// bulkDataBaseURL is the DICOMweb base URL that BulkDataURIPixelData
	// references are built from.
	bulkDataBaseURL string

	// indent specifies the indentation string for pretty-printing.
	// Empty string means no indentation (compact format).
	// Common values: "" (compact), "  " (2 spaces), "\t" (tab)
	indent string

	// transferSyntax overrides the transfer syntax assigned to a dataset read
	// from a document. Nil means derive it from the document's File Meta
	// Information, falling back to Explicit VR Little Endian.
	transferSyntax *transfer.Syntax
}

// defaultXMLConfig returns the default configuration for DICOM XML serialization.
// These options produce standard-compliant DICOM NativeDicomModel XML.
func defaultXMLConfig() xmlConfig {
	return xmlConfig{
		lookup:          dict.Default(),
		binaryValueMode: InlineBinaryBase64,
		indent:          "  ", // Default to 2-space indentation for readability
	}
}

// XMLOption is a functional option for configuring XML serialization
type XMLOption func(*xmlConfig)

// WithXMLLookup selects the dictionary used for XML keyword lookup.
func WithXMLLookup(lookup dict.Lookup) XMLOption {
	return func(c *xmlConfig) {
		if lookup != nil {
			c.lookup = lookup
		}
	}
}

// WithXMLIndent configures the indentation for XML pretty-printing
func WithXMLIndent(indent string) XMLOption {
	return func(c *xmlConfig) {
		c.indent = indent
	}
}

// WithXMLCompact disables indentation for compact XML output.
func WithXMLCompact() XMLOption {
	return func(c *xmlConfig) {
		c.indent = ""
	}
}

// WithXMLBinaryValueMode selects how binary values are written, mirroring
// WithBinaryValueMode for JSON.
func WithXMLBinaryValueMode(mode BinaryValueMode) XMLOption {
	return func(c *xmlConfig) {
		c.binaryValueMode = mode
	}
}

// WithXMLBulkDataBaseURL sets the DICOMweb base URL used to build BulkData
// references. It only has an effect together with
// WithXMLBinaryValueMode(BulkDataURIPixelData).
func WithXMLBulkDataBaseURL(baseURL string) XMLOption {
	return func(c *xmlConfig) {
		c.bulkDataBaseURL = strings.TrimRight(baseURL, "/")
	}
}

// WithXMLTransferSyntax sets the transfer syntax assigned to a dataset produced
// by FromXML.
func WithXMLTransferSyntax(syntax *transfer.Syntax) XMLOption {
	return func(c *xmlConfig) {
		c.transferSyntax = syntax
	}
}
