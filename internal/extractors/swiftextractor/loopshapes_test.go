package swiftextractor

import "testing"

const loopRecursionSource = `import Dispatch

struct Registry {
  var compilers: [String: () -> Int] = [:]

  func compile() -> [String: Int] {
    var out: [String: Int] = [:]
    for (key, compile) in compilers {
      out[key] = compile()
    }
    return out
  }
}

func hex(_ bytes: [UInt8]) -> String {
  func hex(_ nibble: UInt8) -> Character {
    Character(UnicodeScalar(nibble < 10 ? 48 + nibble : 87 + nibble))
  }
  var text = ""
  for byte in bytes {
    text.append(hex(byte >> 4))
    text.append(hex(byte & 0xF))
  }
  return text
}

@MainActor
final class Blinker {
  func blink(_ remaining: Int) {
    guard remaining > 0 else { return }
    DispatchQueue.main.asyncAfter(deadline: .now() + 1) { [weak self] in
      self?.blink(remaining - 1)
    }
  }
}
`

const loopNestingSource = `func names(_ values: [Any]) -> Int {
  var count = 0
  for name in values.compactMap({ $0 as? String }) {
    count += name.count
  }
  return count
}

func admitted(_ ids: [Int?], _ known: Set<Int>) -> [Bool] {
  var out: [Bool] = []
  for id in ids {
    out.append(id.map { known.contains($0) } ?? false)
  }
  return out
}

func overLiteralArray(_ first: [Int], _ second: [Int]) -> Int {
  var total = 0
  for list in [first, second] {
    for value in list {
      total += value
    }
  }
  return total
}

func overLiteralRange(_ values: [Int]) -> Int {
  var total = 0
  for index in 0..<2 {
    for value in values {
      total += value * index
    }
  }
  return total
}

func descendingStride(_ words: [UInt64]) -> [UInt64] {
  var out: [UInt64] = []
  for word in words {
    for shift in stride(from: 60, through: 0, by: -4) {
      out.append((word >> UInt64(shift)) & 0xF)
    }
  }
  return out
}

func ascendingStride(_ words: [UInt64]) -> [UInt64] {
  var out: [UInt64] = []
  for word in words {
    for shift in stride(from: 0, through: 60, by: 4) {
      out.append((word >> UInt64(shift)) & 0xF)
    }
  }
  return out
}

func walk(_ n: Int) -> Int { n == 0 ? 0 : walk(n - 1) }

func walkEach(_ nodes: [Int]) {
  nodes.forEach { walkEach([$0]) }
}

func nested(_ rows: [[Int]]) -> Int {
  var total = 0
  for row in rows {
    for value in row { total += value }
  }
  return total
}

func mapInLoop(_ rows: [[Int]]) -> [[Int]] {
  var out: [[Int]] = []
  for row in rows {
    out.append(row.map { $0 + 1 })
  }
  return out
}
`

// A name the function binds (a loop binding, a nested function) and a call inside
// an escaping closure are no recursion; a plain self-call and one inside a
// synchronous iterator's closure are. An iterator in a for loop's collection, an
// Optional's map, an array literal and a negative literal stride add no depth; a
// loop in a loop and an Array's map in a loop do.
func TestSwiftLoopShapesAndRecursion(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Package.swift":               "// swift-tools-version:5.9\nimport PackageDescription\nlet package = Package(name: \"K\", targets: [.executableTarget(name: \"App\")])\n",
		"Sources/App/Recursion.swift": loopRecursionSource,
		"Sources/App/Nesting.swift":   loopNestingSource,
		"Sources/App/main.swift":      "print(0)\n",
	})
	for name, want := range map[string]bool{
		"Sources/App.Registry.compile": false,
		"Sources/App.hex":              false,
		"Sources/App.Blinker.blink":    false,
		"Sources/App.walk":             true,
		"Sources/App.walkEach":         true,
	} {
		f, ok := factNamed(ff, name)
		if !ok {
			t.Fatalf("no symbol %s", name)
		}
		if got := f.PropBool("recursive_self"); got != want {
			t.Errorf("%s recursive_self = %v, want %v", name, got, want)
		}
	}
	for name, want := range map[string]int{
		"Sources/App.names":            1,
		"Sources/App.admitted":         1,
		"Sources/App.overLiteralArray": 1,
		"Sources/App.descendingStride": 1,
		"Sources/App.ascendingStride":  1,
		"Sources/App.nested":           2,
		"Sources/App.mapInLoop":        2,
	} {
		f, _ := factNamed(ff, name)
		got, _ := f.PropAny("loop_depth").(int)
		if got != want {
			t.Errorf("%s loop_depth = %v, want %d", name, f.PropAny("loop_depth"), want)
		}
	}
}
