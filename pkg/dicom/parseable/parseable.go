// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

// Package parseable provides the Parseable interface for types that can be parsed from strings.
// This is used in DICOM element value retrieval to support parsing string values into
// specific types like DicomUID, DicomTransferSyntax, etc.
package parseable

// Parseable is an interface for types that can be parsed from a string.
// Types implementing this interface can be used in DICOM value parsing contexts.
//
// Example usage:
//
//	type MyType struct{}
//	func (m *MyType) Parse(value string) error {
//	    // parse logic
//	    return nil
//	}
type Parseable interface {
	Parse(value string) error
}

// Parser is a function type that parses a string into type T.
type Parser[T any] func(value string) (T, error)

// ParserFor returns a Parser function that calls the Parse method on a new instance of T.
// This is useful for types that implement Parseable.
func ParserFor[T Parseable](newFunc func() T) Parser[T] {
	return func(value string) (T, error) {
		instance := newFunc()
		if err := instance.Parse(value); err != nil {
			var zero T
			return zero, err
		}
		return instance, nil
	}
}
