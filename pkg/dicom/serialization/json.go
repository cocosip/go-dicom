// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package serialization

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
	"github.com/cocosip/go-dicom/pkg/io/buffer"
)

// personNameComponentGroupDelimiter is the delimiter for PersonName component groups (=)
const personNameComponentGroupDelimiter = '='

const personNameComponentGroupAlphabetic = "Alphabetic"

// personNameComponentGroupNames are the names of PersonName component groups
var personNameComponentGroupNames = []string{personNameComponentGroupAlphabetic, "Ideographic", "Phonetic"}

// ToJSON serializes a DICOM dataset to JSON format according to DICOM Part 18
func ToJSON(ds *dataset.Dataset, opts ...JSONOption) ([]byte, error) {
	cfg := defaultJSONConfig()
	for _, opt := range opts {
		opt(&cfg)
	}

	w := &jsonWriter{
		config: cfg,
		buf:    &bytes.Buffer{},
	}
	w.pixelDataURI = buildPixelDataURI(cfg.binaryValueMode, cfg.bulkDataBaseURL, ds)

	if err := w.writeDataset(ds); err != nil {
		return nil, err
	}

	// Apply indentation if configured
	if cfg.indent != "" {
		var indented bytes.Buffer
		if err := json.Indent(&indented, w.buf.Bytes(), "", cfg.indent); err != nil {
			return nil, fmt.Errorf("failed to indent JSON: %w", err)
		}
		return indented.Bytes(), nil
	}

	return w.buf.Bytes(), nil
}

// jsonWriter handles the JSON serialization process
type jsonWriter struct {
	config jsonConfig
	buf    *bytes.Buffer

	// pixelDataURI is the BulkDataURI that replaces top-level Pixel Data.
	pixelDataURI string

	// hasExtendedOffsetTable reports whether the root dataset carries an Extended
	// Offset Table, which makes a non-empty Basic Offset Table invalid (PS3.5 A.4).
	hasExtendedOffsetTable bool

	// bitsAllocated is the Bits Allocated of the dataset currently being written,
	// used to convert native Pixel Data in sample-sized units.
	bitsAllocated uint16
}

// buildPixelDataURI returns the BulkDataURI that replaces Pixel Data, or "" when
// Pixel Data must be written inline.
//
// PS3.18 10.4.1.1.6.1 defines the Pixel Data Resource, and names it as the
// BulkDataURI target for Pixel Data (7FE0,0010):
// "<baseURL>/studies/<Study>/series/<Series>/instances/<Instance>/pixeldata".
// It returns the whole Value Field, so it covers every frame; the frame resource
// takes a comma-separated frame list and is not the attribute's bulk data. A
// dataset without the instance UIDs cannot address its Pixel Data, so it falls
// back to InlineBinary rather than emitting a reference that resolves to nothing.
func buildPixelDataURI(mode BinaryValueMode, baseURL string, ds *dataset.Dataset) string {
	if mode != BulkDataURIPixelData || baseURL == "" || ds == nil {
		return ""
	}
	study, ok := ds.GetString(tag.StudyInstanceUID)
	if !ok || study == "" {
		return ""
	}
	series, ok := ds.GetString(tag.SeriesInstanceUID)
	if !ok || series == "" {
		return ""
	}
	instance, ok := ds.GetString(tag.SOPInstanceUID)
	if !ok || instance == "" {
		return ""
	}
	return baseURL + "/studies/" + study + "/series/" + series +
		"/instances/" + instance + "/pixeldata"
}

// isPixelDataTag reports whether t is Pixel Data (7FE0,0010).
//
// Only Pixel Data has a DICOMweb Pixel Data resource. Float Pixel Data (7FE0,0008)
// and Double Float Pixel Data (7FE0,0009) stay inline because no standard URI
// addresses them (PS3.18 10.4).
func isPixelDataTag(t *tag.Tag) bool {
	return t != nil && t.Group() == 0x7FE0 && t.Element() == 0x0010
}

