package dotnetextractor

import (
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
)

// bindTypeNames rewrites the type names the walker wrote (typenames.go) to the symbols
// they name, the way C# looks a type up from where it is written, and drops the rest:
// a BCL or package type, and a short name the file cannot see. There is no
// repository-wide fallback by simple name. A reference a body makes is not dropped but
// left as written (unbound).
//
//  1. a type nested in an enclosing type, or in a base class of one, innermost first;
//  2. the enclosing namespaces, innermost first, then the global one;
//  3. the usings inside the file's namespaces, then the global aliases;
//  4. the namespaces the file opens with `using`, and the project's global usings,
//     where the match must be unique.
//
// The number of type arguments is part of the name: `Result<int>` is not a
// non-generic Result. A qualified name is looked up by its first part and must be
// found whole.
//
// It runs before partial types are merged: each half reads its types through the
// usings of its own file.
//
// A file reference left with no relation, one whose statements named nothing but types
// from outside the repository, is dropped.
func bindTypeNames(all []facts.Fact, scaffold aspnetScaffold, projects projectScopes) []facts.Fact {
	s := newTypeScopes(all, scaffold, projects)
	emptied := map[string]bool{}
	var receivers []string
	for i := range all {
		f := &all[i]
		if f.Kind != facts.KindSymbol && f.Kind != facts.KindFileRef {
			continue
		}
		at, ready := refSite{}, false
		kept := f.Relations[:0]
		dropped := 0
		receivers = receivers[:0]
		for _, r := range f.Relations {
			mark := byte(0xff)
			if r.Target != "" {
				mark = r.Target[0]
			}
			isScoped := mark == scopedPrefix[0] || mark == bodyPrefix[0]
			if r.Kind != facts.RelNames && !isScoped {
				kept = append(kept, r)
				continue
			}
			if !ready {
				at, ready = s.site(f), true
			}
			if isScoped {
				target, receiver := s.bindReference(f, r.Kind, r.Target[1:], at)
				if receiver != "" {
					receivers = append(receivers, receiver)
				}
				if target == "" && mark == bodyPrefix[0] {
					target = s.unbound(f, r.Kind, r.Target[1:], at)
				}
				// A body's own name is another overload's, or a type's own instance.
				own := mark == scopedPrefix[0] && target != "" && target[1:] == f.Name
				if target == "" || own || hasRelation(kept, r.Kind, target) {
					dropped++
					continue
				}
				r.Target = target
				kept = append(kept, r)
				continue
			}
			canon := s.bind(r.Target, at)
			if canon == "" || canon == f.Name || hasRelation(kept, r.Kind, canon) {
				dropped++
				continue
			}
			r.Target = canon
			kept = append(kept, r)
		}
		// The type beside each of its members, as resolveCSharpTargets has it.
		for _, canon := range receivers {
			if canon != f.Name && !hasRelation(kept, facts.RelCalls, canon) {
				kept = append(kept, facts.Relation{Kind: facts.RelCalls, Target: settledPrefix + canon})
			}
		}
		f.DelProp(propScope)
		f.Relations = kept
		if dropped > len(kept) {
			// Most names are the BCL's; the dropped ones' slots are not kept.
			f.Relations = slices.Clone(kept)
		}
		if dropped > 0 && len(kept) == 0 && f.Kind == facts.KindFileRef {
			emptied[f.Name] = true
		}
	}
	if len(emptied) == 0 {
		return all
	}
	return slices.DeleteFunc(all, func(f facts.Fact) bool {
		return f.Kind == facts.KindFileRef && len(f.Relations) == 0 && emptied[f.Name]
	})
}

