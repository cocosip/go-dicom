// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

// Package anonymizer provides DICOM anonymizer.
package anonymizer

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cocosip/go-dicom/pkg/dicom/dataset"
	"github.com/cocosip/go-dicom/pkg/dicom/element"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/dicom/uid"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
)

// SecurityProfileOptions represents profile options as described in DICOM PS 3.15
// See: http://dicom.nema.org/medical/dicom/current/output/chtml/part15/PS3.15.html
type SecurityProfileOptions int

const (
	// BasicProfile - Basic profile options
	BasicProfile SecurityProfileOptions = 1 << iota
	// RetainSafePrivate - Retain private tags with safe VRs
	RetainSafePrivate
	// RetainUIDs - Retain UIDs
	RetainUIDs
	// RetainDeviceIdent - Retain device identifiers
	RetainDeviceIdent
	// RetainInstitutionIdent - Retain institution identifiers
	RetainInstitutionIdent
	// RetainPatientChars - Retain patient characters
	RetainPatientChars
	// RetainLongFullDates - Retain long full dates
	RetainLongFullDates
	// RetainLongModifDates - Retain long modification dates
	RetainLongModifDates
	// CleanDesc - Clean descriptions
	CleanDesc
	// CleanStructdCont - Clean structured content
	CleanStructdCont
	// CleanGraph - Clean graphs
	CleanGraph
)

// SecurityProfileAction represents profile actions per tag as described in DICOM PS 3.15
type SecurityProfileAction byte

const (
	// ActionD - Replace with a non-zero length value that may be a dummy value and consistent with the VR
	ActionD SecurityProfileAction = 1 << iota
	// ActionZ - Replace with a zero length value, or a non-zero length value that may be a dummy value and consistent with the VR
	ActionZ
	// ActionX - Remove
	ActionX
	// ActionK - Keep (unchanged for non-sequence attributes, cleaned for sequences)
	ActionK
	// ActionC - Clean, that is replace with values of similar meaning known not to contain identifying information and consistent with the VR
	ActionC
	// ActionU - Replace with a non-zero length UID that is internally consistent within a set of Instances
	ActionU
)

// String returns the string representation of the action
func (a SecurityProfileAction) String() string {
	switch a {
	case ActionD:
		return "D"
	case ActionZ:
		return "Z"
	case ActionX:
		return "X"
	case ActionK:
		return "K"
	case ActionC:
		return "C"
	case ActionU:
		return "U"
	default:
		return "Unknown"
	}
}

// SecurityProfile represents a mapping from tag patterns to anonymization actions
type SecurityProfile struct {
	// rules holds the wildcard patterns only; exact tag rows are indexed in
	// exactRules so a lookup does not scan every row of the default profile.
	rules          []profileRule
	exactRules     map[uint32]exactRule
	exactActions   map[uint32]SecurityProfileAction // resolved exactRules, nil until built
	exactOverrides map[uint32]SecurityProfileAction
	options        SecurityProfileOptions
	nextOrder      int
	PatientName    string // Optional replacement patient name
	PatientID      string // Optional replacement patient ID

	// immutable marks a profile whose rule maps are shared with the cached
	// Basic Profile. The first mutation detaches them so anonymizers created
	// with NewAnonymizer(nil) stay independent without re-parsing the profile.
	immutable bool
}

// prepareMutation detaches a profile from the cached Basic Profile before it is
// modified, so a custom rule added through one Anonymizer cannot leak into
// another (or into the protected-attribute check).
func (sp *SecurityProfile) prepareMutation() {
	if !sp.immutable {
		return
	}
	sp.immutable = false
	sp.rules = append([]profileRule(nil), sp.rules...)
	sp.exactRules = cloneMap(sp.exactRules)
	sp.exactActions = cloneMap(sp.exactActions)
	sp.exactOverrides = cloneMap(sp.exactOverrides)
}

func cloneMap[K comparable, V any](m map[K]V) map[K]V {
	if m == nil {
		return nil
	}
	cloned := make(map[K]V, len(m))
	for key, value := range m {
		cloned[key] = value
	}
	return cloned
}

// mutableCopy returns an independent profile that keeps sharing the cached rule
// tables until it is modified, so creating the default Anonymizer stays cheap.
func (sp *SecurityProfile) mutableCopy() *SecurityProfile {
	if sp == nil {
		return nil
	}
	cloned := *sp
	cloned.immutable = true
	return &cloned
}

type profileRule struct {
	pattern *regexp.Regexp
	action  SecurityProfileAction
	order   int // insertion order, so an earlier rule still wins
}

type exactRule struct {
	action SecurityProfileAction
	order  int
}

// NewSecurityProfile creates a new security profile with the specified options
func NewSecurityProfile(options SecurityProfileOptions) *SecurityProfile {
	profile := &SecurityProfile{
		rules:   make([]profileRule, 0),
		options: options,
	}
	profile.loadDefaultProfile(options)
	return profile
}

