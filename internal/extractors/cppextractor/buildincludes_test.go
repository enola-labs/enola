package cppextractor

import (
	"slices"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func TestCMakeIncludeDirs(t *testing.T) {
	src := []byte(`# include_directories(commented/out)
if(ENABLE_NETGEN)
  include_directories(contrib/Netgen contrib/Netgen/libsrc/include)
endif()
target_include_directories(mtmd PUBLIC .
  PRIVATE ${CMAKE_CURRENT_SOURCE_DIR}/impl
  INTERFACE "$<BUILD_INTERFACE:${PROJECT_SOURCE_DIR}/include>" $<INSTALL_INTERFACE:include>)
include_directories(SYSTEM ${CMAKE_SOURCE_DIR}/third_party/fmt/include ${UNKNOWN}/x /usr/include ../../../outside)
`)
	dirs, targets, _ := cmakeIncludeDirs(src, "tools/mtmd", cmakeVars(nil, nil, "tools/mtmd", "tools", nil))
	wantDirs := []string{"?tools/mtmd/contrib/Netgen", "?tools/mtmd/contrib/Netgen/libsrc/include", "third_party/fmt/include"}
	wantTargets := []string{"tools/mtmd", "tools/mtmd/impl", "tools/include"}
	if !slices.Equal(dirs, wantDirs) || !slices.Equal(targets, wantTargets) {
		t.Errorf("cmakeIncludeDirs = %q, %q, want %q, %q", dirs, targets, wantDirs, wantTargets)
	}
}

func TestKbuildIncludeDirs(t *testing.T) {
	src := []byte(`obj-$(CONFIG_SPARX5_SWITCH) += sparx5-switch.o
sparx5-switch-y := sparx5_main.o \
	sparx5_fdma.o
ccflags-y += -I$(srctree)/drivers/net/ethernet/microchip/fdma
ccflags-$(CONFIG_DEBUG) += -DDEBUG -I $(src)/debug
CFLAGS_trace.o := -I$(src)
subdir-ccflags-y += -I$(srctree)/$(src)/include \
	-Iarch/x86/include
KBUILD_CFLAGS += -I$(srctree)/include
CFLAGS += -Ilocal
`)
	here, below := kbuildIncludeDirs(src, "drivers/net/ethernet/microchip/sparx5")
	wantHere := []string{"drivers/net/ethernet/microchip/fdma", "drivers/net/ethernet/microchip/sparx5/debug",
		"drivers/net/ethernet/microchip/sparx5"}
	wantBelow := []string{"drivers/net/ethernet/microchip/sparx5/include", "arch/x86/include"}
	if !slices.Equal(here, wantHere) || !slices.Equal(below, wantBelow) {
		t.Errorf("kbuildIncludeDirs = %q, %q, want %q, %q", here, below, wantHere, wantBelow)
	}
}

// A bare <meshing.hpp> names a project header only through an include directory
// the build declares; without one it stays the toolchain's.
func TestBareAngleIncludeResolvesThroughDeclaredIncludeDirectory(t *testing.T) {
	files := map[string]string{
		"contrib/Netgen/libsrc/include/meshing.hpp": "#include \"../meshing/meshing.hpp\"\n",
		"contrib/Netgen/libsrc/meshing/meshing.hpp": `double GetTime();`,
		"contrib/Netgen/libsrc/meshing/timer.cpp":   "#include \"meshing.hpp\"\n" + `double GetTime() { return 0; }`,
		"contrib/Netgen/libsrc/csg/genmesh.cpp":     "#include <meshing.hpp>\n" + `void Generate() { GetTime(); }`,
	}
	before := extractProject(t, files)
	if g := mustFact(t, before, "contrib/Netgen/libsrc/csg.Generate"); hasRelation(g, facts.RelCalls, "contrib/Netgen/libsrc/meshing.GetTime") {
		t.Errorf("with no build file, <meshing.hpp> is the toolchain's, got %+v", g.Relations)
	}
	files["CMakeLists.txt"] = "if(ENABLE_NETGEN)\n  include_directories(contrib/Netgen/libsrc/include)\nendif()\n"
	after := extractProject(t, files)
	if g := mustFact(t, after, "contrib/Netgen/libsrc/csg.Generate"); !hasRelation(g, facts.RelCalls, "contrib/Netgen/libsrc/meshing.GetTime") {
		t.Errorf("CMake puts libsrc/include on the include path, got %+v", g.Relations)
	}
}

// A Kbuild ccflags-y -I directory serves its own directory, not a sibling.
func TestKbuildIncludeDirectoryServesItsDirectory(t *testing.T) {
	files := map[string]string{
		"drivers/mchp/fdma/fdma_api.h":  `int fdma_init(void);`,
		"drivers/mchp/fdma/fdma_api.c":  "#include \"fdma_api.h\"\n" + `int fdma_init(void) { return 0; }`,
		"drivers/mchp/sparx5/main.c":    "#include <fdma_api.h>\n" + `void probe(void) { fdma_init(); }`,
		"drivers/mchp/lan966x/main.c":   "#include <fdma_api.h>\n" + `void attach(void) { fdma_init(); }`,
		"drivers/mchp/sparx5/Makefile":  "obj-y += main.o\nccflags-y += -I$(srctree)/drivers/mchp/fdma\n",
		"drivers/mchp/lan966x/Makefile": "obj-y += main.o\n",
		"tools/fdma/fdma_api.h":         `int fdma_probe(void);`,
	}
	ff := extractProject(t, files)
	if p := mustFact(t, ff, "drivers/mchp/sparx5.probe"); !hasRelation(p, facts.RelCalls, "drivers/mchp/fdma.fdma_init") {
		t.Errorf("sparx5's Makefile adds fdma to its include path, got %+v", p.Relations)
	}
	if a := mustFact(t, ff, "drivers/mchp/lan966x.attach"); hasRelation(a, facts.RelCalls, "drivers/mchp/fdma.fdma_init") {
		t.Errorf("lan966x's Makefile adds no include directory, and two headers have the name, got %+v", a.Relations)
	}
}

// An include directory the build configures per architecture (-I$(src)/$(SRCARCH))
// makes each architecture's header a candidate, and each sees what its includer
// included before it.
func TestArchitectureIncludeDirectorySeesItsIncluder(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"lib/crypto/Makefile":     "obj-y += aes.o\nCFLAGS_aes.o += -I$(src)/$(SRCARCH)\n",
		"include/crypto/aes.h":    `static inline int aes_check_keylen(int k) { return k; }`,
		"lib/crypto/aes.c":        "#include <crypto/aes.h>\n#include \"aes.h\" /* $(SRCARCH)/aes.h */\n",
		"lib/crypto/arm64/aes.h":  `static inline int ce_aes_expandkey(int k) { return aes_check_keylen(k); }`,
		"lib/crypto/x86/aes.h":    `static inline int aesni_expandkey(int k) { return aes_check_keylen(k); }`,
		"drivers/other/aes.h":     `static inline int other_key(int k) { return aes_check_keylen(k); }`,
		"drivers/other/main.c":    "#include \"aes.h\"\n",
		"tools/crypto/aes_test.c": "#include \"aes.h\"\n",
	})
	for _, name := range []string{"lib/crypto/arm64.ce_aes_expandkey@aes_h", "lib/crypto/x86.aesni_expandkey@aes_h"} {
		f := mustFact(t, ff, name)
		found := false
		for _, r := range f.Relations {
			if r.Kind == facts.RelCalls && strings.HasPrefix(r.Target, "include/crypto.aes_check_keylen") {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: lib/crypto/aes.c includes crypto/aes.h before it, got %+v", name, f.Relations)
		}
	}
	for _, r := range mustFact(t, ff, "drivers/other.other_key@aes_h").Relations {
		if strings.HasPrefix(r.Target, "include/crypto.") {
			t.Errorf("drivers/other includes nothing from include/crypto, got %+v", r)
		}
	}
}

