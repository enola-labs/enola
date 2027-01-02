package goextractor

import (
	"testing"
)

// shopModule is two packages: resolve declares a type with methods and functions
// returning it, app calls them every way a typed value reaches a method.
func shopModule(app string) map[string]string {
	return map[string]string{
		"go.mod": "module example.com/shop\n\ngo 1.22\n",
		"resolve/resolve.go": `package resolve

type Resolver struct{ Depth int }

func (r Resolver) NodeName(in string) (string, error) { return in, nil }
func (r *Resolver) Reset()                             {}

type Engine struct{ res Resolver }

func (e *Engine) Resolver() Resolver          { return e.res }
func (e *Engine) Pair() (Resolver, error)     { return e.res, nil }
func (e *Engine) Names() []string             { return nil }
func Open(path string) (*Engine, error)      { return &Engine{}, nil }
func Default() Resolver                       { return Resolver{} }

type Source interface {
	Engine() *Engine
}

type Box[T any] struct{ v T }

func (b Box[T]) Get() T { return b.v }
`,
		"app/app.go": "package app\n\nimport \"example.com/shop/resolve\"\n\n" + app,
	}
}

// A parameter's declared type says what a method is called on. This was the
// commonest miss: the call was recorded as the literal "r.NodeName" and reached nothing.
func TestCallOnATypedParameterResolvesToItsMethod(t *testing.T) {
	ff := extractAll(t, shopModule(`
func Analyze(r resolve.Resolver, e *resolve.Engine) (out resolve.Resolver) {
	r.NodeName("x")
	e.Resolver()
	out.Reset()
	func(inner *resolve.Engine) { inner.Names() }(e)
	return out
}
`))
	targets := callTargetsOf(ff, "app.Analyze")
	for _, want := range []string{
		"resolve.Resolver.NodeName", // value parameter
		"resolve.Engine.Resolver",   // pointer parameter
		"resolve.Resolver.Reset",    // named result
		"resolve.Engine.Names",      // a closure's own parameter
	} {
		if !hasTarget(targets, want) {
			t.Errorf("Analyze missing %q; has %v", want, targets)
		}
	}
}

// A call on a call's result is a call on what the first is declared to return.
// These were not recorded at all: the callee was no plain selector chain.
func TestChainedCallResolvesThroughTheDeclaredResult(t *testing.T) {
	ff := extractAll(t, shopModule(`
type server struct{ eng *resolve.Engine }

func (s *server) resolver() resolve.Resolver { return s.eng.Resolver() }

func (s *server) run(src resolve.Source, v any) {
	s.resolver().NodeName("a")
	s.eng.Resolver().NodeName("b")
	resolve.Default().Reset()
	src.Engine().Names()
	v.(*resolve.Engine).Pair()
	(&resolve.Resolver{}).Reset()
}
`))
	targets := callTargetsOf(ff, "app.server.run")
	for _, want := range []string{
		"app.server.resolver",
		"resolve.Resolver.NodeName", // through a method of this package, and through a field's method
		"resolve.Default",
		"resolve.Resolver.Reset", // through a package function
		"resolve.Source.Engine",  // an interface method, by its declaration
		"resolve.Engine.Names",   // and what that is declared to return
		"resolve.Engine.Pair",    // a type assertion states the type
	} {
		if !hasTarget(targets, want) {
			t.Errorf("run missing %q; has %v", want, targets)
		}
	}
}

// A variable assigned from a call has the type the callee declares, one result or several.
func TestLocalAssignedFromACallTakesItsDeclaredResult(t *testing.T) {
	ff := extractAll(t, shopModule(`
func Load(path string) {
	eng, err := resolve.Open(path)
	if err != nil {
		return
	}
	r := eng.Resolver()
	r.NodeName("x")
	other, _ := eng.Pair()
	other.Reset()
}
`))
	targets := callTargetsOf(ff, "app.Load")
	for _, want := range []string{"resolve.Open", "resolve.Engine.Resolver", "resolve.Resolver.NodeName", "resolve.Engine.Pair", "resolve.Resolver.Reset"} {
		if !hasTarget(targets, want) {
			t.Errorf("Load missing %q; has %v", want, targets)
		}
	}
}