// bindReference binds a reference marked scopedPrefix or bodyPrefix: to the type a `new`
// creates, or to a member of a static receiver, which is bound with it. A member that is
// a type is the type itself: `Outer.Inner`, whichever half of Outer declares Inner. The
// target is marked settledPrefix, "" when none is found.
func (s *typeScopes) bindReference(f *facts.Fact, kind, written string, at refSite) (target, receiver string) {
	if kind != facts.RelCalls {
		if canon := s.bind(written, at); canon != "" {
			return settledPrefix + canon, ""
		}
		return "", ""
	}
	dot := strings.LastIndexByte(written, '.')
	typ, member := written[:dot], written[dot:]
	m := s.memberNamed(typ, at)
	if m.hides(typ) {
		return "", ""
	}
	receiver = s.bind(typ, at)
	if receiver == "" && m.typ != "" {
		// A member named for its type, which need not be in scope here.
		receiver = s.bind(m.typ, m.at)
	}
	if s.simple[member[1:]] {
		if fqn := s.lookupAnyArity(spelled(written), at); fqn != "" {
			if canon := s.pick(fqn, at); canon != "" {
				return settledPrefix + canon, receiver
			}
		}
	}
	if receiver == "" {
		return "", ""
	}
	return settledPrefix + receiver + member, receiver
}

// unbound is what a body's reference is left as. A name the site opens no namespace for
// is a library's, whatever the repository calls one of its types. One it does open, in a
// project whose reference was not read, is bound by simple name (resolveCSharpTargets),
// as is one several projects declare.
//
// A receiver that is a member of another half, or an inherited one, is of the type it is
// declared with: the call is noted for resolveTypedCalls, as the walker notes one on a
// member it sees.
func (s *typeScopes) unbound(f *facts.Fact, kind, written string, at refSite) string {
	typ, name := written, spelled(written)
	if kind == facts.RelCalls {
		dot := strings.LastIndexByte(typ, '.')
		typ = typ[:dot]
		if m := s.memberNamed(typ, at); m.hides(typ) {
			if fqn := s.lookupAnyArity(m.typ, m.at); fqn != "" && f.Kind == facts.KindSymbol {
				if canon := s.pick(fqn, m.at); canon != "" {
					calls, _ := f.PropAny(propTypedCalls).([]typedCall)
					f.SetProp(propTypedCalls, append(calls, typedCall{written: written, typ: boundMark + canon, method: written[dot+1:]}))
				}
			}
			return settledPrefix + name
		}
	}
	if s.unread[at.file] && at.ns == "" {
		return name
	}
	s.lenient = true
	defer func() { s.lenient = false }()
	if s.lookup(typ, at) != "" {
		return name
	}
	for _, ns := range s.inactive[at.file].namespaces {
		in := at
		in.ns = ns
		if at.encl != "" {
			in.encl = inNamespace(ns, at.ns, at.encl)
		}
		if s.lookup(typ, in) != "" {
			return name
		}
	}
	return settledPrefix + name
}

// memberDecl is a field or property: the type it is declared with, and where that is
// written.
type memberDecl struct {
	typ string
	at  refSite
}

// hides reports whether a member of the given name is of a type of another name, so that
// the name is no type's. `Color Color { get; }` may be either.
func (m memberDecl) hides(name string) bool {
	return m.typ != "" && m.typ != name && !strings.HasSuffix(m.typ, "."+name)
}

// memberNamed returns the field or property a plain name is at a site: one of a type
// around it, in whichever file, or one of those inherits. Nothing for a member of an
// unrecorded type, such as an array's.
func (s *typeScopes) memberNamed(name string, at refSite) memberDecl {
	if !s.memberNames[name] {
		return memberDecl{}
	}
	for encl := at.encl; len(encl) > len(at.ns); {
		if m := s.memberOf(encl, name, at); m.typ != "" {
			return m
		}
		i := strings.LastIndexByte(encl, '.')
		if i < 0 {
			break
		}
		encl = encl[:i]
	}
	return memberDecl{}
}

// memberOf finds a member a type declares or inherits. Projects the site does not see may
// declare a type of the same name.
func (s *typeScopes) memberOf(owner, name string, at refSite) memberDecl {
	for i, t := range s.lineOf(owner) {
		halves := s.members[t]
		for _, half := range halves {
			written := half.types[name]
			if written == "" {
				continue
			}
			in := half.at.project
			if in == at.project || in == "" || at.project == "" || i > 0 && (s.reaches(at.project)[in] || oneProject(halves)) {
				return memberDecl{written, half.at}
			}
		}
	}
	return memberDecl{}
}