// An include several roots answer names the copy under a root the includer's
// other includes were found under: "mtmd-helper.h" is found only in tools/mtmd,
// so tools/mtmd is on the include path and "models/models.h" is its copy.
func TestIncludeFollowsTheRootsTheIncludersOtherIncludesUse(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"tools/mtmd/mtmd-helper.h":   `int helper(void);`,
		"tools/mtmd/models/models.h": `int istft(int x);`,
		"tools/mtmd/models/kokoro.c": "#include \"models.h\"\n" + `int istft(int x) { return x; }`,
		"src/models/models.h":        `int build_graph(int x);`,
		"src/models/graph.c":         "#include \"models.h\"\n" + `int build_graph(int x) { return x; }`,
		"tests/test-mtmd-impl.c":     "#include \"mtmd-helper.h\"\n#include \"models/models.h\"\n" + `void test_istft(void) { istft(1); }`,
		// A directory one test target adds does not outweigh what this file's
		// own includes show.
		"CMakeLists.txt":       "project(llama)\n",
		"tests/CMakeLists.txt": "target_include_directories(test-kv-cache PRIVATE ${PROJECT_SOURCE_DIR}/src)\n",
		"tests/test-graph.c":   "#include \"models/models.h\"\n" + `void test_graph(void) { build_graph(1); }`,
	})
	if f := mustFact(t, ff, "tests.test_istft"); !hasRelation(f, facts.RelCalls, "tools/mtmd/models.istft") {
		t.Errorf("test-mtmd-impl.c finds its headers in tools/mtmd, got %+v", f.Relations)
	}
	if f := mustFact(t, ff, "tests.test_graph"); !hasRelation(f, facts.RelCalls, "src/models.build_graph") {
		t.Errorf("test-graph.c has no other include, so the nearest root answers, got %+v", f.Relations)
	}
}

