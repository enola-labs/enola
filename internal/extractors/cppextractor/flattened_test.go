package cppextractor

import (
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
	c "github.com/tree-sitter/tree-sitter-c/bindings/go"
)

// The parser gives up on a function with an `else if` behind a conditional, and on
// the file after it.
const flattenedSource = `#define RO_ATTR(name) struct attr attr_##name = { .show = name##_show }

/**
 * The structure a type names.
 */
static unsigned char *struct_ptr(struct info *sbi, int type)
{
	if (type == GC)
		return (unsigned char *)sbi->gc;
#ifdef CONFIG_FAULT
	else if (type == RATE ||
		type == KIND)
		return (unsigned char *)opt(sbi);
#endif
	else if (type == CPRC)
		return (unsigned char *)cprc(sbi);
	return NULL;
}

static int first_show(struct info *sbi)
{
	return use(struct_ptr(sbi, 1));
}

MODULE_ATTR(first, first_show);

static int state_show(struct info *sbi)
{
	return first_show(sbi);
}
RO_ATTR(state);
late_initcall(state_show);
`

func TestFlattenedFunctionIsRecovered(t *testing.T) {
	ff := extractProject(t, map[string]string{"fs/sysfs.c": flattenedSource})
	f := mustFact(t, ff, "fs.struct_ptr@sysfs_c")
	if f.Line != 6 || f.EndLine != 18 {
		t.Errorf("span %d-%d, want 6-18", f.Line, f.EndLine)
	}
	for _, callee := range []string{"fs.opt", "fs.cprc"} {
		if !hasRelation(f, facts.RelCalls, callee) {
			t.Errorf("struct_ptr calls %s: %+v", callee, f.Relations)
		}
	}
	if !strings.Contains(f.PropString(facts.PropDoc), "structure a type names") {
		t.Errorf("doc = %q", f.PropString(facts.PropDoc))
	}
}

// What follows the function in the same misread region is read on its own.
func TestFlattenedFunctionDoesNotSwallowTheRestOfTheFile(t *testing.T) {
	ff := extractProject(t, map[string]string{"fs/sysfs.c": flattenedSource})
	if !hasRelation(mustFact(t, ff, "fs.first_show@sysfs_c"), facts.RelCalls, "fs.struct_ptr@sysfs_c") {
		t.Error("first_show calls struct_ptr")
	}
	mod := mustFact(t, ff, "fs")
	for _, fn := range []string{"fs.first_show@sysfs_c", "fs.state_show@sysfs_c"} {
		if !hasRelation(mod, facts.RelCalls, fn) {
			t.Errorf("a file-scope macro call names %s: %+v", fn, mod.Relations)
		}
	}
	for _, r := range mod.Relations {
		if strings.HasSuffix(r.Target, ".opt") || strings.Contains(r.Target, "struct_ptr") {
			t.Errorf("a call inside a body is the function's, not the file's: %+v", r)
		}
	}
}

// The directive above the function is not one of its specifiers.
func TestFlattenedFunctionUnderGuardKeepsItsNeighbour(t *testing.T) {
	src := strings.Replace(flattenedSource, "/**\n * The structure a type names.\n */\n", "#ifdef CONFIG_EVENTS\n", 1)
	src = strings.Replace(src, "static int first_show", "static int event(struct info *sbi)\n{\n\treturn 0;\n}\n#endif\n\nstatic int first_show", 1)
	ff := extractProject(t, map[string]string{"fs/sysfs.c": src})
	if f := mustFact(t, ff, "fs.struct_ptr@sysfs_c"); f.Line != 4 {
		t.Errorf("struct_ptr at line %d, want 4", f.Line)
	}
	mustFact(t, ff, "fs.event@sysfs_c")
	mustFact(t, ff, "fs.first_show@sysfs_c")
}