type stringValuesProvider interface {
	GetValues() []string
}

type indexedStringValueProvider interface {
	Count() int
	GetValue(int) string
}

func elementStringValues(elem element.Element) ([]string, bool, error) {
	// Prefer the error-reporting form so a deferred buffer load failure or a
	// stored encoding error is not serialized as an empty value.
	if values, ok := elem.(interface{ GetValuesWithError() ([]string, error) }); ok {
		decoded, err := values.GetValuesWithError()
		return decoded, true, err
	}
	if values, ok := elem.(stringValuesProvider); ok {
		return values.GetValues(), true, nil
	}
	if values, ok := elem.(indexedStringValueProvider); ok {
		count := values.Count()
		if count <= 0 {
			return nil, true, nil
		}
		out := make([]string, count)
		for i := 0; i < count; i++ {
			out[i] = values.GetValue(i)
		}
		return out, true, nil
	}
	return nil, false, nil
}

// writeDataset writes a DICOM dataset as JSON
func (w *jsonWriter) writeDataset(ds *dataset.Dataset) error {
	return w.writeDatasetAt(ds, true)
}

// writeDatasetAt writes ds, substituting top Pixel Data with a BulkDataURI only
// for the root dataset.
//
// The frame resource only addresses the instance's top-level Pixel Data. Pixel
// Data inside a sequence item, such as an Icon Image Sequence, is a different
// image, so referencing the instance frames for it would be wrong.
func (w *jsonWriter) writeDatasetAt(ds *dataset.Dataset, root bool) error {
	// The Basic Offset Table is suppressed per dataset: an Extended Offset Table
	// only describes the Pixel Data stored next to it (PS3.5 A.4).
	previousExtendedOffsetTable := w.hasExtendedOffsetTable
	w.hasExtendedOffsetTable = hasExtendedOffsetTable(ds)
	defer func() { w.hasExtendedOffsetTable = previousExtendedOffsetTable }()

	previousBitsAllocated := w.bitsAllocated
	w.bitsAllocated = ds.TryGetUInt16(tag.BitsAllocated, 0)
	defer func() { w.bitsAllocated = previousBitsAllocated }()

	// Start object
	w.buf.WriteString("{")
	first := true

	for _, elem := range ds.Elements() {
		// Skip group length tags (gggg,0000)
		if elem.Tag().Element() == 0 {
			continue
		}

		if !first {
			w.buf.WriteString(",")
		}
		first = false

		// Write tag as key
		if err := w.writeTagKey(elem); err != nil {
			return err
		}

		w.buf.WriteString(":")

		// Write element as value
		if err := w.writeElementAt(elem, root); err != nil {
			return err
		}
	}

	w.buf.WriteString("}")
	return nil
}

// writeTagKey writes the tag as a JSON key (either as hex tag or keyword)
func (w *jsonWriter) writeTagKey(elem element.Element) error {
	t := elem.Tag()
	entry := w.config.lookup.Lookup(t)

	// Check if we can write as keyword
	unknown := entry == nil ||
		entry.Keyword() == "" ||
		(entry.MaskTag() != nil && entry.MaskTag().Mask() != 0xffffffff)

	if w.config.writeTagsAsKeywords && !unknown {
		// Write as keyword
		w.buf.WriteString(`"`)
		w.buf.WriteString(entry.Keyword())
		w.buf.WriteString(`"`)
	} else {
		// Write as hex tag (GGGGEEEE)
		w.buf.WriteString(`"`)
		fmt.Fprintf(w.buf, "%04X%04X", t.Group(), t.Element())
		w.buf.WriteString(`"`)
	}

	return nil
}

