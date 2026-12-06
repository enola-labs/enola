package swiftextractor

import "testing"

const funcRefLoopSource = `func isEven(_ n: Int) -> Bool { n % 2 == 0 }

struct Grid {
  static func double(_ n: Int) -> Int { n * 2 }

  func initializer(_ rows: [[Int]]) -> [String] {
    var out: [String] = []
    for row in rows { out.append(row.map(String.init).joined(separator: ",")) }
    return out
  }

  func staticMethod(_ rows: [[Int]]) -> [[Int]] {
    var out: [[Int]] = []
    for row in rows { out.append(row.sorted().map(Self.double)) }
    return out
  }
}

struct Item { let name: String }

func keyPath(_ groups: [[Item]]) -> [String] {
  var out: [String] = []
  for group in groups { out.append(group.map(\.name).joined()) }
  return out
}

func reduceOperator(_ rows: [[Int]]) -> Int {
  var total = 0
  for row in rows { total += row.reduce(0, +) }
  return total
}

func filterFunction(_ rows: [[Int]]) -> Int {
  var total = 0
  for row in rows { total += row.filter(isEven).count }
  return total
}

func sortedByOperator(_ rows: [[Int]]) -> [[Int]] {
  var out: [[Int]] = []
  for row in rows { out.append(row.sorted(by: <)) }
  return out
}

func firstWhere(_ rows: [[Int]]) -> Int {
  var hits = 0
  for row in rows {
    if row.first(where: isEven) != nil { hits += 1 }
  }
  return hits
}

func valueArguments(_ rows: [[Int]], _ x: Int) -> Int {
  var total = 0
  for row in rows {
    total += row.prefix(5).count + (row.contains(x) ? 1 : 0) + (row.min() ?? 0)
    total += row.sorted().count + row.dropFirst(2).count
  }
  return total
}

func words(_ lines: [String]) -> Int {
  var total = 0
  for line in lines { total += line.split(separator: " ").count }
  return total
}

func optionalMap(_ ids: [Int?]) -> [String] {
  var out: [String] = []
  for id in ids { out.append(id.map(String.init) ?? "") }
  return out
}

func const<A>(_ a: A) -> (Any) -> A { { _ in a } }

func builtFunction(_ results: [Result<Int, Error>]) -> [Result<Int, Error>] {
  var out: [Result<Int, Error>] = []
  for result in results { out.append(result.map(const(1))) }
  return out
}

func unmarkedOptional(_ rows: [[Int64?]]) -> [Int] {
  var out: [Int] = []
  for row in rows { out.append(row[0].map(Int.init) ?? 0); _ = row[1].flatMap(Int.init); _ = row[2].map(\.bitWidth) }
  return out
}

struct Reducer {
  func reduce(into state: inout Int, action: Int) { state += action }
}

func reducerReduce(_ actions: [Int], _ reducer: Reducer) -> Int {
  var state = 0
  for action in actions { reducer.reduce(into: &state, action: action) }
  return state
}

func literalReceiver(_ rows: [[Int]]) -> [[String]] {
  var out: [[String]] = []
  for row in rows { out.append([row.count, 1].map(String.init)) }
  return out
}
`

// An iterator method given a function instead of a closure (an initializer or a
// method reference, a key path, an operator, a predicate under where: or by:) runs
// it per element, so it is a loop as its closure form is. A value argument
// (prefix(5), contains(x), split(separator:)) is none, nor is a call that builds
// the function (a functor's map as often as a collection's), and an Optional's map
// or a literal receiver adds no depth.
func TestSwiftIteratorGivenAFunctionIsALoop(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Package.swift":            "// swift-tools-version:5.9\nimport PackageDescription\nlet package = Package(name: \"K\", targets: [.executableTarget(name: \"App\")])\n",
		"Sources/App/Shapes.swift": funcRefLoopSource,
		"Sources/App/main.swift":   "print(0)\n",
	})
	for name, want := range map[string]int{
		"Sources/App.Grid.initializer":  2,
		"Sources/App.Grid.staticMethod": 2,
		"Sources/App.keyPath":           2,
		"Sources/App.reduceOperator":    2,
		"Sources/App.filterFunction":    2,
		"Sources/App.sortedByOperator":  2,
		"Sources/App.firstWhere":        2,
		"Sources/App.valueArguments":    1,
		"Sources/App.words":             1,
		"Sources/App.optionalMap":       1,
		"Sources/App.literalReceiver":   1,
		"Sources/App.builtFunction":     1,
		"Sources/App.unmarkedOptional":  1,
		"Sources/App.reducerReduce":     1,
	} {
		f, ok := factNamed(ff, name)
		if !ok {
			t.Fatalf("no symbol %s", name)
		}
		got, _ := f.PropAny("loop_depth").(int)
		if got != want {
			t.Errorf("%s loop_depth = %v, want %d", name, f.PropAny("loop_depth"), want)
		}
	}
	f, _ := factNamed(ff, "Sources/App.Grid.initializer")
	if got, _ := f.PropAny("loop_count").(int); got != 2 {
		t.Errorf("initializer loop_count = %v, want 2", f.PropAny("loop_count"))
	}
}
