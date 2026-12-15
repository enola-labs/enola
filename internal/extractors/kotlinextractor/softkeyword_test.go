package kotlinextractor

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
	kotlin "github.com/tree-sitter-grammars/tree-sitter-kotlin/bindings/go"
)

// A local named `open` that starts a statement keeps the class around it (#767): the
// grammar alone reads `open[c] = …` as a modifier and loses Planner and its members.
func TestSoftKeywordLocalKeepsEnclosingClass(t *testing.T) {
	src := "package com.example\n\n" +
		"data class Segment(val from: String, val to: String)\n\n" +
		"class Planner {\n" +
		"    fun plan(cuts: List<String>): List<Segment> {\n" +
		"        val open = mutableMapOf<String, Segment>()\n" +
		"        for (c in cuts) {\n" +
		"            open[c] = Segment(c, c)\n" +
		"        }\n" +
		"        return open.values.toList()\n" +
		"    }\n\n" +
		"    fun first(cuts: List<String>): Segment? = plan(cuts).firstOrNull()\n" +
		"}\n"
	all := extractAST(t, src, false)
	for _, name := range []string{"pkg.Segment", "pkg.Planner", "pkg.Planner.plan", "pkg.Planner.first"} {
		if _, ok := findFact(all, name); !ok {
			t.Fatalf("no %s in %v", name, symbolNames(all))
		}
	}
	first, _ := findFact(all, "pkg.Planner.first")
	if !hasRelation(first, "calls", "pkg.Planner.plan") {
		t.Errorf("first lost its call to plan: %v", first.Relations)
	}
}

// Every soft keyword the grammar refuses as a name at the start of a statement keeps
// the class it is in and the member after it.
func TestSoftKeywordStatementFormsKeepClass(t *testing.T) {
	keywords := []string{"open", "sealed", "abstract", "final", "override", "lateinit", "private",
		"public", "internal", "protected", "tailrec", "infix", "inline", "external",
		"crossinline", "noinline", "vararg", "suspend"}
	forms := []string{
		"val K = mutableMapOf<String, Int>()\n        K[\"a\"] = 1",
		"val K = listOf(1)\n        K[0].toString()",
		"val K = listOf(1)\n        K.size",
		"var K = 1\n        K += 2",
		"var K = 1\n        K++",
		"val K = listOf(1)\n        K.forEach { println(it) }",
		"val K = listOf(1)\n        println(K[0])",
	}
	for _, kw := range keywords {
		for _, form := range forms {
			src := "package app\n" +
				"class Host {\n" +
				"    fun f() {\n" +
				"        " + strings.ReplaceAll(form, "K", kw) + "\n" +
				"    }\n" +
				"    fun g() = f()\n" +
				"}\n"
			all := extractAST(t, src, false)
			for _, name := range []string{"pkg.Host", "pkg.Host.f", "pkg.Host.g"} {
				if _, ok := findFact(all, name); !ok {
					t.Errorf("%s / %q: no %s in %v", kw, form, name, symbolNames(all))
				}
			}
		}
	}
}

// A modifier keeps its meaning in a file the rewrite runs on: the rewrite touches only
// keywords the parse left under an error, followed by something no modifier is.
func TestSoftKeywordRealModifiersKept(t *testing.T) {
	src := "package app\n" +
		"open class Base {\n" +
		"    private fun hidden() {}\n" +
		"    internal val inner = 1\n" +
		"    open fun visible() {\n" +
		"        val private = mutableListOf<Int>()\n" +
		"        private[0] = 1\n" +
		"    }\n" +
		"    private // the next line is what this modifies\n" +
		"    fun commented() {}\n" +
		"    val f: suspend () -> Unit = {}\n" +
		"    val size: Int\n" +
		"        get() = 1\n" +
		"}\n"
	all := extractAST(t, src, false)
	for name, exported := range map[string]bool{
		"pkg.Base":           true,
		"pkg.Base.hidden":    false,
		"pkg.Base.visible":   true,
		"pkg.Base.commented": false,
	} {
		f, ok := findFact(all, name)
		if !ok {
			t.Errorf("no %s in %v", name, symbolNames(all))
			continue
		}
		if got := f.PropBool("exported"); got != exported {
			t.Errorf("%s exported = %v, want %v", name, got, exported)
		}
	}
}

// renameStrayKeywords leaves a file the grammar reads whole untouched, and keeps every
// byte offset when it rewrites.
func TestRenameStrayKeywordsKeepsOffsets(t *testing.T) {
	src := []byte("class A {\n  fun f() {\n    val open = mutableMapOf<String, Int>()\n    open[\"a\"] = 1\n  }\n}\n")
	parser, tree := parseKotlinForTest(t, src)
	defer parser.Close()
	defer tree.Close()
	fixed, changed := renameStrayKeywords(tree.RootNode(), src)
	if !changed {
		t.Fatal("no stray keyword found")
	}
	if len(fixed) != len(src) || !strings.Contains(string(fixed), "zzzz[\"a\"] = 1") ||
		!strings.Contains(string(fixed), "val open =") {
		t.Errorf("rewrite = %q", fixed)
	}

	clean := []byte("open class A {\n  private fun f() {}\n}\n")
	parser2, tree2 := parseKotlinForTest(t, clean)
	defer parser2.Close()
	defer tree2.Close()
	if _, changed := renameStrayKeywords(tree2.RootNode(), clean); changed {
		t.Error("rewrote a file that parses")
	}
}

func parseKotlinForTest(t *testing.T, src []byte) (*sitter.Parser, *sitter.Tree) {
	t.Helper()
	parser := sitter.NewParser()
	if err := parser.SetLanguage(sitter.NewLanguage(kotlin.Language())); err != nil {
		t.Fatal(err)
	}
	return parser, parser.Parse(src, nil)
}

// A file whose tree still holds an error node after recovery is named in the
// extraction fact's parsed_with_errors, so the census lists it as partial; a file the
// recovery reads whole is not.
func TestKotlinFileReadInPartIsReported(t *testing.T) {
	dir, rel := writeKotlinRepo(t, map[string]string{
		"src/main/kotlin/app/Planner.kt": "package app\n" +
			"class Planner {\n" +
			"    fun plan(cuts: List<String>) {\n" +
			"        val open = mutableMapOf<String, String>()\n" +
			"        for (c in cuts) { open[c] = c }\n" +
			"    }\n" +
			"}\n",
		"src/main/kotlin/app/Broken.kt": "package app\n" +
			"class Broken {\n" +
			"    fun f( {\n" +
			"}\n",
	})
	all, err := New().Extract(context.Background(), dir, rel)
	if err != nil {
		t.Fatal(err)
	}
	var parse *facts.Fact
	for i := range all {
		if all[i].Kind == facts.KindExtraction && all[i].Name == "kotlin:parse" {
			parse = &all[i]
		}
	}
	if parse == nil {
		t.Fatal("no kotlin:parse extraction fact")
	}
	got, _ := parse.PropAny(facts.PropParsedWithErrors).([]string)
	if want := []string{"src/main/kotlin/app/Broken.kt"}; !slices.Equal(got, want) {
		t.Errorf("parsed_with_errors = %v, want %v", got, want)
	}
}
