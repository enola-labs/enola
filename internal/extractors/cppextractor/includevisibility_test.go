package cppextractor

import (
	"slices"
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

// A function declared through a typedef of a function type is declared: a caller
// that includes the header sees the definition in another directory.
func TestFunctionDeclaredThroughFunctionTypedefIsInSight(t *testing.T) {
	header := `typedef int fs_param_type(struct p_log *, int);
fs_param_type fs_param_is_bool, fs_param_is_u32,
	fs_param_is_enum;
`
	files := map[string]string{
		"include/linux/fs_parser.h": header,
		"fs/fs_parser.c": "#include <linux/fs_parser.h>\n" + `int fs_param_is_bool(struct p_log *log, int p) { return 0; }
int fs_param_is_enum(struct p_log *log, int p) { return 0; }`,
		"fs/ext4/super.c": "#include <linux/fs_parser.h>\n" + `void attach(int (*f)(struct p_log *, int)) {}
void parse(void) { attach(fs_param_is_bool); attach(fs_param_is_enum); }`,
	}
	ff := extractProject(t, files)
	p := mustFact(t, ff, "fs/ext4.parse")
	for _, want := range []string{"fs.fs_param_is_bool", "fs.fs_param_is_enum"} {
		if !hasRelation(p, facts.RelCalls, want) {
			t.Errorf("parse should reference %s, got %+v", want, p.Relations)
		}
	}
	if got := typedefDeclaredNames([]byte(header + "typedef int (*not_a_function)(int);\nnot_a_function ptr;\n")); !slices.Equal(got, []string{"fs_param_is_bool", "fs_param_is_u32", "fs_param_is_enum"}) {
		t.Errorf("typedefDeclaredNames = %q", got)
	}
}

// A source file another file includes is read with it: a boot wrapper that
// includes the shared decompressor calls what it defines.
func TestIncludedSourceFileIsInSight(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"include/linux/decompress/inflate.h": `int gunzip(unsigned char *buf, long len);`,
		"lib/decompress_inflate.c": "#include <linux/decompress/inflate.h>\n" +
			`int __decompress(unsigned char *buf, long len) { return 0; }`,
		"lib/decompress_unxz.c": `int __decompress(unsigned char *buf, long len) { return 1; }`,
		"arch/x86/boot/compressed/misc.c": "#include \"../../../../lib/decompress_inflate.c\"\n" +
			`void decompress_kernel(void) { __decompress(0, 0); }`,
		"arch/x86/boot/compressed/other.c": `void elsewhere(void) { __decompress(0, 0); }`,
	})
	d := mustFact(t, ff, "arch/x86/boot/compressed.decompress_kernel")
	found := false
	for _, r := range d.Relations {
		if r.Kind == facts.RelCalls && strings.HasPrefix(r.Target, "lib.__decompress") {
			found = true
		}
	}
	if !found {
		t.Errorf("misc.c includes lib/decompress_inflate.c, got %+v", d.Relations)
	}
}

// An include the build configures (<asm/byteorder.h>, one per architecture)
// reaches what every candidate reaches, by directory too: little_endian.h and
// big_endian.h are two files of one directory that define the same functions.
func TestConfiguredIncludeReachesTheDirectoryEveryCandidateReaches(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"arch/x86/include/asm/byteorder.h":             "#include <linux/byteorder/little_endian.h>\n",
		"arch/m68k/include/asm/byteorder.h":            "#include <linux/byteorder/big_endian.h>\n",
		"include/linux/byteorder/little_endian.h":      "#include <uapi/linux/byteorder/little_endian.h>\n",
		"include/linux/byteorder/big_endian.h":         "#include <uapi/linux/byteorder/big_endian.h>\n",
		"include/uapi/linux/byteorder/little_endian.h": `static inline unsigned __le16_to_cpup(const unsigned short *p) { return *p; }`,
		"include/uapi/linux/byteorder/big_endian.h":    `static inline unsigned __le16_to_cpup(const unsigned short *p) { return *p >> 8; }`,
		"drivers/coda/coda.c": "#include <asm/byteorder.h>\n" +
			`unsigned copy_firmware(unsigned short *p) { return __le16_to_cpup(p); }`,
	})
	c := mustFact(t, ff, "drivers/coda.copy_firmware")
	found := false
	for _, r := range c.Relations {
		if r.Kind == facts.RelCalls && strings.HasPrefix(r.Target, "include/uapi/linux/byteorder.__le16_to_cpup") {
			found = true
		}
	}
	if !found {
		t.Errorf("every <asm/byteorder.h> reaches include/uapi/linux/byteorder, got %+v", c.Relations)
	}
}

