package cppextractor

import (
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// Visibility follows includes file by file. A directory reached through one of
// its headers does not lend what its other files include: a .c file's includes
// are its own translation unit's, and a sibling header nobody includes is not read.

func TestCallDoesNotReachAnotherTreeThroughADirectorysSourceFile(t *testing.T) {
	ff := extractProject(t, map[string]string{
		// A boot wrapper with its own header static and the config header a shared
		// decompressor includes when the wrapper builds it.
		"boot/io.h":           `static inline void barrier(void) { }`,
		"boot/xz_config.h":    "#include \"io.h\"\n",
		"boot/main.c":         "#include \"io.h\"\n" + `void start(void) { barrier(); }`,
		"lib/xz/xz_private.h": "#include \"xz_config.h\"\n",
		"lib/decompress.c":    "#include \"xz/xz_private.h\"\n" + `void unxz(void) { barrier(); }`,
		"lib/kstrtox.h":       `int kstrtox(const char *s);`,
		// kernel reaches lib through a header that includes nothing; lib's source
		// file is what reaches lib/xz and the wrapper.
		"kernel/fork.c": "#include \"../lib/kstrtox.h\"\n" + `void fork(void) { barrier(); kstrtox("1"); }`,
	})
	fork := mustFact(t, ff, "kernel.fork")
	for _, r := range fork.Relations {
		if strings.HasPrefix(r.Target, "boot.") {
			t.Errorf("kernel/fork.c includes nothing that reaches boot, got %+v", r)
		}
	}
	if !hasRelation(fork, facts.RelCalls, "lib.kstrtox") {
		t.Errorf("fork should call the lib.kstrtox it includes, got %+v", fork.Relations)
	}
	if start := mustFact(t, ff, "boot.start"); !hasRelation(start, facts.RelCalls, "boot.barrier@io_h") {
		t.Errorf("boot/main.c includes io.h, got %+v", start.Relations)
	}
	if unxz := mustFact(t, ff, "lib.unxz"); !hasRelation(unxz, facts.RelCalls, "boot.barrier@io_h") {
		t.Errorf("lib/decompress.c reaches boot/io.h through xz_config.h, got %+v", unxz.Relations)
	}
}

func TestTypeDoesNotReachThroughASiblingSourceFilesInclude(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"util/widget.h": `class Widget { public: Widget(int); void draw(); };`,
		"util/widget.cpp": "#include \"widget.h\"\n" + `Widget::Widget(int) {}
void Widget::draw() {}`,
		"lib/engine.h": `void start();`,
		"lib/engine.cpp": "#include \"engine.h\"\n#include \"../util/widget.h\"\n" +
			`void start() { Widget w = Widget(1); w.draw(); }`,
		"app/main.cpp": "#include \"../lib/engine.h\"\n" +
			`void go() { Widget w = Widget(2); w.draw(); start(); }`,
	})
	if s := mustFact(t, ff, "lib.start"); !hasRelation(s, facts.RelInstantiates, "util.Widget") {
		t.Errorf("lib/engine.cpp includes widget.h, got %+v", s.Relations)
	}
	g := mustFact(t, ff, "app.go")
	for _, r := range g.Relations {
		if strings.HasPrefix(r.Target, "util.") {
			t.Errorf("app/main.cpp includes only lib/engine.h, which includes nothing from util, got %+v", r)
		}
	}
	if !hasRelation(g, facts.RelCalls, "lib.start") {
		t.Errorf("go should call lib.start, got %+v", g.Relations)
	}
}

