package inheritedcalls

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func symbol(name, kind string, rels ...facts.Relation) facts.Fact {
	return facts.Fact{Kind: facts.KindSymbol, Name: name, Repo: "r", File: "f.py",
		Props: map[string]any{"symbol_kind": kind}, Relations: rels}
}

func calls(t string) facts.Relation { return facts.Relation{Kind: facts.RelCalls, Target: t} }

func store() *facts.Store {
	s := facts.NewStore()
	s.Add(
		symbol("lib.Base", facts.SymbolClass),
		symbol("lib.Base.run", facts.SymbolMethod),
		symbol("app.Concrete", facts.SymbolClass, facts.Relation{Kind: facts.RelImplements, Target: "lib.Base"}),
		symbol("app.Concrete.step", facts.SymbolMethod),
		symbol("app.main", facts.SymbolFunc, calls("app.Concrete.run"), calls("app.Concrete.step"), calls("app.Concrete.gone"), calls("print")),
		symbol("app.twice", facts.SymbolFunc, calls("lib.Base.run"), calls("app.Concrete.run")),
	)
	return s
}

func one(s *facts.Store, name string) facts.Fact { return s.LookupByExactName(name)[0] }

func targets(f facts.Fact) []string {
	var out []string
	for _, r := range f.Relations {
		if r.Kind == facts.RelCalls {
			out = append(out, r.Target)
		}
	}
	return out
}

