// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package parseable

import "testing"

const testValue = "test"

// testType is a test type that implements Parseable
type testType struct {
	value string
}

func (t *testType) Parse(value string) error {
	t.value = value
	return nil
}

func TestParserFor(t *testing.T) {
	t.Parallel()
	newFunc := func() *testType {
		return &testType{}
	}

	parser := ParserFor[*testType](newFunc)

	result, err := parser(testValue)
	if err != nil {
		t.Errorf("ParserFor() error = %v", err)
	}
	if result.value != testValue {
		t.Errorf("ParserFor() value = %q, want %q", result.value, testValue)
	}
}