func oneProject(halves []memberTypes) bool {
	return !slices.ContainsFunc(halves, func(h memberTypes) bool { return h.at.project != halves[0].at.project })
}

// lineOf returns a type and, nearest first, the base types it inherits members from that
// declare any.
func (s *typeScopes) lineOf(owner string) []string {
	if line, ok := s.lines[owner]; ok {
		return line
	}
	line, seen := []string{owner}, map[string]bool{owner: true}
	for todo := s.baseClasses(owner); len(todo) > 0 && len(seen) <= maxBases; {
		var next []string
		for _, b := range todo {
			if seen[b] {
				continue
			}
			seen[b] = true
			if len(s.members[b]) > 0 {
				line = append(line, b)
			}
			next = append(next, s.baseClasses(b)...)
		}
		todo = next
	}
	s.lines[owner] = line
	return line
}

// maxBases bounds the types a member is looked for in.
const maxBases = 64

func hasRelation(rels []facts.Relation, kind, target string) bool {
	for _, r := range rels {
		if r.Kind == kind && unmarked(r.Target) == unmarked(target) {
			return true
		}
	}
	return false
}

// unmarked is a target without settledPrefix.
func unmarked(target string) string { return strings.TrimPrefix(target, settledPrefix) }

// propScope holds the refSite of a symbol that carries neither its namespace nor its
// receiver. It never leaves the extractor.
const propScope = "scope"

// refSite is where a name is written.
type refSite struct {
	file string
	ns   string
	// encl is the full name of the innermost enclosing type, "" outside one.
	encl string
	// project is the directory of the project compiling the file.
	project string
}

// typeDecl is one declaration of a full type name.
type typeDecl struct {
	name, file string // the symbol, and the first file declaring it
	partial    bool
	// linked are the projects that compile one of its files by naming it.
	linked []linker
	// main marks a symbol one of whose files is named for the type, as against
	// Type.Feature.cs.
	main bool
	// internal marks a type only its own assembly, and friends that reference it, see.
	// In a System namespace it is a copy of a runtime type, for a framework without it.
	internal, stdlib bool
}

type typeScopes struct {
	// simple holds the last part of every declared name: most names written are the
	// runtime's, and are dropped on this without a scope being searched.
	simple map[string]bool
	decls  map[string]typeDecl   // full name -> its one declaration
	dups   map[string][]typeDecl // full name -> every declaration, where several symbols have it
	arity  map[string]uint64     // full name -> bit n: declared with n type parameters
	// nested holds the simple names of nested types: the enclosing types are only
	// searched for one of those.
	nested map[string]bool
	ifaces map[string]bool
	// members are the declared types of each type's fields and properties, by half;
	// memberNames every such member's name.
	members     map[string][]memberTypes
	memberNames map[string]bool
	lines       map[string][]string // lineOf, by full name
	// lenient has everything count that the build may show the site: an internal type of
	// any project, a file in no project, and the usings of other configurations.
	lenient bool
	// unread are the files whose namespace did not parse; inactive what the branches of a
	// file that are not read open and declare types in.
	unread   map[string]bool
	inactive map[string]inactiveScope
	// other are the types of inactive namespaces, by the full name they have there.
	other map[string]string
	// bases are the base types each type writes, with where it writes them.
	bases   map[string][]baseRef
	baseOf  map[string][]string      // resolved base classes, by full name
	usings  map[string][]string      // file -> namespaces it opens
	inner   map[string][]string      // of those, the ones a namespace of the file opens
	globals map[string]*globalUsings // project directory -> what is open in all its files
	// mergedGlobals are those open at a site, by its project or by its file where
	// several compile it.
	mergedGlobals map[string]*globalUsings
	projectScopes
	buf []byte // a candidate full name, built to be looked up
}

// memberTypes are the members one declaration of a type has, as written there.
type memberTypes struct {
	types map[string]string
	at    refSite
}

type baseRef struct {
	written string
	at      refSite
}

// inactiveScope is what the branches of a file that are not read open and declare types in.
type inactiveScope struct {
	usings, namespaces []string
}

