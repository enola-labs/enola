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
// repository-wide fallback by simple name.
//
//  1. a type nested in an enclosing type, or in a base class of one, innermost first;
//  2. the enclosing namespaces, innermost first, then the global one;
//  3. the namespaces the file opens with `using`, and the project's global usings,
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
func bindTypeNames(all []facts.Fact, arity map[string]uint64, projects projectScopes) []facts.Fact {
	s := newTypeScopes(all, arity, projects)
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
			scoped, isScoped := strings.CutPrefix(r.Target, scopedPrefix)
			if r.Kind != facts.RelNames && !isScoped {
				kept = append(kept, r)
				continue
			}
			if !ready {
				at, ready = s.site(f), true
			}
			if isScoped {
				canon, member := s.bindScoped(f, r.Kind, scoped, at)
				if canon != "" && member != "" {
					receivers = append(receivers, canon)
				}
				if r.Target = canon + member; canon == "" || r.Target == f.Name || hasRelation(kept, r.Kind, r.Target) {
					dropped++
					continue
				}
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
				kept = append(kept, facts.Relation{Kind: facts.RelCalls, Target: canon})
			}
		}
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

// bindScoped binds a reference a signature makes (scopedPrefix) to the type a `new`
// creates, or to the receiver of a static member and the member. It returns "" for one
// the body writes too, which is left to resolveCSharpTargets.
func (s *typeScopes) bindScoped(f *facts.Fact, kind, written string, at refSite) (canon, member string) {
	typ := written
	if kind == facts.RelCalls {
		dot := strings.LastIndexByte(written, '.')
		typ, member = written[:dot], written[dot:]
	}
	bare, _, _ := strings.Cut(typ, "`")
	if f.HasRelation(kind, bare+member) {
		return "", ""
	}
	return s.bind(typ, at), member
}

func hasRelation(rels []facts.Relation, kind, target string) bool {
	for _, r := range rels {
		if r.Target == target && r.Kind == kind {
			return true
		}
	}
	return false
}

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
	// bases are the base types each type writes, with where it writes them.
	bases   map[string][]baseRef
	baseOf  map[string][]string // resolved base classes, by full name
	usings  map[string][]string // file -> namespaces it opens
	globals map[string][]string // project directory -> namespaces open in all its files
	projectScopes
	buf []byte // a candidate full name, built to be looked up
}

type baseRef struct {
	written string
	at      refSite
}

func newTypeScopes(all []facts.Fact, arity map[string]uint64, projects projectScopes) *typeScopes {
	s := &typeScopes{
		simple: map[string]bool{},
		decls:  map[string]typeDecl{}, dups: map[string][]typeDecl{}, arity: arity,
		nested: map[string]bool{}, ifaces: map[string]bool{},
		bases: map[string][]baseRef{}, baseOf: map[string][]string{},
		usings: map[string][]string{}, globals: map[string][]string{},
		projectScopes: projects,
	}
	for dir, us := range projects.usings {
		s.globals[dir] = append(s.globals[dir], us...)
	}
	for i := range all {
		f := &all[i]
		if f.Kind == facts.KindDependency {
			imp := f.PropString("import")
			if imp == "" || f.PropString("alias") != "" {
				continue // an alias opens no namespace
			}
			imp = strings.TrimPrefix(imp, globalPrefix)
			if f.PropBool("global") {
				dir := s.projectDir(f.File)
				s.globals[dir] = append(s.globals[dir], imp)
			} else {
				s.usings[f.File] = append(s.usings[f.File], imp)
			}
			continue
		}
		if f.Kind == facts.KindSymbol && isTypeKind(f.PropAny("symbol_kind")) {
			s.addDecl(f)
		}
	}
	return s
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
		return s.projectDir(d.file) != "" || factpath.Dir(d.file) == factpath.Dir(at.file)
	})) {
		return name
	}
	var found []string
	for _, usings := range [2][]string{s.usings[at.file], s.globals[at.project]} {
		for _, u := range usings {
			if fqn := s.declaredIn(u, name, n, at); fqn != "" && !slices.Contains(found, fqn) {
				found = append(found, fqn)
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
	return !d.internal || at.project == "" && !d.stdlib || s.sees(at, d)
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
