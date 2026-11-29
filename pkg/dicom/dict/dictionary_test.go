// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package dict_test

import (
	"sync"
	"testing"

	"github.com/cocosip/go-dicom/pkg/dicom/dict"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
	"github.com/cocosip/go-dicom/pkg/dicom/vm"
	"github.com/cocosip/go-dicom/pkg/dicom/vr"
)

var _ dict.Lookup = (*dict.Dictionary)(nil)

const (
	testKeywordPatientName      = "PatientName"
	testKeywordStudyInstanceUID = "StudyInstanceUID"
	testKeywordRows             = "Rows"
	testKeywordColumns          = "Columns"
	testKeywordPixelData        = "PixelData"
	testNamePatientName         = "Patient Name"
	testNamePatientNameDICOM    = "Patient's Name"
	testNameGroupLength         = "Group Length"
)

func TestNewEntry(t *testing.T) {
	entry := dict.NewEntry(
		tag.New(0x0010, 0x0010),
		testNamePatientName,
		testKeywordPatientName,
		vm.VM1,
		false,
		vr.PN,
	)

	if entry.Tag().Group() != 0x0010 {
		t.Errorf("Tag().Group() = 0x%04x, want 0x0010", entry.Tag().Group())
	}
	if entry.Name() != testNamePatientName {
		t.Errorf("Name() = %q, want %q", entry.Name(), testNamePatientName)
	}
	if entry.Keyword() != testKeywordPatientName {
		t.Errorf("Keyword() = %q, want %q", entry.Keyword(), testKeywordPatientName)
	}
	if entry.IsRetired() {
		t.Error("IsRetired() = true, want false")
	}
	if entry.IsMasked() {
		t.Error("IsMasked() = true, want false")
	}
}

func TestNewEntryWithMask(t *testing.T) {
	mt := tag.MustParseMaskedTag("(xxxx,0000)")
	entry := dict.NewEntryWithMask(
		mt,
		testNameGroupLength,
		"GroupLength",
		vm.VM1,
		false,
		vr.UL,
	)

	if entry.Name() != testNameGroupLength {
		t.Errorf("Name() = %q, want %q", entry.Name(), testNameGroupLength)
	}
	if !entry.IsMasked() {
		t.Error("IsMasked() = false, want true")
	}
	if entry.MaskTag() == nil {
		t.Error("MaskTag() = nil, want non-nil")
	}
}

func TestEntryMatches(t *testing.T) {
	tests := []struct {
		name      string
		entry     *dict.Entry
		testTag   *tag.Tag
		wantMatch bool
	}{
		{
			"exact match",
			dict.NewEntry(tag.New(0x0010, 0x0010), testNamePatientNameDICOM, testKeywordPatientName, vm.VM1, false, vr.PN),
			tag.New(0x0010, 0x0010),
			true,
		},
		{
			"no match",
			dict.NewEntry(tag.New(0x0010, 0x0010), testNamePatientNameDICOM, testKeywordPatientName, vm.VM1, false, vr.PN),
			tag.New(0x0010, 0x0020),
			false,
		},
		{
			"masked match - group length",
			dict.NewEntryWithMask(tag.MustParseMaskedTag("(xxxx,0000)"), testNameGroupLength, "GroupLength", vm.VM1, false, vr.UL),
			tag.New(0x0010, 0x0000),
			true,
		},
		{
			"masked match - group length 2",
			dict.NewEntryWithMask(tag.MustParseMaskedTag("(xxxx,0000)"), testNameGroupLength, "GroupLength", vm.VM1, false, vr.UL),
			tag.New(0x0028, 0x0000),
			true,
		},
		{
			"masked no match",
			dict.NewEntryWithMask(tag.MustParseMaskedTag("(xxxx,0000)"), testNameGroupLength, "GroupLength", vm.VM1, false, vr.UL),
			tag.New(0x0010, 0x0010),
			false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.entry.Matches(tt.testTag); got != tt.wantMatch {
				t.Errorf("Matches() = %v, want %v", got, tt.wantMatch)
			}
		})
	}
}