// AddRule adds a custom rule to the profile
// The pattern is case-insensitive. Exact tag patterns such as "0010,0010" are
// stored in a tag index; only wildcard patterns are compiled into regexes.
func (sp *SecurityProfile) AddRule(pattern string, action SecurityProfileAction) error {
	sp.prepareMutation()
	order := sp.nextOrder
	sp.nextOrder++
	if key, ok := exactTagKey(pattern); ok {
		if sp.exactRules == nil {
			sp.exactRules = make(map[uint32]exactRule)
		}
		// Preserve insertion-order precedence: an earlier rule wins.
		if _, exists := sp.exactRules[key]; !exists {
			exact := exactRule{action: action, order: order}
			sp.exactRules[key] = exact
			if sp.exactActions != nil {
				// The rule was added after the resolved index was built and it
				// has the latest order, so only its own entry can change.
				sp.exactActions[key] = sp.resolveExactAction(key, exact)
			}
		}
		return nil
	}
	re, err := regexp.Compile("(?i)" + pattern)
	if err != nil {
		return fmt.Errorf("invalid pattern %q: %w", pattern, err)
	}
	// A wildcard added after the resolved index was built is the latest rule,
	// so it cannot win against any exact row already indexed above.
	sp.rules = append(sp.rules, profileRule{
		pattern: re,
		action:  action,
		order:   order,
	})
	return nil
}

// rebuildExactActions resolves the effective action of every exact tag once,
// applying the same precedence as FindAction: of the exact row and the first
// matching wildcard row, the earlier one wins. The resulting map is read-only;
// FindAction never mutates it.
func (sp *SecurityProfile) rebuildExactActions() {
	if len(sp.exactRules) == 0 {
		sp.exactActions = nil
		return
	}
	actions := make(map[uint32]SecurityProfileAction, len(sp.exactRules))
	for key, exact := range sp.exactRules {
		actions[key] = sp.resolveExactAction(key, exact)
	}
	sp.exactActions = actions
}

// resolveExactAction returns the action FindAction must report for an exact tag.
func (sp *SecurityProfile) resolveExactAction(key uint32, exact exactRule) SecurityProfileAction {
	if len(sp.rules) == 0 {
		return exact.action
	}
	var tagString [len("GGGG,EEEE")]byte
	formatTagKey(tagString[:], key)
	for _, rule := range sp.rules {
		if rule.pattern.Match(tagString[:]) {
			if exact.order < rule.order {
				return exact.action
			}
			return rule.action
		}
	}
	return exact.action
}

// formatTagKey writes "gggg,eeee" for a tag key into buf. The format matches
// tag.Tag.String() without the parentheses.
func formatTagKey(buf []byte, key uint32) {
	const hexDigits = "0123456789abcdef"
	buf[4] = ','
	for i := 0; i < 4; i++ {
		shift := uint(12 - 4*i)
		buf[i] = hexDigits[(key>>(16+shift))&0xF]
		buf[5+i] = hexDigits[(key>>shift)&0xF]
	}
}

// exactTagKey reports whether pattern is a literal "GGGG,EEEE" tag row and
// returns it as a tag key. Wildcard rows contain regex metacharacters and are
// not literal tags.
func exactTagKey(pattern string) (uint32, bool) {
	if len(pattern) != 9 || pattern[4] != ',' {
		return 0, false
	}
	group, err := strconv.ParseUint(pattern[:4], 16, 16)
	if err != nil {
		return 0, false
	}
	elem, err := strconv.ParseUint(pattern[5:], 16, 16)
	if err != nil {
		return 0, false
	}
	return uint32(group)<<16 | uint32(elem), true
}

// OverrideAction applies action to an exact tag before all profile rules.
//
// ActionK retains the original value and can preserve identifiers that make
// datasets linkable, so callers must explicitly authorize its use.
func (sp *SecurityProfile) OverrideAction(t *tag.Tag, action SecurityProfileAction) {
	sp.prepareMutation()
	if sp.exactOverrides == nil {
		sp.exactOverrides = make(map[uint32]SecurityProfileAction)
	}
	sp.exactOverrides[t.ToUint32()] = action
}

func (sp *SecurityProfile) exactOverrideAction(t *tag.Tag) (SecurityProfileAction, bool) {
	if sp == nil || sp.exactOverrides == nil {
		return 0, false
	}
	action, ok := sp.exactOverrides[t.ToUint32()]
	return action, ok
}

// exactRuleAction returns the action of an exact-tag profile row.
func (sp *SecurityProfile) exactRuleAction(t *tag.Tag) (SecurityProfileAction, bool) {
	if sp == nil {
		return 0, false
	}
	rule, ok := sp.exactRules[t.ToUint32()]
	return rule.action, ok
}