// serializedVRCode returns the VR code to write for elem.
//
// PS3.5 A.4 requires OB for every encapsulated fragment sequence, and the writer
// normalizes an OW element to OB on output (walk_writer.fragmentValueRepresentation).
// The JSON and XML writers have to do the same: emitting OW for an Item stream
// makes the reader treat those bytes as 16-bit values, which silently doubles the
// length instead of restoring the fragments.
//
// Native Pixel Data (7FE0,0010) may use OB or OW at Bits Allocated <= 8 and
// must use OW above 8. A native element mislabeled OB with Bits Allocated > 8
// is written as OW so InlineBinary readers decode it as multi-byte samples. A
// valid <= 8 OB or OW keeps its VR, as do OB and UN values of other tags.
func serializedVRCode(elem element.Element, bitsAllocated uint16) string {
	if _, isFragment := fragmentSequenceOf(elem); isFragment {
		return vr.CodeOB
	}
	code := elem.ValueRepresentation().Code()
	if code == vr.CodeOB && tag.PixelData.Equals(elem.Tag()) && bitsAllocated > 8 {
		return vr.CodeOW
	}
	return code
}

// writeElementAt writes a DICOM element as JSON. root reports whether the
// element belongs to the top-level dataset.
func (w *jsonWriter) writeElementAt(elem element.Element, root bool) error {
	w.buf.WriteString("{")

	// Write VR
	w.buf.WriteString(`"vr":"`)
	w.buf.WriteString(serializedVRCode(elem, w.bitsAllocated))
	w.buf.WriteString(`"`)

	// Write value based on VR type
	if err := w.writeValueByVRAt(elem, root); err != nil {
		return err
	}

	// Write keyword and name if configured
	w.writeKeywordAndName(elem)

	w.buf.WriteString("}")
	return nil
}

// writeValueByVRAt writes the element value based on its VR type. root reports
// whether the element belongs to the top-level dataset.
func (w *jsonWriter) writeValueByVRAt(elem element.Element, root bool) error {
	// An element that already references bulk data keeps its own reference: the
	// caller chose that URI, and WithBinaryValueMode documents that such values
	// are written as they are.
	if buf := elem.Buffer(); buf != nil {
		if bulk, ok := buf.(*buffer.BulkDataURIByteBuffer); ok && bulk.BulkDataURI() != "" {
			// The reader enforces the same list, so emitting a reference for a
			// PN/UI/CS value would produce JSON this package cannot read back.
			if !bulkDataURIVRs(elem.ValueRepresentation().Code()) {
				return fmt.Errorf("BulkDataURI is not allowed for VR %s (PS3.18 F.2.2)",
					elem.ValueRepresentation().Code())
			}
			return w.writeBulkDataURI(bulk.BulkDataURI())
		}
	}

	// Top-level Pixel Data can be replaced by a PS3.18 BulkDataURI reference,
	// which is what keeps a metadata response small. Pixel Data nested in a
	// sequence item is a different image and stays inline.
	if root && w.pixelDataURI != "" && isPixelDataTag(elem.Tag()) {
		if err := w.writeBulkDataURI(w.pixelDataURI); err != nil {
			return err
		}
		return nil
	}

	vrCode := elem.ValueRepresentation().Code()
	switch vrCode {
	case vr.CodeSQ:
		return w.writeSequence(elem)
	case vr.CodePN:
		return w.writePersonName(elem)
	case vr.CodeOB, vr.CodeOD, vr.CodeOF, vr.CodeOL, vr.CodeOV, vr.CodeOW, vr.CodeUN:
		return w.writeOther(elem)
	case vr.CodeFL:
		return w.writeFloat32Array(elem)
	case vr.CodeFD:
		return w.writeFloat64Array(elem)
	case vr.CodeIS, vr.CodeDS:
		// IS and DS are string-based numeric types
		return w.writeNumericStringArray(elem, vrCode)
	case vr.CodeSL:
		return w.writeInt32Array(elem)
	case vr.CodeSS:
		return w.writeInt16Array(elem)
	case vr.CodeSV:
		return w.writeInt64Array(elem)
	case vr.CodeUL:
		return w.writeUint32Array(elem)
	case vr.CodeUS:
		return w.writeUint16Array(elem)
	case vr.CodeUV:
		return w.writeUint64Array(elem)
	case vr.CodeAT:
		return w.writeAttributeTag(elem)
	default:
		// All other string types
		return w.writeStringArray(elem)
	}
}