// A header that is not self-contained sees what every file including it
// reaches: a vendored header that uses the project's types, included only
// after the project's headers.
func TestHeaderSeesWhatEveryIncluderReaches(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"src/include/duckdb/common/types/vector.hpp": `class Vector { public: Vector(); };`,
		"src/include/duckdb.hpp":                     "#include \"duckdb/common/types/vector.hpp\"\n",
		"third_party/yyjson/include/yyjson_memory.hpp": `struct Holder { };
inline void use_vector() { Vector v = Vector(); }`,
		"third_party/lonely/lonely.hpp": `inline void lonely_vector() { Vector v = Vector(); }`,
		"extension/json/json_a.cpp":     "#include \"../../src/include/duckdb.hpp\"\n#include \"yyjson_memory.hpp\"\n#include \"lonely.hpp\"\n",
		"extension/json/json_b.cpp":     "#include \"../../src/include/duckdb.hpp\"\n#include \"yyjson_memory.hpp\"\n",
		"extension/other/other.cpp":     "#include \"lonely.hpp\"\n",
	})
	if u := mustFact(t, ff, "third_party/yyjson/include.use_vector"); !hasRelation(u, facts.RelInstantiates, "src/include/duckdb/common/types.Vector") {
		t.Errorf("every includer of yyjson_memory.hpp reaches vector.hpp, got %+v", u.Relations)
	}
	if l := mustFact(t, ff, "third_party/lonely.lonely_vector"); hasRelation(l, facts.RelInstantiates, "src/include/duckdb/common/types.Vector") {
		t.Errorf("other.cpp includes lonely.hpp with no Vector in sight, got %+v", l.Relations)
	}
}

// A header that declares a function another directory defines calls it: the
// declaration is in the caller's own directory, which the definition's
// directory includes.
func TestHeaderCallsWhatItDeclaresAndAnotherDirectoryDefines(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"include/linux/srcu.h": `void __srcu_read_unlock(int idx) __releases_shared(ssp);
static inline void srcu_read_unlock(int idx) { __srcu_read_unlock(idx); }`,
		"kernel/rcu/srcutree.c": "#include <linux/srcu.h>\n" + `void __srcu_read_unlock(int idx) { }`,
	})
	if f := mustFact(t, ff, "include/linux.srcu_read_unlock@srcu_h"); !hasRelation(f, facts.RelCalls, "kernel/rcu.__srcu_read_unlock") {
		t.Errorf("srcu.h declares __srcu_read_unlock and srcutree.c includes it, got %+v", f.Relations)
	}
}

// A translation unit in an architecture's tree reads that architecture's copy of
// a configured include a generic header makes; one outside every architecture
// reads none of them.
func TestConfiguredIncludeFollowsTheTranslationUnitsArchitecture(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"include/linux/smp.h":             `#include <asm/spinlock.h>`,
		"arch/arm/include/asm/spinlock.h": `static inline void dsb_sev(void) { }`,
		"arch/x86/include/asm/spinlock.h": `static inline void x86_pause(void) { }`,
		"arch/arm/mach-aspeed/platsmp.c":  "#include <linux/smp.h>\n" + `void boot_secondary(void) { dsb_sev(); }`,
		"drivers/misc/generic.c":          "#include <linux/smp.h>\n" + `void kick(void) { dsb_sev(); }`,
	})
	if f := mustFact(t, ff, "arch/arm/mach-aspeed.boot_secondary"); !hasRelation(f, facts.RelCalls, "arch/arm/include/asm.dsb_sev@spinlock_h") {
		t.Errorf("an arm file reads arm's <asm/spinlock.h>, got %+v", f.Relations)
	}
	if f := mustFact(t, ff, "drivers/misc.kick"); hasRelation(f, facts.RelCalls, "arch/arm/include/asm.dsb_sev@spinlock_h") {
		t.Errorf("a generic driver is built for any architecture, got %+v", f.Relations)
	}
}