// A call spelled through the subclass reaches the declaration it inherits, and the
// caller keeps the spelling. A call to the subclass's own member, to a member nobody
// declares, or to no type is left as it was.
func TestBind_ACallThroughASubclassReachesTheInheritedMember(t *testing.T) {
	s := store()
	if err := New().Bind(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	main := one(s, "app.main")
	if got, want := targets(main), []string{"lib.Base.run", "app.Concrete.step", "app.Concrete.gone", "print"}; !reflect.DeepEqual(got, want) {
		t.Errorf("calls = %v, want %v", got, want)
	}
	if got := main.PropAny(facts.PropInheritedCalls); !reflect.DeepEqual(got, []string{"app.Concrete.run"}) {
		t.Errorf("%s = %v", facts.PropInheritedCalls, got)
	}
}

// A caller that already calls the declaration does not get it twice, and a second
// run changes nothing.
func TestBind_NoDuplicateEdgeAndIdempotent(t *testing.T) {
	s := store()
	b := New()
	_ = b.Bind(context.Background(), s)
	first := s.All()
	_ = b.Bind(context.Background(), s)
	if !reflect.DeepEqual(first, s.All()) {
		t.Error("a second run changed the facts")
	}
	if got := targets(one(s, "app.twice")); !reflect.DeepEqual(got, []string{"lib.Base.run"}) {
		t.Errorf("calls = %v, want the declaration once", got)
	}
}

// A method's calls on its own object that its file could not place resolve through
// its type's bases: a member it inherits, and a member of an attribute a base class
// declares. An entry that lands on no symbol adds nothing, and the working props are
// gone afterwards.
func TestBind_MemberCallsResolveThroughTheBases(t *testing.T) {
	base := symbol("lib.Base", facts.SymbolClass)
	base.Props[facts.PropFieldTypes] = map[string]any{"helper": "Helper"}
	handle := symbol("app.Concrete.handle", facts.SymbolMethod)
	handle.Props[facts.PropMemberCalls] = []any{"common", "helper.work", "helper.gone", "nothing", "repo.save"}
	s := facts.NewStore()
	s.Add(
		base,
		symbol("lib.Base.common", facts.SymbolMethod),
		symbol("lib.Helper", facts.SymbolClass),
		symbol("lib.Helper.work", facts.SymbolMethod),
		symbol("app.Concrete", facts.SymbolClass, facts.Relation{Kind: facts.RelImplements, Target: "lib.Base"}),
		handle,
	)
	if err := New().Bind(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	got := one(s, "app.Concrete.handle")
	if want := []string{"lib.Base.common", "lib.Helper.work"}; !reflect.DeepEqual(targets(got), want) {
		t.Errorf("calls = %v, want %v", targets(got), want)
	}
	if _, ok := got.Prop(facts.PropMemberCalls); ok {
		t.Error("member_calls is kept")
	}
	if _, ok := one(s, "lib.Base").Prop(facts.PropFieldTypes); ok {
		t.Error("field_types is kept")
	}
}

// A method's reads of its own object's members that its file could not place name
// the method an ancestor declares; a read landing on no method adds nothing, and the
// working prop is gone afterwards.
func TestBind_MemberNamesResolveThroughTheBases(t *testing.T) {
	handle := symbol("app.Concrete.handle", facts.SymbolMethod)
	handle.Props[facts.PropMemberNames] = []any{"common", "data", "handle"}
	s := facts.NewStore()
	s.Add(
		symbol("lib.Base", facts.SymbolClass),
		symbol("lib.Base.common", facts.SymbolMethod),
		symbol("lib.Other", facts.SymbolClass),
		symbol("lib.Other.data", facts.SymbolMethod),
		symbol("app.Concrete", facts.SymbolClass, facts.Relation{Kind: facts.RelImplements, Target: "lib.Base"}),
		handle,
	)
	if err := New().Bind(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	got := one(s, "app.Concrete.handle")
	var names []string
	for _, r := range got.Relations {
		if r.Kind == facts.RelNames {
			names = append(names, r.Target)
		}
	}
	if want := []string{"lib.Base.common"}; !reflect.DeepEqual(names, want) {
		t.Errorf("names = %v, want %v", names, want)
	}
	if len(targets(got)) != 0 {
		t.Errorf("a read became a call: %v", targets(got))
	}
	if _, ok := got.Prop(facts.PropMemberNames); ok {
		t.Error("member_names is kept")
	}
}

// A member call resolved through a base class is named by its declaration in the
// in-loop lists too, in place, so the depths beside them stay aligned; an entry the
// binder did not resolve keeps its text.
func TestBind_MemberCallsRenameTheInLoopLists(t *testing.T) {
	base := symbol("lib.Base", facts.SymbolClass)
	base.Props[facts.PropFieldTypes] = map[string]any{"helper": "Helper"}
	handle := symbol("app.Concrete.handle", facts.SymbolMethod)
	handle.Props[facts.PropMemberCalls] = []any{"helper.work", "helper.gone"}
	handle.Props["calls_in_loop"] = []any{"list.add", "helper.work", "helper.gone"}
	handle.Props["calls_in_scaling_loop"] = []any{"helper.work", "helper.gone"}
	handle.Props["calls_in_scaling_loop_depth"] = []any{1, 2}
	s := facts.NewStore()
	s.Add(
		base,
		symbol("lib.Helper", facts.SymbolClass),
		symbol("lib.Helper.work", facts.SymbolMethod),
		symbol("app.Concrete", facts.SymbolClass, facts.Relation{Kind: facts.RelImplements, Target: "lib.Base"}),
		handle,
	)
	if err := New().Bind(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	got := one(s, "app.Concrete.handle")
	if l := got.PropStrings("calls_in_loop"); !reflect.DeepEqual(l, []string{"list.add", "lib.Helper.work", "helper.gone"}) {
		t.Errorf("calls_in_loop = %v", l)
	}
	if l := got.PropStrings("calls_in_scaling_loop"); !reflect.DeepEqual(l, []string{"lib.Helper.work", "helper.gone"}) {
		t.Errorf("calls_in_scaling_loop = %v", l)
	}
}

// C and C++ in-loop lists name the declaration a member call resolves to, as every
// other language's do.
func TestBind_MemberCallsRenameCFamilyInLoopText(t *testing.T) {
	base := symbol("lib.Base", facts.SymbolClass)
	base.Props[facts.PropFieldTypes] = map[string]any{"helper": "Helper"}
	handle := symbol("app.Concrete.handle", facts.SymbolMethod)
	handle.File = "src/concrete.cpp"
	handle.Props[facts.PropMemberCalls] = []any{"helper.work"}
	handle.Props["calls_in_loop"] = []any{"helper.work"}
	s := facts.NewStore()
	s.Add(base, symbol("lib.Helper", facts.SymbolClass), symbol("lib.Helper.work", facts.SymbolMethod),
		symbol("app.Concrete", facts.SymbolClass, facts.Relation{Kind: facts.RelImplements, Target: "lib.Base"}), handle)
	if err := New().Bind(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	got := one(s, "app.Concrete.handle")
	if l := got.PropStrings("calls_in_loop"); !reflect.DeepEqual(l, []string{"lib.Helper.work"}) {
		t.Errorf("calls_in_loop = %v", l)
	}
	if !reflect.DeepEqual(targets(got), []string{"lib.Helper.work"}) {
		t.Errorf("the calls edge is missing: %v", targets(got))
	}
}

// A call through a subclass made in a loop names the inherited declaration in the
// in-loop lists too, so the performance analyzer reads the callee, in C++ as well.
func TestBind_ACallThroughASubclassInALoopIsRenamed(t *testing.T) {
	s := store()
	loop := symbol("app.each", facts.SymbolFunc, calls("app.Concrete.run"))
	loop.Props["calls_in_loop"] = []string{"app.Concrete.run", "app.Concrete.step"}
	loop.Props["calls_in_scaling_loop"] = []string{"app.Concrete.run"}
	loop.Props["calls_on_loop_element"] = []string{"app.Concrete.run"}
	cpp := symbol("app.native", facts.SymbolFunc, calls("app.Concrete.run"))
	cpp.File = "native.cpp"
	cpp.Props["calls_in_loop"] = []string{"app.Concrete.run"}
	s.Add(loop, cpp)
	if err := New().Bind(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	each := one(s, "app.each")
	if got, want := each.PropStrings("calls_in_loop"), []string{"lib.Base.run", "app.Concrete.step"}; !reflect.DeepEqual(got, want) {
		t.Errorf("calls_in_loop = %v, want %v", got, want)
	}
	if got, want := each.PropStrings("calls_in_scaling_loop"), []string{"lib.Base.run"}; !reflect.DeepEqual(got, want) {
		t.Errorf("calls_in_scaling_loop = %v, want %v", got, want)
	}
	if got, want := each.PropStrings("calls_on_loop_element"), []string{"lib.Base.run"}; !reflect.DeepEqual(got, want) {
		t.Errorf("calls_on_loop_element = %v, want %v", got, want)
	}
	if got := one(s, "app.native").PropStrings("calls_in_loop"); !reflect.DeepEqual(got, []string{"lib.Base.run"}) {
		t.Errorf("C++ calls_in_loop = %v, want the declaration", got)
	}
}

func impl(t string) facts.Relation { return facts.Relation{Kind: facts.RelImplements, Target: t} }

// declared is a type whose bases are written in this order; its relations are
// sorted, as in a store.
func declared(name string, bases ...string) facts.Fact {
	rels := make([]facts.Relation, 0, len(bases))
	for _, b := range slices.Sorted(slices.Values(bases)) {
		rels = append(rels, impl(b))
	}
	f := symbol(name, facts.SymbolClass, rels...)
	f.Props[facts.PropBaseOrder] = bases
	return f
}

func superCaller(name string, members ...string) facts.Fact {
	f := symbol(name, facts.SymbolMethod)
	f.Props[facts.PropSuperCalls] = members
	return f
}

// A super() call reaches the first type after the method's own, in C3 order, that
// declares the member: a grandparent through a base that does not, and in a
// hierarchy where C3 and a breadth-first walk disagree, the one C3 names. A base
// outside the repository ends the search, except object and the typing bases; a
// member no base declares adds nothing, and the working prop is gone afterwards.
func TestBind_SuperCallsFollowTheMRO(t *testing.T) {
	s := facts.NewStore()
	s.Add(
		symbol("a.Base", facts.SymbolClass),
		symbol("a.Base.save", facts.SymbolMethod),
		symbol("a.Mid", facts.SymbolClass, impl("a.Base")),
		symbol("a.Mid.other", facts.SymbolMethod),
		symbol("a.Repo", facts.SymbolClass, impl("a.Mid")),
		superCaller("a.Repo.save", "save", "missing"),

		// D2(B, C), B(Y): C3 is D2, B, Y, C; breadth first would reach C first.
		symbol("a.Y", facts.SymbolClass),
		symbol("a.Y.m", facts.SymbolMethod),
		symbol("a.B", facts.SymbolClass, impl("a.Y")),
		symbol("a.C", facts.SymbolClass),
		symbol("a.C.m", facts.SymbolMethod),
		declared("a.D", "a.C", "a.B"),
		superCaller("a.D.m", "m"),
		// The same bases the other way round: C first.
		declared("a.D2", "a.B", "a.C"),
		superCaller("a.D2.m", "m"),

		// An outside base first may declare it: no edge. object is not such a base.
		declared("a.E", "z.Mixin", "a.Base"),
		superCaller("a.E.save", "save"),
		symbol("a.Plain", facts.SymbolClass, impl("object")),
		declared("a.F", "a.Plain", "a.Base"),
		superCaller("a.F.save", "save", "__init__"),
		// A bare spelling the extractor left unresolved is outside the repository,
		// even with a namesake here (a.Model): no guess, so no edge.
		symbol("a.Model", facts.SymbolClass),
		symbol("a.Model.save", facts.SymbolMethod),
		declared("a.G", "a.Mid", "Model"),
		superCaller("a.G.other", "save"),
		declared("a.H", "Model", "a.Mid"),
		superCaller("a.H.other", "save"),
	)
	if err := New().Bind(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string][]string{
		"a.Repo.save": {"a.Base.save"},
		"a.D.m":       {"a.C.m"},
		"a.D2.m":      {"a.Y.m"},
		"a.E.save":    nil,
		"a.G.other":   {"a.Base.save"},
		"a.H.other":   nil,
		"a.F.save":    {"a.Base.save"},
	} {
		f := one(s, name)
		if got := targets(f); !reflect.DeepEqual(got, want) {
			t.Errorf("%s calls %v, want %v", name, got, want)
		}
		if _, ok := f.Prop(facts.PropSuperCalls); ok {
			t.Errorf("%s keeps %s", name, facts.PropSuperCalls)
		}
	}
}

// Where no order can be had, a super() call binds nothing: a hierarchy C3 cannot
// order, a cycle of bases, a type whose base is one of those, and a super() call
// outside a class. A type listed as its own base is read without it, and a type
// declared twice keeps the bases of its first declaration.
func TestBind_SuperCallsWithoutAnOrderBindNothing(t *testing.T) {
	dup := declared("a.Twice", "a.Other")
	dup.File = "g.py"
	s := facts.NewStore()
	s.Add(
		symbol("a.Base", facts.SymbolClass),
		symbol("a.Base.save", facts.SymbolMethod),
		symbol("a.Other", facts.SymbolClass),
		symbol("a.Other.save", facts.SymbolMethod),

		// X(A, B) and Y(B, A) leave Z(X, Y) no consistent order.
		symbol("a.A", facts.SymbolClass, impl("a.Base")),
		symbol("a.B", facts.SymbolClass, impl("a.Base")),
		declared("a.X", "a.A", "a.B"),
		declared("a.Y", "a.B", "a.A"),
		declared("a.Z", "a.X", "a.Y"),
		superCaller("a.Z.save", "save"),
		// A cycle, and a type above it.
		symbol("a.C1", facts.SymbolClass, impl("a.C2")),
		symbol("a.C2", facts.SymbolClass, impl("a.C1")),
		superCaller("a.C1.save", "save"),
		declared("a.Above", "a.C1", "a.Base"),
		superCaller("a.Above.save", "save"),
		// Not in a class.
		superCaller("a.free", "save"),

		declared("a.Self", "a.Self", "a.Base"),
		superCaller("a.Self.save", "save"),
		declared("a.Twice", "a.Base"),
		dup,
		superCaller("a.Twice.save", "save"),
	)
	if err := New().Bind(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string][]string{
		"a.Z.save":     nil,
		"a.C1.save":    nil,
		"a.Above.save": nil,
		"a.free":       nil,
		"a.Self.save":  {"a.Base.save"},
		"a.Twice.save": {"a.Base.save"},
	} {
		if got := targets(one(s, name)); !reflect.DeepEqual(got, want) {
			t.Errorf("%s calls %v, want %v", name, got, want)
		}
	}
}

// In TypeScript a call through a subclass reaches a field of the base class that holds a
// function. In a language where a call cannot, the field is no target.
func TestBind_ACallThroughASubclassReachesAnInheritedField(t *testing.T) {
	for lang, want := range map[string]string{"typescript": "lib.Base.onDid", "java": "app.View.onDid"} {
		s := facts.NewStore()
		field := symbol("lib.Base.onDid", facts.SymbolVariable)
		field.SetProp("language", lang)
		s.Add(
			symbol("lib.Base", facts.SymbolClass), field,
			symbol("app.View", facts.SymbolClass, facts.Relation{Kind: facts.RelImplements, Target: "lib.Base"}),
			symbol("app.main", facts.SymbolFunc, calls("app.View.onDid")),
		)
		if err := New().Bind(context.Background(), s); err != nil {
			t.Fatal(err)
		}
		if got := targets(one(s, "app.main")); !reflect.DeepEqual(got, []string{want}) {
			t.Errorf("%s: calls = %v, want %s", lang, got, want)
		}
	}
}
