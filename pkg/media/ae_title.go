// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package media

import "strings"

// unknownAEPathComponent names the storage directory of a peer that sent an
// empty AE title.
const unknownAEPathComponent = "unknown_ae"

// maxAETitleLength is the AE value-representation length limit (PS3.5 6.2).
const maxAETitleLength = 16

// AEPathComponent turns an AE title into one safe path component, so a storage
// SCP can name a directory after the peer that sent the instances.
//
// Letters, digits, '-' and '_' survive; every other character — including path
// separators, dots and control characters — becomes '_'. The result is therefore
// always a single component that cannot traverse out of its parent, and it is
// never ".", ".." or empty: an empty title maps to "unknown_ae". A Windows
// reserved device name such as "CON" or "LPT1" gets a trailing '_'. The result
// is truncated to maxAETitleLength bytes, which matches the AE VR limit and
// keeps the name portable; the sanitized form is ASCII, so bytes and characters
// are the same.
func AEPathComponent(ae string) string {
	ae = strings.TrimSpace(ae)
	if ae == "" {
		return unknownAEPathComponent
	}

	var builder strings.Builder
	builder.Grow(len(ae))
	for _, r := range ae {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			builder.WriteRune(r)
		default:
			builder.WriteByte('_')
		}
	}

	name := builder.String()
	if len(name) > maxAETitleLength {
		name = name[:maxAETitleLength]
	}
	if isReservedDeviceName(name) {
		name += "_"
	}
	return name
}

// isReservedDeviceName reports whether name is a Windows reserved device name,
// which cannot be used as a directory name. Reserved names are at most four
// characters, so appending '_' keeps the result inside the AE length limit.
func isReservedDeviceName(name string) bool {
	upper := strings.ToUpper(name)
	switch upper {
	case "CON", "PRN", "AUX", "NUL":
		return true
	}
	if len(upper) != 4 {
		return false
	}
	switch upper[:3] {
	case "COM", "LPT":
		return upper[3] >= '1' && upper[3] <= '9'
	}
	return false
}