// FindAction finds the action for a given tag. Overrides are checked first,
// then the precomputed exact-tag index, and only tags without an exact row
// require a regex match. FindAction only reads the profile, so a loaded profile
// can be shared by concurrent anonymizers.
func (sp *SecurityProfile) FindAction(t *tag.Tag) (SecurityProfileAction, bool) {
	if sp == nil {
		return 0, false
	}
	key := t.ToUint32()
	if action, ok := sp.exactOverrides[key]; ok {
		return action, true
	}
	// A private tag with a private creator includes the creator in its string
	// form, which the resolved index cannot hold, so such tags keep the
	// original string-based resolution.
	if sp.exactActions != nil && t.PrivateCreator() == nil {
		if action, ok := sp.exactActions[key]; ok {
			return action, true
		}
	}
	exact, hasExact := sp.exactRules[key]
	if len(sp.rules) == 0 {
		return exact.action, hasExact
	}

	tagStr := t.String() // Format: (GGGG,EEEE)
	// Remove parentheses for matching
	tagStr = tagStr[1 : len(tagStr)-1] // "GGGG,EEEE"

	for _, rule := range sp.rules {
		if rule.pattern.MatchString(tagStr) {
			// Rules keep insertion order, so an earlier exact row still wins
			// over a wildcard row added later.
			if hasExact && exact.order < rule.order {
				return exact.action, true
			}
			return rule.action, true
		}
	}
	return exact.action, hasExact
}

// Anonymizer performs anonymization actions on DICOM datasets
type Anonymizer struct {
	Profile      *SecurityProfile
	ReplacedUIDs map[string]string // Context for UID replacement consistency

	// dateOffsetDays shifts retained dates by a constant so longitudinal
	// relationships are preserved (PS3.15 E.3.6). Zero means no shifting.
	dateOffsetDays int
	// retainFullDates keeps original dates verbatim (Retain Long Full Dates).
	retainFullDates bool
	// dateMarker is written to (0028,0303) when date retention is active.
	dateMarker string
}

// NewAnonymizer creates a new Anonymizer with the specified profile.
// If profile is nil, uses an independent view of the default BasicProfile that
// can be modified without affecting other anonymizers.
func NewAnonymizer(profile *SecurityProfile) *Anonymizer {
	if profile == nil {
		profile = basicSecurityProfile().mutableCopy()
	}
	a := &Anonymizer{
		Profile:      profile,
		ReplacedUIDs: make(map[string]string),
	}
	switch {
	case profile.options&RetainLongModifDates != 0:
		// Shift dates by a fixed, deterministic offset and mark them MODIFIED.
		a.dateOffsetDays = -10000
		a.dateMarker = "MODIFIED"
	case profile.options&RetainLongFullDates != 0:
		// Keep dates verbatim and mark them UNMODIFIED.
		a.retainFullDates = true
		a.dateMarker = "UNMODIFIED"
	}
	return a
}

// AnonymizeInPlace anonymizes a dataset without cloning
func (a *Anonymizer) AnonymizeInPlace(ds *dataset.Dataset) error {
	state := &anonymizationState{retained: make(map[uint32]*tag.Tag)}
	return a.anonymizeInPlace(ds, true, state)
}

// anonymizationState collects the attributes whose original value was retained
// during one anonymization run. PS3.3 C.7.1.1 allows Patient Identity Removed
// (0012,0062) to be YES only when no such attribute remains.
type anonymizationState struct {
	retained map[uint32]*tag.Tag
}

func (s *anonymizationState) retain(t *tag.Tag) {
	if s == nil || t == nil {
		return
	}
	s.retained[t.ToUint32()] = t
}

// basicProfileOnce initializes the Basic Profile-only rule set shared by the
// retention check and by NewAnonymizer(nil). The cached profile is never
// mutated: NewAnonymizer takes a copy-on-write view, and the first AddRule,
// OverrideAction or LoadFromReader on that view detaches its maps. This keeps
// creating the default anonymizer cheap without sharing mutable state.
var (
	basicProfileOnce sync.Once
	basicProfile     *SecurityProfile
)

func basicSecurityProfile() *SecurityProfile {
	basicProfileOnce.Do(func() {
		basicProfile = NewSecurityProfile(BasicProfile)
	})
	return basicProfile
}

// isBasicProtected reports whether the Basic Application Level Confidentiality
// Profile removes, dummies, or cleans the attribute (X, Z, D, or C). An
// attribute retained with that meaning leaves identity data in the output.
// UID replacement (U) is not counted: the Retain UIDs Option explicitly allows
// keeping internally consistent UIDs while still claiming de-identification.
func isBasicProtected(t *tag.Tag) bool {
	action, ok := basicSecurityProfile().FindAction(t)
	if !ok {
		return false
	}
	switch action {
	case ActionX, ActionZ, ActionD, ActionC:
		return true
	default:
		return false
	}
}

