package swiftextractor

import (
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A conformance to a protocol the repository declares names the declaration, so
// the graph can cross from the protocol to its conforming types; one to a
// framework protocol stays as written.
func TestSwiftConformanceNamesTheDeclaredProtocol(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Package.swift": requirementsManifest,
		"Sources/Lib/Store.swift": `public protocol Store { func flush() -> Int }
public struct DiskStore: Store, Sendable { public func flush() -> Int { 1 } }
extension Int: Store { public func flush() -> Int { self } }
`,
	})
	for _, f := range ff {
		if f.Name != "Sources/Lib.DiskStore" {
			continue
		}
		var impl []string
		for _, r := range f.Relations {
			if r.Kind == facts.RelImplements {
				impl = append(impl, r.Target)
			}
		}
		slices.Sort(impl)
		if !slices.Equal(impl, []string{"Sendable", "Sources/Lib.Store"}) {
			t.Errorf("DiskStore implements %v", impl)
		}
		return
	}
	t.Fatal("no DiskStore")
}
