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