// retainsProtectedValue reports whether the element keeps a value that the
// Basic profile would have removed, dummied, or cleaned.
func (a *Anonymizer) retainsProtectedValue(elem element.Element, action SecurityProfileAction, hasAction bool) bool {
	t := elem.Tag()
	if a.hasConfiguredReplacement(t) {
		return false
	}
	if !hasAction {
		// Profiles that omit the Basic rows (for example NewMinimalProfile or
		// NewSecurityProfile(0)) leave protected attributes untouched.
		return isBasicProtected(t)
	}
	if action == ActionK {
		if _, overridden := a.Profile.exactOverrideAction(t); overridden {
			// An explicit retain decision always counts as retained identity.
			return true
		}
		return isBasicProtected(t)
	}
	// Full dates are kept verbatim even under a cleaning action.
	if action == ActionC && a.retainFullDates {
		switch elem.ValueRepresentation().Code() {
		case vr.CodeDA, vr.CodeDT:
			return true
		}
	}
	return false
}

func (a *Anonymizer) anonymizeInPlace(ds *dataset.Dataset, topLevel bool, state *anonymizationState) error {
	var toRemove []element.Element
	var patientNameElement element.Element
	var patientIDElement element.Element

	for _, elem := range ds.Elements() {
		if elem.Tag().Equals(tag.PatientName) && a.Profile.PatientName != "" {
			patientNameElement = elem
		}
		if elem.Tag().Equals(tag.PatientID) && a.Profile.PatientID != "" {
			patientIDElement = elem
		}

		action, hasAction := a.resolveAction(elem.Tag(), elem)
		if a.retainsProtectedValue(elem, action, hasAction) {
			state.retain(elem.Tag())
		}

		skipAction, err := a.anonymizeSequence(elem, hasAction, action, state)
		if err != nil {
			return err
		}
		if skipAction {
			continue
		}

		// Apply action if found
		if hasAction {
			if err := a.applyAction(ds, elem, action); err != nil {
				return err
			}
			if action == ActionX {
				toRemove = append(toRemove, elem)
			}
		}
	}

	// Remove marked elements first, so patient name/id replacements
	// below are not immediately deleted when the profile uses ActionX.
	for _, elem := range toRemove {
		ds.Remove(elem.Tag())
	}

	if topLevel {
		a.applyTopLevelTransforms(ds)
	}

	// Re-add configured replacements only when the source attribute existed.
	if patientNameElement != nil {
		if err := a.replaceString(ds, patientNameElement, a.Profile.PatientName); err != nil {
			return fmt.Errorf("failed to replace patient name: %w", err)
		}
	}
	if patientIDElement != nil {
		if err := a.replaceString(ds, patientIDElement, a.Profile.PatientID); err != nil {
			return fmt.Errorf("failed to replace patient ID: %w", err)
		}
	}

	if topLevel {
		return addDeidentificationDeclaration(ds, state)
	}

	return nil
}

func (a *Anonymizer) anonymizeSequence(elem element.Element, hasAction bool, action SecurityProfileAction, state *anonymizationState) (bool, error) {
	seq, ok := elem.(*dataset.Sequence)
	if !ok {
		return false, nil
	}
	// PS3.15 E.3.4 / Table E.1-1: the Content Sequence and the equivalent
	// structured content sequences are cleaned recursively instead of being
	// deleted, so the report structure survives de-identification.
	if hasAction && (action == ActionC || action == ActionD) && isStructuredContentSequence(elem.Tag()) {
		return true, a.cleanStructuredContent(seq, action == ActionD, state)
	}
	if hasAction && action != ActionK && action != ActionC && action != ActionD && action != ActionU {
		return false, nil
	}
	for i := 0; i < seq.Count(); i++ {
		if err := a.anonymizeInPlace(seq.GetItem(i), false, state); err != nil {
			return false, err
		}
	}
	return hasAction && action != ActionK, nil
}

func addDeidentificationDeclaration(ds *dataset.Dataset, state *anonymizationState) error {
	// PS3.15 E.1.1 item 6: Patient Identity Removed shall be set to YES for a
	// de-identifier, whether or not an Option authorized retaining an attribute;
	// what was retained is described by De-identification Method instead.
	methods := []string{"go-dicom profile-based de-identification"}
	retained := make([]string, 0, len(state.retained))
	for _, retainedTag := range state.retained {
		retained = append(retained, retainedTag.String())
	}
	sort.Strings(retained)
	for _, retainedTag := range retained {
		methods = append(methods, "go-dicom retained attribute: "+retainedTag)
	}
	if err := ds.AddOrUpdate(element.NewString(tag.PatientIdentityRemoved, vr.CS, []string{"YES"})); err != nil {
		return fmt.Errorf("failed to set Patient Identity Removed: %w", err)
	}
	if err := ds.AddOrUpdate(element.NewString(tag.DeidentificationMethod, vr.LO, methods)); err != nil {
		return fmt.Errorf("failed to set De-identification Method: %w", err)
	}
	return nil
}