// The table of local types knows nothing of scope. A name that is a parameter and is
// then declared again, as something the source does not give a type for, is used for
// two things, and a call on it must not be sent to the parameter's type.
func TestRedeclaredParameterIsNotResolved(t *testing.T) {
	ff := extractAll(t, shopModule(`
type row struct{}

func (row) Scan() {}

func Each(r resolve.Resolver, rows []row, e *resolve.Engine) {
	for _, r := range rows {
		r.Scan()
	}
	func(e row) { e.Scan() }(rows[0])
}
`))
	targets := callTargetsOf(ff, "app.Each")
	for _, wrong := range []string{"resolve.Resolver.Scan", "resolve.Engine.Scan"} {
		if hasTarget(targets, wrong) {
			t.Errorf("Each has %q, a method the shadowed parameter's type does not have; targets %v", wrong, targets)
		}
	}
}

// Nothing is claimed where the source states no named type: a predeclared type, a
// type parameter, a variadic, a result that is a slice, a function this module does
// not declare.
func TestNoTypeIsInventedWhereNoneIsDeclared(t *testing.T) {
	ff := extractAll(t, shopModule(`
import "strings"

func Loose[T any](err error, item T, many ...resolve.Resolver) {
	err.Error()
	item.String()
	many.Len()
	b := resolve.Box[int]{}
	b.Get().Bit()
	e, _ := resolve.Open("p")
	e.Names().Sort()
	strings.NewReplacer().Replace("x")
}
`))
	targets := callTargetsOf(ff, "app.Loose")
	for _, wrong := range []string{
		"app.error.Error", "app.T.String", "resolve.Resolver.Len", // predeclared, type parameter, variadic
		"resolve.T.Bit", "app.T.Bit", "app.int.Bit", // a generic method's result is its type parameter
		"resolve.string.Sort", "app.string.Sort", // a slice result names no type
	} {
		if hasTarget(targets, wrong) {
			t.Errorf("Loose has invented target %q; targets %v", wrong, targets)
		}
	}
	// What was recorded before still is.
	for _, want := range []string{"err.Error", "resolve.Open", "resolve.Engine.Names", "strings.NewReplacer"} {
		if !hasTarget(targets, want) {
			t.Errorf("Loose missing %q; has %v", want, targets)
		}
	}
}

// An alias is another name for a type. A value declared under it has that type's
// methods, and they are declared under the type, so that is where a call lands.
func TestCallThroughATypeAliasLandsOnTheAliasedType(t *testing.T) {
	files := shopModule(`
import "example.com/shop/public"

type local = resolve.Resolver

func Use(e public.Engine, r public.Resolver, l local, n public.Names, sig *public.Signature) {
	sig.Decode()
	e.Resolver().NodeName("a") // an aliased type, then what its method returns
	r.Reset()                  // an alias of an alias
	l.NodeName("b")            // an alias declared in this package
	public.Open("p")
	n.Len()
}
`)
	files["public/public.go"] = `package public

import "example.com/shop/resolve"

type Engine = resolve.Engine
type Mid = resolve.Resolver
type Resolver = Mid

// A defined type is a new type: it has none of the methods of what it is built on.
type Names []string

func (Names) Len() int { return 0 }

func Open(p string) (*Engine, error) { return resolve.Open(p) }
`
	// One name declared both ways, as build-tagged files do. Both are read, and the
	// methods are declared under the package's own name.
	files["public/sig_a.go"] = "//go:build a\n\npackage public\n\nimport \"example.com/shop/resolve\"\n\ntype Signature = resolve.Resolver\n"
	files["public/sig_b.go"] = "//go:build !a\n\npackage public\n\ntype Signature struct{}\n\nfunc (s *Signature) Decode() {}\n"
	ff := extractAll(t, files)
	targets := callTargetsOf(ff, "app.Use")
	for _, want := range []string{
		"resolve.Engine.Resolver", "resolve.Resolver.NodeName", "resolve.Resolver.Reset",
		"public.Open",             // a function is where it is declared; only types are aliased
		"public.Names.Len",        // and a defined type keeps its own name
		"public.Signature.Decode", // as does a name that is an alias in one file and a type in another
	} {
		if !hasTarget(targets, want) {
			t.Errorf("Use missing %q; has %v", want, targets)
		}
	}
	for _, wrong := range []string{"public.Engine.Resolver", "public.Resolver.Reset", "public.Mid.Reset", "app.local.NodeName"} {
		if hasTarget(targets, wrong) {
			t.Errorf("Use has %q, a method named under an alias; targets %v", wrong, targets)
		}
	}
}

