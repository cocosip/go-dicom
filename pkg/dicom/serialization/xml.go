// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package serialization

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/xml"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/io/buffer"
)

const nativeDICOMNamespace = "http://dicom.nema.org/PS3.19/models/NativeDICOM"

// ToXML serializes a DICOM dataset to XML format (NativeDicomModel)
// according to DICOM Part 19: Native DICOM Model
func ToXML(ds *dataset.Dataset, opts ...XMLOption) ([]byte, error) {
	cfg := defaultXMLConfig()
	for _, opt := range opts {
		opt(&cfg)
	}

	w := &xmlWriter{
		config:       cfg,
		buf:          &bytes.Buffer{},
		pixelDataURI: buildPixelDataURI(cfg.binaryValueMode, cfg.bulkDataBaseURL, ds),
		root:         true,
	}

	if err := w.writeDataset(ds); err != nil {
		return nil, err
	}

	return w.buf.Bytes(), nil
}

// xmlWriter handles the XML serialization process
type xmlWriter struct {
	config xmlConfig
	buf    *bytes.Buffer
	indent int // current indentation level

	// pixelDataURI is the BulkData reference that replaces top-level Pixel Data.
	pixelDataURI string

	// hasExtendedOffsetTable reports whether the dataset currently being written
	// carries an Extended Offset Table, which makes a non-empty Basic Offset
	// Table invalid (PS3.5 A.4). It is set per dataset because an item may have
	// its own Pixel Data and offset table.
	hasExtendedOffsetTable bool

	// root reports whether the dataset being written is the top-level one.
	root bool

	// bitsAllocated is the Bits Allocated of the dataset currently being written,
	// used to convert native Pixel Data in sample-sized units.
	bitsAllocated uint16
}

// writeDataset writes a DICOM dataset as XML
func (w *xmlWriter) writeDataset(ds *dataset.Dataset) error {
	// XML declaration
	w.writeLine(`<?xml version="1.0" encoding="utf-8"?>`)
	w.writeLine(`<NativeDicomModel xmlns="` + nativeDICOMNamespace + `" xml:space="preserve">`)
	w.indent++

	// Write all elements
	if err := w.writeElements(ds); err != nil {
		return err
	}

	w.indent--
	w.writeLine(`</NativeDicomModel>`)
	return nil
}

// writeSequenceItem writes one sequence item dataset, clearing root so a nested
// Pixel Data element is never replaced by a reference to the instance frames.
func (w *xmlWriter) writeSequenceItem(item *dataset.Dataset) error {
	root := w.root
	w.root = false
	err := w.writeElements(item)
	w.root = root
	return err
}

// writeElements writes all elements in a dataset
func (w *xmlWriter) writeElements(ds *dataset.Dataset) error {
	previousExtendedOffsetTable := w.hasExtendedOffsetTable
	w.hasExtendedOffsetTable = hasExtendedOffsetTable(ds)
	defer func() { w.hasExtendedOffsetTable = previousExtendedOffsetTable }()

	previousBitsAllocated := w.bitsAllocated
	w.bitsAllocated = ds.TryGetUInt16(tag.BitsAllocated, 0)
	defer func() { w.bitsAllocated = previousBitsAllocated }()

	for _, elem := range ds.Elements() {
		// Group length elements (gggg,0000) shall not be included in a
		// Native DICOM Model instance (PS3.19 A.1.5).
		if elem.Tag().Element() == 0 {
			continue
		}
		if seq, ok := elem.(*dataset.Sequence); ok {
			if err := w.writeSequence(seq); err != nil {
				return err
			}
		} else {
			if err := w.writeElement(elem); err != nil {
				return err
			}
		}
	}
	return nil
}

// xmlTagString returns the PS3.19 A.1.5 tag attribute. Private data elements
// use gggg00ee plus the privateCreator attribute; the actual block is restored
// from the Private Creator on read. The Private Creator Data Element itself is
// written with its full tag (gggg,00bb).
func xmlTagString(t *tag.Tag) (string, error) {
	if !t.IsPrivate() || t.Element() <= 0x00FF {
		return fmt.Sprintf("%04X%04X", t.Group(), t.Element()), nil
	}
	pc := t.PrivateCreator()
	if pc == nil || pc.Creator() == "" {
		return "", fmt.Errorf("private element %s has no Private Creator; PS3.19 A.1.5 requires gggg00ee plus a privateCreator attribute", t)
	}
	return fmt.Sprintf("%04X00%02X", t.Group(), t.Element()&0xFF), nil
}