func (a *Anonymizer) hasConfiguredReplacement(t *tag.Tag) bool {
	return t.Equals(tag.PatientName) && a.Profile.PatientName != "" ||
		t.Equals(tag.PatientID) && a.Profile.PatientID != ""
}

// Anonymize clones and anonymizes a dataset
func (a *Anonymizer) Anonymize(ds *dataset.Dataset) (*dataset.Dataset, error) {
	clone, err := ds.DeepCloneChecked()
	if err != nil {
		return nil, fmt.Errorf("clone dataset for anonymization: %w", err)
	}
	if err := a.AnonymizeInPlace(clone); err != nil {
		return nil, err
	}
	return clone, nil
}

// AnonymizeFileInPlace anonymizes a main Data Set and returns newly generated
// File Meta Information. The source metadata is used only as a transfer syntax
// fallback; optional AE titles, private information, and implementation
// identifiers are deliberately not copied.
func (a *Anonymizer) AnonymizeFileInPlace(ds *dataset.Dataset, source *dataset.FileMetaInformation) (*dataset.FileMetaInformation, error) {
	if ds == nil {
		return nil, fmt.Errorf("dataset is nil")
	}

	ts := ds.InternalTransferSyntax()
	if ts == nil && source != nil {
		if sourceTS, ok := source.TransferSyntax(); ok {
			ts = sourceTS
		}
	}
	if ts == nil {
		ts = transfer.ExplicitVRLittleEndian
	}
	if ds.InternalTransferSyntax() == nil {
		ds.SetInternalTransferSyntax(ts)
	}

	if err := a.AnonymizeInPlace(ds); err != nil {
		return nil, err
	}

	sopClassUID, ok := ds.GetString(tag.SOPClassUID)
	if !ok || sopClassUID == "" {
		return nil, fmt.Errorf("dataset is missing SOPClassUID")
	}
	sopInstanceUID, ok := ds.GetString(tag.SOPInstanceUID)
	if !ok || sopInstanceUID == "" {
		return nil, fmt.Errorf("dataset is missing SOPInstanceUID")
	}

	fresh := dataset.NewDefaultFileMetaInformation()
	if err := fresh.SetMediaStorageSOPClassUID(sopClassUID); err != nil {
		return nil, fmt.Errorf("set Media Storage SOP Class UID: %w", err)
	}
	if err := fresh.SetMediaStorageSOPInstanceUID(sopInstanceUID); err != nil {
		return nil, fmt.Errorf("set Media Storage SOP Instance UID: %w", err)
	}
	if err := fresh.SetTransferSyntax(ts); err != nil {
		return nil, fmt.Errorf("set Transfer Syntax UID: %w", err)
	}
	return fresh, nil
}

// applyAction applies the specified action to an element
func (a *Anonymizer) applyAction(ds *dataset.Dataset, elem element.Element, action SecurityProfileAction) error {
	vrValue := elem.ValueRepresentation()

	// PS3.15 E.3.6: when long dates are retained, do not replace them with a
	// dummy value. Full dates are kept verbatim; modified dates are shifted.
	if action == ActionC {
		switch vrValue.Code() {
		case vr.CodeDA, vr.CodeDT:
			if a.retainFullDates {
				return nil
			}
			if a.dateOffsetDays != 0 {
				if vrValue.Code() == vr.CodeDA {
					return a.shiftDateValue(ds, elem)
				}
				return a.shiftDateTimeValue(ds, elem)
			}
		}
	}

	switch action {
	case ActionU, ActionC, ActionD:
		if vrValue.Code() == vr.CodeUI {
			return a.replaceUID(ds, elem)
		} else if vrValue.IsString() {
			return a.replaceString(ds, elem, dummyStringValue(vrValue))
		}
		return a.blankItem(ds, elem, true)
	case ActionK:
		// Keep - do nothing
	case ActionX:
		// Remove - will be handled by caller
	case ActionZ:
		return a.blankItem(ds, elem, false)
	default:
		return fmt.Errorf("unknown action %v", action)
	}

	return nil
}

// resolveAction combines the profile rule with the RetainSafePrivate option.
func (a *Anonymizer) resolveAction(t *tag.Tag, elem element.Element) (SecurityProfileAction, bool) {
	// An explicit caller override is documented to precede all profile rules,
	// including the private-tag handling below.
	if action, ok := a.Profile.exactOverrideAction(t); ok {
		return action, true
	}
	// PS3.15 E.3.10 Retain Safe Private: keep the Private Creator and private
	// attributes whose VR is numeric/binary (cannot carry free-text identity).
	// Textual private attributes are removed. A full 0008,0300/0008,0303 SAFE
	// list is not available, so this is a conservative, documented restriction.
	// An exact profile row is more specific than this VR-based rule and wins.
	if a.Profile.options&RetainSafePrivate != 0 && isPrivateTag(t) {
		if action, ok := a.Profile.exactRuleAction(t); ok {
			return action, true
		}
		if isPrivateCreatorTag(t) || isSafePrivateVR(elem.ValueRepresentation()) {
			return ActionK, true
		}
		return ActionX, true
	}
	return a.Profile.FindAction(t)
}