// writeKeywordAndName writes keyword and name metadata if configured
func (w *jsonWriter) writeKeywordAndName(elem element.Element) {
	if !w.config.writeKeyword && !w.config.writeName {
		return
	}

	entry := w.config.lookup.Lookup(elem.Tag())

	unknown := entry == nil ||
		entry.Keyword() == "" ||
		(entry.MaskTag() != nil && entry.MaskTag().Mask() != 0xffffffff)

	if unknown {
		return
	}

	if w.config.writeKeyword {
		w.buf.WriteString(`,"keyword":"`)
		w.buf.WriteString(entry.Keyword())
		w.buf.WriteString(`"`)
	}
	if w.config.writeName {
		w.buf.WriteString(`,"name":"`)
		w.buf.WriteString(entry.Name())
		w.buf.WriteString(`"`)
	}
}

// writeStringArray writes a string array value
func (w *jsonWriter) writeStringArray(elem element.Element) error {
	values, ok, err := elementStringValues(elem)
	if err != nil {
		return fmt.Errorf("write %s value: %w", elem.Tag(), err)
	}
	if !ok || len(values) == 0 {
		return nil
	}

	w.buf.WriteString(`,"Value":[`)
	for i, val := range values {
		if i > 0 {
			w.buf.WriteString(",")
		}
		if val == "" {
			w.buf.WriteString("null")
		} else {
			// Escape and write string
			escaped, _ := json.Marshal(val)
			w.buf.Write(escaped)
		}
	}
	w.buf.WriteString("]")
	return nil
}

// writeFloat32Array writes a float32 array as JSON numbers
func (w *jsonWriter) writeFloat32Array(elem element.Element) error {
	floatElem, ok := elem.(*element.Float)
	if !ok {
		return nil
	}
	values, err := floatElem.GetValues()
	return writeNumberValues(w, elem, values, err, func(val float32) error {
		w.writeFloat32(val)
		return nil
	})
}

// writeFloat64Array writes a float64 array as JSON numbers
func (w *jsonWriter) writeFloat64Array(elem element.Element) error {
	doubleElem, ok := elem.(*element.Double)
	if !ok {
		return nil
	}
	values, err := doubleElem.GetValues()
	return writeNumberValues(w, elem, values, err, func(val float64) error {
		w.writeFloat64(val)
		return nil
	})
}

// writeFloat32 writes a single float32 value.
//
// Deviation: PS3.18 Table F.2.3-1 types FL as a JSON Number, but RFC 8259
// numbers cannot represent NaN or Infinity, and Annex F defines no alternative
// encoding (F.2.5 "null" denotes an empty value, not a non-finite one). The
// quoted strings "NaN"/"Infinity"/"-Infinity" are therefore a documented
// deviation; they round-trip through parseFloat32.
func (w *jsonWriter) writeFloat32(val float32) {
	if math.IsNaN(float64(val)) {
		w.buf.WriteString(`"NaN"`)
	} else if math.IsInf(float64(val), 1) {
		w.buf.WriteString(`"Infinity"`)
	} else if math.IsInf(float64(val), -1) {
		w.buf.WriteString(`"-Infinity"`)
	} else {
		w.buf.WriteString(strconv.FormatFloat(float64(val), 'f', -1, 32))
	}
}

// writeFloat64 writes a single float64 value. It shares the non-finite encoding
// and documented deviation from PS3.18 Table F.2.3-1 described in writeFloat32.
func (w *jsonWriter) writeFloat64(val float64) {
	if math.IsNaN(val) {
		w.buf.WriteString(`"NaN"`)
	} else if math.IsInf(val, 1) {
		w.buf.WriteString(`"Infinity"`)
	} else if math.IsInf(val, -1) {
		w.buf.WriteString(`"-Infinity"`)
	} else {
		w.buf.WriteString(strconv.FormatFloat(val, 'f', -1, 64))
	}
}