// An include several trees end with (`linux/kernel.h` under include/, under
// tools/include/ and under a test tree's stubs) names the copy under the include
// root of the includer's own tree.
func TestAngleIncludeNamesTheCopyUnderTheNearestIncludeRoot(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"include/linux/kernel.h":       `static inline int kernel_only(void) { return 1; }`,
		"tools/include/linux/kernel.h": `static inline int tools_only(void) { return 2; }`,
		"tools/virtio/linux/kernel.h":  `static inline int virtio_only(void) { return 3; }`,
		// A copy two directories into the includer's own tree beats one at the top.
		"include/linux/perf_event.h":            `static inline int kernel_event(void) { return 4; }`,
		"tools/include/uapi/linux/perf_event.h": `static inline int uapi_event(void) { return 5; }`,
		"drivers/net/eth.c":                     "#include <linux/kernel.h>\n" + `int probe(void) { return kernel_only() + tools_only(); }`,
		"tools/perf/util/evsel.c":               "#include <linux/kernel.h>\n#include <linux/perf_event.h>\n" + `int open_evsel(void) { return tools_only() + kernel_only() + uapi_event() + kernel_event(); }`,
		"tools/virtio/ring.c":                   "#include <linux/kernel.h>\n" + `int ring(void) { return virtio_only() + tools_only(); }`,
	})
	cases := []struct{ caller, wants, not string }{
		{"drivers/net.probe", "include/linux.kernel_only@kernel_h", "tools/include/linux.tools_only@kernel_h"},
		{"tools/perf/util.open_evsel", "tools/include/linux.tools_only@kernel_h", "include/linux.kernel_only@kernel_h"},
		{"tools/perf/util.open_evsel", "tools/include/uapi/linux.uapi_event@perf_event_h", "include/linux.kernel_event@perf_event_h"},
		{"tools/virtio.ring", "tools/virtio/linux.virtio_only@kernel_h", "tools/include/linux.tools_only@kernel_h"},
	}
	for _, c := range cases {
		f := mustFact(t, ff, c.caller)
		if !hasRelation(f, facts.RelCalls, c.wants) {
			t.Errorf("%s should call %s, got %+v", c.caller, c.wants, f.Relations)
		}
		if hasRelation(f, facts.RelCalls, c.not) {
			t.Errorf("%s includes no header declaring %s, got %+v", c.caller, c.not, f.Relations)
		}
	}
	// The module graph agrees with call resolution about what the include names.
	for _, f := range ff {
		if f.Kind == facts.KindDependency && f.File == "drivers/net/eth.c" && !hasRelation(f, facts.RelImports, "include/linux") {
			t.Errorf("drivers/net/eth.c's include should import include/linux, got %+v", f.Relations)
		}
	}
}

// A function defined in a source file is declared by a header, which may sit in
// another directory than the definition (a library's include/ beside its src/):
// a caller may call it when it includes a header the definition's directory
// includes too and that header declares it. A shared header that does not
// declare it, or a name the project #defines, is not enough.
func TestExternDefinitionIsInSightThroughASharedDeclaringHeader(t *testing.T) {
	headers := map[string]string{
		"ggml/include/ggml.h": "#define GGML_RESIZE(x) ggml_resize(x)\n" +
			`GGML_API struct ggml_tensor * ggml_graph_size(int n);
/* see ggml_free() for the rest */
static inline int ggml_twice(int n) { GGML_LOOP while (n < 2) n++; return ggml_double(n); }
extern int /* __must_check */ ggml_lock(int n);`,
		"shared/types.h": `typedef int count_t;`,
	}
	include := func(file, header string) facts.Fact {
		return facts.Fact{Kind: facts.KindDependency, File: file, Props: map[string]any{"include": header, "include_style": "quoted"}}
	}
	define := func(name, file string) facts.Fact {
		return facts.Fact{Kind: facts.KindSymbol, Name: name, File: file, Props: map[string]any{"symbol_kind": facts.SymbolFunc}}
	}
	ff := []facts.Fact{
		define("ggml/src.ggml_graph_size", "ggml/src/ggml.c"),
		define("ggml/src.ggml_resize", "ggml/src/ggml.c"),
		define("ggml/src.ggml_double", "ggml/src/ggml.c"),
		define("ggml/src.ggml_free", "ggml/src/ggml.c"),
		define("ggml/src.while", "ggml/src/ggml.c"),
		define("ggml/src.ggml_lock", "ggml/src/ggml.c"),
		define("common.count", "common/count.c"),
		include("ggml/src/ggml.c", "../include/ggml.h"),
		include("common/count.c", "../shared/types.h"),
		include("tools/bench.c", "../ggml/include/ggml.h"),
		include("other/main.c", "../shared/types.h"),
	}
	v := buildIncludeVisibility(ff, buildHeaderPathIndex([]string{"ggml/include/ggml.h", "shared/types.h"}),
		func(file string) ([]byte, error) { return []byte(headers[file]), nil })
	if !v.allows("tools", "ggml/src.ggml_graph_size") {
		t.Error("tools/bench.c includes ggml.h, which ggml.c includes and which declares ggml_graph_size")
	}
	if !v.allows("tools", "ggml/src.ggml_lock") {
		t.Error("a comment between the type and the name still declares ggml_lock")
	}
	if v.allows("tools", "ggml/src.ggml_resize") {
		t.Error("ggml.h names ggml_resize only in a macro body")
	}
	if v.allows("tools", "ggml/src.ggml_double") {
		t.Error("ggml.h only calls ggml_double")
	}
	if v.allows("tools", "ggml/src.ggml_free") {
		t.Error("ggml.h names ggml_free only in a comment")
	}
	if v.allows("tools", "ggml/src.while") {
		t.Error("a keyword is no function, whatever a misread definition calls itself")
	}
	if v.allows("other", "common.count") {
		t.Error("shared/types.h, which other/main.c and count.c share, declares no count")
	}
	if v.allows("unrelated", "ggml/src.ggml_graph_size") {
		t.Error("a directory that includes nothing shares no header")
	}
}

