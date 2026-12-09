package cppextractor

import (
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A header under include/ declares what a source under src/ defines: the two are
// one function, and a caller that includes only the header calls the definition.
// A free function bears the definition's name, a member its class's.

func countNamed(ff []facts.Fact, name string) int {
	n := 0
	for _, f := range ff {
		if f.Kind == facts.KindSymbol && f.Name == name {
			n++
		}
	}
	return n
}

func TestCppSplitDeclarationJoinsItsDefinition(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"include/api.hpp": "int Api_Init(int flags);\nnamespace ns { class Engine { public: void Start(); }; }\n",
		"src/api.cc":      "#include \"api.hpp\"\nint Api_Init(int flags) { return flags; }\nnamespace ns { void Engine::Start() {} }\n",
		"bin/main.cc":     "#include \"api.hpp\"\nint main() { ns::Engine e; e.Start(); return Api_Init(0); }\n",
		"other/other.cc":  "int Helper() { return 1; }\n",
	})
	if n := countNamed(ff, "include.Api_Init"); n != 0 {
		t.Errorf("the declaration should be joined with its definition, got %d facts", n)
	}
	def := mustFact(t, ff, "src.Api_Init")
	if !def.PropBool("has_body") || def.File != "src/api.cc" {
		t.Errorf("the definition keeps its place, got %+v", def)
	}
	main := mustFact(t, ff, "bin.main")
	for _, want := range []string{"src.Api_Init", "include.ns::Engine::Start"} {
		if !hasRelation(main, facts.RelCalls, want) {
			t.Errorf("main should call %s, got %+v", want, main.Relations)
		}
	}
	// A member keeps the name its class gives it, and the definition's place.
	if n := countNamed(ff, "src.ns::Engine::Start"); n != 0 {
		t.Errorf("the method's definition should be joined with its prototype, got %d facts", n)
	}
	if start := mustFact(t, ff, "include.ns::Engine::Start"); start.File != "src/api.cc" || !start.PropBool("has_body") {
		t.Errorf("the joined member should be at its definition, got %+v", start)
	}
}

func TestCppSplitDeclarationWithTwoDefinitionsStaysApart(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"include/api.h": "int Api_Init(int flags);\n",
		"src/a/api.cc":  "#include \"api.h\"\nint Api_Init(int flags) { return flags; }\n",
		"src/b/api.cc":  "#include \"api.h\"\nint Api_Init(int flags) { return 0; }\n",
	})
	if n := countNamed(ff, "include.Api_Init"); n != 1 {
		t.Errorf("two definitions are two candidates: the declaration stays, got %d", n)
	}
}

func TestCppSplitDeclarationNeedsTheHeaderInSight(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"include/api.h":      "int Api_Init(int flags);\n",
		"vendor/lib/impl.cc": "int Api_Init(int flags) { return flags; }\n",
	})
	if n := countNamed(ff, "include.Api_Init"); n != 1 {
		t.Errorf("a definition whose file cannot include the header is another program's, got %d", n)
	}
}

func TestCppPrototypeBesideItsCallersJoinsTheDefinitionItReaches(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"geo/model.h":        "class Entity {};\n",
		"geo/arrays.cc":      "#include \"model.h\"\nunsigned ColorOf(Entity *e) { return 1; }\nunsigned SizeOf(Entity *e) { return 2; }\n",
		"graphics/arch.h":    "#include \"model.h\"\nextern unsigned SizeOf(Entity *e);\n",
		"graphics/draw.cc":   "#include \"arch.h\"\nextern unsigned ColorOf(Entity *e);\nvoid Draw(Entity *e) { ColorOf(e); SizeOf(e); }\n",
		"tools/unrelated.cc": "extern unsigned ColorOf(Entity *e);\nvoid Other(Entity *e) { ColorOf(e); }\n",
		"pal/pal.h":          "inline int Cas(int x) { return x; }\n",
		"win/intrin.h":       "#include \"../pal/pal.h\"\nextern int Cas(int x);\n",
	})
	if n := countNamed(ff, "graphics.ColorOf"); n != 0 {
		t.Errorf("a prototype where it is called is the definition's, got %d facts", n)
	}
	if n := countNamed(ff, "graphics.SizeOf"); n != 0 {
		t.Errorf("a header's prototype whose directory reaches the definition is the definition's, got %d facts", n)
	}
	draw := mustFact(t, ff, "graphics.Draw")
	for _, want := range []string{"geo.ColorOf", "geo.SizeOf"} {
		if !hasRelation(draw, facts.RelCalls, want) {
			t.Errorf("Draw should call %s, got %+v", want, draw.Relations)
		}
	}
	if n := countNamed(ff, "win.Cas"); n != 1 {
		t.Errorf("a header's inline definition is another platform's, not the prototype's, got %d", n)
	}
	if n := countNamed(ff, "tools.ColorOf"); n != 1 {
		t.Errorf("a source file that reaches nothing of the definition's keeps its prototype, got %d", n)
	}
}