// A bare <glib.h> no build file places, which one file in the tree has, is that
// file: the test library calls the eglib functions it declares.
func TestBareIncludeOnlyOneFileAnswersDeclaresWhatItsTreeDefines(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"mono/eglib/glib.h":         "#include \"eglib-config.h\"\n" + `void g_free(void *p);`,
		"mono/eglib/eglib-config.h": `typedef int gint;`,
		"mono/eglib/gmem.c":         "#include <glib.h>\n" + `void g_free(void *p) { }`,
		"mono/eglib/CMakeLists.txt": "project(eglib C)\n" +
			"target_include_directories(eglib_objects PRIVATE ${PROJECT_SOURCE_DIR})\n",
		"mono/tests/libtest.c": "#include <glib.h>\n" + `void release(void *p) { g_free(p); }`,
	})
	if f := mustFact(t, ff, "mono/tests.release"); !hasRelation(f, facts.RelCalls, "mono/eglib.g_free") {
		t.Errorf("libtest.c includes the one glib.h, which declares g_free, got %+v", f.Relations)
	}
}

// A target that links another compiles with the include directories that one
// exports (INTERFACE or PUBLIC).
func TestLinkedTargetExportsItsIncludeDirectories(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"mono/eglib/glib.h": `void g_free(void *p);`,
		"mono/eglib/gmem.c": "#include <glib.h>\n" + `void g_free(void *p) { }`,
		"mono/eglib/CMakeLists.txt": "project(eglib C)\n" +
			"target_include_directories(eglib_api INTERFACE ${PROJECT_BINARY_DIR} ${PROJECT_SOURCE_DIR})\n",
		"mono/metadata/class.c":        "#include <glib.h>\n" + `void drop(void *p) { g_free(p); }`,
		"mono/metadata/CMakeLists.txt": "target_link_libraries(metadata_objects PRIVATE eglib_api)\n",
		"vendor/glib/glib.h":           `void *g_malloc(int n);`,
	})
	if f := mustFact(t, ff, "mono/metadata.drop"); !hasRelation(f, facts.RelCalls, "mono/eglib.g_free") {
		t.Errorf("metadata links eglib_api, whose directory holds glib.h, got %+v", f.Relations)
	}
}

// Include directories a CMakeLists.txt declares under if() and else() are
// alternatives: the file is one of the headers they hold, not the first.
func TestConditionalIncludeDirectoriesAreAlternatives(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"Runtime/CMakeLists.txt": "include_directories(.)\nif(WIN32)\n  include_directories(windows)\n" +
			"else()\n  include_directories(unix)\nendif()\n",
		"Runtime/windows/NativeContext.h": "struct NATIVE_CONTEXT { int ip; };\n",
		"Runtime/unix/NativeContext.h":    "struct NATIVE_CONTEXT { int GetIp(); int ip; };\n",
		"Runtime/unix/NativeContext.cpp":  "#include \"NativeContext.h\"\n" + `int NATIVE_CONTEXT::GetIp() { return ip; }`,
		"Runtime/thread.cpp":              "#include \"NativeContext.h\"\n" + `int Redirect(NATIVE_CONTEXT *ctx) { return ctx->GetIp(); }`,
	})
	if f := mustFact(t, ff, "Runtime.Redirect"); !hasRelation(f, facts.RelCalls, "Runtime/unix.NATIVE_CONTEXT::GetIp") {
		t.Errorf("thread.cpp may be built with unix's NativeContext.h, got %+v", f.Relations)
	}
}