// writeElement writes a single DICOM element as XML
func (w *xmlWriter) writeElement(elem element.Element) error {
	tagString, err := xmlTagString(elem.Tag())
	if err != nil {
		return err
	}
	// Write opening DicomAttribute tag
	w.writeIndent()
	w.buf.WriteString(`<DicomAttribute`)
	w.writeAttribute("tag", tagString)
	// PS3.5 A.4 requires OB for a fragment sequence and native Pixel Data VR
	// follows Bits Allocated; see serializedVRCode.
	w.writeAttribute("vr", serializedVRCode(elem, w.bitsAllocated))

	// Add keyword if available. Private elements are not part of PS3.6, so no
	// keyword is emitted for them (PS3.19 A.1.5).
	if !elem.Tag().IsPrivate() {
		entry := w.config.lookup.Lookup(elem.Tag())
		if entry != nil {
			if kw := entry.Keyword(); kw != "" {
				w.writeAttribute("keyword", kw)
			}
		}
	}

	// Add private creator if present
	if elem.Tag().IsPrivate() {
		pc := elem.Tag().PrivateCreator()
		if pc != nil && pc.Creator() != "" {
			w.writeAttribute("privateCreator", pc.Creator())
		}
	}

	w.buf.WriteString(">")
	if w.config.indent != "" {
		w.buf.WriteString("\n")
	}

	// Write element value based on VR
	vrCode := elem.ValueRepresentation()
	if err := w.writeElementValue(elem, vrCode); err != nil {
		return err
	}

	// Write closing tag
	w.writeIndentedLine(`</DicomAttribute>`)
	return nil
}

// isBulkDataVR reports whether a VR may be represented as BulkData. PS3.19
// A.1.5 allows BulkData for the Value Field of a DICOM Attribute and defines
// the encoding for the character set dependent VRs (SH, LO, ST, PN, LT, UC,
// UT); only SQ (which uses Item elements) is excluded.
func isBulkDataVR(code string) bool {
	if code == vr.CodeSQ {
		return false
	}
	switch code {
	case vr.CodeAE, vr.CodeAS, vr.CodeAT, vr.CodeCS, vr.CodeDA, vr.CodeDS, vr.CodeDT,
		vr.CodeFD, vr.CodeFL, vr.CodeIS, vr.CodeLO, vr.CodeLT, vr.CodeOB, vr.CodeOD,
		vr.CodeOF, vr.CodeOL, vr.CodeOV, vr.CodeOW, vr.CodePN, vr.CodeSH, vr.CodeSL,
		vr.CodeSS, vr.CodeST, vr.CodeSV, vr.CodeTM, vr.CodeUC, vr.CodeUI, vr.CodeUL,
		vr.CodeUN, vr.CodeUR, vr.CodeUS, vr.CodeUT, vr.CodeUV:
		return true
	}
	return false
}

// writeElementValue writes the value of an element based on its VR
func (w *xmlWriter) writeElementValue(elem element.Element, vrValue *vr.VR) error {
	vrCode := vrValue.Code()

	// An element that already references bulk data keeps its own reference,
	// matching the JSON writer and the WithXMLBinaryValueMode documentation.
	// A lazy BulkDataURI reference is written as <BulkData uri="..."/>
	// (PS3.19 A.1.5). It is valid for any VR except SQ.
	if buf := elem.Buffer(); buf != nil {
		if bulk, ok := buf.(*buffer.BulkDataURIByteBuffer); ok && bulk.BulkDataURI() != "" {
			if !isBulkDataVR(vrCode) {
				return fmt.Errorf("BulkData reference is not supported for VR %s", vrCode)
			}
			w.indent++
			w.writeIndent()
			w.buf.WriteString(`<BulkData`)
			w.writeAttribute("uri", bulk.BulkDataURI())
			w.buf.WriteString("/>")
			if w.config.indent != "" {
				w.buf.WriteString("\n")
			}
			w.indent--
			return nil
		}
	}

	// Top-level Pixel Data can be replaced by a PS3.19 A.1.5 BulkData reference,
	// matching the JSON writer. Pixel Data nested in a sequence item is a
	// different image, so it stays inline.
	if w.root && w.pixelDataURI != "" && isPixelDataTag(elem.Tag()) && isBulkDataVR(vrCode) {
		w.indent++
		w.writeIndent()
		w.buf.WriteString(`<BulkData`)
		w.writeAttribute("uri", w.pixelDataURI)
		w.buf.WriteString("/>")
		if w.config.indent != "" {
			w.buf.WriteString("\n")
		}
		w.indent--
		return nil
	}

	// Binary VRs - write as InlineBinary base64
	if vrCode == vr.CodeOB || vrCode == vr.CodeOD || vrCode == vr.CodeOF ||
		vrCode == vr.CodeOW || vrCode == vr.CodeOL || vrCode == vr.CodeOV || vrCode == vr.CodeUN {
		return w.writeBinaryValue(elem)
	}

	// PersonName - special structured format
	if vrCode == vr.CodePN {
		return w.writePersonNameValue(elem)
	}

	// All other VRs - write as Value elements
	return w.writeStringValues(elem)
}

