package cppextractor

import (
	"slices"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func metalSymbols(ff []facts.Fact) map[string]facts.Fact {
	out := map[string]facts.Fact{}
	for _, f := range ff {
		if f.Kind == facts.KindSymbol {
			out[f.Name] = f
		}
	}
	return out
}

func callTargets(f facts.Fact) []string {
	var out []string
	for _, r := range f.Relations {
		if r.Kind == facts.RelCalls {
			out = append(out, r.Target)
		}
	}
	slices.Sort(out)
	return out
}

const scaleMetal = `#include <metal_stdlib>
using namespace metal;

float scaled(float value, float factor) { return value * factor; }

kernel void scale_values(device float *values [[buffer(0)]],
                         constant float &factor [[buffer(1)]],
                         uint index [[thread_position_in_grid]]) {
  values[index] = scaled(clamp(values[index], 0.0, 1.0), factor);
}

vertex VertexOut
quad_vertex(uint vid [[vertex_id]]) { return VertexOut(); }

fragment half4 quad_fragment(VertexOut in [[stage_in]], texture2d<half, access::read> t [[texture(0)]]) {
  return t.read(uint2(in.position.xy));
}

[[ stitchable ]] half4 tint(float2 p, half4 c) { return c; }

[[kernel]] void bracketed(threadgroup float *x) {}
`

// Functions and the calls between them are read; a function carries its stage; the
// standard library and the built-in types are no calls.
func TestMetalFunctionsStagesAndCalls(t *testing.T) {
	ff := extractProject(t, map[string]string{"Shaders/Scale.metal": scaleMetal})
	syms := metalSymbols(ff)
	for name, stage := range map[string]string{
		"scaled": "", "scale_values": "kernel", "quad_vertex": "vertex",
		"quad_fragment": "fragment", "tint": "stitchable", "bracketed": "kernel",
	} {
		f, ok := syms["Shaders."+name]
		if !ok {
			t.Fatalf("no Shaders.%s", name)
		}
		if f.PropString(propMetalStage) != stage || f.PropString("language") != langMetal {
			t.Errorf("%s = stage %q language %q, want %q metal", name, f.PropString(propMetalStage), f.PropString("language"), stage)
		}
		if f.PropAny("io_direct") != nil || f.PropAny("performs_io") != nil {
			t.Errorf("%s does I/O: %v", name, f.Props)
		}
	}
	if got := callTargets(syms["Shaders.scale_values"]); !slices.Equal(got, []string{"Shaders.scaled"}) {
		t.Errorf("scale_values calls %v", got)
	}
	if f := syms["Shaders.scale_values"]; f.Line != 6 || f.EndLine != 10 {
		t.Errorf("scale_values spans %d-%d", f.Line, f.EndLine)
	}
	if n := len(callTargets(syms["Shaders.quad_fragment"])); n != 0 {
		t.Errorf("quad_fragment calls %v", callTargets(syms["Shaders.quad_fragment"]))
	}
}

// An explicit instantiation's host_name belongs to the template it instantiates, not
// to a template among its arguments.
func TestMetalHostNames(t *testing.T) {
	ff := extractProject(t, map[string]string{"k/mul.metal": `
template <typename T> void impl(device T *x) {}
template <typename T, int N>
kernel void kernel_mul(device T *x [[buffer(0)]]) { impl<T>(x); }
typedef decltype(kernel_mul<float, 1>) kernel_mul_t;
template [[host_name("kernel_mul_f32")]] kernel kernel_mul_t kernel_mul<float, 1>;
template [[host_name("kernel_mul_f16")]] kernel kernel_mul_t kernel_mul<fn<impl<half>>, 2>;
`})
	syms := metalSymbols(ff)
	f := syms["k.kernel_mul"]
	if got, _ := f.PropAny(propHostNames).([]string); !slices.Equal(got, []string{"kernel_mul_f16", "kernel_mul_f32"}) {
		t.Errorf("kernel_mul host names = %v", f.PropAny(propHostNames))
	}
	if f.PropString(propMetalStage) != "kernel" {
		t.Errorf("kernel_mul stage = %q", f.PropString(propMetalStage))
	}
	if g := syms["k.impl"]; g.PropAny(propHostNames) != nil || g.PropString(propMetalStage) != "" {
		t.Errorf("impl = %v", g.Props)
	}
}

// A directive inside a parameter list, and comments and names that look like
// qualifiers, do not lose a function.
func TestMetalMaskEdges(t *testing.T) {
	src := `// kernel void commented(
/* fragment half4 also() */
struct Ring { float device_scale; void set() device { x.thread = 1; } };
fragment float4 lit(VertexData in [[stage_in]],
#include "Chunks/Textures.metal"
#if SHADOWS
    constant Shadow &shadow [[buffer(2)]],
#endif
    constant Uniforms &u [[buffer(0), function_constant(has_u)]])
{ return in.color; }
kernel void after(array<device float *, 4> p [[buffer(0)]]) {}
`
	masked, marks := maskMetal([]byte(src))
	if len(masked) != len(src) || strings.Count(string(masked), "\n") != strings.Count(src, "\n") {
		t.Fatal("the mask moved a position")
	}
	var names []string
	for _, m := range marks {
		names = append(names, m.stage+" "+m.name)
	}
	if !slices.Equal(names, []string{"fragment lit", "kernel after"}) {
		t.Errorf("marks = %v", names)
	}
	syms := metalSymbols(extractProject(t, map[string]string{"s/a.metal": src}))
	for _, n := range []string{"s.lit", "s.after"} {
		if syms[n].PropString(propMetalStage) == "" {
			t.Errorf("%s = %v", n, syms[n].Props)
		}
	}
}

// Metal and C++ resolve apart: a shader of a C++ function's name neither takes nor
// makes ambiguous a C++ call, and a Metal call reaches no .cpp definition.
func TestMetalAndCppDoNotResolveIntoEachOther(t *testing.T) {
	cpp := map[string]string{
		"src/host.cpp":      "#include \"quant/q.h\"\nint run() { return quantize(1) + only_metal(2); }\n",
		"src/quant/q.h":     "int quantize(int x);\n",
		"src/quant/q.cpp":   "int quantize(int x) { return x; }\n",
		"src/quant/cpu.cpp": "int cpu_only(int x) { return x; }\n",
	}
	base := metalSymbols(extractProject(t, cpp))
	cpp["src/q.metal"] = "int quantize(int x) { return x; }\nint only_metal(int x) { return x; }\nkernel void k() { quantize(cpu_only(1)); }\n"
	syms := metalSymbols(extractProject(t, cpp))
	if got := callTargets(syms["src.k"]); !slices.Equal(got, []string{"src.quantize"}) {
		t.Errorf("k calls %v, want the Metal quantize alone", got)
	}
	want := slices.DeleteFunc(callTargets(base["src.run"]), func(s string) bool { return s == "src.only_metal" })
	if got := callTargets(syms["src.run"]); !slices.Equal(got, want) || !slices.Contains(got, "src/quant.quantize") {
		t.Errorf("run calls %v, want %v", got, want)
	}
}

// A shader in a SwiftPM target is in the target's module, whose fact the manifest's
// extractor emits; one outside a package has its directory's. Shaders and a bare
// header make no C project.
func TestMetalModules(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"Package.swift":             "import PackageDescription\nlet package = Package(name: \"K\", targets: [.target(name: \"Lib\", exclude: [\"Shaders.metal\"])])\n",
		"Sources/Lib/Lib.swift":     "func f() {}\n",
		"Sources/Lib/Shaders.metal": scaleMetal,
		"Sources/Lib/Fx/Blur.metal": "kernel void blur() {}\n",
		"App/Glow.metal":            "kernel void glow() {}\n",
		"App/Bridging-Header.h":     "int bridged(void);\n",
	})
	syms := metalSymbols(ff)
	for _, n := range []string{"Sources/Lib.scale_values", "Sources/Lib.blur", "App.glow"} {
		if _, ok := syms[n]; !ok {
			t.Errorf("no %s", n)
		}
	}
	if _, ok := syms["App.bridged"]; ok {
		t.Error("a bare header beside shaders was read as C")
	}
	var modules []string
	for _, f := range ff {
		if f.Kind == facts.KindModule {
			modules = append(modules, f.Name+" "+f.PropString("language"))
		}
	}
	if !slices.Equal(modules, []string{"App metal"}) {
		t.Errorf("modules = %v, want App alone", modules)
	}
}
