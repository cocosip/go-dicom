// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package media_test

import (
	"strings"
	"testing"

	"github.com/cocosip/go-dicom/pkg/media"
)

func TestAEPathComponent(t *testing.T) {
	for _, test := range []struct {
		name string
		ae   string
		want string
	}{
		{name: "plain title", ae: "STORESCU", want: "STORESCU"},
		{name: "lower case kept", ae: "storescu", want: "storescu"},
		{name: "trimmed title", ae: "  STORESCP  ", want: "STORESCP"},
		{name: "path separators", ae: "../evil", want: "___evil"},
		{name: "windows drive", ae: `C:\temp`, want: "C__temp"},
		{name: "symbols and spaces", ae: "A B/C", want: "A_B_C"},
		{name: "empty title", ae: "", want: "unknown_ae"},
		{name: "blank title", ae: "   ", want: "unknown_ae"},
		{name: "dots only", ae: "..", want: "__"},
		{name: "non-ASCII", ae: "ÄE", want: "_E"},
		{name: "overlong title", ae: "ABCDEFGHIJKLMNOPQRSTUVWXYZ", want: "ABCDEFGHIJKLMNOP"},
		{name: "reserved device name", ae: "CON", want: "CON_"},
		{name: "reserved device name lower case", ae: "lpt1", want: "lpt1_"},
		{name: "device-like but not reserved", ae: "COM0", want: "COM0"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := media.AEPathComponent(test.ae); got != test.want {
				t.Fatalf("AEPathComponent(%q) = %q, want %q", test.ae, got, test.want)
			}
		})
	}
}

// TestAEPathComponentIsAlwaysOneSafeComponent pins the properties a storage
// layout relies on: the result is never empty, never a traversal component,
// never contains a separator or dot, and never exceeds the AE length limit.
func TestAEPathComponentIsAlwaysOneSafeComponent(t *testing.T) {
	for _, ae := range []string{
		"", " ", ".", "..", "../..", `..\..`, "/", `\`, "a/b/c", `a\b\c`,
		"a\x00b", "a\nb", "ÄÖÜé", strings.Repeat("X", 64), "..%2f..",
		"../../etc/passwd", `C:\Windows\System32`, " ", "a b",
	} {
		got := media.AEPathComponent(ae)
		switch {
		case got == "":
			t.Fatalf("AEPathComponent(%q) is empty", ae)
		case got == "." || got == "..":
			t.Fatalf("AEPathComponent(%q) = %q, a traversal component", ae, got)
		case strings.ContainsAny(got, `/\`), strings.Contains(got, "."):
			t.Fatalf("AEPathComponent(%q) = %q, want no separator or dot", ae, got)
		case len(got) > 16:
			t.Fatalf("AEPathComponent(%q) = %q, longer than 16 bytes", ae, got)
		}
	}
}