// A local holding an asserted value, a field, or an element of a declared
// collection has that type. These calls were left unresolved: the local was typed
// only from a literal or a call.
func TestLocalTypedByAssertionFieldOrIndex(t *testing.T) {
	ff := extractAll(t, shopModule(`
type tree struct {
	method string
	root   *resolve.Resolver
}

type trees []tree

type result struct{ Err error }

type router struct {
	last   result
	trees  trees
	byName map[string]*resolve.Engine
	pool   []resolve.Resolver
}

func (r *router) serve(v any, name string) {
	c := v.(*resolve.Engine)
	c.Names()
	if e, ok := v.(*resolve.Engine); ok {
		e.Pair()
	}
	t := r.trees
	for i := 0; i < len(t); i++ {
		root := t[i].root
		root.Reset()
	}
	r.byName[name].Resolver()
	if got, ok := r.byName[name]; ok {
		got.Names()
	}
	r.pool[0].NodeName(name)
	r.last.Err.Error()
}

func (r *router) walk() {
	for _, tr := range r.trees {
		tr.root.Reset()
	}
	for _, e := range r.byName {
		e.Names()
	}
}
`))
	targets := callTargetsOf(ff, "app.router.serve")
	for _, want := range []string{
		"resolve.Engine.Names",      // c := v.(*T), and got, ok := m[k]
		"resolve.Engine.Pair",       // e, ok := v.(*T)
		"resolve.Resolver.Reset",    // root := t[i].root over a named slice type
		"resolve.Engine.Resolver",   // m[k] on a map field
		"resolve.Resolver.NodeName", // s[i] on a slice field
	} {
		if !hasTarget(targets, want) {
			t.Errorf("serve missing %q; has %v", want, targets)
		}
	}
	// A field of a predeclared type is no type of the package's.
	for _, got := range targets {
		if got == "app.error.Error" {
			t.Errorf("serve resolved a predeclared field type to %q", got)
		}
	}
	// The value of a range over a named slice type and over a map field.
	walk := callTargetsOf(ff, "app.router.walk")
	for _, want := range []string{"resolve.Resolver.Reset", "resolve.Engine.Names"} {
		if !hasTarget(walk, want) {
			t.Errorf("walk missing %q; has %v", want, walk)
		}
	}
}