// writeInt16Array writes an int16 array as JSON numbers
func (w *jsonWriter) writeInt16Array(elem element.Element) error {
	ssElem, ok := elem.(*element.SignedShort)
	if !ok {
		return nil
	}
	values, err := ssElem.GetValues()
	return writeNumberValues(w, elem, values, err, func(val int16) error {
		w.buf.WriteString(strconv.FormatInt(int64(val), 10))
		return nil
	})
}

// writeInt32Array writes an int32 array as JSON numbers
func (w *jsonWriter) writeInt32Array(elem element.Element) error {
	slElem, ok := elem.(*element.SignedLong)
	if !ok {
		return nil
	}
	values, err := slElem.GetValues()
	return writeNumberValues(w, elem, values, err, func(val int32) error {
		w.buf.WriteString(strconv.FormatInt(int64(val), 10))
		return nil
	})
}

// writeInt64Array writes an int64 array (SV) as JSON numbers or strings
func (w *jsonWriter) writeInt64Array(elem element.Element) error {
	svElem, ok := elem.(*element.SignedVeryLong)
	if !ok {
		return nil
	}
	values, err := svElem.GetValues()
	return writeNumberValues(w, elem, values, err, func(val int64) error {
		return w.writeNumberOrString(strconv.FormatInt(val, 10))
	})
}

// writeUint16Array writes a uint16 array as JSON numbers
func (w *jsonWriter) writeUint16Array(elem element.Element) error {
	usElem, ok := elem.(*element.UnsignedShort)
	if !ok {
		return nil
	}
	values, err := usElem.GetValues()
	return writeNumberValues(w, elem, values, err, func(val uint16) error {
		w.buf.WriteString(strconv.FormatUint(uint64(val), 10))
		return nil
	})
}

// writeUint32Array writes a uint32 array as JSON numbers
func (w *jsonWriter) writeUint32Array(elem element.Element) error {
	ulElem, ok := elem.(*element.UnsignedLong)
	if !ok {
		return nil
	}
	values, err := ulElem.GetValues()
	return writeNumberValues(w, elem, values, err, func(val uint32) error {
		w.buf.WriteString(strconv.FormatUint(uint64(val), 10))
		return nil
	})
}

// writeUint64Array writes a uint64 array (UV) as JSON numbers or strings
func (w *jsonWriter) writeUint64Array(elem element.Element) error {
	uvElem, ok := elem.(*element.UnsignedVeryLong)
	if !ok {
		return nil
	}
	values, err := uvElem.GetValues()
	return writeNumberValues(w, elem, values, err, func(val uint64) error {
		return w.writeNumberOrString(strconv.FormatUint(val, 10))
	})
}

// writeNumberValues writes a numeric array as `,"Value":[...]`, formatting each
// value with format. All numeric VRs share this skeleton; only the value
// formatting differs.
func writeNumberValues[T any](w *jsonWriter, elem element.Element, values []T, getErr error, format func(T) error) error {
	if getErr != nil {
		return fmt.Errorf("write %s value: %w", elem.Tag(), getErr)
	}
	if len(values) == 0 {
		return nil
	}
	w.buf.WriteString(`,"Value":[`)
	for index, value := range values {
		if index > 0 {
			w.buf.WriteString(",")
		}
		if err := format(value); err != nil {
			return err
		}
	}
	w.buf.WriteString("]")
	return nil
}

// writeNumericStringArray writes an IS or DS (numeric string) array
func (w *jsonWriter) writeNumericStringArray(elem element.Element, vrCode string) error {
	values, ok, err := elementStringValues(elem)
	if err != nil {
		return fmt.Errorf("write %s value: %w", elem.Tag(), err)
	}
	if !ok || len(values) == 0 {
		return nil
	}

	w.buf.WriteString(`,"Value":[`)
	for i, val := range values {
		if i > 0 {
			w.buf.WriteString(",")
		}
		if val == "" {
			w.buf.WriteString("null")
		} else {
			trimmed := strings.TrimSpace(val)
			// Normalize IS/DS into valid JSON number syntax only when a numeric
			// representation is requested (leading '+', ".5", "1." are legal
			// DICOM but not legal JSON numbers).
			if w.config.numberSerializationMode != AsString {
				trimmed = fixDecimalString(trimmed)
			}
			if err := w.writeNumberOrString(trimmed); err != nil {
				return fmt.Errorf("invalid %s value %q: %w", vrCode, val, err)
			}
		}
	}
	w.buf.WriteString("]")
	return nil
}