// writeBinaryValue writes binary data as base64-encoded InlineBinary. An
// encapsulated Pixel Data element has no single value buffer, so its PS3.5 A.4
// Item stream is emitted verbatim as the value PS3.19 A.1.5 defines.
func (w *xmlWriter) writeBinaryValue(elem element.Element) error {
	sequence, isFragment := fragmentSequenceOf(elem)
	var data []byte
	if !isFragment {
		raw, err := readBufferData(elem.Buffer())
		if err != nil {
			return fmt.Errorf("write %s value: %w", elem.Tag(), err)
		}
		data = littleEndianBinary(elem, raw, w.bitsAllocated)
		if len(data) == 0 {
			return nil
		}
	}

	w.indent++
	w.writeIndent()
	length := len(data)
	if isFragment {
		var err error
		length, err = encapsulatedValueLength(sequence, w.hasExtendedOffsetTable)
		if err != nil {
			return fmt.Errorf("write %s value: %w", elem.Tag(), err)
		}
	}
	w.buf.Grow(base64.StdEncoding.EncodedLen(length))
	w.buf.WriteString(`<InlineBinary>`)
	encoder := base64.NewEncoder(base64.StdEncoding, w.buf)
	if isFragment {
		if err := writeEncapsulatedInlineBinary(encoder, sequence, w.hasExtendedOffsetTable); err != nil {
			return fmt.Errorf("write %s value: %w", elem.Tag(), err)
		}
	} else if _, err := encoder.Write(data); err != nil {
		return fmt.Errorf("write %s value: %w", elem.Tag(), err)
	}
	if err := encoder.Close(); err != nil {
		return fmt.Errorf("encode %s value: %w", elem.Tag(), err)
	}
	w.buf.WriteString(`</InlineBinary>`)
	if w.config.indent != "" {
		w.buf.WriteString("\n")
	}
	w.indent--

	return nil
}

// writePersonNameValue writes PersonName values in structured format
func (w *xmlWriter) writePersonNameValue(elem element.Element) error {
	w.indent++

	// Try to cast to String element to access GetValue
	strElem, ok := elem.(interface{ GetValue(int) string })
	if !ok {
		w.indent--
		return nil
	}

	for i := 0; i < elem.Count(); i++ {
		value := strElem.GetValue(i)
		if value == "" {
			// A DICOM empty value still needs its own numbered element
			// (PS3.19 A.1.5).
			w.writeIndentedLine(fmt.Sprintf(`<PersonName number="%d"></PersonName>`, i+1))
			continue
		}
		if err := validateXMLText([]string{value}); err != nil {
			return fmt.Errorf("write %s PersonName value %d: %w", elem.Tag(), i+1, err)
		}

		// Parse PersonName components (Alphabetic=Ideographic=Phonetic)
		components := strings.Split(value, "=")

		w.writeIndent()
		w.buf.WriteString(`<PersonName`)
		w.writeAttribute("number", fmt.Sprintf("%d", i+1))
		w.buf.WriteString(">")
		if w.config.indent != "" {
			w.buf.WriteString("\n")
		}

		w.indent++

		// Write each component group (usually just Alphabetic)
		for groupIdx, component := range components {
			if component == "" {
				continue
			}

			groupName := personNameComponentGroupAlphabetic
			switch groupIdx {
			case 1:
				groupName = "Ideographic"
			case 2:
				groupName = "Phonetic"
			}

			// Parse component parts (FamilyName^GivenName^MiddleName^Prefix^Suffix)
			parts := strings.Split(component, "^")

			w.writeIndentedLine(fmt.Sprintf("<%s>", groupName))
			w.indent++

			// Write each part if not empty
			partNames := []string{"FamilyName", "GivenName", "MiddleName", "NamePrefix", "NameSuffix"}
			for partIdx, part := range parts {
				if part != "" && partIdx < len(partNames) {
					w.writeIndent()
					fmt.Fprintf(w.buf, "<%s>%s</%s>", partNames[partIdx], escapeXML(part), partNames[partIdx])
					if w.config.indent != "" {
						w.buf.WriteString("\n")
					}
				}
			}

			w.indent--
			w.writeIndentedLine(fmt.Sprintf("</%s>", groupName))
		}

		w.indent--
		w.writeIndentedLine(`</PersonName>`)
	}

	w.indent--
	return nil
}

// writeStringValues writes string values as Value elements
func (w *xmlWriter) writeStringValues(elem element.Element) error {
	w.indent++

	// PS3.19 A.1.5 renders AT values without separators, which tagFormat "J"
	// selects; every other VR is unaffected by the format.
	values, err := element.StringValues(elem, "J")
	if err != nil {
		return fmt.Errorf("write %s value: %w", elem.Tag(), err)
	}

	// Write values. Every DICOM value is emitted with its 1-based number, even
	// when the value is empty (PS3.19 A.1.5).
	if err := validateXMLText(values); err != nil {
		return fmt.Errorf("write %s value: %w", elem.Tag(), err)
	}
	for i, value := range values {
		w.writeIndent()
		w.buf.WriteString(`<Value`)
		w.writeAttribute("number", fmt.Sprintf("%d", i+1))
		w.buf.WriteString(">")
		w.buf.WriteString(escapeXML(value))
		w.buf.WriteString(`</Value>`)
		if w.config.indent != "" {
			w.buf.WriteString("\n")
		}
	}

	w.indent--
	return nil
}