func newTypeScopes(all []facts.Fact, scaffold aspnetScaffold, projects projectScopes) *typeScopes {
	s := &typeScopes{
		simple: map[string]bool{},
		decls:  map[string]typeDecl{}, dups: map[string][]typeDecl{}, arity: scaffold.typeArity,
		unread: scaffold.unread, inactive: scaffold.inactive,
		nested: map[string]bool{}, ifaces: map[string]bool{},
		members: map[string][]memberTypes{}, memberNames: map[string]bool{}, lines: map[string][]string{},
		bases: map[string][]baseRef{}, baseOf: map[string][]string{},
		usings: map[string][]string{}, inner: map[string][]string{}, other: map[string]string{}, globals: map[string]*globalUsings{},
		mergedGlobals: map[string]*globalUsings{},
		projectScopes: projects,
	}
	for dir, us := range projects.usings {
		for _, u := range us {
			s.addGlobal(dir, u.name, u.alias)
		}
	}
	for i := range all {
		f := &all[i]
		if f.Kind == facts.KindDependency {
			imp, alias := f.PropString("import"), f.PropString("alias")
			if i := strings.Index(imp, "::"); i >= 0 {
				imp = imp[i+2:] // `global::` or an extern alias
			}
			switch {
			case imp == "":
			case f.PropBool("global"):
				dir := s.projectDir(f.File)
				s.addGlobal(dir, imp, alias)
				for _, l := range s.linkers[f.File] {
					if l.project != dir {
						s.addGlobal(l.project, imp, alias)
					}
				}
			case alias == "": // an alias opens no namespace
				s.usings[f.File] = append(s.usings[f.File], imp)
			}
			continue
		}
		if f.Kind == facts.KindSymbol && isTypeKind(f.PropAny("symbol_kind")) {
			s.addDecl(f)
		}
	}
	s.qualifyUsings(all)
	return s
}

// globalUsings are the namespaces and types open in every file of a project, and the
// names given an alias there.
type globalUsings struct {
	open    []string
	aliases map[string]string
}

func (s *typeScopes) addGlobal(dir, name, alias string) {
	if alias != "" {
		s.simple[alias] = true
	}
	g := s.globals[dir]
	if g == nil {
		g = &globalUsings{}
		s.globals[dir] = g
	}
	g.add(name, alias)
}

func (g *globalUsings) add(name, alias string) {
	switch {
	case alias != "":
		if g.aliases == nil {
			g.aliases = map[string]string{}
		}
		g.aliases[alias] = name
	case !slices.Contains(g.open, name):
		g.open = append(g.open, name)
	}
}

// globalsAt returns the global usings at a site: its project's, those of the shared
// projects it imports, and, in a file of several projects, all of theirs.
func (s *typeScopes) globalsAt(at refSite) *globalUsings {
	key, of := at.project, []string{at.project}
	if key == "" {
		if len(s.linkers[at.file]) == 0 {
			return s.globals[""]
		}
		key = at.file
		for _, l := range s.linkers[at.file] {
			of = append(of, l.project)
		}
	}
	if g, ok := s.mergedGlobals[key]; ok {
		return g
	}
	of = append(of, s.importers[at.project]...)
	g := &globalUsings{}
	for i := 0; i < len(of); i++ {
		for _, dir := range s.refs[of[i]] {
			if s.shared[dir] && !slices.Contains(of, dir) {
				of = append(of, dir)
			}
		}
		if from := s.globals[of[i]]; from != nil {
			for _, name := range from.open {
				g.add(name, "")
			}
			for alias, name := range from.aliases {
				if _, dup := g.aliases[alias]; !dup {
					g.add(name, alias)
				}
			}
		}
	}
	s.mergedGlobals[key] = g
	return g
}

