package swiftextractor

import (
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func metalFunctionsOf(ff []facts.Fact, name string) []string {
	for _, f := range ff {
		if f.Kind == facts.KindSymbol && f.Name == name {
			return f.PropStrings(facts.PropMetalFunctions)
		}
	}
	return nil
}

const metalHostSwift = `import Metal
import SwiftUI

func compute(_ library: any MTLLibrary) throws -> Any? {
  let f = library.makeFunction(name: "scale_values")
  let g = try library.makeFunction(name: "with_constants", constantValues: values)
  let composed = library.makeFunction(name: "scale_\(suffix)")
  log(name: "not_a_kernel")
  return f
}

struct Effects {
  func wave(_ t: Float) -> Shader { ShaderLibrary.bundle(.module).wave(.float(t)) }
  func plain() -> Shader { ShaderLibrary.plain() }
  var ripple: ShaderFunction { ShaderLibrary.default.ripple }
  func dynamic() -> ShaderFunction { ShaderLibrary[dynamicMember: "dyn"] }
  func built() -> ShaderFunction { ShaderFunction(library: .default, name: "built") }
  func other() -> Any { OtherLibrary.default.ripple }
}
`

// The names given to Metal's API and SwiftUI's shader library are recorded on the
// symbol that writes them, and no other string is.
func TestSwiftMetalFunctionNames(t *testing.T) {
	files := map[string]string{"App/Host.swift": metalHostSwift, "App/Shaders.metal": "kernel void scale_values() {}\n"}
	ff := extractRepo(t, files)
	for name, want := range map[string][]string{
		"App.compute":         {"scale_values", "with_constants"},
		"App.Effects.wave":    {"wave"},
		"App.Effects.plain":   {"plain"},
		"App.Effects.ripple":  {"ripple"},
		"App.Effects.dynamic": {"dyn"},
		"App.Effects.built":   {"built"},
		"App.Effects.other":   nil,
	} {
		if got := metalFunctionsOf(ff, name); !slices.Equal(got, want) {
			t.Errorf("%s names %v, want %v", name, got, want)
		}
	}
	delete(files, "App/Shaders.metal")
	if got := metalFunctionsOf(extractRepo(t, files), "App.compute"); got != nil {
		t.Errorf("without shaders compute names %v", got)
	}
}

// A parameter handed on to Metal's API names a function where its argument is written:
// through a free function, an init, a superclass's init and a library of one's own.
// A parameter's default value counts, and one that goes nowhere does not.
func TestSwiftMetalFunctionNamesThroughParameters(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"App/Shaders.metal": "fragment half4 sepia() { return 0; }\n",
		"App/Pipeline.swift": `func makeState(_ library: MTLLibrary, vertexName: String, fragmentName f: String, label: String) -> Any? {
  _ = library.makeFunction(name: vertexName)
  return library.makeFunction(name: f)
}
class Operation {
  init(fragmentFunctionName: String, vertexFunctionName: String = "quad", operationName: String) {
    state = makeState(lib, vertexName: vertexFunctionName, fragmentName: fragmentFunctionName, label: operationName)
  }
}
`,
		"App/Filters.swift": `class Sepia: Operation {
  init() { super.init(fragmentFunctionName: "sepia", operationName: "Sepia Filter") }
}
struct Host {
  func blur() -> Any { Operation(fragmentFunctionName: "blur", operationName: "Blur") }
  func wrapped() -> Any { EffectsLibrary.glow(.float(1)) }
  func subscripted() -> Any { EffectsLibrary[dynamicMember: "spin"] }
  func elsewhere() -> Any { OtherLibrary.glow(.float(1)) }
}
enum EffectsLibrary {
  static subscript(dynamicMember name: String) -> ShaderFunction { ShaderLibrary.bundle(.module)[dynamicMember: name] }
}
`,
	})
	for name, want := range map[string][]string{
		"App.Sepia.init()":     {"sepia"},
		"App.Host.blur":        {"blur"},
		"App.Host.wrapped":     {"glow"},
		"App.Host.subscripted": {"spin"},
		"App.Host.elsewhere":   nil,
		"App.makeState":        nil,
		"App.Operation.init(fragmentFunctionName:vertexFunctionName:operationName:)": {"quad"},
	} {
		if got := metalFunctionsOf(ff, name); !slices.Equal(got, want) {
			t.Errorf("%s names %v, want %v", name, got, want)
		}
	}
}