// writeSequence writes a DICOM sequence as XML
func (w *xmlWriter) writeSequence(seq *dataset.Sequence) error {
	tagString, err := xmlTagString(seq.Tag())
	if err != nil {
		return err
	}
	// Write opening DicomAttribute tag
	w.writeIndent()
	w.buf.WriteString(`<DicomAttribute`)
	w.writeAttribute("tag", tagString)
	w.writeAttribute("vr", seq.ValueRepresentation().String())

	// Add keyword if available (private sequences have no PS3.6 keyword).
	if !seq.Tag().IsPrivate() {
		entry := w.config.lookup.Lookup(seq.Tag())
		if entry != nil {
			if kw := entry.Keyword(); kw != "" {
				w.writeAttribute("keyword", kw)
			}
		}
	}

	// Private sequences also carry their Private Creator (PS3.19 A.1.5).
	if seq.Tag().IsPrivate() {
		if pc := seq.Tag().PrivateCreator(); pc != nil && pc.Creator() != "" {
			w.writeAttribute("privateCreator", pc.Creator())
		}
	}

	w.buf.WriteString(">")
	if w.config.indent != "" {
		w.buf.WriteString("\n")
	}

	w.indent++

	// Write each item
	for i := 0; i < seq.Count(); i++ {
		item := seq.GetItem(i)
		if item == nil {
			continue
		}

		w.writeIndent()
		w.buf.WriteString(`<Item`)
		w.writeAttribute("number", fmt.Sprintf("%d", i+1))
		w.buf.WriteString(">")
		if w.config.indent != "" {
			w.buf.WriteString("\n")
		}

		w.indent++
		if err := w.writeSequenceItem(item); err != nil {
			return err
		}
		w.indent--

		w.writeIndentedLine(`</Item>`)
	}

	w.indent--
	w.writeIndentedLine(`</DicomAttribute>`)

	return nil
}

// writeAttribute writes an XML attribute
func (w *xmlWriter) writeAttribute(name, value string) {
	w.buf.WriteString(` `)
	w.buf.WriteString(name)
	w.buf.WriteString(`="`)
	w.buf.WriteString(escapeXML(value))
	w.buf.WriteString(`"`)
}

// writeIndent writes the current indentation
func (w *xmlWriter) writeIndent() {
	if w.config.indent == "" {
		return
	}
	for i := 0; i < w.indent; i++ {
		w.buf.WriteString(w.config.indent)
	}
}

// writeLine writes a line with newline
func (w *xmlWriter) writeLine(s string) {
	w.buf.WriteString(s)
	if w.config.indent != "" {
		w.buf.WriteString("\n")
	}
}

// writeIndentedLine writes an indented line
func (w *xmlWriter) writeIndentedLine(s string) {
	w.writeIndent()
	w.writeLine(s)
}

// escapeXML escapes special XML characters
func escapeXML(s string) string {
	s = strings.ReplaceAll(s, "&", "&amp;")
	s = strings.ReplaceAll(s, "<", "&lt;")
	s = strings.ReplaceAll(s, ">", "&gt;")
	s = strings.ReplaceAll(s, "\"", "&quot;")
	s = strings.ReplaceAll(s, "'", "&apos;")
	return s
}

// validateXMLText rejects values XML 1.0 cannot represent. The Char production
// allows #x9, #xA, #xD, [#x20-#xD7FF], [#xE000-#xFFFD] and [#x10000-#x10FFFF];
// control characters such as NUL cannot be written even as character
// references, so emitting them would produce ill-formed XML.
func validateXMLText(values []string) error {
	for _, value := range values {
		if !utf8.ValidString(value) {
			return fmt.Errorf("value is not valid UTF-8 and cannot be represented in XML")
		}
		for _, r := range value {
			if r == '\t' || r == '\n' || r == '\r' {
				continue
			}
			if r < 0x20 || (r >= 0xD800 && r <= 0xDFFF) || r == 0xFFFE || r == 0xFFFF {
				return fmt.Errorf("value contains character U+%04X, which XML 1.0 cannot represent", r)
			}
		}
	}
	return nil
}

// FromXML deserializes a DICOM dataset from XML format (NativeDicomModel)
// according to DICOM Part 19: Native DICOM Model
func FromXML(xmlData []byte, opts ...XMLOption) (*dataset.Dataset, error) {
	cfg := defaultXMLConfig()
	for _, opt := range opts {
		opt(&cfg)
	}

	r := &xmlReader{
		config: cfg,
	}

	return r.readDataset(xmlData)
}

// xmlReader handles the XML deserialization process
type xmlReader struct {
	config xmlConfig
}

// readDataset parses XML data into a DICOM dataset
func (r *xmlReader) readDataset(xmlData []byte) (*dataset.Dataset, error) {
	var model nativeDicomModel
	if err := xml.Unmarshal(xmlData, &model); err != nil {
		return nil, fmt.Errorf("failed to parse XML: %w", err)
	}

	ds := dataset.New()
	ds.SetAutoValidate(false)
	defer ds.SetAutoValidate(true)
	creators, pending := r.resolvePrivateCreators(model.DicomAttributes)
	for _, attr := range model.DicomAttributes {
		elem, err := r.readAttribute(attr, creators)
		if err != nil {
			return nil, fmt.Errorf("failed to read attribute %s: %w", attr.Tag, err)
		}
		if elem != nil {
			if err := ds.Add(elem); err != nil {
				return nil, fmt.Errorf("failed to add element %s to dataset: %w", attr.Tag, err)
			}
		}
	}
	if err := addPrivateCreatorElements(ds, pending); err != nil {
		return nil, err
	}
	if err := reconcileXMLCharacterSet(ds); err != nil {
		return nil, err
	}

	// Pixel Data whose InlineBinary is an encapsulated PS3.5 A.4 Value Field has
	// to become a fragment sequence again, exactly as the JSON reader does.
	valueLeftInline, err := restoreEncapsulatedPixelData(ds, r.config.transferSyntax)
	if err != nil {
		return nil, err
	}

	ds.SetInternalTransferSyntax(assignTransferSyntax(r.config.transferSyntax, ds, valueLeftInline))

	return ds, nil
}