// A brace each branch opens leaves no parse of all the branches together.
func TestFlattenedFunctionFallsBackToFirstBranches(t *testing.T) {
	src := strings.Replace(flattenedSource, "	else if (type == CPRC)\n", `#ifdef CONFIG_AO
	if (is_ao(type)) {
#else
	if (0) {
#endif
		first(type);
#if 0
	} else if (old(type)) {
#else
	} else if (second(type)) {
#endif
		third(type);
	}
	if (type == CPRC)
`, 1)
	ff := extractProject(t, map[string]string{"fs/sysfs.c": src})
	f := mustFact(t, ff, "fs.struct_ptr@sysfs_c")
	for _, callee := range []string{"fs.opt", "fs.is_ao", "fs.first", "fs.second", "fs.third", "fs.cprc"} {
		if !hasRelation(f, facts.RelCalls, callee) {
			t.Errorf("struct_ptr calls %s: %+v", callee, f.Relations)
		}
	}
	if hasRelation(f, facts.RelCalls, "fs.old") {
		t.Error("struct_ptr calls what #if 0 leaves out")
	}
	mustFact(t, ff, "fs.first_show@sysfs_c")
}

// The file is walked without the function only where that loses no definition.
func TestDefinitionsCountsWhatTheWalkReaches(t *testing.T) {
	count := func(src string, skip string) int {
		parser := sitter.NewParser()
		defer parser.Close()
		if err := parser.SetLanguage(sitter.NewLanguage(c.Language())); err != nil {
			t.Fatal(err)
		}
		w := &astWalker{src: []byte(src), kinds: kindsFor(langC), lang: langC}
		tree := parser.Parse(w.src, nil)
		defer tree.Close()
		var without []recoveredTree
		for i := uint(0); i < tree.RootNode().ChildCount(); i++ {
			if n := tree.RootNode().Child(i); skip != "" && strings.HasPrefix(nodeText(n, w.src), skip) {
				without = append(without, recoveredTree{def: n})
			}
		}
		return w.definitions(tree.RootNode(), without)
	}
	src := "int f(void) { return 1; }\n#ifdef A\nint g(void) { return 2; }\n#endif\nint h(void);\n"
	if n := count(src, ""); n != 2 {
		t.Errorf("%d definitions, want 2", n)
	}
	if n := count(src, "int f"); n != 1 {
		t.Errorf("%d definitions without f, want 1", n)
	}
	if n := count(flattenedSource, ""); n >= 2 {
		t.Errorf("%d definitions in a flattened file, want fewer than its 2 others", n)
	}
}

func TestFileBlocks(t *testing.T) {
	text := func(lang, src string) (out []string) {
		blocks := fileBlocks([]byte(src), lang)
		for i := range src {
			if end, ok := blocks[uint(i)]; ok {
				out = append(out, strings.Join(strings.Fields(src[i:end+1]), " "))
			}
		}
		return out
	}
	for _, c := range []struct{ name, lang, src, want string }{
		{"literals and comments", langC, "int f(void)\n{\n /* } */ // }\n s = \"}\\\"}\"; c = '}';\n}\nint g;", "{ /* } */ // } s = \"}\\\"}\"; c = '}'; }"},
		{"a brace each branch opens", langC, "int f(void)\n{\n#if A\n if (a) {\n#else\n if (b) {\n#endif\n }\n}\nint g(void) { }\n", "{ #if A if (a) { #else if (b) { #endif } }|{ }"},
		{"extern C", langC, "#ifdef __cplusplus\nextern \"C\" {\n#endif\nint f(void) { }\n#ifdef __cplusplus\n}\n#endif\n", "{ }"},
		{"extern C in C++", langCpp, "extern \"C\" {\nint f(void) { }\n}\nint g() { x; }\n", "{ }|{ x; }"},
		{"a macro body", langC, "#define B {\\\n {\nint f(void) { }\n", "{ }"},
	} {
		if got := strings.Join(text(c.lang, c.src), "|"); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