// writeNumberOrString writes a value as number or string based on configuration
func (w *jsonWriter) writeNumberOrString(val string) error {
	if w.config.numberSerializationMode == AsString {
		// Always write as string
		escaped, _ := json.Marshal(val)
		w.buf.Write(escaped)
		return nil
	}

	// Try to write as number
	switch w.config.numberSerializationMode {
	case AsNumber:
		if !isValidJSONNumber(val) {
			return fmt.Errorf("not a valid JSON number: %q", val)
		}
		w.buf.WriteString(val)
	case PreferablyAsNumber:
		// Try as number, fallback to string
		if isValidJSONNumber(val) {
			w.buf.WriteString(val)
		} else {
			escaped, _ := json.Marshal(val)
			w.buf.Write(escaped)
		}
	}
	return nil
}

// isValidJSONNumber checks if a string follows JSON number syntax (RFC 8259
// section 6): -?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?. Validating by hand
// avoids allocating a decoder per DICOM value.
func isValidJSONNumber(s string) bool {
	index := 0
	if index < len(s) && s[index] == '-' {
		index++
	}
	if index >= len(s) {
		return false
	}
	switch {
	case s[index] == '0':
		index++
	case s[index] >= '1' && s[index] <= '9':
		for index < len(s) && s[index] >= '0' && s[index] <= '9' {
			index++
		}
	default:
		return false
	}
	if index < len(s) && s[index] == '.' {
		index++
		start := index
		for index < len(s) && s[index] >= '0' && s[index] <= '9' {
			index++
		}
		if index == start {
			return false
		}
	}
	if index < len(s) && (s[index] == 'e' || s[index] == 'E') {
		index++
		if index < len(s) && (s[index] == '+' || s[index] == '-') {
			index++
		}
		start := index
		for index < len(s) && s[index] >= '0' && s[index] <= '9' {
			index++
		}
		if index == start {
			return false
		}
	}
	return index == len(s)
}

// fixDecimalString fixes a DICOM DS value to be a valid JSON number
func fixDecimalString(val string) string {
	val = strings.TrimSpace(val)
	val = strings.TrimRight(val, "\x00")

	if val == "" {
		return "0"
	}

	negative := false
	// Strip leading + or - sign
	switch val[0] {
	case '+':
		val = val[1:]
	case '-':
		negative = true
		val = val[1:]
	}

	// Strip leading zeros (except before decimal point)
	if len(val) > 1 && val[0] == '0' && val[1] != '.' {
		i := 0
		for i < len(val)-1 && val[i] == '0' && val[i+1] != '.' {
			i++
		}
		val = val[i:]
	}

	// JSON requires a leading digit before the decimal point and at least one
	// digit after it (apply before re-adding the sign).
	if strings.HasPrefix(val, ".") {
		val = "0" + val
	}
	val = strings.TrimSuffix(val, ".")

	// Re-add negative sign
	if negative {
		val = "-" + val
	}

	return val
}