// isSafePrivateVR reports whether a private attribute's VR is one that cannot
// hold free text or opaque data identifying a patient. Binary and unknown VRs
// are excluded: an OB/OW/UN value can embed an XML, PDF, or free-text dump.
// PS3.15 E.3.10 requires the (0008,0303) SAFE characteristic for such data;
// without it, VR alone is not evidence of safety.
func isSafePrivateVR(v *vr.VR) bool {
	switch v.Code() {
	case vr.CodeUS, vr.CodeSS, vr.CodeUL, vr.CodeSL, vr.CodeFL, vr.CodeFD,
		vr.CodeSV, vr.CodeUV, vr.CodeAT:
		return true
	}
	return false
}

// applyTopLevelTransforms performs dataset-level clean-up required by PS3.15
// E.1.1 (Group 0004 removal) and E.3.6 (temporal modification marker).
func (a *Anonymizer) applyTopLevelTransforms(ds *dataset.Dataset) {
	// DICOMDIR is identified by its Directory Record Sequence; its SOP Class
	// lives in the File Meta Information, which is not part of this dataset.
	if !ds.Contains(tag.DirectoryRecordSequence) {
		sopClass, _ := ds.GetString(tag.SOPClassUID)
		if sopClass != uid.MediaStorageDirectoryStorage.UID() {
			var group4 []*tag.Tag
			for _, elem := range ds.Elements() {
				if elem.Tag().Group() == 0x0004 {
					group4 = append(group4, elem.Tag())
				}
			}
			for _, t := range group4 {
				ds.Remove(t)
			}
		}
	}
	if a.dateMarker != "" {
		_ = ds.AddOrUpdate(element.NewString(tag.LongitudinalTemporalInformationModified, vr.CS, []string{a.dateMarker}))
	}
}

// isPrivateTag reports whether the tag belongs to a private group.
//
// This delegates to tag.IsPrivate so the anonymizer agrees with the rest of the
// library about the command groups (0001,0003,0005,0007), which are odd but not
// private data elements.
func isPrivateTag(t *tag.Tag) bool {
	return t.IsPrivate()
}

// isPrivateCreatorTag reports whether the tag is a Private Creator element
// (gggg,0010-00FF) that declares a private block.
func isPrivateCreatorTag(t *tag.Tag) bool {
	return isPrivateTag(t) && t.Element() >= 0x0010 && t.Element() <= 0x00FF
}

// maxDateShiftDays bounds date shifts before AddDate to prevent overflow and
// out-of-range years.
const maxDateShiftDays = 4_000_000

// shiftDateValue shifts DA values by the configured offset (PS3.15 E.3.6).
// Multi-valued DA attributes are shifted value by value so VM is preserved; an
// invalid or out-of-range component uses the dummy replacement value.
func (a *Anonymizer) shiftDateValue(ds *dataset.Dataset, elem element.Element) error {
	values, ok := ds.GetStrings(elem.Tag())
	if !ok || len(values) == 0 {
		return nil
	}
	dummy := dummyStringValue(vr.DA)
	shifted := make([]string, 0, len(values))
	changed := false
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			shifted = append(shifted, "")
			continue
		}
		result, ok := shiftDAValue(value, a.dateOffsetDays)
		if !ok {
			result = dummy
		}
		shifted = append(shifted, result)
		changed = true
	}
	if !changed {
		return nil
	}
	return ds.AddOrUpdate(element.NewString(elem.Tag(), vr.DA, shifted))
}

// shiftDateTimeValue shifts DT values by the configured offset, preserving each
// value's original precision, fractional seconds, and timezone (PS3.5 §6.2).
// Multi-valued DT attributes are shifted value by value so VM is preserved; an
// invalid or out-of-range component uses the dummy replacement value.
func (a *Anonymizer) shiftDateTimeValue(ds *dataset.Dataset, elem element.Element) error {
	values, ok := ds.GetStrings(elem.Tag())
	if !ok || len(values) == 0 {
		return nil
	}
	dummy := dummyStringValue(vr.DT)
	shifted := make([]string, 0, len(values))
	changed := false
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			shifted = append(shifted, "")
			continue
		}
		result, ok := shiftDTValue(value, a.dateOffsetDays)
		if !ok {
			result = dummy
		}
		shifted = append(shifted, result)
		changed = true
	}
	if !changed {
		return nil
	}
	return ds.AddOrUpdate(element.NewString(elem.Tag(), vr.DT, shifted))
}