// A header naming a function the file including it defines calls it, even when
// no header declares it under its own name.
func TestHeaderCallsWhatItsIncluderDefines(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"include/linux/btree.h":      "#define VISITOR_FN visitorl\n#include <linux/btree-type.h>\n",
		"include/linux/btree-type.h": "void VISITOR_FN(void *elem);\n" + `static inline void btree_visit(void *e) { run(visitorl, e); }`,
		"lib/btree.c":                "#include <linux/btree.h>\n" + `void visitorl(void *elem) { }`,
		"drivers/other/visit.c":      `void walk(void *e) { visitorl(e); }`,
	})
	if f := mustFact(t, ff, "include/linux.btree_visit@btree-type_h"); !hasRelation(f, facts.RelCalls, "lib.visitorl") {
		t.Errorf("lib/btree.c includes btree-type.h and defines visitorl, got %+v", f.Relations)
	}
	if f := mustFact(t, ff, "drivers/other.walk"); hasRelation(f, facts.RelCalls, "lib.visitorl") {
		t.Errorf("visit.c includes nothing that declares visitorl, got %+v", f.Relations)
	}
}

func TestNamespacedCallSeesTheDefinitionItsHeaderDeclares(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"runtime/include/api.h":   "bool Dart_IsError(int h);\n",
		"runtime/vm/api_impl.cc":  "#include \"include/api.h\"\nnamespace dart {\nbool Dart_IsError(int h) { return h; }\n}\n",
		"runtime/bin/ffi_test.cc": "#include \"include/api.h\"\nnamespace dart {\nvoid check(int h) { Dart_IsError(h); }\n}\n",
		"other/vm/api_impl.cc":    "namespace dart {\nbool Dart_IsError(int h) { return !h; }\n}\n",
	})
	f := mustFact(t, ff, "runtime/bin.dart::check")
	if !hasRelation(f, facts.RelCalls, "runtime/vm.dart::Dart_IsError") {
		t.Errorf("ffi_test.cc includes the header that declares Dart_IsError, which runtime/vm defines in namespace dart, got %+v", f.Relations)
	}
	if hasRelation(f, facts.RelCalls, "other/vm.dart::Dart_IsError") {
		t.Errorf("nothing ffi_test.cc includes reaches other/vm, got %+v", f.Relations)
	}
}

// A header that declares its functions through a macro its includer defines
// (`MONO_API_FUNCTION(MonoObject*, mono_runtime_invoke, (...))`) declares them.
func TestFunctionDeclaredThroughDeclarationMacroIsInSight(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"native/public/mono/object.h": "#define MONO_API_FUNCTION(ret,name,args) ret name args;\n" +
			"#include <mono/details/object-functions.h>\n",
		"native/public/mono/details/object-functions.h": "MONO_API_FUNCTION(MonoObject*, mono_runtime_invoke, (MonoMethod *m, void *obj))\n",
		"mono/metadata/object.c":                        "#include <mono/object.h>\n" + `MonoObject *mono_runtime_invoke(MonoMethod *m, void *obj) { return 0; }`,
		"tasks/android/monodroid.c":                     "#include <mono/object.h>\n" + `void run(MonoMethod *m) { mono_runtime_invoke(m, 0); }`,
		"tasks/other/plain.c":                           `void run2(MonoMethod *m) { mono_runtime_invoke(m, 0); }`,
	})
	if f := mustFact(t, ff, "tasks/android.run"); !hasRelation(f, facts.RelCalls, "mono/metadata.mono_runtime_invoke") {
		t.Errorf("monodroid.c includes the header that declares mono_runtime_invoke, got %+v", f.Relations)
	}
	if f := mustFact(t, ff, "tasks/other.run2"); hasRelation(f, facts.RelCalls, "mono/metadata.mono_runtime_invoke") {
		t.Errorf("plain.c includes nothing, got %+v", f.Relations)
	}
}