// writeAttributeTag writes an AT (Attribute Tag) value
func (w *jsonWriter) writeAttributeTag(elem element.Element) error {
	if atElem, ok := elem.(*element.AttributeTag); ok {
		values, err := atElem.GetValues()
		if err != nil {
			return fmt.Errorf("write %s value: %w", elem.Tag(), err)
		}
		if len(values) == 0 {
			return nil
		}

		w.buf.WriteString(`,"Value":[`)
		for i, val := range values {
			if i > 0 {
				w.buf.WriteString(",")
			}
			if val == nil {
				w.buf.WriteString("null")
				continue
			}
			w.buf.WriteString(`"`)
			fmt.Fprintf(w.buf, "%08X", val.ToUint32())
			w.buf.WriteString(`"`)
		}
		w.buf.WriteString("]")
		return nil
	}

	values, ok, err := elementStringValues(elem)
	if err != nil {
		return fmt.Errorf("write %s value: %w", elem.Tag(), err)
	}
	if !ok || len(values) == 0 {
		return nil
	}

	w.buf.WriteString(`,"Value":[`)
	for i, val := range values {
		if i > 0 {
			w.buf.WriteString(",")
		}
		if val == "" {
			w.buf.WriteString("null")
		} else {
			// Parse tag and format as 8-character hex
			t, err := tag.Parse(val)
			if err != nil {
				w.buf.WriteString("null")
			} else {
				w.buf.WriteString(`"`)
				fmt.Fprintf(w.buf, "%08X", t.ToUint32())
				w.buf.WriteString(`"`)
			}
		}
	}
	w.buf.WriteString("]")
	return nil
}

// littleEndianBinary returns data normalized to little-endian, as DICOM JSON/XML
// binary values require. Word/float based "Other" VRs (OD, OF, OL, OV, OW) from a
// big-endian dataset are byte-swapped per value unit; OW is always exchanged in
// 16-bit words, including 24- and 32-bit samples, while little-endian values are
// returned unchanged.
//
// OB and UN are byte strings with no byte order semantics (PS3.5 6.2), so their
// bytes are emitted unchanged: PS3.18 F.2.7 defines InlineBinary as the base64
// encoding of the PS3.5-encoded Value Field, and reordering those bytes would
// corrupt them. The exception is native Pixel Data mislabeled OB with Bits
// Allocated > 8, which serializedVRCode writes as OW and which is normalized
// here as word-based data.
func littleEndianBinary(elem element.Element, data []byte, bitsAllocated uint16) []byte {
	effectiveCode := serializedVRCode(elem, bitsAllocated)
	if effectiveCode == vr.CodeOB || effectiveCode == vr.CodeUN {
		return data
	}
	order, known := element.NumericByteOrder(elem)
	if !known || order != binary.BigEndian {
		return data
	}
	unit := element.ByteSwapUnit(elem, bitsAllocated)
	if effectiveCode == vr.CodeOW {
		unit = vr.OW.ByteSwap()
	}
	if unit <= 1 || len(data) < unit {
		return data
	}
	out := append([]byte(nil), data...)
	for i := 0; i+unit <= len(out); i += unit {
		for j := 0; j < unit/2; j++ {
			out[i+j], out[i+unit-1-j] = out[i+unit-1-j], out[i+j]
		}
	}
	return out
}

// writeBulkDataURI writes a BulkDataURI reference.
func (w *jsonWriter) writeBulkDataURI(uri string) error {
	w.buf.WriteString(`,"BulkDataURI":`)
	encoded, err := json.Marshal(uri)
	if err != nil {
		return fmt.Errorf("failed to encode BulkDataURI: %w", err)
	}
	w.buf.Write(encoded)
	return nil
}

// writeOther writes binary data (OB, OW, etc.) as InlineBinary (Base64) or BulkDataURI
func (w *jsonWriter) writeOther(elem element.Element) error {
	// Encapsulated Pixel Data has no single value buffer: its Value Field is the
	// PS3.5 A.4 Item stream (Basic Offset Table item followed by fragment
	// items), which PS3.18 F.2.7 defines as the InlineBinary value.
	if sequence, ok := fragmentSequenceOf(elem); ok {
		return w.writeEncapsulatedInlineBinary(sequence, elem)
	}

	// BulkDataURI buffers are intercepted by writeValueByVR before this point,
	// so anything reaching here is written as InlineBinary (Base64).
	data, err := readBufferData(elem.Buffer())
	if err != nil {
		return fmt.Errorf("write %s value: %w", elem.Tag(), err)
	}
	data = littleEndianBinary(elem, data, w.bitsAllocated)
	return w.writeInlineBinary(data)
}

