package cppextractor

import (
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A directory's name may have dots of its own, so the dot that ends it is not the
// first one in a fact's name.

func TestCutFactDir(t *testing.T) {
	for _, c := range []struct{ name, dir, scoped string }{
		{"src.run", "src", "run"},
		{"isp/xnr_1.0.encode", "isp/xnr_1.0", "encode"},
		{"a.b/c/d.encode@x_c", "a.b/c/d", "encode@x_c"},
		{"lib/v1.2.ns::Box<A...>::put", "lib/v1.2", "ns::Box<A...>::put"},
		{"lib/v1.2.Pack<Ts...>", "lib/v1.2", "Pack<Ts...>"},
		{"..run", ".", "run"},
		{"..ns::run", ".", "ns::run"},
		{"run", "run", ""},
	} {
		dir, scoped, _ := cutFactDir(c.name)
		if dir != c.dir || scoped != c.scoped {
			t.Errorf("cutFactDir(%q) = %q, %q; want %q, %q", c.name, dir, scoped, c.dir, c.scoped)
		}
	}
}

func TestFunctionInDottedDirectoryIsCalledFromAnother(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"isp/xnr_1.0/host.h": "void encode_xnr(int x);\n",
		"isp/xnr_1.0/host.c": "#include \"host.h\"\nvoid encode_xnr(int x) { }\n",
		"isp/core/run.c":     "#include \"../xnr_1.0/host.h\"\nvoid run(void) { encode_xnr(1); }\n",
	})
	if !hasRelation(mustFact(t, ff, "isp/core.run"), facts.RelCalls, "isp/xnr_1.0.encode_xnr") {
		t.Errorf("run calls encode_xnr: %+v", mustFact(t, ff, "isp/core.run").Relations)
	}
}

func TestFunctionPointerToFunctionInDottedDirectory(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"isp/xnr_1.0/host.h":  "void encode_xnr(int x);\n",
		"isp/xnr_1.0/host.c":  "#include \"host.h\"\nvoid encode_xnr(int x) { }\n",
		"isp/xnr_1.0/table.c": "#include \"host.h\"\nstruct ops table = { .encode = encode_xnr };\n",
	})
	if !hasRelation(mustFact(t, ff, "isp/xnr_1.0.table"), facts.RelCalls, "isp/xnr_1.0.encode_xnr") {
		t.Error("the table in the dotted directory names encode_xnr")
	}
}

func TestNamespacedHeaderStaticInDottedDirectory(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"lib/v1.2/help.h":  "namespace n { static inline int help(int x) { return x; } }\n",
		"lib/v1.2/use.cpp": "#include \"help.h\"\nnamespace n { int use() { return help(1); } }\n",
	})
	if !hasRelation(mustFact(t, ff, "lib/v1.2.n::use"), facts.RelCalls, "lib/v1.2.n::help@help_h") {
		t.Errorf("use calls the header's static: %+v", mustFact(t, ff, "lib/v1.2.n::use").Relations)
	}
}