// reconcileXMLCharacterSet replaces a declaration that cannot describe the
// dataset's UTF-8 fallback values with ISO_IR 192.
func reconcileXMLCharacterSet(ds *dataset.Dataset) error {
	if err := ds.EnsureUTF8CharacterSet(); err != nil {
		// XML text is Unicode, and the reader stores it as ASCII or UTF-8 bytes.
		// A declared Specific Character Set therefore cannot describe those
		// values (PS3.19 XML has no per-value byte encoding), so replace the
		// declaration instead of reinterpreting the values, matching the JSON
		// reader (PS3.18 F.2.3).
		ds.Remove(tag.SpecificCharacterSet)
		if err := ds.EnsureUTF8CharacterSet(); err != nil {
			return fmt.Errorf("set Specific Character Set: %w", err)
		}
	}
	return nil
}

// privateCreatorElement records a Private Creator that was conveyed only by the
// privateCreator attribute and therefore has to be added to the dataset.
type privateCreatorElement struct {
	group   uint16
	block   uint16
	creator string
}

// resolvePrivateCreators returns the block mapping for a set of attributes and
// allocates a block for every Private Creator that has no creator element.
func (r *xmlReader) resolvePrivateCreators(attrs []dicomAttribute) (map[string]uint16, []privateCreatorElement) {
	creators := r.collectPrivateCreators(attrs)
	var pending []privateCreatorElement
	seen := make(map[string]bool)
	for _, attr := range attrs {
		if attr.PrivateCreator == "" {
			continue
		}
		t, err := r.parseXMLTag(attr)
		if err != nil || !t.IsPrivate() {
			continue
		}
		key := privateCreatorKey(t.Group(), attr.PrivateCreator)
		if _, ok := creators[key]; ok || seen[key] {
			continue
		}
		block, ok := allocatePrivateBlock(t.Group(), creators)
		if !ok {
			continue
		}
		creators[key] = block
		seen[key] = true
		pending = append(pending, privateCreatorElement{group: t.Group(), block: block, creator: attr.PrivateCreator})
	}
	return creators, pending
}

// allocatePrivateBlock returns the lowest unused Private Creator block
// (0x10-0xFF) in the group.
func allocatePrivateBlock(group uint16, creators map[string]uint16) (uint16, bool) {
	used := make(map[uint16]bool)
	for key, block := range creators {
		if len(key) >= 4 && key[:4] == fmt.Sprintf("%04X", group) {
			used[block] = true
		}
	}
	for block := uint16(0x10); block <= 0xFF; block++ {
		if !used[block] {
			return block, true
		}
	}
	return 0, false
}

func addPrivateCreatorElements(ds *dataset.Dataset, pending []privateCreatorElement) error {
	for _, creator := range pending {
		creatorTag := tag.New(creator.group, creator.block)
		if err := ds.Add(element.NewString(creatorTag, vr.LO, []string{creator.creator})); err != nil {
			return fmt.Errorf("failed to add Private Creator %q: %w", creator.creator, err)
		}
	}
	return nil
}

// nativeDicomModel represents the root XML structure
type nativeDicomModel struct {
	XMLName         xml.Name         `xml:"NativeDicomModel"`
	DicomAttributes []dicomAttribute `xml:"DicomAttribute"`
}

// dicomAttribute represents a DicomAttribute XML element
type dicomAttribute struct {
	Tag            string       `xml:"tag,attr"`
	VR             string       `xml:"vr,attr"`
	Keyword        string       `xml:"keyword,attr,omitempty"`
	PrivateCreator string       `xml:"privateCreator,attr,omitempty"`
	InlineBinary   string       `xml:"InlineBinary,omitempty"`
	BulkData       *xmlBulkData `xml:"BulkData,omitempty"`
	PersonNames    []personName `xml:"PersonName,omitempty"`
	Values         []xmlValue   `xml:"Value,omitempty"`
	Items          []xmlItem    `xml:"Item,omitempty"`
}

// xmlBulkData represents a BulkData element (PS3.19 A.1.5).
type xmlBulkData struct {
	URI  string `xml:"uri,attr"`
	UUID string `xml:"uuid,attr"`
}

// personName represents a PersonName XML element
type personName struct {
	Number      int                `xml:"number,attr,omitempty"`
	Alphabetic  nameComponentGroup `xml:"Alphabetic,omitempty"`
	Ideographic nameComponentGroup `xml:"Ideographic,omitempty"`
	Phonetic    nameComponentGroup `xml:"Phonetic,omitempty"`
}

// nameComponentGroup represents name components (Family, Given, etc.)
type nameComponentGroup struct {
	FamilyName string `xml:"FamilyName,omitempty"`
	GivenName  string `xml:"GivenName,omitempty"`
	MiddleName string `xml:"MiddleName,omitempty"`
	NamePrefix string `xml:"NamePrefix,omitempty"`
	NameSuffix string `xml:"NameSuffix,omitempty"`
}

