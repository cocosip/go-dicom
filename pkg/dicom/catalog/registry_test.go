// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package catalog

import (
	"sort"
	"strconv"
	"sync"
	"testing"
)

const (
	standardOne = "one"
	standardTwo = "two"
)

// newTestRegistry builds a registry over a fixed standard set, mimicking the
// catalog packages that embed Registry.
func newTestRegistry() *Registry[string] {
	standard := map[string]string{"1": standardOne, "2": standardTwo}
	return New(func(key string) (string, bool) {
		value, found := standard[key]
		return value, found
	})
}

func TestRegistryOverlayAndMask(t *testing.T) {
	t.Parallel()
	registry := newTestRegistry()

	if value, found := registry.Resolve("1"); !found || value != "one" {
		t.Fatalf("Resolve(1) = %q, %v; want standardOne, true", value, found)
	}
	if _, found := registry.Resolve("missing"); found {
		t.Fatal("Resolve(missing) found = true, want false")
	}

	if !registry.Register("3", "three", nil) {
		t.Fatal("Register(3) = false, want true")
	}
	if registry.Register("1", "uno", nil) {
		t.Fatal("Register(1) = true, want false for an effective standard entry")
	}
	if value, _ := registry.Resolve("3"); value != "three" {
		t.Fatalf("Resolve(3) = %q, want three", value)
	}

	previous, found := registry.Replace("1", "uno", nil)
	if !found || previous != standardOne {
		t.Fatalf("Replace(1) = %q, %v; want standardOne, true", previous, found)
	}
	if value, _ := registry.Resolve("1"); value != "uno" {
		t.Fatalf("Resolve(1) = %q, want the replacement uno", value)
	}

	// Unregistering a replaced entry returns the effective value and unmasks it
	// for later overlays.
	if removed, found := registry.Unregister("1"); !found || removed != "uno" {
		t.Fatalf("Unregister(1) = %q, %v; want uno, true", removed, found)
	}
	if _, found := registry.Resolve("1"); found {
		t.Fatal("Resolve(1) after Unregister found = true, want the entry masked")
	}
	if _, found := registry.Unregister("1"); found {
		t.Fatal("Unregister(1) twice found = true, want false")
	}
}

func TestRegistryEnumerateAppliesOverlayAndMasks(t *testing.T) {
	t.Parallel()
	registry := newTestRegistry()
	registry.Register("3", "three", nil)
	registry.Replace("2", "TWO", nil)
	registry.Unregister("1")

	values := registry.Enumerate([]string{standardOne, standardTwo}, func(value string) string {
		switch value {
		case standardOne:
			return "1"
		case standardTwo:
			return "2"
		default:
			return value
		}
	})

	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if len(keys) != 2 || keys[0] != "2" || keys[1] != "3" {
		t.Fatalf("Enumerate keys = %v, want [2 3]", keys)
	}
	if values["2"] != "TWO" || values["3"] != "three" {
		t.Fatalf("Enumerate values = %v, want the overlay applied", values)
	}
}

func TestRegistryConcurrentAccessIsSafe(t *testing.T) {
	t.Parallel()
	registry := newTestRegistry()

	var wg sync.WaitGroup
	for worker := range 8 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			key := strconv.Itoa(worker)
			registry.Register(key, key, nil)
			registry.Resolve(key)
			registry.Enumerate(nil, func(value string) string { return value })
		}(worker)
	}
	wg.Wait()
}