// Of a configured include's per-architecture candidates, the translation unit's
// own path names the architecture it is built for.
func TestConfiguredIncludeFollowsTheArchitectureTheUnitPathNames(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"CMakeLists.txt":     "set(VM_DIR ${CMAKE_CURRENT_SOURCE_DIR}/vm)\nadd_subdirectory(debug/ee)\n",
		"vm/arm64/cgencpu.h": `inline void SetLR(int *c, int v) { *c = v; }`,
		"vm/amd64/cgencpu.h": `inline void SetIP(int *c, int v) { *c = v; }`,
		"vm/common.h":        "#include <cgencpu.h>\n",
		"vm/CMakeLists.txt":  "include_directories(${ARCH_SOURCES_DIR})\n",
		"eng/native/configurecompiler.cmake": "if(CLR_CMAKE_TARGET_ARCH_AMD64)\n  set(ARCH_SOURCES_DIR amd64)\n" +
			"elseif(CLR_CMAKE_TARGET_ARCH_ARM64)\n  set(ARCH_SOURCES_DIR arm64)\nendif()\n",
		"gc/env/common.h": `int gc_only;`,
		"debug/ee/CMakeLists.txt": "include_directories(BEFORE ${VM_DIR})\n" +
			"include_directories(BEFORE ${VM_DIR}/${ARCH_SOURCES_DIR})\n",
		"debug/ee/stdafx.h":         "#include <common.h>\n",
		"debug/ee/arm64/walker.cpp": "#include \"stdafx.h\"\n" + `void Skip(int *c) { SetLR(c, 4); }`,
		"debug/ee/amd64/walker.cpp": "#include \"stdafx.h\"\n" + `void Step(int *c) { SetLR(c, 4); }`,
	})
	if f := mustFact(t, ff, "debug/ee/arm64.Skip"); !hasRelation(f, facts.RelCalls, "vm/arm64.SetLR") {
		t.Errorf("the arm64 walker is built with vm/arm64's cgencpu.h, got %+v", f.Relations)
	}
	if f := mustFact(t, ff, "debug/ee/amd64.Step"); hasRelation(f, facts.RelCalls, "vm/arm64.SetLR") {
		t.Errorf("the amd64 walker is built with vm/amd64's cgencpu.h, got %+v", f.Relations)
	}
}

// A file that declares a function extern itself calls the definition another
// file has, though it includes nothing that declares it.
func TestOwnExternDeclarationPutsTheDefinitionInSight(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"Runtime/unix/PalCreateDump.cpp": `bool PalGenerateCoreDump(const char *name) { return name != 0; }`,
		"Runtime/eventpipe/ds-rt-aot.h": "static inline bool ds_rt_generate_core_dump(const char *n) {\n" +
			"    extern bool PalGenerateCoreDump(const char* dumpName);\n    return PalGenerateCoreDump(n);\n}\n",
		"Runtime/eventpipe/ds.cpp": "#include \"ds-rt-aot.h\"\n",
		"tools/other.cpp":          `bool Run(const char *n) { return PalGenerateCoreDump(n); }`,
	})
	if f := mustFact(t, ff, "Runtime/eventpipe.ds_rt_generate_core_dump@ds-rt-aot_h"); !hasRelation(f, facts.RelCalls, "Runtime/unix.PalGenerateCoreDump") {
		t.Errorf("ds-rt-aot.h declares PalGenerateCoreDump extern, got %+v", f.Relations)
	}
	if f := mustFact(t, ff, "tools.Run"); hasRelation(f, facts.RelCalls, "Runtime/unix.PalGenerateCoreDump") {
		t.Errorf("other.cpp declares nothing, got %+v", f.Relations)
	}
}

