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
		if f.PropString(facts.PropMetalStage) != stage || f.PropString("language") != langMetal {
			t.Errorf("%s = stage %q language %q, want %q metal", name, f.PropString(facts.PropMetalStage), f.PropString("language"), stage)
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
	if got, _ := f.PropAny(facts.PropMetalHostNames).([]string); !slices.Equal(got, []string{"kernel_mul_f16", "kernel_mul_f32"}) {
		t.Errorf("kernel_mul host names = %v", f.PropAny(facts.PropMetalHostNames))
	}
	if f.PropString(facts.PropMetalStage) != "kernel" {
		t.Errorf("kernel_mul stage = %q", f.PropString(facts.PropMetalStage))
	}
	if g := syms["k.impl"]; g.PropAny(facts.PropMetalHostNames) != nil || g.PropString(facts.PropMetalStage) != "" {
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
		if syms[n].PropString(facts.PropMetalStage) == "" {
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

// A header only shaders reach, or that only Metal compiles, is Metal. One the host
// includes as well stays C and a shader's call into it resolves; a Metal function the
// C grammar cannot read behind its guard is Metal's.
func TestMetalHeaders(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"src/host.c":         "#include \"shared.h\"\nint host(void) { return limit(1); }\n",
		"src/shared.h":       "#ifdef __METAL_VERSION__\n#include <metal_stdlib>\nusing namespace metal;\n#endif\nstatic inline int limit(int x) { return x; }\n",
		"src/fx/noise.h":     "float noise(thread float3 &p) { return p.x; }\n",
		"src/fx/jit.h":       "#include \"deep.h\"\n[[kernel]] void jit_copy(device int *x [[buffer(0)]]) { deep(1); }\n",
		"src/fx/deep.h":      "int deep(int x) { return x; }\n",
		"src/fx/types.metal": "float ramp(float x) { return x; }\n",
		"src/fx/a.metal": "#include <metal_stdlib>\n#include \"noise.h\"\n#include \"../shared.h\"\n#include \"types.metal\"\n" +
			"kernel void a(uint i [[thread_position_in_grid]]) { float3 p; noise(p); limit(2); ramp(1.0); }\n",
	})
	syms := metalSymbols(ff)
	for name, lang := range map[string]string{
		"src/fx.noise": langMetal, "src/fx.jit_copy": langMetal, "src/fx.deep": langMetal,
		"src.host": langC,
	} {
		if got := syms[name].PropString("language"); got != lang {
			t.Errorf("%s is %q, want %q", name, got, lang)
		}
	}
	n := 0
	limit := ""
	for _, f := range ff {
		if f.Kind == facts.KindSymbol && f.File == "src/shared.h" {
			n++
			limit = f.Name
			if f.PropString("language") != langC {
				t.Errorf("%s is %q", f.Name, f.PropString("language"))
			}
		}
	}
	if n != 1 {
		t.Fatalf("shared.h declares %d symbols, want 1", n)
	}
	want := []string{limit, "src/fx.noise", "src/fx.ramp"}
	slices.Sort(want)
	if got := callTargets(syms["src/fx.a"]); !slices.Equal(got, want) {
		t.Errorf("a calls %v, want %v", got, want)
	}
	if got := callTargets(syms["src.host"]); !slices.Equal(got, []string{limit}) {
		t.Errorf("host calls %v", got)
	}
}

// Two shaders of a module that declare one name are two symbols, each called by its
// own file; a file that declares neither calls the one it includes, or none.
func TestMetalSameNameInTwoFiles(t *testing.T) {
	const shade = "struct Out { float4 p; };\nfloat tone(float x) { return x; }\nfragment half4 shade(float4 in [[stage_in]]) { return half4(tone(1.0)); }\n"
	for dir, files := range map[string]map[string]string{
		"Sources/Lib": {
			"Package.swift":                 "import PackageDescription\nlet package = Package(name: \"K\", targets: [.target(name: \"Lib\")])\n",
			"Sources/Lib/Lib.swift":         "func f() {}\n",
			"Sources/Lib/A/Shaders.metal":   shade,
			"Sources/Lib/B/Shaders.metal":   shade,
			"Sources/Lib/C/Includes.metal":  "#include \"../A/Shaders.metal\"\nkernel void inc(uint i [[thread_position_in_grid]]) { tone(1.0); }\n",
			"Sources/Lib/C/Unrelated.metal": "kernel void alone(uint i [[thread_position_in_grid]]) { tone(1.0); }\n",
		},
	} {
		syms := metalSymbols(extractProject(t, files))
		for _, d := range []string{"A", "B"} {
			q := "@" + d + "_Shaders_metal"
			f, ok := syms[dir+".shade"+q]
			if !ok {
				t.Fatalf("no %s.shade%s", dir, q)
			}
			if f.PropString(facts.PropMetalStage) != "fragment" {
				t.Errorf("shade%s = %v", q, f.Props)
			}
			if got := callTargets(f); !slices.Equal(got, []string{dir + ".tone" + q}) {
				t.Errorf("shade%s calls %v", q, got)
			}
			if _, ok := syms[dir+".Out"+q]; !ok {
				t.Errorf("no %s.Out%s", dir, q)
			}
		}
		if got := callTargets(syms[dir+".inc"]); !slices.Equal(got, []string{dir + ".tone@A_Shaders_metal"}) {
			t.Errorf("inc calls %v", got)
		}
		if got := callTargets(syms[dir+".alone"]); len(got) != 0 {
			t.Errorf("alone calls %v, want none", got)
		}
	}
}

// A function with a stage is entered from the host; a helper is not. A function given
// to a kernel's instantiation is one it calls, and a type a function's lines name is
// one it uses.
func TestMetalEntryPointsAndTypeUses(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"s/types.metal": "struct Varying { float4 p; };\nstruct Unused { float x; };\n",
		"s/draw.metal": "#include \"types.metal\"\n// Unused in a comment\nstruct Light { float4 c; };\n" +
			"struct Scene { Light light; };\n" +
			"vertex Varying vert(constant Scene &scene [[buffer(0)]]) { Varying out; return out; }\n" +
			"float unpack(float x) { return x; }\nfloat helper(float x) { return x; }\n" +
			"template <float (*fn)(float)> kernel void apply(device float *x [[buffer(0)]]) { x[0] = fn(x[0]); }\n" +
			"template [[host_name(\"apply_unpack\")]] kernel void apply<unpack>(device float *x);\n",
	})
	syms := metalSymbols(ff)
	names := func(sym string) []string {
		var out []string
		for _, r := range syms[sym].Relations {
			// A declaration without arguments default-constructs, as in C++.
			if r.Kind == facts.RelNames || r.Kind == facts.RelInstantiates {
				out = append(out, r.Target)
			}
		}
		slices.Sort(out)
		return out
	}
	if got := names("s.vert"); !slices.Equal(got, []string{"s.Scene", "s.Varying"}) {
		t.Errorf("vert names %v", got)
	}
	if got := names("s.Scene"); !slices.Equal(got, []string{"s.Light"}) {
		t.Errorf("Scene names %v", got)
	}
	for sym, root := range map[string]string{"s.vert": rootMetal, "s.apply": rootMetal, "s.helper": "", "s.unpack": ""} {
		if got := syms[sym].PropString(facts.PropFrameworkRoot); got != root {
			t.Errorf("%s root = %q, want %q", sym, got, root)
		}
	}
	if got := callTargets(syms["s.apply"]); !slices.Equal(got, []string{"s.unpack"}) {
		t.Errorf("apply calls %v", got)
	}
	for _, f := range ff {
		for _, r := range f.Relations {
			if r.Target == "s.Unused" && r.Kind == facts.RelNames {
				t.Errorf("%s names Unused", f.Name)
			}
		}
	}
}