func TestDictionaryAdd(t *testing.T) {
	d := dict.New()

	entry := dict.NewEntry(
		tag.New(0x0010, 0x0010),
		testNamePatientName,
		testKeywordPatientName,
		vm.VM1,
		false,
		vr.PN,
	)

	d.Add(entry)

	// Lookup by tag
	found := d.Lookup(tag.New(0x0010, 0x0010))
	if found == nil {
		t.Fatal("Lookup() returned nil, want entry")
	}
	if found.Name() != testNamePatientName {
		t.Errorf("Lookup().Name() = %q, want %q", found.Name(), testNamePatientName)
	}

	// Lookup by keyword
	foundTag := d.LookupKeyword(testKeywordPatientName)
	if foundTag == nil {
		t.Fatal("LookupKeyword() returned nil, want tag")
	}
	if !foundTag.Equals(tag.New(0x0010, 0x0010)) {
		t.Errorf("LookupKeyword() = %v, want (0010,0010)", foundTag)
	}
}

func TestDictionaryMaskedLookup(t *testing.T) {
	d := dict.New()

	// Add group length masked entry
	groupLengthEntry := dict.NewEntryWithMask(
		tag.MustParseMaskedTag("(xxxx,0000)"),
		testNameGroupLength,
		"GroupLength",
		vm.VM1,
		false,
		vr.UL,
	)
	d.Add(groupLengthEntry)

	// Lookup various group length tags
	tests := []struct {
		name      string
		lookupTag *tag.Tag
		wantFound bool
	}{
		{"group 0x0000", tag.New(0x0000, 0x0000), true},
		{"group 0x0010", tag.New(0x0010, 0x0000), true},
		{"group 0x0028", tag.New(0x0028, 0x0000), true},
		{"not group length", tag.New(0x0010, 0x0010), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			found := d.Lookup(tt.lookupTag)
			if tt.wantFound && found == nil {
				t.Error("Lookup() returned nil, want entry")
			}
			if !tt.wantFound && found != nil {
				t.Errorf("Lookup() returned %v, want nil", found.Name())
			}
			if tt.wantFound && found != nil && found.Name() != testNameGroupLength {
				t.Errorf("Lookup().Name() = %q, want %q", found.Name(), testNameGroupLength)
			}
		})
	}
}

func TestDictionaryEntries(t *testing.T) {
	d := dict.New()

	// Add some entries
	d.Add(dict.NewEntry(tag.New(0x0010, 0x0010), testNamePatientNameDICOM, testKeywordPatientName, vm.VM1, false, vr.PN))
	d.Add(dict.NewEntry(tag.New(0x0010, 0x0020), "Patient ID", "PatientID", vm.VM1, false, vr.LO))
	d.Add(dict.NewEntryWithMask(tag.MustParseMaskedTag("(xxxx,0000)"), testNameGroupLength, "GroupLength", vm.VM1, false, vr.UL))

	entries := d.Entries()
	if len(entries) != 3 {
		t.Errorf("Entries() returned %d entries, want 3", len(entries))
	}
}

func TestNewPrivateDictionary(t *testing.T) {
	pc := tag.NewPrivateCreator("MYCOMPANY")
	d := dict.NewPrivate(pc)

	if d.PrivateCreator() == nil {
		t.Error("PrivateCreator() = nil, want non-nil")
	}
	if d.PrivateCreator().Creator() != "MYCOMPANY" {
		t.Errorf("PrivateCreator().Creator() = %q, want %q", d.PrivateCreator().Creator(), "MYCOMPANY")
	}
}

func TestDefaultDictionary(t *testing.T) {
	// Get the default dictionary
	d := dict.Default()
	if d == nil {
		t.Fatal("Default() returned nil")
	}

	// Should be the same instance on repeated calls
	d2 := dict.Default()
	if d != d2 {
		t.Error("Default() should return the same instance")
	}
}

func TestDefaultDictionaryLookup(t *testing.T) {
	// The default dictionary should already have PatientName entry loaded from generated data
	testTag := tag.New(0x0010, 0x0010)

	dictEntry := dict.Default().Lookup(testTag)

	if dictEntry == nil {
		t.Fatal("Default().Lookup() returned nil")
	}

	if dictEntry.Name() != testNamePatientNameDICOM {
		t.Errorf("Entry.Name() = %q, want %q", dictEntry.Name(), testNamePatientNameDICOM)
	}
	if dictEntry.Keyword() != testKeywordPatientName {
		t.Errorf("Entry.Keyword() = %q, want %q", dictEntry.Keyword(), testKeywordPatientName)
	}
}

func TestDefaultDictionaryLookupNotFound(t *testing.T) {
	// Create a tag that's not in the dictionary
	unknownTag := tag.New(0xEEEE, 0xEEEE)

	dictEntry := dict.Default().Lookup(unknownTag)
	if dictEntry != nil {
		t.Errorf("Default().Lookup() for unknown tag returned %v, want nil", dictEntry)
	}
}