// A file that includes a header no file in the tree has (a generated vmlinux.h)
// may call the one definition of a name; of two it calls neither, and a file
// whose includes are all placed or the toolchain's binds nothing that way.
func TestCallThroughAGeneratedHeaderBindsTheOneDefinition(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"mm/memcontrol.c":             `struct mem_cgroup *bpf_get_mem_cgroup(void *css) { return 0; }`,
		"kernel/a.c":                  `int twice(int x) { return x; }`,
		"lib/b.c":                     `int twice(int x) { return x * 2; }`,
		"selftests/bpf/progs/iter.c":  "#include <vmlinux.h>\n" + `int prog(void *c) { bpf_get_mem_cgroup(c); return twice(1); }`,
		"selftests/bpf/plain/other.c": "#include <stdio.h>\n" + `int user(void *c) { bpf_get_mem_cgroup(c); return 0; }`,
		"kernel/sched/core.c":         `long sched_setaffinity(int pid, void *mask) { return 0; }`,
		"tools/bench/numa.c":          "#include <numa.h>\n#include <sched.h>\n" + `int bench(void) { return sched_setaffinity(0, 0, 0); }`,
		"include/linux/list.h":        "#define list_for_each_entry(pos, head, member) for (;;)\n",
		"drivers/gpu/vmw.c":           `int list_for_each_entry(int a) { return a; }`,
		"wasi/runtime/stubs.c":        `int pthread_self(void) { return 1; }`,
		"utils/config.h":              "#include <pthread.h>\n",
		"utils/threads-wasm.c":        "#include <emscripten.h>\n#include \"config.h\"\n" + `int tid(void) { return pthread_self(); }`,
		"ov/frontend.cpp":             `namespace ov { struct FrontEnd { int convert(int x) { return x; } }; }`,
		"sycl/esimd.cpp":              "#include <sycl/sycl.hpp>\n" + `struct Traits { int load(int x) { return convert(x); } };`,
		"selftests/bpf/progs/walk.c":  "#include <vmlinux.h>\n#include \"../../../include/linux/list.h\"\n" + `int walk(void *h) { list_for_each_entry(h, h, h); return 0; }`,
	})
	f := mustFact(t, ff, "selftests/bpf/progs.prog")
	if !hasRelation(f, facts.RelCalls, "mm.bpf_get_mem_cgroup") {
		t.Errorf("iter.c includes the generated vmlinux.h, got %+v", f.Relations)
	}
	if hasRelation(f, facts.RelCalls, "kernel.twice") || hasRelation(f, facts.RelCalls, "lib.twice") {
		t.Errorf("two definitions of twice stay unresolved, got %+v", f.Relations)
	}
	if u := mustFact(t, ff, "selftests/bpf/plain.user"); hasRelation(u, facts.RelCalls, "mm.bpf_get_mem_cgroup") {
		t.Errorf("other.c includes only the toolchain's stdio.h, got %+v", u.Relations)
	}
	if b := mustFact(t, ff, "tools/bench.bench"); hasRelation(b, facts.RelCalls, "kernel/sched.sched_setaffinity") {
		t.Errorf("numa.c is a program on the C library: its sched_setaffinity is the library's, got %+v", b.Relations)
	}
	if w := mustFact(t, ff, "utils.tid"); hasRelation(w, facts.RelCalls, "wasi/runtime.pthread_self") {
		t.Errorf("threads-wasm.c reaches <pthread.h> through config.h, got %+v", w.Relations)
	}
	if l := mustFact(t, ff, "sycl.Traits::load"); hasRelation(l, facts.RelCalls, "ov.ov::FrontEnd::convert") {
		t.Errorf("a member is not a generated header's function, got %+v", l.Relations)
	}
	if w := mustFact(t, ff, "selftests/bpf/progs.walk"); hasRelation(w, facts.RelCalls, "drivers/gpu.list_for_each_entry") {
		t.Errorf("list_for_each_entry is the tree's macro, got %+v", w.Relations)
	}
}