// An include under no root of the includer's tree (an architecture's
// <asm/byteorder.h>, which the build configures) names one of its candidates, so
// what every candidate includes is in sight, and what only one of them declares
// is not.
func TestConfiguredIncludeSeesWhatEveryCandidateIncludes(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"arch/x86/include/asm/byteorder.h":        "#include <linux/byteorder/little_endian.h>\n",
		"arch/m68k/include/asm/byteorder.h":       "#include <linux/byteorder/big_endian.h>\n",
		"include/linux/byteorder/little_endian.h": "#include <linux/byteorder/generic.h>\n",
		"include/linux/byteorder/big_endian.h":    "#include <linux/byteorder/generic.h>\n",
		"include/linux/byteorder/generic.h":       `static inline void le32_add_cpu(int *v) { *v += 1; }`,
		"arch/x86/include/asm/io.h":               `static inline int readl_x86(void) { return 0; }`,
		"arch/m68k/include/asm/io.h":              `static inline int readl_m68k(void) { return 0; }`,
		"drivers/net/eth.c": "#include <asm/byteorder.h>\n#include <asm/io.h>\n" +
			`void xmit(int *v) { le32_add_cpu(v); readl_m68k(); }`,
		// Another architecture's header is not the include of one that has none.
		"arch/mips/include/asm/errno.h":       `static inline int mips_errno(void) { return 0; }`,
		"arch/alpha/include/uapi/asm/errno.h": `#define EAGAIN 35`,
		"arch/arc/kernel/traps.c":             "#include <asm/errno.h>\n" + `int trap(void) { return mips_errno(); }`,
	})
	if tr := mustFact(t, ff, "arch/arc/kernel.trap"); hasRelation(tr, facts.RelCalls, "arch/mips/include/asm.mips_errno@errno_h") {
		t.Errorf("arch/arc's <asm/errno.h> is not arch/mips's, got %+v", tr.Relations)
	}
	x := mustFact(t, ff, "drivers/net.xmit")
	if !hasRelation(x, facts.RelCalls, "include/linux/byteorder.le32_add_cpu@generic_h") {
		t.Errorf("every <asm/byteorder.h> includes generic.h, got %+v", x.Relations)
	}
	if hasRelation(x, facts.RelCalls, "arch/m68k/include/asm.readl_m68k@io_h") {
		t.Errorf("only one architecture's <asm/io.h> declares readl_m68k, got %+v", x.Relations)
	}
}

// A quoted bare name no file beside the includer answers is found through an
// include path: the copy under the nearest root, here a wrapper that includes the
// vendored library.
func TestQuotedBareIncludeNamesTheCopyUnderTheNearestRoot(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"third_party/catch/catch.hpp": `static inline int getResultCapture(void) { return 1; }`,
		"test/include/catch.hpp":      "#include \"../../third_party/catch/catch.hpp\"\n",
		"bench/catch.hpp":             `static inline int benchCapture(void) { return 2; }`,
		"test/unit/unittest.cpp":      "#include \"catch.hpp\"\n" + `int run(void) { return getResultCapture() + benchCapture(); }`,
	})
	r := mustFact(t, ff, "test/unit.run")
	if !hasRelation(r, facts.RelCalls, "third_party/catch.getResultCapture@catch_hpp") {
		t.Errorf("test/include/catch.hpp includes the vendored catch.hpp, got %+v", r.Relations)
	}
	if hasRelation(r, facts.RelCalls, "bench.benchCapture@catch_hpp") {
		t.Errorf("bench/catch.hpp is another tree's, got %+v", r.Relations)
	}
}
