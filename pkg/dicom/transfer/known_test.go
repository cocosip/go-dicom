// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package transfer

import "testing"

// TestUnknownTransferSyntaxIsNotKnown verifies that the generic fallback for an
// unregistered UID is distinguishable from a resolved syntax, so validation that
// depends on syntax properties can skip it.
func TestUnknownTransferSyntaxIsNotKnown(t *testing.T) {
	unknown, err := Parse("1.2.826.0.1.3680043.9.9999.1")
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if unknown.IsKnown() {
		t.Fatal("an unregistered UID produced a syntax reported as known")
	}
	// The defensive guesses are kept so unknown encapsulated data is still read.
	if !unknown.IsEncapsulated() {
		t.Fatal("unknown syntax should still report encapsulated defensively")
	}
}

// TestStandardTransferSyntaxIsKnown verifies that a registered syntax is known.
func TestStandardTransferSyntaxIsKnown(t *testing.T) {
	for _, syntax := range []*Syntax{ImplicitVRLittleEndian, ExplicitVRLittleEndian, JPEGBaseline8Bit} {
		if !syntax.IsKnown() {
			t.Fatalf("%s reported as unknown", syntax.UID().UID())
		}
	}
}

// TestSyntaxParsePreservesKnownness verifies that the fallback marker survives
// Syntax.Parse, which copies the resolved properties field by field.
func TestSyntaxParsePreservesKnownness(t *testing.T) {
	var unknown Syntax
	if err := unknown.Parse("1.2.826.0.1.3680043.9.9999.2"); err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if unknown.IsKnown() {
		t.Fatal("Syntax.Parse dropped the unknown marker")
	}

	var standard Syntax
	if err := standard.Parse(ExplicitVRLittleEndian.UID().UID()); err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if !standard.IsKnown() {
		t.Fatal("Syntax.Parse dropped the known marker")
	}
}