// qualifyUsings completes the names of usings written inside a namespace, which are looked
// up as any name is: `namespace Acme.Billing; using static Limits;`.
func (s *typeScopes) qualifyUsings(all []facts.Fact) {
	namespaces := map[string]bool{}
	in := map[string]string{} // file -> the first namespace it declares types in
	for i := range all {
		f := &all[i]
		ns := f.PropString("namespace")
		if f.Kind != facts.KindSymbol || ns == "" {
			continue
		}
		if _, ok := in[f.File]; !ok {
			in[f.File] = ns
		}
		for !namespaces[ns] {
			namespaces[ns] = true
			if i := strings.LastIndexByte(ns, '.'); i >= 0 {
				ns = ns[:i]
			}
		}
	}
	known := func(name string) bool {
		_, typ := s.decls[name]
		return typ || namespaces[name]
	}
	for file, usings := range s.usings {
		ns := in[file]
		if ns == "" {
			continue
		}
	next:
		for i, u := range usings {
			if known(u) {
				continue
			}
			for at := ns; ; {
				if known(at + "." + u) {
					usings[i] = at + "." + u
					s.inner[file] = append(s.inner[file], usings[i])
					continue next
				}
				dot := strings.LastIndexByte(at, '.')
				if dot < 0 {
					break
				}
				at = at[:dot]
			}
			for _, v := range usings {
				if _, typ := s.decls[v+"."+u]; typ {
					usings[i] = v + "." + u
					s.inner[file] = append(s.inner[file], usings[i])
					continue next
				}
			}
		}
	}
}

func (s *typeScopes) addDecl(f *facts.Fact) {
	fqn, ns := f.PropString("fqn"), f.PropString("namespace")
	if fqn == "" && f.PropBool("razor_component") {
		if ns = s.componentNamespace(f.File); ns != "" {
			fqn = ns + f.Name[strings.LastIndexByte(f.Name, '.'):]
		}
	}
	if fqn == "" {
		return
	}
	d := typeDecl{name: f.Name, file: f.File, partial: f.PropBool("partial")}
	d.linked = s.linkers[f.File]
	d.internal = !f.PropBool("exported")
	d.stdlib = ns == "System" || strings.HasPrefix(ns, "System.")
	d.main = strings.HasSuffix(fqn, "."+strings.TrimSuffix(path.Base(f.File), ".cs"))
	switch first, dup := s.decls[fqn]; {
	case !dup:
		s.decls[fqn] = d
	case first.name != d.name && len(s.dups[fqn]) == 0:
		s.dups[fqn] = []typeDecl{first, d}
	default:
		all := s.dups[fqn]
		if i := slices.IndexFunc(all, func(x typeDecl) bool { return x.name == d.name }); i >= 0 {
			all[i].merge(d)
		} else if first.name != d.name {
			s.dups[fqn] = append(all, d)
		} else {
			first.merge(d)
			s.decls[fqn] = first
		}
	}
	if members, _ := f.PropAny(facts.PropFieldTypes).(map[string]string); len(members) > 0 {
		s.members[fqn] = append(s.members[fqn], memberTypes{members,
			refSite{file: f.File, ns: ns, encl: fqn, project: s.siteProject(f.File)}})
		for name := range members {
			if name >= "A" && name < "[" {
				s.memberNames[name] = true
			}
		}
	}
	for _, in := range s.inactive[f.File].namespaces {
		s.other[inNamespace(in, ns, fqn)] = fqn
	}
	if f.PropAny("symbol_kind") == facts.SymbolInterface {
		s.ifaces[fqn] = true
	}
	s.simple[fqn[strings.LastIndexByte(fqn, '.')+1:]] = true
	outer := ""
	if i := strings.LastIndexByte(fqn, '.'); i >= 0 && i > len(ns) {
		outer = fqn[:i]
		s.nested[fqn[i+1:]] = true
	}
	for _, r := range f.Relations {
		if r.Kind == facts.RelImplements {
			s.bases[fqn] = append(s.bases[fqn], baseRef{r.Target, refSite{file: f.File, ns: ns, encl: outer, project: s.siteProject(f.File)}})
		}
	}
}

// inNamespace moves a full name from one namespace to another.
func inNamespace(to, from, fqn string) string {
	if from == "" {
		return to + "." + fqn
	}
	return to + strings.TrimPrefix(fqn, from)
}