// shiftDAValue shifts a single DA value by offsetDays. It rejects invalid dates
// and any result whose year falls outside the four-digit DA range.
func shiftDAValue(value string, offsetDays int) (string, bool) {
	if offsetDays < -maxDateShiftDays || offsetDays > maxDateShiftDays {
		return "", false
	}
	t, err := time.Parse("20060102", value)
	if err != nil {
		return "", false
	}
	shifted := t.AddDate(0, 0, offsetDays)
	if shifted.Year() < 0 || shifted.Year() > 9999 {
		return "", false
	}
	return shifted.Format("20060102"), true
}

// shiftDTValue shifts the date part of a single DT value, preserving time,
// fractional seconds, UTC offset, and input precision.
//
// Time and calendar fields come from vr.ValidateDT, while the offset is checked
// separately because ValidateDT also accepts query ranges. Reduced-precision
// YYYY and YYYYMM values anchor on the first day of the period.
func shiftDTValue(value string, offsetDays int) (string, bool) {
	// Bound the shift before AddDate to prevent overflow and invalid years.
	if offsetDays < -maxDateShiftDays || offsetDays > maxDateShiftDays {
		return "", false
	}

	// A sign is valid only as the start of a four-digit UTC offset suffix.
	main, offset := value, ""
	if i := strings.IndexAny(value, "+-"); i >= 0 {
		if i != len(value)-5 {
			return "", false
		}
		main, offset = value[:i], value[i:]
	}
	// ValidateDT trims trailing spaces, so reject whitespace explicitly.
	if len(main) < 4 || strings.TrimSpace(main) != main {
		return "", false
	}
	if err := vr.ValidateDT(main); err != nil {
		return "", false
	}
	if offset != "" && !validDTOffset(offset) {
		return "", false
	}

	precision := min(8, len(main))
	layout := "20060102"[:precision]
	t, err := time.Parse(layout, main[:precision])
	if err != nil {
		return "", false
	}
	shifted := t.AddDate(0, 0, offsetDays)
	if shifted.Year() < 0 || shifted.Year() > 9999 {
		return "", false
	}
	return shifted.Format(layout) + main[precision:] + offset, true
}

// validDTOffset checks a DT UTC offset suffix against PS3.5 Table 6.2-1.
func validDTOffset(offset string) bool {
	if len(offset) != 5 || (offset[0] != '+' && offset[0] != '-') {
		return false
	}
	for i := 1; i < len(offset); i++ {
		if offset[i] < '0' || offset[i] > '9' {
			return false
		}
	}
	if offset == "-0000" {
		return false
	}
	hours := int(offset[1]-'0')*10 + int(offset[2]-'0')
	minutes := int(offset[3]-'0')*10 + int(offset[4]-'0')
	if minutes > 59 {
		return false
	}
	if offset[0] == '+' {
		return hours < 14 || (hours == 14 && minutes == 0)
	}
	return hours < 12 || (hours == 12 && minutes == 0)
}

// replaceUID replaces a UID element with new anonymized UIDs. PS3.15 Table
// E.1-1a applies the "U" action value by value, so multi-valued UI attributes
// keep their cardinality.
func (a *Anonymizer) replaceUID(ds *dataset.Dataset, elem element.Element) error {
	values, ok := ds.GetStrings(elem.Tag())
	if !ok || len(values) == 0 {
		return nil // No need to replace empty values
	}

	replaced := make([]string, 0, len(values))
	changed := false
	for _, oldUID := range values {
		oldUID = strings.TrimSpace(oldUID)
		if oldUID == "" {
			replaced = append(replaced, "")
			continue
		}
		newUID, exists := a.ReplacedUIDs[oldUID]
		if !exists {
			newUID = uid.GenerateDerivedFromUUID().UID()
			a.ReplacedUIDs[oldUID] = newUID
		}
		replaced = append(replaced, newUID)
		changed = true
	}
	if !changed {
		return nil
	}

	// Replace in dataset
	if err := ds.AddOrUpdate(element.NewString(elem.Tag(), vr.UI, replaced)); err != nil {
		return fmt.Errorf("failed to update UID element: %w", err)
	}
	return nil
}

// replaceString replaces a string element with a new value
func (a *Anonymizer) replaceString(ds *dataset.Dataset, elem element.Element, newValue string) error {
	return ds.AddOrUpdate(element.NewString(elem.Tag(), elem.ValueRepresentation(), []string{newValue}))
}