// Generic code includes every architecture's header of a name through an include
// the build configures (<asm/preempt.h>): each architecture's prototype is of the
// one definition that generic code has.
func TestCppArchitecturePrototypeJoinsTheGenericDefinition(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"include/linux/preempt.h":                "#include <asm/preempt.h>\n",
		"arch/arm64/include/asm/preempt.h":       "void preempt_schedule(void);\n",
		"arch/s390/include/asm/preempt.h":        "void preempt_schedule(void);\n",
		"kernel/sched/core.c":                    "#include <linux/preempt.h>\nvoid preempt_schedule(void) {}\n",
		"tools/other/stub.h":                     "void preempt_schedule(void);\n",
		"include/linux/io.h":                     "#include <asm/io.h>\n",
		"arch/arm/include/asm/io.h":              "void __raw_readsl(const void *a, void *d, int n);\n",
		"arch/sh/include/asm/io.h":               "#define IO_SPACE_LIMIT 0xffffffff\n",
		"arch/sh/lib/io.c":                       "#include <linux/io.h>\nvoid __raw_readsl(const void *a, void *d, int n) {}\n",
		"arch/x86/include/asm/pvclock.h":         "#include <linux/types.h>\n",
		"tools/arch/x86/include/asm/pvclock.h":   "unsigned char pvclock_read_flags(void *src);\n",
		"include/linux/mm.h":                     "#include <asm/page.h>\n",
		"arch/alpha/include/asm/page.h":          "void clear_page(void *page);\n",
		"tools/include/asm/page.h":               "#define PAGE_SIZE 4096\n",
		"arch/sparc/include/asm/page.h":          "#define PAGE_SHIFT 13\n",
		"arch/mips/mm/page.c":                    "#include <linux/mm.h>\nvoid clear_page(void *page) {}\n",
		"arch/x86/kernel/pvclock.c":              "#include <asm/pvclock.h>\nunsigned char pvclock_read_flags(void *src) { return 0; }\n",
		"include/linux/slab.h":                   "#include <asm/slab.h>\n",
		"arch/arm64/include/asm/slab.h":          "#define SLAB_ALIGN 64\n",
		"tools/include/asm/slab.h":               "void kmem_cache_free(void *c, void *p);\n",
		"arch/s390/include/asm/slab.h":           "#define SLAB_ALIGN 256\n",
		"mm/slub.c":                              "#include <linux/slab.h>\nvoid kmem_cache_free(void *c, void *p) {}\n",
		"include/linux/mman.h":                   "#include <asm/mman.h>\n",
		"arch/x86/include/asm/mman.h":            "#define MAP_32BIT 0x40\n",
		"arch/arm64/include/asm/mman.h":          "#define PROT_BTI 0x10\n",
		"tools/arch/x86/include/asm/mman.h":      "int slab_is_available(void);\n",
		"tools/arch/arm64/include/asm/mman.h":    "#define PROT_BTI 0x10\n",
		"mm/slab_common.c":                       "#include <linux/mman.h>\nint slab_is_available(void) { return 1; }\n",
		"include/linux/list.h":                   "#include <asm/barrier.h>\n",
		"arch/x86/include/asm/barrier.h":         "#define mb() asm volatile(\"mfence\")\n",
		"arch/arm64/include/asm/barrier.h":       "#define mb() asm volatile(\"dmb\")\n",
		"arch/s390/include/asm/barrier.h":        "#define mb() asm volatile(\"bcr\")\n",
		"tools/include/asm/barrier.h":            "void cma_release(void *p);\n",
		"tools/virtio/asm/barrier.h":             "#define mb() __sync_synchronize()\n",
		"mm/cma.c":                               "#include <linux/list.h>\nvoid cma_release(void *p) {}\n",
		"include/linux/spinlock.h":               "#include <asm/spinlock.h>\n",
		"arch/hexagon/include/asm/spinlock.h":    "#include <asm/barrier.h>\n",
		"arch/x86/include/asm/spinlock.h":        "#define arch_spin_relax() cpu_relax()\n",
		"tools/arch/riscv/include/asm/barrier.h": "void debug_vm_pgtable(void);\n",
		"tools/arch/x86/include/asm/barrier.h":   "#define mb() asm volatile(\"mfence\")\n",
		"mm/debug_vm_pgtable.c":                  "#include <linux/spinlock.h>\nvoid debug_vm_pgtable(void) {}\n",
		"include/crypto/aes.h":                   "int ce_aes_expandkey(void *ctx);\n",
		"arch/arm64/include/asm/aes-impl.h":      "int ce_aes_expandkey(void *ctx) { return 0; }\n",
		"arch/x86/include/asm/aes-impl.h":        "#define AES_X86 1\n",
		"lib/crypto/aes.c":                       "#include <crypto/aes.h>\n#include <asm/aes-impl.h>\nint aes_init(void *ctx) { return ce_aes_expandkey(ctx); }\n",
		"include/pal/pal.h":                      "inline int PalCas(int x) { return x; }\n",
		"minipal/minipal.h":                      "extern int PalCas(int x);\n",
		"vm/use.c":                               "#include \"../minipal/minipal.h\"\n#include \"../include/pal/pal.h\"\nint use(void) { return PalCas(1); }\n",
	})
	for _, arch := range []string{"arch/arm64/include/asm", "arch/s390/include/asm"} {
		if n := countNamed(ff, arch+".preempt_schedule"); n != 0 {
			t.Errorf("%s's prototype is kernel/sched's definition, got %d facts", arch, n)
		}
	}
	if n := countNamed(ff, "arch/arm/include/asm.__raw_readsl"); n != 1 {
		t.Errorf("arch/sh is built with its own <asm/io.h>, not arm's, got %d", n)
	}
	if n := countNamed(ff, "arch/alpha/include/asm.clear_page"); n != 1 {
		t.Errorf("arch/mips is built with none of alpha's headers, got %d", n)
	}
	if n := countNamed(ff, "tools/arch/x86/include/asm.slab_is_available"); n != 1 {
		t.Errorf("the tools tree's copies of the architectures' headers are not the kernel's, got %d", n)
	}
	if n := countNamed(ff, "tools/include/asm.cma_release"); n != 1 {
		t.Errorf("the architectures' family of <asm/barrier.h>, not the tools tree's, got %d", n)
	}
	if n := countNamed(ff, "tools/arch/riscv/include/asm.debug_vm_pgtable"); n != 1 {
		t.Errorf("hexagon's <asm/barrier.h> is none of the tools tree's, got %d", n)
	}
	if n := countNamed(ff, "tools/include/asm.kmem_cache_free"); n != 1 {
		t.Errorf("a lone copy in the tools tree is no architecture's header, got %d", n)
	}
	if n := countNamed(ff, "tools/arch/x86/include/asm.pvclock_read_flags"); n != 1 {
		t.Errorf("the tools tree's copy of a header is not the kernel's, got %d", n)
	}
	if n := countNamed(ff, "include/crypto.ce_aes_expandkey"); n != 0 {
		t.Errorf("a header's definition joins the prototype its includer reads with it, got %d", n)
	}
	if n := countNamed(ff, "minipal.PalCas"); n != 1 {
		t.Errorf("a header every build reads defines another platform's function, got %d", n)
	}
	if n := countNamed(ff, "tools/other.preempt_schedule"); n != 1 {
		t.Errorf("a header nothing of the definition's may include keeps its prototype, got %d", n)
	}
}

func TestCppSplitDeclarationOfAnotherSignatureStaysApart(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"include/api.h": "int Api_Init(double flags);\n",
		"src/api.cc":    "#include \"api.h\"\nint Api_Init(int flags) { return flags; }\n",
	})
	if n := countNamed(ff, "include.Api_Init"); n != 1 {
		t.Errorf("an overload with no definition stays a declaration, got %d", n)
	}
}

func TestCppSplitDeclarationLeavesADefinitionItsOwnDirectoryDeclares(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"mesh/tet.h":        "class Tet { public: void Out(const char *f); };\n",
		"mesh/tet.cpp":      "#include <tet.h>\nvoid Tet::Out(const char *f) {}\n",
		"contrib/hxt/tet.h": "class Tet { public: void Out(const char *f); };\n",
		"contrib/hxt/a.cpp": "#include \"tet.h\"\nint a() { return 0; }\n",
	})
	if out := mustFact(t, ff, "mesh.Tet::Out"); out.File != "mesh/tet.cpp" {
		t.Errorf("the definition stays with its own header's declaration, got %+v", out)
	}
	if n := countNamed(ff, "contrib/hxt.Tet::Out"); n != 1 {
		t.Errorf("a vendored copy's declaration stays its own, got %d", n)
	}
}