// xmlValue represents a Value XML element
type xmlValue struct {
	Number int    `xml:"number,attr,omitempty"`
	Value  string `xml:",chardata"`
}

// xmlItem represents an Item XML element (for sequences)
type xmlItem struct {
	Number     int              `xml:"number,attr,omitempty"`
	Attributes []dicomAttribute `xml:"DicomAttribute,omitempty"`
}

// parseXMLTag resolves the tag of an attribute from its tag or keyword.
func (r *xmlReader) parseXMLTag(attr dicomAttribute) (*tag.Tag, error) {
	if attr.Tag != "" {
		t, err := tag.Parse(attr.Tag)
		if err != nil {
			return nil, fmt.Errorf("invalid tag %q: %w", attr.Tag, err)
		}
		return t, nil
	}
	t := r.config.lookup.LookupKeyword(attr.Keyword)
	if t == nil {
		return nil, fmt.Errorf("invalid tag keyword %q", attr.Keyword)
	}
	return t, nil
}

// inferVR resolves the VR of an attribute without a vr attribute from the
// DICOM dictionary. Ambiguous dictionary entries (for example "US or SS") are
// not inferred.
func (r *xmlReader) inferVR(t *tag.Tag) *vr.VR {
	entry := r.config.lookup.Lookup(t)
	if entry == nil {
		return nil
	}
	vrs := entry.ValueRepresentations()
	if len(vrs) != 1 {
		return nil
	}
	return vrs[0]
}

func privateCreatorKey(group uint16, creator string) string {
	return fmt.Sprintf("%04X|%s", group, creator)
}

// collectPrivateCreators maps (group, creator) to the block number declared by
// the Private Creator elements of one dataset. PS3.19 A.1.5 encodes private data
// elements as gggg00ee; the block is restored from this mapping.
func (r *xmlReader) collectPrivateCreators(attrs []dicomAttribute) map[string]uint16 {
	creators := make(map[string]uint16)
	for _, attr := range attrs {
		// An attribute carrying privateCreator is a Private Data Element
		// (gggg00ee), not a Private Creator declaration.
		if attr.PrivateCreator != "" {
			continue
		}
		t, err := r.parseXMLTag(attr)
		if err != nil || !t.IsPrivate() {
			continue
		}
		elementNumber := t.Element()
		if elementNumber < 0x0010 || elementNumber > 0x00FF {
			continue
		}
		if len(attr.Values) == 0 {
			continue
		}
		creator := attr.Values[0].Value
		if creator == "" {
			continue
		}
		key := privateCreatorKey(t.Group(), creator)
		if _, exists := creators[key]; !exists {
			creators[key] = elementNumber
		}
	}
	return creators
}

// readAttribute parses a dicomAttribute into an element.Element.
func (r *xmlReader) readAttribute(attr dicomAttribute, creators map[string]uint16) (element.Element, error) {
	// Parse tag
	t, err := r.parseXMLTag(attr)
	if err != nil {
		return nil, err
	}

	// Restore the private block from the Private Creator attribute.
	if attr.PrivateCreator != "" {
		elementNumber := t.Element()
		if elementNumber <= 0x00FF {
			block, ok := creators[privateCreatorKey(t.Group(), attr.PrivateCreator)]
			if !ok {
				return nil, fmt.Errorf("private creator %q is not declared for group %04X", attr.PrivateCreator, t.Group())
			}
			elementNumber = block<<8 | (elementNumber & 0x00FF)
		}
		t = tag.NewWithPrivateCreator(t.Group(), elementNumber, tag.NewPrivateCreator(attr.PrivateCreator))
	}

	// Parse VR. The vr attribute is optional in PS3.19 A.1.5, Table A.1.5-2:
	// when absent, the VR is inferred from the DICOM dictionary.
	var vrCode *vr.VR
	if strings.TrimSpace(attr.VR) == "" {
		vrCode = r.inferVR(t)
		if vrCode == nil {
			return nil, fmt.Errorf("cannot infer VR for tag %q: no vr attribute and no unique dictionary entry", t)
		}
	} else {
		parsed, err := vr.Parse(attr.VR)
		if err != nil {
			return nil, fmt.Errorf("invalid VR %q: %w", attr.VR, err)
		}
		vrCode = parsed
	}

	// BulkData reference
	if attr.BulkData != nil {
		return r.readBulkData(t, vrCode, attr.BulkData)
	}

	// Handle sequences
	if vrCode == vr.SQ {
		return r.readSequence(t, attr.Items, creators)
	}

	// Handle binary VRs
	if vrCode == vr.OB || vrCode == vr.OD || vrCode == vr.OF ||
		vrCode == vr.OW || vrCode == vr.OL || vrCode == vr.OV || vrCode == vr.UN {
		return r.readBinary(t, vrCode, attr.InlineBinary)
	}

	// Handle PersonName
	if vrCode == vr.PN {
		return r.readPersonName(t, attr.PersonNames), nil
	}

	// Handle all other VRs as string/numeric
	return r.readStringElement(t, vrCode, attr.Values)
}