// blankItem blanks an item to a value suitable for the element type
func (a *Anonymizer) blankItem(ds *dataset.Dataset, elem element.Element, nonZeroLength bool) error {
	t := elem.Tag()
	vrValue := elem.ValueRepresentation()
	vrCode := vrValue.Code()

	// Sequence - replace with empty sequence
	if vrCode == vr.CodeSQ {
		return ds.AddOrUpdate(dataset.NewSequence(t))
	}

	// String types - replace with empty string or dummy
	if vrValue.IsString() {
		if nonZeroLength {
			return ds.AddOrUpdate(element.NewString(t, vrValue, []string{dummyStringValue(vrValue)}))
		}
		return ds.AddOrUpdate(element.NewString(t, vrValue, []string{}))
	}

	// Binary types - preserve the original VR and use a zero-filled value when a
	// non-zero length is required (ActionD/C/U); ActionZ gets an empty value.
	switch vrCode {
	case vr.CodeOB:
		return ds.AddOrUpdate(element.NewOtherByte(t, zeroedBinaryValue(vrValue, nonZeroLength)))
	case vr.CodeOW:
		return ds.AddOrUpdate(element.NewOtherWord(t, zeroedBinaryValue(vrValue, nonZeroLength)))
	case vr.CodeOD:
		return ds.AddOrUpdate(element.NewOtherDouble(t, zeroedBinaryValue(vrValue, nonZeroLength)))
	case vr.CodeOF:
		return ds.AddOrUpdate(element.NewOtherFloat(t, zeroedBinaryValue(vrValue, nonZeroLength)))
	case vr.CodeOL:
		return ds.AddOrUpdate(element.NewOtherLong(t, zeroedBinaryValue(vrValue, nonZeroLength)))
	case vr.CodeOV:
		return ds.AddOrUpdate(element.NewOtherVeryLong(t, zeroedBinaryValue(vrValue, nonZeroLength)))
	case vr.CodeUN:
		return ds.AddOrUpdate(element.NewUnknown(t, zeroedBinaryValue(vrValue, nonZeroLength)))
	}

	// Numeric types - replace with zero value or empty array
	switch vrCode {
	case vr.CodeSV:
		if nonZeroLength {
			return ds.AddOrUpdate(element.NewSignedVeryLong(t, []int64{0}))
		}
		return ds.AddOrUpdate(element.NewSignedVeryLong(t, []int64{}))
	case vr.CodeUV:
		if nonZeroLength {
			return ds.AddOrUpdate(element.NewUnsignedVeryLong(t, []uint64{0}))
		}
		return ds.AddOrUpdate(element.NewUnsignedVeryLong(t, []uint64{}))
	case vr.CodeUS:
		if nonZeroLength {
			return ds.AddOrUpdate(element.NewUnsignedShort(t, []uint16{0}))
		}
		return ds.AddOrUpdate(element.NewUnsignedShort(t, []uint16{}))
	case vr.CodeUL:
		if nonZeroLength {
			return ds.AddOrUpdate(element.NewUnsignedLong(t, []uint32{0}))
		}
		return ds.AddOrUpdate(element.NewUnsignedLong(t, []uint32{}))
	case vr.CodeSS:
		if nonZeroLength {
			return ds.AddOrUpdate(element.NewSignedShort(t, []int16{0}))
		}
		return ds.AddOrUpdate(element.NewSignedShort(t, []int16{}))
	case vr.CodeSL:
		if nonZeroLength {
			return ds.AddOrUpdate(element.NewSignedLong(t, []int32{0}))
		}
		return ds.AddOrUpdate(element.NewSignedLong(t, []int32{}))
	case vr.CodeFL:
		if nonZeroLength {
			return ds.AddOrUpdate(element.NewFloat(t, []float32{0}))
		}
		return ds.AddOrUpdate(element.NewFloat(t, []float32{}))
	case vr.CodeFD:
		if nonZeroLength {
			return ds.AddOrUpdate(element.NewDouble(t, []float64{0}))
		}
		return ds.AddOrUpdate(element.NewDouble(t, []float64{}))
	case vr.CodeAT:
		values := []*tag.Tag{}
		if nonZeroLength {
			values = []*tag.Tag{tag.Item}
		}
		replacement, err := element.NewAttributeTag(t, values)
		if err != nil {
			return err
		}
		return ds.AddOrUpdate(replacement)
	default:
		// For other types, create empty buffer
		return ds.AddOrUpdate(element.NewOtherByte(t, []byte{}))
	}
}

// zeroedBinaryValue returns an empty value for ActionZ, or a zero-filled value
// sized to one element unit for dummy (non-zero length) actions. Values must be
// an even number of bytes, so a minimum of two bytes is used.
func zeroedBinaryValue(vrValue *vr.VR, nonZeroLength bool) []byte {
	if !nonZeroLength {
		return []byte{}
	}
	size := vrValue.UnitSize()
	if size < 2 {
		size = 2
	}
	return make([]byte, size)
}

func dummyStringValue(vrValue *vr.VR) string {
	switch vrValue.Code() {
	case vr.CodeAS:
		return "000Y"
	case vr.CodeDA:
		return "19000101"
	case vr.CodeDS, vr.CodeIS:
		return "0"
	case vr.CodeDT:
		return "19000101000000"
	case vr.CodeTM:
		return "000000"
	case vr.CodeAE:
		return "ANON"
	case vr.CodeCS:
		return "ANONYMIZED"
	case vr.CodeUR:
		return "about:blank"
	default:
		return "ANONYMOUS"
	}
}