// An element of a collection held by a local or a parameter has the type the
// declaration, or the function returning the collection, states. So has a field of it:
// the index in the middle of `xs[i].in.m()` was dropped and the call reached nothing.
func TestCallOnAnIndexedElementResolves(t *testing.T) {
	ff := extractAll(t, shopModule(`
import "example.org/other"

type inner struct{}

func (inner) fromCall()     {}
func (inner) fromDeclared() {}
func (inner) fromField()    {}
func (inner) fromParam()    {}
func (inner) fromNamed()    {}
func (inner) plain()        {}
func (inner) unknown()      {}
func (inner) reused()       {}

type outer struct{ in inner }

func (outer) direct()        {}
func (outer) directDecl()    {}
func (outer) viaField()      {}
func (outer) viaArray()      {}
func (outer) viaMap()        {}
func (outer) viaPair()       {}
func (outer) viaLiteral()    {}
func (outer) viaMake()       {}
func (outer) viaVariadic()   {}
func (outer) viaInline()     {}
func (outer) viaVarPair()    {}
func (outer) unknownDirect() {}
func (outer) reusedDirect()  {}

type holder struct{ items []outer }

type Items []outer

func NewItems() Items { return nil }

type T struct{}

func (T) inline() {}

func load(in []outer) []outer                 { return in }
func loadPair() (map[string]*outer, error)    { return nil, nil }

func run(h *holder, o outer, ps []outer, i int, k string, more ...outer) {
	xs := load(nil)
	xs = append(xs, o)
	xs[i].in.fromCall()
	xs[i].direct()

	var ys []outer
	ys[i].in.fromDeclared()
	ys[i].directDecl()

	h.items[i].in.fromField()
	h.items[i].viaField()
	o.in.plain()
	ps[i].in.fromParam()
	more[i].viaVariadic()

	var arr [4]outer
	arr[i].viaArray()
	var byKey map[string]outer
	byKey[k].viaMap()
	pairs, _ := loadPair()
	pairs[k].viaPair()
	lits := []outer{{}}
	lits[i].viaLiteral()
	made := make([]*outer, 1)
	made[i].viaMake()
	[]outer{o}[0].viaInline()
	var varPairs, err = loadPair()
	_ = err
	varPairs[k].viaVarPair()
	var named Items
	named[i].in.fromNamed()
}

func unknownElement(i int) {
	zs := other.Load()
	zs[i].in.unknown()
	zs[i].unknownDirect()
}

func redeclared(i int) {
	rs := load(nil)
	_ = rs
	{
		rs := other.Load()
		rs[i].in.reused()
		rs[i].reusedDirect()
	}
}

func redeclaredByVar(i int) {
	rs := load(nil)
	_ = rs
	{
		var rs, err = other.Load()
		_ = err
		rs[i].in.reused()
		rs[i].reusedDirect()
	}
}

func redeclaredNamed(i int) {
	var rs Items
	var ptr *Items
	_, _ = rs, ptr
	{
		rs := other.Load()
		rs[i].in.reused()
		ptr := other.LoadPtr()
		(*ptr)[i].reusedDirect()
	}
}

func shadowedCallee(load, NewItems func() []inner, i int) {
	rs := load()
	rs[i].reusedDirect()
	load()[i].direct()
	items := NewItems()
	items[i].in.reused()
}

func generic[outer any](gs []outer, i int) {
	gs[i].direct()
}

func genericInline[T any](v T) {
	[]T{v}[0].inline()
}

func genericVar[Items ~[]inner](i int) {
	var xs Items
	xs[i].direct()
}

func aliasOfRedeclared(i int) {
	var rs Items
	_ = rs
	{
		rs := other.Load()
		ys := (rs)
		ys[i].in.reused()
		zs := (&rs)
		(*zs)[i].reusedDirect()
	}
}

func (its Items) own(i int) {
	its[i].direct()
}

func (its Items) shadowedReceiver(i int) {
	its[i].direct()
	{
		its := other.Load()
		its[i].reusedDirect()
	}
}

func (h *holder) shadowedFieldReceiver(i int) {
	{
		h := other.Holder()
		h.items[i].in.reused()
	}
}

type loader func() []inner

func (load loader) callableReceiver(i int) {
	rs := load()
	rs[i].reusedDirect()
}

func shadowedImport(resolve other.Store) {
	r := resolve.Default()
	r.Reset()
}

func shadowedImportUnknown() {
	resolve := other.Load()
	resolve.Default()
}

func importThenLocal() {
	resolve := resolve.Default()
	resolve.Reset()
}

func (h *holder) Load() []outer { return h.items }

func (h *holder) shadowedResult(i int) {
	{
		h := other.Holder()
		h.Load()[i].reusedDirect()
	}
}

func redeclaredLocal(i int) {
	h := &holder{}
	_ = h
	{
		h := other.Holder()
		h.items[i].in.reused()
	}
}

func selfCopy(i int) {
	h := &holder{}
	{
		h := h
		h.items[i].direct()
	}
}

func calleeShadowedLater(i int) {
	load(nil)[i].direct()
	load := other.Load()
	_ = load
}

func unknownThenKnown() {
	o := other.Load()
	o.direct()
	{
		o := outer{}
		_ = o
	}
}
`))
	targets := callTargetsOf(ff, "app.run")
	for _, want := range []string{
		"app.inner.fromCall",
		"app.outer.direct",
		"app.inner.fromDeclared",
		"app.outer.directDecl",
		"app.inner.fromField",
		"app.outer.viaField",
		"app.inner.plain",
		"app.inner.fromParam",
		"app.outer.viaVariadic",
		"app.outer.viaArray",
		"app.outer.viaMap",
		"app.outer.viaPair",
		"app.outer.viaLiteral",
		"app.outer.viaMake",
		"app.outer.viaInline",
		"app.outer.viaVarPair",
		"app.inner.fromNamed",
	} {
		if !hasTarget(targets, want) {
			t.Errorf("run missing %q; has %v", want, targets)
		}
	}
	if own := callTargetsOf(ff, "app.Items.own"); !hasTarget(own, "app.outer.direct") {
		t.Errorf("Items.own missing app.outer.direct; has %v", own)
	}
	for fn, want := range map[string]string{
		"app.importThenLocal":     "resolve.Default",
		"app.selfCopy":            "app.outer.direct",
		"app.calleeShadowedLater": "app.outer.direct",
	} {
		if targets := callTargetsOf(ff, fn); !hasTarget(targets, want) {
			t.Errorf("%s missing %q; has %v", fn, want, targets)
		}
	}
	// The source does not say what these are elements of, and the method's name is no
	// evidence: another module's slice, a name declared as two things, a parameter called
	// like a function of the package, a type parameter.
	for fn, wrong := range map[string][]string{
		"app.unknownElement":  {"app.inner.unknown", "app.outer.unknownDirect"},
		"app.redeclared":      {"app.inner.reused", "app.outer.reusedDirect"},
		"app.redeclaredByVar": {"app.inner.reused", "app.outer.reusedDirect"},
		"app.redeclaredNamed": {"app.inner.reused", "app.outer.reusedDirect"},
		"app.shadowedCallee":  {"app.outer.reusedDirect", "app.outer.direct", "app.inner.reused", "app.load", "app.NewItems"},
		"app.generic":         {"app.outer.direct"},
		"app.genericInline":   {"app.T.inline"},
		"app.genericVar":      {"app.outer.direct"},

		"app.aliasOfRedeclared":            {"app.inner.reused", "app.outer.reusedDirect"},
		"app.Items.shadowedReceiver":       {"app.outer.reusedDirect"},
		"app.holder.shadowedFieldReceiver": {"app.inner.reused"},
		"app.holder.shadowedResult":        {"app.holder.Load", "app.outer.reusedDirect"},
		"app.redeclaredLocal":              {"app.inner.reused"},
		"app.loader.callableReceiver":      {"app.outer.reusedDirect", "app.load"},
		"app.shadowedImport":               {"resolve.Resolver.Reset", "resolve.Default"},
		"app.shadowedImportUnknown":        {"resolve.Default"},
		"app.unknownThenKnown":             {"app.outer.direct"},
	} {
		targets := callTargetsOf(ff, fn)
		for _, w := range wrong {
			if hasTarget(targets, w) {
				t.Errorf("%s has invented target %q; targets %v", fn, w, targets)
			}
		}
	}
}