// readSequence parses sequence items
func (r *xmlReader) readSequence(t *tag.Tag, items []xmlItem, _ map[string]uint16) (*dataset.Sequence, error) {
	seq := dataset.NewSequence(t)

	for _, item := range items {
		itemDS := dataset.New()
		itemDS.SetAutoValidate(false)
		itemCreators, pending := r.resolvePrivateCreators(item.Attributes)
		for _, attr := range item.Attributes {
			elem, err := r.readAttribute(attr, itemCreators)
			if err != nil {
				return nil, err
			}
			if elem != nil {
				if err := itemDS.Add(elem); err != nil {
					return nil, fmt.Errorf("failed to add element %s to sequence item: %w", attr.Tag, err)
				}
			}
		}
		if err := addPrivateCreatorElements(itemDS, pending); err != nil {
			return nil, err
		}
		// An item that declares its own character set must reconcile it just
		// like the root; items without a declaration inherit from the root and
		// must not gain a new declaration.
		if len(itemDS.SpecificCharacterSet()) > 0 {
			if err := reconcileXMLCharacterSet(itemDS); err != nil {
				return nil, err
			}
		}
		// An encapsulated Pixel Data nested in an item (an Icon Image Sequence)
		// needs the same reconstruction as the top-level element; the JSON reader
		// recurses through readDataset, so both have to agree.
		valueLeftInline, err := restoreEncapsulatedPixelData(itemDS, r.config.transferSyntax)
		if err != nil {
			return nil, err
		}
		// An item is its own dataset, so it gets the same transfer syntax
		// assignment as the root; the JSON reader recurses through readDataset.
		itemDS.SetInternalTransferSyntax(assignTransferSyntax(r.config.transferSyntax, itemDS, valueLeftInline))
		itemDS.SetAutoValidate(true)
		seq.AddItem(itemDS)
	}

	return seq, nil
}

// readBulkData resolves a BulkData reference. PS3.19 A.1.5 allows uri and uuid;
// a uuid has no meaning without the external data store that maps it to bytes,
// so it is reported separately from an unsupported VR.
func (r *xmlReader) readBulkData(t *tag.Tag, vrCode *vr.VR, data *xmlBulkData) (element.Element, error) {
	if data.URI == "" {
		if data.UUID != "" {
			return nil, fmt.Errorf("BulkData uuid %q cannot be resolved without a data store", data.UUID)
		}
		return nil, fmt.Errorf("BulkData requires a uri or uuid attribute")
	}
	if !isBulkDataVR(vrCode.Code()) {
		return nil, fmt.Errorf("BulkData not supported for VR %s", vrCode)
	}
	return element.NewElementFromBuffer(t, vrCode, buffer.NewBulkDataURI(data.URI), nil)
}

// readBinary parses binary data from base64
func (r *xmlReader) readBinary(t *tag.Tag, vrCode *vr.VR, data string) (element.Element, error) {
	decoded, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return nil, fmt.Errorf("failed to decode base64: %w", err)
	}

	// Pixel Data is read as a flat value here; FromXML rebuilds an encapsulated
	// Item stream once the transfer syntax is known (restoreEncapsulatedPixelData),
	// because the bytes alone cannot distinguish the two forms.
	var elem element.Element
	switch vrCode {
	case vr.OB:
		elem = element.NewOtherByte(t, decoded)
	case vr.OW:
		elem = element.NewOtherWord(t, decoded)
	case vr.OD:
		elem = element.NewOtherDouble(t, decoded)
	case vr.OF:
		elem = element.NewOtherFloat(t, decoded)
	case vr.OL:
		elem = element.NewOtherLong(t, decoded)
	case vr.OV:
		elem = element.NewOtherVeryLong(t, decoded)
	case vr.UN:
		elem = element.NewUnknown(t, decoded)
	default:
		return nil, fmt.Errorf("unsupported binary VR %s", vrCode)
	}
	// InlineBinary is little endian (PS3.19 A.1.5 referencing PS3.18 F.2.7).
	// Recording the order lets a later Explicit VR Big Endian write swap these
	// values instead of emitting the little-endian bytes unchanged.
	switch vrCode {
	case vr.OW, vr.OL, vr.OV, vr.OD, vr.OF:
		element.SetByteOrder(elem, binary.LittleEndian)
	}
	return elem, nil
}

// readPersonName parses PersonName values
func (r *xmlReader) readPersonName(t *tag.Tag, personNames []personName) *element.PersonName {
	maxNumber := 0
	for _, pn := range personNames {
		if pn.Number > maxNumber {
			maxNumber = pn.Number
		}
	}
	if maxNumber == 0 {
		maxNumber = len(personNames)
	}
	values := make([]string, maxNumber)
	next := 0

	for _, pn := range personNames {
		index := pn.Number - 1
		if index < 0 || index >= maxNumber {
			index = next
		}
		if index >= next {
			next = index + 1
		}

		var components []string

		// Build Alphabetic component
		if pn.Alphabetic.hasData() {
			components = append(components, pn.Alphabetic.String())
		}

		// Build Ideographic component
		if pn.Ideographic.hasData() {
			if len(components) == 0 {
				components = append(components, "")
			}
			components = append(components, pn.Ideographic.String())
		}

		// Build Phonetic component
		if pn.Phonetic.hasData() {
			if len(components) == 0 {
				components = append(components, "")
			}
			if len(components) == 1 {
				components = append(components, "")
			}
			components = append(components, pn.Phonetic.String())
		}

		values[index] = strings.Join(components, "=")
	}

	if len(values) == 0 {
		values = append(values, "")
	}

	return element.NewPersonName(t, values)
}