// merge folds in another file of the same symbol.
func (d *typeDecl) merge(o typeDecl) {
	d.main = d.main || o.main
	for _, l := range o.linked {
		if !slices.Contains(d.linked, l) {
			d.linked = append(slices.Clip(d.linked), l)
		}
	}
}

// site is where the names on a fact are written. A type's own names are written
// inside it, a member's inside the type that receives it.
func (s *typeScopes) site(f *facts.Fact) refSite {
	at := refSite{file: f.File, ns: f.PropString("namespace"), project: s.siteProject(f.File)}
	if in, ok := f.PropAny(propScope).(refSite); ok {
		at.ns, at.encl = in.ns, in.encl
		return at
	}
	if fqn := f.PropString("fqn"); fqn != "" {
		at.encl = fqn
	} else if recv := f.PropString("receiver"); recv != "" {
		at.encl = recv
		if at.ns != "" {
			at.encl = at.ns + "." + recv
		}
	}
	return at
}

// bind returns the symbol a written name denotes at a site, or "".
func (s *typeScopes) bind(written string, at refSite) string {
	fqn := s.lookup(written, at)
	if fqn == "" {
		return ""
	}
	return s.pick(fqn, at)
}

// lookup returns the full name a written name denotes at a site, or "".
func (s *typeScopes) lookup(written string, at refSite) string {
	name, n := written, 0
	if i := strings.LastIndexByte(name, '`'); i >= 0 {
		n, _ = strconv.Atoi(name[i+1:])
		name = name[:i]
	}
	if rest, ok := strings.CutPrefix(name, globalPrefix); ok {
		if s.declares(rest, n, at) {
			return rest
		}
		return ""
	}
	if !s.simple[name[strings.LastIndexByte(name, '.')+1:]] {
		return ""
	}
	head, _, _ := strings.Cut(name, ".")
	if s.nested[head] {
		for encl := at.encl; len(encl) > len(at.ns); {
			if fqn := s.memberType(encl, name, n, 0, at); fqn != "" {
				return fqn
			}
			i := strings.LastIndexByte(encl, '.')
			if i < 0 {
				break
			}
			encl = encl[:i]
		}
	}
	for ns := at.ns; ns != ""; {
		if fqn := s.declaredIn(ns, name, n, at); fqn != "" {
			return fqn
		}
		i := strings.LastIndexByte(ns, '.')
		if i < 0 {
			break
		}
		ns = ns[:i]
	}
	// The global namespace, where every application may have its own Program: a type
	// of another project counts only when the file's project references it, and one
	// in no project only in its own directory.
	if s.declares(name, n, at) && (strings.Contains(name, ".") || s.referenced(name, at, func(d typeDecl) bool {
		return s.projectDir(d.file) != "" || s.links(at, d) || factpath.Dir(d.file) == factpath.Dir(at.file) ||
			s.lenient && (s.mayLink(at, d) || slices.ContainsFunc(d.linked, func(l linker) bool { return l.project == at.project }))
	})) {
		return name
	}
	// Usings inside a namespace come before the file's own and the aliases.
	if found := s.opened(s.inner[at.file], nil, name, n, at); len(found) == 1 {
		return found[0]
	}
	globals := s.globalsAt(at)
	if globals == nil {
		globals = &globalUsings{}
	}
	if len(globals.aliases) > 0 {
		if to, ok := globals.aliases[head]; ok {
			if to += name[len(head):]; s.declares(to, n, at) {
				return to
			}
			return ""
		}
	}
	found := s.opened(s.usings[at.file], nil, name, n, at)
	found = s.opened(globals.open, found, name, n, at)
	if s.lenient {
		found = s.opened(s.inactive[at.file].usings, found, name, n, at)
		for _, l := range s.linkers[at.file] {
			if g := s.globals[l.project]; g != nil {
				found = s.opened(g.open, found, name, n, at)
			}
		}
	}
	if len(found) > 1 {
		// Only one compiles: the one an assembly the file's project sees declares.
		found = slices.DeleteFunc(found, func(fqn string) bool { return !s.referenced(fqn, at, nil) })
	}
	if len(found) != 1 {
		return ""
	}
	return found[0]
}