// writeEncapsulatedInlineBinary streams an encapsulated Value Field as the
// InlineBinary member, so a large Pixel Data value is never materialized twice.
func (w *jsonWriter) writeEncapsulatedInlineBinary(sequence *element.FragmentSequence, elem element.Element) error {
	length, err := encapsulatedValueLength(sequence, w.hasExtendedOffsetTable)
	if err != nil {
		return fmt.Errorf("write %s value: %w", elem.Tag(), err)
	}
	// Reserve the base64 expansion once instead of letting the buffer grow
	// geometrically while a large Pixel Data value streams through it.
	w.buf.Grow(base64.StdEncoding.EncodedLen(length))
	w.buf.WriteString(`,"InlineBinary":"`)
	encoder := base64.NewEncoder(base64.StdEncoding, w.buf)
	if err := writeEncapsulatedInlineBinary(encoder, sequence, w.hasExtendedOffsetTable); err != nil {
		return fmt.Errorf("write %s value: %w", elem.Tag(), err)
	}
	if err := encoder.Close(); err != nil {
		return fmt.Errorf("encode %s value: %w", elem.Tag(), err)
	}
	w.buf.WriteString(`"`)
	return nil
}

// writeInlineBinary streams base64-encoded bytes as the InlineBinary member.
func (w *jsonWriter) writeInlineBinary(data []byte) error {
	if len(data) == 0 {
		return nil
	}
	w.buf.Grow(base64.StdEncoding.EncodedLen(len(data)))
	w.buf.WriteString(`,"InlineBinary":"`)
	encoder := base64.NewEncoder(base64.StdEncoding, w.buf)
	if _, err := encoder.Write(data); err != nil {
		return err
	}
	if err := encoder.Close(); err != nil {
		return err
	}
	w.buf.WriteString(`"`)
	return nil
}

// writePersonName writes a PN (Person Name) value
func (w *jsonWriter) writePersonName(elem element.Element) error {
	values, ok, err := elementStringValues(elem)
	if err != nil {
		return fmt.Errorf("write %s value: %w", elem.Tag(), err)
	}
	if !ok || len(values) == 0 {
		return nil
	}

	w.buf.WriteString(`,"Value":[`)
	for i, val := range values {
		if i > 0 {
			w.buf.WriteString(",")
		}
		if val == "" {
			w.buf.WriteString("null")
		} else {
			w.writePersonNameValue(val)
		}
	}
	w.buf.WriteString("]")
	return nil
}

// writePersonNameValue writes a single PersonName value as an object
func (w *jsonWriter) writePersonNameValue(val string) {
	// Split by '=' into component groups: Alphabetic, Ideographic, Phonetic
	groups := strings.Split(val, string(personNameComponentGroupDelimiter))

	w.buf.WriteString("{")
	first := true
	for i, group := range groups {
		if i >= len(personNameComponentGroupNames) {
			break
		}
		// Skip empty groups
		if strings.TrimSpace(group) == "" {
			continue
		}

		if !first {
			w.buf.WriteString(",")
		}
		first = false

		w.buf.WriteString(`"`)
		w.buf.WriteString(personNameComponentGroupNames[i])
		w.buf.WriteString(`":`)
		escaped, _ := json.Marshal(group)
		w.buf.Write(escaped)
	}
	w.buf.WriteString("}")
}

// writeSequence writes a SQ (Sequence) value
func (w *jsonWriter) writeSequence(elem element.Element) error {
	seq, ok := elem.(*dataset.Sequence)
	if !ok {
		return nil
	}

	items := seq.GetItems()
	if len(items) == 0 {
		return nil
	}

	w.buf.WriteString(`,"Value":[`)
	for i, item := range items {
		if i > 0 {
			w.buf.WriteString(",")
		}
		if err := w.writeDatasetAt(item, false); err != nil {
			return err
		}
	}
	w.buf.WriteString("]")
	return nil
}