// hasData returns true if the name component has any data
func (g nameComponentGroup) hasData() bool {
	return g.FamilyName != "" || g.GivenName != "" ||
		g.MiddleName != "" || g.NamePrefix != "" || g.NameSuffix != ""
}

// String returns the DICOM format of the name component
func (g nameComponentGroup) String() string {
	parts := []string{g.FamilyName, g.GivenName, g.MiddleName, g.NamePrefix, g.NameSuffix}

	// Trim trailing empty parts
	lastNonEmpty := -1
	for i := len(parts) - 1; i >= 0; i-- {
		if parts[i] != "" {
			lastNonEmpty = i
			break
		}
	}

	if lastNonEmpty == -1 {
		return ""
	}

	return strings.Join(parts[:lastNonEmpty+1], "^")
}

// xmlPreservesValueSpace reports whether leading/trailing spaces are
// significant for the VR (PS3.19 A.1.5, xml:space="preserve").
func xmlPreservesValueSpace(v *vr.VR) bool {
	switch v.Code() {
	case vr.CodeLO, vr.CodeLT, vr.CodeST, vr.CodeUT, vr.CodeUR, vr.CodeUC, vr.CodeSH, vr.CodePN:
		return true
	}
	return false
}

// readStringElement parses string or numeric elements
func (r *xmlReader) readStringElement(t *tag.Tag, vrCode *vr.VR, values []xmlValue) (element.Element, error) {
	strValues := make([]string, 0, len(values))
	preserveSpace := xmlPreservesValueSpace(vrCode)
	for _, v := range values {
		value := v.Value
		if !preserveSpace {
			value = strings.TrimSpace(value)
		}
		strValues = append(strValues, value)
	}

	var result element.Element
	var err error
	switch vrCode.Code() {
	case vr.CodeUS:
		var parsed []uint16
		parsed, err = parseXMLValues(strValues, func(value string) (uint16, error) {
			number, parseErr := strconv.ParseUint(value, 10, 16)
			return uint16(number), parseErr
		})
		result = element.NewUnsignedShort(t, parsed)
	case vr.CodeUL:
		var parsed []uint32
		parsed, err = parseXMLValues(strValues, func(value string) (uint32, error) {
			number, parseErr := strconv.ParseUint(value, 10, 32)
			return uint32(number), parseErr
		})
		result = element.NewUnsignedLong(t, parsed)
	case vr.CodeSS:
		var parsed []int16
		parsed, err = parseXMLValues(strValues, func(value string) (int16, error) {
			number, parseErr := strconv.ParseInt(value, 10, 16)
			return int16(number), parseErr
		})
		result = element.NewSignedShort(t, parsed)
	case vr.CodeSL:
		var parsed []int32
		parsed, err = parseXMLValues(strValues, func(value string) (int32, error) {
			number, parseErr := strconv.ParseInt(value, 10, 32)
			return int32(number), parseErr
		})
		result = element.NewSignedLong(t, parsed)
	case vr.CodeFL:
		var parsed []float32
		parsed, err = parseXMLValues(strValues, func(value string) (float32, error) {
			number, parseErr := strconv.ParseFloat(value, 32)
			return float32(number), parseErr
		})
		result = element.NewFloat(t, parsed)
	case vr.CodeFD:
		var parsed []float64
		parsed, err = parseXMLValues(strValues, func(value string) (float64, error) {
			return strconv.ParseFloat(value, 64)
		})
		result = element.NewDouble(t, parsed)
	case vr.CodeSV:
		var parsed []int64
		parsed, err = parseXMLValues(strValues, func(value string) (int64, error) {
			return strconv.ParseInt(value, 10, 64)
		})
		result = element.NewSignedVeryLong(t, parsed)
	case vr.CodeUV:
		var parsed []uint64
		parsed, err = parseXMLValues(strValues, func(value string) (uint64, error) {
			return strconv.ParseUint(value, 10, 64)
		})
		result = element.NewUnsignedVeryLong(t, parsed)
	case vr.CodeAT:
		var parsed []*tag.Tag
		parsed, err = parseXMLValues(strValues, tag.Parse)
		if err == nil {
			result, err = element.NewAttributeTag(t, parsed)
		}
	default:
		if len(strValues) == 0 {
			strValues = append(strValues, "")
		}
		result = newTextElement(t, vrCode, strValues)
	}
	if err != nil {
		return nil, fmt.Errorf("parse XML values for VR %s: %w", vrCode.Code(), err)
	}
	return result, nil
}

func parseXMLValues[T any](values []string, parse func(string) (T, error)) ([]T, error) {
	parsed := make([]T, len(values))
	for index, value := range values {
		item, err := parse(value)
		if err != nil {
			return nil, fmt.Errorf("value %d %q: %w", index+1, value, err)
		}
		parsed[index] = item
	}
	return parsed, nil
}
