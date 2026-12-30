package pythonimports

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func pkg(repo, dir, name string) facts.Fact {
	return facts.Fact{Kind: facts.KindModule, Name: dir, File: dir, Repo: repo,
		Props: map[string]any{"language": "python", facts.PropImportPackage: name}}
}

func sym(repo, module, name, kind string, rels ...facts.Relation) facts.Fact {
	return facts.Fact{Kind: facts.KindSymbol, Name: module + "." + name, File: module + ".py", Repo: repo,
		Props: map[string]any{"language": "python", "symbol_kind": kind}, Relations: rels}
}

// from is `from <target> import <names>` in file; names are what an __init__.py re-exports.
func from(repo, file, target string, names ...string) facts.Fact {
	props := map[string]any{"language": "python", "from": true}
	if len(names) > 0 {
		props[facts.PropReexports] = names
	}
	return facts.Fact{Kind: facts.KindDependency, Name: file + " -> " + target, File: file, Repo: repo, Props: props,
		Relations: []facts.Relation{{Kind: facts.RelImports, Target: target}}}
}

func caller(repo, name string, refs ...string) facts.Fact {
	f := sym(repo, "src/shop/pay", name, facts.SymbolFunc)
	f.SetProp(facts.PropOutsideRefs, refs)
	return f
}

// money is a library: amounts declares, the package re-exports, legacy only imports.
func money(repo string) []facts.Fact {
	return []facts.Fact{
		pkg(repo, "src/money", "money"),
		sym(repo, "src/money/amounts", "round_up", facts.SymbolFunc),
		sym(repo, "src/money/amounts", "Document", facts.SymbolClass),
		sym(repo, "src/money/amounts", "Document.archive", facts.SymbolMethod),
		sym(repo, "src/money/amounts", "Receipt", facts.SymbolClass, facts.Relation{Kind: facts.RelImplements, Target: "src/money/amounts.Document"}),
		sym(repo, "src/money/amounts", "Receipt.total", facts.SymbolMethod),
		sym(repo, "src/money/__init__", "version", facts.SymbolFunc),
		from(repo, "src/money/__init__.py", "src/money/amounts", "round_up"),
		from(repo, "src/money/legacy.py", "src/money/amounts"),
	}
}

func bind(t *testing.T, s *facts.Store) {
	t.Helper()
	if err := New().Bind(context.Background(), s); err != nil {
		t.Fatal(err)
	}
}

func rels(s *facts.Store, name string) []string {
	var out []string
	for _, r := range s.LookupByExactName("src/shop/pay." + name)[0].Relations {
		out = append(out, r.Kind+" "+r.Target)
	}
	slices.Sort(out)
	return out
}

func TestBind_LinksWhatAnotherRepositoryDeclares(t *testing.T) {
	for _, c := range []struct{ ref, rel, to string }{
		{"calls money.amounts.round_up", "calls money.amounts.round_up", "src/money/amounts.round_up"},
		{"calls money.round_up", "calls money.round_up", "src/money/amounts.round_up"},
		{"calls money.version", "calls money.version", "src/money/__init__.version"},
		{"calls money.legacy.round_up", "calls money.legacy.round_up", "src/money/amounts.round_up"},
		{"instantiates money.amounts.Receipt Receipt", "instantiates money.amounts.Receipt", "src/money/amounts.Receipt"},
		{"implements money.legacy.Receipt Base", "implements money.legacy.Receipt", "src/money/amounts.Receipt"},
		{"calls money.amounts.Receipt.total", "calls money.amounts.Receipt.total", "src/money/amounts.Receipt.total"},
		{"calls money.amounts.Receipt.archive", "calls money.amounts.Receipt.archive", "src/money/amounts.Document.archive"},
		// A member the class does not declare names the class.
		{"calls money.amounts.Receipt.EUR", "names money.amounts.Receipt.EUR", "src/money/amounts.Receipt"},
		// Nothing declares it: a class keeps the name as written, a function has no edge.
		{"calls money.amounts.gone", "", ""},
		{"instantiates money.amounts.Gone Gone", "instantiates Gone", ""},
		{"calls other.round_up", "", ""},
	} {
		s := facts.NewStore()
		s.Add(money("lib")...)
		s.Add(caller("app", "f", c.ref))
		bind(t, s)
		var want []string
		if c.rel != "" {
			want = []string{c.rel}
		}
		if got := rels(s, "f"); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: relations %v, want %v", c.ref, got, want)
		}
		aliases := map[string]facts.FactKey{}
		Aliases(s, aliases)
		_, dotted, _ := cutRef(c.ref)
		if got := aliases[dotted]; got.Name != c.to || (c.to != "" && got.Repo != "lib") {
			t.Errorf("%s: alias %v, want %s in lib", c.ref, got, c.to)
		}
	}
}

func cutRef(s string) (kind, dotted, written string) {
	r := parseRef(s)
	return r.kind, r.target, r.written
}

// Two repositories installing the package, or the caller's own doing so, leave a
// reference alone: the graph cannot tell which one is meant.
func TestBind_AmbiguousOrOwnPackageLinksNothing(t *testing.T) {
	s := facts.NewStore()
	s.Add(money("lib")...)
	s.Add(money("fork")...)
	s.Add(caller("app", "f", "calls money.round_up"))
	s.Add(caller("lib", "g", "calls money.round_up"))
	bind(t, s)
	for _, name := range []string{"f", "g"} {
		if got := rels(s, name); got != nil {
			t.Errorf("%s relations = %v, want none", name, got)
		}
	}
}

// Imports that lead back to each other end the search.
func TestBind_ImportCycleEnds(t *testing.T) {
	s := facts.NewStore()
	s.Add(pkg("lib", "money", "money"),
		from("lib", "money/a.py", "money/b"), from("lib", "money/b.py", "money/a"),
		from("lib", "money/__init__.py", "money/a", "lost"),
		caller("app", "f", "calls money.a.lost", "calls money.lost"))
	bind(t, s)
	if got := rels(s, "f"); got != nil {
		t.Errorf("relations = %v, want none", got)
	}
}

// Binding again changes nothing, and a library that changed or left is followed.
func TestBind_FollowsTheLibraryAsItChanges(t *testing.T) {
	s := facts.NewStore()
	s.Add(money("lib")...)
	s.Add(caller("app", "f", "calls money.round_up", "instantiates money.amounts.Receipt Receipt", "calls money.amounts.Receipt.EUR"))
	bind(t, s)
	first := rels(s, "f")
	bind(t, s)
	if got := rels(s, "f"); !reflect.DeepEqual(got, first) || len(got) != 3 {
		t.Fatalf("second bind: %v, first %v", got, first)
	}
	app := s.LookupByExactName("src/shop/pay.f")[0]
	alone := facts.NewStore()
	alone.Add(app)
	bind(t, alone)
	if got, want := rels(alone, "f"), []string{"instantiates Receipt"}; !reflect.DeepEqual(got, want) {
		t.Errorf("without the library: %v, want %v", got, want)
	}
}
