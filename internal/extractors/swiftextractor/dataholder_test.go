package swiftextractor

import "testing"

// A struct of stored state and no behaviour is a data holder, so package metrics
// spare its package the "extract interfaces" advice (bughunt 431). Behaviour in an
// extension, wherever it is declared, makes the type not one.
func TestSwiftStructOfStoredStateIsADataHolder(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Sources/Core/Types.swift": `
public struct Point: Sendable {
    public let x: Int
    public let y: Int
    public init(x: Int, y: Int) { self.x = x; self.y = y }
    public var sum: Int { x + y }
    struct Nested { func run() {} }
}
public struct Grid {
    public let points: [Point]
    public func used() -> Int { points.count }
}
public struct Extended {
    public let n: Int
}
public struct Empty {
    public init() {}
}
public struct Gallery: View {
    let title: String
    var body: some View { Text(title) }
}
public final class Box {
    public let n: Int
    public init(n: Int) { self.n = n }
}
`,
		"Sources/Other/Ext.swift": `
extension Extended {
    func doubled() -> Int { n * 2 }
}
`,
	})
	for name, want := range map[string]bool{
		"Sources/Core.Point":    true,
		"Sources/Core.Grid":     false,
		"Sources/Core.Extended": false,
		"Sources/Core.Empty":    false,
		"Sources/Core.Box":      false,
		"Sources/Core.Gallery":  false,
	} {
		f, ok := findFact(ff, name)
		if !ok {
			t.Fatalf("no fact %s", name)
		}
		if got, _ := f.Props["data_holder"].(bool); got != want {
			t.Errorf("%s data_holder = %v, want %v", name, got, want)
		}
	}
}