// opened adds to found what the given usings declare as a name.
func (s *typeScopes) opened(usings, found []string, name string, n int, at refSite) []string {
	for _, u := range usings {
		if fqn := s.declaredIn(u, name, n, at); fqn != "" && !slices.Contains(found, fqn) {
			found = append(found, fqn)
		}
	}
	return found
}

// referenced reports whether a site sees any declaration of a full name that also
// passes the given test, if there is one.
func (s *typeScopes) referenced(fqn string, at refSite, also func(typeDecl) bool) bool {
	ok := func(d typeDecl) bool { return s.sees(at, d) && (also == nil || also(d)) }
	return ok(s.decls[fqn]) || slices.ContainsFunc(s.dups[fqn], ok)
}

// sees reports whether a site's project compiles a declaration or references the one
// that does. One in no project's directory is a shared file, compiled by linking.
func (s *typeScopes) sees(at refSite, d typeDecl) bool {
	dir := s.projectDir(d.file)
	return dir == "" || dir == at.project || s.links(at, d) || s.reaches(at.project)[dir]
}

// links reports whether the site's project compiles a declaration by naming its file,
// in every build.
func (s *typeScopes) links(at refSite, d typeDecl) bool {
	return at.project != "" && slices.Contains(d.linked, linker{project: at.project})
}

// mayLink reports whether a file in no project's directory may be compiled with the
// site: no project is known to name it, or the site's or one it references does.
func (s *typeScopes) mayLink(at refSite, d typeDecl) bool {
	reach := s.reaches(at.project)
	return len(d.linked) == 0 || at.project == "" ||
		slices.ContainsFunc(d.linked, func(l linker) bool { return l.project == at.project || reach[l.project] })
}

// linkedBelow reports whether a referenced project compiles a public declaration by
// naming its file. An internal one compiled there is that assembly's own.
func (s *typeScopes) linkedBelow(at refSite, d typeDecl) bool {
	reach := s.reaches(at.project)
	return !d.internal && slices.ContainsFunc(d.linked, func(l linker) bool { return reach[l.project] })
}

// maxBaseDepth bounds the climb through base classes.
const maxBaseDepth = 16

// memberType finds a type nested in a type or in one of its base classes.
func (s *typeScopes) memberType(owner, name string, n, depth int, at refSite) string {
	if fqn := s.declaredIn(owner, name, n, at); fqn != "" {
		return fqn
	}
	if depth >= maxBaseDepth {
		return ""
	}
	for _, b := range s.baseClasses(owner) {
		if fqn := s.memberType(b, name, n, depth+1, at); fqn != "" {
			return fqn
		}
	}
	return ""
}

// baseClasses returns the full names of a type's base types. A class inherits no
// nested type from an interface, so those count only for an interface.
func (s *typeScopes) baseClasses(fqn string) []string {
	if got, ok := s.baseOf[fqn]; ok {
		return got
	}
	s.baseOf[fqn] = nil // a name that climbs back here finds nothing more
	defer func(any bool) { s.lenient = any }(s.lenient)
	s.lenient = false
	var out []string
	for _, b := range s.bases[fqn] {
		// The base list carries no arity; any declaration of the name will do.
		if t := s.lookupAnyArity(b.written, b.at); t != "" && t != fqn && (s.ifaces[fqn] || !s.ifaces[t]) {
			out = append(out, t)
		}
	}
	s.baseOf[fqn] = out
	return out
}

func (s *typeScopes) lookupAnyArity(written string, at refSite) string {
	return s.lookup(written+"`"+strconv.Itoa(anyArity), at)
}

const anyArity = -1

// declares reports whether the repository declares fqn with n type parameters where the
// site can see it. A language the arity is not read in (VB.NET, F#, Razor, XAML)
// matches any.
func (s *typeScopes) declares(fqn string, n int, at refSite) bool {
	d, ok := s.decls[fqn]
	return ok && s.takes(fqn, n) && s.accessible(fqn, d, at)
}