func TestGetPrivateCreator(t *testing.T) {
	d := dict.New()

	// Get a private creator for the first time
	pc1 := d.GetPrivateCreator("MYCOMPANY")
	if pc1 == nil {
		t.Fatal("GetPrivateCreator() returned nil")
	}
	if pc1.Creator() != "MYCOMPANY" {
		t.Errorf("GetPrivateCreator().Creator() = %q, want %q", pc1.Creator(), "MYCOMPANY")
	}

	// Get the same private creator again - should return the same instance
	pc2 := d.GetPrivateCreator("MYCOMPANY")
	if pc1 != pc2 {
		t.Error("GetPrivateCreator() should return the same instance for the same creator string")
	}

	// Get a different private creator - should return a different instance
	pc3 := d.GetPrivateCreator("OTHERCOMPANY")
	if pc1 == pc3 {
		t.Error("GetPrivateCreator() should return different instances for different creator strings")
	}
	if pc3.Creator() != "OTHERCOMPANY" {
		t.Errorf("GetPrivateCreator().Creator() = %q, want %q", pc3.Creator(), "OTHERCOMPANY")
	}
}

func TestGetPrivateCreatorThreadSafety(t *testing.T) {
	d := dict.New()

	// Test concurrent access to GetPrivateCreator
	const numGoroutines = 100
	const creatorName = "CONCURRENT"

	done := make(chan *tag.PrivateCreator, numGoroutines)

	// Launch multiple goroutines that all try to get the same private creator
	for i := 0; i < numGoroutines; i++ {
		go func() {
			pc := d.GetPrivateCreator(creatorName)
			done <- pc
		}()
	}

	// Collect all results
	var creators []*tag.PrivateCreator
	for i := 0; i < numGoroutines; i++ {
		creators = append(creators, <-done)
	}

	// All should be the same instance (pointer equality)
	first := creators[0]
	for i, pc := range creators {
		if pc != first {
			t.Errorf("Creator at index %d is different from first creator (not the same instance)", i)
		}
		if pc.Creator() != creatorName {
			t.Errorf("Creator at index %d has name %q, want %q", i, pc.Creator(), creatorName)
		}
	}
}

func TestDefaultDictionaryGetPrivateCreator(t *testing.T) {
	// Get private creator from default dictionary
	pc1 := dict.Default().GetPrivateCreator("DEFAULTTEST")
	if pc1 == nil {
		t.Fatal("Default().GetPrivateCreator() returned nil")
	}

	// Should get the same instance again
	pc2 := dict.Default().GetPrivateCreator("DEFAULTTEST")
	if pc1 != pc2 {
		t.Error("Default().GetPrivateCreator() should return the same instance for the same creator")
	}
}

func TestDefaultDictionaryInitialization(t *testing.T) {
	// Get the default dictionary
	d := dict.Default()
	if d == nil {
		t.Fatal("Default() returned nil")
	}

	// Verify that standard DICOM tags are loaded
	testCases := []struct {
		name     string
		tag      *tag.Tag
		wantKW   string
		wantName string
	}{
		{
			testKeywordPatientName,
			tag.New(0x0010, 0x0010),
			testKeywordPatientName,
			testNamePatientNameDICOM,
		},
		{
			testKeywordStudyInstanceUID,
			tag.New(0x0020, 0x000D),
			testKeywordStudyInstanceUID,
			"Study Instance UID",
		},
		{
			testKeywordRows,
			tag.New(0x0028, 0x0010),
			testKeywordRows,
			testKeywordRows,
		},
		{
			testKeywordColumns,
			tag.New(0x0028, 0x0011),
			testKeywordColumns,
			testKeywordColumns,
		},
		{
			testKeywordPixelData,
			tag.New(0x7FE0, 0x0010),
			testKeywordPixelData,
			"Pixel Data",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			entry := d.Lookup(tc.tag)
			if entry == nil {
				t.Fatalf("Lookup(%s) returned nil, expected entry to be found", tc.tag)
			}

			if entry.Keyword() != tc.wantKW {
				t.Errorf("Keyword() = %q, want %q", entry.Keyword(), tc.wantKW)
			}

			if entry.Name() != tc.wantName {
				t.Errorf("Name() = %q, want %q", entry.Name(), tc.wantName)
			}
		})
	}
}

