// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

// Package rules provides composable Dataset match and transform rules.
//
// Deprecated: this package has no caller inside this module and duplicates
// behaviour that pkg/dicom/anonymizer and pkg/dicom/dataset now provide
// directly. It is retained unchanged so existing importers keep working, and
// will be removed in the next major version. New code should not use it; open an
// issue describing the rule you need so the supported path can be extended
// instead.
package rules