// declaredIn returns the full name of what a namespace or type declares as name, or "".
func (s *typeScopes) declaredIn(in, name string, n int, at refSite) string {
	s.buf = append(append(append(s.buf[:0], in...), '.'), name...)
	d, ok := s.decls[string(s.buf)]
	if !ok && s.lenient {
		return s.other[string(s.buf)]
	}
	if !ok {
		return ""
	}
	if fqn := string(s.buf); s.takes(fqn, n) && s.accessible(fqn, d, at) {
		return fqn
	}
	return ""
}

func (s *typeScopes) takes(fqn string, n int) bool {
	bits, ok := s.arity[fqn]
	return !ok || n == anyArity || bits&(1<<min(n, 63)) != 0
}

func (s *typeScopes) accessible(fqn string, d typeDecl, at refSite) bool {
	return s.mayUse(at, d) ||
		slices.ContainsFunc(s.dups[fqn], func(d typeDecl) bool { return s.mayUse(at, d) })
}

// mayUse reports whether a declaration is public or in an assembly the site sees. What
// a shared file in no project is compiled with is not known, so it may use any internal
// type but a copy of a runtime one.
func (s *typeScopes) mayUse(at refSite, d typeDecl) bool {
	return !d.internal || s.lenient || at.project == "" && !d.stdlib || s.sees(at, d)
}

// pick returns the symbol that declares a full name, as a site sees it. Several
// symbols have one full name when projects each declare their own copy, when a
// reference assembly restates it, and when a partial type spans directories. The
// site's own project wins, then a file elsewhere the project names, then a project it
// references or a shared one it imports, then any shared project's, then a declaration
// in no project's directory, then whatever is left. Implementations win over reference
// assemblies. Between several in one tier, none, and none where a project has its own
// and the one in no project's directory is known to be compiled by other projects only.
func (s *typeScopes) pick(fqn string, at refSite) string {
	dups := s.dups[fqn]
	if len(dups) == 0 {
		return s.decls[fqn].name
	}
	const tiers = 6
	var in [tiers][]typeDecl
	for _, d := range dups {
		switch dir := s.projectDir(d.file); {
		case dir != "" && dir == at.project:
			in[0] = append(in[0], d)
		case inReferenceAssembly(d.file), !s.mayUse(at, d):
		case s.links(at, d):
			in[1] = append(in[1], d)
		case s.reaches(at.project)[dir]:
			in[2] = append(in[2], d)
		case s.shared[dir]:
			in[3] = append(in[3], d)
		case dir == "":
			in[4] = append(in[4], d)
		default:
			in[5] = append(in[5], d)
		}
	}
	const unowned, others = 4, 5
	for i, tier := range in {
		if len(tier) == 0 {
			continue
		}
		if i == unowned && len(tier) == 1 && len(in[others]) > 0 && !s.mayLink(at, tier[0]) {
			return "" // as foreign to the site as the others
		}
		if name := s.oneDecl(tier, at.file); name != "" {
			return name
		}
		// A tie goes to the one a referenced project compiles.
		below := slices.DeleteFunc(tier, func(d typeDecl) bool { return !s.linkedBelow(at, d) })
		if len(below) == 1 {
			return below[0].name
		}
		return ""
	}
	return ""
}

// oneDecl chooses among equally visible declarations: the only one, the one in the
// file's directory, or, when all are halves of a partial type, the one half with a
// file named for the type, else the last declared in the one project, which is the half
// every other edge binds to (resolveCSharpTargets).
func (s *typeScopes) oneDecl(in []typeDecl, file string) string {
	if len(in) == 1 {
		return in[0].name
	}
	dir, project := factpath.Dir(file), s.projectDir(in[0].file)
	main := ""
	for _, d := range in {
		if factpath.Dir(d.file) == dir {
			return d.name
		}
	}
	for _, d := range in {
		if !d.partial || s.projectDir(d.file) != project {
			return ""
		}
	}
	for _, d := range in {
		if d.main {
			if main != "" {
				main = ""
				break
			}
			main = d.name
		}
	}
	if main == "" && project != "" {
		main = in[len(in)-1].name
	}
	return main
}