func TestDefaultDictionaryKeywordLookup(t *testing.T) {
	d := dict.Default()

	testCases := []struct {
		keyword     string
		wantGroup   uint16
		wantElement uint16
	}{
		{testKeywordPatientName, 0x0010, 0x0010},
		{testKeywordStudyInstanceUID, 0x0020, 0x000D},
		{testKeywordRows, 0x0028, 0x0010},
		{testKeywordColumns, 0x0028, 0x0011},
		{testKeywordPixelData, 0x7FE0, 0x0010},
	}

	for _, tc := range testCases {
		t.Run(tc.keyword, func(t *testing.T) {
			tag := d.LookupKeyword(tc.keyword)
			if tag == nil {
				t.Fatalf("LookupKeyword(%q) returned nil", tc.keyword)
			}

			if tag.Group() != tc.wantGroup {
				t.Errorf("Group() = 0x%04X, want 0x%04X", tag.Group(), tc.wantGroup)
			}

			if tag.Element() != tc.wantElement {
				t.Errorf("Element() = 0x%04X, want 0x%04X", tag.Element(), tc.wantElement)
			}
		})
	}
}

func TestDefaultDictionarySize(t *testing.T) {
	d := dict.Default()
	entries := d.Entries()

	// The DICOM dictionary should have thousands of entries
	if len(entries) < 1000 {
		t.Errorf("Entries() returned %d entries, expected at least 1000", len(entries))
	}

	t.Logf("Dictionary loaded with %d entries", len(entries))
}

// TestDictionaryLookupIsConcurrentAndLockFree covers both halves of the
// lock-free read path: concurrent public/private lookups stay correct under
// -race, and a published lookup takes no locks, so it allocates nothing.
func TestDictionaryLookupIsConcurrentAndLockFree(t *testing.T) {
	d := dict.Default()
	publicTag := tag.New(0x0010, 0x0010)
	if d.Lookup(publicTag) == nil {
		t.Fatal("Lookup(PatientName) returned nil")
	}
	privateTag := tag.NewWithPrivateCreator(0x0011, 0x1010, d.GetPrivateCreator("MED NM"))
	if d.Lookup(privateTag) == nil {
		t.Fatal("Lookup() of a bundled private tag returned nil")
	}

	const (
		goroutines = 32
		iterations = 500
	)
	var workers sync.WaitGroup
	workers.Add(goroutines)
	for range goroutines {
		go func() {
			defer workers.Done()
			for range iterations {
				if d.Lookup(publicTag) == nil {
					t.Error("concurrent public Lookup() returned nil")
				}
				if d.Lookup(privateTag) == nil {
					t.Error("concurrent private Lookup() returned nil")
				}
				if d.LookupKeyword(testKeywordPatientName) == nil {
					t.Error("concurrent LookupKeyword() returned nil")
				}
			}
		}()
	}
	workers.Wait()

	if allocs := testing.AllocsPerRun(1000, func() {
		if d.Lookup(publicTag) == nil {
			t.Fatal("Lookup() returned nil")
		}
	}); allocs != 0 {
		t.Errorf("Lookup() allocates %.2f objects per call, want 0 (lock-free reads)", allocs)
	}
}

// TestDictionaryConcurrentAddAndLookup exercises copy-on-write publication: a
// writer invalidates and clones the published view while readers use it, which
// the race detector must accept and readers must never observe as nil.
func TestDictionaryConcurrentAddAndLookup(t *testing.T) {
	d := dict.New()
	lookupTag := tag.New(0x0010, 0x0010)
	entry := dict.NewEntry(lookupTag, testNamePatientName, testKeywordPatientName, vm.VM1, false, vr.PN)
	d.Add(entry)

	stop := make(chan struct{})
	var readers sync.WaitGroup
	readers.Add(1)
	go func() {
		defer readers.Done()
		for {
			select {
			case <-stop:
				return
			default:
				if d.Lookup(lookupTag) == nil {
					t.Error("Lookup() returned nil while a writer was publishing")
				}
				if d.LookupKeyword(testKeywordPatientName) == nil {
					t.Error("LookupKeyword() returned nil while a writer was publishing")
				}
			}
		}
	}()

	const rewrites = 100
	for range rewrites {
		d.Add(entry)
	}

	close(stop)
	readers.Wait()

	if got := d.Lookup(lookupTag); got == nil || got.Name() != testNamePatientName {
		t.Fatalf("Lookup() after concurrent writes = %#v, want the Patient Name entry", got)
	}
}
