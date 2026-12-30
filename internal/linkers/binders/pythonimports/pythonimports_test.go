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

// A module's class alias reaches the class it names.
func TestBind_FollowsAClassAlias(t *testing.T) {
	s := facts.NewStore()
	s.Add(money("lib")...)
	s.Add(facts.Fact{Kind: facts.KindModule, Name: "src/money", File: "src/money", Repo: "lib",
		Props: map[string]any{"language": "python", facts.PropClassAliases: map[string]any{"legacy.Bill": "Receipt", "__init__.Loop": "Loop"}}})
	s.Add(caller("app", "f", "instantiates money.legacy.Bill Bill", "calls money.legacy.Bill.total", "instantiates money.Loop Loop"))
	bind(t, s)
	if got, want := rels(s, "f"), []string{"calls money.legacy.Bill.total", "instantiates Loop", "instantiates money.legacy.Bill"}; !reflect.DeepEqual(got, want) {
		t.Errorf("relations = %v, want %v", got, want)
	}
	aliases := map[string]facts.FactKey{}
	Aliases(s, aliases)
	if got := aliases["money.legacy.Bill"].Name; got != "src/money/amounts.Receipt" {
		t.Errorf("alias leads to %q", got)
	}
}

// Inherited members are looked up on the listed bases in order. A super() call ends at a
// base nothing loaded declares, a call on self goes on; a member no base has links nothing.
func TestBindInherited(t *testing.T) {
	member := func(name string, entries ...string) facts.Fact {
		f := sym("app", "src/shop/pay", name, facts.SymbolMethod)
		f.SetProp(facts.PropOutsideMembers, entries)
		return f
	}
	add := func(s *facts.Store) {
		s.Add(member("self_", "self total - other.Mixin money.amounts.Receipt"),
			member("super_", "super total - money.amounts.Receipt"),
			member("super_stops", "super total - other.Mixin money.amounts.Receipt"),
			member("deep", "self archive - money.amounts.Receipt"),
			member("none", "self model_dump - money.amounts.Receipt"),
			member("through", "self total src/shop/pay.Bill.total money.amounts.Receipt"))
		for _, f := range s.LookupByExactName("src/shop/pay.through") {
			if f.Relations != nil {
				return
			}
		}
		s.UpdateWhere(func(f *facts.Fact) {
			if f.Name == "src/shop/pay.through" {
				f.Relations = []facts.Relation{{Kind: facts.RelCalls, Target: "src/shop/pay.Bill.total"}}
			}
		})
	}
	run := func(s *facts.Store) map[string][]string {
		if err := NewInherited().Bind(context.Background(), s); err != nil {
			t.Fatal(err)
		}
		out := map[string][]string{}
		for _, n := range []string{"self_", "super_", "super_stops", "deep", "none", "through"} {
			if r := rels(s, n); r != nil {
				out[n] = r
			}
		}
		return out
	}
	s := facts.NewStore()
	s.Add(money("lib")...)
	add(s)
	want := map[string][]string{
		"self_":   {"calls money.amounts.Receipt.total"},
		"super_":  {"calls money.amounts.Receipt.total"},
		"deep":    {"calls money.amounts.Receipt.archive"},
		"through": {"calls money.amounts.Receipt.total"},
	}
	for range 2 {
		if got := run(s); !reflect.DeepEqual(got, want) {
			t.Fatalf("relations = %v, want %v", got, want)
		}
	}
	aliases := map[string]facts.FactKey{}
	Aliases(s, aliases)
	if got := aliases["money.amounts.Receipt.archive"].Name; got != "src/money/amounts.Document.archive" {
		t.Errorf("archive leads to %q", got)
	}
	// Without the library the call through the subclass is as written, the rest are gone.
	alone := facts.NewStore()
	for _, f := range s.FactsRef() {
		if f.Repo == "app" {
			alone.Add(f)
		}
	}
	if got, want := run(alone), map[string][]string{"through": {"calls src/shop/pay.Bill.total"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("without the library: %v, want %v", got, want)
	}
}

// A library class may inherit the member from a third repository.
func TestBind_MemberOfABaseInAThirdRepository(t *testing.T) {
	s := facts.NewStore()
	s.Add(money("lib")...)
	bill := sym("mid", "bills/base", "Bill", facts.SymbolClass)
	bill.SetProp(facts.PropOutsideRefs, []string{"implements money.amounts.Receipt Receipt"})
	s.Add(pkg("mid", "bills", "bills"), bill, caller("app", "f", "calls bills.base.Bill.archive"))
	bind(t, s)
	aliases := map[string]facts.FactKey{}
	Aliases(s, aliases)
	if got := aliases["bills.base.Bill.archive"]; got.Repo != "lib" || got.Name != "src/money/amounts.Document.archive" {
		t.Errorf("archive leads to %v", got)
	}
}