// A header whose only copies lie in other trees (another tool's vmlinux.h, an
// architecture's) is the program's own generated one all the same.
func TestCallThroughAHeaderOnlyOtherTreesHaveBindsTheOneDefinition(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"mm/bpf_memcontrol.c":                        `struct mem_cgroup *bpf_get_mem_cgroup(void *css) { return 0; }`,
		"tools/perf/util/bpf_skel/vmlinux/vmlinux.h": "struct task_struct;\n",
		"arch/openrisc/kernel/vmlinux.h":             "extern char _stext[];\n",
		"tools/testing/selftests/bpf/progs/memcg.c":  "#include <vmlinux.h>\n" + `int prog(void *c) { bpf_get_mem_cgroup(c); return 0; }`,
		"tools/perf/util/bpf_skel/lock.bpf.c":        "#include \"vmlinux.h\"\n" + `int lock(void *c) { bpf_get_mem_cgroup(c); return 0; }`,
		"scripts/gendwarfksyms/examples.c": `int g(void) { return 0; }
int genksyms_only(void) { return 1; }`,
		"tools/testing/selftests/bpf/progs/args.c": "#include <vmlinux.h>\n" + `int prog2(void) { return BPF_PROG_ARGS(g); }`,
		"arch/arm64/include/asm/xen/hypervisor.h":  "#define XEN_ARM64 1\n",
		"arch/x86/include/asm/xen/hypervisor.h":    "#define XEN_X86 1\n",
		"drivers/block/xen/blkback.c":              "#include <asm/xen/hypervisor.h>\n" + `int back(void) { return genksyms_only(); }`,
	})
	if f := mustFact(t, ff, "tools/testing/selftests/bpf/progs.prog"); !hasRelation(f, facts.RelCalls, "mm.bpf_get_mem_cgroup") {
		t.Errorf("memcg.c's vmlinux.h is none of the other trees' copies, got %+v", f.Relations)
	}
	if f := mustFact(t, ff, "tools/testing/selftests/bpf/progs.prog2"); hasRelation(f, facts.RelCalls, "scripts/gendwarfksyms.g") {
		t.Errorf("a name passed as a value is not a call through the generated header, got %+v", f.Relations)
	}
	if f := mustFact(t, ff, "drivers/block/xen.back"); hasRelation(f, facts.RelCalls, "scripts/gendwarfksyms.genksyms_only") {
		t.Errorf("an architecture's <asm/xen/hypervisor.h> is a configured include, not a generated one, got %+v", f.Relations)
	}
	if f := mustFact(t, ff, "tools/perf/util/bpf_skel.lock"); hasRelation(f, facts.RelCalls, "mm.bpf_get_mem_cgroup") {
		t.Errorf("lock.bpf.c's vmlinux.h is the one in its own tree, which does not declare it, got %+v", f.Relations)
	}
}

// A name a file passes to a macro of its own that makes a string of it is a
// symbol it looks up by name (dlsym): it names the one definition.
func TestNameLookedUpByAStringizingMacroBindsTheOneDefinition(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"metadata/class.c": `void *mono_class_from_name(void *image, const char *ns, const char *name) { return 0; }
int mono_paste(void) { return 0; }`,
		"tests/libtest.c": "#include <stdio.h>\n#include <dlfcn.h>\n" + `static void *(*sym_mono_class_from_name)(void *, const char *, const char *);
static int (*sym_mono_paste)(void);
#define SYM_LOOKUP(name) do { \\
	sym_##name = lookup_mono_symbol (#name); \\
} while (0)
#define PASTE_ONLY(name) sym_##name = 0
#define REGISTER(func) register_info ((void *)func, #func)
#define INSN(op) asm volatile (" " #op " 0,%0" : : "r" (0))
static void *lookup_mono_symbol(const char *n) { return dlsym(RTLD_DEFAULT, n); }
void init(void) {
	SYM_LOOKUP (mono_class_from_name);
	PASTE_ONLY (mono_paste);
	REGISTER (pthread_getspecific);
	INSN (lfd);
}`,
		"arch/powerpc/math-emu/lfd.c": `int lfd(void *frD, void *ea) { return 0; }`,
		"wasi/runtime/stubs.c":        `void *pthread_getspecific(int key) { return 0; }`,
	})
	f := mustFact(t, ff, "tests.init")
	if !hasRelation(f, facts.RelCalls, "metadata.mono_class_from_name") {
		t.Errorf("SYM_LOOKUP looks mono_class_from_name up by name, got %+v", f.Relations)
	}
	if hasRelation(f, facts.RelCalls, "metadata.mono_paste") {
		t.Errorf("PASTE_ONLY makes no string of its argument, got %+v", f.Relations)
	}
	if hasRelation(f, facts.RelCalls, "arch/powerpc/math-emu.lfd") {
		t.Errorf("INSN glues its argument into an instruction, no name to look up, got %+v", f.Relations)
	}
	if hasRelation(f, facts.RelCalls, "wasi/runtime.pthread_getspecific") {
		t.Errorf("REGISTER takes its argument as a value too: the C library's, got %+v", f.Relations)
	}
}
